package authz

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gofrs/uuid"
)

type fakeStore struct {
	platform []Grant
	events   map[uuid.UUID][]Grant
	calls    int
	err      error
}

func (f *fakeStore) PlatformGrants(context.Context, Subject) ([]Grant, error) {
	f.calls++
	return f.platform, f.err
}

func (f *fakeStore) EventGrants(_ context.Context, _ Subject, id uuid.UUID) ([]Grant, error) {
	f.calls++
	return f.events[id], f.err
}

func (f *fakeStore) AllEventGrants(context.Context, Subject) (map[uuid.UUID][]Grant, error) {
	f.calls++
	return f.events, f.err
}

var (
	evA = uuid.Must(uuid.FromString("00000000-0000-0000-0000-00000000000a"))
	evB = uuid.Must(uuid.FromString("00000000-0000-0000-0000-00000000000b"))
	now = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
)

func evaluator(st GrantStore) *Evaluator { return NewEvaluator(st, func() time.Time { return now }) }

func signedIn() Subject { return Subject{UserID: uuid.Must(uuid.NewV4()), SignedIn: true} }

func mustCheck(t *testing.T, e *Evaluator, s Subject, k Key, sc Scope) bool {
	t.Helper()
	ok, err := e.Check(context.Background(), s, k, sc)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestCheck_PlatformGrantAndWildcard(t *testing.T) {
	e := evaluator(&fakeStore{platform: []Grant{{Role: SuperAdmin}}})
	for _, k := range []Key{UsersDelete, RolesManage, PlatformAddressesRead, EventSettingsUpdate} {
		if !mustCheck(t, e, signedIn(), k, PlatformScope()) {
			t.Errorf("super_admin lacks %s at the platform", k)
		}
	}
	if !mustCheck(t, e, signedIn(), EventSettingsUpdate, EventScope(evA)) {
		t.Error("super_admin acts in every event")
	}
	if mustCheck(t, e, signedIn(), UsersDelete, EventScope(evA)) {
		t.Error("a platform key is not an event key")
	}
}

func TestCheck_AdminViewerReadsEveryEventButWritesNone(t *testing.T) {
	e := evaluator(&fakeStore{platform: []Grant{{Role: AdminViewer}}})
	s := signedIn()
	if !mustCheck(t, e, s, EventRead, EventScope(evA)) {
		t.Error("admin_viewer must read an event it is not staff of")
	}
	if mustCheck(t, e, s, EventSettingsUpdate, EventScope(evA)) {
		t.Error("admin_viewer must not change an event")
	}
	if mustCheck(t, e, s, PlatformAddressesRead, PlatformScope()) {
		t.Error("admin_viewer never sees the addresses (owner decision 2026-11-28, Q7)")
	}
}

func TestCheck_EventGrantStaysInItsEvent(t *testing.T) {
	st := &fakeStore{events: map[uuid.UUID][]Grant{evA: {{Role: EventModerator}}}}
	e := evaluator(st)
	s := signedIn()
	if !mustCheck(t, e, s, EventSettingsUpdate, EventScope(evA)) {
		t.Error("a moderator works in their event")
	}
	if mustCheck(t, e, s, EventSettingsUpdate, EventScope(evB)) {
		t.Error("a moderator of A has nothing in B")
	}
	if mustCheck(t, e, s, EventStaffUpdate, EventScope(evA)) {
		t.Error("a moderator does not manage staff")
	}
	if mustCheck(t, e, s, UsersList, PlatformScope()) {
		t.Error("an event grant never reaches the platform")
	}
}

func TestCheck_ExpiredGrantIsDropped(t *testing.T) {
	st := &fakeStore{platform: []Grant{{Role: Admin, ExpiresAt: now.Add(-time.Second)}}}
	if mustCheck(t, evaluator(st), signedIn(), UsersList, PlatformScope()) {
		t.Fatal("an expired grant holds nothing")
	}
	st.platform[0].ExpiresAt = now.Add(time.Minute)
	if !mustCheck(t, evaluator(st), signedIn(), UsersList, PlatformScope()) {
		t.Fatal("a grant that has not expired holds its keys")
	}
}

func TestCheck_ImplicitAndPublicKeys(t *testing.T) {
	e := evaluator(&fakeStore{})
	anon := Subject{}
	if !mustCheck(t, e, anon, BannersView, PlatformScope()) {
		t.Error("banners are public")
	}
	if mustCheck(t, e, anon, Self, PlatformScope()) {
		t.Error("self needs a signed-in user")
	}
	if !mustCheck(t, e, signedIn(), Self, PlatformScope()) || !mustCheck(t, e, signedIn(), NotificationsSelf, EventScope(evA)) {
		t.Error("a signed-in user holds the implicit keys at any scope")
	}
}

func TestCheck_AnonymousAndUnknown(t *testing.T) {
	e := evaluator(&fakeStore{platform: []Grant{{Role: SuperAdmin}}})
	if mustCheck(t, e, Subject{}, UsersList, PlatformScope()) {
		t.Error("nobody signed in holds no platform key, whatever the store says")
	}
	if mustCheck(t, e, signedIn(), Key("no.such.key"), PlatformScope()) {
		t.Error("a key outside the catalogue is never held")
	}
}

func TestCheck_StoreError(t *testing.T) {
	boom := errors.New("db down")
	e := evaluator(&fakeStore{err: boom})
	if _, err := e.Check(context.Background(), signedIn(), UsersList, PlatformScope()); !errors.Is(err, boom) {
		t.Fatalf("got %v, want the store error", err)
	}
}

func TestCheck_GrantsAdd(t *testing.T) {
	e := evaluator(&fakeStore{platform: []Grant{{Role: CatalogReader}, {Role: Sysadmin}}})
	s := signedIn()
	if !mustCheck(t, e, s, ExercisesRead, PlatformScope()) || !mustCheck(t, e, s, PlatformSettingsRead, PlatformScope()) {
		t.Error("the keys of several roles add up")
	}
}

func TestCheck_RoleGrantedAtTheWrongScopeDoesNothing(t *testing.T) {
	// An event role stored as a platform grant (or the reverse) must not be taken for the other kind.
	e := evaluator(&fakeStore{platform: []Grant{{Role: EventOwner}}})
	if mustCheck(t, e, signedIn(), EventSettingsUpdate, EventScope(evA)) {
		t.Error("event_owner stored as a platform grant must not act")
	}
}

func TestScopesWith(t *testing.T) {
	st := &fakeStore{
		platform: []Grant{{Role: CatalogReader}},
		events: map[uuid.UUID][]Grant{
			evA: {{Role: EventModerator}},
			evB: {{Role: EventObserver}},
		},
	}
	e := evaluator(st)
	s := signedIn()
	got, err := e.ScopesWith(context.Background(), s, EventSettingsUpdate)
	if err != nil {
		t.Fatal(err)
	}
	if got.Platform || got.AllEvents || len(got.Events) != 1 || got.Events[0] != evA {
		t.Errorf("settings.update: %+v, want event A only", got)
	}
	got, _ = e.ScopesWith(context.Background(), s, EventRead)
	if len(got.Events) != 2 {
		t.Errorf("event.read: %+v, want both events", got)
	}
	st.platform = []Grant{{Role: Admin}}
	got, _ = e.ScopesWith(context.Background(), s, EventRead)
	if !got.AllEvents || len(got.Events) != 0 {
		t.Errorf("admin reads every event: %+v", got)
	}
}

func TestCachedStore_VersionDecides(t *testing.T) {
	st := &fakeStore{platform: []Grant{{Role: Admin}}}
	c := NewCachedStore(st, 2)
	s := signedIn()
	for i := 0; i < 3; i++ {
		if _, err := c.PlatformGrants(context.Background(), s); err != nil {
			t.Fatal(err)
		}
	}
	if st.calls != 1 {
		t.Fatalf("same version: %d loads, want 1", st.calls)
	}
	st.platform = nil
	s.Version++
	g, _ := c.PlatformGrants(context.Background(), s)
	if st.calls != 2 || len(g) != 0 {
		t.Fatalf("a new version must reload: calls %d, grants %v", st.calls, g)
	}
}

func TestCachedStore_BoundedAndErrorsNotCached(t *testing.T) {
	st := &fakeStore{}
	c := NewCachedStore(st, 2)
	users := []Subject{signedIn(), signedIn(), signedIn()}
	for _, u := range users {
		_, _ = c.PlatformGrants(context.Background(), u)
	}
	_, _ = c.PlatformGrants(context.Background(), users[0]) // evicted: loads again
	if st.calls != 4 {
		t.Fatalf("%d loads, want 4 (the oldest entry is evicted)", st.calls)
	}
	st.err = errors.New("x")
	if _, err := c.PlatformGrants(context.Background(), signedIn()); err == nil {
		t.Fatal("an error passes through")
	}
	st.err = nil
	n := st.calls
	s := signedIn()
	_, _ = c.PlatformGrants(context.Background(), s)
	_, _ = c.PlatformGrants(context.Background(), s)
	if st.calls != n+1 {
		t.Fatal("a failed load must not leave an entry, a good one must")
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{"": ModeGate, "gate": ModeGate, "compare": ModeCompare, "keys": ModeKeys} {
		if got, err := ParseMode(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := ParseMode("enforce"); err == nil {
		t.Error("enforce is not a mode")
	}
}
