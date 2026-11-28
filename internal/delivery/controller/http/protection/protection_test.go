package protection_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"
	"go.uber.org/mock/gomock"

	"github.com/cybericebox/backend/internal/config"
	"github.com/cybericebox/backend/internal/delivery/controller/http/audit"
	"github.com/cybericebox/backend/internal/delivery/controller/http/protection"
	"github.com/cybericebox/backend/internal/delivery/controller/http/response"
	postgresMocks "github.com/cybericebox/backend/internal/delivery/repository/postgres/mocks"
	"github.com/cybericebox/backend/internal/model"
	authModel "github.com/cybericebox/backend/internal/model/auth"
	"github.com/cybericebox/backend/internal/model/rbac"
	secondFactorModel "github.com/cybericebox/backend/internal/model/secondFactor"
	adminAuditUseCase "github.com/cybericebox/backend/internal/useCase/adminAudit"
	authUseCase "github.com/cybericebox/backend/internal/useCase/auth"
	"github.com/cybericebox/backend/pkg/overload"
)

// fakeUseCase is a hand-written stand-in for the auth use case: OpenSession fails with sessionErr (a garbage,
// expired or revoked cookie), otherwise LoadCaller answers with loadErr or the claims of sessionResult. calls
// records the order of the steps.
type fakeUseCase struct {
	sessionResult *authUseCase.SessionAuthResult
	sessionErr    error
	loadErr       error
	reissue       string
	calls         []string
	auditEntries  []adminAuditUseCase.Entry
	auditCtxErr   error
	// enrolmentRequired is the answer of EnrolmentRequired (a super administrator without a second factor).
	enrolmentRequired bool
}

func (f *fakeUseCase) OpenSession(_ string) (authUseCase.SessionPass, error) {
	f.calls = append(f.calls, "open")
	if f.sessionErr != nil {
		return authUseCase.SessionPass{}, f.sessionErr
	}
	pass := authUseCase.SessionPass{}
	if f.sessionResult != nil {
		pass.Ticket.SessionID, pass.Ticket.UserID = f.sessionResult.Claims.SessionID, f.sessionResult.Claims.UserID
	}
	return pass, nil
}

func (f *fakeUseCase) LoadCaller(_ context.Context, _ authUseCase.SessionPass) (authModel.AuthClaims, error) {
	f.calls = append(f.calls, "load")
	if f.loadErr != nil {
		return authModel.AuthClaims{}, f.loadErr
	}
	return f.sessionResult.Claims, nil
}

func (f *fakeUseCase) ReissueCookie(_ authUseCase.SessionPass) (string, bool) {
	return f.reissue, f.reissue != ""
}

func (f *fakeUseCase) SignOut(_ context.Context, _ uuid.UUID) error { return nil }
func (f *fakeUseCase) StepUpState(context.Context, uuid.UUID) (secondFactorModel.StepUp, error) {
	return secondFactorModel.StepUp{}, nil
}
func (f *fakeUseCase) EnrolmentRequired(context.Context, authModel.AuthClaims) (bool, error) {
	return f.enrolmentRequired, nil
}
func (f *fakeUseCase) RecordAdminAction(ctx context.Context, entry adminAuditUseCase.Entry) error {
	f.auditCtxErr = ctx.Err()
	f.auditEntries = append(f.auditEntries, entry)
	return nil
}

func newProt(uc protection.IUseCase) *protection.Protection {
	return protection.New(
		protection.Dependencies{
			UseCase: uc,
			Config:  config.AuthConfig{Hosts: config.HostsConfig{Root: "example.test", API: "api.example.test", ID: "id.example.test", Admin: "admin.example.test", Exercises: "exercises.example.test", EventDomain: "example.test"}},
		},
	)
}

// findCookie returns the named Set-Cookie from the recorder, or nil.
func findCookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestRequireAuthentication_NoCookie_401(t *testing.T) {
	gin.SetMode(gin.TestMode)
	p := newProt(&fakeUseCase{})
	r := gin.New()
	r.Use(response.WithErrorHandler, p.RequireAPIHost, p.RequirePermission(rbac.PermSelf))
	r.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })

	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Host = "api.example.test"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", w.Code)
	}
	// An absent cookie is its own error (the client can see its own request,
	// nothing to hide) — distinct from a cookie that fails validation.
	if !strings.Contains(w.Body.String(), "Session cookie is missing") {
		t.Fatalf("want ErrAuthMissingSessionCookie message, got body %s", w.Body.String())
	}
}

func TestRequireAuthentication_ValidSession_PopulatesContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	uid := uuid.Must(uuid.NewV7())
	sid := uuid.Must(uuid.NewV7())
	p := newProt(
		&fakeUseCase{
			sessionResult: &authUseCase.SessionAuthResult{
				Claims: authModel.AuthClaims{SessionID: sid, UserID: uid, Role: "user"},
			},
		},
	)
	r := gin.New()
	r.Use(response.WithErrorHandler, p.RequireAPIHost, p.RequirePermission(rbac.PermSelf))
	var gotUser uuid.UUID
	var gotSession uuid.UUID
	var gotRole rbac.Role
	r.GET(
		"/x", func(c *gin.Context) {
			cl, _ := rbac.CurrentUserSessionFromContext(c.Request.Context())
			gotUser, gotSession, gotRole = cl.UserID, cl.SessionID, cl.Role
			c.Status(http.StatusOK)
		},
	)

	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Host = "api.example.test"
	req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "whatever"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	if gotUser != uid || gotSession != sid || gotRole != rbac.RoleUser {
		t.Fatalf("context not populated: user=%v session=%v role=%v", gotUser, gotSession, gotRole)
	}
}

// TestResolveAuth_InvalidSessionCookie_ClearsSessionCookie verifies that when
// ValidateSessionCookie returns an error (stale/invalid cookie), resolveAuth
// (via RequireAuthentication) clears the session cookie so the browser stops
// resending a dead credential. Absent cookie must NOT clear anything (nothing
// to clear).
func TestResolveAuth_InvalidSessionCookie_ClearsSessionCookie(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("invalid session cookie is cleared", func(t *testing.T) {
		uc := &fakeUseCase{sessionErr: errAuthFailed}
		p := newProt(uc)
		r := gin.New()
		r.Use(response.WithErrorHandler, p.RequireAPIHost, p.RequirePermission(rbac.PermSelf))
		r.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })

		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Host = "api.example.test"
		req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "stale-session"})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("want 401, got %d", w.Code)
		}
		cleared := findCookie(w, authModel.SessionCookie)
		if cleared == nil {
			t.Fatal(
				"session cookie must be cleared (Set-Cookie with MaxAge<0) on validation failure, but no Set-Cookie found",
			)
		}
		if cleared.MaxAge >= 0 {
			t.Errorf("session cookie MaxAge: want <0 (clear), got %d", cleared.MaxAge)
		}
	})

	t.Run("absent session cookie does not emit Set-Cookie", func(t *testing.T) {
		uc := &fakeUseCase{sessionErr: errAuthFailed}
		p := newProt(uc)
		r := gin.New()
		r.Use(response.WithErrorHandler, p.RequireAPIHost, p.RequirePermission(rbac.PermSelf))
		r.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })

		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Host = "api.example.test"
		// deliberately no session cookie
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("want 401, got %d", w.Code)
		}
		if c := findCookie(w, authModel.SessionCookie); c != nil {
			t.Errorf(
				"absent cookie: must not emit Set-Cookie for %q, but got one (MaxAge=%d)",
				authModel.SessionCookie,
				c.MaxAge,
			)
		}
	})
}

func TestRequireAuthentication_SessionValidationFailurePreservesCookie(t *testing.T) {
	gin.SetMode(gin.TestMode)
	p := newProt(&fakeUseCase{sessionErr: model.ErrPlatform.Err()})
	r := gin.New()
	r.Use(response.WithErrorHandler, p.RequireAPIHost, p.RequirePermission(rbac.PermSelf))
	r.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })

	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Host = "api.example.test"
	req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "valid-session"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("want 500, got %d", w.Code)
	}
	if c := findCookie(w, authModel.SessionCookie); c != nil {
		t.Fatalf("temporary validation failure must preserve the session cookie, got %+v", c)
	}
	if got := w.Header().Get(protection.SignInURLHeader); got != "" {
		t.Fatalf("temporary validation failure must not advertise sign-in, got %q", got)
	}
}

// errAuthFailed simulates ValidateSessionCookie failing on a stale/invalid
// cookie. It must be a classified err.Error (not a plain errors.New), same as
// the real use case returns, so response.WithErrorHandler maps it to 401
// instead of falling back to a generic 500.
var errAuthFailed = authModel.ErrAuthSessionExpired.Err()

func TestRequireAPIHost_ExactAPIHost_200(t *testing.T) {
	gin.SetMode(gin.TestMode)
	p := newProt(&fakeUseCase{})
	r := gin.New()
	r.Use(p.RequireAPIHost)
	r.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })

	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Host = "api.example.test"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
}

func TestRequireAPIHost_ForeignHost_421(t *testing.T) {
	gin.SetMode(gin.TestMode)
	p := newProt(&fakeUseCase{})
	r := gin.New()
	r.Use(p.RequireAPIHost)
	r.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })

	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Host = "evil.com"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusMisdirectedRequest {
		t.Fatalf("want 421, got %d", w.Code)
	}
}

// TestRequireAPIHost_BareApexDomain_421 proves a behavior change: the old
// ValidateRequestDomain accepted the bare apex domain (Host: "example.test")
// as a valid root request. RequireAPIHost requires the Host to be EXACTLY
// api.<domain> now, so the bare apex must be rejected with 421.
func TestRequireAPIHost_BareApexDomain_421(t *testing.T) {
	gin.SetMode(gin.TestMode)
	p := newProt(&fakeUseCase{})
	r := gin.New()
	r.Use(p.RequireAPIHost)
	r.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })

	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Host = "example.test"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusMisdirectedRequest {
		t.Fatalf("bare apex domain must now be rejected: want 421, got %d", w.Code)
	}
}

// TestRequirePermission verifies the 403 permission gate. RequirePermission
// now always runs checkAuthentication first (it is the single entry point),
// so — unlike before, when a preceding handler could inject a role directly
// into the context — the role must come from a real authenticated session
// (fakeUseCase + session cookie), same as TestRequireAuthentication_ValidSession_PopulatesContext.
func TestRequirePermission(t *testing.T) {
	gin.SetMode(gin.TestMode)

	run := func(role rbac.Role) int {
		uid := uuid.Must(uuid.NewV7())
		sid := uuid.Must(uuid.NewV7())
		p := newProt(
			&fakeUseCase{
				sessionResult: &authUseCase.SessionAuthResult{
					Claims: authModel.AuthClaims{SessionID: sid, UserID: uid, Role: role},
				},
			},
		)
		r := gin.New()
		r.Use(response.WithErrorHandler)
		r.GET("/x", p.RequirePermission(rbac.PermUsersRead), func(c *gin.Context) { c.Status(http.StatusOK) })

		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "whatever"})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}

	if run(rbac.RoleAdmin) != http.StatusOK {
		t.Error("admin holds users.read → 200")
	}
	if run(rbac.RoleUser) != http.StatusForbidden {
		t.Error("user lacks users.read → 403")
	}
}

func TestRequirePermission_PublicReadWithoutSession(t *testing.T) {
	gin.SetMode(gin.TestMode)
	p := newProt(&fakeUseCase{})
	r := gin.New()
	r.Use(response.WithErrorHandler)
	r.GET("/public", p.RequirePermission(rbac.PermEventContentRead), func(c *gin.Context) { c.Status(http.StatusOK) })
	r.GET("/private", p.RequirePermission(rbac.PermSelf), func(c *gin.Context) { c.Status(http.StatusOK) })

	for _, test := range []struct {
		path string
		want int
	}{
		{path: "/public", want: http.StatusOK},
		{path: "/private", want: http.StatusUnauthorized},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, test.path, nil))
		if w.Code != test.want {
			t.Errorf("GET %s without session: got %d, want %d; body=%s", test.path, w.Code, test.want, w.Body.String())
		}
	}
}

func TestRequirePermission_RecordsSuccessfulAdminMutation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	uid, sid := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	uc := &fakeUseCase{sessionResult: &authUseCase.SessionAuthResult{Claims: authModel.AuthClaims{SessionID: sid, UserID: uid, Role: rbac.RoleAdmin}}}
	p := newProt(uc)
	r := gin.New()
	r.POST("/users/:id/status", p.RequirePermission(rbac.PermUsersStatusWrite), func(c *gin.Context) { c.Status(http.StatusOK) })
	req := httptest.NewRequest(http.MethodPost, "/users/abc/status", nil)
	req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "session"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if len(uc.auditEntries) != 1 {
		t.Fatalf("want one audit entry, got %d", len(uc.auditEntries))
	}
	got := uc.auditEntries[0]
	if got.ActorID != uid || got.Permission != string(rbac.PermUsersStatusWrite) || got.Route != "/users/:id/status" {
		t.Fatalf("unexpected audit entry: %+v", got)
	}
}

func TestRequirePermission_RecordsTheAuditTargetSetByTheHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	uid, sid := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	uc := &fakeUseCase{sessionResult: &authUseCase.SessionAuthResult{Claims: authModel.AuthClaims{SessionID: sid, UserID: uid, Role: rbac.RoleSuperAdmin}}}
	p := newProt(uc)
	r := gin.New()
	r.POST("/stands/:id", p.RequirePermission(rbac.PermInfrastructureWrite), func(c *gin.Context) {
		audit.SetTarget(c, "event:"+c.Param("id"))
		c.Status(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodPost, "/stands/abc", nil)
	req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "session"})
	r.ServeHTTP(httptest.NewRecorder(), req)
	if len(uc.auditEntries) != 1 || uc.auditEntries[0].Target != "event:abc" {
		t.Fatalf("audit entries = %+v, want the handler target", uc.auditEntries)
	}
}

// TestAuthenticate_Attributes verifies that Authenticate writes a Set-Cookie
// header for __Host-session with Secure, HttpOnly, and SameSite=Strict
// attributes.
func TestAuthenticate_Attributes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	p := newProt(&fakeUseCase{})

	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/", nil)

	p.Authenticate(ctx, "session-value")

	setCookieHeader := w.Header().Get("Set-Cookie")
	if setCookieHeader == "" {
		t.Fatal("SetSessionCookie must write a Set-Cookie header, got none")
	}

	sc := findCookie(w, authModel.SessionCookie)
	if sc == nil {
		t.Fatalf(
			"Set-Cookie header %q does not contain %q",
			setCookieHeader,
			authModel.SessionCookie+"=",
		)
	}
	if sc.Value != "session-value" {
		t.Errorf("session cookie value: want %q, got %q", "session-value", sc.Value)
	}
	if !sc.Secure {
		t.Error("session cookie Secure: want true, got false")
	}
	if !sc.HttpOnly {
		t.Error("session cookie HttpOnly: want true, got false")
	}
	if sc.SameSite != http.SameSiteStrictMode {
		t.Errorf(
			"session cookie SameSite: want %v (Strict), got %v",
			http.SameSiteStrictMode,
			sc.SameSite,
		)
	}
	if sc.Domain != "" {
		t.Errorf("session cookie Domain: want empty (host-only, __Host- prefix), got %q", sc.Domain)
	}
}

// TestDeAuthenticate_ClearsOnlySessionCookie verifies DeAuthenticate clears
// exactly one cookie (__Host-session) now that the local-token cookie is
// gone — previously it cleared both "session" and "token".
func TestDeAuthenticate_ClearsOnlySessionCookie(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sid := uuid.Must(uuid.NewV7())
	p := newProt(&fakeUseCase{})

	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	ctx.Request = req.WithContext(rbac.ContextWithCurrentUserSession(req.Context(), rbac.Claims{SessionID: sid, Role: rbac.RoleUser}))

	p.DeAuthenticate(ctx)

	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}

	cookies := w.Result().Cookies()
	if len(cookies) != 2 {
		t.Fatalf("want the session cookie and the sign-in hint cleared, got %d: %+v", len(cookies), cookies)
	}
	if hint := findCookie(w, protection.SignedInHintCookie); hint == nil || hint.MaxAge >= 0 {
		t.Errorf("sign-in hint must be cleared with the session, got %+v", hint)
	}
	if cookies[0].Name != authModel.SessionCookie {
		t.Errorf("cleared cookie name: want %q, got %q", authModel.SessionCookie, cookies[0].Name)
	}
	if cookies[0].MaxAge >= 0 {
		t.Errorf("cleared cookie MaxAge: want <0 (clear), got %d", cookies[0].MaxAge)
	}
}

// auditRun serves one request through RequirePermission and returns the audit
// entries and the status the client received. The error handler is the outer
// middleware, as in the real router.
func auditRun(t *testing.T, role rbac.Role, perm rbac.Permission, method, route, url string, handler gin.HandlerFunc) ([]adminAuditUseCase.Entry, int) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	uid, sid := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	uc := &fakeUseCase{sessionResult: &authUseCase.SessionAuthResult{Claims: authModel.AuthClaims{SessionID: sid, UserID: uid, Role: role}}}
	p := newProt(uc)
	r := gin.New()
	r.Use(response.WithErrorHandler)
	r.Handle(method, route, p.RequirePermission(perm), handler)
	req := httptest.NewRequest(method, url, nil)
	req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "session"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return uc.auditEntries, w.Code
}

// M4 PoC: the client got 409 while the audit log said 200, because a handler
// error is written by the outer error handler AFTER the audit middleware ran.
func TestAudit_RecordsTheStatusTheClientGets(t *testing.T) {
	entries, code := auditRun(t, rbac.RoleAdmin, rbac.PermUsersStatusWrite, http.MethodPost, "/users/:id/status", "/users/abc/status",
		func(c *gin.Context) { response.AbortWithError(c, authModel.ErrLastSuperAdmin.Err()) })
	if code != http.StatusBadRequest {
		t.Fatalf("setup: client status %d", code)
	}
	if len(entries) != 1 || entries[0].ResponseStatus != code {
		t.Fatalf("audit must record the final status %d, got %+v", code, entries)
	}
}

// The fields a handler says it changed travel with the audit entry.
func TestAudit_CarriesTheChangesTheHandlerRecorded(t *testing.T) {
	entries, code := auditRun(
		t,
		rbac.RoleAdmin,
		rbac.PermUsersStatusWrite,
		http.MethodPost,
		"/users/:id/status",
		"/users/abc/status",
		func(c *gin.Context) {
			audit.SetChanges(
				c,
				adminAuditUseCase.Diff(
					map[string]any{"Status": "active"},
					map[string]any{"Status": "blocked"},
					"Status",
				),
			)
			c.Status(http.StatusOK)
		},
	)
	if code != http.StatusOK || len(entries) != 1 || len(entries[0].Changes) != 1 ||
		entries[0].Changes[0].Field != "Status" || entries[0].Changes[0].After != "blocked" {
		t.Fatalf("client %d, entries %+v", code, entries)
	}
}

func TestAudit_InternalErrorIsRecordedAs500(t *testing.T) {
	entries, code := auditRun(t, rbac.RoleAdmin, rbac.PermUsersStatusWrite, http.MethodPost, "/users/:id/status", "/users/abc/status",
		func(c *gin.Context) { response.AbortWithError(c, errors.New("boom")) })
	if code != http.StatusInternalServerError || len(entries) != 1 || entries[0].ResponseStatus != http.StatusInternalServerError {
		t.Fatalf("client %d, audit %+v", code, entries)
	}
}

// A refused administrative action is recorded too.
func TestAudit_RecordsForbiddenAdministrativeAttempt(t *testing.T) {
	entries, code := auditRun(t, rbac.RoleUser, rbac.PermUsersDelete, http.MethodDelete, "/users/:userID", "/users/abc",
		func(c *gin.Context) { c.Status(http.StatusOK) })
	if code != http.StatusForbidden {
		t.Fatalf("setup: want 403, got %d", code)
	}
	if len(entries) != 1 || entries[0].ResponseStatus != http.StatusForbidden || entries[0].Permission != string(rbac.PermUsersDelete) {
		t.Fatalf("want one 403 entry, got %+v", entries)
	}
}

// The exercise catalog is written under PermSelf: staff work, so audited.
func TestAudit_RecordsPermSelfExerciseWrites(t *testing.T) {
	id := uuid.Must(uuid.NewV7()).String()
	entries, _ := auditRun(t, rbac.RoleUser, rbac.PermSelf, http.MethodPost, "/exercises/:id/publish", "/exercises/"+id+"/publish",
		func(c *gin.Context) { c.Status(http.StatusOK) })
	if len(entries) != 1 || entries[0].Target != "id:"+id {
		t.Fatalf("want an audited exercise write with its target, got %+v", entries)
	}
}

func TestAudit_PlainSelfServiceIsNotAudited(t *testing.T) {
	for name, tc := range map[string]struct {
		perm          rbac.Permission
		method, route string
	}{
		"profile":       {rbac.PermSelf, http.MethodPatch, "/auth/account/profile"},
		"inbox read":    {rbac.PermNotificationsSelf, http.MethodPatch, "/inbox/:id/read"},
		"admin read":    {rbac.PermUsersRead, http.MethodGet, "/users"},
		"exercise read": {rbac.PermSelf, http.MethodGet, "/exercises/:id"},
	} {
		t.Run(name, func(t *testing.T) {
			entries, _ := auditRun(t, rbac.RoleSuperAdmin, tc.perm, tc.method, tc.route, tc.route, func(c *gin.Context) { c.Status(http.StatusOK) })
			if len(entries) != 0 {
				t.Fatalf("must not be audited: %+v", entries)
			}
		})
	}
}

func TestAudit_ExportsAreAudited(t *testing.T) {
	entries, _ := auditRun(t, rbac.RoleSuperAdmin, rbac.PermAnalyticsRead, http.MethodGet, "/analytics/users/export.csv", "/analytics/users/export.csv",
		func(c *gin.Context) { c.Status(http.StatusOK) })
	if len(entries) != 1 {
		t.Fatalf("a PII export must be audited, got %+v", entries)
	}
}

// Without a handler-set target the UUID route params name the object.
func TestAudit_DefaultTargetFromRouteIDs(t *testing.T) {
	user := uuid.Must(uuid.NewV7()).String()
	entries, _ := auditRun(t, rbac.RoleAdmin, rbac.PermUsersDelete, http.MethodDelete, "/users/:userID", "/users/"+user,
		func(c *gin.Context) { c.Status(http.StatusOK) })
	if len(entries) != 1 || entries[0].Target != "userID:"+user {
		t.Fatalf("target = %+v", entries)
	}
}

type refusingLimiter struct{ calls int }

func (l *refusingLimiter) CheckUser(ctx *gin.Context, _ uuid.UUID) bool {
	l.calls++
	ctx.AbortWithStatus(http.StatusTooManyRequests)
	return false
}

func (l *refusingLimiter) CheckAnonymous(ctx *gin.Context, _ bool) bool {
	return l.CheckUser(ctx, uuid.Nil)
}

// The permission gate asks the general limiter once the caller is known; a refusal stops the request.
func TestRequirePermission_AsksTheLimiter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	uid, sid := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	limiter := &refusingLimiter{}
	p := protection.New(protection.Dependencies{
		UseCase: &fakeUseCase{sessionResult: &authUseCase.SessionAuthResult{
			Claims: authModel.AuthClaims{SessionID: sid, UserID: uid, Role: "user"},
		}},
		Config:  config.AuthConfig{Hosts: config.HostsConfig{API: "api.example.test"}},
		Limiter: limiter,
	})
	r := gin.New()
	r.Use(response.WithErrorHandler, p.RequirePermission(rbac.PermSelf))
	reached := false
	r.GET("/x", func(c *gin.Context) { reached = true; c.Status(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "x"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusTooManyRequests || reached || limiter.calls != 1 {
		t.Fatalf("code %d, reached %v, limiter calls %d", w.Code, reached, limiter.calls)
	}
}

// orderLimiter records into the use case's call log, so the test sees where the limiter sits between the steps.
type orderLimiter struct{ uc *fakeUseCase }

func (l orderLimiter) CheckUser(_ *gin.Context, _ uuid.UUID) bool {
	l.uc.calls = append(l.uc.calls, "limit")
	return true
}

func (l orderLimiter) CheckAnonymous(_ *gin.Context, public bool) bool {
	if public {
		l.uc.calls = append(l.uc.calls, "public")
	} else {
		l.uc.calls = append(l.uc.calls, "closed")
	}
	return true
}

func sessionRouter(p *protection.Protection, perm rbac.Permission) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(response.WithErrorHandler)
	r.GET("/x", p.RequirePermission(perm), func(c *gin.Context) { c.Status(http.StatusOK) })
	return r
}

func getWithCookie(r *gin.Engine) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "x"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func okResult() *authUseCase.SessionAuthResult {
	return &authUseCase.SessionAuthResult{Claims: authModel.AuthClaims{
		SessionID: uuid.Must(uuid.NewV7()), UserID: uuid.Must(uuid.NewV7()), Role: "user"}}
}

// The spec's order: decrypt and revocation, then the per-user limit, and only then the one database query.
func TestRequestOrder_OpenThenLimitThenLoad(t *testing.T) {
	uc := &fakeUseCase{sessionResult: okResult()}
	p := protection.New(protection.Dependencies{UseCase: uc, Limiter: orderLimiter{uc}})
	if w := getWithCookie(sessionRouter(p, rbac.PermSelf)); w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	if got := strings.Join(uc.calls, ","); got != "open,limit,load" {
		t.Fatalf("order %q, want open,limit,load", got)
	}
}

// A dead cookie (garbage, expired, revoked) is a 401 counted in the closed anonymous bucket that never
// reaches the database.
func TestDeadCookie_401CountedClosedWithoutLoad_AndTheCookieIsCleared(t *testing.T) {
	uc := &fakeUseCase{sessionErr: authModel.ErrAuthInvalidSession.Err()}
	p := protection.New(protection.Dependencies{UseCase: uc, Limiter: orderLimiter{uc}})
	w := getWithCookie(sessionRouter(p, rbac.PermSelf))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", w.Code)
	}
	if got := strings.Join(uc.calls, ","); got != "open,closed" {
		t.Fatalf("calls %q: only the closed bucket may follow the cookie check", got)
	}
	if c := findCookie(w, authModel.SessionCookie); c == nil || c.MaxAge >= 0 {
		t.Fatalf("a dead cookie must be cleared, got %+v", c)
	}
}

// A blocked or removed account: the user query answers 401 and the cookie is cleared.
func TestBlockedCaller_401(t *testing.T) {
	uc := &fakeUseCase{sessionResult: okResult(), loadErr: authModel.ErrAuthInvalidSession.Err()}
	p := protection.New(protection.Dependencies{UseCase: uc})
	if w := getWithCookie(sessionRouter(p, rbac.PermSelf)); w.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", w.Code)
	}
}

// A replica that cannot trust its revocation list answers 503 and keeps the cookie (the session is not dead).
func TestStaleRevocationList_503KeepsTheCookie(t *testing.T) {
	uc := &fakeUseCase{sessionErr: authModel.ErrAuthSessionsUnavailable.Err()}
	p := protection.New(protection.Dependencies{UseCase: uc})
	w := getWithCookie(sessionRouter(p, rbac.PermSelf))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d", w.Code)
	}
	if findCookie(w, authModel.SessionCookie) != nil {
		t.Fatal("the cookie must stay")
	}
}

// Set-Cookie only when the use case says the re-issue is due.
func TestReissue_SetsCookieOnlyWhenDue(t *testing.T) {
	uc := &fakeUseCase{sessionResult: okResult(), reissue: "fresh-ticket"}
	p := protection.New(protection.Dependencies{UseCase: uc, Config: config.AuthConfig{SessionIdleTTL: 12 * 3600e9}})
	w := getWithCookie(sessionRouter(p, rbac.PermSelf))
	c := findCookie(w, authModel.SessionCookie)
	if c == nil || c.Value != "fresh-ticket" || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("re-issued cookie: %+v", c)
	}
	uc.reissue = ""
	if w = getWithCookie(sessionRouter(p, rbac.PermSelf)); findCookie(w, authModel.SessionCookie) != nil {
		t.Fatal("no Set-Cookie on other responses")
	}
}

// SessionKey names the session for the in-flight limiter only when the cookie opens, and never loads the caller.
func TestSessionKeyOnlyForAnOpeningCookie(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sid := uuid.FromStringOrNil("00000000-0000-7000-8000-0000000000a1")
	key := func(uc *fakeUseCase, cookie string) (string, bool) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/x", nil)
		if cookie != "" {
			c.Request.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: cookie})
		}
		return newProt(uc).SessionKey(c)
	}
	valid := &fakeUseCase{
		sessionResult: &authUseCase.SessionAuthResult{Claims: authModel.AuthClaims{SessionID: sid}},
	}
	if got, ok := key(valid, "cookie"); !ok || got != sid.String() {
		t.Fatalf("an opening cookie: %q %v", got, ok)
	}
	if strings.Join(valid.calls, ",") != "open" {
		t.Fatalf("SessionKey must only open the cookie, calls: %v", valid.calls)
	}
	garbage := &fakeUseCase{sessionErr: authModel.ErrAuthInvalidSession.Err()}
	if _, ok := key(garbage, "garbage"); ok {
		t.Fatal("a garbage cookie is anonymous")
	}
	if _, ok := key(&fakeUseCase{}, ""); ok {
		t.Fatal("no cookie is anonymous")
	}
}

// The gate counts a request without identity once: in public on a route a caller may use without a session,
// in closed (before the 401) on one that needs a session.
func TestAnonymousRequestCountedInTheBucketOfTheRoute(t *testing.T) {
	for _, tc := range []struct {
		name   string
		perm   rbac.Permission
		cookie bool
		want   string
		status int
	}{
		{"no cookie, session needed", rbac.PermSelf, false, "closed", http.StatusUnauthorized},
		{"no cookie, public read", rbac.PermBannersView, false, "public", http.StatusOK},
		{"dead cookie, public read", rbac.PermBannersView, true, "open,public", http.StatusOK},
	} {
		uc := &fakeUseCase{sessionErr: authModel.ErrAuthInvalidSession.Err()}
		p := protection.New(protection.Dependencies{UseCase: uc, Limiter: orderLimiter{uc}})
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		if tc.cookie {
			req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "x"})
		}
		w := httptest.NewRecorder()
		sessionRouter(p, tc.perm).ServeHTTP(w, req)
		if got := strings.Join(uc.calls, ","); w.Code != tc.status || got != tc.want {
			t.Errorf("%s: status %d, calls %q; want %d, %q",
				tc.name, w.Code, got, tc.status, tc.want)
		}
	}
}

// authNoDB is the real auth use case over a Querier mock without expectations: any query, and any audit
// write, fails the test.
type authNoDB struct {
	*authUseCase.AuthUseCase

	t *testing.T
}

func (a authNoDB) RecordAdminAction(context.Context, adminAuditUseCase.Entry) error {
	a.t.Error("the 401 path wrote an audit entry")
	return nil
}

// A cookie-less request to a route that needs a session is refused with 401 without one database query.
func TestNoCookie401TouchesNoDB(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := postgresMocks.NewMockQuerier(gomock.NewController(t))
	uc := authUseCase.NewAuthUseCase(authUseCase.Dependencies{
		Repo:   repo,
		Config: config.AuthConfig{SessionIdleTTL: time.Hour},
	})
	p := protection.New(
		protection.Dependencies{UseCase: authNoDB{uc, t}, Limiter: orderLimiter{&fakeUseCase{}}},
	)
	w := httptest.NewRecorder()
	sessionRouter(p, rbac.PermSelf).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d %s", w.Code, w.Body.String())
	}
}

// A caller that cannot be loaded because the database is busy is answered with the retryable 503 even on a
// public-optional route: never a 200 with the anonymous view of a signed-in user.
func TestSilentRouteDBBusyIs503NotAnonymous(t *testing.T) {
	busy := model.ErrPlatform.WithError(fmt.Errorf("get access: %w", overload.ErrDBBusy)).Err()
	uc := &fakeUseCase{sessionResult: okResult(), loadErr: busy}
	p := protection.New(protection.Dependencies{UseCase: uc, Limiter: orderLimiter{uc}})
	w := getWithCookie(sessionRouter(p, rbac.PermBannersView))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("want 503 with Retry-After 1, got %d %q %s",
			w.Code, w.Header().Get("Retry-After"), w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "70432") {
		t.Fatalf("want the DB-busy code 70432, got %s", w.Body.String())
	}
	if got := strings.Join(uc.calls, ","); got != "open,limit,load" {
		t.Fatalf("calls %q: the request must not go on as anonymous", got)
	}
}

// A replica that cannot trust its revocation list answers 503 on a public-optional route too, and keeps the
// cookie.
func TestSilentRouteStaleRevocationListIs503(t *testing.T) {
	uc := &fakeUseCase{sessionErr: authModel.ErrAuthSessionsUnavailable.Err()}
	p := protection.New(protection.Dependencies{UseCase: uc, Limiter: orderLimiter{uc}})
	w := getWithCookie(sessionRouter(p, rbac.PermBannersView))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d", w.Code)
	}
	if findCookie(w, authModel.SessionCookie) != nil {
		t.Fatal("the cookie must stay")
	}
}

func TestRequireAPIHost_CaseAndPort_200(t *testing.T) {
	gin.SetMode(gin.TestMode)
	p := newProt(&fakeUseCase{})
	r := gin.New()
	r.Use(p.RequireAPIHost)
	r.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })

	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Host = "API.Example.Test:443"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
}

func TestRequireAPIHost_ForeignHost_EmptyBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	p := newProt(&fakeUseCase{})
	r := gin.New()
	r.Use(p.RequireAPIHost)
	r.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })

	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Host = "khctf.example.test"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusMisdirectedRequest || w.Body.Len() != 0 {
		t.Fatalf("want empty 421, got %d %q", w.Code, w.Body.String())
	}
}

func TestRequireAPIHost_HealthAnyHost_200(t *testing.T) {
	gin.SetMode(gin.TestMode)
	p := newProt(&fakeUseCase{})
	r := gin.New()
	r.Use(p.RequireAPIHost)
	r.GET("/api/health", func(c *gin.Context) { c.Status(http.StatusOK) })

	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Host = "10.0.0.5:8080"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
}

// A client that went away (or a deadline that cut the request) must not lose the audit record of the action.
func TestAuditRecordSurvivesACancelledRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	uid, sid := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	uc := &fakeUseCase{sessionResult: &authUseCase.SessionAuthResult{Claims: authModel.AuthClaims{SessionID: sid, UserID: uid, Role: rbac.RoleAdmin}}}
	p := newProt(uc)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := gin.New()
	r.POST("/users/:id/status", p.RequirePermission(rbac.PermUsersStatusWrite), func(c *gin.Context) {
		cancel()
		c.Status(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodPost, "/users/abc/status", nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "session"})
	r.ServeHTTP(httptest.NewRecorder(), req)
	if len(uc.auditEntries) != 1 || uc.auditCtxErr != nil {
		t.Fatalf("entries %d, audit context error %v", len(uc.auditEntries), uc.auditCtxErr)
	}
}

// The hint is for the landing page: parent domain, readable by scripts, no personal data.
func TestAuthenticate_SetsSignedInHint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	p := newProt(&fakeUseCase{})
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	ctx.Request.AddCookie(&http.Cookie{Name: protection.ConsentCookie, Value: "analytics:denied,functional:granted"})

	p.Authenticate(ctx, "session-value")

	hint := findCookie(w, protection.SignedInHintCookie)
	if hint == nil {
		t.Fatal("sign-in must set the hint cookie")
	}
	if hint.Value != "1" || !hint.Secure || hint.HttpOnly || hint.SameSite != http.SameSiteLaxMode {
		t.Errorf("hint attributes wrong: %+v", hint)
	}
	if hint.Domain != "example.test" {
		t.Errorf("hint must sit on the parent domain, got %q", hint.Domain)
	}
	if sc := findCookie(w, authModel.SessionCookie); hint.MaxAge != sc.MaxAge {
		t.Errorf("hint lives as long as the session cookie: %d vs %d", hint.MaxAge, sc.MaxAge)
	}
}

func TestSignedInHint_ClearedWhenTheSessionIsDead(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for name, cookies := range map[string][]*http.Cookie{
		"revoked or expired session":  {{Name: authModel.SessionCookie, Value: "stale"}},
		"session cookie already gone": nil,
	} {
		t.Run(name, func(t *testing.T) {
			p := newProt(&fakeUseCase{sessionErr: errAuthFailed})
			r := gin.New()
			r.Use(response.WithErrorHandler, p.RequireAPIHost, p.RequirePermission(rbac.PermSelf))
			r.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })
			req := httptest.NewRequest(http.MethodGet, "/x", nil)
			req.Host = "api.example.test"
			req.AddCookie(&http.Cookie{Name: protection.SignedInHintCookie, Value: "1"})
			for _, c := range cookies {
				req.AddCookie(c)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != http.StatusUnauthorized {
				t.Fatalf("want 401, got %d", w.Code)
			}
			if hint := findCookie(w, protection.SignedInHintCookie); hint == nil || hint.MaxAge >= 0 {
				t.Fatalf("a 401 must clear the hint, got %+v", hint)
			}
		})
	}
}

func TestSignedInHint_RefreshedWithTheReissuedSession(t *testing.T) {
	gin.SetMode(gin.TestMode)
	uid, sid := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	uc := &fakeUseCase{
		sessionResult: &authUseCase.SessionAuthResult{Claims: authModel.AuthClaims{UserID: uid, SessionID: sid, Role: rbac.RoleUser}},
		reissue:       "fresh",
	}
	p := newProt(uc)
	r := gin.New()
	r.Use(response.WithErrorHandler, p.RequireAPIHost, p.RequirePermission(rbac.PermSelf))
	r.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Host = "api.example.test"
	req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "old"})
	req.AddCookie(&http.Cookie{Name: protection.ConsentCookie, Value: "functional:granted"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if hint := findCookie(w, protection.SignedInHintCookie); hint == nil || hint.MaxAge < 0 {
		t.Fatalf("a re-issue extends the hint too, got %+v", hint)
	}
}

// The hint is a functional cookie: without functional consent (absent cookie, the old analytics-only format, denied) it
// is not set, and one left from before the consent was withdrawn is removed at the next sign-in.
func TestSignedInHint_NeedsFunctionalConsent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, consent := range []string{"", "analytics:granted", "analytics:granted,functional:denied", "xfunctional:granted", "functional:granted2"} {
		t.Run("consent="+consent, func(t *testing.T) {
			p := newProt(&fakeUseCase{})
			w := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(w)
			ctx.Request = httptest.NewRequest(http.MethodGet, "/", nil)
			if consent != "" {
				ctx.Request.AddCookie(&http.Cookie{Name: protection.ConsentCookie, Value: consent})
			}
			p.Authenticate(ctx, "session-value")
			if hint := findCookie(w, protection.SignedInHintCookie); hint != nil {
				t.Fatalf("no hint without functional consent, got %+v", hint)
			}
			if findCookie(w, authModel.SessionCookie) == nil {
				t.Fatal("the session itself does not depend on the consent")
			}

			w = httptest.NewRecorder()
			ctx, _ = gin.CreateTestContext(w)
			ctx.Request = httptest.NewRequest(http.MethodGet, "/", nil)
			if consent != "" {
				ctx.Request.AddCookie(&http.Cookie{Name: protection.ConsentCookie, Value: consent})
			}
			ctx.Request.AddCookie(&http.Cookie{Name: protection.SignedInHintCookie, Value: "1"})
			p.Authenticate(ctx, "session-value")
			if hint := findCookie(w, protection.SignedInHintCookie); hint == nil || hint.MaxAge >= 0 {
				t.Fatalf("a hint left after the consent was withdrawn is removed, got %+v", hint)
			}
		})
	}
}
