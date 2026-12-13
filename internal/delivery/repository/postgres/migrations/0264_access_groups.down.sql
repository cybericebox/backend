DROP INDEX IF EXISTS access_grant_log_group_idx;
DELETE FROM access_grant_log WHERE action NOT IN ('grant', 'revoke') OR subject_type = 'group';
ALTER TABLE access_grant_log
    DROP CONSTRAINT access_grant_log_action_check,
    ADD CONSTRAINT access_grant_log_action_check CHECK (action IN ('grant', 'revoke')),
    DROP COLUMN group_id,
    DROP COLUMN subject_type,
    ALTER COLUMN role_key DROP DEFAULT;

DROP TRIGGER IF EXISTS access_groups_bump_version ON access_groups;
DROP FUNCTION IF EXISTS access_group_archive_bump();
DROP TRIGGER IF EXISTS access_group_members_bump_version ON access_group_members;
DROP FUNCTION IF EXISTS access_group_member_bump();

DELETE FROM access_grants WHERE subject_type = 'group';
DELETE FROM event_access_grants WHERE subject_type = 'group';

CREATE OR REPLACE FUNCTION access_bump_version() RETURNS trigger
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

DROP FUNCTION IF EXISTS access_bump_subject(text, uuid);
DROP TRIGGER IF EXISTS access_groups_access_subject_deleted ON access_groups;
DROP TRIGGER IF EXISTS users_access_subject_deleted ON users;
DROP FUNCTION IF EXISTS access_subject_deleted();
DROP TRIGGER IF EXISTS event_access_grants_subject_exists ON event_access_grants;
DROP TRIGGER IF EXISTS access_grants_subject_exists ON access_grants;
DROP FUNCTION IF EXISTS access_grant_subject_exists();

DROP INDEX IF EXISTS access_grants_subject_idx;
ALTER TABLE event_access_grants
    DROP CONSTRAINT event_access_grants_owner_is_user_check,
    DROP CONSTRAINT event_access_grants_subject_type_check,
    ADD CONSTRAINT event_access_grants_subject_type_check CHECK (subject_type = 'user'),
    ADD CONSTRAINT event_access_grants_subject_id_fkey FOREIGN KEY (subject_id) REFERENCES users (id) ON DELETE CASCADE;
ALTER TABLE access_grants
    DROP CONSTRAINT access_grants_subject_type_check,
    ADD CONSTRAINT access_grants_subject_type_check CHECK (subject_type = 'user'),
    ADD CONSTRAINT access_grants_subject_id_fkey FOREIGN KEY (subject_id) REFERENCES users (id) ON DELETE CASCADE;

DROP TABLE IF EXISTS access_group_members;
DROP TABLE IF EXISTS access_groups;
