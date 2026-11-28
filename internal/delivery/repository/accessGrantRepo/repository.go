// Package accessGrantRepo reads the access grants (migration 0258) for the authz evaluator.
package accessGrantRepo

import (
	"context"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
)

type Queries interface {
	ListPlatformAccessGrants(ctx context.Context, subjectID uuid.UUID) ([]postgres.ListPlatformAccessGrantsRow, error)
	ListEventAccessGrants(ctx context.Context, arg postgres.ListEventAccessGrantsParams) ([]postgres.ListEventAccessGrantsRow, error)
	ListUserEventAccessGrants(ctx context.Context, subjectID uuid.UUID) ([]postgres.ListUserEventAccessGrantsRow, error)
}

// Repository implements authz.GrantStore on the database, without a cache.
type Repository struct{ q Queries }

func New(q Queries) *Repository { return &Repository{q: q} }

var _ authz.GrantStore = (*Repository)(nil)

func grant(role string, expires pgtype.Timestamptz) authz.Grant {
	g := authz.Grant{Role: authz.RoleName(role)}
	if expires.Valid {
		g.ExpiresAt = expires.Time
	}
	return g
}

// PlatformGrants implements authz.GrantStore.
func (r *Repository) PlatformGrants(ctx context.Context, s authz.Subject) ([]authz.Grant, error) {
	rows, err := r.q.ListPlatformAccessGrants(ctx, s.UserID)
	if err != nil {
		return nil, err
	}
	out := make([]authz.Grant, len(rows))
	for i, row := range rows {
		out[i] = grant(row.RoleKey, row.ExpiresAt)
	}
	return out, nil
}

// EventGrants implements authz.GrantStore.
func (r *Repository) EventGrants(ctx context.Context, s authz.Subject, eventID uuid.UUID) ([]authz.Grant, error) {
	rows, err := r.q.ListEventAccessGrants(ctx, postgres.ListEventAccessGrantsParams{SubjectID: s.UserID, EventID: eventID})
	if err != nil {
		return nil, err
	}
	out := make([]authz.Grant, len(rows))
	for i, row := range rows {
		out[i] = grant(row.RoleKey, row.ExpiresAt)
	}
	return out, nil
}

// AllEventGrants implements authz.GrantStore.
func (r *Repository) AllEventGrants(ctx context.Context, s authz.Subject) (map[uuid.UUID][]authz.Grant, error) {
	rows, err := r.q.ListUserEventAccessGrants(ctx, s.UserID)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID][]authz.Grant{}
	for _, row := range rows {
		out[row.EventID] = append(out[row.EventID], grant(row.RoleKey, row.ExpiresAt))
	}
	return out, nil
}
