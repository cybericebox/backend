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

-- name: UpsertLabClientAddresses :exec
-- The addresses the laboratory saw participants at (web, console, vpn). sightings is [{user_id,surface,address,first_ms,last_ms}],
-- one entry per (user, surface, address); the event and the team are the context of the whole call. A repeat only widens the
-- seen interval, so a page that is read twice counts once. A person whose personal data is gone (or who is unknown) is skipped.
INSERT INTO lab_client_addresses (user_id, surface, address, event_id, event_team_id, first_seen_at, last_seen_at)
SELECT u.id,
       x ->> 'surface',
       x ->> 'address',
       sqlc.narg(event_id)::uuid,
       sqlc.narg(event_team_id)::uuid,
       to_timestamp((x ->> 'first_ms')::bigint / 1000.0),
       to_timestamp((x ->> 'last_ms')::bigint / 1000.0)
FROM jsonb_array_elements(sqlc.arg(sightings)::jsonb) AS x
         JOIN users u ON u.id = (x ->> 'user_id')::uuid AND u.personal_data_purged_at IS NULL
ON CONFLICT (user_id, surface, address, event_id, event_team_id) DO UPDATE
    SET first_seen_at = LEAST(lab_client_addresses.first_seen_at, EXCLUDED.first_seen_at),
        last_seen_at  = GREATEST(lab_client_addresses.last_seen_at, EXCLUDED.last_seen_at);

-- name: ExportUserLabClientAddresses :many
SELECT a.surface,
       a.address,
       a.event_id,
       COALESCE(e.name, '')::text AS event_name,
       COALESCE(t.name, '')::text AS team_name,
       a.first_seen_at,
       a.last_seen_at
FROM lab_client_addresses a
         LEFT JOIN events e ON e.id = a.event_id
         LEFT JOIN event_teams t ON t.id = a.event_team_id
WHERE a.user_id = sqlc.arg(user_id)::uuid
ORDER BY a.first_seen_at, a.surface, a.address;

-- name: PurgeLabClientAddresses :execrows
DELETE FROM lab_client_addresses
WHERE ctid IN (SELECT a.ctid
               FROM lab_client_addresses a
               WHERE a.last_seen_at < sqlc.arg(seen_before)
               ORDER BY a.last_seen_at
               LIMIT sqlc.arg(batch_size)
               FOR UPDATE SKIP LOCKED);

-- name: ListLabClientAddressesForAdmin :many
-- The platform admin's view of one person's lab client addresses (the same table as the person's export).
SELECT a.surface,
       a.address,
       a.event_id,
       COALESCE(e.name, '')::text AS event_name,
       COALESCE(t.name, '')::text AS team_name,
       a.first_seen_at,
       a.last_seen_at
FROM lab_client_addresses a
         LEFT JOIN events e ON e.id = a.event_id
         LEFT JOIN event_teams t ON t.id = a.event_team_id
WHERE a.user_id = sqlc.arg(user_id)::uuid
  AND (sqlc.narg(surface)::text IS NULL OR a.surface = sqlc.narg(surface)::text)
  AND (sqlc.narg(from_at)::timestamptz IS NULL OR a.last_seen_at >= sqlc.narg(from_at)::timestamptz)
  AND (sqlc.narg(to_at)::timestamptz IS NULL OR a.first_seen_at <= sqlc.narg(to_at)::timestamptz)
ORDER BY a.last_seen_at DESC, a.surface, a.address
LIMIT sqlc.arg(row_limit);

-- name: ListSignInAttemptsForAdmin :many
SELECT a.method, a.outcome, a.ip, a.created_at
FROM sign_in_attempts a
WHERE a.user_id = sqlc.arg(user_id)::uuid
  AND (sqlc.narg(from_at)::timestamptz IS NULL OR a.created_at >= sqlc.narg(from_at)::timestamptz)
  AND (sqlc.narg(to_at)::timestamptz IS NULL OR a.created_at <= sqlc.narg(to_at)::timestamptz)
ORDER BY a.created_at DESC, a.id
LIMIT sqlc.arg(row_limit);
