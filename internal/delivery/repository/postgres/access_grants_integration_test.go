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

// access_version moves with the grant rows themselves, whoever writes them.
func TestAccessGrants_GrantTablesBumpAccessVersion(t *testing.T) {
	db := testhelpers.SetupTestDB(t)
	event := mustSeedEventForParticipants(t, db, "access-bump")
	userID := mustSeedUser(t, db, "access-bump@test.test")
	version := func() int64 { return agScalar(t, db, `SELECT access_version FROM users WHERE id = $1`, userID) }

	v := version()
	agExec(t, db, `INSERT INTO access_grants (subject_id, role_key) VALUES ($1, 'catalog_reader')`, userID)
	if version() <= v {
		t.Fatal("a platform grant insert must bump access_version")
	}
	v = version()
	agExec(t, db, `UPDATE access_grants SET role_key = 'catalog_editor' WHERE subject_id = $1`, userID)
	if version() <= v {
		t.Fatal("a platform grant update must bump access_version")
	}
	v = version()
	agExec(t, db, `DELETE FROM access_grants WHERE subject_id = $1`, userID)
	if version() <= v {
		t.Fatal("a platform grant delete must bump access_version")
	}
	v = version()
	agExec(t, db, `INSERT INTO event_access_grants (event_id, subject_id, role_key) VALUES ($1, $2, 'event_observer')`, event.ID, userID)
	if version() <= v {
		t.Fatal("an event grant insert must bump access_version")
	}
	v = version()
	agExec(t, db, `UPDATE event_access_grants SET role_key = 'event_analyst' WHERE subject_id = $1`, userID)
	if version() <= v {
		t.Fatal("an event grant update must bump access_version")
	}
	v = version()
	agExec(t, db, `DELETE FROM event_access_grants WHERE subject_id = $1`, userID)
	if version() <= v {
		t.Fatal("an event grant delete must bump access_version")
	}
}

// One owner per event: a second role 0 manager, or a manager raised to role 0 while an owner exists, is stored as a
// moderator with a journal row (never dropped), and the earliest role 0 manager takes the owner grant back when the
// owner leaves.
func TestAccessGrants_SingleOwnerPerEvent(t *testing.T) {
	db := testhelpers.SetupTestDB(t)
	event := mustSeedEventForParticipants(t, db, "access-owner")
	first := mustSeedUser(t, db, "access-owner1@test.test")
	second := mustSeedUser(t, db, "access-owner2@test.test")
	third := mustSeedUser(t, db, "access-owner3@test.test")
	keys := func(user uuid.UUID) string {
		rows, err := db.Pool.Query(context.Background(),
			`SELECT role_key FROM event_access_grants WHERE event_id = $1 AND subject_id = $2 ORDER BY role_key`, event.ID, user)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := ""
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				t.Fatal(err)
			}
			out += k + ","
		}
		return out
	}
	now := time.Now().UTC()
	agExec(t, db, `INSERT INTO event_managers (event_id, user_id, role, created_at) VALUES ($1, $2, 0, $3)`, event.ID, first, now)
	agExec(t, db, `INSERT INTO event_managers (event_id, user_id, role, created_at) VALUES ($1, $2, 0, $3)`, event.ID, second, now.Add(time.Second))
	if keys(first) != "event_owner," || keys(second) != "event_moderator," {
		t.Fatalf("second owner: first %q second %q", keys(first), keys(second))
	}
	if n := agScalar(t, db, `SELECT count(*) FROM access_grant_log WHERE event_id = $1 AND subject_id = $2 AND reason LIKE '%second owner%'`, event.ID, second); n != 1 {
		t.Fatalf("the demotion needs one journal row, got %d", n)
	}

	// A manager raised from 1 to 0 while an owner exists keeps a grant.
	agExec(t, db, `INSERT INTO event_managers (event_id, user_id, role, created_at) VALUES ($1, $2, 1, $3)`, event.ID, third, now.Add(2*time.Second))
	agExec(t, db, `UPDATE event_managers SET role = 0 WHERE event_id = $1 AND user_id = $2`, event.ID, third)
	if keys(third) != "event_moderator," {
		t.Fatalf("raised to owner while one exists: %q", keys(third))
	}

	// The second owner lowered to a viewer holds only the viewer grant.
	agExec(t, db, `UPDATE event_managers SET role = 2 WHERE event_id = $1 AND user_id = $2`, event.ID, second)
	if keys(second) != "event_observer," {
		t.Fatalf("second owner lowered: %q", keys(second))
	}

	// The owner leaves: the earliest remaining role 0 manager (third) becomes the owner.
	agExec(t, db, `DELETE FROM event_managers WHERE event_id = $1 AND user_id = $2`, event.ID, first)
	if keys(first) != "" || keys(third) != "event_owner," {
		t.Fatalf("owner left: first %q third %q", keys(first), keys(third))
	}
	if n := agScalar(t, db, `SELECT count(*) FROM event_access_grants WHERE event_id = $1 AND role_key = 'event_owner'`, event.ID); n != 1 {
		t.Fatalf("owner grants = %d, want 1", n)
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

// Two role 0 managers added by overlapping transactions: the mirror is serialised per event, so the second insert waits
// for the first, sees the owner grant and is stored as event_moderator (never a unique violation, never two owners).
func TestAccessGrants_ConcurrentOwnerInsertsAreSerialised(t *testing.T) {
	db := testhelpers.SetupTestDB(t)
	ctx := context.Background()
	event := mustSeedEventForParticipants(t, db, "access-race").ID
	first := mustSeedUser(t, db, "access-race-1@test.test")
	second := mustSeedUser(t, db, "access-race-2@test.test")
	const insert = `INSERT INTO event_managers (event_id, user_id, role, created_at) VALUES ($1, $2, 0, now())`

	txA, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = txA.Rollback(ctx) }()
	if _, err = txA.Exec(ctx, insert, event, first); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, execErr := db.Pool.Exec(ctx, insert, event, second) // its own transaction, overlapping txA
		done <- execErr
	}()
	select {
	case execErr := <-done:
		t.Fatalf("the second insert must wait for the first transaction, it returned %v", execErr)
	case <-time.After(300 * time.Millisecond):
	}
	if err = txA.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatalf("the second owner insert failed: %v", err)
	}
	if n := agScalar(t, db, `SELECT count(*) FROM event_access_grants WHERE event_id = $1 AND role_key = 'event_owner' AND subject_id = $2`, event, first); n != 1 {
		t.Fatalf("the first manager must hold the owner grant, got %d", n)
	}
	if n := agScalar(t, db, `SELECT count(*) FROM event_access_grants WHERE event_id = $1 AND role_key = 'event_moderator' AND subject_id = $2`, event, second); n != 1 {
		t.Fatalf("the second manager must hold the moderator grant, got %d", n)
	}
}
