-- name: ListPlatformAccessGrants :many
-- The platform grants of a user (expired ones included: the evaluator drops them by the clock).
SELECT role_key, expires_at
FROM access_grants
WHERE subject_type = 'user'
  AND subject_id = $1;

-- name: ListEventAccessGrants :many
SELECT role_key, expires_at
FROM event_access_grants
WHERE subject_type = 'user'
  AND subject_id = sqlc.arg(subject_id)
  AND event_id = sqlc.arg(event_id);

-- name: ListUserEventAccessGrants :many
-- Every event grant of a user, for the events a key is held in (ScopesWith).
SELECT event_id, role_key, expires_at
FROM event_access_grants
WHERE subject_type = 'user'
  AND subject_id = $1;
