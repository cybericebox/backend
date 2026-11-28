package protection_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/config"
	"github.com/cybericebox/backend/internal/delivery/controller/http/protection"
	"github.com/cybericebox/backend/internal/delivery/controller/http/response"
	authModel "github.com/cybericebox/backend/internal/model/auth"
	"github.com/cybericebox/backend/internal/model/rbac"
	authUseCase "github.com/cybericebox/backend/internal/useCase/auth"
)

type grantStore struct {
	platform []authz.Grant
	events   map[uuid.UUID][]authz.Grant
}

func (g grantStore) PlatformGrants(context.Context, authz.Subject) ([]authz.Grant, error) {
	return g.platform, nil
}

func (g grantStore) EventGrants(_ context.Context, _ authz.Subject, id uuid.UUID) ([]authz.Grant, error) {
	return g.events[id], nil
}

func (g grantStore) AllEventGrants(context.Context, authz.Subject) (map[uuid.UUID][]authz.Grant, error) {
	return g.events, nil
}

type modeCase struct {
	mode   string
	role   rbac.Role // the legacy role of the caller
	store  grantStore
	decl   authz.Decl
	perm   rbac.Permission
	path   string
	ranFor bool // out: the handler ran
}

// runMode sends one request through Route(decl, RequirePermission(perm)) under AUTHZ_MODE and returns the status and
// what was logged.
func runMode(t *testing.T, c *modeCase) (int, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var logged bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = prev })

	uc := &fakeUseCase{sessionResult: &authUseCase.SessionAuthResult{
		Claims: authModel.AuthClaims{SessionID: uuid.Must(uuid.NewV7()), UserID: uuid.Must(uuid.NewV7()), Role: c.role},
	}}
	cfg := config.AuthConfig{Hosts: config.HostsConfig{Root: "example.test", API: "api.example.test"}}
	cfg.Authz.Mode = c.mode
	p := protection.New(protection.Dependencies{UseCase: uc, Config: cfg, Authorizer: authz.NewEvaluator(c.store, nil)})
	r := gin.New()
	r.Use(response.WithErrorHandler)
	r.GET("/events/:id/x", p.Route(c.decl, p.RequirePermission(c.perm)), func(g *gin.Context) {
		c.ranFor = true
		g.Status(http.StatusOK)
	})
	r.GET("/x", p.Route(c.decl, p.RequirePermission(c.perm)), func(g *gin.Context) {
		c.ranFor = true
		g.Status(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, c.path, nil)
	req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "whatever"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code, logged.String()
}

var usersListDecl = authz.AnyOf(authz.SourcePlatform, authz.UsersList)

func TestKeysMode_TheKeyCheckDecidesInPlaceOfTheRole(t *testing.T) {
	// Legacy admin without a grant: the keys refuse.
	c := &modeCase{mode: "keys", role: rbac.RoleAdmin, decl: usersListDecl, perm: rbac.PermUsersRead, path: "/x"}
	if code, _ := runMode(t, c); code != http.StatusForbidden || c.ranFor {
		t.Fatalf("no grant: %d, handler ran %v; want 403", code, c.ranFor)
	}
	// A plain user with an admin_viewer grant: the keys admit.
	c = &modeCase{mode: "keys", role: rbac.RoleUser, store: grantStore{platform: []authz.Grant{{Role: authz.AdminViewer}}},
		decl: usersListDecl, perm: rbac.PermUsersRead, path: "/x"}
	if code, _ := runMode(t, c); code != http.StatusOK || !c.ranFor {
		t.Fatalf("grant: %d, handler ran %v; want 200", code, c.ranFor)
	}
}

func TestGateMode_TheRoleDecidesAndNothingIsLogged(t *testing.T) {
	c := &modeCase{mode: "gate", role: rbac.RoleAdmin, decl: usersListDecl, perm: rbac.PermUsersRead, path: "/x"}
	if code, logged := runMode(t, c); code != http.StatusOK || logged != "" {
		t.Fatalf("gate: %d %q; want 200 and a quiet log", code, logged)
	}
}

func TestCompareMode_GateDecidesAndDisagreementsAreLogged(t *testing.T) {
	// The gate admits, the keys refuse: the request passes, one line says why.
	c := &modeCase{mode: "compare", role: rbac.RoleAdmin, decl: usersListDecl, perm: rbac.PermUsersRead, path: "/x"}
	code, logged := runMode(t, c)
	if code != http.StatusOK || !c.ranFor {
		t.Fatalf("compare: %d, handler ran %v; the gate admits", code, c.ranFor)
	}
	for _, want := range []string{"authz disagreement", "GET /x", "users.list", "gate_allowed\":true", "keys_allowed\":false"} {
		if !strings.Contains(logged, want) {
			t.Errorf("log %q lacks %q", logged, want)
		}
	}
	if strings.Contains(logged, "@") {
		t.Errorf("log carries more than ids: %q", logged)
	}

	// The gate refuses, the keys admit: still refused, one line.
	c = &modeCase{mode: "compare", role: rbac.RoleUser, store: grantStore{platform: []authz.Grant{{Role: authz.Admin}}},
		decl: usersListDecl, perm: rbac.PermUsersRead, path: "/x"}
	code, logged = runMode(t, c)
	if code != http.StatusForbidden || c.ranFor || !strings.Contains(logged, "gate_allowed\":false") {
		t.Fatalf("compare, gate refuses: %d ran %v log %q", code, c.ranFor, logged)
	}

	// Agreement is silent.
	c = &modeCase{mode: "compare", role: rbac.RoleAdmin, store: grantStore{platform: []authz.Grant{{Role: authz.Admin}}},
		decl: usersListDecl, perm: rbac.PermUsersRead, path: "/x"}
	if code, logged = runMode(t, c); code != http.StatusOK || logged != "" {
		t.Fatalf("agreement: %d %q", code, logged)
	}
}

func TestKeysMode_EventScopeComesFromThePathAndOtherEventsAreNotReached(t *testing.T) {
	evA := uuid.Must(uuid.NewV7())
	evB := uuid.Must(uuid.NewV7())
	decl := authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsUpdate)
	store := grantStore{events: map[uuid.UUID][]authz.Grant{evA: {{Role: authz.EventModerator}}}}
	for path, want := range map[string]int{"/events/" + evA.String() + "/x": http.StatusOK, "/events/" + evB.String() + "/x": http.StatusForbidden} {
		c := &modeCase{mode: "keys", role: rbac.RoleUser, store: store, decl: decl, perm: rbac.PermSelf, path: path}
		if code, _ := runMode(t, c); code != want {
			t.Errorf("%s: %d, want %d", path, code, want)
		}
	}
}

func TestKeysMode_ARelationRouteLetsTheCallerThroughToTheUseCase(t *testing.T) {
	decl := authz.AnyOf(authz.SourceObject("exercise"), authz.ExercisesUpdate).Or(authz.RelAuthor)
	c := &modeCase{mode: "keys", role: rbac.RoleUser, decl: decl, perm: rbac.PermSelf, path: "/x"}
	if code, _ := runMode(t, c); code != http.StatusOK {
		t.Fatalf("author relation: %d; the use case decides the relation", code)
	}
	decl = authz.AnyOf(authz.SourceObject("exercise"), authz.ExercisesUpdate)
	c = &modeCase{mode: "keys", role: rbac.RoleUser, decl: decl, perm: rbac.PermSelf, path: "/x"}
	if code, _ := runMode(t, c); code != http.StatusForbidden {
		t.Fatalf("no relation and no key: %d, want 403", code)
	}
}

func TestKeysMode_InconclusiveChecksFallBackToTheGate(t *testing.T) {
	relation := authz.AnyOf(authz.SourceObject("exercise"), authz.ExercisesUpdate).Or(authz.RelAuthor)
	// The gate refuses a plain user: the relation must not widen it.
	c := &modeCase{mode: "keys", role: rbac.RoleUser, decl: relation, perm: rbac.PermUsersRead, path: "/x"}
	if code, _ := runMode(t, c); code != http.StatusForbidden || c.ranFor {
		t.Fatalf("relation, gate refuses: %d ran %v; want 403", code, c.ranFor)
	}
	// The gate admits: the use case then checks the relation.
	c = &modeCase{mode: "keys", role: rbac.RoleAdmin, decl: relation, perm: rbac.PermUsersRead, path: "/x"}
	if code, _ := runMode(t, c); code != http.StatusOK {
		t.Fatalf("relation, gate admits: %d; want 200", code)
	}
	// An event the path does not name as an id: the gate decides.
	byPath := authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsUpdate)
	c = &modeCase{mode: "keys", role: rbac.RoleUser, decl: byPath, perm: rbac.PermUsersRead, path: "/events/not-an-id/x"}
	if code, _ := runMode(t, c); code != http.StatusForbidden || c.ranFor {
		t.Fatalf("bad event id, gate refuses: %d ran %v; want 403", code, c.ranFor)
	}
	c = &modeCase{mode: "keys", role: rbac.RoleAdmin, decl: byPath, perm: rbac.PermUsersRead, path: "/events/not-an-id/x"}
	if code, _ := runMode(t, c); code != http.StatusOK {
		t.Fatalf("bad event id, gate admits: %d; want 200", code)
	}
}

func TestCompareMode_OnlyADifferenceIsLogged(t *testing.T) {
	// Both refuse: silent.
	c := &modeCase{mode: "compare", role: rbac.RoleUser, decl: usersListDecl, perm: rbac.PermUsersRead, path: "/x"}
	if code, logged := runMode(t, c); code != http.StatusForbidden || logged != "" {
		t.Fatalf("both refuse: %d %q; want 403 and a quiet log", code, logged)
	}
	// An inconclusive check is no disagreement, whatever the gate says.
	relation := authz.AnyOf(authz.SourceObject("exercise"), authz.ExercisesUpdate).Or(authz.RelAuthor)
	for _, role := range []rbac.Role{rbac.RoleUser, rbac.RoleAdmin} {
		c = &modeCase{mode: "compare", role: role, decl: relation, perm: rbac.PermUsersRead, path: "/x"}
		if _, logged := runMode(t, c); logged != "" {
			t.Fatalf("inconclusive, role %s: logged %q", role, logged)
		}
	}
}

// The route gate puts the guard of the mode on the request, with the route's own decision for the event in the path, so
// the checks inside handlers and use cases follow the same mode.
func TestTheGuardTravelsWithTheRequest(t *testing.T) {
	event := uuid.Must(uuid.NewV7())
	for _, mode := range []string{"gate", "compare", "keys"} {
		var sawMode authz.Mode
		var routeAllowed, routeKnown bool
		gin.SetMode(gin.TestMode)
		uc := &fakeUseCase{sessionResult: &authUseCase.SessionAuthResult{
			Claims: authModel.AuthClaims{SessionID: uuid.Must(uuid.NewV7()), UserID: uuid.Must(uuid.NewV7()), Role: rbac.RoleUser},
		}}
		cfg := config.AuthConfig{Hosts: config.HostsConfig{Root: "example.test", API: "api.example.test"}}
		cfg.Authz.Mode = mode
		store := grantStore{events: map[uuid.UUID][]authz.Grant{event: {{Role: authz.EventObserver}}}}
		p := protection.New(protection.Dependencies{UseCase: uc, Config: cfg, Authorizer: authz.NewEvaluator(store, nil)})
		r := gin.New()
		r.Use(response.WithErrorHandler)
		decl := authz.AnyOf(authz.SourceEventParam("id"), authz.EventRead)
		r.GET("/events/:id/x", p.Route(decl, p.RequirePermission(rbac.PermSelf)), func(g *gin.Context) {
			sawMode = authz.ModeOf(g.Request.Context())
			if h, ok := authz.HoldsFrom(g.Request.Context()); ok {
				routeAllowed, routeKnown = h.Route(event)
			}
			g.Status(http.StatusOK)
		})
		req := httptest.NewRequest(http.MethodGet, "/events/"+event.String()+"/x", nil)
		req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "whatever"})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d", mode, w.Code)
		}
		wantMode := authz.Mode(mode)
		if mode == "gate" {
			wantMode = authz.ModeGate
		}
		if sawMode != wantMode {
			t.Errorf("%s: the handler sees mode %q", mode, sawMode)
		}
		if mode != "gate" && (!routeKnown || !routeAllowed) {
			t.Errorf("%s: the route decision for the event is missing (%v %v)", mode, routeKnown, routeAllowed)
		}
	}
}
