package eventAnalytics

import (
	"context"
	"errors"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	repositoryTools "github.com/cybericebox/backend/internal/delivery/repository/tools"
	"github.com/cybericebox/backend/internal/model"
	eventAnalyticsModel "github.com/cybericebox/backend/internal/model/eventAnalytics"
	eventManagerModel "github.com/cybericebox/backend/internal/model/eventManager"
	"github.com/cybericebox/backend/internal/model/rbac"
)

// Level is the analytics access a route needs.
type Level int

const (
	// LevelSections: every analytics section and the report on the screen.
	LevelSections Level = iota
	// LevelSensitive: wrong answer texts and the integrity section.
	LevelSensitive
	// LevelExport: the CSV exports and the report download (never a read-only
	// moderator).
	LevelExport
)

// RequireEventAnalytics authorizes the viewer for one analytics route of the
// event (§7). Without any access the answer is the same whether or not the
// event exists.
func (u *EventAnalyticsUseCase) RequireEventAnalytics(ctx context.Context, eventID uuid.UUID, viewer rbac.Claims, level Level) error {
	access, err := u.EventAnalyticsAccess(ctx, eventID, viewer)
	if err != nil {
		return err
	}
	if !access.Sections {
		return eventAnalyticsModel.ErrEventAnalyticsForbidden.Err()
	}
	if level == LevelSensitive && !access.Sensitive {
		return eventAnalyticsModel.ErrEventAnalyticsSensitiveForbidden.Err()
	}
	if level == LevelExport && !access.Export {
		return eventAnalyticsModel.ErrEventAnalyticsExportForbidden.Err()
	}
	return nil
}

// EventAnalyticsAccess resolves what the viewer may see in the event's
// analytics: the event role (if any) and the platform role.
func (u *EventAnalyticsUseCase) EventAnalyticsAccess(ctx context.Context, eventID uuid.UUID, viewer rbac.Claims) (eventAnalyticsModel.Access, error) {
	var membership *eventManagerModel.EventManager
	found, err := u.memberships.Get(ctx, eventID, viewer.UserID)
	switch {
	case err == nil:
		membership = &found
	case !isNotFound(err):
		return eventAnalyticsModel.Access{}, model.ErrPlatform.WithError(err).WithMessage("Failed to get event membership").Err()
	}
	access := eventAnalyticsModel.ResolveAccess(membership, viewer.Role)
	// Each level is one key under AUTHZ_MODE keys (the level of today's ResolveAccess it replaces).
	if claims, ok := rbac.CurrentUserSessionFromContext(ctx); ok && claims.UserID == viewer.UserID {
		for _, level := range []struct {
			site string
			key  authz.Key
			dst  *bool
		}{
			{"eventAnalytics.sections", authz.EventStatsRead, &access.Sections},
			{"eventAnalytics.sensitive", authz.EventStatsSensitiveRead, &access.Sensitive},
			{"eventAnalytics.export", authz.EventExport, &access.Export},
			{"eventAnalytics.people", authz.EventStatsPeopleRead, &access.People},
		} {
			key := level.key
			*level.dst = authz.DecideBool(ctx, level.site, *level.dst, func(h authz.Holds) (bool, error) { return h.Event(key, eventID) })
		}
	}
	return access, nil
}

func isNotFound(err error) bool {
	return errors.Is(err, eventManagerModel.ErrEventManagerNotFound.Err()) || repositoryTools.IsObjectNotFoundError(err)
}
