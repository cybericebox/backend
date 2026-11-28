package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	"github.com/cybericebox/backend/internal/delivery/repository/retentionRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/userExportRepo"
	userModel "github.com/cybericebox/backend/internal/model/user"
	"github.com/cybericebox/backend/internal/testhelpers"
	fairplayUseCase "github.com/cybericebox/backend/internal/useCase/fairplay"
)

type fairplayFixture struct {
	db           *testhelpers.TestDB
	eventID      uuid.UUID
	userA, userB uuid.UUID
	teamA, teamB uuid.UUID
	scanAt       time.Time
	scanner      *fairplayUseCase.Scanner
	findings     *fairplayUseCase.Findings
}

// newFairplayFixture seeds a running event with two teams of one member each, and one laboratory sighting per address.
func newFairplayFixture(t *testing.T, tag string) *fairplayFixture {
	t.Helper()
	db := testhelpers.SetupTestDB(t)
	ev := mustSeedEventForParticipants(t, db, tag)
	f := &fairplayFixture{db: db, eventID: ev.ID, scanAt: epNow.Add(24 * time.Hour)}
	rtExec(t, db, `UPDATE events SET lifecycle_configured = true WHERE id = $1`, ev.ID)
	f.userA = mustSeedUser(t, db, tag+"-a@test.test")
	f.userB = mustSeedUser(t, db, tag+"-b@test.test")
	for _, team := range []struct {
		id      *uuid.UUID
		name    string
		captain uuid.UUID
	}{{&f.teamA, "alpha", f.userA}, {&f.teamB, "beta", f.userB}} {
		*team.id = uuid.Must(uuid.NewV7())
		rtExec(t, db, `INSERT INTO event_teams (id, event_id, name, join_code, captain_id, hidden, member_count, created_at, updated_at,
		individual, admitted_manually, admission_locked, moderators)
		VALUES ($1, $2, $3, $4, $5, false, 1, now(), now(), false, false, false, false)`, *team.id, f.eventID, team.name, team.name+"-code-1234", team.captain)
	}
	f.scanner = fairplayUseCase.NewScanner(db.Queries, func() time.Time { return f.scanAt })
	f.findings = fairplayUseCase.NewFindings(db.Queries)
	return f
}

func (f *fairplayFixture) sight(t *testing.T, user, team uuid.UUID, surface, address string, first, last time.Time) {
	t.Helper()
	rtExec(t, f.db, `INSERT INTO lab_client_addresses (user_id, surface, address, event_id, event_team_id, first_seen_at, last_seen_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)`, user, surface, address, f.eventID, team, first, last)
}

// Two teams seen at one network make a finding with the addresses as evidence; the staff view hides it until the setting is
// on and never carries an address; retention and the account purge erase it; the person finds it in the export.
func TestFairplay_SharedNetworkFindingLifecycle(t *testing.T) {
	f := newFairplayFixture(t, "fairplaylife")
	ctx := context.Background()
	at := epNow.Add(2 * time.Hour)
	f.sight(t, f.userA, f.teamA, "web", "203.0.113.5", at, at.Add(time.Hour))
	f.sight(t, f.userA, f.teamA, "web", "203.0.113.9", at, at.Add(time.Hour))
	f.sight(t, f.userB, f.teamB, "web", "203.0.113.7", at, at.Add(time.Hour))
	f.sight(t, f.userB, f.teamB, "web", "198.51.100.1", at, at.Add(time.Hour)) // another network of team B alone

	if err := f.scanner.ScanFairplayAddresses(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.scanner.ScanFairplayAddresses(ctx); err != nil { // a repeat changes nothing
		t.Fatal(err)
	}
	if n := rtCount(t, f.db, `SELECT count(*) FROM fairplay_address_footprints WHERE event_id = $1 AND network = '203.0.113.0/24'`, f.eventID); n != 2 {
		t.Fatalf("footprints on the shared network = %d, want 2", n)
	}
	if n := rtCount(t, f.db, `SELECT count(*) FROM fairplay_address_findings WHERE event_id = $1 AND kind = 'teams_shared'`, f.eventID); n != 1 {
		t.Fatalf("teams_shared findings = %d, want 1 (a repeat does not add one)", n)
	}
	if n := rtCount(t, f.db, `SELECT count(*) FROM fairplay_address_evidence`); n != 3 {
		t.Fatalf("evidence rows = %d, want 3 (the shared network only)", n)
	}
	if n := rtCount(t, f.db, `SELECT count(*) FROM fairplay_scan_state WHERE event_id = $1 AND NOT finished_scanned`, f.eventID); n != 1 {
		t.Fatalf("scan state rows = %d, want 1 (a running event)", n)
	}

	// Shadow mode: staff see nothing; the platform admin sees the finding.
	staff, err := f.findings.ListFairplayFindingsForStaff(ctx, f.eventID)
	if err != nil || len(staff) != 0 {
		t.Fatalf("staff view in shadow mode = %v (%v), want none", staff, err)
	}
	admin, err := f.findings.ListFairplayFindingsForAdmin(ctx, f.eventID)
	if err != nil || len(admin) != 1 || len(admin[0].TeamIDs) != 2 {
		t.Fatalf("admin list = %v (%v), want one finding of two teams", admin, err)
	}
	rtExec(t, f.db, `INSERT INTO app_settings (id, key, value, created_at, updated_at) VALUES ($1, $2, 'true', now(), now())`,
		uuid.Must(uuid.NewV7()), fairplayUseCase.StaffVisibleSettingKey)
	if staff, err = f.findings.ListFairplayFindingsForStaff(ctx, f.eventID); err != nil || len(staff) != 1 {
		t.Fatalf("staff view with the setting on = %v (%v), want the finding", staff, err)
	}
	evidence, err := f.findings.ListFairplayEvidenceForAdmin(ctx, admin[0].ID)
	if err != nil || len(evidence) != 3 || evidence[0].Address == "" || evidence[0].Network != "203.0.113.0/24" {
		t.Fatalf("evidence = %v (%v)", evidence, err)
	}

	// The person finds the finding and the addresses behind it in their data export; nobody else's rows.
	var export userModel.DataExport
	if err = userExportRepo.New(f.db.Queries).Fill(ctx, f.userA, &export); err != nil {
		t.Fatal(err)
	}
	if len(export.FairPlayFindings) != 1 || len(export.FairPlayFindings[0].Addresses) != 2 {
		t.Fatalf("export = %+v, want one finding with the person's two addresses", export.FairPlayFindings)
	}

	// An account purge removes the person's evidence and footprints and the person link; the finding keeps teams and counts.
	// A finding keyed by the person: the key must lose the id with the account.
	rtExec(t, f.db, `INSERT INTO fairplay_address_findings (id, event_id, kind, strength, subject_key, reason, team_ids, user_ids,
		window_from, window_to, created_at, updated_at)
		VALUES ($1, $2, 'account_spread', 'notable', $3, 'fairplay.account_spread', '{}', ARRAY[$4::uuid], now(), now(), now(), now())`,
		uuid.Must(uuid.NewV7()), f.eventID, "user:"+f.userA.String(), f.userA)
	rtExec(t, f.db, `UPDATE users SET deleted_at = now() WHERE id = $1`, f.userA)
	if n, purgeErr := f.db.Queries.PurgeDeletedAccountsPersonalData(ctx, postgres.PurgeDeletedAccountsPersonalDataParams{PurgedAt: f.scanAt, BatchSize: 10}); purgeErr != nil || n != 1 {
		t.Fatalf("account purge = %d, %v; want 1 account", n, purgeErr)
	}
	if n := rtCount(t, f.db, `SELECT count(*) FROM fairplay_address_evidence WHERE user_id = $1`, f.userA); n != 0 {
		t.Fatalf("evidence of the deleted person = %d, want 0", n)
	}
	if n := rtCount(t, f.db, `SELECT count(*) FROM fairplay_address_footprints WHERE user_id = $1`, f.userA); n != 0 {
		t.Fatalf("footprints of the deleted person = %d, want 0", n)
	}
	if n := rtCount(t, f.db, `SELECT count(*) FROM fairplay_address_findings WHERE $1 = ANY (user_ids)`, f.userA); n != 0 {
		t.Fatalf("findings still naming the deleted person = %d, want 0", n)
	}
	if n := rtCount(t, f.db, `SELECT count(*) FROM fairplay_address_findings WHERE subject_key LIKE '%' || $1::text || '%'`, f.userA.String()); n != 0 {
		t.Fatalf("findings whose key still holds the deleted person's id = %d, want 0", n)
	}
	if n := rtCount(t, f.db, `SELECT count(*) FROM fairplay_address_findings WHERE cardinality(team_ids) = 2 AND submission_count + lab_touch_count >= 3`); n != 1 {
		t.Fatalf("the finding must keep its teams and counts, got %d", n)
	}

	// Retention: evidence and footprints 90 days after they were last seen, the finding 90 days after its last update.
	rtExec(t, f.db, `UPDATE fairplay_address_findings SET updated_at = $1`, rtNow.AddDate(0, 0, -200))
	repo := retentionRepo.New(f.db.Queries)
	const batch = 1
	if n := rtDrain(t, batch, func() (int64, error) { return repo.PurgeFairplayAddresses(ctx, f.scanAt.AddDate(0, 0, 400), batch) }); n < 1 {
		t.Fatalf("retention purged nothing")
	}
	for _, table := range []string{"fairplay_address_findings", "fairplay_address_evidence", "fairplay_address_footprints"} {
		if n := rtCount(t, f.db, `SELECT count(*) FROM `+table); n != 0 {
			t.Fatalf("%s rows after retention = %d, want 0", table, n)
		}
	}
}
