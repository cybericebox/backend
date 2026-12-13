-- name: CreateAccessGroup :one
INSERT INTO access_groups (name, description, created_by)
VALUES (sqlc.arg(name), sqlc.arg(description), sqlc.narg(created_by))
RETURNING id, name, description, created_by, created_at, updated_at, archived_at, 0::bigint AS member_count;

-- name: GetAccessGroup :one
SELECT g.id, g.name, g.description, g.created_by, g.created_at, g.updated_at, g.archived_at,
       (SELECT count(*) FROM access_group_members m WHERE m.group_id = g.id)::bigint AS member_count
FROM access_groups g
WHERE g.id = $1;

-- name: LockAccessGroup :one
-- Serialises the changes of one group (its members, its grants, its archiving).
SELECT id, archived_at
FROM access_groups
WHERE id = $1
FOR UPDATE;

-- name: ListAccessGroups :many
SELECT g.id, g.name, g.description, g.created_by, g.created_at, g.updated_at, g.archived_at,
       (SELECT count(*) FROM access_group_members m WHERE m.group_id = g.id)::bigint AS member_count
FROM access_groups g
WHERE (sqlc.arg(include_archived)::boolean OR g.archived_at IS NULL)
ORDER BY lower(g.name), g.id
LIMIT 500;

-- name: UpdateAccessGroup :one
UPDATE access_groups
SET name = sqlc.arg(name), description = sqlc.arg(description), updated_at = now()
WHERE id = sqlc.arg(id)
  AND archived_at IS NULL
RETURNING id, name, description, created_by, created_at, updated_at, archived_at,
    (SELECT count(*) FROM access_group_members m WHERE m.group_id = access_groups.id)::bigint AS member_count;

-- name: ArchiveAccessGroup :execrows
UPDATE access_groups
SET archived_at = now(), updated_at = now()
WHERE id = $1
  AND archived_at IS NULL;

-- name: ListAccessGroupMembers :many
SELECT m.user_id, u.email, u.first_name, u.last_name, m.added_by, m.added_at
FROM access_group_members m
         JOIN users u ON u.id = m.user_id
WHERE m.group_id = $1
ORDER BY m.added_at, m.user_id
LIMIT 5000;

-- name: IsAccessGroupMember :one
SELECT EXISTS (SELECT 1 FROM access_group_members WHERE group_id = $1 AND user_id = $2)::boolean;

-- name: AddAccessGroupMember :execrows
INSERT INTO access_group_members (group_id, user_id, added_by)
VALUES (sqlc.arg(group_id), sqlc.arg(user_id), sqlc.narg(added_by))
ON CONFLICT DO NOTHING;

-- name: RemoveAccessGroupMember :execrows
DELETE
FROM access_group_members
WHERE group_id = $1
  AND user_id = $2;

-- name: ListAccessGroupGrants :many
-- Every grant of a group, platform and event, newest first.
SELECT p.id, 'platform'::text AS scope_type, NULL::uuid AS event_id, p.role_key, p.granted_by, p.granted_at, p.expires_at, p.reason
FROM access_grants p
WHERE p.subject_type = 'group'
  AND p.subject_id = $1
UNION ALL
SELECT e.id, 'event'::text, e.event_id, e.role_key, e.granted_by, e.granted_at, e.expires_at, e.reason
FROM event_access_grants e
WHERE e.subject_type = 'group'
  AND e.subject_id = $1
ORDER BY granted_at DESC, id;

-- name: InsertGroupPlatformGrant :one
INSERT INTO access_grants (subject_type, subject_id, role_key, granted_by, expires_at, reason)
VALUES ('group', sqlc.arg(group_id), sqlc.arg(role_key), sqlc.narg(granted_by), sqlc.narg(expires_at), sqlc.arg(reason))
ON CONFLICT (subject_type, subject_id, role_key) DO UPDATE SET expires_at = EXCLUDED.expires_at,
                                                               reason     = EXCLUDED.reason,
                                                               granted_by = EXCLUDED.granted_by,
                                                               granted_at = now()
RETURNING id;

-- name: InsertGroupEventGrant :one
INSERT INTO event_access_grants (event_id, subject_type, subject_id, role_key, granted_by, expires_at, reason)
VALUES (sqlc.arg(event_id), 'group', sqlc.arg(group_id), sqlc.arg(role_key), sqlc.narg(granted_by), sqlc.narg(expires_at),
        sqlc.arg(reason))
ON CONFLICT (event_id, subject_type, subject_id, role_key) DO UPDATE SET expires_at = EXCLUDED.expires_at,
                                                                         reason     = EXCLUDED.reason,
                                                                         granted_by = EXCLUDED.granted_by,
                                                                         granted_at = now()
RETURNING id;

-- name: DeleteGroupPlatformGrant :one
DELETE
FROM access_grants
WHERE id = sqlc.arg(id)
  AND subject_type = 'group'
  AND subject_id = sqlc.arg(group_id)
RETURNING role_key;

-- name: DeleteGroupEventGrant :one
DELETE
FROM event_access_grants
WHERE id = sqlc.arg(id)
  AND subject_type = 'group'
  AND subject_id = sqlc.arg(group_id)
RETURNING event_id, role_key;

-- name: ListLiveAccessGroupGrants :many
-- The grants of a group that reach its members now: platform (event_id NULL) and event.
SELECT NULL::uuid AS event_id, p.role_key
FROM access_grants p
WHERE p.subject_type = 'group'
  AND p.subject_id = $1
  AND (p.expires_at IS NULL OR p.expires_at > now())
UNION ALL
SELECT e.event_id, e.role_key
FROM event_access_grants e
WHERE e.subject_type = 'group'
  AND e.subject_id = $1
  AND (e.expires_at IS NULL OR e.expires_at > now());

-- name: ListGroupMemberParticipants :many
-- Members of a group who are approved participants of an event: staff cannot compete (spec §5.1).
SELECT p.user_id
FROM access_group_members m
         JOIN event_participants p ON p.user_id = m.user_id AND p.event_id = sqlc.arg(event_id)
WHERE m.group_id = sqlc.arg(group_id)
  AND p.status = 2
LIMIT 50;

-- name: IsApprovedParticipant :one
SELECT EXISTS (SELECT 1 FROM event_participants WHERE event_id = $1 AND user_id = $2 AND status = 2)::boolean;

-- name: ListGroupsOfUser :many
SELECT g.id, g.name
FROM access_group_members m
         JOIN access_groups g ON g.id = m.group_id
WHERE m.user_id = $1
  AND g.archived_at IS NULL
ORDER BY lower(g.name);

-- name: AccessEventExists :one
SELECT EXISTS (SELECT 1 FROM events WHERE id = $1)::boolean;

-- name: AccessUserRole :one
-- The stored role of an active person (no row: not found or cannot hold access).
SELECT role::text AS role FROM users WHERE id = $1 AND status = 'active' AND deleted_at IS NULL;

-- name: AccessUserStoredRole :one
-- The stored role of a person whatever their status (a blocked person still holds their role).
SELECT role::text AS role FROM users WHERE id = $1;

-- name: LockEventUserAccess :exec
-- Serialises, for one person at one event, the grant of staff access (to the person or through a group) and the
-- approval of the person as a participant: staff never take part (spec §5.1), and without the lock two transactions
-- that each see the other side absent could both commit (write skew). Held to the end of the transaction.
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg(event_id)::uuid::text || ':' || sqlc.arg(user_id)::uuid::text, 0));

-- name: InsertAccessGroupLog :exec
INSERT INTO access_grant_log (actor_id, action, scope_type, event_id, subject_type, subject_id, group_id, role_key, reason)
VALUES (sqlc.narg(actor_id), sqlc.arg(action), sqlc.arg(scope_type), sqlc.narg(event_id), sqlc.arg(subject_type),
        sqlc.arg(subject_id), sqlc.narg(group_id), sqlc.arg(role_key), sqlc.arg(reason));

-- name: HasLiveEventAccessGrant :one
-- Whether a person holds any live staff grant at an event, their own or through a group that is not archived. An
-- event grant is staff by definition: staff run the event and do not compete in it.
SELECT (EXISTS (SELECT 1
                FROM event_access_grants g
                WHERE g.event_id = sqlc.arg(event_id)
                  AND g.subject_type = 'user'
                  AND g.subject_id = sqlc.arg(user_id)
                  AND (g.expires_at IS NULL OR g.expires_at > now()))
    OR EXISTS (SELECT 1
               FROM event_access_grants g
                        JOIN access_group_members m ON m.group_id = g.subject_id AND m.user_id = sqlc.arg(user_id)
                        JOIN access_groups ag ON ag.id = g.subject_id AND ag.archived_at IS NULL
               WHERE g.event_id = sqlc.arg(event_id)
                 AND g.subject_type = 'group'
                 AND (g.expires_at IS NULL OR g.expires_at > now())))::boolean AS held;
