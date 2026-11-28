-- Fair play: address-mismatch findings (docs/internal-docs platform/specs/fair-play-address-signals.md).
--
-- Three tiers, so a missing guard in one query cannot leak an address:
--   fairplay_address_findings   the staff part: kind, strength, teams, counts, window. NEVER an address, a network, a hash
--                               or a geographic place. Event staff may read it once the platform setting
--                               fairplay_staff_visible is on (shadow mode: off); the platform admin always.
--   fairplay_address_evidence   the addresses behind one finding, per person and surface. Read only with
--                               platform.addresses.read, and by the person in the data export.
--   fairplay_address_footprints the scan state: the networks (IPv4 /24, IPv6 /48) each person acted from, per event.
--                               Read only by the scan job; never joined by an API query.
-- Kept 90 days like the addresses themselves (fixed retention, deleted by the retention job) and erased with the account.

CREATE TABLE fairplay_address_footprints
(
    event_id      uuid        NOT NULL REFERENCES events (id) ON DELETE CASCADE,
    user_id       uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    team_id       uuid        NOT NULL REFERENCES event_teams (id) ON DELETE CASCADE,
    surface       text        NOT NULL CHECK (surface IN ('submission', 'web', 'console', 'vpn')),
    network       text        NOT NULL,
    first_seen_at timestamptz NOT NULL,
    last_seen_at  timestamptz NOT NULL,
    touches       integer     NOT NULL CHECK (touches > 0),
    PRIMARY KEY (event_id, user_id, surface, network)
);
CREATE INDEX fairplay_address_footprints_last_seen_idx ON fairplay_address_footprints (last_seen_at);
CREATE INDEX fairplay_address_footprints_user_idx ON fairplay_address_footprints (user_id);

-- Where the scan of an event stands: it scans a running event on every pass and a finished one once more.
-- The cursors say how far the sources are read: flag submissions by creation time, laboratory sightings by last seen. They move in
-- the same statement that updates the footprints, so a retry never counts a submission twice.
CREATE TABLE fairplay_scan_state
(
    event_id         uuid        PRIMARY KEY REFERENCES events (id) ON DELETE CASCADE,
    scanned_at       timestamptz NOT NULL,
    finished_scanned boolean     NOT NULL,
    attempts_cursor  timestamptz,
    labs_cursor      timestamptz
);

-- A venue network (one site that holds many participants of an offline event) found once stays a venue for that event, so a
-- multi-day event and the pass after its end keep ignoring it. Private like the footprints: it holds a network.
CREATE TABLE fairplay_venue_networks
(
    event_id uuid        NOT NULL REFERENCES events (id) ON DELETE CASCADE,
    network  text        NOT NULL,
    found_at timestamptz NOT NULL,
    PRIMARY KEY (event_id, network)
);
CREATE INDEX fairplay_venue_networks_found_idx ON fairplay_venue_networks (found_at);

-- The prior addresses of a person (the scan tells a new network from a known one).
CREATE INDEX challenge_attempts_user_ip_idx ON challenge_attempts (user_id, created_at) WHERE ip IS NOT NULL;

CREATE TABLE fairplay_address_findings
(
    id                     uuid        PRIMARY KEY,
    event_id               uuid        NOT NULL REFERENCES events (id) ON DELETE CASCADE,
    kind                   text        NOT NULL CHECK (kind IN ('account_spread', 'teams_shared', 'foreign_network', 'lab_token_shared')),
    strength               text        NOT NULL CHECK (strength IN ('info', 'notable', 'strong')),
    -- The dedupe key within (event, kind): the people or teams concerned, never an address or a network.
    subject_key            text        NOT NULL,
    -- A reason code (an i18n key of the reader), not text.
    reason                 text        NOT NULL,
    team_ids               uuid[]      NOT NULL DEFAULT '{}',
    -- The people concerned; an account deletion removes the person from the list, the counts stay.
    user_ids               uuid[]      NOT NULL DEFAULT '{}',
    distinct_networks      integer     NOT NULL DEFAULT 0 CHECK (distinct_networks >= 0),
    submission_count       integer     NOT NULL DEFAULT 0 CHECK (submission_count >= 0),
    lab_touch_count        integer     NOT NULL DEFAULT 0 CHECK (lab_touch_count >= 0),
    window_from            timestamptz NOT NULL,
    window_to              timestamptz NOT NULL,
    -- A label that exists only inside this finding ("group 1"); never stable across findings.
    cluster_label          text        NOT NULL DEFAULT 'group 1',
    venue_network_excluded boolean     NOT NULL DEFAULT false,
    created_at             timestamptz NOT NULL,
    updated_at             timestamptz NOT NULL,
    UNIQUE (event_id, kind, subject_key)
);
CREATE INDEX fairplay_address_findings_event_idx ON fairplay_address_findings (event_id, updated_at DESC);
CREATE INDEX fairplay_address_findings_updated_idx ON fairplay_address_findings (updated_at);
CREATE INDEX fairplay_address_findings_users_idx ON fairplay_address_findings USING gin (user_ids);

CREATE TABLE fairplay_address_evidence
(
    id            uuid        PRIMARY KEY,
    finding_id    uuid        NOT NULL REFERENCES fairplay_address_findings (id) ON DELETE CASCADE,
    user_id       uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    surface       text        NOT NULL CHECK (surface IN ('submission', 'web', 'console', 'vpn')),
    address       text        NOT NULL,
    network       text        NOT NULL,
    first_seen_at timestamptz NOT NULL,
    last_seen_at  timestamptz NOT NULL,
    touches       integer     NOT NULL CHECK (touches > 0)
);
CREATE INDEX fairplay_address_evidence_finding_idx ON fairplay_address_evidence (finding_id);
CREATE INDEX fairplay_address_evidence_user_idx ON fairplay_address_evidence (user_id);
CREATE INDEX fairplay_address_evidence_last_seen_idx ON fairplay_address_evidence (last_seen_at);
