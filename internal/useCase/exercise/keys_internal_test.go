package exercise

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/gofrs/uuid"
	"go.uber.org/mock/gomock"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/authz/authztest"
	"github.com/cybericebox/backend/internal/delivery/repository/exerciseRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	postgresMocks "github.com/cybericebox/backend/internal/delivery/repository/postgres/mocks"
	eventManagerModel "github.com/cybericebox/backend/internal/model/eventManager"
	exerciseModel "github.com/cybericebox/backend/internal/model/exercise"
	"github.com/cybericebox/backend/internal/model/rbac"
)

// keyCase is one built-in role of today's model: the legacy role and membership the gate reads and the grants the keys read.
type keyCase struct {
	name   string
	legacy rbac.Role
	store  authz.GrantStore
	// membership is the legacy event_managers role at the event (nil: none)
	membership *eventManagerModel.Role
}

func keyCases(event uuid.UUID) []keyCase {
	owner, moderator, viewer := eventManagerModel.RoleOwner, eventManagerModel.RoleManager, eventManagerModel.RoleViewer
	return []keyCase{
		{"event_owner", rbac.RoleUser, authztest.AtEvent(event, authz.EventOwner), &owner},
		{"event_moderator", rbac.RoleUser, authztest.AtEvent(event, authz.EventModerator), &moderator},
		{"event_observer", rbac.RoleUser, authztest.AtEvent(event, authz.EventObserver), &viewer},
		{"super_admin", rbac.RoleSuperAdmin, authztest.Platform(authz.SuperAdmin), nil},
		{"admin", rbac.RoleAdmin, authztest.Platform(authz.Admin), nil},
		{"admin_viewer", rbac.RoleAdminViewer, authztest.Platform(authz.AdminViewer), nil},
		{"user", rbac.RoleUser, authztest.Store{}, nil},
	}
}

func keyUseCase(t *testing.T, e postgres.Exercise, event uuid.UUID, membership *eventManagerModel.Role) *ExerciseUseCase {
	t.Helper()
	q := postgresMocks.NewMockQuerier(gomock.NewController(t))
	q.EXPECT().GetExerciseByID(gomock.Any(), e.ID).Return(e, nil).AnyTimes()
	var rows []postgres.ListUserEventMembershipsRow
	if membership != nil {
		rows = append(rows, postgres.ListUserEventMembershipsRow{EventID: event, Role: int16(*membership), InfrastructureAllowed: true})
	}
	q.EXPECT().ListUserEventMemberships(gomock.Any(), gomock.Any()).Return(rows, nil).AnyTimes()
	q.EXPECT().GetEventInfrastructureAllowed(gomock.Any(), gomock.Any()).Return(true, nil).AnyTimes()
	q.EXPECT().IsExerciseReadableBy(gomock.Any(), gomock.Any()).Return(false, nil).AnyTimes()
	return &ExerciseUseCase{exercises: exerciseRepo.New(q)}
}

// keysDifferFromTheGate are the changes the keys make on purpose against today's checks (spec §7.2), read from the
// "use-case exercise.AuthorizeExercise" rows of the registry of differences; every other answer must equal the gate's.
var keysDifferFromTheGate = readUseCaseDifferences("exercise.AuthorizeExercise")

func readUseCaseDifferences(check string) map[string]string {
	b, err := os.ReadFile("../../delivery/controller/http/handler/testdata/routes.keys-mode-differences")
	if err != nil {
		panic(err)
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), " | ", 4)
		if len(parts) == 4 && parts[0] == "use-case "+check {
			out[parts[1]] = parts[3]
		}
	}
	return out
}

func TestExerciseChecksByKeysAgainstTheGateForEveryRole(t *testing.T) {
	event := uuid.Must(uuid.NewV7())
	tasks := map[string]postgres.Exercise{
		"event task":   {ID: uuid.Must(uuid.NewV7()), Name: "task", Scope: int16(exerciseModel.ScopeEvent), OwnerEventID: uuid.NullUUID{UUID: event, Valid: true}},
		"catalog task": {ID: uuid.Must(uuid.NewV7()), Name: "task", Scope: int16(exerciseModel.ScopeCatalog)},
	}
	actions := map[string]Action{"ReadPublished": ActionReadPublished, "Read": ActionRead, "Write": ActionWrite, "Publish": ActionPublish, "Delete": ActionDelete}
	for _, c := range keyCases(event) {
		user := uuid.Must(uuid.NewV7())
		actor := Actor{UserID: user, Role: c.legacy}
		for taskName, task := range tasks {
			uc := keyUseCase(t, task, event, c.membership)
			for actionName, action := range actions {
				id := c.name + "/" + taskName + "/" + actionName
				gate := authztest.Context(context.Background(), authz.ModeGate, c.store, user, c.legacy)
				keys := authztest.Context(context.Background(), authz.ModeKeys, c.store, user, c.legacy)
				compare := authztest.Context(context.Background(), authz.ModeCompare, c.store, user, c.legacy)
				gateAccess, gateErr := uc.AuthorizeExercise(gate, actor, task.ID, action)
				keysAccess, keysErr := uc.AuthorizeExercise(keys, actor, task.ID, action)
				compareAccess, compareErr := uc.AuthorizeExercise(compare, actor, task.ID, action)
				if compareAccess != gateAccess || (compareErr == nil) != (gateErr == nil) {
					t.Errorf("%s: compare answered %v %v, the gate %v %v", id, compareAccess, compareErr, gateAccess, gateErr)
				}
				_, listed := keysDifferFromTheGate[id]
				same := keysAccess == gateAccess && (keysErr == nil) == (gateErr == nil)
				switch {
				case !same && !listed:
					t.Errorf("%s: keys %v %v differ from the gate %v %v and the difference is not listed", id, keysAccess, keysErr, gateAccess, gateErr)
				case same && listed:
					t.Errorf("%s is listed as a difference but the keys agree with the gate", id)
				}
			}
		}
	}
}

func TestAuthorChecksByKeysAgainstTheGateForEveryRole(t *testing.T) {
	event := uuid.Must(uuid.NewV7())
	task := postgres.Exercise{ID: uuid.Must(uuid.NewV7()), Name: "task", Scope: int16(exerciseModel.ScopeEvent), OwnerEventID: uuid.NullUUID{UUID: event, Valid: true}}
	for _, c := range keyCases(event) {
		user := uuid.Must(uuid.NewV7())
		actor := Actor{UserID: user, Role: c.legacy}
		uc := keyUseCase(t, task, event, c.membership)
		checks := map[string]func(ctx context.Context) error{
			"RequireAuthor":         func(ctx context.Context) error { return uc.RequireAuthor(ctx, actor) },
			"RequireTestLabAuthor":  func(ctx context.Context) error { return uc.RequireTestLabAuthor(ctx, actor) },
			"AuthorizeExport":       func(ctx context.Context) error { return uc.AuthorizeExport(ctx, actor, []uuid.UUID{task.ID}) },
			"AuthorizeImport":       func(ctx context.Context) error { return uc.AuthorizeImport(ctx, actor, nil) },
			"AuthorizeImportEvent":  func(ctx context.Context) error { return uc.AuthorizeImport(ctx, actor, &event) },
			"AuthorizeExportSecret": func(ctx context.Context) error { return uc.AuthorizeExportSecrets(ctx, actor, []uuid.UUID{task.ID}) },
		}
		for name, check := range checks {
			if name == "AuthorizeExportSecret" && uc.AuthorizeExport(authztest.Context(context.Background(), authz.ModeGate, c.store, user, c.legacy), actor, []uuid.UUID{task.ID}) != nil {
				continue // the secrets are asked only after the export itself passed
			}
			gate := check(authztest.Context(context.Background(), authz.ModeGate, c.store, user, c.legacy))
			keys := check(authztest.Context(context.Background(), authz.ModeKeys, c.store, user, c.legacy))
			compare := check(authztest.Context(context.Background(), authz.ModeCompare, c.store, user, c.legacy))
			if (compare == nil) != (gate == nil) {
				t.Errorf("%s/%s: compare %v, the gate %v", c.name, name, compare, gate)
			}
			if (keys == nil) != (gate == nil) {
				t.Errorf("%s/%s: keys %v, the gate %v", c.name, name, keys, gate)
			}
		}
	}
}

func TestActorWithoutASessionKeepsTheGate(t *testing.T) {
	event := uuid.Must(uuid.NewV7())
	task := postgres.Exercise{ID: uuid.Must(uuid.NewV7()), Scope: int16(exerciseModel.ScopeCatalog)}
	uc := keyUseCase(t, task, event, nil)
	admin := Actor{UserID: uuid.Must(uuid.NewV7()), Role: rbac.RoleSuperAdmin}
	// A job runs as an actor built from the database: no session in the context, so no key check.
	ctx := authz.WithGuard(context.Background(), authz.NewGuard(authz.ModeKeys, authz.NewEvaluator(authztest.Store{}, nil)))
	if _, err := uc.AuthorizeExercise(ctx, admin, task.ID, ActionWrite); err != nil {
		t.Fatalf("the gate must decide for an actor without a session: %v", err)
	}
}

// A platform key such as exercises.update acts only on tasks the holder can see (spec §5.4): a catalog_editor does not
// open a task that is not readable by them; the global catalog manager (exercises.all.read) sees every task.
func TestPlatformKeysActOnlyOnVisibleTasks(t *testing.T) {
	event := uuid.Must(uuid.NewV7())
	task := postgres.Exercise{ID: uuid.Must(uuid.NewV7()), Name: "task", Scope: int16(exerciseModel.ScopeCatalog)}
	for _, tc := range []struct {
		name     string
		role     authz.RoleName
		readable bool
		want     bool
	}{
		{"catalog_editor, invisible task", authz.CatalogEditor, false, false},
		{"catalog_editor, visible task", authz.CatalogEditor, true, true},
		{"catalog_manager sees every task", authz.CatalogManager, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := uuid.Must(uuid.NewV7())
			q := postgresMocks.NewMockQuerier(gomock.NewController(t))
			q.EXPECT().GetExerciseByID(gomock.Any(), task.ID).Return(task, nil).AnyTimes()
			q.EXPECT().ListUserEventMemberships(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
			q.EXPECT().IsExerciseReadableBy(gomock.Any(), gomock.Any()).Return(tc.readable, nil).AnyTimes()
			uc := &ExerciseUseCase{exercises: exerciseRepo.New(q)}
			actor := Actor{UserID: user, Role: rbac.RoleUser}
			ctx := authztest.Context(context.Background(), authz.ModeKeys, authztest.Platform(tc.role), user, rbac.RoleUser)
			_ = event
			for name, action := range map[string]Action{"Write": ActionWrite, "Publish": ActionPublish, "Delete": ActionDelete} {
				holds := map[string]bool{"Write": true, "Publish": true, "Delete": true}
				if tc.role == authz.CatalogEditor {
					holds["Delete"] = false // catalog_editor holds no delete key at all
				}
				_, err := uc.AuthorizeExercise(ctx, actor, task.ID, action)
				if want := tc.want && holds[name]; (err == nil) != want {
					t.Errorf("%s: allowed=%v, want %v (%v)", name, err == nil, want, err)
				}
			}
			if err := uc.AuthorizeExport(ctx, actor, []uuid.UUID{task.ID}); (err == nil) != tc.want {
				t.Errorf("AuthorizeExport: allowed=%v, want %v", err == nil, tc.want)
			}
		})
	}
}
