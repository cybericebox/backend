package protection_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/delivery/controller/http/response"
	authModel "github.com/cybericebox/backend/internal/model/auth"
	"github.com/cybericebox/backend/internal/model/rbac"
	authUseCase "github.com/cybericebox/backend/internal/useCase/auth"
)

// enrolmentRun sends one request to a router that has the registered routes of the factor enrolment and one other route,
// as a caller of the given role; pending says the caller has no second factor yet.
func enrolmentRun(t *testing.T, role rbac.Role, pending bool, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	uc := &fakeUseCase{
		sessionResult: &authUseCase.SessionAuthResult{Claims: authModel.AuthClaims{
			SessionID: uuid.Must(uuid.NewV7()), UserID: uuid.Must(uuid.NewV7()), Role: role,
		}},
		enrolmentRequired: pending,
	}
	p := newProt(uc)
	r := gin.New()
	r.Use(response.WithErrorHandler)
	perm := rbac.PermSelf
	ok := func(c *gin.Context) { c.Status(http.StatusOK) }
	api := r.Group("api")
	api.GET("auth/second-factor", p.RequirePermission(perm), ok)
	api.GET("auth/me", p.RequirePermission(perm), ok)
	api.POST("auth/totp/begin", p.RequirePermission(perm), ok)
	api.POST("auth/second-factor/confirm", p.RequirePermission(perm), ok)
	api.POST("auth/second-factor/resend", p.RequirePermission(perm), ok)
	api.POST("auth/passkeys/registration/finish", p.RequirePermission(perm), ok)
	api.POST("auth/sign-out", p.RequirePermission(perm), ok)
	api.DELETE("auth/totp", p.RequirePermission(perm), ok)
	api.GET("users", p.RequirePermission(perm), ok)
	req := httptest.NewRequest(method, path, strings.NewReader(""))
	req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "whatever"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestEnrolmentGate_SuperAdminWithoutFactorCanOnlyEnrol(t *testing.T) {
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/auth/second-factor"},
		{http.MethodGet, "/api/auth/me"},
		{http.MethodPost, "/api/auth/totp/begin"},
		{http.MethodPost, "/api/auth/second-factor/confirm"},
		{http.MethodPost, "/api/auth/second-factor/resend"},
		{http.MethodPost, "/api/auth/passkeys/registration/finish"},
		{http.MethodPost, "/api/auth/sign-out"},
	} {
		if w := enrolmentRun(t, rbac.RoleSuperAdmin, true, tc.method, tc.path); w.Code != http.StatusOK {
			t.Errorf("%s %s must stay open to enrol: got %d", tc.method, tc.path, w.Code)
		}
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/users"},
		{http.MethodDelete, "/api/auth/totp"},
	} {
		w := enrolmentRun(t, rbac.RoleSuperAdmin, true, tc.method, tc.path)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Set up a passkey or an authenticator app") {
			t.Errorf("%s %s must refuse until a factor is enrolled: got %d %s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
}

func TestEnrolmentGate_SuperAdminWithAFactorPasses(t *testing.T) {
	if w := enrolmentRun(t, rbac.RoleSuperAdmin, false, http.MethodGet, "/api/users"); w.Code != http.StatusOK {
		t.Fatalf("a super administrator with a factor passes: got %d", w.Code)
	}
}

func TestEnrolmentGate_OtherRolesAreNotAsked(t *testing.T) {
	// The fake says "pending" for everyone: only a super_admin may be gated by it.
	if w := enrolmentRun(t, rbac.RoleAdmin, true, http.MethodGet, "/api/users"); w.Code != http.StatusOK {
		t.Fatalf("an admin is not gated: got %d", w.Code)
	}
}
