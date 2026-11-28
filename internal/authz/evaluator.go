package authz

import (
	"context"
	"slices"
	"time"

	"github.com/gofrs/uuid"
)

// Subject is who asks: a signed-in user or nobody (a request without a session). Version is the user's
// access_version, read with the session: every change of the user's grants bumps it, so a cache entry made under
// another version is dropped (spec §8).
type Subject struct {
	UserID   uuid.UUID
	SignedIn bool
	Version  int64
}

// Scope is where a key is asked for: the platform, or one event.
type Scope struct {
	Type    ScopeType
	EventID uuid.UUID
}

// PlatformScope is the platform scope.
func PlatformScope() Scope { return Scope{Type: ScopePlatform} }

// EventScope is the scope of one event.
func EventScope(eventID uuid.UUID) Scope { return Scope{Type: ScopeEvent, EventID: eventID} }

// Grant is a role granted to the subject. A zero ExpiresAt never expires; a grant is live until its ExpiresAt.
type Grant struct {
	Role      RoleName
	ExpiresAt time.Time
}

// Live reports whether the grant is in force at now.
func (g Grant) Live(now time.Time) bool { return g.ExpiresAt.IsZero() || now.Before(g.ExpiresAt) }

// GrantStore reads the grants of the tables of migration 0258. Implementations may cache by the subject's Version.
type GrantStore interface {
	// PlatformGrants are the platform grants of the subject.
	PlatformGrants(ctx context.Context, s Subject) ([]Grant, error)
	// EventGrants are the grants of the subject at one event.
	EventGrants(ctx context.Context, s Subject, eventID uuid.UUID) ([]Grant, error)
	// AllEventGrants are the grants of the subject at every event they hold any in.
	AllEventGrants(ctx context.Context, s Subject) (map[uuid.UUID][]Grant, error)
}

// Scopes tells where a subject holds a key: at the platform, in every event (a platform grant of a
// platform-grantable key or of "*"), and in these single events.
type Scopes struct {
	Platform  bool
	AllEvents bool
	Events    []uuid.UUID
}

// Authorizer answers the two questions of spec §6.1.
type Authorizer interface {
	// Check reports whether the subject holds the key at the scope.
	Check(ctx context.Context, s Subject, k Key, sc Scope) (bool, error)
	// ScopesWith lists where the subject holds the key.
	ScopesWith(ctx context.Context, s Subject, k Key) (Scopes, error)
}

// Evaluator decides from the built-in roles and the grants of a GrantStore (spec §5.2: no deny, a grant is live when
// it has not expired, the keys of every held role add up). The event-end and second-factor rules are not part of P2.
type Evaluator struct {
	store GrantStore
	now   func() time.Time
}

// NewEvaluator builds an Evaluator over a store; now is the clock (nil: time.Now).
func NewEvaluator(store GrantStore, now func() time.Time) *Evaluator {
	if now == nil {
		now = time.Now
	}
	return &Evaluator{store: store, now: now}
}

var builtinRoleByName = func() map[RoleName]Role {
	m := make(map[RoleName]Role, len(builtinRoles))
	for _, r := range builtinRoles {
		m[r.Name] = r
	}
	return m
}()

// RoleOf returns a built-in role without copying it (the keys are never written).
func roleOf(name RoleName) (Role, bool) {
	r, ok := builtinRoleByName[name]
	return r, ok
}

// implicitKey reports whether k is held through the implicit (signed-in) or public role, whatever the scope asked.
func implicitKey(spec KeySpec) bool { return spec.Allows(ScopeImplicit) || spec.Allows(ScopePublic) }

// grantedIn reports whether a grant of one of the roles, made at scope type at, makes k effective at target.
func grantedIn(grants []Grant, now time.Time, at ScopeType, k Key, target ScopeType) bool {
	for _, g := range grants {
		if !g.Live(now) {
			continue
		}
		if r, ok := roleOf(g.Role); ok && r.Scope == at && r.EffectiveAt(k, target) {
			return true
		}
	}
	return false
}

// holdsImplicit reports whether the implicit or public role of the subject covers k.
func holdsImplicit(s Subject, k Key) bool {
	if r, ok := roleOf(Public); ok && r.EffectiveAt(k, ScopePublic) {
		return true
	}
	if s.SignedIn {
		if r, ok := roleOf(User); ok && r.EffectiveAt(k, ScopeImplicit) {
			return true
		}
	}
	return false
}

// Check implements Authorizer. A key outside the catalogue is never held. An implicit or public key does not depend
// on the scope. Any other key is held at the platform by a platform grant; asked at the platform for an event key, it
// is held when a platform grant makes it effective in every event. At an event it is held by a platform grant (for a
// platform-grantable key or "*") or by a grant at that event.
func (e *Evaluator) Check(ctx context.Context, s Subject, k Key, sc Scope) (bool, error) {
	spec, ok := Lookup(k)
	if !ok {
		return false, nil
	}
	now := e.now()
	if implicitKey(spec) {
		if holdsImplicit(s, k) {
			return true, nil
		}
		if !s.SignedIn {
			return false, nil
		}
		// A grantable role covers the implicit keys too ("*" only; the others list what they hold).
		platform, err := e.store.PlatformGrants(ctx, s)
		if err != nil {
			return false, err
		}
		target := ScopeImplicit
		if spec.Allows(ScopePublic) {
			target = ScopePublic
		}
		return grantedIn(platform, now, ScopePlatform, k, target), nil
	}
	if !s.SignedIn {
		return false, nil
	}
	platform, err := e.store.PlatformGrants(ctx, s)
	if err != nil {
		return false, err
	}
	switch sc.Type {
	case ScopePlatform:
		return grantedIn(platform, now, ScopePlatform, k, ScopePlatform) ||
			grantedIn(platform, now, ScopePlatform, k, ScopeEvent), nil
	case ScopeEvent:
		if grantedIn(platform, now, ScopePlatform, k, ScopeEvent) {
			return true, nil
		}
		if !spec.Allows(ScopeEvent) {
			return false, nil
		}
		events, err := e.store.EventGrants(ctx, s, sc.EventID)
		if err != nil {
			return false, err
		}
		return grantedIn(events, now, ScopeEvent, k, ScopeEvent), nil
	}
	return false, nil
}

// ScopesWith implements Authorizer.
func (e *Evaluator) ScopesWith(ctx context.Context, s Subject, k Key) (Scopes, error) {
	var out Scopes
	spec, ok := Lookup(k)
	if !ok {
		return out, nil
	}
	if implicitKey(spec) {
		held, err := e.Check(ctx, s, k, PlatformScope())
		out.Platform, out.AllEvents = held, held
		return out, err
	}
	if !s.SignedIn {
		return out, nil
	}
	now := e.now()
	platform, err := e.store.PlatformGrants(ctx, s)
	if err != nil {
		return out, err
	}
	out.Platform = grantedIn(platform, now, ScopePlatform, k, ScopePlatform)
	out.AllEvents = grantedIn(platform, now, ScopePlatform, k, ScopeEvent)
	if out.AllEvents || !spec.Allows(ScopeEvent) {
		return out, nil
	}
	events, err := e.store.AllEventGrants(ctx, s)
	if err != nil {
		return out, err
	}
	for id, grants := range events {
		if grantedIn(grants, now, ScopeEvent, k, ScopeEvent) {
			out.Events = append(out.Events, id)
		}
	}
	slices.SortFunc(out.Events, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	return out, nil
}
