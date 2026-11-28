package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cybericebox/backend/internal/delivery/repository/labActivityRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	"github.com/cybericebox/backend/internal/delivery/repository/retentionRepo"
	labBindingModel "github.com/cybericebox/backend/internal/model/labBinding"
	"github.com/cybericebox/backend/internal/testhelpers"
)

// Client addresses are erased after the period: the sign-in log goes, the audit entry keeps its row without the
// address.
func TestClientAddresses_ErasedAfterTheirPeriod(t *testing.T) {
	db := testhelpers.SetupTestDB(t)
	ctx := context.Background()
	repo := retentionRepo.New(db.Queries)
	userID := mustSeedUser(t, db, "client-addresses@test.test")
	cutoff := rtNow.AddDate(0, 0, -90)
	const batch = 2

	for _, at := range []time.Time{cutoff.Add(-time.Hour), cutoff.Add(-time.Minute), cutoff.Add(time.Hour)} {
		rtExec(t, db, `INSERT INTO sign_in_attempts (id, user_id, method, outcome, ip, created_at)
VALUES ($1, $2, 'password', 'invalid', '203.0.113.7', $3)`, uuid.Must(uuid.NewV7()), userID, at)
		rtExec(t, db, `INSERT INTO admin_audit_log (id, actor_id, permission, method, route, response_status, created_at, ip)
VALUES ($1, $2, 'users.read', 'POST', '/x', 200, $3, '203.0.113.7')`, uuid.Must(uuid.NewV7()), userID, at)
	}
	if n := rtDrain(t, batch, func() (int64, error) { return repo.PurgeSignInAttempts(ctx, cutoff, batch) }); n != 2 {
		t.Fatalf("sign-in attempts purged = %d, want 2", n)
	}
	if n := rtDrain(t, batch, func() (int64, error) { return repo.EraseAdminAuditAddresses(ctx, cutoff, batch) }); n != 2 {
		t.Fatalf("audit addresses erased = %d, want 2", n)
	}
	if left := rtCount(t, db, `SELECT count(*) FROM sign_in_attempts WHERE user_id = $1`, userID); left != 1 {
		t.Fatalf("sign-in attempts left = %d, want 1", left)
	}
	if rows, kept := rtCount(t, db, `SELECT count(*) FROM admin_audit_log WHERE actor_id = $1`, userID),
		rtCount(t, db, `SELECT count(*) FROM admin_audit_log WHERE actor_id = $1 AND ip IS NOT NULL`, userID); rows != 3 || kept != 1 {
		t.Fatalf("audit rows = %d with address = %d, want 3 and 1", rows, kept)
	}
}

// The lab client addresses of a person: a repeat widens the interval and the period erases old rows.
func TestLabClientAddresses_KeptWidenedAndErased(t *testing.T) {
	db := testhelpers.SetupTestDB(t)
	ctx := context.Background()
	userID := mustSeedUser(t, db, "lab-addresses@test.test")
	labs := labActivityRepo.New(db.Queries)
	retention := retentionRepo.New(db.Queries)
	group, err := labBindingModel.GroupName(uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()))
	if err != nil {
		t.Fatal(err)
	}
	at := rtNow.AddDate(0, 0, -200)

	sight := func(surface, address string, first, last time.Time) labActivityRepo.Sighting {
		return labActivityRepo.Sighting{UserID: userID, Surface: surface, Address: address, FirstMs: first.UnixMilli(), LastMs: last.UnixMilli()}
	}
	if err := labs.RecordAddresses(ctx, group, []labActivityRepo.Sighting{sight("web", "203.0.113.7", at, at), sight("vpn", "203.0.113.7", at, at)}); err != nil {
		t.Fatal(err)
	}
	if err := labs.RecordAddresses(ctx, group, []labActivityRepo.Sighting{sight("web", "203.0.113.7", at.Add(-time.Hour), at.Add(time.Hour))}); err != nil {
		t.Fatal(err)
	}
	if rows := rtCount(t, db, `SELECT count(*) FROM lab_client_addresses WHERE user_id = $1`, userID); rows != 2 {
		t.Fatalf("rows = %d, want 2 (a repeat is one row)", rows)
	}
	if wide := rtCount(t, db, `SELECT count(*) FROM lab_client_addresses WHERE user_id = $1 AND last_seen_at - first_seen_at = interval '2 hours'`, userID); wide != 1 {
		t.Fatalf("widened rows = %d, want 1", wide)
	}
	// The platform admin reads the same rows, filtered by surface and time.
	all, err := db.Queries.ListLabClientAddressesForAdmin(ctx, postgres.ListLabClientAddressesForAdminParams{UserID: userID, RowLimit: 10})
	if err != nil || len(all) != 2 {
		t.Fatalf("admin list = %d rows (%v), want 2", len(all), err)
	}
	vpn, err := db.Queries.ListLabClientAddressesForAdmin(ctx, postgres.ListLabClientAddressesForAdminParams{UserID: userID, Surface: pgtype.Text{String: "vpn", Valid: true}, RowLimit: 10})
	if err != nil || len(vpn) != 1 || vpn[0].Surface != "vpn" {
		t.Fatalf("admin list of vpn = %v (%v), want the one vpn row", vpn, err)
	}

	// The address cursor of a group is its own and moves forward.
	if err = labs.SaveAddressCursor(ctx, group, "c-1", rtNow); err != nil {
		t.Fatal(err)
	}
	if err = labs.SaveAddressCursor(ctx, group, "c-2", rtNow); err != nil {
		t.Fatal(err)
	}
	if cur, found, curErr := labs.AddressCursor(ctx, group); curErr != nil || !found || cur != "c-2" {
		t.Fatalf("address cursor = %q found=%v err=%v, want c-2", cur, found, curErr)
	}

	const batch = 1
	if n := rtDrain(t, batch, func() (int64, error) { return retention.PurgeLabClientAddresses(ctx, rtNow.AddDate(0, 0, -90), batch) }); n != 2 {
		t.Fatalf("lab client addresses purged = %d, want 2", n)
	}
}
