package handler

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/model/rbac"
)

// roleGrants is what the backfill makes for a user: the platform grant of today's platform role (none for user and
// public) and the event grants of the event managers.
type roleGrants struct {
	platform []authz.Grant
	events   map[uuid.UUID][]authz.Grant
}

func (g roleGrants) PlatformGrants(context.Context, authz.Subject) ([]authz.Grant, error) {
	return g.platform, nil
}

func (g roleGrants) EventGrants(_ context.Context, _ authz.Subject, id uuid.UUID) ([]authz.Grant, error) {
	return g.events[id], nil
}

func (g roleGrants) AllEventGrants(context.Context, authz.Subject) (map[uuid.UUID][]authz.Grant, error) {
	return g.events, nil
}

// legacyToGrant: today's platform role and the built-in role its backfilled grant names.
var legacyToGrant = map[rbac.Role]authz.RoleName{
	rbac.RoleSuperAdmin:  authz.SuperAdmin,
	rbac.RoleAdmin:       authz.Admin,
	rbac.RoleAdminViewer: authz.AdminViewer,
}

// keysModeCaller is one kind of caller of the matrix: the platform role the gate sees and the grants the keys see.
type keysModeCaller struct {
	label  string
	legacy rbac.Role
	grants func(eventID uuid.UUID) roleGrants
}

// keysModeCallers are every platform role and every built-in event role: a user with that role on the event and no
// platform role (the gate sees a plain user, as it does for event staff today).
func keysModeCallers() []keysModeCaller {
	var out []keysModeCaller
	for _, role := range []rbac.Role{rbac.RoleSuperAdmin, rbac.RoleAdmin, rbac.RoleAdminViewer, rbac.RoleUser} {
		out = append(out, keysModeCaller{label: string(role), legacy: role, grants: func(uuid.UUID) roleGrants {
			if name, ok := legacyToGrant[role]; ok {
				return roleGrants{platform: []authz.Grant{{Role: name}}}
			}
			return roleGrants{}
		}})
	}
	for _, r := range authz.BuiltinRoles() {
		if r.Scope != authz.ScopeEvent {
			continue
		}
		name := r.Name
		out = append(out, keysModeCaller{label: string(name), legacy: rbac.RoleUser, grants: func(eventID uuid.UUID) roleGrants {
			return roleGrants{events: map[uuid.UUID][]authz.Grant{eventID: {{Role: name}}}}
		}})
	}
	return out
}

// keysModeDisagreements runs the keys mode against the gate for every mounted route that is gated by a platform
// permission (not a route whose only gate is the PermSelf family, which admits every signed-in user and leaves the
// decision to the use case) and every caller: the "access matrix in keys mode against the legacy decisions" of plan P2.
// A route with several gates is admitted by the gate when it passes all of them. An inconclusive key check (a relation
// the use case checks) falls back to the gate, as in keyGate. It returns the routes where the answers differ,
// "METHOD /path | role", with what each said.
func keysModeDisagreements(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	eventID := uuid.Must(uuid.NewV7())
	selfFamily := func(g rbac.Permission) bool {
		return g == rbac.PermSelf || g == rbac.PermNotificationsSelf || g == rbac.PermBannersView
	}
	for _, s := range buildRoutePolicy(t) {
		if s.decl == nil || len(s.gates) == 0 {
			continue
		}
		if !slices.ContainsFunc(s.gates, func(g rbac.Permission) bool { return !selfFamily(g) }) {
			continue
		}
		for _, caller := range keysModeCallers() {
			subject := authz.Subject{UserID: uuid.Must(uuid.NewV7()), SignedIn: true}
			adm, err := authz.Admit(context.Background(), authz.NewEvaluator(caller.grants(eventID), nil), subject, *s.decl, eventID)
			if err != nil {
				t.Fatal(err)
			}
			legacy := true
			for _, gate := range s.gates {
				legacy = legacy && caller.legacy.HasPermission(gate)
			}
			if keys := adm.Decide(legacy); legacy != keys {
				out[fmt.Sprintf("%s %s | %s", s.method, s.path, caller.label)] = fmt.Sprintf("gate %v %v, keys %s %v", s.gates, legacy, s.decl, keys)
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

// readRouteList3Raw reads every line of a differences file as "key | reason": the key is all but the last column.
func readRouteList3Raw(t *testing.T, path string) map[string]string {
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
		i := strings.LastIndex(line, " | ")
		if i < 0 || strings.TrimSpace(line[i+3:]) == "" {
			t.Errorf("%s:%d: want \"key | reason\", got %q", path, n+1, line)
			continue
		}
		out[strings.Join(strings.Fields(line[:i]), " ")] = line[i+3:]
	}
	return out
}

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
		if strings.HasPrefix(line, "use-case ") || strings.Contains(parts[1], "@event") {
			continue // the event rows belong to TestKeysModeAgainstTheEventGate
		}
		out[strings.Join(strings.Fields(parts[0]), " ")+" | "+strings.TrimSpace(parts[1])] = parts[2]
	}
	return out
}
