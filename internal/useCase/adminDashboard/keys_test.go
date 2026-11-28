package adminDashboard_test

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/authz/authztest"
	"github.com/cybericebox/backend/internal/model/rbac"
	adminDashboard "github.com/cybericebox/backend/internal/useCase/adminDashboard"
)

// The dashboard opens for the admin-tier roles by today's rule and for the holders of any block key by key (A.4.1 item
// 10): the same set for every role of today's model; the sysadmin, new, holds the infrastructure block's key.
func TestDashboardTierByKeysAgainstTheGate(t *testing.T) {
	for _, s := range []struct {
		name   string
		legacy rbac.Role
		store  authz.GrantStore
		gate   bool
		keys   bool
	}{
		{"super_admin", rbac.RoleSuperAdmin, authztest.Platform(authz.SuperAdmin), true, true},
		{"admin", rbac.RoleAdmin, authztest.Platform(authz.Admin), true, true},
		{"admin_viewer", rbac.RoleAdminViewer, authztest.Platform(authz.AdminViewer), true, true},
		{"user", rbac.RoleUser, authztest.Store{}, false, false},
		{"sysadmin (no counterpart)", rbac.RoleUser, authztest.Platform(authz.Sysadmin), false, true},
		{"cyberbrain_user (no counterpart)", rbac.RoleUser, authztest.Platform(authz.CyberbrainUser), false, false},
	} {
		user := uuid.Must(uuid.NewV7())
		for mode, want := range map[authz.Mode]bool{authz.ModeGate: s.gate, authz.ModeCompare: s.gate, authz.ModeKeys: s.keys} {
			ctx := authztest.Context(context.Background(), mode, s.store, user, s.legacy)
			if got := adminDashboard.SeesAny(ctx); got != want {
				t.Errorf("%s %s: got %v, want %v", s.name, mode, got, want)
			}
		}
	}
}
