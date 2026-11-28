-- name: GetUserTOTP :one
SELECT *
FROM user_totp
WHERE user_id = $1;

-- name: StartUserTOTP :execrows
-- Stores a new setup that waits for its first code, replacing an older unconfirmed one. No row when the person already
-- has a confirmed authenticator app.
INSERT INTO user_totp (user_id, secret_ciphertext, created_at)
VALUES (sqlc.arg(user_id), sqlc.arg(secret_ciphertext), sqlc.arg(created_at))
ON CONFLICT (user_id) DO UPDATE
    SET secret_ciphertext = EXCLUDED.secret_ciphertext,
        created_at        = EXCLUDED.created_at,
        confirmed_at      = NULL,
        last_step         = NULL,
        failures          = 0,
        last_failure_at   = NULL,
        locked_until      = NULL
WHERE user_totp.confirmed_at IS NULL;

-- name: ConfirmUserTOTP :execrows
-- Confirms the setup that holds this very secret (not one started again meanwhile) with the step of its first code.
UPDATE user_totp
SET confirmed_at = sqlc.arg(confirmed_at)::timestamptz,
    last_step    = sqlc.arg(last_step)::bigint,
    failures        = 0,
    last_failure_at = NULL,
    locked_until    = NULL
WHERE user_id = sqlc.arg(user_id)
  AND confirmed_at IS NULL
  AND secret_ciphertext = sqlc.arg(secret_ciphertext);

-- name: UseUserTOTPStep :execrows
-- Takes the step of an accepted code. No row when that step or a later one was already used: the code is refused.
UPDATE user_totp
SET last_step    = sqlc.arg(step)::bigint,
    failures        = 0,
    last_failure_at = NULL,
    locked_until    = NULL
WHERE user_id = sqlc.arg(user_id)
  AND confirmed_at IS NOT NULL
  AND (last_step IS NULL OR last_step < sqlc.arg(step)::bigint);

-- name: ReserveUserTOTPAttempt :one
-- Reserves one code check before the code is compared: counted up front, in one statement that reads the latest row
-- (parallel guesses cannot all pass a lockout that is read first and counted later). No row while the checks are
-- locked. The count starts again only when both the last check and the end of the last lock are older than
-- window_secs (longer than the longest lock): a guesser who stopped does not keep the owner locked for good, and one who
-- guesses each time a lock ends never falls back to the shortest lock. The count is capped so it cannot overflow. The max_failures-th check locks the checks for
-- lock_base_secs, doubling with every further check (the exponent capped at 20) up to lock_max_secs; a right code
-- resets all of it (UseUserTOTPStep, ConfirmUserTOTP).
UPDATE user_totp
SET failures        = (CASE
                           WHEN last_failure_at IS NULL OR
                                GREATEST(last_failure_at, locked_until) < sqlc.arg(now)::timestamptz - make_interval(secs => sqlc.arg(window_secs)::float8)
                               THEN 0
                           ELSE LEAST(failures, 1000000) END) + 1,
    locked_until    = CASE
                          WHEN (CASE
                           WHEN last_failure_at IS NULL OR
                                GREATEST(last_failure_at, locked_until) < sqlc.arg(now)::timestamptz - make_interval(secs => sqlc.arg(window_secs)::float8)
                               THEN 0
                           ELSE LEAST(failures, 1000000) END) + 1 >= sqlc.arg(max_failures)::integer THEN
                              sqlc.arg(now)::timestamptz + make_interval(secs => LEAST(sqlc.arg(lock_max_secs)::float8,
                                  sqlc.arg(lock_base_secs)::float8 *
                                  power(2, LEAST((CASE
                           WHEN last_failure_at IS NULL OR
                                GREATEST(last_failure_at, locked_until) < sqlc.arg(now)::timestamptz - make_interval(secs => sqlc.arg(window_secs)::float8)
                               THEN 0
                           ELSE LEAST(failures, 1000000) END) + 1 - sqlc.arg(max_failures)::integer, 20))))
                          ELSE locked_until END,
    last_failure_at = sqlc.arg(now)::timestamptz
WHERE user_id = sqlc.arg(user_id)
  AND (locked_until IS NULL OR locked_until <= sqlc.arg(now)::timestamptz)
RETURNING failures;

-- name: RefundUserTOTPAttempt :exec
-- Gives a reserved attempt back (a right code of a step already used is no guess); a lock that attempt set goes too.
UPDATE user_totp
SET failures     = GREATEST(failures - 1, 0),
    locked_until = CASE WHEN failures - 1 < sqlc.arg(max_failures)::integer THEN NULL ELSE locked_until END
WHERE user_id = sqlc.arg(user_id);

-- name: ResealUserTOTP :execrows
-- The same secret sealed under the current platform key; nothing when the row changed meanwhile.
UPDATE user_totp
SET secret_ciphertext = sqlc.arg(secret_ciphertext)
WHERE user_id = sqlc.arg(user_id)
  AND secret_ciphertext = sqlc.arg(old_ciphertext);

-- name: DeleteUserTOTP :execrows
DELETE
FROM user_totp
WHERE user_id = sqlc.arg(user_id)
  AND (sqlc.arg(confirmed_only)::boolean = false OR confirmed_at IS NOT NULL);

-- name: ReplaceUserRecoveryCodes :execrows
-- The new codes replace every old one, used or not, in one statement.
WITH gone AS (DELETE FROM user_recovery_codes WHERE user_recovery_codes.user_id = sqlc.arg(user_id))
INSERT
INTO user_recovery_codes (user_id, code_hash, created_at)
SELECT sqlc.arg(user_id), h, sqlc.arg(created_at)
FROM unnest(sqlc.arg(code_hashes)::bytea[]) AS h;

-- name: UseUserRecoveryCode :execrows
-- Takes an unused code once: no row for an unknown or used code. The hashes are the code under every key of the
-- platform keyring (a rotation keeps the codes working).
UPDATE user_recovery_codes
SET used_at = sqlc.arg(used_at)::timestamptz
WHERE user_id = sqlc.arg(user_id)
  AND code_hash = ANY (sqlc.arg(code_hashes)::bytea[])
  AND used_at IS NULL;

-- name: CountUnusedUserRecoveryCodes :one
SELECT count(*)
FROM user_recovery_codes
WHERE user_id = $1
  AND used_at IS NULL;

-- name: DeleteUserRecoveryCodes :execrows
DELETE
FROM user_recovery_codes
WHERE user_id = $1;

-- name: CountUserFactorPasskeys :one
-- The passkeys that count as a second factor: registered with user verification and not marked compromised.
SELECT count(*)
FROM user_passkeys
WHERE user_id = $1
  AND user_verified
  AND compromised_at IS NULL;

-- name: SetSessionStepUp :execrows
UPDATE sessions
SET step_up_at     = sqlc.arg(step_up_at)::timestamptz,
    step_up_method = sqlc.arg(step_up_method)::text
WHERE id = sqlc.arg(id)
  AND user_id = sqlc.arg(user_id);

-- name: ClearUserStepUps :execrows
-- Forgets the step-ups of every session of the person (a factor or the password changed).
UPDATE sessions
SET step_up_at     = NULL,
    step_up_method = NULL
WHERE user_id = $1
  AND step_up_at IS NOT NULL;

-- name: LockUserForFactorChange :one
-- Serializes the factor changes of one person (the last-factor guard and its write are one decision).
SELECT id
FROM users
WHERE id = $1
FOR UPDATE;

-- name: UserTOTPExists :one
SELECT EXISTS (SELECT 1 FROM user_totp) AS present;

-- name: GetSessionStepUp :one
SELECT step_up_at, step_up_method
FROM sessions
WHERE id = $1;

-- name: InsertFactorJournal :exec
INSERT INTO factor_journal (user_id, action, at, reason)
VALUES (sqlc.arg(user_id), sqlc.arg(action), sqlc.arg(at), sqlc.arg(reason));

-- name: PutSecondFactorPending :execrows
-- Holds the first factor of the person for the confirmation from the mailbox, replacing an older one. The mail counter
-- and the time of the last mail belong to the person, not to the row: while the older pending factor has not expired,
-- a restart carries them over (this very mail counts) and is refused (no row) when the last mail is newer than
-- sent_not_after or max_sends mails went already; only an expired one starts the count again.
INSERT INTO second_factor_pending (user_id, session_id, kind, payload, token_hash, created_at, expires_at, last_sent_at, sends)
VALUES (sqlc.arg(user_id), sqlc.arg(session_id), sqlc.arg(kind), sqlc.arg(payload), sqlc.arg(token_hash), sqlc.arg(now)::timestamptz, sqlc.arg(expires_at), sqlc.arg(now)::timestamptz, 1)
ON CONFLICT (user_id) DO UPDATE
    SET session_id   = EXCLUDED.session_id,
        kind         = EXCLUDED.kind,
        payload      = EXCLUDED.payload,
        token_hash   = EXCLUDED.token_hash,
        created_at   = EXCLUDED.created_at,
        expires_at   = EXCLUDED.expires_at,
        last_sent_at = EXCLUDED.last_sent_at,
        sends        = CASE WHEN second_factor_pending.expires_at > sqlc.arg(now)::timestamptz
                                THEN second_factor_pending.sends + 1 ELSE 1 END
WHERE second_factor_pending.expires_at <= sqlc.arg(now)::timestamptz
   OR (second_factor_pending.sends < sqlc.arg(max_sends)::integer
    AND second_factor_pending.last_sent_at <= sqlc.arg(sent_not_after)::timestamptz);

-- name: CountSecondFactorStart :execrows
-- Counts one start of the enrolment of a first factor in the hour of the person. No row when max_starts starts were
-- made already in the window that is still open (window_secs long).
INSERT INTO second_factor_starts (user_id, window_start, starts)
VALUES (sqlc.arg(user_id), sqlc.arg(now)::timestamptz, 1)
ON CONFLICT (user_id) DO UPDATE
    SET window_start = CASE WHEN second_factor_starts.window_start <= sqlc.arg(now)::timestamptz - make_interval(secs => sqlc.arg(window_secs)::float8)
                                THEN sqlc.arg(now)::timestamptz ELSE second_factor_starts.window_start END,
        starts       = CASE WHEN second_factor_starts.window_start <= sqlc.arg(now)::timestamptz - make_interval(secs => sqlc.arg(window_secs)::float8)
                                THEN 1 ELSE second_factor_starts.starts + 1 END
WHERE second_factor_starts.window_start <= sqlc.arg(now)::timestamptz - make_interval(secs => sqlc.arg(window_secs)::float8)
   OR second_factor_starts.starts < sqlc.arg(max_starts)::integer;

-- name: GetSecondFactorStarts :one
SELECT *
FROM second_factor_starts
WHERE user_id = $1;

-- name: GetSecondFactorPending :one
SELECT *
FROM second_factor_pending
WHERE user_id = $1;

-- name: ClaimSecondFactorPending :one
-- Takes the pending factor for good (single use): only for the session and the token it was made for, and while it lives.
DELETE
FROM second_factor_pending
WHERE user_id = sqlc.arg(user_id)
  AND session_id = sqlc.arg(session_id)
  AND token_hash = sqlc.arg(token_hash)
  AND expires_at > sqlc.arg(now)
RETURNING *;

-- name: RenewSecondFactorPending :execrows
-- A new link for the same pending factor: a new token, a new lifetime, one more mail counted.
UPDATE second_factor_pending
SET token_hash   = sqlc.arg(token_hash),
    expires_at   = sqlc.arg(expires_at),
    last_sent_at = sqlc.arg(now),
    sends        = sends + 1
WHERE user_id = sqlc.arg(user_id)
  AND session_id = sqlc.arg(session_id)
  AND last_sent_at <= sqlc.arg(sent_not_after)
  AND sends < sqlc.arg(max_sends)::integer;

-- name: DeleteSecondFactorPending :exec
DELETE
FROM second_factor_pending
WHERE user_id = $1;
