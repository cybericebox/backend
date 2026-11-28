-- Access groups (access-control spec §5.1, §8, Q17; plan P9): a named set of people that is granted built-in roles,
-- at the platform or at one event, like a person. A member holds the grants of the group while the group is not
-- archived. Custom event roles do not exist: a group holds built-in roles only (the application checks the names).
-- Both grant tables now take a user or a group as the subject. The subject has no foreign key any more (it points to
-- two tables): a trigger checks that the subject exists, and the deletion of a user or a group removes its grants.
-- Every change that moves what a user holds bumps users.access_version of that user: of a member for a membership
-- change, of every member for a change of the grants or the archiving of the group.

CREATE TABLE access_groups
(
    id          uuid PRIMARY KEY     DEFAULT gen_random_uuid(),
    name        text        NOT NULL CHECK (btrim(name) <> '' AND char_length(name) <= 120),
    description text        NOT NULL DEFAULT '' CHECK (char_length(description) <= 1000),
    created_by  uuid REFERENCES users (id) ON DELETE SET NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    archived_at timestamptz
);

-- The name is unique among the groups that are not archived (compared without case).
CREATE UNIQUE INDEX access_groups_name_idx ON access_groups (lower(btrim(name))) WHERE archived_at IS NULL;

CREATE TABLE access_group_members
(
    group_id uuid        NOT NULL REFERENCES access_groups (id) ON DELETE CASCADE,
    user_id  uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    added_by uuid REFERENCES users (id) ON DELETE SET NULL,
    added_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (group_id, user_id)
);

CREATE INDEX access_group_members_user_idx ON access_group_members (user_id);

-- Grants to a group.
ALTER TABLE access_grants
    DROP CONSTRAINT access_grants_subject_id_fkey,
    DROP CONSTRAINT access_grants_subject_type_check,
    ADD CONSTRAINT access_grants_subject_type_check CHECK (subject_type IN ('user', 'group'));

ALTER TABLE event_access_grants
    DROP CONSTRAINT event_access_grants_subject_id_fkey,
    DROP CONSTRAINT event_access_grants_subject_type_check,
    ADD CONSTRAINT event_access_grants_subject_type_check CHECK (subject_type IN ('user', 'group')),
    -- Ownership is one person (spec §5.1): never granted to a group.
    ADD CONSTRAINT event_access_grants_owner_is_user_check CHECK (subject_type = 'user' OR role_key <> 'event_owner');

CREATE INDEX access_grants_subject_idx ON access_grants (subject_id);

CREATE FUNCTION access_grant_subject_exists() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF NEW.subject_type = 'group' THEN
        IF NOT EXISTS (SELECT 1 FROM access_groups WHERE id = NEW.subject_id) THEN
            RAISE foreign_key_violation USING MESSAGE = 'the group of the grant does not exist';
        END IF;
    ELSIF NOT EXISTS (SELECT 1 FROM users WHERE id = NEW.subject_id) THEN
        RAISE foreign_key_violation USING MESSAGE = 'the user of the grant does not exist';
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER access_grants_subject_exists
    BEFORE INSERT OR UPDATE OF subject_type, subject_id
    ON access_grants
    FOR EACH ROW
EXECUTE FUNCTION access_grant_subject_exists();

CREATE TRIGGER event_access_grants_subject_exists
    BEFORE INSERT OR UPDATE OF subject_type, subject_id
    ON event_access_grants
    FOR EACH ROW
EXECUTE FUNCTION access_grant_subject_exists();

-- What the foreign key did: a deleted user or group takes its grants with it.
CREATE FUNCTION access_subject_deleted() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    DELETE FROM access_grants WHERE subject_type = TG_ARGV[0] AND subject_id = OLD.id;
    DELETE FROM event_access_grants WHERE subject_type = TG_ARGV[0] AND subject_id = OLD.id;
    RETURN NULL;
END
$$;

CREATE TRIGGER users_access_subject_deleted
    AFTER DELETE
    ON users
    FOR EACH ROW
EXECUTE FUNCTION access_subject_deleted('user');

CREATE TRIGGER access_groups_access_subject_deleted
    AFTER DELETE
    ON access_groups
    FOR EACH ROW
EXECUTE FUNCTION access_subject_deleted('group');

-- Bump access_version of everyone the subject reaches: the user, or every member of the group.
CREATE FUNCTION access_bump_subject(p_type text, p_id uuid) RETURNS void
    LANGUAGE plpgsql AS
$$
BEGIN
    IF p_type = 'group' THEN
        UPDATE users
        SET access_version = access_version + 1
        WHERE id IN (SELECT m.user_id FROM access_group_members m WHERE m.group_id = p_id);
    ELSE
        UPDATE users SET access_version = access_version + 1 WHERE id = p_id;
    END IF;
END
$$;

CREATE OR REPLACE FUNCTION access_bump_version() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF TG_OP IN ('UPDATE', 'DELETE') THEN
        PERFORM access_bump_subject(OLD.subject_type, OLD.subject_id);
    END IF;
    IF TG_OP = 'INSERT'
        OR (TG_OP = 'UPDATE' AND (NEW.subject_id IS DISTINCT FROM OLD.subject_id
            OR NEW.subject_type IS DISTINCT FROM OLD.subject_type)) THEN
        PERFORM access_bump_subject(NEW.subject_type, NEW.subject_id);
    END IF;
    RETURN NULL;
END
$$;

-- A member joins or leaves: the grants of the group start or stop reaching them.
CREATE FUNCTION access_group_member_bump() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF TG_OP = 'DELETE' THEN
        UPDATE users SET access_version = access_version + 1 WHERE id = OLD.user_id;
    ELSE
        UPDATE users SET access_version = access_version + 1 WHERE id = NEW.user_id;
    END IF;
    RETURN NULL;
END
$$;

CREATE TRIGGER access_group_members_bump_version
    AFTER INSERT OR DELETE
    ON access_group_members
    FOR EACH ROW
EXECUTE FUNCTION access_group_member_bump();

-- Archiving or restoring a group moves what every member holds.
CREATE FUNCTION access_group_archive_bump() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF NEW.archived_at IS DISTINCT FROM OLD.archived_at THEN
        PERFORM access_bump_subject('group', NEW.id);
    END IF;
    RETURN NULL;
END
$$;

CREATE TRIGGER access_groups_bump_version
    AFTER UPDATE OF archived_at
    ON access_groups
    FOR EACH ROW
EXECUTE FUNCTION access_group_archive_bump();

-- The journal: group and membership changes, with the group and the person they concern.
ALTER TABLE access_grant_log
    DROP CONSTRAINT access_grant_log_action_check,
    ADD CONSTRAINT access_grant_log_action_check CHECK (action IN ('grant', 'revoke', 'group.create', 'group.update',
                                                                   'group.archive', 'member.add', 'member.remove')),
    ADD COLUMN subject_type text NOT NULL DEFAULT 'user' CHECK (subject_type IN ('user', 'group')),
    ADD COLUMN group_id uuid,
    ALTER COLUMN role_key SET DEFAULT '';

CREATE INDEX access_grant_log_group_idx ON access_grant_log (group_id, at) WHERE group_id IS NOT NULL;
