package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/delivery/repository/accessGrantRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	"github.com/cybericebox/backend/internal/testhelpers"
)

func agGroup(t *testing.T, db *testhelpers.TestDB, name string) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV4())
	agExec(t, db, `INSERT INTO access_groups (id, name) VALUES ($1, $2)`, id, name)
	return id
}

func agRoles(t *testing.T, grants []authz.Grant) map[authz.RoleName]bool {
	t.Helper()
	out := map[authz.RoleName]bool{}
	for _, g := range grants {
		out[g.Role] = true
	}
	return out
}

// A member holds the grants of a group (platform and event) through the evaluator's store while the group is not
// archived; leaving the group, archiving it or deleting the grant takes them away, and each change moves access_version.
func TestAccessGroups_MembersHoldTheGrantsOfTheGroup(t *testing.T) {
	db := testhelpers.SetupTestDB(t)
	event := mustSeedEventForParticipants(t, db, "group-grants")
	member := mustSeedUser(t, db, "group-member@test.test")
	outsider := mustSeedUser(t, db, "group-outsider@test.test")
	group := agGroup(t, db, "Moderators")
	store := accessGrantRepo.New(db.Queries)
	ctx := context.Background()
	version := func(u uuid.UUID) int64 { return agScalar(t, db, `SELECT access_version FROM users WHERE id = $1`, u) }
	platform := func(u uuid.UUID) map[authz.RoleName]bool {
		g, err := store.PlatformGrants(ctx, authz.Subject{UserID: u, SignedIn: true})
		if err != nil {
			t.Fatal(err)
		}
		return agRoles(t, g)
	}
	atEvent := func(u uuid.UUID) map[authz.RoleName]bool {
		g, err := store.EventGrants(ctx, authz.Subject{UserID: u, SignedIn: true}, event.ID)
		if err != nil {
			t.Fatal(err)
		}
		return agRoles(t, g)
	}
	everyEvent := func(u uuid.UUID) map[authz.RoleName]bool {
		g, err := store.AllEventGrants(ctx, authz.Subject{UserID: u, SignedIn: true})
		if err != nil {
			t.Fatal(err)
		}
		return agRoles(t, g[event.ID])
	}

	agExec(t, db, `INSERT INTO access_grants (subject_type, subject_id, role_key) VALUES ('group', $1, 'catalog_reader')`, group)
	agExec(t, db, `INSERT INTO event_access_grants (event_id, subject_type, subject_id, role_key) VALUES ($1, 'group', $2, 'event_moderator')`, event.ID, group)
	if len(platform(member)) != 0 || len(atEvent(member)) != 0 {
		t.Fatal("a person outside the group holds nothing of it")
	}

	v := version(member)
	agExec(t, db, `INSERT INTO access_group_members (group_id, user_id) VALUES ($1, $2)`, group, member)
	if version(member) <= v {
		t.Fatal("joining a group must bump access_version")
	}
	if !platform(member)["catalog_reader"] || !atEvent(member)["event_moderator"] || !everyEvent(member)["event_moderator"] {
		t.Fatalf("the member must hold the grants of the group: %v %v %v", platform(member), atEvent(member), everyEvent(member))
	}
	if len(platform(outsider)) != 0 || len(atEvent(outsider)) != 0 {
		t.Fatal("a person outside the group still holds nothing")
	}

	// A grant of the group made later reaches every member and bumps their versions.
	v = version(member)
	agExec(t, db, `INSERT INTO access_grants (subject_type, subject_id, role_key) VALUES ('group', $1, 'catalog_editor')`, group)
	if version(member) <= v || !platform(member)["catalog_editor"] {
		t.Fatal("a new grant of the group must reach the member and bump access_version")
	}
	v = version(member)
	agExec(t, db, `DELETE FROM access_grants WHERE subject_type = 'group' AND subject_id = $1 AND role_key = 'catalog_editor'`, group)
	if version(member) <= v || platform(member)["catalog_editor"] {
		t.Fatal("deleting a grant of the group must take it from the member and bump access_version")
	}

	// An archived group grants nothing; restoring it brings the grants back.
	v = version(member)
	agExec(t, db, `UPDATE access_groups SET archived_at = now() WHERE id = $1`, group)
	if version(member) <= v || len(platform(member)) != 0 || len(atEvent(member)) != 0 {
		t.Fatal("archiving must end the grants and bump access_version")
	}
	agExec(t, db, `UPDATE access_groups SET archived_at = NULL WHERE id = $1`, group)
	if !platform(member)["catalog_reader"] {
		t.Fatal("restoring the group brings the grants back")
	}

	// Leaving the group takes the grants away at once.
	v = version(member)
	agExec(t, db, `DELETE FROM access_group_members WHERE group_id = $1 AND user_id = $2`, group, member)
	if version(member) <= v || len(platform(member)) != 0 || len(atEvent(member)) != 0 {
		t.Fatal("leaving the group must take the grants and bump access_version")
	}
}

// A user's own grant and the same role through a group are both returned (the evaluator only needs one), an expired
// grant of a group is returned for the evaluator to drop by its clock, and a grant of a group is checked end to end.
func TestAccessGroups_EvaluatorAnswersFromGroupGrants(t *testing.T) {
	db := testhelpers.SetupTestDB(t)
	member := mustSeedUser(t, db, "group-eval@test.test")
	group := agGroup(t, db, "Catalog")
	agExec(t, db, `INSERT INTO access_group_members (group_id, user_id) VALUES ($1, $2)`, group, member)
	agExec(t, db, `INSERT INTO access_grants (subject_type, subject_id, role_key, expires_at) VALUES ('group', $1, 'catalog_reader', $2)`,
		group, time.Now().Add(-time.Hour))
	agExec(t, db, `INSERT INTO access_grants (subject_type, subject_id, role_key) VALUES ('group', $1, 'cyberbrain_user')`, group)

	e := authz.NewEvaluator(accessGrantRepo.New(db.Queries), nil)
	s := authz.Subject{UserID: member, SignedIn: true}
	held := func(k authz.Key) bool {
		ok, err := e.Check(context.Background(), s, k, authz.PlatformScope())
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !held(authz.CyberbrainChatUse) {
		t.Fatal("a live grant of the group must give its keys to the member")
	}
	if held(authz.ExercisesList) {
		t.Fatal("an expired grant of the group must give nothing")
	}
}

// The subject of a grant must exist, the owner of an event is never a group, and a deleted user or group takes its
// grants with it (what the foreign key did before groups).
func TestAccessGroups_SubjectRules(t *testing.T) {
	db := testhelpers.SetupTestDB(t)
	event := mustSeedEventForParticipants(t, db, "group-subject")
	user := mustSeedUser(t, db, "group-subject@test.test")
	group := agGroup(t, db, "Temp")
	ctx := context.Background()

	if _, err := db.Pool.Exec(ctx, `INSERT INTO access_grants (subject_type, subject_id, role_key) VALUES ('group', $1, 'admin')`, uuid.Must(uuid.NewV4())); err == nil {
		t.Fatal("a grant to a group that does not exist must fail")
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO access_grants (subject_type, subject_id, role_key) VALUES ('user', $1, 'admin')`, uuid.Must(uuid.NewV4())); err == nil {
		t.Fatal("a grant to a user that does not exist must fail")
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO event_access_grants (event_id, subject_type, subject_id, role_key) VALUES ($1, 'group', $2, 'event_owner')`, event.ID, group); err == nil {
		t.Fatal("the owner of an event is never a group")
	}

	agExec(t, db, `INSERT INTO access_grants (subject_type, subject_id, role_key) VALUES ('group', $1, 'catalog_reader')`, group)
	agExec(t, db, `INSERT INTO event_access_grants (event_id, subject_type, subject_id, role_key) VALUES ($1, 'group', $2, 'event_observer')`, event.ID, group)
	agExec(t, db, `INSERT INTO access_grants (subject_id, role_key) VALUES ($1, 'catalog_reader')`, user)
	agExec(t, db, `DELETE FROM access_groups WHERE id = $1`, group)
	if n := agScalar(t, db, `SELECT count(*) FROM access_grants WHERE subject_id = $1`, group); n != 0 {
		t.Fatalf("grants of a deleted group = %d, want 0", n)
	}
	if n := agScalar(t, db, `SELECT count(*) FROM event_access_grants WHERE subject_id = $1`, group); n != 0 {
		t.Fatalf("event grants of a deleted group = %d, want 0", n)
	}
	agExec(t, db, `DELETE FROM users WHERE id = $1`, user)
	if n := agScalar(t, db, `SELECT count(*) FROM access_grants WHERE subject_id = $1`, user); n != 0 {
		t.Fatalf("grants of a deleted user = %d, want 0", n)
	}
}

// Group names are unique among the groups that are not archived, ignoring case and outer spaces.
func TestAccessGroups_NameIsUniqueWhileLive(t *testing.T) {
	db := testhelpers.SetupTestDB(t)
	first := agGroup(t, db, "Jury")
	if _, err := db.Pool.Exec(context.Background(), `INSERT INTO access_groups (name) VALUES ('  jury ')`); err == nil {
		t.Fatal("a second live group with the same name must fail")
	}
	agExec(t, db, `UPDATE access_groups SET archived_at = now() WHERE id = $1`, first)
	agExec(t, db, `INSERT INTO access_groups (name) VALUES ('Jury')`)
}

// Staff through a grant: the person's own live grant or one of a non-archived group they belong to, at that event only.
func TestAccessGroups_HasLiveEventAccessGrant(t *testing.T) {
	db := testhelpers.SetupTestDB(t)
	event := mustSeedEventForParticipants(t, db, "group-staff")
	other := mustSeedEventForParticipants(t, db, "group-staff-other")
	person := mustSeedUser(t, db, "group-staff@test.test")
	group := agGroup(t, db, "Staff")
	held := func(e uuid.UUID) bool {
		ok, err := db.Queries.HasLiveEventAccessGrant(context.Background(), postgres.HasLiveEventAccessGrantParams{EventID: e, UserID: person})
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if held(event.ID) {
		t.Fatal("no grant, not staff")
	}
	agExec(t, db, `INSERT INTO event_access_grants (event_id, subject_type, subject_id, role_key) VALUES ($1, 'group', $2, 'event_observer')`, event.ID, group)
	if held(event.ID) {
		t.Fatal("a group the person is not in grants nothing")
	}
	agExec(t, db, `INSERT INTO access_group_members (group_id, user_id) VALUES ($1, $2)`, group, person)
	if !held(event.ID) || held(other.ID) {
		t.Fatal("staff through the group at this event only")
	}
	agExec(t, db, `UPDATE access_groups SET archived_at = now() WHERE id = $1`, group)
	if held(event.ID) {
		t.Fatal("an archived group grants nothing")
	}
	agExec(t, db, `UPDATE access_groups SET archived_at = NULL WHERE id = $1`, group)
	agExec(t, db, `DELETE FROM event_access_grants WHERE subject_id = $1`, group)
	agExec(t, db, `INSERT INTO event_access_grants (event_id, subject_id, role_key, expires_at) VALUES ($1, $2, 'event_observer', now() - interval '1 hour')`, event.ID, person)
	if held(event.ID) {
		t.Fatal("an expired grant is not staff")
	}
	agExec(t, db, `UPDATE event_access_grants SET expires_at = NULL WHERE subject_id = $1`, person)
	if !held(event.ID) {
		t.Fatal("the person's own live grant is staff")
	}
}

// A grant to a group or a user locks its subject row until the grant commits, so a concurrent delete of the subject
// cannot slip between the existence check and the commit and leave a grant without a subject.
func TestAccessGrantSubjectExistsLocksTheSubject(t *testing.T) {
	db := testhelpers.SetupTestDB(t)
	ctx := context.Background()
	group := agGroup(t, db, "Locked group")
	user := mustSeedUser(t, db, "locked-subject@test.test")

	grantTx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = grantTx.Rollback(ctx) }()
	if _, err = grantTx.Exec(ctx, `INSERT INTO access_grants (subject_type, subject_id, role_key) VALUES ('group', $1, 'catalog_reader')`, group); err != nil {
		t.Fatal(err)
	}
	if _, err = grantTx.Exec(ctx, `INSERT INTO access_grants (subject_type, subject_id, role_key) VALUES ('user', $1, 'catalog_reader')`, user); err != nil {
		t.Fatal(err)
	}

	for table, id := range map[string]uuid.UUID{"access_groups": group, "users": user} {
		deleteTx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = deleteTx.Exec(ctx, `SET LOCAL lock_timeout = '300ms'`); err != nil {
			t.Fatal(err)
		}
		_, err = deleteTx.Exec(ctx, `DELETE FROM `+table+` WHERE id = $1`, id)
		_ = deleteTx.Rollback(ctx)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "55P03" {
			t.Fatalf("a delete from %s must wait for the grant's transaction, got %v", table, err)
		}
	}
}
