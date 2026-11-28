package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"

	"github.com/cybericebox/backend/internal/authz"
	authHandler "github.com/cybericebox/backend/internal/delivery/controller/http/handler/auth"
	"github.com/cybericebox/backend/internal/delivery/controller/http/response"
	authModel "github.com/cybericebox/backend/internal/model/auth"
	draftKeyModel "github.com/cybericebox/backend/internal/model/draftKey"
	passkeyModel "github.com/cybericebox/backend/internal/model/passkey"
	"github.com/cybericebox/backend/internal/model/rbac"
	secondFactorModel "github.com/cybericebox/backend/internal/model/secondFactor"
	tablePrefsModel "github.com/cybericebox/backend/internal/model/tablePrefs"
	userModel "github.com/cybericebox/backend/internal/model/user"
	authUseCase "github.com/cybericebox/backend/internal/useCase/auth"
)

type fakeUC struct {
	completeErr       error
	completeCalls     int
	acceptedDocuments []string
	cookie, redirect  string
	sessions          []authUseCase.SessionInfo
	revokeErr         error
	capturedRedirect  string
	reauthPassword    string
	beginErr          error
	changeErr         error
	trustedRedirect   bool
	googleAuthErr     error
	linkErr           error
	policy            authUseCase.PasswordPolicy
	googleRegResult   *authUseCase.GoogleRegistrationResult
	googleRegErr      error
	signUpRedirect    string
	loginRedirect     string
	linkSetupReturnTo string
	linkSetupErr      error
	avatarBody        string
	avatarType        string
	capturedMeta      authModel.SessionMetadata
	loginHint         string
	setupStartToken   string
	passkeyErr        error

	recoveryCodes   []string
	exportErr       error
	tablePrefs      *tablePrefsModel.Prefs
	tableKey        string
	draftKey        draftKeyModel.Key
	draftCookie     string
	forgotDraft     string
	keptDraft       string
	draftCalls      int
	forgetDraftErr  error
	passkeys        []passkeyModel.Passkey
	sessionEmailErr error
}

func (f *fakeUC) SignIn(
	_ context.Context,
	_, _, redirect string,
	meta authModel.SessionMetadata,
) (string, string, error) {
	f.capturedRedirect = redirect
	f.capturedMeta = meta
	return f.cookie, f.redirect, nil
}
func (f *fakeUC) IsTrustedRedirect(_ string) bool { return f.trustedRedirect }
func (f *fakeUC) ListSessions(_ context.Context, _, _ uuid.UUID) ([]authUseCase.SessionInfo, error) {
	return f.sessions, nil
}
func (f *fakeUC) RevokeSession(_ context.Context, _, _ uuid.UUID) error       { return f.revokeErr }
func (f *fakeUC) RevokeOtherSessions(_ context.Context, _, _ uuid.UUID) error { return nil }

// slice 2 fakeUC method stubs
func (f *fakeUC) BeginEmailRegistration(_ context.Context, _, redirect string) error {
	f.signUpRedirect = redirect
	return f.beginErr
}
func (f *fakeUC) GetSetupContext(_ context.Context, _ string) (*authUseCase.SetupContext, error) {
	return &authUseCase.SetupContext{Email: "a@b.test"}, nil
}

func (f *fakeUC) CompleteRegistration(
	_ context.Context,
	_, _, _, _ string,
	accepted []string,
	_ string,
	_ authModel.SessionMetadata,
) (string, string, error) {
	f.completeCalls++
	f.acceptedDocuments = accepted
	if f.completeErr != nil {
		return "", "", f.completeErr
	}
	return "c", "l", nil
}
func (f *fakeUC) PasswordPolicy() authUseCase.PasswordPolicy         { return f.policy }
func (f *fakeUC) ForgotPassword(_ context.Context, _ string) error   { return nil }
func (f *fakeUC) ResetPassword(_ context.Context, _, _ string) error { return nil }
func (f *fakeUC) SetAccountPassword(_ context.Context, _ uuid.UUID, _, _ string) error {
	return f.changeErr
}

// slice 3 fakeUC method stubs — Google OAuth
func (f *fakeUC) GetGoogleLoginURL(redirect, loginHint string) (string, string, error) {
	f.loginRedirect, f.loginHint = redirect, loginHint
	return "https://accounts.google/x", "state-xyz", nil
}

func (f *fakeUC) GetGoogleSetupURL(
	_ context.Context,
	setupToken, redirect string,
) (string, string, error) {
	f.setupStartToken, f.loginRedirect = setupToken, redirect
	return "https://accounts.google/x", "state-xyz", nil
}

func (f *fakeUC) GoogleAuth(
	_ context.Context,
	_, _ string,
	_ authModel.SessionMetadata,
) (string, string, error) {
	if f.googleAuthErr != nil {
		return "", "", f.googleAuthErr
	}
	return "c", "l", nil
}

func (f *fakeUC) BeginGoogleRegistration(
	_ context.Context,
	_, _ string,
	_ authModel.SessionMetadata,
) (authUseCase.GoogleRegistrationResult, error) {
	if f.googleRegErr != nil {
		return authUseCase.GoogleRegistrationResult{}, f.googleRegErr
	}
	if f.googleRegResult != nil {
		return *f.googleRegResult, nil
	}
	return authUseCase.GoogleRegistrationResult{SetupToken: "setuptok"}, nil
}
func (f *fakeUC) GoogleLinkPendingOf(context.Context, string) (authUseCase.GoogleLinkPending, error) {
	return authUseCase.GoogleLinkPending{}, nil
}
func (f *fakeUC) SendGoogleLinkCode(context.Context, string) (authUseCase.GoogleLinkCodeSent, error) {
	return authUseCase.GoogleLinkCodeSent{}, nil
}
func (f *fakeUC) ConfirmGoogleLink(context.Context, string, string, string, authModel.SessionMetadata) (string, string, error) {
	return "", "", nil
}
func (f *fakeUC) SessionEmail(context.Context, string) (string, error) {
	if f.sessionEmailErr != nil {
		return "", f.sessionEmailErr
	}
	return "me@example.org", nil
}
func (f *fakeUC) CancelGoogleLink(context.Context, string) error { return nil }

func (f *fakeUC) LinkGoogleToSetupFromOAuth(_ context.Context, _, _, _ string) (string, error) {
	return f.linkSetupReturnTo, f.linkSetupErr
}

// slice 4a fakeUC method stubs — account self-management
const fakeAccountID = "0192f0a0-0000-7000-8000-000000000001"

func (f *fakeUC) GetAccount(_ context.Context, _ uuid.UUID) (*authUseCase.AccountInfo, error) {
	return &authUseCase.AccountInfo{
		ID:          uuid.Must(uuid.FromString(fakeAccountID)),
		Email:       "a@b.test",
		Providers:   []string{"google"},
		HasPassword: true,
	}, nil
}
func (f *fakeUC) GetSelfProfile(_ context.Context, _ uuid.UUID) (*authUseCase.UserInfo, error) {
	return &authUseCase.UserInfo{Email: "a@b.test"}, nil
}

func (f *fakeUC) UpdateAccountProfile(
	_ context.Context,
	_ uuid.UUID,
	_, _ string,
) error {
	return nil
}

func (f *fakeUC) RequestEmailChange(
	_ context.Context,
	_ uuid.UUID,
	_, _ string,
) error {
	return nil
}

func (f *fakeUC) ConfirmEmailChange(
	_ context.Context,
	_ string,
) error {
	return nil
}

func (f *fakeUC) UnlinkGoogle(
	_ context.Context,
	_ uuid.UUID,
	password string,
) error {
	f.reauthPassword = password
	return nil
}

func (f *fakeUC) DeleteAccount(
	_ context.Context,
	_ uuid.UUID,
	password string,
) error {
	f.reauthPassword = password
	return nil
}
func (f *fakeUC) StartGoogleLink(_ context.Context, _ uuid.UUID, password string) (string, string, error) {
	f.reauthPassword = password
	return "https://accounts.google/x", "state-xyz", nil
}
func (f *fakeUC) LinkGoogleToAccountFromOAuth(_ context.Context, _, _, _ string) error {
	return f.linkErr
}

func (f *fakeUC) UploadAvatar(
	_ context.Context,
	_ uuid.UUID,
	_ io.Reader,
	_ int64,
	_ string,
) error {
	return nil
}
func (f *fakeUC) RemoveAvatar(_ context.Context, _ uuid.UUID) error { return nil }
func (f *fakeUC) GetAvatar(_ context.Context, _ uuid.UUID) (io.ReadCloser, string, error) {
	return io.NopCloser(strings.NewReader(f.avatarBody)), f.avatarType, nil
}

func (f *fakeUC) GetTablePrefs(_ context.Context, _ uuid.UUID, key string) (*tablePrefsModel.Prefs, error) {
	f.tableKey = key
	return f.tablePrefs, f.passkeyErr
}
func (f *fakeUC) SaveTablePrefs(_ context.Context, _ uuid.UUID, key string, p tablePrefsModel.Prefs) (tablePrefsModel.Prefs, error) {
	f.tableKey = key
	return p, f.passkeyErr
}
func (f *fakeUC) ResetTablePrefs(_ context.Context, _ uuid.UUID, key string) error {
	f.tableKey = key
	return f.passkeyErr
}

func (f *fakeUC) ExportMyData(_ context.Context, _ uuid.UUID) (*userModel.DataExport, error) {
	if f.exportErr != nil {
		return nil, f.exportErr
	}
	return &userModel.DataExport{ExportedAt: time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)}, nil
}

func (f *fakeUC) BeginPasskeySignIn(_ context.Context) (authUseCase.PasskeyCeremony, error) {
	options := json.RawMessage(`{"publicKey":{"challenge":"c"}}`)
	return authUseCase.PasskeyCeremony{CeremonyID: "cer", Options: options}, nil
}
func (f *fakeUC) PasskeySignIn(
	_ context.Context,
	_, redirect string,
	_ []byte,
	meta authModel.SessionMetadata,
) (string, string, error) {
	f.capturedRedirect = redirect
	f.capturedMeta = meta
	return f.cookie, f.redirect, f.passkeyErr
}
func (f *fakeUC) BeginPasskeyRegistration(
	_ context.Context,
	_ uuid.UUID,
	password string,
) (authUseCase.PasskeyCeremony, error) {
	f.reauthPassword = password
	options := json.RawMessage(`{"publicKey":{}}`)
	return authUseCase.PasskeyCeremony{CeremonyID: "cer", Options: options}, f.passkeyErr
}
func (f *fakeUC) FinishPasskeyRegistration(
	_ context.Context,
	userID uuid.UUID,
	_, name string,
	_ []byte,
) (passkeyModel.Passkey, []string, *secondFactorModel.Pending, error) {
	created := passkeyModel.Passkey{ID: uuid.Must(uuid.NewV7()), UserID: userID, Name: name}
	return created, f.recoveryCodes, nil, f.passkeyErr
}
func (f *fakeUC) ListPasskeys(_ context.Context, _ uuid.UUID) ([]passkeyModel.Passkey, error) {
	return f.passkeys, nil
}
func (f *fakeUC) RemovePasskey(_ context.Context, _, _ uuid.UUID, password string) error {
	f.reauthPassword = password
	return f.passkeyErr
}

type fakeProt struct {
	// capturedSessionCookie records the value passed to Authenticate.
	capturedSessionCookie string
}

func (f *fakeProt) Authenticate(ctx *gin.Context, value string) {
	f.capturedSessionCookie = value
	if value != "" {
		ctx.SetCookie(authModel.SessionCookie, value, 3600, "/", "", true, true)
	}
}

func (fakeProt) DeAuthenticate(ctx *gin.Context) { ctx.Status(http.StatusOK) }

// slice 3 fakeProt addition — pass-through recaptcha middleware
func (fakeProt) RequireCaptcha(string) gin.HandlerFunc {
	return func(c *gin.Context) { c.Next() }
}

// RequirePermission mirrors the real middleware's behavior for the case the
// tests exercise: an authentication-requiring permission with no session in
// the context aborts with 401. Role/permission matching is not simulated.
func (fakeProt) RequirePermission(required rbac.Permission) gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, ok := rbac.CurrentUserSessionFromContext(c.Request.Context()); !ok && required.RequireAuthentication() {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		c.Next()
	}
}

// Route mirrors protection.Route: the declaration decides nothing, the legacy gate (if any) runs unchanged.
func (fakeProt) Route(_ authz.Decl, legacy gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if legacy != nil {
			legacy(c)
		}
	}
}

// injectIdentity simulates RequireAuthentication for the protected routes.
func injectIdentity(uid, sid uuid.UUID) gin.HandlerFunc {
	return func(c *gin.Context) {
		rc := rbac.ContextWithCurrentUserSession(c.Request.Context(), rbac.Claims{UserID: uid, SessionID: sid, Role: rbac.RoleUser})
		c.Request = c.Request.WithContext(rc)
		c.Next()
	}
}

func TestSignIn_Returns200WithRedirectURL(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := authHandler.NewAuthAPIHandler(
		&fakeUC{cookie: "c", redirect: "l"},
		&fakeProt{},
		testAuthConfig,
	)
	api := r.Group("api")
	h.Init(api, api)

	body := `{"Email":"a@b.test","Password":"Secret!1","Redirect":"https://id.example.test/dashboard"}`
	req := httptest.NewRequest(http.MethodPost, "/api/auth/sign-in", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	if w.Code == http.StatusTemporaryRedirect {
		t.Fatal("signIn must NOT issue a 307; XHR auto-follows cross-origin redirects → CORS error")
	}
	var env struct {
		Data struct {
			RedirectURL string
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if env.Data.RedirectURL == "" {
		t.Fatal("response Data.RedirectURL must be non-empty")
	}
}

func TestListSessions_Returns200(t *testing.T) {
	gin.SetMode(gin.TestMode)
	uid := uuid.Must(uuid.NewV7())
	sid := uuid.Must(uuid.NewV7())
	sentinel := time.Date(2024, 3, 15, 10, 0, 0, 0, time.UTC)
	r := gin.New()
	r.Use(injectIdentity(uid, sid))
	h := authHandler.NewAuthAPIHandler(
		&fakeUC{sessions: []authUseCase.SessionInfo{{ID: sid, IsCurrent: true, CreatedAt: sentinel}}},
		&fakeProt{},
		testAuthConfig,
	)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(http.MethodGet, "/api/auth/sessions", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	var env struct {
		Data []struct {
			ID        uuid.UUID
			IsCurrent bool
			CreatedAt time.Time
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(env.Data) != 1 || !env.Data[0].IsCurrent {
		t.Fatalf("unexpected sessions: %+v", env.Data)
	}
	if !env.Data[0].CreatedAt.Equal(sentinel) {
		t.Fatalf("want CreatedAt %v, got %v", sentinel, env.Data[0].CreatedAt)
	}
}

func TestSessions_NoIdentity_401(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := authHandler.NewAuthAPIHandler(&fakeUC{}, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(http.MethodGet, "/api/auth/sessions", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", w.Code)
	}
}

func TestSignUp_Returns200(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := authHandler.NewAuthAPIHandler(&fakeUC{}, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(
		http.MethodPost,
		"/api/auth/sign-up",
		strings.NewReader(`{"Email":"a@b.test"}`),
	)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
}

func TestCompleteSetup_Returns200WithRedirectURL(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := authHandler.NewAuthAPIHandler(&fakeUC{}, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	body := `{"Token":"t","FirstName":"Jane","LastName":"Doe","Password":"Secret!1","AcceptedDocuments":["terms","privacy"],"Redirect":"https://id.example.test/dashboard"}`
	req := httptest.NewRequest(http.MethodPost, "/api/auth/setup", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	if w.Code == http.StatusTemporaryRedirect {
		t.Fatal(
			"completeSetup must NOT issue a 307; XHR auto-follows cross-origin redirects → CORS error",
		)
	}
	var env struct {
		Data struct {
			RedirectURL string
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if env.Data.RedirectURL == "" {
		t.Fatal("response Data.RedirectURL must be non-empty")
	}
}

func TestChangePassword_NoIdentity_401(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := authHandler.NewAuthAPIHandler(&fakeUC{}, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(
		http.MethodPost,
		"/api/auth/password/change",
		strings.NewReader(`{"OldPassword":"a","NewPassword":"b"}`),
	)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", w.Code)
	}
}

func TestGoogleRedirect_Returns307(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := authHandler.NewAuthAPIHandler(&fakeUC{}, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(http.MethodGet, "/api/auth/google", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("want 307, got %d", w.Code)
	}
}

func TestSignIn_RecaptchaWrapped_Returns200WithRedirectURL(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := authHandler.NewAuthAPIHandler(
		&fakeUC{cookie: "c", redirect: "l"},
		&fakeProt{},
		testAuthConfig,
	)
	h.Init(r.Group("api"), r.Group("api"))

	body := `{"Email":"a@b.test","Password":"Secret!1","Redirect":"https://id.example.test/dashboard","RecaptchaToken":"t"}`
	req := httptest.NewRequest(http.MethodPost, "/api/auth/sign-in", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	var env struct {
		Data struct{ RedirectURL string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if env.Data.RedirectURL == "" {
		t.Fatal("response Data.RedirectURL must be non-empty")
	}
}

// TestSignIn_RedirectFlowsToUseCase verifies that the Redirect field from the
// request body is forwarded to the SignIn use case, and that the use case's
// returned redirect value is what comes back in the JSON response — the
// handler no longer builds a callback URL itself (that's the use case's job).
func TestSignIn_RedirectFlowsToUseCase(t *testing.T) {
	gin.SetMode(gin.TestMode)
	uc := &fakeUC{cookie: "sess", redirect: "https://event1.example.test/dashboard"}
	r := gin.New()
	h := authHandler.NewAuthAPIHandler(uc, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	body := `{"Email":"a@b.test","Password":"Secret!1","Redirect":"https://event1.example.test/dashboard"}`
	req := httptest.NewRequest(http.MethodPost, "/api/auth/sign-in", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	if uc.capturedRedirect != "https://event1.example.test/dashboard" {
		t.Fatalf(
			"Redirect from request body must flow to SignIn use case, got %q",
			uc.capturedRedirect,
		)
	}
	var env struct {
		Data struct{ RedirectURL string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if env.Data.RedirectURL != "https://event1.example.test/dashboard" {
		t.Fatalf(
			"response Data.RedirectURL must equal the use case's returned redirect, got %q",
			env.Data.RedirectURL,
		)
	}
}

// TestGoogleCallback_StateMismatch_RedirectsToSignInFailed ensures that a callback
// with a mismatched or missing oauth_state cookie redirects to the id frontend
// sign-in page with google_error=failed instead of rendering raw JSON.
func TestGoogleCallback_StateMismatch_RedirectsToSignInFailed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(response.WithErrorHandler)
	h := authHandler.NewAuthAPIHandler(
		&fakeUC{cookie: "c", redirect: "l"},
		&fakeProt{},
		testAuthConfig,
	)
	h.Init(r.Group("api"), r.Group("api"))

	// Request has state=attacker in query but NO matching oauth_state cookie.
	req := httptest.NewRequest(
		http.MethodGet,
		"/api/auth/google/callback?code=c&state=attacker",
		nil,
	)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("CSRF mismatch should redirect (307), got %d", w.Code)
	}
	loc := w.Header().Get("Location")
	if !strings.Contains(loc, "https://id.example.test/sign-in/") {
		t.Fatalf("CSRF mismatch should redirect to id sign-in, got Location: %s", loc)
	}
	if !strings.Contains(loc, "google_error=failed") {
		t.Fatalf("CSRF mismatch should set google_error=failed, got Location: %s", loc)
	}
}

// TestGoogleCallback_StateMatch_SignsIn ensures that when the oauth_state cookie matches
// the query state parameter, sign-in proceeds successfully.
func TestGoogleCallback_StateMatch_SignsIn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(response.WithErrorHandler)
	h := authHandler.NewAuthAPIHandler(
		&fakeUC{cookie: "c", redirect: "l"},
		&fakeProt{},
		testAuthConfig,
	)
	h.Init(r.Group("api"), r.Group("api"))

	// No intent cookie → dispatches to sign-in path.
	req := httptest.NewRequest(http.MethodGet, "/api/auth/google/callback?code=c&state=s", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_state", Value: "s"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("matching state should sign in and return 307, got %d", w.Code)
	}
}

// TestGoogleCallback_NotRegistered_RedirectsToSignUpOffer verifies that when GoogleAuth
// returns ErrAuthGoogleNotRegistered (code 30412), the browser is redirected to the id
// frontend /sign-up page with google_error=not_registered (not raw JSON).
func TestGoogleCallback_NotRegistered_RedirectsToSignUpOffer(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(response.WithErrorHandler)
	uc := &fakeUC{googleAuthErr: authModel.ErrAuthGoogleNotRegistered.Err()}
	h := authHandler.NewAuthAPIHandler(uc, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(http.MethodGet, "/api/auth/google/callback?code=c&state=s", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_state", Value: "s"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("not-registered should redirect (307), got %d body=%s", w.Code, w.Body.String())
	}
	loc := w.Header().Get("Location")
	if !strings.HasPrefix(loc, "https://id.example.test/sign-up/") {
		t.Fatalf("not-registered should redirect to id /sign-up, got Location: %s", loc)
	}
	if !strings.Contains(loc, "google_error=not_registered") {
		t.Fatalf("not-registered should set google_error=not_registered, got Location: %s", loc)
	}
	if w.Body.Len() > 0 && strings.Contains(w.Body.String(), "Status") {
		t.Fatalf("must not render JSON body; got: %s", w.Body.String())
	}
}

// TestGoogleCallback_GoogleAuthGenericError_RedirectsToSignInFailed verifies that when
// GoogleAuth returns a generic (non-sentinel) error, the browser is redirected to the
// id frontend /sign-in page with google_error=failed (not raw JSON).
func TestGoogleCallback_GoogleAuthGenericError_RedirectsToSignInFailed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(response.WithErrorHandler)
	uc := &fakeUC{googleAuthErr: errors.New("some unexpected error")}
	h := authHandler.NewAuthAPIHandler(uc, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(http.MethodGet, "/api/auth/google/callback?code=c&state=s", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_state", Value: "s"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf(
			"generic GoogleAuth error should redirect (307), got %d body=%s",
			w.Code,
			w.Body.String(),
		)
	}
	loc := w.Header().Get("Location")
	if !strings.HasPrefix(loc, "https://id.example.test/sign-in/") {
		t.Fatalf("generic error should redirect to id /sign-in, got Location: %s", loc)
	}
	if !strings.Contains(loc, "google_error=failed") {
		t.Fatalf("generic error should set google_error=failed, got Location: %s", loc)
	}
	if w.Body.Len() > 0 && strings.Contains(w.Body.String(), "Status") {
		t.Fatalf("must not render JSON body; got: %s", w.Body.String())
	}
}

// slice 4a tests

func TestGetAccount_Returns200(t *testing.T) {
	gin.SetMode(gin.TestMode)
	uid := uuid.Must(uuid.NewV7())
	sid := uuid.Must(uuid.NewV7())
	r := gin.New()
	r.Use(injectIdentity(uid, sid))
	h := authHandler.NewAuthAPIHandler(&fakeUC{}, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(http.MethodGet, "/api/auth/account", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	// The id frontend keys the profile drafts of a tab by the account id.
	var body struct {
		Data struct {
			ID string `json:"ID"`
		} `json:"Data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Data.ID != fakeAccountID {
		t.Fatalf("account ID = %q, want %q", body.Data.ID, fakeAccountID)
	}
}

func TestAccount_NoIdentity_401(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := authHandler.NewAuthAPIHandler(&fakeUC{}, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(http.MethodGet, "/api/auth/account", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", w.Code)
	}
}

func TestConfirmEmailChange_Returns200(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := authHandler.NewAuthAPIHandler(&fakeUC{}, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(
		http.MethodPost,
		"/api/auth/account/email/confirm",
		strings.NewReader(`{"Code":"c"}`),
	)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
}

func TestGoogleLinkRedirect_NoIdentity_401(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := authHandler.NewAuthAPIHandler(&fakeUC{}, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(http.MethodPost, "/api/auth/google/link", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", w.Code)
	}
}

// TestGoogleLinkRedirect_Returns307_SetsLinkSessionCookie asserts that the
// googleLinkRedirect handler redirects to Google (307) and sets the
// oauth_link_sid Lax cookie containing the current session value.
func TestGoogleLink_ReturnsConsentURL(t *testing.T) {
	gin.SetMode(gin.TestMode)
	uid := uuid.Must(uuid.NewV7())
	sid := uuid.Must(uuid.NewV7())
	r := gin.New()
	r.Use(injectIdentity(uid, sid))
	h := authHandler.NewAuthAPIHandler(&fakeUC{}, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(http.MethodPost, "/api/auth/google/link", strings.NewReader(`{"CurrentPassword":"Secret!1"}`))
	// Simulate the session cookie being present (same-site request).
	req.AddCookie(&http.Cookie{Name: authModel.SessionCookie, Value: "sess-value"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "accounts.google") {
		t.Fatalf("want 200 with the consent URL, got %d: %s", w.Code, w.Body.String())
	}
	// Verify the Lax link-session cookie was set with the session value.
	var linkSIDCookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == "__Host-cib_oauth_link_sid" {
			linkSIDCookie = c
			break
		}
	}
	if linkSIDCookie == nil {
		t.Fatal("oauth_link_sid cookie must be set by googleLinkRedirect")
	}
	if linkSIDCookie.Value != "sess-value" {
		t.Fatalf("oauth_link_sid must carry session value, got %q", linkSIDCookie.Value)
	}
	if linkSIDCookie.MaxAge <= 0 {
		t.Fatalf("oauth_link_sid must have positive MaxAge, got %d", linkSIDCookie.MaxAge)
	}
}

// ---------------------------------------------------------------------------
// googleCallback link-case tests
// ---------------------------------------------------------------------------

// TestGoogleCallback_Link_Success asserts that a valid link flow (intent=link,
// matching state, oauth_link_sid present) results in a 307 to the absolute
// https://id.<domain>/profile?tab=connections URL — this handler runs on
// api.<domain>, so a relative Location would 404 against the API — and that
// the oauth_link_sid cookie is cleared (MaxAge < 0).
func TestGoogleCallback_Link_Success(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(response.WithErrorHandler)
	h := authHandler.NewAuthAPIHandler(&fakeUC{}, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(http.MethodGet, "/api/auth/google/callback?code=c&state=s", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_state", Value: "s"})
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_intent", Value: "link"})
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_link_sid", Value: "sess-value"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("link success: want 307, got %d body=%s", w.Code, w.Body.String())
	}
	loc := w.Header().Get("Location")
	if loc != "https://id.example.test/profile/?tab=connections" {
		t.Fatalf("link success: want absolute id Location, got %q", loc)
	}
	// The link cookie must be cleared (MaxAge < 0).
	var cleared bool
	for _, c := range w.Result().Cookies() {
		if c.Name == "__Host-cib_oauth_link_sid" && c.MaxAge < 0 {
			cleared = true
			break
		}
	}
	if !cleared {
		t.Fatal("oauth_link_sid must be cleared (MaxAge<0) after the link callback")
	}
}

// TestGoogleCallback_Link_MissingLinkCookie asserts that when the oauth_link_sid
// cookie is absent (simulating the cross-site Strict drop), the handler redirects
// to the absolute https://id.<domain>/profile?error=link_failed URL (not 401, not
// raw JSON, not a relative path that would 404 against api.<domain>).
func TestGoogleCallback_Link_MissingLinkCookie(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(response.WithErrorHandler)
	h := authHandler.NewAuthAPIHandler(&fakeUC{}, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(http.MethodGet, "/api/auth/google/callback?code=c&state=s", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_state", Value: "s"})
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_intent", Value: "link"})
	// oauth_link_sid is intentionally absent — simulates Strict cookie being dropped.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("missing link cookie: want 307, got %d body=%s", w.Code, w.Body.String())
	}
	loc := w.Header().Get("Location")
	if loc != "https://id.example.test/profile/?error=link_failed" {
		t.Fatalf("missing link cookie: want absolute id Location, got %q", loc)
	}
}

// TestGoogleCallback_Link_UseCase_Error asserts that when LinkGoogleToAccountFromOAuth
// returns an error, the handler redirects to the absolute
// https://id.<domain>/profile?error=link_failed URL.
func TestGoogleCallback_Link_UseCase_Error(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(response.WithErrorHandler)
	uc := &fakeUC{linkErr: errors.New("account already linked")}
	h := authHandler.NewAuthAPIHandler(uc, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(http.MethodGet, "/api/auth/google/callback?code=c&state=s", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_state", Value: "s"})
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_intent", Value: "link"})
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_link_sid", Value: "sess-value"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("link usecase error: want 307, got %d body=%s", w.Code, w.Body.String())
	}
	loc := w.Header().Get("Location")
	if loc != "https://id.example.test/profile/?error=link_failed" {
		t.Fatalf("link usecase error: want absolute id Location, got %q", loc)
	}
}

// TestGoogleCallback_Register_Success asserts that the register-intent branch
// redirects to the absolute https://id.<domain>/setup?token=... URL.
func TestGoogleCallback_Register_Success(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(response.WithErrorHandler)
	h := authHandler.NewAuthAPIHandler(&fakeUC{}, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(http.MethodGet, "/api/auth/google/callback?code=c&state=s", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_state", Value: "s"})
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_intent", Value: "register"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("register success: want 307, got %d body=%s", w.Code, w.Body.String())
	}
	loc := w.Header().Get("Location")
	if loc != "https://id.example.test/setup/?token=setuptok" {
		t.Fatalf("register success: want absolute id Location, got %q", loc)
	}
}

// TestGoogleCallback_Setup_Success asserts that the setup-intent branch redirects
// to the absolute https://id.<domain>/setup?token=... URL.
func TestGoogleCallback_Setup_Success(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(response.WithErrorHandler)
	h := authHandler.NewAuthAPIHandler(&fakeUC{}, &fakeProt{}, testAuthConfig)
	h.Init(r.Group("api"), r.Group("api"))

	req := httptest.NewRequest(http.MethodGet, "/api/auth/google/callback?code=c&state=s", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_state", Value: "s"})
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_intent", Value: "setup"})
	req.AddCookie(&http.Cookie{Name: "__Host-cib_oauth_setup_token", Value: "existing-setup-tok"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("setup success: want 307, got %d body=%s", w.Code, w.Body.String())
	}
	loc := w.Header().Get("Location")
	if loc != "https://id.example.test/setup/?token=existing-setup-tok" {
		t.Fatalf("setup success: want absolute id Location, got %q", loc)
	}
}

func postSetup(t *testing.T, uc *fakeUC, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(response.WithErrorHandler)
	authHandler.NewAuthAPIHandler(uc, &fakeProt{}, testAuthConfig).Init(r.Group("api"), r.Group("api"))
	req := httptest.NewRequest(http.MethodPost, "/api/auth/setup", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// The list of documents the page showed reaches the use case as sent; a missing list is an empty one.
func TestCompleteSetup_PassesTheAcceptedDocuments(t *testing.T) {
	for body, want := range map[string][]string{
		`{"Token":"t","AcceptedDocuments":["terms","privacy"]}`: {"terms", "privacy"},
		`{"Token":"t","AcceptedDocuments":["privacy"]}`:         {"privacy"},
		`{"Token":"t","AcceptedDocuments":[]}`:                  {},
		`{"Token":"t"}`:                                         nil,
	} {
		uc := &fakeUC{}
		if w := postSetup(t, uc, body); w.Code != http.StatusOK {
			t.Fatalf("%s: want 200, got %d", body, w.Code)
		}
		if uc.completeCalls != 1 || len(uc.acceptedDocuments) != len(want) {
			t.Fatalf("%s: use case got %v, want %v", body, uc.acceptedDocuments, want)
		}
		for i := range want {
			if uc.acceptedDocuments[i] != want[i] {
				t.Fatalf("%s: use case got %v, want %v", body, uc.acceptedDocuments, want)
			}
		}
	}
}

// An unknown name is a bad request and never reaches the use case; the old version field is not an input any more.
func TestCompleteSetup_RejectsAnUnknownDocument(t *testing.T) {
	for _, body := range []string{
		`{"Token":"t","AcceptedDocuments":["terms","cookies"]}`,
		`{"Token":"t","AcceptedDocuments":["TERMS"]}`,
		`{"Token":"t","AcceptedDocuments":[""]}`,
	} {
		uc := &fakeUC{}
		if w := postSetup(t, uc, body); w.Code != http.StatusBadRequest || uc.completeCalls != 0 {
			t.Fatalf("%s: want 400 and no call, got %d, %d calls", body, w.Code, uc.completeCalls)
		}
	}
	uc := &fakeUC{}
	postSetup(t, uc, `{"Token":"t","TosVersion":1}`)
	if len(uc.acceptedDocuments) != 0 {
		t.Fatalf("the version number must not count as an acceptance: %v", uc.acceptedDocuments)
	}
}

// A list that does not cover the required documents answers 400 with code 20407 and tells the page which documents
// the installation requires; the message names no document of anyone.
func TestCompleteSetup_DocumentsNotAcceptedSaysWhichAreRequired(t *testing.T) {
	failure := userModel.NewIncompleteUser(uuid.Must(uuid.NewV7()), "a@b.test", time.Now())
	completeErr := failure.CompleteSetup("a", "b", "pwd", nil, []string{"terms", "privacy"}, func() (bool, error) { return false, nil }, time.Now())
	require.Error(t, completeErr)

	w := postSetup(t, &fakeUC{completeErr: completeErr}, `{"Token":"t","AcceptedDocuments":[]}`)
	require.Equal(t, http.StatusBadRequest, w.Code)
	var env struct {
		Status struct {
			Code    int
			Message string
			Context map[string]any
		}
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env))
	require.Equal(t, 20407, env.Status.Code)
	require.Equal(t, "The required documents must be accepted", env.Status.Message)
	require.Equal(t, []any{"terms", "privacy"}, env.Status.Context["required_documents"])
}
