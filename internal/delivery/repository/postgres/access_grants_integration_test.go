package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/delivery/repository/accessGrantRepo"
	"github.com/cybericebox/backend/internal/testhelpers"
)

func agScalar(t *testing.T, db *testhelpers.TestDB, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := db.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func agExec(t *testing.T, db *testhelpers.TestDB, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// users.role is mirrored into a platform grant of the same name, in the same statement: a change of the role swaps
// the grant, user holds none, and every change bumps access_version and leaves a journal row.
func TestAccessGrants_UserRoleIsMirrored(t *testing.T) {
	db := testhelpers.SetupTestDB(t)
	userID := mustSeedUser(t, db, "access-role@test.test")
	grants := func() int64 {
		return agScalar(t, db, `SELECT count(*) FROM access_grants WHERE subject_id = $1`, userID)
	}
	version := func() int64 { return agScalar(t, db, `SELECT access_version FROM users WHERE id = $1`, userID) }

	if grants() != 0 {
		t.Fatal("a new user holds no platform grant")
	}
	v0 := version()
	agExec(t, db, `UPDATE users SET role = 'admin' WHERE id = $1`, userID)
	if grants() != 1 || agScalar(t, db, `SELECT count(*) FROM access_grants WHERE subject_id = $1 AND role_key = 'admin'`, userID) != 1 {
		t.Fatal("role admin must become the admin grant")
	}
	if version() <= v0 {
		t.Fatal("access_version must change with the grant")
	}
	agExec(t, db, `UPDATE users SET role = 'admin_viewer' WHERE id = $1`, userID)
	if grants() != 1 || agScalar(t, db, `SELECT count(*) FROM access_grants WHERE subject_id = $1 AND role_key = 'admin_viewer'`, userID) != 1 {
		t.Fatal("a new role replaces the grant")
	}
	agExec(t, db, `UPDATE users SET role = 'user' WHERE id = $1`, userID)
	if grants() != 0 {
		t.Fatal("role user holds no grant")
	}
	if n := agScalar(t, db, `SELECT count(*) FROM access_grant_log WHERE subject_id = $1`, userID); n != 4 {
		t.Fatalf("journal rows = %d, want 4 (grant, revoke+grant, revoke)", n)
	}
	// A change of something else leaves the grants and the version alone.
	v := version()
	agExec(t, db, `UPDATE users SET first_name = 'x' WHERE id = $1`, userID)
	if version() != v {
		t.Fatal("an unrelated update must not bump access_version")
	}
}

// event_managers (0 owner, 1 manager, 2 viewer) is mirrored into event grants; a removal and an event deletion
// remove them; one owner per event.
func TestAccessGrants_EventManagersAreMirrored(t *testing.T) {
	db := testhelpers.SetupTestDB(t)
	event := mustSeedEventForParticipants(t, db, "access-mgr")
	userID := mustSeedUser(t, db, "access-mgr@test.test")
	other := mustSeedUser(t, db, "access-mgr2@test.test")
	role := func(user uuid.UUID) string {
		var key string
		err := db.Pool.QueryRow(context.Background(),
			`SELECT role_key FROM event_access_grants WHERE event_id = $1 AND subject_id = $2`, event.ID, user).Scan(&key)
		if err != nil {
			return ""
		}
		return key
	}
	now := time.Now().UTC()
	agExec(t, db, `INSERT INTO event_managers (event_id, user_id, role, created_at) VALUES ($1, $2, 0, $3)`, event.ID, userID, now)
	if got := role(userID); got != "event_owner" {
		t.Fatalf("owner row mirrored as %q", got)
	}
	agExec(t, db, `UPDATE event_managers SET role = 1 WHERE event_id = $1 AND user_id = $2`, event.ID, userID)
	if got := role(userID); got != "event_moderator" {
		t.Fatalf("manager row mirrored as %q", got)
	}
	agExec(t, db, `UPDATE event_managers SET role = 2 WHERE event_id = $1 AND user_id = $2`, event.ID, userID)
	if got := role(userID); got != "event_observer" {
		t.Fatalf("viewer row mirrored as %q", got)
	}
	agExec(t, db, `INSERT INTO event_managers (event_id, user_id, role, created_at) VALUES ($1, $2, 0, $3)`, event.ID, other, now)
	if got := role(other); got != "event_owner" {
		t.Fatalf("second user mirrored as %q", got)
	}

	// Through the store and the evaluator: the observer reads, does not change.
	ev := authz.NewEvaluator(authz.NewCachedStore(accessGrantRepo.New(db.Queries), 16), nil)
	s := authz.Subject{UserID: userID, SignedIn: true}
	if ok, err := ev.Check(context.Background(), s, authz.EventRead, authz.EventScope(event.ID)); err != nil || !ok {
		t.Fatalf("observer must read the event: %v %v", ok, err)
	}
	if ok, _ := ev.Check(context.Background(), s, authz.EventSettingsUpdate, authz.EventScope(event.ID)); ok {
		t.Fatal("observer must not change the event")
	}

	agExec(t, db, `DELETE FROM event_managers WHERE event_id = $1 AND user_id = $2`, event.ID, userID)
	if got := role(userID); got != "" {
		t.Fatalf("a removed manager keeps the grant %q", got)
	}
	agExec(t, db, `DELETE FROM events WHERE id = $1`, event.ID)
	if n := agScalar(t, db, `SELECT count(*) FROM event_access_grants WHERE event_id = $1`, event.ID); n != 0 {
		t.Fatalf("grants of a deleted event left: %d", n)
	}
	if n := agScalar(t, db, `SELECT count(*) FROM access_grant_log WHERE event_id = $1`, event.ID); n == 0 {
		t.Fatal("the journal outlives the event")
	}
}
