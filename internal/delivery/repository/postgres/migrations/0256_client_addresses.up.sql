-- The client's public address, kept 90 days (fixed retention, then erased by the retention job) and erased with the
-- account. Seen by the person (data export) and by the platform admin only: never by event staff.
-- Text, not inet: the value is already canonical and public-only (clientip.Public); an empty address is NULL.
ALTER TABLE admin_audit_log
    ADD COLUMN ip text;
ALTER TABLE challenge_attempts
    ADD COLUMN ip text;

CREATE INDEX admin_audit_log_ip_created_at_idx ON admin_audit_log (created_at) WHERE ip IS NOT NULL;
CREATE INDEX challenge_attempts_ip_created_at_idx ON challenge_attempts (created_at) WHERE ip IS NOT NULL;

-- Every password sign-in attempt, failed ones included. user_id is NULL when no account matched; the typed address
-- is never stored.
CREATE TABLE sign_in_attempts
(
    id         uuid PRIMARY KEY,
    user_id    uuid REFERENCES users (id) ON DELETE CASCADE,
    method     text        NOT NULL CHECK (method IN ('password', 'recovery-code')),
    outcome    text        NOT NULL CHECK (outcome IN ('success', 'invalid', 'locked', 'blocked')),
    ip         text,
    created_at timestamptz NOT NULL
);
CREATE INDEX sign_in_attempts_created_at_idx ON sign_in_attempts (created_at);
CREATE INDEX sign_in_attempts_user_idx ON sign_in_attempts (user_id, created_at DESC) WHERE user_id IS NOT NULL;
