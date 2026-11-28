package eventManager_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/authz/authztest"
	eventManagerModel "github.com/cybericebox/backend/internal/model/eventManager"
	"github.com/cybericebox/backend/internal/model/rbac"
	eventManager "github.com/cybericebox/backend/internal/useCase/eventManager"
)

type fakeMemberships struct {
	members map[string]eventManagerModel.EventManager
	err     error
}

func (f fakeMemberships) Get(_ context.Context, eventID, userID uuid.UUID) (eventManagerModel.EventManager, error) {
	if f.err != nil {
		return eventManagerModel.EventManager{}, f.err
	}
	m, ok := f.members[eventID.String()+":"+userID.String()]
	if !ok {
		return eventManagerModel.EventManager{}, eventManagerModel.ErrEventManagerNotFound.Err()
	}
	return m, nil
}

func managerKey(eventID, userID uuid.UUID) string { return eventID.String() + ":" + userID.String() }

func TestRequireManageAllowsOwnerAndManagerForTheirOwnEvent(t *testing.T) {
	firstEvent := uuid.Must(uuid.NewV7())
	secondEvent := uuid.Must(uuid.NewV7())
	owner := uuid.Must(uuid.NewV7())
	manager := uuid.Must(uuid.NewV7())
	now := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)

	ownerMembership, _ := eventManagerModel.New(firstEvent, owner, eventManagerModel.RoleOwner, now)
	managerMembership, _ := eventManagerModel.New(secondEvent, manager, eventManagerModel.RoleManager, now)
	uc := eventManager.NewAccessUseCase(fakeMemberships{members: map[string]eventManagerModel.EventManager{
		managerKey(firstEvent, owner):    ownerMembership,
		managerKey(secondEvent, manager): managerMembership,
	}})

	if err := uc.RequireManage(context.Background(), firstEvent, owner); err != nil {
		t.Fatalf("owner: %v", err)
	}
	if err := uc.RequireManage(context.Background(), secondEvent, manager); err != nil {
		t.Fatalf("manager: %v", err)
	}
}

func TestRequireManageRejectsViewerAndMembershipForAnotherEvent(t *testing.T) {
	firstEvent := uuid.Must(uuid.NewV7())
	secondEvent := uuid.Must(uuid.NewV7())
	viewer := uuid.Must(uuid.NewV7())
	now := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)
	viewerMembership, _ := eventManagerModel.New(firstEvent, viewer, eventManagerModel.RoleViewer, now)
	uc := eventManager.NewAccessUseCase(fakeMemberships{members: map[string]eventManagerModel.EventManager{
		managerKey(firstEvent, viewer): viewerMembership,
	}})

	if err := uc.RequireManage(context.Background(), firstEvent, viewer); !errors.Is(err, eventManagerModel.ErrEventManagementForbidden.Err()) {
		t.Fatalf("viewer: got %v", err)
	}
	if err := uc.RequireManage(context.Background(), secondEvent, viewer); !errors.Is(err, eventManagerModel.ErrEventManagementForbidden.Err()) {
		t.Fatalf("other event: got %v", err)
	}
}

func TestRequireReadAllowsViewerForOwnEvent(t *testing.T) {
	eventID := uuid.Must(uuid.NewV7())
	viewer := uuid.Must(uuid.NewV7())
	membership, _ := eventManagerModel.New(eventID, viewer, eventManagerModel.RoleViewer, time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC))
	uc := eventManager.NewAccessUseCase(fakeMemberships{members: map[string]eventManagerModel.EventManager{managerKey(eventID, viewer): membership}})
	if err := uc.RequireRead(context.Background(), eventID, viewer); err != nil {
		t.Fatalf("RequireRead: %v", err)
	}
	if err := uc.RequireManage(context.Background(), eventID, viewer); !errors.Is(err, eventManagerModel.ErrEventManagementForbidden.Err()) {
		t.Fatalf("RequireManage viewer: %v", err)
	}
}

func TestPlatformStaffWithEventsReadReadsEveryEventWithoutWriting(t *testing.T) {
	eventID := uuid.Must(uuid.NewV7())
	uc := eventManager.NewAccessUseCase(fakeMemberships{})
	for _, role := range []rbac.Role{rbac.RoleAdmin, rbac.RoleAdminViewer} {
		actor := uuid.Must(uuid.NewV7())
		ctx := rbac.ContextWithCurrentUserSession(context.Background(), rbac.Claims{UserID: actor, Role: role})
		if err := uc.RequireRead(ctx, eventID, actor); err != nil {
			t.Fatalf("%s RequireRead: %v", role, err)
		}
		if err := uc.RequireManage(ctx, eventID, actor); !errors.Is(err, eventManagerModel.ErrEventManagementForbidden.Err()) {
			t.Fatalf("%s RequireManage: got %v", role, err)
		}
	}
}

func TestPlainUserWithoutMembershipStillCannotRead(t *testing.T) {
	eventID, actor := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	uc := eventManager.NewAccessUseCase(fakeMemberships{})
	ctx := rbac.ContextWithCurrentUserSession(context.Background(), rbac.Claims{UserID: actor, Role: rbac.RoleUser})
	if err := uc.RequireRead(ctx, eventID, actor); !errors.Is(err, eventManagerModel.ErrEventManagementForbidden.Err()) {
		t.Fatalf("got %v", err)
	}
	// Claims of another user never widen the checked user's access.
	admin := rbac.ContextWithCurrentUserSession(context.Background(), rbac.Claims{UserID: uuid.Must(uuid.NewV7()), Role: rbac.RoleAdmin})
	if err := uc.RequireRead(admin, eventID, actor); !errors.Is(err, eventManagerModel.ErrEventManagementForbidden.Err()) {
		t.Fatalf("other user's claims: got %v", err)
	}
}

func TestAssignedManagerAdminCanManage(t *testing.T) {
	eventID, actor := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	membership, _ := eventManagerModel.New(eventID, actor, eventManagerModel.RoleManager, time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC))
	uc := eventManager.NewAccessUseCase(fakeMemberships{members: map[string]eventManagerModel.EventManager{managerKey(eventID, actor): membership}})
	ctx := rbac.ContextWithCurrentUserSession(context.Background(), rbac.Claims{UserID: actor, Role: rbac.RoleAdmin})
	if err := uc.RequireManage(ctx, eventID, actor); err != nil {
		t.Fatalf("RequireManage: %v", err)
	}
	if err := uc.RequireRead(ctx, eventID, actor); err != nil {
		t.Fatalf("RequireRead: %v", err)
	}
}

// TestKeyChecksAgainstTheMembershipChecksForEveryRole runs RequireManage and RequireRead in the three modes for every
// built-in role that exists today: the compare mode answers like the gate, the keys mode like the keys, and the keys
// differ from the gate only where listed.
func TestKeyChecksAgainstTheMembershipChecksForEveryRole(t *testing.T) {
	event := uuid.Must(uuid.NewV7())
	now := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)
	type subject struct {
		name       string
		legacy     rbac.Role
		store      authz.GrantStore
		membership *eventManagerModel.Role
		// today's answers, and the keys answers where they differ
		manage, read         bool
		keysManage, keysRead bool
	}
	owner, moderator, viewer := eventManagerModel.RoleOwner, eventManagerModel.RoleManager, eventManagerModel.RoleViewer
	subjects := []subject{
		{"event_owner", rbac.RoleUser, authztest.AtEvent(event, authz.EventOwner), &owner, true, true, true, true},
		{"event_moderator", rbac.RoleUser, authztest.AtEvent(event, authz.EventModerator), &moderator, true, true, true, true},
		{"event_observer", rbac.RoleUser, authztest.AtEvent(event, authz.EventObserver), &viewer, false, true, false, true},
		{"admin", rbac.RoleAdmin, authztest.Platform(authz.Admin), nil, false, true, false, true},
		{"admin_viewer", rbac.RoleAdminViewer, authztest.Platform(authz.AdminViewer), nil, false, true, false, true},
		// super_admin holds "*": the keys reach manage in every event, the membership check asks for a membership.
		{"super_admin", rbac.RoleSuperAdmin, authztest.Platform(authz.SuperAdmin), nil, false, true, true, true},
		{"user", rbac.RoleUser, authztest.Store{}, nil, false, false, false, false},
	}
	for _, s := range subjects {
		user := uuid.Must(uuid.NewV7())
		members := map[string]eventManagerModel.EventManager{}
		if s.membership != nil {
			m, _ := eventManagerModel.New(event, user, *s.membership, now)
			members[managerKey(event, user)] = m
		}
		uc := eventManager.NewAccessUseCase(fakeMemberships{members: members})
		for _, mode := range []authz.Mode{authz.ModeGate, authz.ModeCompare, authz.ModeKeys} {
			ctx := authztest.Context(context.Background(), mode, s.store, user, s.legacy)
			wantManage, wantRead := s.manage, s.read
			if mode == authz.ModeKeys {
				wantManage, wantRead = s.keysManage, s.keysRead
			}
			if got := uc.RequireManage(ctx, event, user) == nil; got != wantManage {
				t.Errorf("%s %s: RequireManage %v, want %v", s.name, mode, got, wantManage)
			}
			if got := uc.RequireRead(ctx, event, user) == nil; got != wantRead {
				t.Errorf("%s %s: RequireRead %v, want %v", s.name, mode, got, wantRead)
			}
			// Another event: nobody holds anything there by membership; platform reach stays.
			other := uuid.Must(uuid.NewV7())
			if mode == authz.ModeKeys && s.membership != nil && uc.RequireRead(ctx, other, user) == nil {
				t.Errorf("%s: an event grant reaches another event", s.name)
			}
		}
	}
}

// A check made for a user other than the caller never asks the keys (the key check speaks for the caller only).
func TestKeyChecksSpeakForTheCallerOnly(t *testing.T) {
	event := uuid.Must(uuid.NewV7())
	caller, other := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	uc := eventManager.NewAccessUseCase(fakeMemberships{})
	ctx := authztest.Context(context.Background(), authz.ModeKeys, authztest.Platform(authz.SuperAdmin), caller, rbac.RoleSuperAdmin)
	if err := uc.RequireManage(ctx, event, other); err == nil {
		t.Fatal("the caller's keys opened a check for another user")
	}
}
