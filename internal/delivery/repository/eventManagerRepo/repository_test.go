package eventManagerRepo_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybericebox/backend/internal/model/rbac"
	access "github.com/cybericebox/backend/internal/useCase/eventManager"
	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"

	eventManagerRepo "github.com/cybericebox/backend/internal/delivery/repository/eventManagerRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	eventManagerModel "github.com/cybericebox/backend/internal/model/eventManager"
)

type fakeQueries struct {
	row     postgres.EventManager
	err     error
	created postgres.EventManager
}

func (f fakeQueries) ListEventManagers(_ context.Context, _ uuid.UUID) ([]postgres.EventManager, error) {
	return nil, f.err
}

func (f fakeQueries) UpsertEventManager(_ context.Context, _ postgres.UpsertEventManagerParams) (postgres.EventManager, error) {
	return f.created, f.err
}

func (f fakeQueries) DeleteNonOwnerEventManager(_ context.Context, _ postgres.DeleteNonOwnerEventManagerParams) (int64, error) {
	return 1, f.err
}

func (f fakeQueries) GetEventManager(_ context.Context, _ postgres.GetEventManagerParams) (postgres.EventManager, error) {
	return f.row, f.err
}

func (f fakeQueries) CreateEventManager(_ context.Context, _ postgres.CreateEventManagerParams) (postgres.EventManager, error) {
	return f.created, f.err
}

func (f fakeQueries) LockEventUserAccess(_ context.Context, _ postgres.LockEventUserAccessParams) error {
	return f.err
}

func (f fakeQueries) HasLiveEventAccessGrant(_ context.Context, a postgres.HasLiveEventAccessGrantParams) (bool, error) {
	return a.EventID != uuid.Nil && a.UserID != uuid.Nil && f.row.Role == 1, f.err
}

func TestHasLiveGrantAsksTheEventAndTheUser(t *testing.T) {
	e, u := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	held, err := eventManagerRepo.New(fakeQueries{row: postgres.EventManager{Role: 1}}).HasLiveGrant(context.Background(), e, u)
	if err != nil || !held {
		t.Fatalf("held %v err %v", held, err)
	}
	if held, _ := eventManagerRepo.New(fakeQueries{}).HasLiveGrant(context.Background(), e, u); held {
		t.Fatal("no grant, not staff")
	}
}

func TestGetMapsMembershipAndKeepsItScopedToEventAndUser(t *testing.T) {
	eventID := uuid.Must(uuid.NewV7())
	userID := uuid.Must(uuid.NewV7())
	createdAt := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)
	repo := eventManagerRepo.New(fakeQueries{row: postgres.EventManager{
		EventID: eventID, UserID: userID, Role: int16(eventManagerModel.RoleManager), CreatedAt: createdAt,
	}})

	m, err := repo.Get(context.Background(), eventID, userID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if m.EventID != eventID || m.UserID != userID || m.Role != eventManagerModel.RoleManager || !m.CreatedAt.Equal(createdAt) {
		t.Fatalf("membership: %+v", m)
	}
}

func TestGetPreservesNotFoundForAccessUseCaseToHide(t *testing.T) {
	repo := eventManagerRepo.New(fakeQueries{err: errors.New("not found")})
	if _, err := repo.Get(context.Background(), uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())); err == nil {
		t.Fatal("Get must return the repository error")
	}
}

func TestCreatePersistsTheOwnerMembership(t *testing.T) {
	eventID := uuid.Must(uuid.NewV7())
	userID := uuid.Must(uuid.NewV7())
	createdAt := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)
	membership, _ := eventManagerModel.New(eventID, userID, eventManagerModel.RoleOwner, createdAt)
	repo := eventManagerRepo.New(fakeQueries{created: postgres.EventManager{
		EventID: eventID, UserID: userID, Role: int16(eventManagerModel.RoleOwner), CreatedAt: createdAt,
	}})

	got, err := repo.Create(context.Background(), membership)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got != membership {
		t.Fatalf("created membership: got %+v, want %+v", got, membership)
	}
}

func TestMissingSQLMembershipBecomesForbiddenAtActualAccessBoundary(t *testing.T) {
	eventID, userID := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	repo := eventManagerRepo.New(fakeQueries{err: pgx.ErrNoRows})
	ctx := rbac.ContextWithCurrentUserSession(context.Background(), rbac.Claims{UserID: userID, Role: rbac.RoleUser})
	uc := access.NewAccessUseCase(repo)
	if err := uc.RequireRead(ctx, eventID, userID); !errors.Is(err, eventManagerModel.ErrEventManagementForbidden.Err()) {
		t.Fatalf("plain participant missing SQL membership must be forbidden, got %v", err)
	}
	if err := uc.RequireManage(ctx, eventID, userID); !errors.Is(err, eventManagerModel.ErrEventManagementForbidden.Err()) {
		t.Fatalf("missing membership must never grant management: %v", err)
	}
}
func TestSQLMembershipStorageErrorIsNotHiddenAsForbidden(t *testing.T) {
	failure := errors.New("database unavailable")
	uc := access.NewAccessUseCase(eventManagerRepo.New(fakeQueries{err: failure}))
	if err := uc.RequireRead(context.Background(), uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())); !errors.Is(err, failure) {
		t.Fatal(err)
	}
}
