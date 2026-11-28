package middleware_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/authz/authztest"
	"github.com/cybericebox/backend/internal/delivery/controller/http/middleware"
	eventManagerModel "github.com/cybericebox/backend/internal/model/eventManager"
	"github.com/cybericebox/backend/internal/model/rbac"
)

// Personal data by event.personal-data.read against today's rule (owner and moderators, platform events.read) for every
// role of today's model, in the three modes.
func TestSeesEventPersonalDataByKeysAgainstTheGate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	event := uuid.Must(uuid.NewV7())
	for _, s := range []struct {
		name   string
		legacy rbac.Role
		store  authz.GrantStore
		manage bool
		want   bool
	}{
		{"event_owner", rbac.RoleUser, authztest.AtEvent(event, authz.EventOwner), true, true},
		{"event_moderator", rbac.RoleUser, authztest.AtEvent(event, authz.EventModerator), true, true},
		{"event_observer", rbac.RoleUser, authztest.AtEvent(event, authz.EventObserver), false, false},
		{"admin_viewer", rbac.RoleAdminViewer, authztest.Platform(authz.AdminViewer), false, true},
		{"admin", rbac.RoleAdmin, authztest.Platform(authz.Admin), false, true},
		{"super_admin", rbac.RoleSuperAdmin, authztest.Platform(authz.SuperAdmin), false, true},
		{"user", rbac.RoleUser, authztest.Store{}, false, false},
	} {
		user := uuid.Must(uuid.NewV7())
		requireManage := func(context.Context, uuid.UUID, uuid.UUID) error {
			if s.manage {
				return nil
			}
			return eventManagerModel.ErrEventManagementForbidden.Err()
		}
		for _, mode := range []authz.Mode{authz.ModeGate, authz.ModeCompare, authz.ModeKeys} {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("GET", "/", nil).WithContext(authztest.Context(context.Background(), mode, s.store, user, s.legacy))
			got, err := middleware.SeesEventPersonalData(c, event, requireManage)
			if err != nil || got != s.want {
				t.Errorf("%s %s: got %v %v, want %v", s.name, mode, got, err, s.want)
			}
		}
	}
}
