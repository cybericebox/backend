package accessGrantRepo

import (
	"context"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
)

type fakeQueries struct{ event uuid.UUID }

func (f fakeQueries) ListPlatformAccessGrants(context.Context, uuid.UUID) ([]postgres.ListPlatformAccessGrantsRow, error) {
	return []postgres.ListPlatformAccessGrantsRow{
		{RoleKey: "admin"},
		{RoleKey: "catalog_reader", ExpiresAt: pgtype.Timestamptz{Time: time.Unix(100, 0), Valid: true}},
	}, nil
}

func (f fakeQueries) ListEventAccessGrants(context.Context, postgres.ListEventAccessGrantsParams) ([]postgres.ListEventAccessGrantsRow, error) {
	return []postgres.ListEventAccessGrantsRow{{RoleKey: "event_owner"}}, nil
}

func (f fakeQueries) ListUserEventAccessGrants(context.Context, uuid.UUID) ([]postgres.ListUserEventAccessGrantsRow, error) {
	return []postgres.ListUserEventAccessGrantsRow{{EventID: f.event, RoleKey: "event_observer"}, {EventID: f.event, RoleKey: "event_owner"}}, nil
}

func TestRepository_MapsGrants(t *testing.T) {
	ev := uuid.Must(uuid.NewV4())
	r := New(fakeQueries{event: ev})
	ctx := context.Background()
	s := authz.Subject{UserID: uuid.Must(uuid.NewV4())}

	platform, err := r.PlatformGrants(ctx, s)
	if err != nil || len(platform) != 2 || platform[0].Role != authz.Admin || !platform[0].ExpiresAt.IsZero() {
		t.Fatalf("platform grants %+v %v", platform, err)
	}
	if platform[1].ExpiresAt.Unix() != 100 {
		t.Fatalf("expiry lost: %+v", platform[1])
	}
	events, err := r.EventGrants(ctx, s, ev)
	if err != nil || len(events) != 1 || events[0].Role != authz.EventOwner {
		t.Fatalf("event grants %+v %v", events, err)
	}
	all, err := r.AllEventGrants(ctx, s)
	if err != nil || len(all[ev]) != 2 {
		t.Fatalf("all event grants %+v %v", all, err)
	}
}
