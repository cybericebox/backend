package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/delivery/repository/retentionRepo"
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
