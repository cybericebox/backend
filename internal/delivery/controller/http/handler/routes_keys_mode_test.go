package handler

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/model/rbac"
)

// roleGrants is the grant the backfill makes for today's platform role (none for user and public).
type roleGrants struct{ platform []authz.Grant }

func (g roleGrants) PlatformGrants(context.Context, authz.Subject) ([]authz.Grant, error) {
	return g.platform, nil
}

func (g roleGrants) EventGrants(context.Context, authz.Subject, uuid.UUID) ([]authz.Grant, error) {
	return nil, nil
}

func (g roleGrants) AllEventGrants(context.Context, authz.Subject) (map[uuid.UUID][]authz.Grant, error) {
	return nil, nil
}

// legacyToGrant: today's platform role and the built-in role its backfilled grant names.
var legacyToGrant = map[rbac.Role]authz.RoleName{
	rbac.RoleSuperAdmin:  authz.SuperAdmin,
	rbac.RoleAdmin:       authz.Admin,
	rbac.RoleAdminViewer: authz.AdminViewer,
}

// keysModeDisagreements runs the keys mode against the gate for every mounted route that is gated by a platform
// permission (not the PermSelf family, whose gate admits every signed-in user and leaves the decision to the use case)
// and every platform role: the "access matrix in keys mode against the legacy decisions" of plan P2. It returns the
// routes where they differ, "METHOD /path | role", with what each said.
func keysModeDisagreements(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	eventID := uuid.Must(uuid.NewV7())
	for _, s := range buildRoutePolicy(t) {
		if s.decl == nil || len(s.gates) != 1 {
			continue
		}
		gate := s.gates[0]
		if gate == rbac.PermSelf || gate == rbac.PermNotificationsSelf || gate == rbac.PermBannersView {
			continue
		}
		for _, role := range []rbac.Role{rbac.RoleSuperAdmin, rbac.RoleAdmin, rbac.RoleAdminViewer, rbac.RoleUser} {
			var grants roleGrants
			if name, ok := legacyToGrant[role]; ok {
				grants.platform = []authz.Grant{{Role: name}}
			}
			subject := authz.Subject{UserID: uuid.Must(uuid.NewV7()), SignedIn: true}
			adm, err := authz.Admit(context.Background(), authz.NewEvaluator(grants, nil), subject, *s.decl, eventID)
			if err != nil {
				t.Fatal(err)
			}
			if legacy := role.HasPermission(gate); legacy != adm.Allowed {
				out[fmt.Sprintf("%s %s | %s", s.method, s.path, role)] = fmt.Sprintf("gate %s %v, keys %s %v", gate, legacy, s.decl, adm.Allowed)
			}
		}
	}
	return out
}

// The keys mode keeps today's answer of the platform-permission gate for every built-in platform role, except the
// changes listed in testdata/routes.keys-mode-differences.
func TestKeysModeAgainstTheGate(t *testing.T) {
	listed := map[string]string{}
	for id, reason := range readRouteList3(t, keysModeDifferencesPath) {
		listed[id] = reason
	}
	got := keysModeDisagreements(t)
	var ids []string
	for id := range got {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if _, ok := listed[id]; !ok {
			t.Errorf("%s: the keys mode differs from the gate (%s); fix the declaration or list the change on purpose in %s", id, got[id], keysModeDifferencesPath)
		}
	}
	for id := range listed {
		if _, ok := got[id]; !ok {
			t.Errorf("%s is listed in %s but the keys mode and the gate agree: drop the line", id, keysModeDifferencesPath)
		}
	}
}

const keysModeDifferencesPath = "testdata/routes.keys-mode-differences"

// readRouteList3 reads "METHOD /api/path | role | reason" lines keyed by "METHOD /api/path | role".
func readRouteList3(t *testing.T, path string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	out := map[string]string{}
	for n, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, " | ", 3)
		if len(parts) != 3 || strings.TrimSpace(parts[2]) == "" {
			t.Errorf("%s:%d: want \"METHOD /api/path | role | reason\", got %q", path, n+1, line)
			continue
		}
		out[strings.Join(strings.Fields(parts[0]), " ")+" | "+strings.TrimSpace(parts[1])] = parts[2]
	}
	return out
}
