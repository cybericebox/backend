package authz

import (
	"context"

	"github.com/gofrs/uuid"
)

// EffectiveKeys is what GET /api/auth/access tells a frontend (spec §6.3): the expanded effective keys, wildcards and the
// platform-scope rule resolved by the server.
type EffectiveKeys struct {
	// Platform: the keys held at the platform, the implicit and public keys the caller holds, and the event keys a
	// platform grant makes effective in every event (Q20). Events reached only so are not enumerated.
	Platform []Key
	// Events: every event where the caller holds an event grant, with the event keys effective there (a platform
	// grant that reaches every event adds its keys).
	Events map[uuid.UUID][]Key
}

// Effective lists the effective keys of the subject. Catalogue order, so the answer is stable.
func (e *Evaluator) Effective(ctx context.Context, s Subject) (EffectiveKeys, error) {
	out := EffectiveKeys{Platform: []Key{}, Events: map[uuid.UUID][]Key{}}
	now := e.now()
	var platform []Grant
	var events map[uuid.UUID][]Grant
	if s.SignedIn {
		var err error
		if platform, err = e.store.PlatformGrants(ctx, s); err != nil {
			return out, err
		}
		if events, err = e.store.AllEventGrants(ctx, s); err != nil {
			return out, err
		}
	}
	for _, spec := range catalogue {
		k := spec.Key
		switch {
		case implicitKey(spec):
			target := ScopeImplicit
			if spec.Allows(ScopePublic) {
				target = ScopePublic
			}
			if holdsImplicit(s, k) || (s.SignedIn && grantedIn(platform, now, ScopePlatform, k, target)) {
				out.Platform = append(out.Platform, k)
			}
		case !s.SignedIn:
		default:
			atPlatform := spec.Allows(ScopePlatform) && grantedIn(platform, now, ScopePlatform, k, ScopePlatform)
			inEveryEvent := spec.Allows(ScopeEvent) && grantedIn(platform, now, ScopePlatform, k, ScopeEvent)
			if atPlatform || inEveryEvent {
				out.Platform = append(out.Platform, k)
			}
			if spec.Allows(ScopeEvent) && !inEveryEvent {
				for id, grants := range events {
					if grantedIn(grants, now, ScopeEvent, k, ScopeEvent) {
						out.Events[id] = append(out.Events[id], k)
					}
				}
			}
		}
	}
	// A platform grant that reaches every event also lists in each event the caller holds a grant in.
	for id := range events {
		for _, spec := range catalogue {
			if spec.Allows(ScopeEvent) && grantedIn(platform, now, ScopePlatform, spec.Key, ScopeEvent) {
				out.Events[id] = appendKeyOnce(out.Events[id], spec.Key)
			}
		}
	}
	for id, keys := range out.Events {
		out.Events[id] = sortByCatalogue(keys)
	}
	return out, nil
}

func appendKeyOnce(keys []Key, k Key) []Key {
	for _, h := range keys {
		if h == k {
			return keys
		}
	}
	return append(keys, k)
}

func sortByCatalogue(keys []Key) []Key {
	held := make(map[Key]bool, len(keys))
	for _, k := range keys {
		held[k] = true
	}
	out := make([]Key, 0, len(keys))
	for _, s := range catalogue {
		if held[s.Key] {
			out = append(out, s.Key)
		}
	}
	return out
}
