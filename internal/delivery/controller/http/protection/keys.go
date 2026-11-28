package protection

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"
	"github.com/rs/zerolog/log"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/delivery/controller/http/response"
	"github.com/cybericebox/backend/internal/model/rbac"
)

// eventIDOf is the event the declaration's scope names in the path (uuid.Nil when it names none).
func eventIDOf(ctx *gin.Context, decl authz.Decl) uuid.UUID {
	if kind := decl.Scope.Kind(); kind == "event" || kind == "own-team" {
		id, _ := uuid.FromString(ctx.Param(decl.Scope.Param()))
		return id
	}
	return uuid.Nil
}

// decideKeys runs the key check of the route's declaration for the request (authz.Admit).
func (p *Protection) decideKeys(ctx *gin.Context, decl authz.Decl) (authz.Admission, error) {
	s := authz.Subject{}
	if claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context()); ok {
		s = authz.Subject{UserID: claims.UserID, SignedIn: true, Version: claims.AccessVersion}
	}
	var eventID uuid.UUID
	if kind := decl.Scope.Kind(); kind == "event" || kind == "own-team" {
		eventID, _ = uuid.FromString(ctx.Param(decl.Scope.Param()))
	}
	return authz.Admit(ctx.Request.Context(), p.authz, s, decl, eventID)
}

// keyGate is the permission step of RequirePermission under AUTHZ_MODE: what decides whether the caller may pass, and
// whether the refusal is the gate's. It returns true when the request is refused (already aborted).
//
//   - gate: the role permission decides, nothing else runs.
//   - compare: the role permission decides; the key check runs beside it and a disagreement is logged after the
//     request, when the answer the client got is known (a 401 or 403 is a refusal, a 2xx or 3xx an admission).
//   - keys: the key check decides in place of the role permission. The use-case checks inside the handlers stay (the
//     keys narrow, they never widen today's reach until the use cases are switched, plan P3a).
func (p *Protection) keyGate(ctx *gin.Context, required rbac.Permission, legacyAllowed bool) (refused bool, after func()) {
	if p.mode == authz.ModeGate || p.authz == nil {
		return !legacyAllowed, nil
	}
	decl, ok := DeclFromContext(ctx)
	if !ok {
		return !legacyAllowed, nil
	}
	d, err := p.decideKeys(ctx, decl)
	if err != nil {
		// The key check could not run: the compare mode keeps today's answer, the keys mode fails closed.
		log.Warn().Err(err).Str("route", ctx.FullPath()).Msg("authz: key check failed")
		if p.mode == authz.ModeKeys {
			response.AbortWithError(ctx, err)
			return true, nil
		}
		return !legacyAllowed, nil
	}
	if g := authz.GuardFrom(ctx.Request.Context()); g != nil {
		g.SetRoute(authz.RouteDecision{Set: true, EventID: eventIDOf(ctx, decl), Allowed: d.Allowed, Conclusive: d.Conclusive})
	}
	if p.mode == authz.ModeKeys {
		// An inconclusive check (a relation the use case checks, an event the path does not name) falls back to the
		// gate: it neither widens nor narrows today's answer.
		return !d.Decide(legacyAllowed), nil
	}
	// compare: the gate decides; a disagreement is a conclusive key check that differs from the gate.
	if !legacyAllowed {
		if d.Conclusive && d.Allowed {
			p.logDisagreement(ctx, decl, d, false)
		}
		return true, nil
	}
	return false, func() {
		switch status := response.FinalStatus(ctx); {
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			if d.Conclusive && d.Allowed {
				p.logDisagreement(ctx, decl, d, false)
			}
		case status >= 200 && status < 400:
			if d.Conclusive && !d.Allowed {
				p.logDisagreement(ctx, decl, d, true)
			}
		}
	}
}

// logDisagreement writes one line per request where the key check and the gate differ: the route, the keys, the scope
// and the user id; nothing else about the person.
func (p *Protection) logDisagreement(ctx *gin.Context, decl authz.Decl, d authz.Admission, legacyAllowed bool) {
	keys := decl.Keys()
	var user string
	if claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context()); ok {
		user = claims.UserID.String()
	}
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = string(k)
	}
	ev := log.Warn().Str("route", ctx.Request.Method+" "+ctx.FullPath()).Str("keys", strings.Join(names, ",")).
		Str("scope_type", string(d.Scope)).Str("user_id", user).
		Bool("gate_allowed", legacyAllowed).Bool("keys_allowed", d.Allowed)
	if id, err := uuid.FromString(ctx.Param(decl.Scope.Param())); err == nil && d.Scope == authz.ScopeEvent {
		ev = ev.Str("event_id", id.String())
	}
	ev.Msg("authz disagreement")
}
