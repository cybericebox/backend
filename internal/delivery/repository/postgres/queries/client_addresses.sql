-- name: CreateSignInAttempt :exec
INSERT INTO sign_in_attempts (id, user_id, method, outcome, ip, created_at)
VALUES (sqlc.arg(id), sqlc.narg(user_id), sqlc.arg(method), sqlc.arg(outcome), sqlc.narg(ip), sqlc.arg(created_at));

-- name: ListUserSignInAttempts :many
SELECT method, outcome, ip, created_at
FROM sign_in_attempts
WHERE user_id = sqlc.arg(user_id)::uuid
ORDER BY created_at, id;

-- name: ExportUserAdminAuditAddresses :many
SELECT created_at, method, route, ip
FROM admin_audit_log
WHERE actor_id = sqlc.arg(user_id) AND ip IS NOT NULL
ORDER BY created_at, id;

-- name: EraseAdminAuditAddresses :execrows
-- The journal entry stays; only the address goes once it is older than the period.
UPDATE admin_audit_log
SET ip = NULL
WHERE id IN (SELECT a.id
             FROM admin_audit_log a
             WHERE a.ip IS NOT NULL AND a.created_at < sqlc.arg(created_before)
             ORDER BY a.created_at, a.id
             LIMIT sqlc.arg(batch_size)
             FOR UPDATE SKIP LOCKED);

-- name: EraseChallengeAttemptAddresses :execrows
-- The attempt stays (it is scoring evidence); only the address goes once it is older than the period.
UPDATE challenge_attempts
SET ip = NULL
WHERE id IN (SELECT a.id
             FROM challenge_attempts a
             WHERE a.ip IS NOT NULL AND a.created_at < sqlc.arg(created_before)
             ORDER BY a.created_at, a.id
             LIMIT sqlc.arg(batch_size)
             FOR UPDATE SKIP LOCKED);

-- name: PurgeSignInAttempts :execrows
DELETE FROM sign_in_attempts
WHERE id IN (SELECT a.id
             FROM sign_in_attempts a
             WHERE a.created_at < sqlc.arg(created_before)
             ORDER BY a.created_at, a.id
             LIMIT sqlc.arg(batch_size)
             FOR UPDATE SKIP LOCKED);
