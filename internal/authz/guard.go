package authz

import (
	"context"
	"sync"

	"github.com/gofrs/uuid"
	"github.com/rs/zerolog/log"

	"github.com/cybericebox/backend/internal/model/rbac"
)

// Guard carries AUTHZ_MODE and the key check into the checks that run inside handlers and use cases (plan P3a). The
// route gate puts it on the request context (WithGuard); a check asks it through Decide, so no use case needs a new
// constructor argument. A context without a guard (a job, a worker, a test, an unauthenticated request) keeps today's
// check: the key check only ever runs for a signed-in caller of a request that passed the route gate.
//
// The three modes are the ones of the route gate: gate (today's check decides, nothing else runs), compare (today's
// check decides, the key check runs beside it and every disagreement is logged) and keys (the key check decides).
type Guard struct {
	mode  Mode
	authz Authorizer

	mu    sync.Mutex
	route RouteDecision
}

// RouteDecision is what the key check of the route's declaration said for the request: the event the path names and
// whether the caller passed. A use case check that asks the same question as the route (a coarse "may manage this
// event") is answered by it in the keys mode instead of by a second, coarser check.
type RouteDecision struct {
	Set     bool
	EventID uuid.UUID
	Allowed bool
	// Conclusive is false when the admission rests on a relation or an unparsable path; it never answers a use case.
	Conclusive bool
}

type guardKey struct{}

// NewGuard builds the guard of a request. A nil authorizer or the gate mode makes every Decide return today's answer.
func NewGuard(mode Mode, a Authorizer) *Guard { return &Guard{mode: mode, authz: a} }

// WithGuard stores the guard on the context.
func WithGuard(ctx context.Context, g *Guard) context.Context {
	return context.WithValue(ctx, guardKey{}, g)
}

// GuardFrom returns the guard of the context, nil when there is none.
func GuardFrom(ctx context.Context) *Guard {
	g, _ := ctx.Value(guardKey{}).(*Guard)
	return g
}

// SetRoute records the decision of the route's key check.
func (g *Guard) SetRoute(d RouteDecision) {
	g.mu.Lock()
	g.route = d
	g.mu.Unlock()
}

func (g *Guard) routeDecision() RouteDecision {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.route
}

// Active reports whether the key check runs for ctx: a guard in compare or keys mode, an authorizer and a session.
func Active(ctx context.Context) bool {
	_, ok := activeGuard(ctx)
	return ok
}

// ModeOf is the mode of the context's guard (ModeGate when there is none).
func ModeOf(ctx context.Context) Mode {
	if g := GuardFrom(ctx); g != nil && g.authz != nil {
		return g.mode
	}
	return ModeGate
}

func activeGuard(ctx context.Context) (*Guard, bool) {
	g := GuardFrom(ctx)
	if g == nil || g.authz == nil || g.mode == ModeGate {
		return nil, false
	}
	if _, ok := rbac.CurrentUserSessionFromContext(ctx); !ok {
		return nil, false
	}
	return g, true
}

// SubjectFromContext is the caller of the request as the evaluator sees them.
func SubjectFromContext(ctx context.Context) (Subject, bool) {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx)
	if !ok {
		return Subject{}, false
	}
	return Subject{UserID: claims.UserID, SignedIn: true, Version: claims.AccessVersion}, true
}

// Holds asks the key questions of one check, for the caller of the request.
type Holds struct {
	ctx context.Context
	g   *Guard
	s   Subject
}

// Platform reports whether the caller holds k at the platform scope.
func (h Holds) Platform(k Key) (bool, error) { return h.g.authz.Check(h.ctx, h.s, k, PlatformScope()) }

// Event reports whether the caller holds k at the event (an event grant, or a platform grant that reaches every event).
func (h Holds) Event(k Key, eventID uuid.UUID) (bool, error) {
	return h.g.authz.Check(h.ctx, h.s, k, EventScope(eventID))
}

// Anywhere reports whether the caller holds k at the platform or in some event.
func (h Holds) Anywhere(k Key) (bool, error) {
	sc, err := h.g.authz.ScopesWith(h.ctx, h.s, k)
	return sc.Platform || sc.AllEvents || len(sc.Events) > 0, err
}

// Scopes tells where the caller holds k.
func (h Holds) Scopes(k Key) (Scopes, error) { return h.g.authz.ScopesWith(h.ctx, h.s, k) }

// Route is the decision of the route's key check, when it was made for this event.
func (h Holds) Route(eventID uuid.UUID) (allowed, known bool) {
	d := h.g.routeDecision()
	if !d.Set || !d.Conclusive || d.EventID != eventID {
		return false, false
	}
	return d.Allowed, true
}

// HoldsFrom returns the key questions of the request's caller when the key check runs (compare or keys mode, a session).
func HoldsFrom(ctx context.Context) (Holds, bool) {
	g, ok := activeGuard(ctx)
	if !ok {
		return Holds{}, false
	}
	s, _ := SubjectFromContext(ctx)
	return Holds{ctx: ctx, g: g, s: s}, true
}

// Disagree logs one disagreement between today's check and the key check of a site (compare mode).
func Disagree(ctx context.Context, site string, gateAllowed, keysAllowed bool) {
	s, _ := SubjectFromContext(ctx)
	log.Warn().Str("site", site).Str("user_id", s.UserID.String()).Bool("gate_allowed", gateAllowed).
		Bool("keys_allowed", keysAllowed).Msg("authz disagreement")
}

// Decide answers one check of a handler or use case by the mode: gate returns old() and nothing else runs; compare
// returns old() and logs a disagreement with the key check; keys returns the key check, and an error of it is
// returned to the caller, which refuses (fail closed). site names the check in the log; old is lazy because the
// keys mode never needs it.
func Decide(ctx context.Context, site string, old func() (bool, error), keys func(Holds) (bool, error)) (bool, error) {
	g, ok := activeGuard(ctx)
	if !ok {
		return old()
	}
	s, _ := SubjectFromContext(ctx)
	h := Holds{ctx: ctx, g: g, s: s}
	if g.mode == ModeKeys {
		return keys(h)
	}
	oldAllowed, err := old()
	if err != nil {
		return oldAllowed, err
	}
	keyAllowed, keyErr := keys(h)
	switch {
	case keyErr != nil:
		log.Warn().Err(keyErr).Str("site", site).Msg("authz: key check failed")
	case keyAllowed != oldAllowed:
		log.Warn().Str("site", site).Str("user_id", s.UserID.String()).Bool("gate_allowed", oldAllowed).
			Bool("keys_allowed", keyAllowed).Msg("authz disagreement")
	}
	return oldAllowed, nil
}

// DecideBool is Decide for a check that cannot fail and has no lazy cost: old is the answer of today's check. A key
// check that fails refuses in the keys mode.
func DecideBool(ctx context.Context, site string, old bool, keys func(Holds) (bool, error)) bool {
	allowed, err := Decide(ctx, site, func() (bool, error) { return old, nil }, keys)
	if err != nil {
		log.Warn().Err(err).Str("site", site).Msg("authz: key check failed")
		return false
	}
	return allowed
}

// PlatformKey is DecideBool for "the caller holds k at the platform": today's answer old against the key.
func PlatformKey(ctx context.Context, site string, old bool, k Key) bool {
	return DecideBool(ctx, site, old, func(h Holds) (bool, error) { return h.Platform(k) })
}
