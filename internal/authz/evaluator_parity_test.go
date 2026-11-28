package authz

import (
	"slices"
	"testing"

	"github.com/gofrs/uuid"
)

// evaluatorHolds asks the Evaluator the way the keys mode asks at a route: with the grants the backfill makes for
// today's role (the same-named platform grant; none for user and public), at every scope type the key allows, or at
// the platform for a key carrying today's reach (Legacy.CarriedBy).
func evaluatorHolds(t *testing.T, name RoleName, k Key) bool {
	t.Helper()
	spec, _ := Lookup(k)
	l, _ := LegacyOf(k)
	var grants []Grant
	if name != User && name != Public {
		grants = []Grant{{Role: name}}
	}
	e := evaluator(&fakeStore{platform: grants})
	s := Subject{UserID: signedIn().UserID, SignedIn: name != Public}
	ask := func(k Key, sc Scope) bool {
		ok, err := e.Check(t.Context(), s, k, sc)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for _, st := range spec.Scopes {
		switch st {
		case ScopePlatform, ScopeImplicit, ScopePublic:
			if ask(k, PlatformScope()) {
				return true
			}
		case ScopeEvent:
			if ask(k, EventScope(evA)) {
				return true
			}
		}
	}
	return name != User && name != Public && slices.ContainsFunc(l.CarriedBy, func(c Key) bool { return ask(c, PlatformScope()) })
}

// The Evaluator, fed with the grants the backfill makes, answers like the access matrix for every built-in platform
// role and every key; with the matrix test above it, the keys mode keeps today's reach except the intended changes.
func TestEvaluatorAgreesWithTheMatrixForEveryPlatformRole(t *testing.T) {
	for _, name := range []RoleName{SuperAdmin, Admin, AdminViewer, User, Public} {
		for _, spec := range Catalogue() {
			if got, want := evaluatorHolds(t, name, spec.Key), newRoleHolds(name, spec.Key); got != want {
				t.Errorf("%s / %s: evaluator %v, matrix %v", name, spec.Key, got, want)
			}
		}
	}
}

// The same for the event roles of today's event_managers rows (owner, manager, viewer), at their own event, and for
// the event next door, where they hold nothing.
func TestEvaluatorAgreesWithTheMatrixForEveryEventRole(t *testing.T) {
	for _, name := range eventMigration {
		role, _ := BuiltinRole(name)
		e := evaluator(&fakeStore{events: map[uuid.UUID][]Grant{evA: {{Role: name}}}})
		s := signedIn()
		for _, spec := range Catalogue() {
			if !spec.Allows(ScopeEvent) {
				continue
			}
			if got, want := mustCheck(t, e, s, spec.Key, EventScope(evA)), role.EffectiveAt(spec.Key, ScopeEvent); got != want {
				t.Errorf("%s / %s: evaluator %v, matrix %v", name, spec.Key, got, want)
			}
			if mustCheck(t, e, s, spec.Key, EventScope(evB)) && !(spec.Allows(ScopeImplicit) || spec.Allows(ScopePublic)) {
				t.Errorf("%s / %s: held in an event the grant is not at", name, spec.Key)
			}
		}
	}
}
