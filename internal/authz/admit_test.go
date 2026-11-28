package authz

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"
)

func admit(t *testing.T, st GrantStore, d Decl, event uuid.UUID) Admission {
	t.Helper()
	adm, err := Admit(context.Background(), evaluator(st), signedIn(), d, event)
	if err != nil {
		t.Fatal(err)
	}
	return adm
}

func TestAdmit_PlatformKeyOnAnEventRouteIsHeldAtThePlatform(t *testing.T) {
	d := AnyOf(SourceEventParam("id"), EventsRead)
	if !admit(t, &fakeStore{platform: []Grant{{Role: AdminViewer}}}, d, evA).Allowed {
		t.Error("admin_viewer holds events.read, so it reads any event")
	}
	if admit(t, &fakeStore{}, d, evA).Allowed {
		t.Error("nobody else does")
	}
}

func TestAdmit_EventKeyIsHeldAtItsEventOnly(t *testing.T) {
	st := &fakeStore{events: map[uuid.UUID][]Grant{evA: {{Role: EventObserver}}}}
	d := AnyOf(SourceEventParam("id"), EventRead)
	if !admit(t, st, d, evA).Allowed || admit(t, st, d, evB).Allowed {
		t.Error("an observer reads their own event and not the next one")
	}
}

func TestAdmit_AllOfAndAnyOf(t *testing.T) {
	st := &fakeStore{platform: []Grant{{Role: Admin}}}
	if !admit(t, st, AnyOf(SourcePlatform, UsersList, RolesManage), uuid.Nil).Allowed {
		t.Error("one key of an any-of is enough")
	}
	if admit(t, st, AllOf(SourcePlatform, UsersList, RolesManage), uuid.Nil).Allowed {
		t.Error("an all-of needs every key (admin lacks roles.manage)")
	}
}

func TestAdmit_AnywhereAsksThePlatformOrSomeEvent(t *testing.T) {
	d := AnyOf(SourceObject("exercise"), EventExercisesUpdate)
	if admit(t, &fakeStore{}, d, uuid.Nil).Allowed {
		t.Error("nobody holds the key anywhere")
	}
	st := &fakeStore{events: map[uuid.UUID][]Grant{evB: {{Role: EventManager}}}}
	if adm := admit(t, st, d, uuid.Nil); !adm.Allowed || adm.Scope != ScopeAnywhere {
		t.Errorf("a manager of some event holds it: %+v", adm)
	}
}

func TestAdmit_RelationWithoutAKeyIsInconclusiveAndNeverAllowed(t *testing.T) {
	d := AnyOf(SourceObject("exercise"), ExercisesUpdate).Or(RelAuthor)
	adm := admit(t, &fakeStore{}, d, uuid.Nil)
	if adm.Allowed || adm.Conclusive {
		t.Errorf("a relation route without a matching key says it cannot tell and does not admit: %+v", adm)
	}
	if !adm.Decide(true) || adm.Decide(false) {
		t.Error("an inconclusive check hands the decision to the gate, both ways")
	}
	if adm := admit(t, &fakeStore{platform: []Grant{{Role: CatalogEditor}}}, d, uuid.Nil); !adm.Allowed || !adm.Conclusive {
		t.Errorf("a key holder is admitted for certain: %+v", adm)
	}
}

func TestAdmit_PublicServiceAndBearerNeedNoKeys(t *testing.T) {
	for _, d := range []Decl{PublicRoute(), ServiceRoute(ServiceRender), BearerRoute(BearerLiveScreen)} {
		if !admit(t, &fakeStore{}, d, uuid.Nil).Allowed {
			t.Errorf("%s must pass the key check", d)
		}
	}
}

func TestAdmit_BadEventIDIsInconclusive(t *testing.T) {
	adm := admit(t, &fakeStore{}, AnyOf(SourceEventParam("id"), EventRead), uuid.Nil)
	if adm.Allowed || adm.Conclusive {
		t.Errorf("%+v", adm)
	}
	if adm.Decide(false) || !adm.Decide(true) {
		t.Error("the gate decides an inconclusive check")
	}
}

func TestAdmit_ConclusiveDecisionIgnoresTheGate(t *testing.T) {
	if (Admission{Allowed: false, Conclusive: true}).Decide(true) || !(Admission{Allowed: true, Conclusive: true}).Decide(false) {
		t.Error("a conclusive check decides alone")
	}
}

func TestAdmit_EventGrantDoesNotOpenAPlatformScopeRoute(t *testing.T) {
	d := AnyOf(SourcePlatform, EventParticipantsList)
	st := &fakeStore{events: map[uuid.UUID][]Grant{evA: {{Role: EventOwner}}}}
	if adm := admit(t, st, d, evA); adm.Allowed || !adm.Conclusive {
		t.Errorf("an event owner is refused on a platform-scope route: %+v", adm)
	}
	if !admit(t, &fakeStore{platform: []Grant{{Role: AdminViewer}}}, d, evA).Allowed {
		t.Error("a platform grant holds the event key everywhere")
	}
}

func TestAdmit_AddressesNeverReachAnEventRole(t *testing.T) {
	d := AnyOf(SourcePlatform, PlatformAddressesRead)
	for _, r := range []RoleName{EventOwner, EventManager, EventModerator, AdminViewer, Sysadmin} {
		st := &fakeStore{platform: []Grant{{Role: r}}, events: map[uuid.UUID][]Grant{evA: {{Role: r}}}}
		if admit(t, st, d, uuid.Nil).Allowed {
			t.Errorf("%s reaches platform.addresses.read (owner decision Q7)", r)
		}
	}
	for _, r := range []RoleName{Admin, SuperAdmin} {
		if !admit(t, &fakeStore{platform: []Grant{{Role: r}}}, d, uuid.Nil).Allowed {
			t.Errorf("%s must hold platform.addresses.read", r)
		}
	}
}
