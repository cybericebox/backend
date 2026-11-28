package exercise

import (
	"context"
	"errors"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/delivery/repository/exerciseRepo"
	repositoryTools "github.com/cybericebox/backend/internal/delivery/repository/tools"
	"github.com/cybericebox/backend/internal/model"
	eventManagerModel "github.com/cybericebox/backend/internal/model/eventManager"
	exerciseModel "github.com/cybericebox/backend/internal/model/exercise"
	mediaModel "github.com/cybericebox/backend/internal/model/media"
	"github.com/cybericebox/backend/internal/model/rbac"
)

// Actor is the caller of an exercise route: platform RBAC plus, for event
// managers, the event memberships the policy below derives rights from.
type Actor struct {
	UserID uuid.UUID
	Role   rbac.Role
	// reach is the platform reach the keys give the caller (AUTHZ_MODE keys, set by withReach); nil: today's role.
	reach *reach
}

func (a Actor) has(perm rbac.Permission) bool {
	if a.reach != nil {
		return a.reach.has(perm)
	}
	return a.Role.HasPermission(perm)
}

// canCreate: may create tasks in the catalog (exercises.write today, exercises.create by key).
func (a Actor) canCreate() bool {
	if a.reach != nil {
		return a.reach.create
	}
	return a.Role.HasPermission(rbac.PermExercisesWrite)
}

// seesFlags: the platform reach shows the flags of every task (today with the reading permission).
func (a Actor) seesFlags() bool { return a.reach == nil || a.reach.flags }

// Action is what a route does to one exercise.
type Action int

const (
	// ActionReadPublished: the card and the published version (what a
	// manager may see of an available catalog exercise before forking it).
	ActionReadPublished Action = iota
	// ActionRead: everything — working copy, history, checkpoints, usage.
	ActionRead
	ActionWrite
	ActionPublish
	ActionDelete
)

// rbacPermission is the platform permission that grants an action on any
// exercise (admins).
func (a Action) rbacPermission() rbac.Permission {
	switch a {
	case ActionWrite:
		return rbac.PermExercisesWrite
	case ActionPublish:
		return rbac.PermExercisesPublish
	case ActionDelete:
		return rbac.PermExercisesDelete
	default:
		return rbac.PermExercisesRead
	}
}

// Access is the outcome of AuthorizeExercise: Full is false when the caller
// may only see the published version. Flags is false when the hidden flags must
// be taken out of every version the caller reads: an event viewer reads their
// event's tasks in full except the flags (as the event's own journal hides the
// expected flag from viewers); a published-only reader gets RedactFlags instead.
type Access struct {
	Full  bool
	Flags bool
}

// AuthorizeExercise is the single data-dependent policy of the exercise
// routes (gated by PermSelf): platform RBAC grants everything; otherwise
// rights come from the membership of the owner event (read for any member,
// the rest for owners/managers); a published catalog exercise available to one
// of the caller's events is readable (published version only). Denials are
// 403 without saying why (category B).
func (u *ExerciseUseCase) AuthorizeExercise(ctx context.Context, actor Actor, id uuid.UUID, action Action) (Access, error) {
	if !u.isCaller(ctx, actor) {
		return u.authorizeExerciseGate(ctx, actor, id, action)
	}
	switch authz.ModeOf(ctx) {
	case authz.ModeKeys:
		return u.authorizeExerciseByKeys(ctx, actor, id, action)
	case authz.ModeCompare:
		access, err := u.authorizeExerciseGate(ctx, actor, id, action)
		keyAccess, keyErr := u.authorizeExerciseByKeys(ctx, actor, id, action)
		if (err == nil) != (keyErr == nil) || (err == nil && access != keyAccess) {
			authz.Disagree(ctx, "exercise.AuthorizeExercise", err == nil, keyErr == nil)
		}
		return access, err
	}
	return u.authorizeExerciseGate(ctx, actor, id, action)
}

func (u *ExerciseUseCase) authorizeExerciseGate(ctx context.Context, actor Actor, id uuid.UUID, action Action) (Access, error) {
	if actor.has(action.rbacPermission()) {
		return Access{Full: true, Flags: actor.seesFlags()}, nil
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
		role, member, roleErr := u.membershipRole(ctx, e.OwnerEventID.UUID, actor.UserID)
		if roleErr != nil {
			return Access{}, roleErr
		}
		if !member || (action > ActionRead && !canManage(role)) {
			return Access{}, exerciseModel.ErrExerciseForbidden.Err()
		}
		return Access{Full: true, Flags: canManage(role)}, nil
	}
	if action != ActionReadPublished {
		return Access{}, exerciseModel.ErrExerciseForbidden.Err()
	}
	readable, err := u.exercises.ReadableBy(ctx, id, actor.UserID)
	if err != nil {
		return Access{}, model.ErrPlatform.WithError(err).WithMessage("Failed to check exercise access").Err()
	}
	if !readable {
		return Access{}, exerciseModel.ErrExerciseForbidden.Err()
	}
	return Access{}, nil
}

// RedactFlags removes the solution (answer values and state conditions) a non-admin reader of a published catalog version may not see: they stay
// only where the exercise is attached to an event the caller manages, at the version that attachment pins and,
// for a fixed-variant attachment, in that variant alone. The view's own variants are never mutated.
func (u *ExerciseUseCase) RedactFlags(ctx context.Context, actor Actor, v VersionView) (VersionView, error) {
	attachments, err := u.exercises.Attachments(ctx, v.ExerciseID, actor.UserID)
	if err != nil {
		return VersionView{}, model.ErrPlatform.WithError(err).WithMessage("Failed to get exercise attachments").Err()
	}
	all, only := false, map[int32]bool{}
	for _, a := range attachments {
		if !canManage(a.Role) || a.VersionID != v.ID {
			continue
		}
		if a.Fixed {
			only[a.FixedVariantIndex] = true
		} else {
			all = true
		}
	}
	if all {
		return v, nil
	}
	variants := make([]exerciseModel.Variant, len(v.Variants))
	copy(variants, v.Variants)
	for i := range variants {
		if only[int32(i)] {
			continue
		}
		tasks := make([]exerciseModel.Task, len(variants[i].Tasks))
		for ti := range tasks {
			tasks[ti] = variants[i].Tasks[ti].WithoutSolution()
		}
		variants[i].Tasks = tasks
	}
	v.Variants = variants
	return v, nil
}

// WithoutFlags is the version with every solution taken out (the answer values and the state conditions of each
// task), for a reader who sees the content but never the flags (an event viewer). The view's own variants
// are never mutated.
func WithoutFlags(v VersionView) VersionView {
	variants := make([]exerciseModel.Variant, len(v.Variants))
	copy(variants, v.Variants)
	for i := range variants {
		tasks := make([]exerciseModel.Task, len(variants[i].Tasks))
		for ti := range tasks {
			tasks[ti] = variants[i].Tasks[ti].WithoutSolution()
		}
		variants[i].Tasks = tasks
	}
	v.Variants = variants
	return v
}

// WithoutNotes is the version with the internal notes blanked (AdminNote, every Variants[].Note) and the opponents and the
// defender block of every variant taken out (author content for the Academy): they are for full access only, i.e. admins and the owner
// event's owners/managers (Access.Flags). The view's own variants are never mutated.
func WithoutNotes(v VersionView) VersionView {
	variants := make([]exerciseModel.Variant, len(v.Variants))
	copy(variants, v.Variants)
	for i := range variants {
		variants[i].Note = ""
		variants[i].Opponents = nil
		variants[i].Defender = nil
	}
	v.AdminNote, v.Variants = "", variants
	return v
}

// RequireTestLabAuthor lets through who may run a test deploy: exercises.write, or a manage membership of an
// event that has infrastructure. The test-lab room check and bookings are for these authors only.
func (u *ExerciseUseCase) RequireTestLabAuthor(ctx context.Context, actor Actor) error {
	allowed, err := u.decide(ctx, actor, "exercise.RequireTestLabAuthor", func() (bool, error) {
		return u.requireTestLabAuthorGate(ctx, actor) == nil, nil
	}, func(h authz.Holds) (bool, error) {
		// exercises.testlab.start at the platform, or in an event that allows infrastructure (a domain rule that stays).
		scopes, err := h.Scopes(authz.ExercisesTestlabStart)
		if err != nil || scopes.Platform {
			return scopes.Platform, err
		}
		for _, id := range scopes.Events {
			allowed, infraErr := u.exercises.EventInfrastructureAllowed(ctx, id)
			if infraErr == nil && allowed {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		return err
	}
	if !allowed {
		return exerciseModel.ErrExerciseForbidden.Err()
	}
	return nil
}

func (u *ExerciseUseCase) requireTestLabAuthorGate(ctx context.Context, actor Actor) error {
	if actor.has(rbac.PermExercisesWrite) {
		return nil
	}
	memberships, err := u.exercises.Memberships(ctx, actor.UserID)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get event memberships").Err()
	}
	for _, m := range memberships {
		if canManage(m.Role) && m.InfrastructureAllowed {
			return nil
		}
	}
	return exerciseModel.ErrExerciseForbidden.Err()
}

func canManage(role int16) bool {
	return eventManagerModel.Role(role) == eventManagerModel.RoleOwner || eventManagerModel.Role(role) == eventManagerModel.RoleManager
}

func (u *ExerciseUseCase) membershipRole(ctx context.Context, eventID, userID uuid.UUID) (int16, bool, error) {
	memberships, err := u.exercises.Memberships(ctx, userID)
	if err != nil {
		return 0, false, model.ErrPlatform.WithError(err).WithMessage("Failed to get event memberships").Err()
	}
	for _, m := range memberships {
		if m.EventID == eventID {
			return m.Role, true, nil
		}
	}
	return 0, false, nil
}

// AccessEvent is one event the caller works with in the exercises app.
type AccessEvent struct {
	ID                    uuid.UUID
	Name                  string
	Tag                   string
	CanWrite              bool
	InfrastructureAllowed bool
}

// AccessSummary tells the exercises app what the caller may do.
type AccessSummary struct {
	IsAdmin          bool
	CanCreateCatalog bool
	CanPublish       bool
	CanDelete        bool
	CanExport        bool
	// CanImport: the caller may import somewhere (the catalog, or an event they manage); CanExport is also true
	// for event moderators, who export the tasks of their events (per task: Permissions.CanExport).
	CanImport bool
	Events    []AccessEvent
}

func (u *ExerciseUseCase) GetAccessSummary(ctx context.Context, actor Actor) (AccessSummary, error) {
	actor = u.withReach(ctx, actor)
	memberships, err := u.exercises.Memberships(ctx, actor.UserID)
	if err != nil {
		return AccessSummary{}, model.ErrPlatform.WithError(err).WithMessage("Failed to get event memberships").Err()
	}
	out := AccessSummary{
		IsAdmin: actor.has(rbac.PermExercisesRead), CanCreateCatalog: actor.has(rbac.PermExercisesWrite),
		CanPublish: actor.has(rbac.PermExercisesPublish), CanDelete: actor.has(rbac.PermExercisesDelete),
		CanExport: actor.has(rbac.PermExercisesExport), CanImport: actor.has(rbac.PermExercisesWrite),
		Events: make([]AccessEvent, 0, len(memberships)),
	}
	for _, m := range memberships {
		manage := u.manageEvent(ctx, actor, m.EventID, canManage(m.Role))
		out.Events = append(out.Events, AccessEvent{ID: m.EventID, Name: m.Name, Tag: m.Tag, CanWrite: manage, InfrastructureAllowed: m.InfrastructureAllowed})
		out.CanImport = out.CanImport || manage
		out.CanExport = out.CanExport || manage
	}
	return out, nil
}

// permissionsFor computes what the caller may do with one exercise, given
// their memberships (one query per page). Proposing an event exercise to the
// catalog belongs to the owner event's owners and managers only: an admin who
// is one of them may propose too, the admin role alone never does.
func permissionsFor(actor Actor, e exerciseModel.Exercise, memberships map[uuid.UUID]int16) ExercisePermissions {
	manage := false
	if e.IsEventScoped() && e.OwnerEventID.Valid {
		role, member := memberships[e.OwnerEventID.UUID]
		manage = member && canManage(role)
	}
	propose := manage && e.PublishedVersionID.Valid && e.ArchivedAt == nil
	if actor.has(rbac.PermExercisesRead) {
		write := actor.has(rbac.PermExercisesWrite)
		return ExercisePermissions{
			CanRead: true, CanEdit: write, CanPublish: actor.has(rbac.PermExercisesPublish),
			CanDelete: actor.has(rbac.PermExercisesDelete), CanManageAccess: write && !e.IsEventScoped(),
			CanPropose: propose, CanExport: actor.has(rbac.PermExercisesExport),
		}
	}
	if !e.IsEventScoped() || !e.OwnerEventID.Valid {
		return ExercisePermissions{}
	}
	_, member := memberships[e.OwnerEventID.UUID]
	return ExercisePermissions{CanRead: member, CanEdit: manage, CanPublish: manage, CanDelete: manage, CanExport: manage, CanPropose: propose}
}

// membershipMap reads the caller's event roles, admins included: an admin
// who manages the owner event may propose its exercise.
func (u *ExerciseUseCase) membershipMap(ctx context.Context, actor Actor) (map[uuid.UUID]int16, error) {
	out := map[uuid.UUID]int16{}
	memberships, err := u.exercises.Memberships(ctx, actor.UserID)
	if err != nil {
		return nil, model.ErrPlatform.WithError(err).WithMessage("Failed to get event memberships").Err()
	}
	for _, m := range memberships {
		out[m.EventID] = m.Role
	}
	return out, nil
}

// requireCreateScope checks who may create where: a catalog exercise needs
// exercises.write; an event exercise needs that (admin) or a manage
// membership of the owner event.
func (u *ExerciseUseCase) requireCreateScope(ctx context.Context, actor Actor, ownerEventID *uuid.UUID) error {
	if ownerEventID != nil {
		if _, err := u.eventInfrastructure(ctx, *ownerEventID); err != nil {
			return err
		}
	}
	allowed, err := u.decide(ctx, actor, "exercise.requireCreateScope", func() (bool, error) {
		if actor.Role.HasPermission(rbac.PermExercisesWrite) {
			return true, nil
		}
		if ownerEventID == nil {
			return false, nil
		}
		role, member, err := u.membershipRole(ctx, *ownerEventID, actor.UserID)
		return err == nil && member && canManage(role), err
	}, func(h authz.Holds) (bool, error) {
		if held, err := h.Platform(authz.ExercisesCreate); err != nil || held || ownerEventID == nil {
			return held, err
		}
		return h.Event(authz.EventExercisesCreate, *ownerEventID)
	})
	if err != nil {
		return err
	}
	if !allowed {
		return exerciseModel.ErrExerciseForbidden.Err()
	}
	return nil
}

func (u *ExerciseUseCase) eventInfrastructure(ctx context.Context, eventID uuid.UUID) (bool, error) {
	allowed, err := u.exercises.EventInfrastructureAllowed(ctx, eventID)
	if err != nil {
		if repositoryTools.IsObjectNotFoundError(err) {
			return false, exerciseModel.ErrExerciseForbidden.Err()
		}
		return false, model.ErrPlatform.WithError(err).WithMessage("Failed to get event").Err()
	}
	return allowed, nil
}

// requireInfrastructureAllowed keeps lab topologies out of event exercises
// whose owner event does not allow infrastructure (saving and publishing).
func (u *ExerciseUseCase) requireInfrastructureAllowed(ctx context.Context, e exerciseModel.Exercise, variants []exerciseModel.Variant) error {
	if !e.IsEventScoped() || !exerciseModel.HasInfrastructure(variants) {
		return nil
	}
	if !e.OwnerEventID.Valid {
		return exerciseModel.ErrExerciseInfrastructureNotAllowed.Err()
	}
	allowed, err := u.eventInfrastructure(ctx, e.OwnerEventID.UUID)
	if err != nil {
		return err
	}
	if !allowed {
		return exerciseModel.ErrExerciseInfrastructureNotAllowed.Err()
	}
	return nil
}

// AuthorizeFileUpload: admins, and anyone who manages at least one event.
func (u *ExerciseUseCase) AuthorizeFileUpload(ctx context.Context, actor Actor) error {
	return u.RequireAuthor(ctx, actor)
}

// RequireAuthor lets through who may create tasks somewhere: exercises.write (the catalog and every event), or an
// owner/manager of at least one event (that event). It guards what is not about one target: the upload of a file
// or an archive, the example archive.
func (u *ExerciseUseCase) RequireAuthor(ctx context.Context, actor Actor) error {
	allowed, err := u.decide(ctx, actor, "exercise.RequireAuthor", func() (bool, error) {
		if actor.Role.HasPermission(rbac.PermExercisesWrite) {
			return true, nil
		}
		return u.managesAnyEvent(ctx, actor)
	}, func(h authz.Holds) (bool, error) {
		// Whoever may create tasks somewhere: exercises.create at the platform, or event.exercises.create in some event.
		for _, k := range []authz.Key{authz.ExercisesCreate, authz.EventExercisesCreate} {
			if held, err := h.Anywhere(k); err != nil || held {
				return held, err
			}
		}
		return false, nil
	})
	if err != nil {
		return err
	}
	if !allowed {
		return exerciseModel.ErrExerciseForbidden.Err()
	}
	return nil
}

func (u *ExerciseUseCase) managesAnyEvent(ctx context.Context, actor Actor) (bool, error) {
	memberships, err := u.exercises.Memberships(ctx, actor.UserID)
	if err != nil {
		return false, model.ErrPlatform.WithError(err).WithMessage("Failed to get event memberships").Err()
	}
	for _, m := range memberships {
		if canManage(m.Role) {
			return true, nil
		}
	}
	return false, nil
}

// AuthorizeImport checks where the caller may import tasks: the same rule as creating one (requireCreateScope).
// The platform catalog (ownerEventID nil) needs exercises.write; an event needs that or an owner/manager
// membership of it.
func (u *ExerciseUseCase) AuthorizeImport(ctx context.Context, actor Actor, ownerEventID *uuid.UUID) error {
	return u.requireCreateScope(ctx, actor, ownerEventID)
}

// AuthorizeExport checks that the caller may export every one of the tasks. exercises.export exports any task.
// Otherwise only the tasks of an event the caller owns or manages: an archive carries every version and variant
// with the flags (and, with a password, the secrets), more than a moderator may read of a catalog task — even one
// attached to their event — or than a viewer may read of their event's tasks.
func (u *ExerciseUseCase) AuthorizeExport(ctx context.Context, actor Actor, ids []uuid.UUID) error {
	var gateErr error
	allowed, err := u.decide(ctx, actor, "exercise.AuthorizeExport", func() (bool, error) {
		gateErr = u.authorizeExportGate(ctx, actor, ids)
		return gateErr == nil, nil
	}, func(h authz.Holds) (bool, error) {
		if held, err := h.Platform(authz.ExercisesExport); err != nil || held {
			if err != nil || !held {
				return held, err
			}
			// exercises.export acts only on tasks the holder can see.
			for _, id := range ids {
				if visible, visErr := u.visibleToHolder(ctx, h, id, actor.UserID); visErr != nil || !visible {
					return false, visErr
				}
			}
			return true, nil
		}
		for _, id := range ids {
			e, getErr := u.exercises.GetByID(ctx, id)
			if getErr != nil {
				return false, getErr
			}
			if !e.IsEventScoped() || !e.OwnerEventID.Valid {
				return false, nil
			}
			if held, err := h.Event(authz.EventTasksExport, e.OwnerEventID.UUID); err != nil || !held {
				return false, err
			}
		}
		return true, nil
	})
	if err != nil {
		if repositoryTools.IsObjectNotFoundError(err) {
			return exerciseModel.ErrExerciseNotFound.Err()
		}
		return err
	}
	if allowed {
		return nil
	}
	if gateErr != nil && !errors.Is(gateErr, exerciseModel.ErrExerciseForbidden.Err()) {
		return gateErr
	}
	return exerciseModel.ErrExerciseForbidden.Err()
}

// AuthorizeExportSecrets decides whether an export may carry secret values (data-level key exercises.secrets.read). Today
// whoever may export may take the secrets; by key, exercises.secrets.read at the platform, or, for tasks owned by an
// event, the export right of that event (the event roles have no secrets key of their own: a moderator keeps the
// secrets of the event's own tasks, as today). AuthorizeExport has already passed.
func (u *ExerciseUseCase) AuthorizeExportSecrets(ctx context.Context, actor Actor, ids []uuid.UUID) error {
	allowed, err := u.decide(ctx, actor, "exercise.AuthorizeExportSecrets", func() (bool, error) { return true, nil }, func(h authz.Holds) (bool, error) {
		if held, err := h.Platform(authz.ExercisesSecretsRead); err != nil || held {
			return held, err
		}
		for _, id := range ids {
			e, getErr := u.exercises.GetByID(ctx, id)
			if getErr != nil {
				return false, getErr
			}
			if !e.IsEventScoped() || !e.OwnerEventID.Valid {
				return false, nil
			}
			if held, err := h.Event(authz.EventTasksExport, e.OwnerEventID.UUID); err != nil || !held {
				return false, err
			}
		}
		return true, nil
	})
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to check export access").Err()
	}
	if !allowed {
		return exerciseModel.ErrExerciseForbidden.Err()
	}
	return nil
}

func (u *ExerciseUseCase) authorizeExportGate(ctx context.Context, actor Actor, ids []uuid.UUID) error {
	if actor.has(rbac.PermExercisesExport) {
		return nil
	}
	rows, err := u.exercises.Memberships(ctx, actor.UserID)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get event memberships").Err()
	}
	memberships := make(map[uuid.UUID]int16, len(rows))
	for _, m := range rows {
		memberships[m.EventID] = m.Role
	}
	for _, id := range ids {
		e, getErr := u.exercises.GetByID(ctx, id)
		if getErr != nil {
			if repositoryTools.IsObjectNotFoundError(getErr) {
				return exerciseModel.ErrExerciseNotFound.Err()
			}
			return model.ErrPlatform.WithError(getErr).WithMessage("Failed to get exercise").Err()
		}
		if !canExportEventTask(e, memberships) {
			return exerciseModel.ErrExerciseForbidden.Err()
		}
	}
	return nil
}

// canExportEventTask: an event task whose owner event the caller owns or manages.
func canExportEventTask(e exerciseModel.Exercise, memberships map[uuid.UUID]int16) bool {
	if !e.IsEventScoped() || !e.OwnerEventID.Valid {
		return false
	}
	role, member := memberships[e.OwnerEventID.UUID]
	return member && canManage(role)
}

// AuthorizeFileDownload: the uploader, and readers of an exercise whose
// versions reference the file (admins read every exercise). The media table is
// shared by every kind of file (answer files, avatars, event images), so an
// exercises.read role is NOT a licence for any media id: a file no exercise
// version references is not an exercise file, whoever asks.
func (u *ExerciseUseCase) AuthorizeFileDownload(ctx context.Context, actor Actor, file mediaModel.File) error {
	actor = u.withReach(ctx, actor)
	if file.CreatedBy.Valid && file.CreatedBy.UUID == actor.UserID {
		return nil
	}
	ids, err := u.exercises.FileExerciseIDs(ctx, file.ID, mediaModel.RefTypeExerciseVersion)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get file references").Err()
	}
	if len(ids) > 0 && actor.has(rbac.PermExercisesRead) {
		return nil
	}
	for _, id := range ids {
		if _, authErr := u.AuthorizeExercise(ctx, actor, id, ActionReadPublished); authErr == nil {
			return nil
		}
	}
	return mediaModel.ErrFileNotFound.Err()
}

// visibilityFor turns list filters into repository visibility: non-admins see
// only what they may read.
func visibilityFor(actor Actor, f ExercisesFilter) exerciseRepo.Visibility {
	v := exerciseRepo.Visibility{Scope: f.Scope, Infrastructure: f.Infrastructure}
	if v.Scope != "catalog" && v.Scope != "event" {
		v.Scope = ""
	}
	if v.Infrastructure != "yes" && v.Infrastructure != "no" {
		v.Infrastructure = ""
	}
	v.EventIDs = f.EventIDs
	if !actor.has(rbac.PermExercisesRead) {
		v.ViewerID = uuid.NullUUID{UUID: actor.UserID, Valid: true}
	}
	return v
}
