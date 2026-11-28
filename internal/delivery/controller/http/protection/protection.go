package protection

import (
	"context"
	"errors"
	"regexp"

	"net/http"
	"strings"
	"sync"
	"time"

	recaptcha "cloud.google.com/go/recaptchaenterprise/v2/apiv1"
	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"
	"github.com/rs/zerolog/log"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/config"
	"github.com/cybericebox/backend/internal/delivery/controller/http/audit"
	"github.com/cybericebox/backend/internal/delivery/controller/http/clientaddr"
	"github.com/cybericebox/backend/internal/delivery/controller/http/errjournal"
	"github.com/cybericebox/backend/internal/delivery/controller/http/response"
	authModel "github.com/cybericebox/backend/internal/model/auth"
	"github.com/cybericebox/backend/internal/model/clientip"
	"github.com/cybericebox/backend/internal/model/rbac"
	secondFactorModel "github.com/cybericebox/backend/internal/model/secondFactor"
	adminAuditUseCase "github.com/cybericebox/backend/internal/useCase/adminAudit"
	authUseCase "github.com/cybericebox/backend/internal/useCase/auth"
	appErr "github.com/cybericebox/backend/pkg/err"
)

// IUseCase is the auth port the middleware depends on.
type IUseCase interface {
	// OpenSession decrypts the cookie, checks its expiry and the revocation set; it never touches the database.
	OpenSession(cookieValue string) (authUseCase.SessionPass, error)
	// LoadCaller is the one query of a request: the caller's global role and blocked flag.
	LoadCaller(ctx context.Context, pass authUseCase.SessionPass) (authModel.AuthClaims, error)
	// ReissueCookie returns a new cookie once 1% of the idle TTL has passed since this one was issued.
	ReissueCookie(pass authUseCase.SessionPass) (string, bool)
	SignOut(ctx context.Context, sessionID uuid.UUID) error
	RecordAdminAction(ctx context.Context, entry adminAuditUseCase.Entry) error
	// StepUpState is the last step-up of a session (RequireStepUp); read only on the routes that need one.
	StepUpState(ctx context.Context, sessionID uuid.UUID) (secondFactorModel.StepUp, error)
	// EnrolmentRequired: the caller is a platform super administrator without a second factor, who must enrol one
	// before anything else (see enrolmentRoutes).
	EnrolmentRequired(ctx context.Context, claims authModel.AuthClaims) (bool, error)
}

// Limiter is the general request limiter; the gate asks it once the caller is known. A request without
// identity is counted in public when the route serves callers without a session, in closed when it needs one.
type Limiter interface {
	CheckUser(ctx *gin.Context, userID uuid.UUID) bool
	CheckAnonymous(ctx *gin.Context, public bool) bool
}

type Protection struct {
	limiter   Limiter
	useCase   IUseCase
	hosts     config.HostsConfig
	ttl       time.Duration
	recaptcha config.RecaptchaConfig
	captcha   CaptchaVerifier
	// stepUpRequired is AUTHZ_STEP_UP_REQUIRED: off, RequireStepUp lets every request through.
	stepUpRequired bool
	// mode is AUTHZ_MODE; authz answers the key check (nil: the gate always decides).
	mode  authz.Mode
	authz authz.Authorizer

	recaptchaMu     sync.Mutex
	recaptchaClient *recaptcha.Client
}

type Dependencies struct {
	UseCase IUseCase
	Config  config.AuthConfig
	// Limiter counts every gated request in the caller's bucket; nil limits nothing.
	Limiter Limiter
	// Captcha overrides the verifier chosen by Config.Captcha.Provider (tests).
	Captcha CaptchaVerifier
	// Authorizer answers the key check of AUTHZ_MODE compare and keys; nil keeps the gate in charge.
	Authorizer authz.Authorizer
}

func New(deps Dependencies) *Protection {
	p := &Protection{
		limiter:   deps.Limiter,
		useCase:   deps.UseCase,
		hosts:     deps.Config.Hosts,
		ttl:       cookieLifetime(deps.Config),
		recaptcha: deps.Config.Recaptcha,

		stepUpRequired: deps.Config.Authz.StepUpRequired,
		authz:          deps.Authorizer,
	}
	p.mode, _ = authz.ParseMode(deps.Config.Authz.Mode)
	p.captcha = deps.Captcha
	if p.captcha == nil {
		p.captcha = p.newCaptchaVerifier(deps.Config)
	}
	return p
}

// cookieLifetime is how long the browser keeps the session cookie: the idle TTL, which every re-issue starts
// again (the expiry inside the cookie is what the server enforces).
func cookieLifetime(cfg config.AuthConfig) time.Duration {
	return cfg.SessionIdleTTL
}

// RequireAPIHost answers 421 Misdirected Request, with an empty body, to any request whose Host is not exactly
// API_HOST (case-insensitive, port ignored). An HTTP/2 browser connection opened for api.<domain> is reused for
// every host the wildcard certificate covers (RFC 9113 §9.1.1): the event site of a phone that visited the
// admin panel lands here. A 421 makes the browser retry on a fresh connection, which the edge routes by SNI
// to the right backend. The route /api/health answers under any Host (probes), and the check runs before
// CORS and every limiter, so a misdirected request costs nothing.
func (p *Protection) RequireAPIHost(ctx *gin.Context) {
	if ctx.Request.URL.Path != "/api/health" && !strings.EqualFold(hostWithoutPort(ctx.Request.Host), p.hosts.API) {
		ctx.AbortWithStatus(http.StatusMisdirectedRequest)
		return
	}
	ctx.Next()
}

// RequirePermission is the single entry point that gates a route: it runs
// checkAuthentication internally (hard-401 if required.RequireAuthentication()
// is true, i.e. the permission is not public-optional; silent otherwise),
// which injects the role into the request context. An unauthenticated caller
// uses RolePublic only for permissions explicitly granted to that role.
func (p *Protection) RequirePermission(required rbac.Permission) gin.HandlerFunc {
	silentAuthCheck := required.RequireAuthentication() == false
	return func(ctx *gin.Context) {
		if !p.authenticate(ctx, silentAuthCheck) {
			// authenticate already aborted (hard-401 case, or the limiter) — the
			// deferred global error handler will write the response; don't
			// let the permission check below run and race it with a 403.
			return
		}

		_, authenticated := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
		if p.authz != nil && p.mode != authz.ModeGate {
			// The checks inside handlers and use cases follow the same mode (authz.Decide).
			ctx.Request = ctx.Request.WithContext(authz.WithGuard(ctx.Request.Context(), authz.NewGuard(p.mode, p.authz)))
		}
		legacyAllowed := rbac.HasPermissionInContext(ctx.Request.Context(), required) ||
			(!authenticated && rbac.RolePublic.HasPermission(required))
		refused, after := p.keyGate(ctx, required, legacyAllowed)
		if refused && ctx.IsAborted() {
			return
		}
		if refused {
			// The journal records which permission refused: refusals point at wrong permissions.
			errjournal.SetPermission(ctx, string(required))
			response.AbortWithForbidden(ctx)
			// A refused administrative action by a signed-in user is worth a
			// line too (probing shows up as a run of 403s).
			p.recordAudit(ctx, required, http.StatusForbidden)
			return
		}
		ctx.Next()
		if after != nil {
			after()
		}
		p.recordAudit(ctx, required, response.FinalStatus(ctx))
	}
}

// RequireStepUp gates a grant, role, group or owner change (access-control design §6.6): the session must have been
// confirmed (POST /api/auth/step-up) within maxAge, else the answer is 401 with the step-up code
// (secondFactorModel.ErrStepUpRequired), and the client confirms and repeats the request. It is not a dead session: the
// cookie stays and no sign-in URL is advertised. With requireFactor the step-up must have been made with a second
// factor (a passkey or an authenticator app): a password, a recent sign-in or a recovery code never pass (granting a
// role that holds *, §6.6). It goes after RequirePermission, which puts the session in the context. With
// AUTHZ_STEP_UP_REQUIRED off it lets every request through and reads nothing.
func (p *Protection) RequireStepUp(maxAge time.Duration, requireFactor bool) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		if !p.stepUpRequired {
			ctx.Next()
			return
		}
		claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
		if !ok || claims.SessionID == uuid.Nil {
			response.AbortWithError(ctx, secondFactorModel.ErrStepUpRequired.Err())
			return
		}
		s, err := p.useCase.StepUpState(ctx.Request.Context(), claims.SessionID)
		if err != nil {
			response.AbortWithError(ctx, err)
			return
		}
		if !s.Fresh(time.Now(), maxAge) || (requireFactor && !s.Method.IsSecondFactor()) {
			response.AbortWithError(ctx, secondFactorModel.ErrStepUpRequired.Err())
			return
		}
		ctx.Next()
	}
}

// auditRecordTimeout bounds writing one audit entry, detached from the request.
const auditRecordTimeout = 10 * time.Second

// recordAudit writes the audit entry of an administrative action with the
// status the client actually gets (a handler's error is only written by the
// outer error handler, after this middleware returns).
func (p *Protection) recordAudit(ctx *gin.Context, required rbac.Permission, status int) {
	if !isAuditedAction(required, ctx) {
		return
	}
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		return
	}
	target := audit.Target(ctx)
	if target == "" {
		target = routeTarget(ctx)
	}
	// The record must outlive a client that went away (or a deadline that cut the request): the action happened.
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx.Request.Context()), auditRecordTimeout)
	defer cancel()
	if err := p.useCase.RecordAdminAction(auditCtx, adminAuditUseCase.Entry{
		ActorID: claims.UserID, Permission: string(required), Method: ctx.Request.Method,
		Route: ctx.FullPath(), ResponseStatus: status, Target: target, Changes: audit.Changes(ctx),
		IP: clientip.Public(clientaddr.FromRequest(ctx.Request)),
	}); err != nil {
		log.Warn().Err(err).Str("route", ctx.FullPath()).Msg("Failed to record admin audit action")
	}
}

// isAuditedAction decides what the admin audit log records:
//   - every write (not GET/HEAD/OPTIONS) under a real permission, except a
//     user's own inbox settings (notifications.self);
//   - PermSelf writes only where PermSelf stands for staff work: the event
//     manage area and the exercise catalog (the plain self-service writes —
//     profile, sessions, flag submissions — are not administration), plus a user's own passkeys, authenticator
//     app and recovery codes: adding and removing a sign-in method or a factor is an account-security event worth a line;
//   - GET exports (CSV/ZIP of people and results), which move PII out.
func isAuditedAction(required rbac.Permission, ctx *gin.Context) bool {
	path := ctx.FullPath()
	switch ctx.Request.Method {
	case http.MethodGet, http.MethodHead:
		return strings.Contains(path, "/export")
	case http.MethodOptions:
		return false
	}
	if required == rbac.PermNotificationsSelf {
		return false
	}
	return required != rbac.PermSelf ||
		strings.Contains(path, "/manage/") ||
		strings.Contains(path, "/exercises") ||
		strings.Contains(path, "/auth/passkeys") ||
		strings.Contains(path, "/auth/totp") ||
		strings.Contains(path, "/auth/recovery-codes")
}

// routeTarget names the objects a request addressed from its route ids
// (UUID-valued params named like ids), for handlers that did not say.
// Never request bodies or query strings.
func routeTarget(ctx *gin.Context) string {
	var parts []string
	for _, param := range ctx.Params {
		if !strings.HasSuffix(strings.ToLower(param.Key), "id") {
			continue
		}
		if _, err := uuid.FromString(param.Value); err != nil {
			continue
		}
		parts = append(parts, param.Key+":"+param.Value)
	}
	return strings.Join(parts, " ")
}

// signInURL is the identity app's sign-in page URL (ID_HOST/sign-in).
func (p *Protection) signInURL() string {
	return p.hosts.IDURL(SignInPath)
}

// authenticate resolves the caller of a request in the order of the session spec, so a dead cookie costs no
// database work and a flood of a user's requests stops before the first query:
//
//  1. decrypt the cookie and check its expiry; 2. look the session up in the in-memory revocation set (garbage,
//     expired or revoked: 401, no database); 3. the per-user rate limit; 4. one query for the caller's role and
//     blocked flag.
//
// A request without identity (no cookie, or one that does not open) is counted in the anonymous bucket of
// the route: public on a silent route, closed (before the 401) on any other.
//
// On success it injects the identity into the request context and re-issues the cookie when due. silent controls
// the failure behavior: false (the permission requires authentication) aborts with the error's own status and the
// X-Sign-In-URL header so the client can redirect; true (the permission is public-optional) lets the request
// continue as an anonymous one when the cookie is dead (a busy database or a stale revocation list still
// aborts with its 503). It reports false when the request was aborted.
func (p *Protection) authenticate(ctx *gin.Context, silent bool) bool {
	cookie := getCookie(ctx, authModel.SessionCookie)
	if cookie == "" {
		// A hint left behind by a session that is gone (cookie expired, other browser profile) must not outlive it.
		if getCookie(ctx, SignedInHintCookie) != "" {
			p.clearSignedInHint(ctx)
		}
		if !p.countAnonymous(ctx, silent) {
			return false
		}
		if silent {
			return true
		}
		return p.refuse(ctx, authModel.ErrAuthMissingSessionCookie.Err())
	}
	pass, err := p.useCase.OpenSession(cookie)
	if err != nil {
		if !silent && !p.countAnonymous(ctx, false) {
			return false
		}
		return p.failed(ctx, err, silent)
	}
	if p.limiter != nil && !p.limiter.CheckUser(ctx, pass.Ticket.UserID) {
		return false
	}
	claims, err := p.useCase.LoadCaller(ctx.Request.Context(), pass)
	if err != nil {
		if silent && isUnauthorized(err) {
			return p.failedSilently(ctx, err)
		}
		return p.failed(ctx, err, false)
	}
	if claims.Role == rbac.RoleSuperAdmin && !enrolmentRoute(ctx) {
		required, eErr := p.useCase.EnrolmentRequired(ctx.Request.Context(), claims)
		switch {
		case eErr != nil:
			return p.failed(ctx, eErr, false)
		case required && silent:
			// A public-optional page of a super administrator who has not enrolled: shown as to an anonymous visitor.
			return p.failedSilently(ctx, secondFactorModel.ErrSecondFactorEnrolmentRequired.Err())
		case required:
			return p.refuse(ctx, secondFactorModel.ErrSecondFactorEnrolmentRequired.Err())
		}
	}
	ctx.Request = ctx.Request.WithContext(rbac.ContextWithCurrentUserSession(ctx.Request.Context(), claims))
	if value, ok := p.useCase.ReissueCookie(pass); ok {
		setCookie(ctx, authModel.SessionCookie, value, http.SameSiteStrictMode, p.ttl)
		p.setSignedInHint(ctx)
	}
	return true
}

// enrolmentRoutes are the only routes a platform super administrator without a second factor can use: the status page
// of the factors, enrolling a passkey or an authenticator app, the profile (so the client can show who is signed in),
// and sign-out. Paths are the registered routes (gin FullPath) without the /api prefix.
var enrolmentRoutes = map[string]bool{
	"GET /auth/second-factor":                 true,
	"GET /auth/me":                            true,
	"GET /auth/passkeys":                      true,
	"POST /auth/passkeys/registration/begin":  true,
	"POST /auth/passkeys/registration/finish": true,
	"POST /auth/totp/begin":                   true,
	"POST /auth/totp/finish":                  true,
	"POST /auth/second-factor/confirm":        true,
	"POST /auth/second-factor/resend":         true,
	"POST /auth/sign-out":                     true,
}

func enrolmentRoute(ctx *gin.Context) bool {
	return enrolmentRoutes[ctx.Request.Method+" "+strings.TrimPrefix(ctx.FullPath(), "/api")]
}

// SessionKey names the caller's session for the in-flight limiter when the session cookie opens (decrypt,
// expiry, revocation; never the database). Without a cookie, or with one that does not open, the request is
// anonymous.
func (p *Protection) SessionKey(ctx *gin.Context) (string, bool) {
	cookie := getCookie(ctx, authModel.SessionCookie)
	if cookie == "" {
		return "", false
	}
	pass, err := p.useCase.OpenSession(cookie)
	if err != nil {
		return "", false
	}
	return pass.Ticket.SessionID.String(), true
}

// countAnonymous counts a request without identity in the public (a silent route) or the closed anonymous
// bucket.
func (p *Protection) countAnonymous(ctx *gin.Context, public bool) bool {
	return p.limiter == nil || p.limiter.CheckAnonymous(ctx, public)
}

// failed handles a cookie that did not pass: a dead cookie is cleared; on a silent route a dead cookie goes
// on anonymous, any other aborts with the error. A failure that is not about the cookie (the revocation list
// is stale, the database is busy) aborts on a silent route too: the caller may be signed in, and the
// retryable 503 is better than a 200 with the anonymous view.
func (p *Protection) failed(ctx *gin.Context, err error, silent bool) bool {
	unauthorized := isUnauthorized(err)
	if unauthorized {
		p.clearSessionCookie(ctx)
	}
	if silent && unauthorized {
		return p.failedSilently(ctx, err)
	}
	return p.refuse(ctx, err)
}

func (p *Protection) failedSilently(ctx *gin.Context, err error) bool {
	log.Debug().Err(err).Caller().Msg("Silent auth check failed")
	return p.countAnonymous(ctx, true)
}

// refuse aborts the request with err, advertising the sign-in URL on a 401 so the client can redirect without
// computing the address itself.
func (p *Protection) refuse(ctx *gin.Context, err error) bool {
	if isUnauthorized(err) {
		ctx.Header(SignInURLHeader, p.signInURL())
	}
	response.AbortWithError(ctx, err)
	return false
}

func isUnauthorized(err error) bool {
	var classified appErr.Error
	return errors.As(err, &classified) && classified.StatusCode().HTTPCode() == http.StatusUnauthorized
}

// ── cookie helpers ─────────────────────────────────────────────────────────

// Authenticate sets the platform session cookie. SameSite=Strict: every
// frontend origin is same-site with api.<domain>, so Strict cookies are sent
// on ordinary same-site fetches/navigations; the one case they are withheld —
// Google's cross-site redirect back — is handled by the OAuth link flow's own
// short-lived stash cookie (see handler/auth/google.go).
func (p *Protection) Authenticate(ctx *gin.Context, value string) {
	setCookie(ctx, authModel.SessionCookie, value, http.SameSiteStrictMode, p.ttl)
	p.setSignedInHint(ctx)
}

func (p *Protection) clearSessionCookie(ctx *gin.Context) {
	clearCookie(ctx, authModel.SessionCookie, http.SameSiteStrictMode)
	p.clearSignedInHint(ctx)
}

// SignedInHintCookie tells the landing page (a static site that cannot read the session) that a session exists, so
// it can show "My profile" instead of "Sign in". It carries no personal data and grants nothing: the value is
// always "1", it lives on the platform's parent domain like the theme and consent cookies, is readable by
// scripts (not HttpOnly), and lasts as long as the session cookie. The backend sets it with every sign-in and
// removes it with the session cookie.
const SignedInHintCookie = "cib_signed_in"

// ConsentCookie is the cookie of the consent banner: `analytics:granted|denied,functional:granted|denied`, set by the
// frontends on the parent domain. The sign-in hint and the remembered sign-in address are functional cookies: they are
// set only while it grants the functional category.
const ConsentCookie = "cib_consent"

var functionalConsent = regexp.MustCompile(`\bfunctional:granted\b`)

// HasFunctionalConsent: the request carries a consent cookie that grants the functional category. An absent cookie, an
// old-format value without the functional token and `functional:denied` are no consent.
func HasFunctionalConsent(ctx *gin.Context) bool {
	return functionalConsent.MatchString(getCookie(ctx, ConsentCookie))
}

// setSignedInHint sets the hint when functional consent is granted; without it the hint is not set, and one left from
// before the consent was withdrawn is removed.
func (p *Protection) setSignedInHint(ctx *gin.Context) {
	if !HasFunctionalConsent(ctx) {
		if getCookie(ctx, SignedInHintCookie) != "" {
			p.clearSignedInHint(ctx)
		}
		return
	}
	ctx.SetSameSite(http.SameSiteLaxMode)
	ctx.SetCookie(SignedInHintCookie, "1", int(p.ttl.Seconds()), "/", p.hosts.Root, true, false)
}

func (p *Protection) clearSignedInHint(ctx *gin.Context) {
	ctx.SetSameSite(http.SameSiteLaxMode)
	ctx.SetCookie(SignedInHintCookie, "", -1, "/", p.hosts.Root, true, false)
}

// DeAuthenticate clears the session cookie and deletes the session. Reads the
// session id from the request context (populated by checkAuthentication, via
// RequirePermission) to delete the session.
func (p *Protection) DeAuthenticate(ctx *gin.Context) {
	if authSession, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context()); ok {
		if err := p.useCase.SignOut(ctx.Request.Context(), authSession.SessionID); err != nil {
			log.Warn().Err(err).Caller().Msg("Failed to sign out session")
		}
	}
	p.clearSessionCookie(ctx)
	response.AbortWithSuccess(ctx)
}

// helpers

func hostWithoutPort(host string) string {
	if i := strings.IndexByte(host, ':'); i >= 0 {
		return host[:i]
	}
	return host
}

func getCookie(ctx *gin.Context, name string) string {
	value, err := ctx.Cookie(name)
	if err != nil || value == "" {
		return ""
	}
	return value
}

func setCookie(ctx *gin.Context, name, value string, sameSite http.SameSite, ttl time.Duration) {
	ctx.SetSameSite(sameSite)
	ctx.SetCookie(name, value, int(ttl.Seconds()), "/", "", true, true)
}

func clearCookie(ctx *gin.Context, name string, sameSite http.SameSite) {
	ctx.SetSameSite(sameSite)
	ctx.SetCookie(name, "", -1, "/", "", true, true)
}
