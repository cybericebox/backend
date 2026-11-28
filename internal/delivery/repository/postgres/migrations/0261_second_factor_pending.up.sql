-- The first second factor of a platform super administrator waits here for the confirmation from the mailbox of the
-- account: the authenticator code or the passkey was proven, but the factor counts only after the one-time link sent to
-- the account's address is followed on the same session. One row per person (a newer enrolment replaces it).
-- payload holds what the confirmation applies (the sealed authenticator secret and its time step, or the passkey
-- record); token_hash is the SHA-256 of the link's token, which is never stored. sends counts the mails of this row
-- (the resend limit), last_sent_at spaces them.
CREATE TABLE second_factor_pending
(
    user_id      uuid PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    session_id   uuid        NOT NULL,
    kind         text        NOT NULL CHECK (kind IN ('totp', 'passkey')),
    payload      jsonb       NOT NULL,
    token_hash   text        NOT NULL,
    created_at   timestamptz NOT NULL,
    expires_at   timestamptz NOT NULL,
    last_sent_at timestamptz NOT NULL,
    sends        integer     NOT NULL DEFAULT 1
);
