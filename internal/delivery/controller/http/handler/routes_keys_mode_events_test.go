package handler

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/model/rbac"
)

// eventRoleGrants is a user with one platform role and/or one role at the event.
type eventRoleGrants struct {
	platform []authz.Grant
	event    []authz.Grant
}

func (g eventRoleGrants) PlatformGrants(context.Context, authz.Subject) ([]authz.Grant, error) {
	return g.platform, nil
}

func (g eventRoleGrants) EventGrants(context.Context, authz.Subject, uuid.UUID) ([]authz.Grant, error) {
	return g.event, nil
}

func (g eventRoleGrants) AllEventGrants(context.Context, authz.Subject) (map[uuid.UUID][]authz.Grant, error) {
	return nil, nil
}

// legacyEventClass is what the event gate of a route is today, read from the route's layers: "manage" (an owner or a
// moderator), "read" (any member, or platform events.read), "sensitive" / "export" (a manager, or platform events.write).
func legacyEventClass(layers []string) string {
	has := func(names ...string) bool {
		for _, l := range layers {
			for _, n := range names {
				if l == n {
					return true
				}
			}
		}
		return false
	}
	switch {
	case has("eventAnalytics.requireSensitive"):
		return "sensitive"
	case has("eventAnalytics.requireExport"):
		return "export"
	case has("event.requireManage", "messaging.requireManage", "mail.requireManage", "imageRegistry.requireManage"):
		return "manage"
	case has("event.requireRead", "messaging.requireRead", "mail.requireRead", "eventAnalytics.requireSections"):
		return "read"
	}
	return ""
}

// legacyEventAnswer is today's answer of the event gate of the class for a platform role and, when member is set, the
// legacy membership (owner, manager = moderator, viewer = observer).
func legacyEventAnswer(class string, platform rbac.Role, member string) bool {
	switch class {
	case "manage":
		return member == "owner" || member == "moderator"
	case "read":
		return member != "" || platform.HasPermission(rbac.PermEventsRead)
	case "sensitive", "export":
		return member == "owner" || member == "moderator" || platform.HasPermission(rbac.PermEventsWrite)
	}
	return false
}

type eventSubject struct {
	name     string
	platform rbac.Role
	grants   eventRoleGrants
	member   string
}

func eventSubjects() []eventSubject {
	at := func(r authz.RoleName) eventRoleGrants { return eventRoleGrants{event: []authz.Grant{{Role: r}}} }
	pl := func(r authz.RoleName) eventRoleGrants { return eventRoleGrants{platform: []authz.Grant{{Role: r}}} }
	return []eventSubject{
		{"event_owner", rbac.RoleUser, at(authz.EventOwner), "owner"},
		{"event_moderator", rbac.RoleUser, at(authz.EventModerator), "moderator"},
		{"event_observer", rbac.RoleUser, at(authz.EventObserver), "observer"},
		{"super_admin", rbac.RoleSuperAdmin, pl(authz.SuperAdmin), ""},
		{"admin", rbac.RoleAdmin, pl(authz.Admin), ""},
		{"admin_viewer", rbac.RoleAdminViewer, pl(authz.AdminViewer), ""},
		{"user", rbac.RoleUser, eventRoleGrants{}, ""},
	}
}

// eventKeysModeDisagreements runs the keys mode against today's event gate for every route that has one and every
// built-in role with a counterpart in today's model (the three event memberships and the platform roles). The key is
// "METHOD /path | role @event | gained|lost".
func eventKeysModeDisagreements(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	eventID := uuid.Must(uuid.NewV7())
	for _, s := range buildRoutePolicy(t) {
		if s.decl == nil || s.decl.Scope.Kind() != "event" {
			continue
		}
		class := legacyEventClass(s.layers)
		if class == "" {
			continue
		}
		for _, sub := range eventSubjects() {
			subject := authz.Subject{UserID: uuid.Must(uuid.NewV7()), SignedIn: true}
			adm, err := authz.Admit(context.Background(), authz.NewEvaluator(sub.grants, nil), subject, *s.decl, eventID)
			if err != nil {
				t.Fatal(err)
			}
			legacy := legacyEventAnswer(class, sub.platform, sub.member)
			if legacy != adm.Allowed {
				dir := "gained"
				if legacy {
					dir = "lost"
				}
				out[fmt.Sprintf("%s %s | %s @event | %s", s.method, s.path, sub.name, dir)] = fmt.Sprintf("gate %s %v, keys %s %v", class, legacy, s.decl, adm.Allowed)
			}
		}
	}
	return out
}

// The keys mode keeps today's answer of the event gate for every built-in role that exists today, except what is listed
// in testdata/routes.keys-mode-differences as "METHOD /path | role @event | gained|lost | reason" (one line per route),
// or by class: "class <layer> | role @event | gained|lost | reason" covers every route of that layer.
func TestKeysModeAgainstTheEventGate(t *testing.T) {
	listed := readEventDifferences(t)
	got := eventKeysModeDisagreements(t)
	classOf := map[string]string{}
	for _, s := range buildRoutePolicy(t) {
		classOf[s.method+" "+s.path] = legacyEventClass(s.layers)
	}
	used := map[string]bool{}
	var ids []string
	for id := range got {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		parts := strings.Split(id, " | ")
		route, role, dir := parts[0], parts[1], parts[2]
		switch {
		case listed[id] != "":
			used[id] = true
		case listed["class "+classOf[route]+" | "+role+" | "+dir] != "":
			used["class "+classOf[route]+" | "+role+" | "+dir] = true
		default:
			t.Errorf("%s: the keys mode differs from the event gate (%s); fix the declaration or list it in %s", id, got[id], keysModeDifferencesPath)
		}
	}
	for id := range listed {
		if !used[id] {
			t.Errorf("%s is listed in %s but nothing differs: drop the line", id, keysModeDifferencesPath)
		}
	}
}

// readEventDifferences reads the event rows of the differences file: those whose role column ends with " @event".
func readEventDifferences(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for key, reason := range readRouteList3Raw(t, keysModeDifferencesPath) {
		if strings.Contains(key, " @event | ") {
			out[key] = reason
		}
	}
	return out
}

// Every built-in event role without a counterpart today never passes a route the owner fails: the new roles only
// carve a part out of what the owner holds, plus the keys only they hold.
func TestNewEventRolesNeverExceedTheOwnerOnTheRoutes(t *testing.T) {
	eventID := uuid.Must(uuid.NewV7())
	subject := authz.Subject{UserID: uuid.Must(uuid.NewV7()), SignedIn: true}
	for _, s := range buildRoutePolicy(t) {
		if s.decl == nil || s.decl.Scope.Kind() != "event" {
			continue
		}
		owner, err := authz.Admit(context.Background(), authz.NewEvaluator(eventRoleGrants{event: []authz.Grant{{Role: authz.EventOwner}}}, nil), subject, *s.decl, eventID)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range authz.BuiltinRoles() {
			if r.Scope != authz.ScopeEvent || r.Name == authz.EventOwner {
				continue
			}
			adm, err := authz.Admit(context.Background(), authz.NewEvaluator(eventRoleGrants{event: []authz.Grant{{Role: r.Name}}}, nil), subject, *s.decl, eventID)
			if err != nil {
				t.Fatal(err)
			}
			if adm.Allowed && !owner.Allowed && adm.Conclusive {
				t.Errorf("%s %s: %s passes %s but event_owner does not", s.method, s.path, r.Name, s.decl)
			}
		}
	}
}
