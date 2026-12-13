-- The check that the subject of a grant exists now locks the subject row (FOR KEY SHARE), so a delete of the group or
-- the user cannot run between the check and the commit of the grant and leave a grant without a subject: the delete
-- waits for the grant's transaction, and its after-delete trigger then removes the committed grant.
CREATE OR REPLACE FUNCTION access_grant_subject_exists() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF NEW.subject_type = 'group' THEN
        PERFORM 1 FROM access_groups WHERE id = NEW.subject_id FOR KEY SHARE;
        IF NOT FOUND THEN
            RAISE foreign_key_violation USING MESSAGE = 'the group of the grant does not exist';
        END IF;
    ELSE
        PERFORM 1 FROM users WHERE id = NEW.subject_id FOR KEY SHARE;
        IF NOT FOUND THEN
            RAISE foreign_key_violation USING MESSAGE = 'the user of the grant does not exist';
        END IF;
    END IF;
    RETURN NEW;
END
$$;
