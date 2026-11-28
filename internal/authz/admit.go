package authz

import (
	"context"

	"github.com/gofrs/uuid"
)

// Admission is the answer of the key check of a route declaration for one caller.
type Admission struct {
	Allowed bool
	// Conclusive is false when the keys cannot settle the request: the route also admits the caller through a relation
	// (author, participant, captain, team member, owner) that the use case checks and no key matched, or the event the
	// path names is not an id. An inconclusive admission is never Allowed (it fails closed for a reader that forgets
	// to look at Conclusive) and a disagreement with it is not one; Decide hands the decision to the gate.
	Conclusive bool
	// Scope is where the keys were asked: the scope type of the route's source, or "anywhere" for the sources whose
	// object the use case resolves (the key must be held at the platform or in some event).
	Scope ScopeType
}

// Decide is the answer of the keys mode: the key check when it is conclusive, else the decision of the gate (an
// inconclusive check never widens what the gate allows, and never refuses what the gate allows either).
func (a Admission) Decide(gateAllowed bool) bool {
	if !a.Conclusive {
		return gateAllowed
	}
	return a.Allowed
}

// ScopeAnywhere labels an admission asked "at the platform or in some event".
const ScopeAnywhere ScopeType = "anywhere"

// Admit runs the key check of a route declaration (spec §6.1, owner decision 1): the caller passes when they hold every
// AllOf key and, when AnyOf or a relation is declared, one AnyOf key or the relation. The scope comes from the source:
// platform and self ask at the platform; event(:id) and own-team(:id) ask at the event (eventID is the path value,
// uuid.Nil when it is no id); catalog, object(...) and tenant ask "anywhere", because the object is resolved by the use
// case, which then checks it as today; public, service and bearer routes pass without keys (a public route that names
// keys asks them at the platform).
func Admit(ctx context.Context, a Authorizer, s Subject, d Decl, eventID uuid.UUID) (Admission, error) {
	out := Admission{Conclusive: true, Scope: ScopePlatform}
	scope := PlatformScope()
	anywhere := false
	switch d.Scope.Kind() {
	case "service", "bearer":
		out.Allowed = true
		return out, nil
	case "public":
		if len(d.AllOf)+len(d.AnyOf) == 0 {
			out.Allowed = true
			return out, nil
		}
	case "event", "own-team":
		if eventID == uuid.Nil {
			out.Conclusive = false
			return out, nil
		}
		scope, out.Scope = EventScope(eventID), ScopeEvent
	case "catalog", "object", "tenant":
		anywhere, out.Scope = true, ScopeAnywhere
	}

	holds := func(k Key) (bool, error) {
		if !anywhere {
			// A platform key named on an event(:id) route is held at the platform, whatever the event (events.read,
			// events.settings.update, ...: the platform side of the event routes, spec §4).
			if spec, ok := Lookup(k); ok && scope.Type == ScopeEvent && !spec.Allows(ScopeEvent) && spec.Allows(ScopePlatform) {
				return a.Check(ctx, s, k, PlatformScope())
			}
			return a.Check(ctx, s, k, scope)
		}
		held, err := a.ScopesWith(ctx, s, k)
		return held.Platform || held.AllEvents || len(held.Events) > 0, err
	}
	for _, k := range d.AllOf {
		ok, err := holds(k)
		if err != nil || !ok {
			return out, err
		}
	}
	if len(d.AnyOf) == 0 && d.Relation == "" {
		out.Allowed = true
		return out, nil
	}
	for _, k := range d.AnyOf {
		ok, err := holds(k)
		if err != nil {
			return out, err
		}
		if ok {
			out.Allowed = true
			return out, nil
		}
	}
	if d.Relation != "" {
		out.Conclusive = false
	}
	return out, nil
}
