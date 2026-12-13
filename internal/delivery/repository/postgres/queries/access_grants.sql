-- name: ListPlatformAccessGrants :many
-- The platform grants of a user, their own and those of the groups they are in (an archived group grants nothing).
-- Expired ones are included: the evaluator drops them by the clock.
SELECT u.role_key, u.expires_at
FROM access_grants u
WHERE u.subject_type = 'user'
  AND u.subject_id = $1
UNION ALL
SELECT g.role_key, g.expires_at
FROM access_grants g
         JOIN access_group_members m ON m.group_id = g.subject_id AND m.user_id = $1
         JOIN access_groups ag ON ag.id = g.subject_id AND ag.archived_at IS NULL
WHERE g.subject_type = 'group';

-- name: ListEventAccessGrants :many
SELECT u.role_key, u.expires_at
FROM event_access_grants u
WHERE u.subject_type = 'user'
  AND u.subject_id = sqlc.arg(subject_id)
  AND u.event_id = sqlc.arg(event_id)
UNION ALL
SELECT g.role_key, g.expires_at
FROM event_access_grants g
         JOIN access_group_members m ON m.group_id = g.subject_id AND m.user_id = sqlc.arg(subject_id)
         JOIN access_groups ag ON ag.id = g.subject_id AND ag.archived_at IS NULL
WHERE g.subject_type = 'group'
  AND g.event_id = sqlc.arg(event_id);

-- name: ListUserEventAccessGrants :many
-- Every event grant of a user, their own and those of their groups, for the events a key is held in (ScopesWith).
SELECT u.event_id, u.role_key, u.expires_at
FROM event_access_grants u
WHERE u.subject_type = 'user'
  AND u.subject_id = $1
UNION ALL
SELECT g.event_id, g.role_key, g.expires_at
FROM event_access_grants g
         JOIN access_group_members m ON m.group_id = g.subject_id AND m.user_id = $1
         JOIN access_groups ag ON ag.id = g.subject_id AND ag.archived_at IS NULL
WHERE g.subject_type = 'group';
