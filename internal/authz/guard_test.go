package authz_test

import (
	"context"
	"errors"
	"testing"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/authz/authztest"
	"github.com/cybericebox/backend/internal/model/rbac"
)

func TestDecideFollowsTheMode(t *testing.T) {
	user := uuid.Must(uuid.NewV7())
	event := uuid.Must(uuid.NewV7())
	store := authztest.AtEvent(event, authz.EventObserver)
	keyHeld := func(h authz.Holds) (bool, error) { return h.Event(authz.EventRead, event) }
	keyNotHeld := func(h authz.Holds) (bool, error) { return h.Event(authz.EventSettingsUpdate, event) }
	yes := func() (bool, error) { return true, nil }

	for _, tc := range []struct {
		name      string
		mode      authz.Mode
		old       func() (bool, error)
		keys      func(authz.Holds) (bool, error)
		want      bool
		oldCalled bool
		keyCalled bool
	}{
		{"gate: today's answer, no key check", authz.ModeGate, yes, keyNotHeld, true, true, false},
		{"compare: today's answer even when the key says no", authz.ModeCompare, yes, keyNotHeld, true, true, true},
		{"compare: today's no stays no when the key says yes", authz.ModeCompare, func() (bool, error) { return false, nil }, keyHeld, false, true, true},
		{"keys: the key answer, today's check is not asked", authz.ModeKeys, yes, keyNotHeld, false, false, true},
		{"keys: the key grants what today's check refuses", authz.ModeKeys, func() (bool, error) { return false, nil }, keyHeld, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var oldCalled, keyCalled bool
			ctx := authztest.Context(context.Background(), tc.mode, store, user, rbac.RoleUser)
			got, err := authz.Decide(ctx, "test", func() (bool, error) { oldCalled = true; return tc.old() },
				func(h authz.Holds) (bool, error) { keyCalled = true; return tc.keys(h) })
			if err != nil || got != tc.want || oldCalled != tc.oldCalled || keyCalled != tc.keyCalled {
				t.Fatalf("got %v err %v, old asked %v key asked %v; want %v %v %v", got, err, oldCalled, keyCalled, tc.want, tc.oldCalled, tc.keyCalled)
			}
		})
	}
}

func TestDecideKeepsTodaysCheckWithoutAGuardOrASession(t *testing.T) {
	calledKeys := false
	keys := func(authz.Holds) (bool, error) { calledKeys = true; return false, nil }
	yes := func() (bool, error) { return true, nil }
	if got, _ := authz.Decide(context.Background(), "test", yes, keys); !got || calledKeys {
		t.Fatalf("no guard: got %v, key asked %v", got, calledKeys)
	}
	// A guard in the keys mode on a request without a session (a public route) still answers with today's check.
	ctx := authz.WithGuard(context.Background(), authz.NewGuard(authz.ModeKeys, authz.NewEvaluator(authztest.Store{}, nil)))
	if got, _ := authz.Decide(ctx, "test", yes, keys); !got || calledKeys {
		t.Fatalf("no session: got %v, key asked %v", got, calledKeys)
	}
}

func TestDecideFailsClosedInTheKeysModeAndKeepsTodaysAnswerInCompare(t *testing.T) {
	user := uuid.Must(uuid.NewV7())
	boom := errors.New("store down")
	failing := func(authz.Holds) (bool, error) { return false, boom }
	yes := func() (bool, error) { return true, nil }
	ctx := authztest.Context(context.Background(), authz.ModeKeys, authztest.Store{}, user, rbac.RoleUser)
	if _, err := authz.Decide(ctx, "test", yes, failing); !errors.Is(err, boom) {
		t.Fatalf("keys: want the error, got %v", err)
	}
	if authz.DecideBool(ctx, "test", true, failing) {
		t.Fatal("keys: DecideBool must refuse when the key check fails")
	}
	ctx = authztest.Context(context.Background(), authz.ModeCompare, authztest.Store{}, user, rbac.RoleUser)
	if got, err := authz.Decide(ctx, "test", yes, failing); err != nil || !got {
		t.Fatalf("compare: got %v %v, want today's answer", got, err)
	}
}

func TestEffectiveExpandsTheKeysOfTheGrants(t *testing.T) {
	user := uuid.Must(uuid.NewV7())
	event := uuid.Must(uuid.NewV7())
	store := authztest.Store{
		Platform: []authz.Grant{{Role: authz.AdminViewer}},
		Events:   map[uuid.UUID][]authz.Grant{event: {{Role: authz.EventModerator}}},
	}
	got, err := authz.NewEvaluator(store, nil).Effective(context.Background(), authz.Subject{UserID: user, SignedIn: true})
	if err != nil {
		t.Fatal(err)
	}
	has := func(keys []authz.Key, k authz.Key) bool {
		for _, h := range keys {
			if h == k {
				return true
			}
		}
		return false
	}
	for _, k := range []authz.Key{authz.Self, authz.BannersView, authz.UsersList, authz.EventsRead, authz.EventRead} {
		if !has(got.Platform, k) {
			t.Errorf("platform set lacks %s", k)
		}
	}
	if has(got.Platform, authz.UsersDelete) {
		t.Error("admin_viewer holds users.delete")
	}
	if !has(got.Events[event], authz.EventSettingsUpdate) || has(got.Events[event], authz.EventStaffUpdate) {
		t.Errorf("moderator keys wrong: %v", got.Events[event])
	}
	// The platform reach of admin_viewer is listed in each event of the caller too.
	if !has(got.Events[event], authz.EventPersonalDataRead) {
		t.Error("moderator lacks personal data")
	}
	anon, err := authz.NewEvaluator(store, nil).Effective(context.Background(), authz.Subject{})
	if err != nil || len(anon.Events) != 0 || !has(anon.Platform, authz.BannersView) || has(anon.Platform, authz.Self) {
		t.Errorf("anonymous: %v %v", anon, err)
	}
}
