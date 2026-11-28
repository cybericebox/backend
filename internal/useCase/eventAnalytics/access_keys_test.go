package eventAnalytics_test

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/authz/authztest"
	eventAnalyticsModel "github.com/cybericebox/backend/internal/model/eventAnalytics"
	eventManagerModel "github.com/cybericebox/backend/internal/model/eventManager"
	"github.com/cybericebox/backend/internal/model/rbac"
	"github.com/cybericebox/backend/internal/useCase/eventAnalytics"
)

// The analytics levels by key (sections, sensitive, export, people) against today's ResolveAccess, for every role that
// exists today, in the three modes. The keys agree with the gate for all of them.
func TestAnalyticsAccessByKeysAgainstTheGateForEveryRole(t *testing.T) {
	event := uuid.Must(uuid.NewV7())
	type subject struct {
		name   string
		legacy rbac.Role
		store  authz.GrantStore
		member *eventManagerModel.Role
	}
	owner, moderator, viewer := eventManagerModel.RoleOwner, eventManagerModel.RoleManager, eventManagerModel.RoleViewer
	subjects := []subject{
		{"event_owner", rbac.RoleUser, authztest.AtEvent(event, authz.EventOwner), &owner},
		{"event_moderator", rbac.RoleUser, authztest.AtEvent(event, authz.EventModerator), &moderator},
		{"event_observer", rbac.RoleUser, authztest.AtEvent(event, authz.EventObserver), &viewer},
		{"event_analyst", rbac.RoleUser, authztest.AtEvent(event, authz.EventAnalyst), nil},
		{"super_admin", rbac.RoleSuperAdmin, authztest.Platform(authz.SuperAdmin), nil},
		{"admin", rbac.RoleAdmin, authztest.Platform(authz.Admin), nil},
		{"admin_viewer", rbac.RoleAdminViewer, authztest.Platform(authz.AdminViewer), nil},
		{"user", rbac.RoleUser, authztest.Store{}, nil},
	}
	for _, s := range subjects {
		user := uuid.Must(uuid.NewV7())
		members := fakeMemberships{}
		if s.member != nil {
			members[user] = *s.member
		}
		uc := eventAnalytics.New(eventAnalytics.Dependencies{Memberships: members})
		viewerClaims := rbac.Claims{UserID: user, Role: s.legacy}
		access := func(mode authz.Mode) eventAnalyticsModel.Access {
			ctx := authztest.Context(context.Background(), mode, s.store, user, s.legacy)
			a, err := uc.EventAnalyticsAccess(ctx, event, viewerClaims)
			if err != nil {
				t.Fatal(err)
			}
			return a
		}
		gate, compare, keys := access(authz.ModeGate), access(authz.ModeCompare), access(authz.ModeKeys)
		if compare != gate {
			t.Errorf("%s: compare %+v, gate %+v", s.name, compare, gate)
		}
		want := gate
		if s.name == "event_analyst" {
			// No counterpart today: a new role that reads the counts and nothing else.
			want = eventAnalyticsModel.Access{Sections: true}
		}
		if keys != want {
			t.Errorf("%s: keys %+v, want %+v (gate %+v)", s.name, keys, want, gate)
		}
	}
}
