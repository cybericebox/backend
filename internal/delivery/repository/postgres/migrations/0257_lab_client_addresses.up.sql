-- The public address a participant was seen from on a laboratory entry: the web proxy and console (the activity reports,
-- contract 3.3) and the VPN peer (its monitoring statistics). Kept 90 days after it was last seen (fixed retention, then
-- deleted by the retention job) and erased with the account. Seen by the person (data export) and by the platform admin
-- only: never by event staff. The event and the team are the context the address was seen in; both are NULL for a lab
-- that belongs to no event team. Text, not inet: the value is already canonical and public-only (clientip.Public).
CREATE TABLE lab_client_addresses
(
    user_id       uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    surface       text        NOT NULL CHECK (surface IN ('web', 'console', 'vpn')),
    address       text        NOT NULL,
    event_id      uuid,
    event_team_id uuid,
    first_seen_at timestamptz NOT NULL,
    last_seen_at  timestamptz NOT NULL,
    UNIQUE NULLS NOT DISTINCT (user_id, surface, address, event_id, event_team_id)
);
CREATE INDEX lab_client_addresses_last_seen_idx ON lab_client_addresses (last_seen_at);

-- Where the next pull of the client address facts of a lab group starts. A separate cursor from lab_activity_cursors: the
-- addresses are pulled for every event lab group, whatever the statistics mode, and nothing of them enters the statistics.
CREATE TABLE lab_address_cursors
(
    lab_group_name text        PRIMARY KEY,
    cursor         text        NOT NULL,
    updated_at     timestamptz NOT NULL
);
