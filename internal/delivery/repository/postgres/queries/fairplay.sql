-- Fair play: address-mismatch findings (platform/specs/fair-play-address-signals.md). The footprint and evidence tables are
-- private: only the fairplay use case, the retention job, the account purge and the person's data export touch them. The
-- staff reads (…ForStaff) select the findings table only and no address-like column (guard test in useCase/fairplay).

-- name: ListFairplayEventsToScan :many
-- Started events the scan still has work for: a running one on every pass, a finished one once more after its end and only
-- until not_before (a few days): then its addresses are no longer compared. Round-robin: the event scanned longest ago comes
-- first, so a long list never starves an event.
SELECT e.id,
       e.start_at,
       (LEAST(e.manual_finished_at, e.finish_at) IS NOT NULL
           AND LEAST(e.manual_finished_at, e.finish_at) <= sqlc.arg(now)::timestamptz)::boolean AS finished
FROM events e
         LEFT JOIN fairplay_scan_state s ON s.event_id = e.id
WHERE e.lifecycle_configured
  AND e.start_at <= sqlc.arg(now)::timestamptz
  AND (LEAST(e.manual_finished_at, e.finish_at) IS NULL
    OR LEAST(e.manual_finished_at, e.finish_at) > sqlc.arg(now)::timestamptz
    OR (LEAST(e.manual_finished_at, e.finish_at) > sqlc.arg(not_before)::timestamptz
        AND NOT COALESCE(s.finished_scanned, false)))
ORDER BY s.scanned_at ASC NULLS FIRST, e.start_at DESC, e.id
LIMIT sqlc.arg(row_limit);

-- name: MarkFairplayEventScanned :exec
INSERT INTO fairplay_scan_state (event_id, scanned_at, finished_scanned)
VALUES (sqlc.arg(event_id), sqlc.arg(scanned_at), sqlc.arg(finished_scanned))
ON CONFLICT (event_id) DO UPDATE
    SET scanned_at       = EXCLUDED.scanned_at,
        finished_scanned = EXCLUDED.finished_scanned;

-- name: RefreshFairplaySubmissionFootprints :one
-- The networks (IPv4 /24, IPv6 /48) the people of the event submitted flags from, for the submissions created after the cursor and
-- up to until. The moderators team is never counted. The cursor moves in this statement, so a retry never counts a submission twice.
WITH st AS (SELECT COALESCE(max(attempts_cursor), 'epoch'::timestamptz) AS after
            FROM fairplay_scan_state s0
            WHERE s0.event_id = sqlc.arg(event_id)),
     raw AS (SELECT a.user_id,
                    a.event_team_id AS team_id,
                    network(set_masklen(a.ip::inet, CASE family(a.ip::inet) WHEN 4 THEN 24 ELSE 48 END))::text AS network,
                    a.created_at
             FROM challenge_attempts a
                      JOIN event_teams t ON t.id = a.event_team_id AND NOT t.moderators
                      CROSS JOIN st
             WHERE a.event_id = sqlc.arg(event_id)
               AND a.ip IS NOT NULL
               AND a.created_at > st.after
               AND a.created_at <= sqlc.arg(until)::timestamptz),
     fresh AS (SELECT user_id,
                      (array_agg(team_id))[1] AS team_id,
                      network,
                      min(created_at) AS first_at,
                      max(created_at) AS last_at,
                      count(*)::int AS touches
               FROM raw
               GROUP BY user_id, network),
     up AS (
         INSERT INTO fairplay_address_footprints (event_id, user_id, team_id, surface, network, first_seen_at, last_seen_at, touches)
             SELECT sqlc.arg(event_id), user_id, team_id, 'submission', network, first_at, last_at, touches
             FROM fresh
             ON CONFLICT (event_id, user_id, surface, network) DO UPDATE
                 SET team_id       = EXCLUDED.team_id,
                     first_seen_at = LEAST(fairplay_address_footprints.first_seen_at, EXCLUDED.first_seen_at),
                     last_seen_at  = GREATEST(fairplay_address_footprints.last_seen_at, EXCLUDED.last_seen_at),
                     touches       = fairplay_address_footprints.touches + EXCLUDED.touches
             RETURNING 1),
     moved AS (
         INSERT INTO fairplay_scan_state (event_id, scanned_at, finished_scanned, attempts_cursor)
             VALUES (sqlc.arg(event_id), sqlc.arg(until)::timestamptz, false, sqlc.arg(until)::timestamptz)
             ON CONFLICT (event_id) DO UPDATE
                 SET attempts_cursor = GREATEST(COALESCE(fairplay_scan_state.attempts_cursor, EXCLUDED.attempts_cursor),
                                                EXCLUDED.attempts_cursor))
SELECT count(*)::bigint
FROM up;

-- name: RefreshFairplayLabFootprints :one
-- The same for the laboratory sightings (web, console, VPN). A sighting row is widened in place by the laboratory, so the
-- footprints of the (person, surface, network) keys that changed after the cursor are recomputed exactly, and a row is
-- written only when it differs. The caller passes a cursor a little behind the clock: a repeat is harmless.
WITH st AS (SELECT COALESCE(max(labs_cursor), 'epoch'::timestamptz) AS after
            FROM fairplay_scan_state s0
            WHERE s0.event_id = sqlc.arg(event_id)),
     labrows AS (SELECT l.user_id,
                        l.event_team_id AS team_id,
                        l.surface,
                        network(set_masklen(l.address::inet, CASE family(l.address::inet) WHEN 4 THEN 24 ELSE 48 END))::text AS network,
                        l.first_seen_at,
                        l.last_seen_at
                 FROM lab_client_addresses l
                          JOIN event_teams t ON t.id = l.event_team_id AND NOT t.moderators
                 WHERE l.event_id = sqlc.arg(event_id)),
     changed AS (SELECT DISTINCT r.user_id, r.surface, r.network
                 FROM labrows r
                          CROSS JOIN st
                 WHERE r.last_seen_at > st.after),
     fresh AS (SELECT r.user_id,
                      (array_agg(r.team_id))[1] AS team_id,
                      r.surface,
                      r.network,
                      min(r.first_seen_at) AS first_at,
                      max(r.last_seen_at) AS last_at,
                      count(*)::int AS touches
               FROM labrows r
                        JOIN changed c ON c.user_id = r.user_id AND c.surface = r.surface AND c.network = r.network
               GROUP BY r.user_id, r.surface, r.network),
     up AS (
         INSERT INTO fairplay_address_footprints (event_id, user_id, team_id, surface, network, first_seen_at, last_seen_at, touches)
             SELECT sqlc.arg(event_id), user_id, team_id, surface, network, first_at, last_at, touches
             FROM fresh
             ON CONFLICT (event_id, user_id, surface, network) DO UPDATE
                 SET team_id       = EXCLUDED.team_id,
                     first_seen_at = LEAST(fairplay_address_footprints.first_seen_at, EXCLUDED.first_seen_at),
                     last_seen_at  = GREATEST(fairplay_address_footprints.last_seen_at, EXCLUDED.last_seen_at),
                     touches       = GREATEST(fairplay_address_footprints.touches, EXCLUDED.touches)
                 WHERE fairplay_address_footprints.first_seen_at > EXCLUDED.first_seen_at
                    OR fairplay_address_footprints.last_seen_at < EXCLUDED.last_seen_at
                    OR fairplay_address_footprints.touches < EXCLUDED.touches
                    OR fairplay_address_footprints.team_id <> EXCLUDED.team_id
             RETURNING 1),
     moved AS (
         INSERT INTO fairplay_scan_state (event_id, scanned_at, finished_scanned, labs_cursor)
             VALUES (sqlc.arg(event_id), sqlc.arg(cursor)::timestamptz, false, sqlc.arg(cursor)::timestamptz)
             ON CONFLICT (event_id) DO UPDATE
                 SET labs_cursor = GREATEST(COALESCE(fairplay_scan_state.labs_cursor, EXCLUDED.labs_cursor), EXCLUDED.labs_cursor))
SELECT count(*)::bigint
FROM up;

-- name: ListFairplayFootprints :many
SELECT user_id, team_id, surface, network, first_seen_at, last_seen_at, touches
FROM fairplay_address_footprints
WHERE event_id = sqlc.arg(event_id)
ORDER BY user_id, surface, network;

-- name: ListFairplayLabOverlaps :many
-- One laboratory credential (the person's VPN configuration, proxy token or terminal: one per person and surface) seen from
-- two different networks at the same time: the pairs of sightings whose intervals overlap for at least min_overlap_seconds.
WITH l AS (SELECT a.user_id,
                  a.event_team_id AS team_id,
                  a.surface,
                  network(set_masklen(a.address::inet, CASE family(a.address::inet) WHEN 4 THEN 24 ELSE 48 END))::text AS network,
                  a.first_seen_at,
                  a.last_seen_at
           FROM lab_client_addresses a
                    JOIN event_teams t ON t.id = a.event_team_id AND NOT t.moderators
           WHERE a.event_id = sqlc.arg(event_id))
SELECT x.user_id,
       x.team_id,
       x.surface,
       x.network AS network_a,
       y.network AS network_b,
       count(*)::int AS overlaps,
       min(GREATEST(x.first_seen_at, y.first_seen_at))::timestamptz AS from_at,
       max(LEAST(x.last_seen_at, y.last_seen_at))::timestamptz AS to_at
FROM l x
         JOIN l y ON y.user_id = x.user_id AND y.surface = x.surface AND y.network > x.network
WHERE LEAST(x.last_seen_at, y.last_seen_at) - GREATEST(x.first_seen_at, y.first_seen_at)
          >= make_interval(secs => sqlc.arg(min_overlap_seconds)::float8)
GROUP BY x.user_id, x.team_id, x.surface, x.network, y.network;

-- name: ListFairplayBehaviourPairs :many
-- Pairs of teams of the event whose play also matches: the same wrong answer (normalized, at least 6 characters) to the
-- same task, or solves of the same task within 60 seconds (the signals of anti-cheat.md). team_a < team_b. Bounded: only
-- what happened after since, and at most 1000 pairs of each kind.
(SELECT LEAST(a.event_team_id, b.event_team_id)::uuid AS team_a,
        GREATEST(a.event_team_id, b.event_team_id)::uuid AS team_b,
        'shared_wrong'::text AS reason
 FROM challenge_attempts a
          JOIN team_challenges ta ON ta.id = a.team_challenge_id
          JOIN challenge_attempts b ON b.event_id = a.event_id AND b.event_team_id > a.event_team_id AND NOT b.correct
          JOIN team_challenges tb ON tb.id = b.team_challenge_id AND tb.event_challenge_id = ta.event_challenge_id
 WHERE a.event_id = sqlc.arg(event_id)
   AND a.created_at >= sqlc.arg(since)::timestamptz
   AND b.created_at >= sqlc.arg(since)::timestamptz
   AND NOT a.correct
   AND length(btrim(a.answer)) >= 6
   AND lower(btrim(a.answer)) = lower(btrim(b.answer))
 GROUP BY 1, 2
 LIMIT 1000)
UNION
(SELECT LEAST(ta.event_team_id, tb.event_team_id)::uuid,
        GREATEST(ta.event_team_id, tb.event_team_id)::uuid,
        'follows_solve'::text
 FROM team_challenge_solves sa
          JOIN team_challenges ta ON ta.id = sa.team_challenge_id
          JOIN team_challenges tb ON tb.event_id = ta.event_id AND tb.event_challenge_id = ta.event_challenge_id
     AND tb.event_team_id > ta.event_team_id
          JOIN team_challenge_solves sb ON sb.team_challenge_id = tb.id
 WHERE ta.event_id = sqlc.arg(event_id)
   AND sa.solved_at >= sqlc.arg(since)::timestamptz
   AND abs(extract(epoch FROM (sa.solved_at - sb.solved_at))) <= 60
 GROUP BY 1, 2
 LIMIT 1000);

-- name: ListFairplayPriorAddresses :many
-- What the given people were seen at before the event: successful sign-ins and flag submissions of any event. Only used to
-- tell a new network from a known one.
SELECT s.user_id::uuid AS user_id, s.ip::text AS ip
FROM sign_in_attempts s
WHERE s.user_id = ANY (sqlc.arg(user_ids)::uuid[])
  AND s.outcome = 'success'
  AND s.ip IS NOT NULL
  AND s.created_at < sqlc.arg(before)::timestamptz
UNION
SELECT a.user_id, a.ip
FROM challenge_attempts a
WHERE a.user_id = ANY (sqlc.arg(user_ids)::uuid[])
  AND a.ip IS NOT NULL
  AND a.created_at < sqlc.arg(before)::timestamptz;

-- name: UpsertFairplayFinding :one
-- One finding per (event, kind, subject). A repeat refreshes the counts and the window and only raises the strength. It writes
-- (and returns the id) only when something grew or changed; a repeat that changes nothing returns no row, and the evidence is
-- left alone.
INSERT INTO fairplay_address_findings (id, event_id, kind, strength, subject_key, reason, team_ids, user_ids,
                                       distinct_networks, submission_count, lab_touch_count, window_from, window_to,
                                       cluster_label, venue_network_excluded, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(event_id), sqlc.arg(kind), sqlc.arg(strength), sqlc.arg(subject_key), sqlc.arg(reason),
        sqlc.arg(team_ids)::uuid[], sqlc.arg(user_ids)::uuid[], sqlc.arg(distinct_networks), sqlc.arg(submission_count),
        sqlc.arg(lab_touch_count), sqlc.arg(window_from), sqlc.arg(window_to), sqlc.arg(cluster_label),
        sqlc.arg(venue_network_excluded), sqlc.arg(now), sqlc.arg(now))
ON CONFLICT (event_id, kind, subject_key) DO UPDATE
    SET strength               = CASE
                                     WHEN array_position(ARRAY ['info', 'notable', 'strong'], EXCLUDED.strength)
                                         > array_position(ARRAY ['info', 'notable', 'strong'], fairplay_address_findings.strength)
                                         THEN EXCLUDED.strength
                                     ELSE fairplay_address_findings.strength END,
        reason                 = EXCLUDED.reason,
        team_ids               = EXCLUDED.team_ids,
        user_ids               = (SELECT COALESCE(array_agg(DISTINCT u), '{}')
                                  FROM unnest(fairplay_address_findings.user_ids || EXCLUDED.user_ids) u),
        distinct_networks      = GREATEST(fairplay_address_findings.distinct_networks, EXCLUDED.distinct_networks),
        submission_count       = GREATEST(fairplay_address_findings.submission_count, EXCLUDED.submission_count),
        lab_touch_count        = GREATEST(fairplay_address_findings.lab_touch_count, EXCLUDED.lab_touch_count),
        window_from            = LEAST(fairplay_address_findings.window_from, EXCLUDED.window_from),
        window_to              = GREATEST(fairplay_address_findings.window_to, EXCLUDED.window_to),
        venue_network_excluded = fairplay_address_findings.venue_network_excluded OR EXCLUDED.venue_network_excluded,
        updated_at             = EXCLUDED.updated_at
WHERE array_position(ARRAY ['info', 'notable', 'strong'], EXCLUDED.strength)
          > array_position(ARRAY ['info', 'notable', 'strong'], fairplay_address_findings.strength)
   OR EXCLUDED.distinct_networks > fairplay_address_findings.distinct_networks
   OR EXCLUDED.submission_count > fairplay_address_findings.submission_count
   OR EXCLUDED.lab_touch_count > fairplay_address_findings.lab_touch_count
   OR EXCLUDED.window_from < fairplay_address_findings.window_from
   OR EXCLUDED.window_to > fairplay_address_findings.window_to
   OR NOT (EXCLUDED.user_ids <@ fairplay_address_findings.user_ids)
   OR EXCLUDED.team_ids <> fairplay_address_findings.team_ids
RETURNING id;

-- name: RefreshFairplayEvidence :execrows
-- The addresses behind one finding: what the given people were seen at inside the given networks in this event. Replaces
-- the previous evidence of the finding.
WITH gone AS (
    DELETE FROM fairplay_address_evidence WHERE finding_id = sqlc.arg(finding_id)
), raw AS (SELECT a.user_id,
                  'submission'::text AS surface,
                  a.ip AS address,
                  network(set_masklen(a.ip::inet, CASE family(a.ip::inet) WHEN 4 THEN 24 ELSE 48 END))::text AS network,
                  a.created_at AS first_at,
                  a.created_at AS last_at
           FROM challenge_attempts a
           WHERE a.event_id = sqlc.arg(event_id)
             AND a.user_id = ANY (sqlc.arg(user_ids)::uuid[])
             AND a.ip IS NOT NULL
           UNION ALL
           SELECT l.user_id,
                  l.surface,
                  l.address,
                  network(set_masklen(l.address::inet, CASE family(l.address::inet) WHEN 4 THEN 24 ELSE 48 END))::text,
                  l.first_seen_at,
                  l.last_seen_at
           FROM lab_client_addresses l
           WHERE l.event_id = sqlc.arg(event_id)
             AND l.user_id = ANY (sqlc.arg(user_ids)::uuid[]))
INSERT
INTO fairplay_address_evidence (id, finding_id, user_id, surface, address, network, first_seen_at, last_seen_at, touches)
SELECT gen_random_uuid(), sqlc.arg(finding_id), user_id, surface, address, network, min(first_at), max(last_at), count(*)::int
FROM raw
WHERE network = ANY (sqlc.arg(networks)::text[])
GROUP BY user_id, surface, address, network;

-- name: ListFairplayFindingsForStaff :many
-- The staff part only: no address, no network, no hash, no evidence table.
SELECT id, kind, strength, reason, team_ids, user_ids, distinct_networks, submission_count, lab_touch_count,
       window_from, window_to, cluster_label, venue_network_excluded, updated_at
FROM fairplay_address_findings
WHERE event_id = sqlc.arg(event_id)
ORDER BY updated_at DESC, id;

-- name: ListFairplayFindingsForAdmin :many
-- The platform admin's list of the findings of one event (the staff part; the addresses are a separate read).
SELECT id, kind, strength, reason, team_ids, user_ids, distinct_networks, submission_count, lab_touch_count,
       window_from, window_to, cluster_label, venue_network_excluded, created_at, updated_at
FROM fairplay_address_findings
WHERE event_id = sqlc.arg(event_id)
ORDER BY updated_at DESC, id;

-- name: ListFairplayEvidenceForAdmin :many
-- The addresses behind one finding. Read only with platform.addresses.read.
SELECT user_id, surface, address, network, first_seen_at, last_seen_at, touches
FROM fairplay_address_evidence
WHERE finding_id = sqlc.arg(finding_id)
ORDER BY user_id, surface, first_seen_at, address;

-- name: ExportUserFairplayFindings :many
-- The person's own findings for the data export: the staff part of every finding that names them. Staff notes do not exist
-- in this table and are never exported.
SELECT f.id,
       f.kind,
       f.strength,
       f.reason,
       COALESCE(e.name, '')::text AS event_name,
       f.distinct_networks,
       f.submission_count,
       f.lab_touch_count,
       f.window_from,
       f.window_to,
       f.created_at
FROM fairplay_address_findings f
         LEFT JOIN events e ON e.id = f.event_id
WHERE sqlc.arg(user_id)::uuid = ANY (f.user_ids)
ORDER BY f.created_at, f.id;

-- name: ExportUserFairplayEvidence :many
-- The addresses behind those findings: the person's own rows only.
SELECT v.finding_id, v.surface, v.address, v.network, v.first_seen_at, v.last_seen_at, v.touches
FROM fairplay_address_evidence v
WHERE v.user_id = sqlc.arg(user_id)::uuid
ORDER BY v.finding_id, v.surface, v.first_seen_at, v.address;

-- name: PurgeFairplayFootprints :execrows
DELETE FROM fairplay_address_footprints
WHERE ctid IN (SELECT f.ctid
               FROM fairplay_address_footprints f
               WHERE f.last_seen_at < sqlc.arg(seen_before)
               ORDER BY f.last_seen_at
               LIMIT sqlc.arg(batch_size)
               FOR UPDATE SKIP LOCKED);

-- name: PurgeFairplayEvidence :execrows
DELETE FROM fairplay_address_evidence
WHERE id IN (SELECT v.id
             FROM fairplay_address_evidence v
             WHERE v.last_seen_at < sqlc.arg(seen_before)
             ORDER BY v.last_seen_at, v.id
             LIMIT sqlc.arg(batch_size)
             FOR UPDATE SKIP LOCKED);

-- name: PurgeFairplayFindings :execrows
-- A finding never outlives the data it was derived from: 90 days after its last update (its evidence goes with it).
DELETE FROM fairplay_address_findings
WHERE id IN (SELECT f.id
             FROM fairplay_address_findings f
             WHERE f.updated_at < sqlc.arg(updated_before)
             ORDER BY f.updated_at, f.id
             LIMIT sqlc.arg(batch_size)
             FOR UPDATE SKIP LOCKED);

-- name: ListFairplayVenueNetworks :many
SELECT network
FROM fairplay_venue_networks
WHERE event_id = sqlc.arg(event_id)
ORDER BY network;

-- name: AddFairplayVenueNetworks :exec
-- A venue network found once stays a venue of the event.
INSERT INTO fairplay_venue_networks (event_id, network, found_at)
SELECT sqlc.arg(event_id), n, sqlc.arg(found_at)::timestamptz
FROM unnest(sqlc.arg(networks)::text[]) AS n
ON CONFLICT (event_id, network) DO NOTHING;

-- name: FairplayFindingExists :one
SELECT EXISTS (SELECT 1 FROM fairplay_address_findings WHERE id = sqlc.arg(id))::boolean;

-- name: PurgeFairplayVenueNetworks :execrows
DELETE FROM fairplay_venue_networks
WHERE ctid IN (SELECT v.ctid
               FROM fairplay_venue_networks v
               WHERE v.found_at < sqlc.arg(found_before)
               ORDER BY v.found_at
               LIMIT sqlc.arg(batch_size)
               FOR UPDATE SKIP LOCKED);
