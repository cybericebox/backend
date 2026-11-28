package exercise

import (
	"context"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	repositoryTools "github.com/cybericebox/backend/internal/delivery/repository/tools"
	"github.com/cybericebox/backend/internal/model"
	exerciseModel "github.com/cybericebox/backend/internal/model/exercise"
	"github.com/cybericebox/backend/internal/model/rbac"
)

// reach is the platform reach of the caller under AUTHZ_MODE keys: what each of today's exercise permissions is by key.
type reach struct {
	read, write, create, publish, delete, export, flags bool
}

func (r reach) has(perm rbac.Permission) bool {
	switch perm {
	case rbac.PermExercisesRead:
		return r.read
	case rbac.PermExercisesWrite:
		return r.write
	case rbac.PermExercisesPublish:
		return r.publish
	case rbac.PermExercisesDelete:
		return r.delete
	case rbac.PermExercisesExport:
		return r.export
	}
	return false
}

// isCaller reports whether the actor is the caller of the request, the only one the key check can speak for.
func (u *ExerciseUseCase) isCaller(ctx context.Context, actor Actor) bool {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx)
	return ok && claims.UserID == actor.UserID && authz.Active(ctx)
}

// decide runs today's check or the key check of the mode for the caller of the request; for any other actor today's
// check decides.
func (u *ExerciseUseCase) decide(ctx context.Context, actor Actor, site string, old func() (bool, error), keys func(authz.Holds) (bool, error)) (bool, error) {
	if !u.isCaller(ctx, actor) {
		return old()
	}
	return authz.Decide(ctx, site, old, keys)
}

// withReach fills the platform reach of the actor by key in the keys mode (each of today's platform permissions of the
// exercise routes is one key: read = exercises.all.read, write = exercises.update, create = exercises.create, ...). In
// the compare mode it logs where a key and the role differ and returns the actor unchanged.
func (u *ExerciseUseCase) withReach(ctx context.Context, actor Actor) Actor {
	if actor.reach != nil || !u.isCaller(ctx, actor) {
		return actor
	}
	has := func(site string, perm rbac.Permission, key authz.Key) bool {
		return authz.PlatformKey(ctx, "exercise."+site, actor.Role.HasPermission(perm), key)
	}
	r := reach{
		read:    has("read", rbac.PermExercisesRead, authz.ExercisesAllRead),
		write:   has("write", rbac.PermExercisesWrite, authz.ExercisesUpdate),
		create:  has("create", rbac.PermExercisesWrite, authz.ExercisesCreate),
		publish: has("publish", rbac.PermExercisesPublish, authz.ExercisesPublish),
		delete:  has("delete", rbac.PermExercisesDelete, authz.ExercisesDelete),
		export:  has("export", rbac.PermExercisesExport, authz.ExercisesExport),
		flags:   has("flags", rbac.PermExercisesRead, authz.ExercisesFlagsRead),
	}
	if authz.ModeOf(ctx) == authz.ModeKeys {
		actor.reach = &r
	}
	return actor
}

// manageEvent: the caller creates tasks in the event (an owner or a manager today, event.exercises.create by key).
func (u *ExerciseUseCase) manageEvent(ctx context.Context, actor Actor, eventID uuid.UUID, old bool) bool {
	if !u.isCaller(ctx, actor) {
		return old
	}
	return authz.DecideBool(ctx, "exercise.manageEvent", old, func(h authz.Holds) (bool, error) {
		return h.Event(authz.EventExercisesCreate, eventID)
	})
}

// refinePermissions is the per-task permission list by key: the platform key, or the event key at the task's owner
// event. In the compare mode it logs the differences and returns today's list.
func (u *ExerciseUseCase) refinePermissions(ctx context.Context, actor Actor, owner uuid.NullUUID, eventScoped, published bool, legacy ExercisePermissions) ExercisePermissions {
	if !u.isCaller(ctx, actor) {
		return legacy
	}
	h, ok := authz.HoldsFrom(ctx)
	if !ok {
		return legacy
	}
	either := func(platform, event authz.Key) bool {
		if held, err := h.Platform(platform); err != nil || held {
			return held
		}
		if !eventScoped || !owner.Valid {
			return false
		}
		held, _ := h.Event(event, owner.UUID)
		return held
	}
	byKeys := ExercisePermissions{
		CanRead: either(authz.ExercisesAllRead, authz.EventExercisesRead), CanEdit: either(authz.ExercisesUpdate, authz.EventExercisesUpdate),
		CanPublish: either(authz.ExercisesPublish, authz.EventExercisesPublish), CanDelete: either(authz.ExercisesDelete, authz.EventExercisesDelete),
		CanExport: either(authz.ExercisesExport, authz.EventTasksExport),
	}
	if !eventScoped {
		held, _ := h.Platform(authz.ExercisesAudiencesUpdate)
		byKeys.CanManageAccess = held
	}
	if eventScoped && owner.Valid && published {
		byKeys.CanPropose, _ = h.Event(authz.EventExercisesPublish, owner.UUID)
	}
	if authz.ModeOf(ctx) == authz.ModeKeys {
		return byKeys
	}
	if byKeys != legacy {
		authz.Disagree(ctx, "exercise.permissionsFor", legacy.CanRead, byKeys.CanRead)
	}
	return legacy
}

// visibleToHolder: the holder of a platform key sees the task: exercises.all.read sees every task, anyone else the
// tasks readable by them (the audience rule of the task, exercise_readable_by).
func (u *ExerciseUseCase) visibleToHolder(ctx context.Context, h authz.Holds, id, user uuid.UUID) (bool, error) {
	if all, err := h.Platform(authz.ExercisesAllRead); err != nil || all {
		return all, err
	}
	return u.exercises.ReadableBy(ctx, id, user)
}

// authorizeExerciseByKeys is AuthorizeExercise by key: a platform key gives the action on every task; otherwise an
// event task needs the event key at its owner event (the owner of the object, not "any event"); a catalog task keeps the
// readable-by rule for the published version.
func (u *ExerciseUseCase) authorizeExerciseByKeys(ctx context.Context, actor Actor, id uuid.UUID, action Action) (Access, error) {
	h, ok := authz.HoldsFrom(ctx)
	if !ok {
		return u.authorizeExerciseGate(ctx, actor, id, action)
	}
	platformKey, eventKey := authz.ExercisesAllRead, authz.EventExercisesRead
	switch action {
	case ActionWrite:
		platformKey, eventKey = authz.ExercisesUpdate, authz.EventExercisesUpdate
	case ActionPublish:
		platformKey, eventKey = authz.ExercisesPublish, authz.EventExercisesPublish
	case ActionDelete:
		platformKey, eventKey = authz.ExercisesDelete, authz.EventExercisesDelete
	}
	fail := func(err error) (Access, error) {
		return Access{}, model.ErrPlatform.WithError(err).WithMessage("Failed to check exercise access").Err()
	}
	held, err := h.Platform(platformKey)
	if err != nil {
		return fail(err)
	}
	if held {
		// A platform key such as exercises.update acts only on tasks the holder can see (spec §5.4, decision 13);
		// exercises.all.read sees every task, the read action is the all-read key itself.
		if action != ActionRead && action != ActionReadPublished {
			if visible, visErr := u.visibleToHolder(ctx, h, id, actor.UserID); visErr != nil {
				return fail(visErr)
			} else if !visible {
				return Access{}, exerciseModel.ErrExerciseForbidden.Err()
			}
		}
		flags, flagsErr := h.Platform(authz.ExercisesFlagsRead)
		if flagsErr != nil {
			return fail(flagsErr)
		}
		return Access{Full: true, Flags: flags}, nil
	}
	e, err := u.exercises.GetByID(ctx, id)
	if err != nil {
		if repositoryTools.IsObjectNotFoundError(err) {
			return Access{}, exerciseModel.ErrExerciseNotFound.Err()
		}
		return Access{}, model.ErrPlatform.WithError(err).WithMessage("Failed to get exercise").Err()
	}
	if e.IsEventScoped() {
		if !e.OwnerEventID.Valid {
			return Access{}, exerciseModel.ErrExerciseForbidden.Err()
		}
		held, err = h.Event(eventKey, e.OwnerEventID.UUID)
		if err != nil {
			return fail(err)
		}
		if !held {
			return Access{}, exerciseModel.ErrExerciseForbidden.Err()
		}
		flags, flagsErr := h.Event(authz.EventFlagsRead, e.OwnerEventID.UUID)
		if flagsErr != nil {
			return fail(flagsErr)
		}
		return Access{Full: true, Flags: flags}, nil
	}
	if action != ActionReadPublished {
		return Access{}, exerciseModel.ErrExerciseForbidden.Err()
	}
	readable, err := u.exercises.ReadableBy(ctx, id, actor.UserID)
	if err != nil {
		return fail(err)
	}
	if !readable {
		return Access{}, exerciseModel.ErrExerciseForbidden.Err()
	}
	return Access{}, nil
}
