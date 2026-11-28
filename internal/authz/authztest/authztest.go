// Package authztest builds the request context of a caller for tests of the checks that run inside use cases: a
// session, the grants the caller holds and the guard of one AUTHZ_MODE.
package authztest

import (
	"context"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/model/rbac"
)

// Store is a fixed set of grants: the platform grants of the caller and their grants per event.
type Store struct {
	Platform []authz.Grant
	Events   map[uuid.UUID][]authz.Grant
}

func (s Store) PlatformGrants(context.Context, authz.Subject) ([]authz.Grant, error) {
	return s.Platform, nil
}

func (s Store) EventGrants(_ context.Context, _ authz.Subject, eventID uuid.UUID) ([]authz.Grant, error) {
	return s.Events[eventID], nil
}

func (s Store) AllEventGrants(context.Context, authz.Subject) (map[uuid.UUID][]authz.Grant, error) {
	return s.Events, nil
}

// Platform is a Store with one platform role.
func Platform(role authz.RoleName) Store { return Store{Platform: []authz.Grant{{Role: role}}} }

// AtEvent is a Store with one role at one event.
func AtEvent(eventID uuid.UUID, role authz.RoleName) Store {
	return Store{Events: map[uuid.UUID][]authz.Grant{eventID: {{Role: role}}}}
}

// Context is the context of a request of user, a holder of the grants of store, checked in mode. legacy is the role of
// today's model that the session carries.
func Context(ctx context.Context, mode authz.Mode, store authz.GrantStore, user uuid.UUID, legacy rbac.Role) context.Context {
	ctx = rbac.ContextWithCurrentUserSession(ctx, rbac.Claims{UserID: user, Role: legacy, AccessVersion: 1})
	return authz.WithGuard(ctx, authz.NewGuard(mode, authz.NewEvaluator(store, nil)))
}
