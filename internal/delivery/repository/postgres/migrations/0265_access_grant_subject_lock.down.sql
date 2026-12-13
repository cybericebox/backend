CREATE OR REPLACE FUNCTION access_grant_subject_exists() RETURNS trigger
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
