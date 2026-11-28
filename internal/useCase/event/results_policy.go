package event

import (
	"context"
	"time"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	repositoryTools "github.com/cybericebox/backend/internal/delivery/repository/tools"
	"github.com/cybericebox/backend/internal/model"
	eventModel "github.com/cybericebox/backend/internal/model/event"
	eventConfigModel "github.com/cybericebox/backend/internal/model/eventConfig"
	participantModel "github.com/cybericebox/backend/internal/model/participant"
	"github.com/cybericebox/backend/internal/model/rbac"
)

// resultsPolicy is everything one reader's results view depends on: the
// visibility, the freeze and the reader's own team.
type resultsPolicy struct {
	cfg         eventConfigModel.EventConfig
	event       eventModel.Event
	manager     bool
	participant *participantModel.Participant
}

// resultsViewer is the reader's own part of a results policy.
type resultsViewer struct {
	manager     bool
	participant *participantModel.Participant
}

func (u *EventUseCase) loadResultsViewer(ctx context.Context, eventID uuid.UUID, access ResultsAccess) resultsViewer {
	if access.Screen {
		// The link was checked for this event by the screen routes.
		return resultsViewer{manager: true}
	}
	viewer := resultsViewer{manager: access.Role.HasPermission(rbac.PermEventsRead)}
	if !viewer.manager && access.UserID != nil {
		if _, managerErr := u.managers.Get(ctx, eventID, *access.UserID); managerErr == nil {
			viewer.manager = true
		}
	}
	if access.UserID != nil {
		// The reader sees the results as staff (hidden results, personal data) when they hold event.read in the event.
		viewer.manager = u.resultsStaff(ctx, eventID, *access.UserID, viewer.manager)
	}
	if !viewer.manager && access.UserID != nil {
		// A missing participant is simply a guest with a session.
		if p, participantErr := u.participants.Get(ctx, eventID, *access.UserID); participantErr == nil {
			viewer.participant = &p
		}
	}
	return viewer
}

// resultsStaff is the staff test of a results reader: today's (platform events.read or a membership) against event.read.
func (u *EventUseCase) resultsStaff(ctx context.Context, eventID, userID uuid.UUID, old bool) bool {
	if claims, ok := rbac.CurrentUserSessionFromContext(ctx); !ok || claims.UserID != userID {
		return old
	}
	return authz.DecideBool(ctx, "event.resultsStaff", old, func(h authz.Holds) (bool, error) {
		return h.Event(authz.EventRead, eventID)
	})
}

func (u *EventUseCase) loadResultsPolicy(ctx context.Context, eventID uuid.UUID, access ResultsAccess) (resultsPolicy, error) {
	cfg, err := u.configs.Get(ctx, eventID)
	if err != nil {
		return resultsPolicy{}, model.ErrPlatform.WithError(err).WithMessage("Failed to get event config").Err()
	}
	viewer := u.loadResultsViewer(ctx, eventID, access)
	policy := resultsPolicy{cfg: cfg, manager: viewer.manager, participant: viewer.participant}
	policy.event, err = u.events.GetByID(ctx, eventID)
	if err != nil {
		if repositoryTools.IsObjectNotFoundError(err) {
			return resultsPolicy{}, eventModel.ErrEventNotFound.Err()
		}
		return resultsPolicy{}, model.ErrPlatform.WithError(err).WithMessage("Failed to get event").Err()
	}
	return policy, nil
}

func (p resultsPolicy) approved() bool {
	return p.participant != nil && p.participant.Status == participantModel.StatusApproved
}

// mayShowRealNames tells whether the reader may see other participants' real
// names (individual events with no pseudonym): the ParticipantsVisibility
// setting decides, staff always may. Hidden shows no one's name to
// participants, Private shows it to approved participants only.
func (p resultsPolicy) mayShowRealNames() bool {
	switch {
	case p.manager:
		return true
	case p.cfg.ParticipantsVisibility == eventConfigModel.VisibilityPublic:
		return true
	case p.cfg.ParticipantsVisibility == eventConfigModel.VisibilityPrivate:
		return p.approved()
	}
	return false
}

// mayShowRealNamesOn is mayShowRealNames for a view: the live screen is shown
// to the audience in the hall, so it follows the public rule (real names only
// when the participants are public), whoever opened it.
func (p resultsPolicy) mayShowRealNamesOn(liveScreen bool) bool {
	if liveScreen {
		return p.cfg.ParticipantsVisibility == eventConfigModel.VisibilityPublic
	}
	return p.mayShowRealNames()
}

// ownTeam is the approved reader's team, nil for guests and moderators.
func (p resultsPolicy) ownTeam() *uuid.UUID {
	if !p.approved() {
		return nil
	}
	return p.participant.TeamID
}

func (p resultsPolicy) availability(now time.Time) ResultsAvailability {
	return decideResultsAvailability(p.cfg.ScoreboardVisibility, p.event.Lifecycle.HasStarted(now), p.manager, p.approved())
}

// readErr is the read gate of the results and their stream. The live screen
// is opened by a moderator for the projector, never by the public (L1).
func (p resultsPolicy) readErr(now time.Time, liveScreen bool) error {
	if liveScreen && !p.manager {
		return eventConfigModel.ErrResultsLiveScreenManagersOnly.Err()
	}
	// Hidden events do not exist for anyone but their staff, whatever the results settings say.
	if !p.manager {
		switch p.event.Lifecycle.Status(now) {
		case eventModel.LifecycleNotPublished, eventModel.LifecycleWithdrawn:
			return eventModel.ErrEventNotFound.Err()
		}
	}
	// Before the start the table is readable too: its audience sees the
	// admitted teams with no points yet instead of a closed page.
	if availability := p.availability(now); availability != ResultsNotStarted {
		return availability.err()
	}
	return nil
}

// freeze applies the freeze to non-moderators. The live screen is a
// moderator's view shown to the audience, so it follows LiveFreeze instead.
func (p resultsPolicy) freeze(now time.Time, liveScreen bool) ResultsFreezeView {
	view := freezeView(p.cfg.Results, p.event.Lifecycle.EffectiveFinishAt(), now)
	if liveScreen {
		view.Applied = view.Active && p.cfg.Results.LiveFreeze
	} else {
		view.Applied = view.Active && !p.manager
	}
	if view.Applied {
		view.BannerText = p.cfg.Results.FreezeBannerText
		view.BannerLevel = eventConfigModel.FreezeBannerLevelOrDefault(p.cfg.Results.FreezeBannerLevel)
	}
	return view
}

func freezeView(settings eventConfigModel.ResultsSettings, finish *time.Time, now time.Time) ResultsFreezeView {
	return ResultsFreezeView{Enabled: settings.FreezeEnabled, FrozenAt: settings.FrozenAt(finish), FinishAt: finish, OpenedAt: settings.OpenedAt,
		Active: settings.FreezeActive(finish, now), BannerLevel: eventConfigModel.FreezeBannerLevelOrDefault("")}
}

// cutoff is the moment the returned data is frozen at, nil for live data.
func (v ResultsFreezeView) cutoff() *time.Time {
	if !v.Applied {
		return nil
	}
	return v.FrozenAt
}

// freezeKey identifies the viewer's freeze state for a live stream: a change
// means the client must reload its snapshot.
func (v ResultsFreezeView) freezeKey() string {
	if at := v.cutoff(); at != nil {
		return at.UTC().Format(time.RFC3339Nano)
	}
	return ""
}

// ownResultsCutoff is the freeze applied to a participant's own results: the
// visibility setting does not matter there, the freeze does.
func (u *EventUseCase) ownResultsCutoff(ctx context.Context, eventID, userID uuid.UUID) (*time.Time, error) {
	policy, err := u.loadResultsPolicy(ctx, eventID, ResultsAccess{UserID: &userID})
	if err != nil {
		return nil, err
	}
	return policy.freeze(time.Now(), false).cutoff(), nil
}

// boardResultsCutoff decides what the challenge board may reveal about other
// teams: nothing when results are not available to the participant, else the
// solves before the applied freeze (nil = all).
func (u *EventUseCase) boardResultsCutoff(ctx context.Context, eventID, userID uuid.UUID) (bool, *time.Time, error) {
	now := time.Now()
	policy, err := u.loadResultsPolicy(ctx, eventID, ResultsAccess{UserID: &userID})
	if err != nil {
		return false, nil, err
	}
	if policy.availability(now) != ResultsAvailable {
		return false, nil, nil
	}
	return true, policy.freeze(now, false).cutoff(), nil
}
