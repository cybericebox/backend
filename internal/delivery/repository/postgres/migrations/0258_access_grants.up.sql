-- Access model (access-control spec §5.1, plan P2): grants of built-in roles to users, at platform scope and at
-- event scope, with a journal of every change. users.role and event_managers stay the source the application
-- writes until P11; two triggers mirror every change of them into the grant tables in the same transaction, so the
-- two models cannot drift. The role names are the built-in roles of internal/authz (checked in code, not here).

ALTER TABLE users
    ADD COLUMN access_version bigint NOT NULL DEFAULT 0;

CREATE TABLE access_grants
(
    id           uuid PRIMARY KEY     DEFAULT gen_random_uuid(),
    subject_type text        NOT NULL DEFAULT 'user' CHECK (subject_type = 'user'),
    subject_id   uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role_key     text        NOT NULL,
    granted_by   uuid REFERENCES users (id) ON DELETE SET NULL,
    granted_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz,
    reason       text        NOT NULL DEFAULT '',
    UNIQUE (subject_type, subject_id, role_key)
);

CREATE TABLE event_access_grants
(
    id           uuid PRIMARY KEY     DEFAULT gen_random_uuid(),
    event_id     uuid        NOT NULL REFERENCES events (id) ON DELETE CASCADE,
    subject_type text        NOT NULL DEFAULT 'user' CHECK (subject_type = 'user'),
    subject_id   uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role_key     text        NOT NULL,
    granted_by   uuid REFERENCES users (id) ON DELETE SET NULL,
    granted_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz,
    reason       text        NOT NULL DEFAULT '',
    UNIQUE (event_id, subject_type, subject_id, role_key)
);

CREATE INDEX event_access_grants_subject_idx ON event_access_grants (subject_id, event_id);
-- One owner per event, a user (spec §5.1).
CREATE UNIQUE INDEX event_access_grants_one_owner_idx ON event_access_grants (event_id) WHERE role_key = 'event_owner';

-- The journal keeps ids only, and survives the deletion of an event or a user.
CREATE TABLE access_grant_log
(
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at         timestamptz NOT NULL DEFAULT now(),
    actor_id   uuid,
    action     text        NOT NULL CHECK (action IN ('grant', 'revoke')),
    scope_type text        NOT NULL CHECK (scope_type IN ('platform', 'event')),
    event_id   uuid,
    subject_id uuid        NOT NULL,
    role_key   text        NOT NULL,
    reason     text        NOT NULL DEFAULT ''
);

CREATE INDEX access_grant_log_subject_idx ON access_grant_log (subject_id, at);

-- Backfill (idempotent): today's roles and event memberships become grants of the same built-in role.
WITH added AS (
    INSERT INTO access_grants (subject_id, role_key, reason)
        SELECT id, role, 'migration 0258'
        FROM users
        WHERE role IN ('super_admin', 'admin', 'admin_viewer')
        ON CONFLICT DO NOTHING
        RETURNING subject_id, role_key)
INSERT
INTO access_grant_log (action, scope_type, subject_id, role_key, reason)
SELECT 'grant', 'platform', subject_id, role_key, 'migration 0258'
FROM added;

-- One owner per event (spec §5.1) while event_managers may hold several role 0 rows: the earliest owner (created_at,
-- then user id) keeps event_owner, every other role 0 manager becomes event_moderator. Each such case is reported here
-- and written to the journal with its own reason, so nobody is dropped silently.
DO
$$
    DECLARE
        r record;
    BEGIN
        FOR r IN SELECT event_id, user_id
                 FROM (SELECT event_id,
                              user_id,
                              row_number() OVER (PARTITION BY event_id ORDER BY created_at, user_id) AS n
                       FROM event_managers
                       WHERE role = 0) o
                 WHERE n > 1
            LOOP
                RAISE NOTICE 'migration 0258: event % has several owners; user % becomes event_moderator', r.event_id, r.user_id;
            END LOOP;
    END
$$;

WITH ranked AS (
    SELECT event_id,
           user_id,
           role,
           row_number() OVER (PARTITION BY event_id, role ORDER BY created_at, user_id) AS n
    FROM event_managers),
     added AS (
         INSERT INTO event_access_grants (event_id, subject_id, role_key, reason)
             SELECT event_id,
                    user_id,
                    CASE
                        WHEN role = 0 AND n = 1 THEN 'event_owner'
                        WHEN role IN (0, 1) THEN 'event_moderator'
                        ELSE 'event_observer' END,
                    CASE
                        WHEN role = 0 AND n > 1 THEN 'migration 0258: second owner stored as moderator'
                        ELSE 'migration 0258' END
             FROM ranked
             ON CONFLICT DO NOTHING
             RETURNING event_id, subject_id, role_key, reason)
INSERT
INTO access_grant_log (action, scope_type, event_id, subject_id, role_key, reason)
SELECT 'grant', 'event', event_id, subject_id, role_key, reason
FROM added;

-- Dual write: users.role -> a platform grant of the same name (user has none: every signed-in user holds it).
CREATE FUNCTION access_sync_user_role() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.role IS NOT DISTINCT FROM OLD.role THEN
        RETURN NULL;
    END IF;
    -- An ordinary new account has nothing to mirror.
    IF TG_OP = 'INSERT' AND NEW.role NOT IN ('super_admin', 'admin', 'admin_viewer') THEN
        RETURN NULL;
    END IF;

    WITH gone AS (
        DELETE FROM access_grants
            WHERE subject_type = 'user'
                AND subject_id = NEW.id
                AND role_key IN ('super_admin', 'admin', 'admin_viewer')
                AND role_key <> NEW.role
            RETURNING role_key)
    INSERT
    INTO access_grant_log (action, scope_type, subject_id, role_key, reason)
    SELECT 'revoke', 'platform', NEW.id, role_key, 'users.role'
    FROM gone;

    IF NEW.role IN ('super_admin', 'admin', 'admin_viewer') THEN
        INSERT INTO access_grants (subject_id, role_key, reason)
        VALUES (NEW.id, NEW.role, 'users.role')
        ON CONFLICT DO NOTHING;
        IF FOUND THEN
            INSERT INTO access_grant_log (action, scope_type, subject_id, role_key, reason)
            VALUES ('grant', 'platform', NEW.id, NEW.role, 'users.role');
        END IF;
    END IF;

    RETURN NULL;
END
$$;

CREATE TRIGGER users_access_sync
    AFTER INSERT OR UPDATE OF role
    ON users
    FOR EACH ROW
EXECUTE FUNCTION access_sync_user_role();

-- Dual write: event_managers (0 owner, 1 manager, 2 viewer) -> an event grant of the mapped role. There is one owner
-- grant per event: a role 0 manager who finds the owner grant taken by another user is stored as event_moderator (never
-- left without a grant), with a notice and a journal row of its own; when the owner leaves, the earliest remaining
-- role 0 manager is promoted to event_owner. access_version is bumped by the triggers of the grant tables below.
CREATE FUNCTION access_sync_event_manager() RETURNS trigger
    LANGUAGE plpgsql AS
$$
DECLARE
    old_key   text;
    new_key   text;
    new_why   text := 'event_managers';
    removed   text;
    successor uuid;
BEGIN
    IF TG_OP IN ('UPDATE', 'DELETE') THEN
        old_key := CASE OLD.role WHEN 0 THEN 'event_owner' WHEN 1 THEN 'event_moderator' ELSE 'event_observer' END;
    END IF;
    IF TG_OP IN ('INSERT', 'UPDATE') THEN
        new_key := CASE NEW.role WHEN 0 THEN 'event_owner' WHEN 1 THEN 'event_moderator' ELSE 'event_observer' END;
    END IF;
    IF TG_OP = 'UPDATE' AND OLD.event_id = NEW.event_id AND OLD.user_id = NEW.user_id AND old_key = new_key THEN
        RETURN NULL;
    END IF;

    IF old_key IS NOT NULL THEN
        DELETE
        FROM event_access_grants
        WHERE event_id = OLD.event_id
          AND subject_type = 'user'
          AND subject_id = OLD.user_id
          AND (role_key = old_key OR (old_key = 'event_owner' AND role_key = 'event_moderator'))
        RETURNING role_key INTO removed;
        -- A role 0 manager holds exactly one of the two: the owner grant, or the moderator grant of a second owner.
        IF removed IS NOT NULL THEN
            INSERT INTO access_grant_log (action, scope_type, event_id, subject_id, role_key, reason)
            VALUES ('revoke', 'event', OLD.event_id, OLD.user_id, removed, 'event_managers');

            IF removed = 'event_owner' THEN
                -- The owner left: the earliest other role 0 manager, stored as a moderator, takes the owner grant.
                SELECT em.user_id
                INTO successor
                FROM event_managers em
                         JOIN event_access_grants g ON g.event_id = em.event_id
                    AND g.subject_type = 'user'
                    AND g.subject_id = em.user_id
                    AND g.role_key = 'event_moderator'
                WHERE em.event_id = OLD.event_id
                  AND em.role = 0
                  AND em.user_id <> OLD.user_id
                ORDER BY em.created_at, em.user_id
                LIMIT 1;
                IF successor IS NOT NULL THEN
                    UPDATE event_access_grants
                    SET role_key = 'event_owner',
                        reason   = 'event_managers: promoted when the owner left'
                    WHERE event_id = OLD.event_id
                      AND subject_type = 'user'
                      AND subject_id = successor
                      AND role_key = 'event_moderator';
                    INSERT INTO access_grant_log (action, scope_type, event_id, subject_id, role_key, reason)
                    VALUES ('revoke', 'event', OLD.event_id, successor, 'event_moderator',
                            'event_managers: promoted when the owner left'),
                           ('grant', 'event', OLD.event_id, successor, 'event_owner',
                            'event_managers: promoted when the owner left');
                END IF;
            END IF;
        END IF;
    END IF;

    IF new_key IS NOT NULL THEN
        IF new_key = 'event_owner' AND EXISTS (SELECT 1
                                               FROM event_access_grants
                                               WHERE event_id = NEW.event_id
                                                 AND role_key = 'event_owner'
                                                 AND subject_id <> NEW.user_id) THEN
            new_key := 'event_moderator';
            new_why := 'event_managers: second owner stored as moderator';
            RAISE NOTICE 'event % already has an owner; user % is stored as event_moderator', NEW.event_id, NEW.user_id;
        END IF;
        INSERT INTO event_access_grants (event_id, subject_id, role_key, reason)
        VALUES (NEW.event_id, NEW.user_id, new_key, new_why)
        ON CONFLICT DO NOTHING;
        IF FOUND THEN
            INSERT INTO access_grant_log (action, scope_type, event_id, subject_id, role_key, reason)
            VALUES ('grant', 'event', NEW.event_id, NEW.user_id, new_key, new_why);
        END IF;
    END IF;
    RETURN NULL;
END
$$;

CREATE TRIGGER event_managers_access_sync
    AFTER INSERT OR UPDATE OR DELETE
    ON event_managers
    FOR EACH ROW
EXECUTE FUNCTION access_sync_event_manager();

-- Every change of a grant, whoever makes it (the mirrors above, an administrator, the grants API), invalidates the
-- caches of the user: access_version moves with the grant rows themselves.
CREATE FUNCTION access_bump_version() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF TG_OP IN ('UPDATE', 'DELETE') THEN
        UPDATE users SET access_version = access_version + 1 WHERE id = OLD.subject_id;
    END IF;
    IF TG_OP = 'INSERT' OR (TG_OP = 'UPDATE' AND NEW.subject_id IS DISTINCT FROM OLD.subject_id) THEN
        UPDATE users SET access_version = access_version + 1 WHERE id = NEW.subject_id;
    END IF;
    RETURN NULL;
END
$$;

CREATE TRIGGER access_grants_bump_version
    AFTER INSERT OR UPDATE OR DELETE
    ON access_grants
    FOR EACH ROW
EXECUTE FUNCTION access_bump_version();

CREATE TRIGGER event_access_grants_bump_version
    AFTER INSERT OR UPDATE OR DELETE
    ON event_access_grants
    FOR EACH ROW
EXECUTE FUNCTION access_bump_version();
