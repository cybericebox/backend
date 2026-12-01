package event

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/uuid"
	"github.com/rs/zerolog/log"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/cybericebox/backend/internal/delivery/repository/eventChallengeRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventConfigRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventExerciseRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventLabRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventLabRevealRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventStageRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventStandRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/exerciseRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/labBindingRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/teamChallengeRepo"
	repositoryTools "github.com/cybericebox/backend/internal/delivery/repository/tools"
	"github.com/cybericebox/backend/internal/model"
	errorJournal "github.com/cybericebox/backend/internal/model/errorJournal"
	eventModel "github.com/cybericebox/backend/internal/model/event"
	eventChallengeModel "github.com/cybericebox/backend/internal/model/eventChallenge"
	eventConfigModel "github.com/cybericebox/backend/internal/model/eventConfig"
	eventExerciseModel "github.com/cybericebox/backend/internal/model/eventExercise"
	eventLabModel "github.com/cybericebox/backend/internal/model/eventLab"
	eventStandModel "github.com/cybericebox/backend/internal/model/eventStand"
	exerciseModel "github.com/cybericebox/backend/internal/model/exercise"
	imageRegistryModel "github.com/cybericebox/backend/internal/model/imageRegistry"
	infraModel "github.com/cybericebox/backend/internal/model/infrastructure"
	labBindingModel "github.com/cybericebox/backend/internal/model/labBinding"
	signalModel "github.com/cybericebox/backend/internal/model/signal"
	teamChallengeModel "github.com/cybericebox/backend/internal/model/teamChallenge"
	"github.com/cybericebox/backend/internal/model/usertext"
)

// DefaultStandDeployBudget bounds agent deploy calls per event and pass (a pass
// runs every 10 seconds), so one large event cannot monopolize a pass; the
// remaining Labs deploy on the next one. It only protects the agent API from a
// burst: the launch pacing is the Laboratory operator's queue, so this is high.
const DefaultStandDeployBudget = 200

// standLabDeleter is the optional agent capability a recreate needs. It is
// separate from Infrastructure so narrow test doubles stay unaffected.
type standLabDeleter interface {
	DeleteLab(ctx context.Context, group, lab string) error
}

// standLabLister is the optional agent capability that finds Labs of a team group nobody wants any more.
type standLabLister interface {
	ListGroupLabs(ctx context.Context, group string) ([]string, error)
}

// ReconcileEventStands is the schedule-driven stand engine (River periodic
// job). Every pass re-derives the complete desired state from the database:
// the schedule follows lifecycle and setting changes without rescheduling,
// every write is conditional, and a restart loses nothing. One failing event
// does not stop the others.
func (u *EventUseCase) ReconcileEventStands(ctx context.Context) error {
	now := time.Now()
	u.prewarmEventImages(ctx, now)
	eventIDs, err := u.stands.ListEvents(ctx, now)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to list stand events").Err()
	}
	var errs []error
	for _, eventID := range eventIDs {
		if err = u.reconcileEventStands(ctx, eventID, now); err != nil {
			log.Error().Err(err).Str("event_id", eventID.String()).Msg("Stand reconcile failed")
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (u *EventUseCase) reconcileEventStands(ctx context.Context, eventID uuid.UUID, now time.Time) error {
	if u.uow == nil {
		return model.ErrPlatform.WithMessage("Event transaction is not configured").Err()
	}
	e, err := u.events.GetByID(ctx, eventID)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get stand event").Err()
	}
	config, err := u.configs.Get(ctx, eventID)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get stand timing").Err()
	}
	if u.lifecycleControls {
		if err = u.ReconcileStageLabLifecycle(ctx, eventID, now); err != nil {
			return err
		}
		if err = u.prepareRetainedStageSelections(ctx, eventID, now); err != nil {
			return err
		}
	}
	rollout, err := u.standRollout(ctx, eventID)
	if err != nil {
		return err
	}
	// The deploy lead is computed from the workload (the stand window only brackets it): nothing happens before
	// the first labs are due. The sets of a later stage wait for their own lead (schedule.NotDue).
	schedule := u.standSchedule(ctx, e, now)
	if teardownAt := config.StandTiming.TeardownAt(e.Lifecycle.EffectiveFinishAt()); teardownAt != nil && !now.Before(*teardownAt) {
		if u.lifecycleControls {
			return u.ReconcileLabRetention(ctx, now)
		}
		if u.labsEndWithReservation(ctx, e.ID, e.Lifecycle.WithdrawAt) {
			return nil // the end of the reservation window deletes the labs (ReservationPartEnded), nothing else does
		}
		return u.tearDownEventStands(ctx, e, now)
	}
	// Initialize the hidden team in this background write path even while
	// challenge Labs are not due. Its dirty access sync still must pass
	// reservation admission before any VPN infrastructure is created.
	if err = u.ensureModeratorsTeam(ctx, eventID, now, e.InfrastructureAllowed); err != nil {
		return err
	}
	if now.Before(schedule.InitialDeployAt) {
		return nil
	}
	if u.holdForPrewarm(e, schedule.InitialDeployAt, now) {
		return nil
	}
	var errs []error
	if e.InfrastructureAllowed && u.laboratoriesUsable(ctx) {
		if err = u.moveLegacyStandLabs(ctx, e); err != nil {
			errs = append(errs, err)
		}
	}
	if e.InfrastructureAllowed {
		if err = u.repairEventLabAssignments(ctx, e.ID, now); err != nil {
			errs = append(errs, err)
		}
	}
	if err = u.prepareMissingAssignments(ctx, e, now); err != nil {
		errs = append(errs, err)
	}
	if u.lifecycleControls {
		if err := u.retryEmptyRevealPreparation(ctx, e.ID, now, schedule.NotDue); err != nil {
			errs = append(errs, err)
		}
	}
	readyTeams := map[uuid.UUID]struct{}{}
	allReady := false
	awaiting := e.InfrastructureAllowed && u.awaitingReservation(ctx, eventID)
	if e.InfrastructureAllowed {
		if u.laboratoriesUsable(ctx) {
			if err = u.retryFailedStandLabs(ctx, e, now, schedule.NotDue); err != nil {
				errs = append(errs, err)
			}
			if readyTeams, err = u.deployAndObserveStandLabs(ctx, e, config.TaskRevealMode, now, schedule.NotDue, awaiting); err != nil {
				errs = append(errs, err)
			}
			// After the observation (it marks the failures), before the stand is assessed.
			if err = u.autoRecreateFailedLabs(ctx, e, now); err != nil {
				errs = append(errs, err)
			}
		}
		if allReady, err = u.assessStands(ctx, e, now, schedule.NotDue, awaiting); err != nil {
			errs = append(errs, err)
		}
	}
	open, openNow := eventStandModel.InfrastructureOpen(e.Lifecycle.HasStarted(now), rollout.OpenedAt, allReady)
	if openNow {
		if err = u.stands.OpenRollout(ctx, eventID, now); err != nil {
			return model.ErrPlatform.WithError(err).WithMessage("Failed to open infrastructure challenges").Err()
		}
	}
	if u.lifecycleControls {
		if err = eventLabRevealRepo.New(u.repo).OpenReady(ctx, eventID, now); err != nil {
			return err
		}
		if err = u.openTimedOutReveals(ctx, e, now); err != nil {
			errs = append(errs, err)
		}
	}
	published, err := u.teamChallenges.PublishAvailable(ctx, eventID, open && e.InfrastructureAllowed)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to publish available team challenges").Err()
	}
	for _, teamID := range published {
		readyTeams[teamID] = struct{}{}
	}
	if u.lifecycleControls {
		if err = u.raisePendingRevealAlarms(ctx, e, now); err != nil {
			errs = append(errs, err)
		}
	}
	if u.supportsLabAccessPolicy() {
		for teamID := range readyTeams {
			if err = u.RequestLabAccessSync(ctx, teamID); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// Old unopened empty cohorts may predate the first eligible regular team. Only
// those exact current tuples retry; already prepared pins/bindings stay intact.
func (u *EventUseCase) retryEmptyRevealPreparation(ctx context.Context, eventID uuid.UUID, now time.Time, notDue []uuid.UUID) error {
	txCtx, q, unit, err := u.uow.UnitOfWork(ctx)
	if err != nil {
		return err
	}
	defer unit.Restore()
	if _, err := q.LockEventForLabSourceChange(txCtx, eventID); err != nil {
		return err
	}
	repo := eventLabRevealRepo.New(q)
	sets, err := repo.RetryableEmpty(txCtx, eventID)
	if err != nil {
		return err
	}
	for _, setID := range sets {
		deferred := false
		for _, id := range notDue {
			deferred = deferred || id == setID
		}
		if deferred {
			continue
		}
		if _, err := repo.Freeze(txCtx, eventID, setID, now); err != nil {
			return err
		}
	}
	return unit.Save()
}

func (u *EventUseCase) standRollout(ctx context.Context, eventID uuid.UUID) (eventStandRepo.Rollout, error) {
	rollout, err := u.stands.GetRollout(ctx, eventID)
	if err != nil && !repositoryTools.IsObjectNotFoundError(err) {
		return eventStandRepo.Rollout{}, model.ErrPlatform.WithError(err).WithMessage("Failed to get stand rollout").Err()
	}
	return rollout, nil
}

// laboratoriesConfigured is false only when the capability says no agent exists at all; periodic
// jobs then do nothing instead of failing every tick.
func (u *EventUseCase) laboratoriesConfigured() bool {
	if reporter, ok := u.infrastructureCapability.(interface{ LaboratoriesConfigured() bool }); ok {
		return reporter.LaboratoriesConfigured()
	}
	return true
}

func (u *EventUseCase) laboratoriesUsable(ctx context.Context) bool {
	if u.infra == nil {
		return false
	}
	return u.infrastructureCapability == nil || u.infrastructureCapability.RequireLaboratories(ctx) == nil
}

// ensureModeratorsTeam creates the hidden moderators team once. On an
// infrastructure event (syncAccess) its ACL is requested immediately so the
// managers' VPN clients follow the first sync; otherwise it has no VPN/Labs.
func (u *EventUseCase) ensureModeratorsTeam(ctx context.Context, eventID uuid.UUID, now time.Time, syncAccess bool) error {
	// Keep existing-team reads free of roster locks and transaction creation.
	if _, err := u.stands.GetModeratorsTeam(ctx, eventID); err == nil {
		return nil
	} else if !repositoryTools.IsObjectNotFoundError(err) {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get moderators team").Err()
	}
	if u.uow == nil {
		return model.ErrPlatform.WithMessage("Event transaction is not configured").Err()
	}
	txCtx, repo, unit, err := u.uow.UnitOfWork(ctx)
	if err != nil {
		return err
	}
	defer unit.Restore()
	if err = u.ensureModeratorsTeamInTransaction(txCtx, repo, eventID, now, syncAccess); err != nil {
		return err
	}
	if err = unit.Save(); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to save moderators team").Err()
	}
	return nil
}

// Caller transactions pass their own repository here: no nested transaction
// and no global-pool reads while the caller owns its connection/locks. A caller
// that may create the missing team invokes this before team/Lab/question locks,
// preserving event guard -> team admission -> canonical Lab ordering.
func (u *EventUseCase) ensureModeratorsTeamInTransaction(ctx context.Context, repo IRepository, eventID uuid.UUID, now time.Time, syncAccess bool) error {
	stands := eventStandRepo.New(repo)
	if _, err := stands.GetModeratorsTeam(ctx, eventID); err == nil {
		return nil
	} else if !repositoryTools.IsObjectNotFoundError(err) {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get moderators team").Err()
	}
	// Creation shares the regular roster guard, conflicting with the source
	// change's NO KEY UPDATE guard before a new team can enter its lock snapshot.
	if err := lockTeamRoster(ctx, repo, eventID); err != nil {
		return err
	}
	// Another creator may have committed while this transaction waited.
	if _, err := stands.GetModeratorsTeam(ctx, eventID); err == nil {
		return nil
	} else if !repositoryTools.IsObjectNotFoundError(err) {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get moderators team").Err()
	}
	if err := stands.EnsureModeratorsTeam(ctx, eventID, uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV4()).String(), now); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to create moderators team").Err()
	}
	team, err := stands.GetModeratorsTeam(ctx, eventID)
	if err != nil {
		if repositoryTools.IsObjectNotFoundError(err) {
			return nil
		}
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get moderators team").Err()
	}
	if syncAccess {
		return u.requestLabAccessSyncInTransaction(ctx, repo, team.ID, now)
	}
	return nil
}

func (u *EventUseCase) prepareMissingAssignments(ctx context.Context, e eventModel.Event, now time.Time) error {
	assignments, err := u.stands.ListMissingAssignments(ctx, e.ID, e.InfrastructureAllowed)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to list missing team assignments").Err()
	}
	notDue := map[uuid.UUID]bool{}
	if u.lifecycleControls {
		for _, id := range u.standSchedule(ctx, e, now).NotDue {
			notDue[id] = true
		}
	}
	var errs []error
	for _, assignment := range assignments {
		if notDue[assignment.EventExerciseID] {
			continue
		}
		if err = u.prepareTeamAssignment(ctx, e, assignment, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// prepareTeamAssignment pins one team's variant of one active exercise and
// classifies every challenge in the same transaction: a static challenge is
// ready at once; an infrastructure one gets its pending Lab binding (only
// when the event allows infrastructure; otherwise it is never shown). The
// tasks of the exercise attach to one Lab: every binding carries the same Lab
// name, derived from the event exercise and the variant.
func (u *EventUseCase) prepareTeamAssignment(ctx context.Context, e eventModel.Event, assignment eventStandRepo.Assignment, now time.Time) error {
	txCtx, txRepo, unit, err := u.uow.UnitOfWork(ctx)
	if err != nil {
		return err
	}
	defer unit.Restore()
	if u.lifecycleControls {
		if _, err = txRepo.LockEventForLabSourceChange(txCtx, e.ID); err != nil {
			return err
		}
	}
	attachment, err := eventExerciseRepo.New(txRepo).GetByID(txCtx, e.ID, assignment.EventExerciseID)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get event exercise").Err()
	}
	if attachment.Status != eventExerciseModel.StatusActive {
		return nil
	}
	version, err := exerciseRepo.New(txRepo).GetVersion(txCtx, attachment.ExerciseVersionID)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get pinned exercise version").Err()
	}
	// Only an exercise that can get a lab has a reveal barrier: the barrier opens when every cohort team's lab is
	// ready, so one for an exercise without labs would never open.
	if u.lifecycleControls && e.InfrastructureAllowed && exerciseModel.HasInfrastructure(version.Variants) {
		if _, err = eventLabRevealRepo.New(txRepo).Freeze(txCtx, e.ID, assignment.EventExerciseID, now); err != nil {
			return err
		}
	}
	if err = eventLabRepo.New(txRepo).LockAdmission(txCtx, assignment.TeamID); err != nil {
		return err
	}
	team, err := eventStandRepo.New(txRepo).GetTeam(txCtx, e.ID, assignment.TeamID)
	if err != nil {
		if repositoryTools.IsObjectNotFoundError(err) {
			return nil
		}
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get stand team").Err()
	}
	teamChallenges := teamChallengeRepo.New(txRepo)
	flags := u.newTeamFlags(txRepo, e.ID, attachment.ID)
	variantIndex, err := pickTeamVariant(txCtx, teamChallenges, team.ID, attachment, version, flags)
	if err != nil {
		return err
	}
	variant := version.Variants[variantIndex]
	infrastructure := variant.Topology.HasLab()
	if infrastructure && e.InfrastructureAllowed {
		config, getErr := eventConfigRepo.New(txRepo).Get(txCtx, e.ID)
		if getErr != nil {
			return getErr
		}
		group, _, nameErr := labBindingModel.Names(e.ID, team.ID, attachment.ID, variantIndex)
		if nameErr != nil {
			return nameErr
		}
		if err = u.validateLabPreparation(infraModel.WithGroupReservation(txCtx, teamReservation(e.ID, team.ID)), group, config.EffectiveLabPolicy().ForTopology(variant.Topology), variant.Topology); err != nil {
			return err
		}
	}
	challenges, err := eventChallengeRepo.New(txRepo).List(txCtx, attachment.ID)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to list event challenges").Err()
	}
	tasks := make(map[uuid.UUID]exerciseModel.Task, len(variant.Tasks))
	for _, task := range variant.Tasks {
		tasks[task.ID] = task
	}
	bindings := labBindingRepo.New(txRepo)
	for _, challenge := range challenges {
		value, getErr := teamChallenges.Get(txCtx, team.ID, challenge.ID)
		if getErr != nil {
			if !repositoryTools.IsObjectNotFoundError(getErr) {
				return model.ErrPlatform.WithError(getErr).WithMessage("Failed to get team challenge").Err()
			}
			if value, err = u.newTeamChallenge(txCtx, teamChallenges, flags, e.ID, team.ID, challenge, tasks, variantIndex, now); err != nil {
				return err
			}
		}
		if value.Readiness != teamChallengeModel.ReadinessPreparing {
			continue
		}
		if !infrastructure {
			if _, err = teamChallenges.UpdateReadiness(txCtx, value.ID, teamChallengeModel.ReadinessPreparing, teamChallengeModel.ReadinessReady); err != nil {
				return model.ErrPlatform.WithError(err).WithMessage("Failed to mark static team challenge ready").Err()
			}
			continue
		}
		if !e.InfrastructureAllowed {
			continue
		}
		if _, getErr = bindings.Get(txCtx, team.ID, challenge.ID); getErr == nil {
			continue
		} else if !repositoryTools.IsObjectNotFoundError(getErr) {
			return model.ErrPlatform.WithError(getErr).WithMessage("Failed to get lab binding").Err()
		}
		group, lab, nameErr := labBindingModel.Names(e.ID, team.ID, attachment.ID, variantIndex)
		if nameErr != nil {
			return nameErr
		}
		binding, newErr := labBindingModel.New(e.ID, team.ID, challenge.ID, group, lab, now)
		if newErr != nil {
			return newErr
		}
		if _, _, err = bindings.Create(txCtx, binding); err != nil {
			return model.ErrPlatform.WithError(err).WithMessage("Failed to create lab binding").Err()
		}
	}
	if infrastructure && e.InfrastructureAllowed {
		if u.lifecycleControls {
			if err = u.requestLabAccessSyncInTransaction(txCtx, txRepo, team.ID, now); err != nil {
				return err
			}
		}
		if _, err = ensureEventTeamLabWithPreparation(txCtx, txRepo, e.ID, team.ID, attachment.ID, now, u.validateLabPreparation); err != nil {
			return err
		}
	}
	if err = unit.Save(); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to prepare team challenges").Err()
	}
	return nil
}

// newTeamChallenge makes the durable, team-specific copy of one task: the
// snapshot and the resolved flag are pinned once and never recomputed. A task
// with candidates takes a value its flag filter has not issued (see teamFlags).
func (u *EventUseCase) newTeamChallenge(ctx context.Context, repo *teamChallengeRepo.Repository, flags *teamFlags, eventID, teamID uuid.UUID, challenge eventChallengeModel.EventChallenge, tasks map[uuid.UUID]exerciseModel.Task, variantIndex int32, now time.Time) (teamChallengeModel.TeamChallenge, error) {
	task, found := tasks[challenge.TaskID]
	if !found {
		return teamChallengeModel.TeamChallenge{}, model.ErrPlatform.WithMessage("Pinned exercise version has no task for event challenge").Err()
	}
	snapshot, err := eventChallengeModel.SnapshotForTask(task)
	if err != nil {
		return teamChallengeModel.TeamChallenge{}, model.ErrPlatform.WithError(err).WithMessage("Failed to snapshot team challenge").Err()
	}
	expectedFlag, err := flags.issue(ctx, variantIndex, task)
	if err != nil {
		return teamChallengeModel.TeamChallenge{}, model.ErrPlatform.WithError(err).WithMessage("Failed to resolve team challenge flag").Err()
	}
	value, err := teamChallengeModel.New(eventID, teamID, challenge.ID, variantIndex, snapshot, expectedFlag, now)
	if err != nil {
		return teamChallengeModel.TeamChallenge{}, err
	}
	value.Hints = teamHints(task)
	if _, err = repo.Create(ctx, value); err != nil {
		return teamChallengeModel.TeamChallenge{}, model.ErrPlatform.WithError(err).WithMessage("Failed to materialize team challenge").Err()
	}
	return value, nil
}

// moveLegacyStandLabs retires the per-task Labs (c-<challenge>) a stand had before the tasks of an exercise
// shared one Lab: the old Labs of a team are deleted and its bindings of that exercise move, together, to one
// next-generation shared Lab, which the engine then deploys with every task's flag. A pass that fails halfway
// resumes on the next one.
func (u *EventUseCase) moveLegacyStandLabs(ctx context.Context, e eventModel.Event) error {
	legacy, err := u.labBindings.ListLegacy(ctx, e.ID)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to list per-task stand labs").Err()
	}
	if len(legacy) == 0 {
		return nil
	}
	deleter, ok := u.infra.(standLabDeleter)
	if !ok {
		return nil
	}
	type setKey struct{ team, exercise uuid.UUID }
	sets := map[setKey][]labBindingRepo.LegacyBinding{}
	var order []setKey
	for _, item := range legacy {
		key := setKey{item.Binding.EventTeamID, item.EventExerciseID}
		if _, seen := sets[key]; !seen {
			order = append(order, key)
		}
		sets[key] = append(sets[key], item)
	}
	var errs []error
	for _, key := range order {
		if err = u.moveLegacySet(ctx, deleter, sets[key]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (u *EventUseCase) moveLegacySet(ctx context.Context, deleter standLabDeleter, items []labBindingRepo.LegacyBinding) error {
	var generation int32
	for _, item := range items {
		generation = max(generation, item.Binding.Generation)
	}
	generation++
	name := labBindingModel.LabName(items[0].EventExerciseID, items[0].VariantIndex, generation)
	deleted := map[string]struct{}{}
	for _, item := range items {
		if _, done := deleted[item.Binding.LabName]; done {
			continue
		}
		deleted[item.Binding.LabName] = struct{}{}
		if err := deleter.DeleteLab(ctx, item.Binding.LabGroupName, item.Binding.LabName); err != nil {
			return model.ErrPlatform.WithError(err).WithMessage("Failed to delete per-task stand lab").Err()
		}
	}
	txCtx, txRepo, unit, err := u.uow.UnitOfWork(ctx)
	if err != nil {
		return err
	}
	defer unit.Restore()
	bindings := labBindingRepo.New(txRepo)
	for _, item := range items {
		if _, err = bindings.Recreate(txCtx, item.Binding, name, generation); err != nil {
			return model.ErrPlatform.WithError(err).WithMessage("Failed to move stand lab binding").Err()
		}
	}
	if err = bindings.ResetUnpublishedForRecreate(txCtx, items[0].Binding.EventTeamID); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to reset team challenges").Err()
	}
	if err = unit.Save(); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to move stand lab").Err()
	}
	return nil
}

// DeployedVariantResolver is the optional part of the topology resolver that gives the pinned variant a team's lab
// is built from (task keys and ids, state tasks, variables; no answer value). Without it no device gets a bootstrap.
type DeployedVariantResolver interface {
	ResolveDeployedVariant(context.Context, uuid.UUID, int32) (exerciseModel.Variant, error)
}

type topologyKey struct {
	versionID uuid.UUID
	variant   int32
}

// deployAndObserveStandLabs deploys each pending Lab once and then observes
// it until the agent reports it ready or failed. It returns the teams whose
// Labs became ready, so their access policy is re-derived.
func (u *EventUseCase) deployAndObserveStandLabs(ctx context.Context, e eventModel.Event, reveal eventConfigModel.TaskRevealMode, now time.Time, notDue []uuid.UUID, awaitingReservation bool) (map[uuid.UUID]struct{}, error) {
	ready := map[uuid.UUID]struct{}{}
	pending, err := u.labBindings.ListPending(ctx, e.ID, notDue)
	if err != nil {
		return ready, model.ErrPlatform.WithError(err).WithMessage("Failed to list pending stand labs").Err()
	}
	fair := fairDeployGroups(reveal)
	if fair {
		pending = deployGroupOrder(pending)
	}
	statuses := u.fetchLabStatuses(ctx, pending, now)
	topologies := map[topologyKey]exerciseModel.Topology{}
	pulls := map[topologyKey]standImages{}
	budget := u.standDeployBudget
	var errs []error
	// A port that deploys many labs in one go gets the labs this pass decided on after the loop: the loop itself only
	// decides (phase A) and observes, so the observation never waits behind the deploy calls.
	var batch *standBatch
	if _, ok := u.infra.(labBatchDeployer); ok {
		batch = &standBatch{}
	}
	for _, lab := range pending {
		binding := lab.Binding
		if binding.DeployedAt == nil {
			// An event with lab tasks deploys nothing before its reservation exists.
			if awaitingReservation || budget == 0 {
				continue
			}
			budget--
			began := time.Now()
			held, deployErr := u.deployStandLab(ctx, e, lab, fair, topologies, pulls, now, batch)
			if batch != nil {
				batch.prepare += time.Since(began)
			}
			if held {
				// waiting for transient image trouble deploys nothing: the slot goes to the next Lab
				budget++
			}
			if deployErr != nil {
				errs = append(errs, deployErr)
			}
			continue
		}
		observed, known := statuses[binding.ID]
		if !known {
			continue // the stream has not reported it and its safety-net poll is not due
		}
		status, statusErr := observed.status, observed.err
		if statusErr != nil {
			// A transient agent error is retried next pass; a Lab that stays
			// unreadable past the deploy timeout fails like a stuck one.
			if now.Sub(*binding.DeployedAt) < eventStandModel.DeployTimeout {
				continue
			}
			if _, err = u.failStandLab(ctx, binding, eventStandModel.Reason("Laboratory status unavailable: "+statusErr.Error()), now); err != nil {
				errs = append(errs, model.ErrPlatform.WithError(err).WithMessage("Failed to fail stand lab").Err())
			}
			continue
		}
		managed := u.lifecycleControls && !u.runtimeUnconfirmed(ctx, binding.LabGroupName)
		if u.lifecycleControls && status.Ready {
			// Only the runtime certificate depends on the agent; the team's network access is current before any Lab is ready.
			if managed {
				certified, certificateErr := u.observeInitialManagedLab(ctx, binding, status, now)
				if certificateErr != nil {
					errs = append(errs, certificateErr)
					continue
				}
				if !certified {
					continue
				}
			}
			network, networkErr := u.labAccessSyncs.NetworkCurrent(ctx, binding.EventTeamID, now)
			if networkErr != nil {
				if !repositoryTools.IsObjectNotFoundError(networkErr) {
					errs = append(errs, networkErr)
				}
				continue
			}
			if !network {
				continue
			}
		}
		switch outcome, reason := eventStandModel.Classify(status, *binding.DeployedAt, now); outcome {
		case eventStandModel.OutcomeReady:
			if binding.LabID.Valid {
				canonical, identityErr := u.labs.Get(ctx, binding.LabID.UUID)
				if identityErr != nil {
					errs = append(errs, identityErr)
					continue
				}
				if canonical.ClosedAt != nil || canonical.DesiredState != "Running" {
					continue
				}
				if canonical.AgentUID == "" {
					if status.LabUID == "" || status.LabGeneration <= 0 {
						continue
					}
					adopted, identityErr := u.labs.RecordInitialIdentity(ctx, canonical.ID, canonical.Ref, status.LabUID, status.LabGeneration, now)
					if identityErr != nil {
						errs = append(errs, identityErr)
						continue
					}
					if !adopted {
						continue
					}
				} else if canonical.AgentUID != status.LabUID || status.LabGeneration < canonical.AgentGeneration {
					continue
				}
				if canonical.Revision == 1 && !managed {
					if _, readyErr := u.labs.RecordInitialReadiness(ctx, canonical.ID, canonical.Ref, status.LabUID, status.LabGeneration, status.Ready, now); readyErr != nil {
						errs = append(errs, readyErr)
						continue
					}
				}
			}
			changed, markErr := u.labBindings.MarkReady(ctx, binding)
			if markErr != nil {
				errs = append(errs, model.ErrPlatform.WithError(markErr).WithMessage("Failed to mark stand lab ready").Err())
			} else if changed {
				ready[binding.EventTeamID] = struct{}{}
				u.forgetAutoRecreate(ctx, binding.EventTeamID, lab.EventExerciseID)
			}
		case eventStandModel.OutcomeFailed:
			if _, err = u.failStandLab(ctx, binding, reason, now); err != nil {
				errs = append(errs, model.ErrPlatform.WithError(err).WithMessage("Failed to fail stand lab").Err())
			}
		}
	}
	if batch != nil && len(batch.ready) > 0 {
		errs = append(errs, u.deployStandBatch(ctx, e, batch, ready, now)...)
	}
	return ready, errors.Join(errs...)
}

// labBatchDeployer is the optional capability of the infrastructure port that creates many labs in a few calls instead
// of a few calls per lab. It answers one error (nil: created) per lab, in the order it was given; without it each lab
// is deployed with DeployLab.
type labBatchDeployer interface {
	DeployLabs(ctx context.Context, labs []infraModel.LabDeploy) []error
}

// standBatch collects the labs of one pass that are ready to be sent.
type standBatch struct {
	ready   []readyStandLab
	prepare time.Duration // phase A: what the pass spent deciding on the labs (topology, images, quota, checks)
}

// readyStandLab is a lab that passed everything the stand pass decides and waits for the send.
type readyStandLab struct {
	lab       labBindingRepo.PendingLab
	canonical eventLabModel.Lab
	deploy    infraModel.LabDeploy
}

// deployStandBatch sends the labs phase A collected (phase B). Each lab then goes the way a single DeployLab went: its
// error is read by handleDeployError (a wait, a stale-lab replacement or a failure), its success is recorded.
func (u *EventUseCase) deployStandBatch(ctx context.Context, e eventModel.Event, batch *standBatch, ready map[uuid.UUID]struct{}, now time.Time) []error {
	deployer := u.infra.(labBatchDeployer)
	items := make([]infraModel.LabDeploy, len(batch.ready))
	for i, r := range batch.ready {
		items[i] = r.deploy
	}
	sent := time.Now()
	results := deployer.DeployLabs(u.withPlacementNeed(ctx, e.ID), items)
	sendDuration := time.Since(sent)
	if len(results) != len(items) {
		wrong := fmt.Errorf("batch deploy answered %d results for %d labs", len(results), len(items))
		results = make([]error, len(items))
		for i := range results {
			results[i] = wrong
		}
	}
	var errs []error
	marked := time.Now()
	deployed, failed := 0, 0
	for i, r := range batch.ready {
		if err := results[i]; err != nil {
			failed++
			err = exerciseModel.InVariantIfScoped(err, int(r.lab.VariantIndex)+1)
			_, wait, handled := u.handleDeployError(ctx, r.lab, r.canonical, err, now)
			if wait != "" {
				u.recordStandLabWait(ctx, r.lab.Binding, wait, now)
			}
			if handled != nil {
				errs = append(errs, handled)
			}
			continue
		}
		deployed++
		if _, err := u.labBindings.MarkDeployed(ctx, r.lab.Binding, now); err != nil {
			errs = append(errs, model.ErrPlatform.WithError(err).WithMessage("Failed to record stand lab deploy").Err())
		}
	}
	log.Info().Str("event_id", e.ID.String()).Int("prepared", len(items)).Int("deployed", deployed).Int("failed", failed).
		Dur("prepare", batch.prepare).Dur("send", sendDuration).Dur("record", time.Since(marked)).
		Msg("Stand deploy pass")
	return errs
}

// retryFailedStandLabs puts the failed Labs the agent never accepted back to pending once their backoff is over
// (eventStandModel.RetryBackoff), so a Lab whose deploy failed for a reason that passed comes up without a hand.
// The stand keeps its failed status (and the organizers keep the one alarm) while the retries run; the deploy
// of the pending Lab follows in the same pass.
func (u *EventUseCase) retryFailedStandLabs(ctx context.Context, e eventModel.Event, now time.Time, notDue []uuid.UUID) error {
	failed, err := u.labBindings.ListRetryableFailed(ctx, e.ID, notDue)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to list failed stand labs").Err()
	}
	var errs []error
	for _, item := range failed {
		binding := item.Binding
		if binding.FailedAt != nil && now.Sub(*binding.FailedAt) < eventStandModel.RetryBackoff(binding.RetryAttempts) {
			continue
		}
		changed, retryErr := u.labBindings.RetryFailed(ctx, binding)
		if retryErr != nil {
			errs = append(errs, model.ErrPlatform.WithError(retryErr).WithMessage("Failed to retry stand lab").Err())
			continue
		}
		if changed {
			log.Info().Str("event_id", e.ID.String()).Str("lab_group", binding.LabGroupName).Str("lab", binding.LabName).
				Int32("attempt", binding.RetryAttempts+1).Str("last_failure", binding.FailureReason).Msg("Retrying a failed stand lab")
		}
	}
	return errors.Join(errs...)
}

// labStatusConcurrency bounds the agent status calls of one pass. Asking for the status of every deployed Lab one
// after another took ~10 Labs a minute on a busy agent (lt1029); the answers are independent, so they are read
// in parallel and applied in order.
const labStatusConcurrency = 16

type observedLabStatus struct {
	status exerciseModel.LabDeployStatus
	err    error
}

// streamLabStatuses is the optional capability of the agent port that serves the status of a lab from what the
// monitoring stream reported, with no call to the agent.
type streamLabStatuses interface {
	StreamLabStatus(group, lab string) (exerciseModel.LabDeployStatus, bool)
	// StreamsAllLive is true when this replica holds a live stream of every agent. The stream is led by one replica
	// (advisory lock) while the stand pass runs on any replica: without a live stream here, nothing is known from it.
	StreamsAllLive() bool
}

// labStatusSafetyPoll is how often the agent is asked for the status of a pending Lab the stream does not report (no stream
// yet, the stream is down, or this replica does not hold it): readiness normally comes from the stream.
const labStatusSafetyPoll = time.Minute

// labPollTimes remembers when the agent was last asked about each pending Lab.
type labPollTimes struct {
	mu   sync.Mutex
	last map[uuid.UUID]time.Time
}

// due reports whether the Lab may be polled at now and, when it may, records the poll. A Lab never polled counts from since.
func (p *labPollTimes) due(id uuid.UUID, since, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil {
		p.last = map[uuid.UUID]time.Time{}
	}
	last, ok := p.last[id]
	if !ok {
		last = since
	}
	if now.Sub(last) < labStatusSafetyPoll {
		return false
	}
	p.last[id] = now
	return true
}

// keep forgets the Labs that are no longer pending.
func (p *labPollTimes) keep(ids map[uuid.UUID]struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id := range p.last {
		if _, ok := ids[id]; !ok {
			delete(p.last, id)
		}
	}
}

// fetchLabStatuses reads the status of every pending Lab that was already deployed, keyed by binding id. The monitoring
// stream is the source when the agent port has it; the agent is asked (in parallel with a bound) only for a Lab the stream
// does not report, and then at most once per labStatusSafetyPoll. A port without the stream is asked on every pass. A Lab
// that is not deployed yet, or whose answer is not due, has no entry.
func (u *EventUseCase) fetchLabStatuses(ctx context.Context, pending []labBindingRepo.PendingLab, now time.Time) map[uuid.UUID]observedLabStatus {
	streams, _ := u.infra.(streamLabStatuses)
	if u.labPolls == nil {
		u.labPolls = &labPollTimes{}
	}
	out := map[uuid.UUID]observedLabStatus{}
	var observe []labBindingRepo.PendingLab
	deployed := map[uuid.UUID]struct{}{}
	for _, lab := range pending {
		if lab.Binding.DeployedAt == nil {
			continue
		}
		deployed[lab.Binding.ID] = struct{}{}
		if streams != nil {
			if status, ok := streams.StreamLabStatus(lab.Binding.LabGroupName, lab.Binding.LabName); ok {
				out[lab.Binding.ID] = observedLabStatus{status: status}
				continue
			}
			// The slow safety net only where this replica has the streams; elsewhere every pass asks, as it always did.
			if streams.StreamsAllLive() && !u.labPolls.due(lab.Binding.ID, *lab.Binding.DeployedAt, now) {
				continue
			}
		}
		observe = append(observe, lab)
	}
	u.labPolls.keep(deployed)
	if len(observe) == 0 {
		return out
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, labStatusConcurrency)
	for _, lab := range observe {
		slots <- struct{}{}
		wg.Add(1)
		go func(binding labBindingModel.Binding) {
			defer wg.Done()
			defer func() { <-slots }()
			status, err := u.infra.LabStatus(ctx, binding.LabGroupName, binding.LabName)
			mu.Lock()
			out[binding.ID] = observedLabStatus{status: status, err: err}
			mu.Unlock()
		}(lab.Binding)
	}
	wg.Wait()
	return out
}

// failStandLab fails the pending Lab of a team's stand and tells the error journal about a failed lab deploy. The
// journal hears about it once per failure (only when this call changed the binding).
func (u *EventUseCase) failStandLab(ctx context.Context, binding labBindingModel.Binding, reason string, now time.Time) (bool, error) {
	changed, err := u.labBindings.MarkFailed(ctx, binding, reason, now)
	if err == nil && changed && binding.RetryAttempts > 0 {
		// A retry of an earlier failure failed again: the organizers were told at the first one.
		log.Warn().Str("lab_group", binding.LabGroupName).Str("lab", binding.LabName).Int32("attempt", binding.RetryAttempts).Str("reason", reason).Msg("Stand lab failed again after a retry")
	} else if err == nil && changed {
		errorJournal.Report(errorJournal.Event{
			Kind: errorJournal.KindLabDeploy, Source: "stands", Message: reason,
			Details: map[string]string{
				"event_id": binding.EventID.String(), "lab_group": binding.LabGroupName, "lab": binding.LabName,
			},
		})
	}
	return changed, err
}

// deployStandLab deploys one pending Lab. held is true when the Lab waits for transient image trouble
// (nothing was tried), so the caller does not count it against the pass's deploy budget. A Lab that waits for
// anything records what it waits for on its binding (see eventStandModel.Wait*), so the wait is visible and a
// long one reaches the organizers; a deploy error that is no verdict about the Lab (the agent does not answer,
// a stale Lab of the same name is being replaced) keeps the Lab pending instead of failing it.
func (u *EventUseCase) deployStandLab(ctx context.Context, e eventModel.Event, lab labBindingRepo.PendingLab, fair bool, topologies map[topologyKey]exerciseModel.Topology, pulls map[topologyKey]standImages, now time.Time, batch *standBatch) (held bool, err error) {
	held, wait, err := u.tryDeployStandLab(ctx, e, lab, fair, topologies, pulls, now, batch)
	if wait != "" {
		u.recordStandLabWait(ctx, lab.Binding, wait, now)
	}
	return held, err
}

// recordStandLabWait stores the wait reason of a pending Lab when it changed. A failed write is only logged: the
// reason is information, the deploy retries on the next pass anyway.
func (u *EventUseCase) recordStandLabWait(ctx context.Context, binding labBindingModel.Binding, wait string, now time.Time) {
	reason, detail := splitWaitDetail(wait)
	u.recordWaitDetail(ctx, binding, detail, now)
	if binding.WaitReason == reason {
		return
	}
	if _, err := u.labBindings.MarkWaiting(ctx, binding, reason, now); err != nil {
		log.Warn().Err(err).Str("lab_group", binding.LabGroupName).Str("lab", binding.LabName).Str("wait", reason).Msg("Failed to record why a stand lab waits")
		return
	}
	log.Info().Str("lab_group", binding.LabGroupName).Str("lab", binding.LabName).Str("wait", reason).Msg("Stand lab waits")
}

func (u *EventUseCase) tryDeployStandLab(ctx context.Context, e eventModel.Event, lab labBindingRepo.PendingLab, fair bool, topologies map[topologyKey]exerciseModel.Topology, pulls map[topologyKey]standImages, now time.Time, batch *standBatch) (held bool, wait string, err error) {
	if u.topologies == nil {
		return false, "", model.ErrPlatform.WithMessage("Laboratory deployment is not configured").Err()
	}
	key := topologyKey{versionID: lab.ExerciseVersionID, variant: lab.VariantIndex}
	topology, cached := topologies[key]
	if !cached {
		resolved, err := u.topologies.ResolveDeployedTopology(ctx, lab.ExerciseVersionID, lab.VariantIndex)
		if err != nil {
			if _, markErr := u.failStandLab(ctx, lab.Binding, eventStandModel.Reason("Topology unavailable: "+err.Error()), now); markErr != nil {
				return false, "", model.ErrPlatform.WithError(markErr).WithMessage("Failed to fail stand lab").Err()
			}
			return false, "", nil
		}
		topology, topologies[key] = resolved, resolved
	}
	// Every image must be pullable before anything is reserved or created; the Lab gets exactly the credentials
	// its images need. The variant's images are checked once per pass, whatever number of teams deploy it.
	pulled, cachedPull := pulls[key]
	if !cachedPull {
		pulled.DeployImages, pulled.err = u.prepareEventLabImages(ctx, e.ID, topology)
		pulls[key] = pulled
	}
	waitKey := lab.Binding.ID.String() + "/" + lab.Binding.LabName
	if pulled.err != nil {
		if !errors.Is(pulled.err, imageRegistryModel.ErrImagesUnavailable.Err()) || len(pulled.Unavailable) == 0 {
			// The registry settings or secrets cannot be read: the Lab stays pending for the next pass.
			return false, eventStandModel.WaitImagesUnavailable, pulled.err
		}
		image, transient := blockingImage(pulled.Unavailable)
		// Registry trouble that may clear by itself keeps the Lab pending until the deploy timeout,
		// counted from the first pass that tried to deploy it.
		if transient && now.Sub(u.imageWaits.since(waitKey, now)) < eventStandModel.DeployTimeout {
			return true, eventStandModel.WaitImagesUnavailable, nil
		}
		u.imageWaits.done(waitKey)
		if _, markErr := u.failStandLab(ctx, lab.Binding, eventStandModel.ImageUnavailableReason(image), now); markErr != nil {
			return false, "", model.ErrPlatform.WithError(markErr).WithMessage("Failed to fail stand lab").Err()
		}
		return false, "", nil
	}
	u.imageWaits.done(waitKey)
	topology, checks, err := u.withTeamBootstraps(ctx, lab, pulled.Topology)
	if err != nil {
		if _, markErr := u.failStandLab(
			ctx,
			lab.Binding,
			eventStandModel.Reason("Bootstrap resolution failed: "+err.Error()),
			now,
		); markErr != nil {
			return false, "", model.ErrPlatform.WithError(markErr).
				WithMessage("Failed to fail stand lab").
				Err()
		}
		return false, "", nil
	}
	if u.lifecycleControls {
		if err = u.reserveRevealSet(ctx, e.ID, lab.EventExerciseID, now); err != nil {
			if wait, detail, waiting := revealWait(err); waiting {
				return false, withWaitDetail(wait, detail), nil
			}
			return false, "", err
		}
	}
	if u.allocationAccounting {
		if !lab.Binding.LabID.Valid {
			return false, eventStandModel.WaitLabNotPrepared, nil
		}
		demand := u.resourcePolicy().Total(topology).Amount
		storage, known := u.snapshotQuotaFor(topology)
		if !known {
			return false, eventStandModel.WaitPersistenceUnavailable, nil
		}
		if admitErr := u.AdmitEventLabStart(ctx, e.ID, lab.Binding.EventTeamID, lab.Binding.LabID.UUID, eventLabModel.Compute{CPUMillicores: demand.CPUMillicores, MemoryBytes: demand.MemoryBytes}, storage); admitErr != nil {
			if wait, detail, waiting := revealWait(admitErr); waiting {
				return false, withWaitDetail(wait, detail), nil
			}
			return false, "", admitErr
		}
	}
	if u.lifecycleControls && !u.groupAllowsDeployment(ctx, lab.Binding.EventTeamID, now) {
		return false, eventStandModel.WaitGroupNotAllowed, nil
	}
	meta := standLabMeta(e, lab, fair)
	meta.PullCredentials = pulled.Credentials
	meta.Checks = checks
	var canonical eventLabModel.Lab
	if u.allocationAccounting || u.lifecycleControls {
		canonical, err = u.labs.Get(ctx, lab.Binding.LabID.UUID)
		if err != nil {
			return false, "", err
		}
		if canonical.Ref.Group != lab.Binding.LabGroupName || canonical.Ref.Lab != lab.Binding.LabName || canonical.DesiredState != "Running" || canonical.ClosedAt != nil || canonical.Revision != 1 || canonical.OperationID == uuid.Nil || !canonical.Allocation.ConfiguredRequestsKnown || canonical.Allocation.RuntimeState != "Admitted" {
			return false, eventStandModel.WaitLabNotAdmitted, nil
		}
		// An agent that reported no confirmed runtime cannot certify a lifecycle intent (the operator would wait for runtime
		// reports that never come): such a Lab is created without one and certified by its plain readiness.
		if !u.runtimeUnconfirmed(ctx, lab.Binding.LabGroupName) {
			meta.InitialLifecycle = &infraModel.LabInitialLifecycle{OperationID: canonical.OperationID, Revision: canonical.Revision}
			meta.BeforeCreate = func(ctx context.Context, dispatch infraModel.LabCreateDispatch) error {
				return u.recordInitialCreateDispatch(ctx, canonical, dispatch)
			}
		}
	}
	if batch != nil {
		// Collected: the pass sends every lab it decided on in a few calls once the loop is done.
		batch.ready = append(batch.ready, readyStandLab{
			lab: lab, canonical: canonical,
			deploy: infraModel.LabDeploy{Group: lab.Binding.LabGroupName, Lab: lab.Binding.LabName, Meta: meta, Topology: topology},
		})
		return false, "", nil
	}
	// The team's group is placed and sized by what the whole event puts on it (largest device, team size, internet labs).
	if err := u.infra.DeployLab(u.withPlacementNeed(ctx, e.ID), lab.Binding.LabGroupName, lab.Binding.LabName, meta, topology); err != nil {
		err = exerciseModel.InVariantIfScoped(err, int(lab.VariantIndex)+1)
		return u.handleDeployError(ctx, lab, canonical, err, now)
	}
	if _, err := u.labBindings.MarkDeployed(ctx, lab.Binding, now); err != nil {
		return false, "", model.ErrPlatform.WithError(err).WithMessage("Failed to record stand lab deploy").Err()
	}
	return false, "", nil
}

// handleDeployError reads a failed deploy call. Only some errors say something about the Lab itself.
//   - The previous group or Lab of this name is still being deleted, or the team's part is not on its agent yet or
//     has no room now: the Lab waits.
//   - A Lab of the same name with another spec exists: it is a leftover (this stand has not adopted any Lab of
//     that name), it is deleted and the deploy repeats on the next pass.
//   - The agent does not answer: the Lab waits until the deploy timeout, counted from the first such answer.
//   - Anything else fails the Lab; the engine retries it after a backoff (retryFailedStandLabs).
func (u *EventUseCase) handleDeployError(ctx context.Context, lab labBindingRepo.PendingLab, canonical eventLabModel.Lab, err error, now time.Time) (held bool, wait string, handled error) {
	group, name := lab.Binding.LabGroupName, lab.Binding.LabName
	if terminating, ok := infraModel.AsTerminating(err); ok {
		log.Info().Err(terminating).Str("lab_group", group).Str("lab", name).Msg("Stand lab deploy waits for deletion to finish")
		return false, eventStandModel.WaitLabDeletion, nil
	}
	if errors.Is(err, infraModel.ErrNoClusterReservation) || errors.Is(err, infraModel.ErrReservationFull) || errors.Is(err, infraModel.ErrReservationEnded) {
		log.Info().Err(err).Str("lab_group", group).Str("lab", name).Msg("Stand lab deploy waits for its cluster reservation")
		return false, eventStandModel.WaitClusterReservation, nil
	}
	if staleLabSpec(err) {
		replaced, replaceErr := u.replaceStaleLab(ctx, lab, canonical)
		if replaceErr != nil {
			return false, "", model.ErrPlatform.WithError(replaceErr).WithMessage("Failed to replace a stale stand lab").Err()
		}
		if replaced {
			return false, eventStandModel.WaitReplacingStaleLab, nil
		}
	}
	if errors.Is(err, infraModel.ErrDevicePersistenceUnavailable.Err()) {
		// State persistence of the agent may come back (a registry still starting): a wait with a retry, reported to the
		// organizers by the wait alarm. A failure only when it did not return within the deploy window.
		if lab.Binding.WaitReason != eventStandModel.WaitPersistenceUnavailable || lab.Binding.WaitSince == nil || now.Sub(*lab.Binding.WaitSince) < eventStandModel.DeployTimeout {
			log.Warn().Err(err).Str("lab_group", group).Str("lab", name).Msg("Stand lab deploy waits for state persistence")
			return false, eventStandModel.WaitPersistenceUnavailable, nil
		}
	}
	if transientAgentError(err) {
		if lab.Binding.WaitReason == eventStandModel.WaitAgentUnavailable && lab.Binding.WaitSince != nil && now.Sub(*lab.Binding.WaitSince) >= eventStandModel.DeployTimeout {
			// The agent did not answer for the whole deploy window: now it is a failure the organizers hear about.
		} else {
			log.Warn().Err(err).Str("lab_group", group).Str("lab", name).Msg("Stand lab deploy waits for the laboratory agent")
			return false, eventStandModel.WaitAgentUnavailable, nil
		}
	}
	if _, markErr := u.failStandLab(ctx, lab.Binding, eventStandModel.Reason("Deploy failed: "+err.Error()), now); markErr != nil {
		return false, "", model.ErrPlatform.WithError(markErr).WithMessage("Failed to fail stand lab").Err()
	}
	return false, "", nil
}

// staleLabSpecText is the agent's answer to a create of a Lab that exists with another spec.
const staleLabSpecText = "already exists with a different spec"

func staleLabSpec(err error) bool { return strings.Contains(err.Error(), staleLabSpecText) }

// transientAgentError tells an agent that could not be asked from one that answered no: a dropped or timed out
// call, an agent that is not there, a namespace that is not ready yet.
func transientAgentError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	if st, ok := grpcstatus.FromError(err); ok {
		switch st.Code() {
		case grpccodes.Unavailable, grpccodes.DeadlineExceeded, grpccodes.Canceled, grpccodes.ResourceExhausted, grpccodes.Aborted:
			return true
		}
	}
	return strings.Contains(err.Error(), "namespace not provisioned within")
}

// replaceStaleLab deletes the Lab of this name that stands in the way of the deploy. It does so only when this
// stand has never adopted a Lab of that name (the canonical Lab has no agent identity), so a Lab a team already
// runs is never touched. It reports whether the delete was sent.
func (u *EventUseCase) replaceStaleLab(ctx context.Context, lab labBindingRepo.PendingLab, canonical eventLabModel.Lab) (bool, error) {
	deleter, ok := u.infra.(standLabDeleter)
	if !ok {
		return false, nil
	}
	if lab.Binding.LabID.Valid {
		if canonical.ID == uuid.Nil {
			var err error
			if canonical, err = u.labs.Get(ctx, lab.Binding.LabID.UUID); err != nil {
				return false, err
			}
		}
		if canonical.AgentUID != "" || canonical.AgentGeneration != 0 {
			return false, nil
		}
	}
	if err := deleter.DeleteLab(ctx, lab.Binding.LabGroupName, lab.Binding.LabName); err != nil {
		return false, err
	}
	log.Warn().Str("lab_group", lab.Binding.LabGroupName).Str("lab", lab.Binding.LabName).Msg("Deleted a stale lab of the same name; the deploy repeats")
	return true, nil
}

// fairDeployGroups: the fair reveal («all ready») reveals a task when its lab is
// ready for every eligible team, so the same task of all teams forms one deploy
// group. «As ready» shows each lab to its team as soon as it is ready: every lab
// is its own deploy group.
func fairDeployGroups(reveal eventConfigModel.TaskRevealMode) bool {
	return reveal != eventConfigModel.RevealAsReady
}

// lateTeamWave is how much later than the oldest pending Lab a team's first Lab must have been prepared for the
// team to count as having become ready after the first wave.
const lateTeamWave = time.Minute

// deployGroupOrder hands the scheduler the members of a deploy group together: the labs still to deploy come
// first, grouped by event exercise (all teams' lab of the exercise back to back, the exercises in the order they
// first appear), then the labs to observe. A team that became ready after the first wave (its first Lab was
// prepared lateTeamWave after the oldest pending one) forms its own wave and goes before the rest: it never
// waits behind the first wave's remaining Labs. Only the order of submission changes; which group the scheduler
// runs first stays its decision.
func deployGroupOrder(pending []labBindingRepo.PendingLab) []labBindingRepo.PendingLab {
	var oldest time.Time
	firstOfTeam := map[uuid.UUID]time.Time{}
	for _, lab := range pending {
		at := lab.Binding.CreatedAt
		if oldest.IsZero() || at.Before(oldest) {
			oldest = at
		}
		if first, seen := firstOfTeam[lab.Binding.EventTeamID]; !seen || at.Before(first) {
			firstOfTeam[lab.Binding.EventTeamID] = at
		}
	}
	late := func(lab labBindingRepo.PendingLab) bool {
		return firstOfTeam[lab.Binding.EventTeamID].Sub(oldest) >= lateTeamWave
	}
	var waves [2][]labBindingRepo.PendingLab // 0: teams that became ready late, 1: the first wave
	var observed []labBindingRepo.PendingLab
	for _, lab := range pending {
		switch {
		case lab.Binding.DeployedAt != nil:
			observed = append(observed, lab)
		case late(lab):
			waves[0] = append(waves[0], lab)
		default:
			waves[1] = append(waves[1], lab)
		}
	}
	out := make([]labBindingRepo.PendingLab, 0, len(pending))
	for _, wave := range waves {
		byExercise := map[uuid.UUID][]labBindingRepo.PendingLab{}
		var exercises []uuid.UUID
		for _, lab := range wave {
			if _, seen := byExercise[lab.EventExerciseID]; !seen {
				exercises = append(exercises, lab.EventExerciseID)
			}
			byExercise[lab.EventExerciseID] = append(byExercise[lab.EventExerciseID], lab)
		}
		for _, id := range exercises {
			out = append(out, byExercise[id]...)
		}
	}
	return append(out, observed...)
}

// standLabMeta tells the infrastructure what a team's Lab is: labels to select it by event, team
// and exercise (the Lab is shared by the tasks of the exercise), and, with the fair reveal, the exercise
// as its deploy group, so the scheduler dispatches the same exercise of every team together. With «as
// ready» the Labs are independent.
func standLabMeta(e eventModel.Event, lab labBindingRepo.PendingLab, fair bool) infraModel.LabMeta {
	binding := lab.Binding
	meta := infraModel.LabMeta{
		Labels: map[string]string{
			infraModel.LabelKind:    infraModel.KindStand,
			infraModel.LabelEvent:   e.ID.String(),
			infraModel.LabelTeam:    binding.EventTeamID.String(),
			infraModel.LabelTask:    lab.EventExerciseID.String(),
			infraModel.LabelVersion: lab.ExerciseVersionID.String(),
		},
		GroupLabels: map[string]string{
			infraModel.LabelKind:  infraModel.KindStand,
			infraModel.LabelEvent: e.ID.String(),
			infraModel.LabelTeam:  binding.EventTeamID.String(),
		},
		// The team's group and its labs run under the team's part of the event reservation.
		Reservation:      teamReservation(e.ID, binding.EventTeamID),
		GroupReservation: teamReservation(e.ID, binding.EventTeamID),
	}
	if fair {
		meta.DeployGroup = lab.EventExerciseID.String()
	}
	return meta
}

// withTeamBootstraps resolves, for the team's lab, the bootstrap of every device of the variant: each task's value
// is the team's stored expected answer, read from the team challenge that was pinned at materialization (never
// re-rolled, so a recreated Lab holds the same value as before), and each variable of the infrastructure is the value
// pinned once for this team's stand (drawn the first time, stored, and the same for every rebuilt or reset lab). The
// resolved bootstrap travels to the laboratory with the files of the archive read in and the checks of the state tasks.
// A variant that asks for what the laboratory cannot apply (a vm profile device with a bootstrap list) is refused, so the
// stand fails with a reason instead of starting half-working.
func (u *EventUseCase) withTeamBootstraps(
	ctx context.Context,
	lab labBindingRepo.PendingLab,
	topology exerciseModel.Topology,
) (exerciseModel.Topology, []exerciseModel.LabCheck, error) {
	resolver, ok := u.topologies.(DeployedVariantResolver)
	if !ok {
		return topology, nil, nil
	}
	variant, err := resolver.ResolveDeployedVariant(ctx, lab.ExerciseVersionID, lab.VariantIndex)
	if err != nil {
		return topology, nil, err
	}
	number := int(lab.VariantIndex) + 1 // the lab names its variant by position in the version
	if err = variant.RequireLabSupported(); err != nil {
		return topology, nil, exerciseModel.InVariant(err, number)
	}
	pinned := exerciseModel.PinnedValues{Tasks: map[string]string{}}
	if len(variant.AnswerTasks()) > 0 {
		teamChallenges, listErr := u.teamChallenges.List(ctx, lab.Binding.EventTeamID)
		if listErr != nil {
			return topology, nil, listErr
		}
		keyByTask := variant.TaskKeyByID()
		for _, tc := range teamChallenges {
			challenge, getErr := u.eventChallenges.GetForEvent(
				ctx,
				lab.Binding.EventID,
				tc.EventChallengeID,
			)
			if getErr != nil {
				return topology, nil, getErr
			}
			if key, known := keyByTask[challenge.TaskID]; known && tc.ExpectedFlag != "" {
				pinned.Tasks[key] = tc.ExpectedFlag
			}
		}
	}
	// The topology carries the opened secrets and the pulled images; the variant only supplies the document.
	variant.Topology = topology
	// A task the event does not use has no team challenge and so no value: its variable is left out of the lab.
	unpinned := map[string]struct{}{}
	for _, task := range variant.AnswerTasks() {
		if _, pinnedTask := pinned.Tasks[task.Key]; !pinnedTask {
			unpinned[task.Key] = struct{}{}
		}
	}
	variant = variant.WithoutEnvOfTasks(unpinned)
	if pinned.Vars, err = u.pinStandVariables(ctx, lab, variant); err != nil {
		return topology, nil, exerciseModel.InVariantIfScoped(err, number)
	}
	resolved, err := variant.ResolveInstance(pinned)
	if err != nil {
		return topology, nil, exerciseModel.InVariant(err, number)
	}
	resolvedTopology, err := variant.Topology.WithBootstraps(resolved.Bootstraps)
	if err != nil {
		return topology, nil, exerciseModel.InVariantIfScoped(err, number)
	}
	if resolvedTopology, err = resolvedTopology.WithBootstrapFiles(u.readBootstrapFile(ctx)); err != nil {
		return topology, nil, exerciseModel.InVariantIfScoped(err, number)
	}
	checks, err := variant.BuildLabChecks(resolvedTopology, resolved.Conditions)
	if err != nil {
		return topology, nil, exerciseModel.InVariant(err, number)
	}
	return resolvedTopology, checks, nil
}

// pinStandVariables gives the variables of the infrastructure their values for this team's stand: the stored ones, and for a
// variable without one a value drawn now and stored. Without a store every build draws its own.
func (u *EventUseCase) pinStandVariables(ctx context.Context, lab labBindingRepo.PendingLab, variant exerciseModel.Variant) (map[string]string, error) {
	if u.standVariables == nil {
		values, _, err := variant.PinnedVariables(nil, nil)
		return values, err
	}
	stored, err := u.standVariables.Stand(ctx, lab.Binding.EventTeamID, lab.EventExerciseID)
	if err != nil {
		return nil, model.ErrPlatform.WithError(err).WithMessage("Failed to read the pinned variables of the stand").Err()
	}
	values, fresh, err := variant.PinnedVariables(stored, nil)
	if err != nil || len(fresh) == 0 {
		return values, err
	}
	drawn := make(map[string]string, len(fresh))
	for _, name := range fresh {
		drawn[name] = values[name]
	}
	final, err := u.standVariables.PinStand(ctx, lab.Binding.EventTeamID, lab.EventExerciseID, drawn, time.Now())
	if err != nil {
		return nil, model.ErrPlatform.WithError(err).WithMessage("Failed to pin the variables of the stand").Err()
	}
	// A concurrent build may have stored a value first: the stored one wins.
	for _, name := range fresh {
		if value, ok := final[name]; ok {
			values[name] = value
		}
	}
	return values, nil
}

// readBootstrapFile reads the bytes of a bootstrap file that names a file of the archive.
func (u *EventUseCase) readBootstrapFile(ctx context.Context) func(exerciseModel.AttachmentRef) ([]byte, error) {
	return func(ref exerciseModel.AttachmentRef) ([]byte, error) {
		if u.brandMedia == nil {
			return nil, errors.New("file storage is not configured")
		}
		rc, _, err := u.brandMedia.StreamFile(ctx, ref.FileID)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rc.Close() }()
		body, err := io.ReadAll(io.LimitReader(rc, exerciseModel.MaxBootstrapFileBytes+1))
		if err != nil {
			return nil, err
		}
		if len(body) > exerciseModel.MaxBootstrapFileBytes {
			return nil, errors.New("the file is over 256 KiB")
		}
		return body, nil
	}
}

// assessStands persists every candidate's stand status and reports whether
// all admitted teams and the moderators team are ready at once.
func (u *EventUseCase) assessStands(ctx context.Context, e eventModel.Event, now time.Time, notDue []uuid.UUID, awaitingReservation bool) (bool, error) {
	teams, err := u.stands.ListTeams(ctx, e.ID, notDue, now.Add(-eventStandModel.WaitAlarmAfter))
	if err != nil {
		return false, model.ErrPlatform.WithError(err).WithMessage("Failed to list stand teams").Err()
	}
	allReady := true
	var errs []error
	for _, team := range teams {
		if team.HasStand && team.Status == eventStandModel.StatusRemoved {
			continue
		}
		status, reason := eventStandModel.Assess(team.Counters)
		if awaitingReservation && status == eventStandModel.StatusCreating {
			reason = eventStandModel.ReasonAwaitingReservation
		}
		if (team.Admitted || team.Moderators) && status != eventStandModel.StatusReady {
			allReady = false
		}
		if err = u.recordStandStatus(ctx, e, team, status, reason, now); err != nil {
			errs = append(errs, err)
		}
	}
	return allReady, errors.Join(errs...)
}

// recordStandStatus writes a changed status conditionally on the one read,
// and publishes event.lab.failed to every owner and moderator in the same
// transaction when the stand newly fails.
func (u *EventUseCase) recordStandStatus(ctx context.Context, e eventModel.Event, team eventStandRepo.Team, status eventStandModel.Status, reason string, now time.Time) error {
	generation := team.LabGeneration
	if team.HasStand && team.Status == status && team.Reason == reason && team.Generation == generation {
		return nil
	}
	txCtx, txRepo, unit, err := u.uow.UnitOfWork(ctx)
	if err != nil {
		return err
	}
	defer unit.Restore()
	stands := eventStandRepo.New(txRepo)
	var changed bool
	if team.HasStand {
		changed, err = stands.UpdateStand(txCtx, team.TeamID, team.Status, status, reason, generation, now)
	} else {
		changed, err = stands.CreateStand(txCtx, e.ID, team.TeamID, status, reason, generation, now)
	}
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to save stand status").Err()
	}
	if !changed {
		return nil
	}
	if status == eventStandModel.StatusFailed && (!team.HasStand || team.Status != eventStandModel.StatusFailed) {
		if err = u.publishStandFailure(txCtx, txRepo, e, team, reason); err != nil {
			return err
		}
	}
	if err = unit.Save(); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to save stand status").Err()
	}
	return nil
}

func (u *EventUseCase) publishStandFailure(ctx context.Context, repo IRepository, e eventModel.Event, team eventStandRepo.Team, reason string) error {
	if u.signalPublishers == nil {
		return nil
	}
	publisher := u.signalPublishers(repo)
	if publisher == nil {
		return model.ErrPlatform.WithMessage("Event signal publisher is not configured").Err()
	}
	recipients, err := eventStandRepo.New(repo).ListRecipients(ctx, e.ID)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to list stand failure recipients").Err()
	}
	teamName := team.PublicName
	if team.Moderators {
		teamName = usertext.ModeratorsTeamName
	}
	for _, recipient := range recipients {
		if err = publisher.Publish(ctx, signalModel.TypeEventLabFailed, &signalModel.EventLabFailedPayload{
			ScopeEventID: e.ID, SubjectUserID: recipient, EventTag: e.Tag, EventName: e.Name,
			TeamID: team.TeamID, TeamName: teamName, Reason: reason,
		}); err != nil {
			return model.ErrPlatform.WithError(err).WithMessage("Failed to publish stand failure signal").Err()
		}
	}
	return nil
}

// tearDownEventStands is the final stand step after the effective finish
// plus the teardown delay: every team LabGroup (and so every Lab and VPN
// client) is removed. A failed agent call leaves the event for the next pass.
func (u *EventUseCase) tearDownEventStands(ctx context.Context, e eventModel.Event, now time.Time) error {
	if e.InfrastructureAllowed {
		if u.infra == nil {
			return infraUnavailable()
		}
		if u.infrastructureCapability != nil {
			if err := u.infrastructureCapability.RequireLaboratories(ctx); err != nil {
				return err
			}
		}
		groups, err := u.stands.ListLabGroups(ctx, e.ID)
		if err != nil {
			return model.ErrPlatform.WithError(err).WithMessage("Failed to list event laboratory groups").Err()
		}
		for _, group := range groups {
			agent := u.groupAgent(ctx, group)
			if err = u.infra.DestroyLabGroup(ctx, group); err != nil {
				return model.ErrPlatform.WithError(err).WithMessage("Failed to destroy team stand").Err()
			}
			u.releaseTeamUnit(ctx, group, agent)
		}
		if err = u.labBindings.MarkEventDestroyed(ctx, e.ID); err != nil {
			return model.ErrPlatform.WithError(err).WithMessage("Failed to mark stand labs destroyed").Err()
		}
		if err = u.stands.RemoveStands(ctx, e.ID, now); err != nil {
			return model.ErrPlatform.WithError(err).WithMessage("Failed to mark stands removed").Err()
		}
	}
	if err := u.stands.TearDownRollout(ctx, e.ID, now); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to finish stand rollout").Err()
	}
	return nil
}

// publishAvailableChallenges applies the same publication rule the engine
// uses, for a moderator's board-publish action between passes.
func (u *EventUseCase) publishAvailableChallenges(ctx context.Context, eventID uuid.UUID) error {
	e, err := u.events.GetByID(ctx, eventID)
	if err != nil {
		if repositoryTools.IsObjectNotFoundError(err) {
			return eventModel.ErrEventNotFound.Err()
		}
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get event").Err()
	}
	rollout, err := u.standRollout(ctx, eventID)
	if err != nil {
		return err
	}
	labsOpen := e.InfrastructureAllowed && rollout.OpenedAt != nil
	if _, err = u.teamChallenges.PublishAvailable(ctx, eventID, labsOpen); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to publish available team challenges").Err()
	}
	return nil
}

// A newly captured REQUIRED policy, including legacy repair, needs the same
// producer preparation validation. Request paths lacking that capability
// return retryable repair until the stand engine has initialized the identity.
func ensureEventTeamLabWithPreparation(ctx context.Context, repo IRepository, eventID, teamID, eventExerciseID uuid.UUID, now time.Time, validate func(context.Context, string, eventLabModel.Policy, exerciseModel.Topology) error) (eventLabModel.Lab, error) {
	labs := eventLabRepo.New(repo)
	if err := labs.LockAdmission(ctx, teamID); err != nil {
		return eventLabModel.Lab{}, err
	}
	objectives, err := labs.AssignmentObjectives(ctx, eventID, teamID, eventExerciseID)
	if err != nil {
		return eventLabModel.Lab{}, err
	}
	if len(objectives) == 0 {
		return eventLabModel.Lab{}, labRepairError("missing pinned team questions")
	}
	first := objectives[0]
	for _, objective := range objectives {
		if objective.BindingID.Valid {
			first = objective
			break
		}
	}
	if !first.BindingID.Valid || labBindingModel.IsLegacyLabName(first.Ref.Lab) {
		return eventLabModel.Lab{}, labRepairError("shared deployment identity is missing")
	}
	for _, o := range objectives {
		if o.VariantIndex != first.VariantIndex || (o.BindingID.Valid && (o.Ref != first.Ref || o.Generation != first.Generation)) {
			return eventLabModel.Lab{}, labRepairError("inconsistent deployment generations or variants")
		}
	}
	lab, err := labs.GetForRef(ctx, teamID, first.Ref, first.Generation)
	if err != nil {
		if !repositoryTools.IsObjectNotFoundError(err) {
			return eventLabModel.Lab{}, err
		}
		challenges, listErr := eventChallengeRepo.New(repo).List(ctx, eventExerciseID)
		if listErr != nil {
			return eventLabModel.Lab{}, listErr
		}
		ids := make([]uuid.UUID, 0, len(challenges))
		for _, c := range challenges {
			ids = append(ids, c.ID)
		}
		config, getErr := eventConfigRepo.New(repo).Get(ctx, eventID)
		if getErr != nil {
			return eventLabModel.Lab{}, getErr
		}
		event, getErr := eventRepo.New(repo).GetByID(ctx, eventID)
		if getErr != nil {
			return eventLabModel.Lab{}, getErr
		}
		policy := config.EffectiveLabPolicy()
		attachment, pinErr := eventExerciseRepo.New(repo).GetByID(ctx, eventID, eventExerciseID)
		if pinErr != nil {
			return eventLabModel.Lab{}, pinErr
		}
		pinnedVersion, pinErr := exerciseRepo.New(repo).GetVersion(ctx, attachment.ExerciseVersionID)
		if pinErr != nil {
			return eventLabModel.Lab{}, pinErr
		}
		if first.VariantIndex < 0 || int(first.VariantIndex) >= len(pinnedVersion.Variants) {
			return eventLabModel.Lab{}, labRepairError("pinned definition is missing")
		}
		hash := definitionHash(pinnedVersion.ID, first.Generation, pinnedVersion.Variants[first.VariantIndex].Topology)
		// A lab with a device that keeps state is stopped with a snapshot of it, whatever the event's default.
		policy = policy.ForTopology(pinnedVersion.Variants[first.VariantIndex].Topology)
		if policy.SnapshotMode == "required" {
			if validate == nil {
				return eventLabModel.Lab{}, labRepairError("required assignment needs stand-engine preparation validation")
			}
			attachment, getErr := eventExerciseRepo.New(repo).GetByID(ctx, eventID, eventExerciseID)
			if getErr != nil {
				return eventLabModel.Lab{}, getErr
			}
			version, getErr := exerciseRepo.New(repo).GetVersion(ctx, attachment.ExerciseVersionID)
			if getErr != nil {
				return eventLabModel.Lab{}, getErr
			}
			if first.VariantIndex < 0 || int(first.VariantIndex) >= len(version.Variants) {
				return eventLabModel.Lab{}, labRepairError("pinned variant is missing")
			}
			if err := validate(ctx, first.Ref.Group, policy, version.Variants[first.VariantIndex].Topology); err != nil {
				return eventLabModel.Lab{}, err
			}
		}
		var retention *time.Time
		if attachment.StageID != nil {
			stage, err := eventStageRepo.New(repo).Get(ctx, eventID, *attachment.StageID)
			if err != nil {
				return eventLabModel.Lab{}, err
			}
			minutes := policy.RetentionMinutes
			if stage.LabRetentionMinutes != nil {
				minutes = *stage.LabRetentionMinutes
			}
			until := stage.ClosesAt.Add(time.Duration(minutes) * time.Minute)
			retention = &until
		} else if finish := event.Lifecycle.EffectiveFinishAt(); finish != nil {
			until := finish.Add(time.Duration(policy.RetentionMinutes) * time.Minute)
			retention = &until
		}
		lab, err = eventLabModel.New(eventLabModel.NewInput{RuntimeStageKnown: true, RuntimeStageID: attachment.StageID, DefinitionVersionID: pinnedVersion.ID, DefinitionHash: hash, EventID: eventID, TeamID: teamID, EventExerciseID: eventExerciseID, Ref: first.Ref, VariantIndex: first.VariantIndex, Generation: first.Generation, ObjectiveIDs: ids, Policy: policy, RetentionUntil: retention}, now)
		if err != nil {
			return eventLabModel.Lab{}, err
		}
		if err = labs.Create(ctx, lab, ids); err != nil {
			return eventLabModel.Lab{}, err
		}
	}
	if lab, err = labs.Lock(ctx, lab.ID); err != nil {
		return eventLabModel.Lab{}, err
	}
	if lab.EventID != eventID || lab.EventExerciseID != eventExerciseID || lab.VariantIndex != first.VariantIndex {
		return eventLabModel.Lab{}, labRepairError("canonical scope does not match assignment")
	}
	attached, err := labs.AttachBindings(ctx, lab.ID)
	if err != nil {
		return eventLabModel.Lab{}, err
	}
	// The snapshot itself remains authoritative once created. Missing questions
	// or bindings cannot make a partially materialized environment complete.
	if !lab.Materialized && attached == int64(lab.ObjectiveCount) && len(objectives) == int(lab.ObjectiveCount) {
		expected := lab.Revision
		lab.MarkMaterialized(now)
		if ok, writeErr := labs.Update(ctx, lab, expected); writeErr != nil {
			return eventLabModel.Lab{}, writeErr
		} else if !ok {
			return eventLabModel.Lab{}, labRepairError("canonical revision changed")
		}
	}
	return lab, nil
}
func labRepairError(reason string) error {
	return eventLabModel.ErrAssignmentRepair.WithError(errors.New(reason)).Err()
}
func (u *EventUseCase) repairEventLabAssignments(ctx context.Context, eventID uuid.UUID, now time.Time) error {
	assignments, err := u.labs.MissingAssignments(ctx, eventID)
	if err != nil {
		return err
	}
	var errs []error
	for _, assignment := range assignments {
		txCtx, repo, unit, txErr := u.uow.UnitOfWork(ctx)
		if txErr != nil {
			errs = append(errs, txErr)
			continue
		}
		_, txErr = ensureEventTeamLabWithPreparation(txCtx, repo, eventID, assignment.TeamID, assignment.EventExerciseID, now, u.validateLabPreparation)
		if txErr == nil {
			txErr = unit.Save()
		}
		_ = unit.Restore()
		if txErr != nil {
			errs = append(errs, txErr)
		}
	}
	return errors.Join(errs...)
}
