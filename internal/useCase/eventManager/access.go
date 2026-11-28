// Package eventManager implements event-local authorization. It deliberately
// takes the event ID explicitly and never derives it from Origin or Host.
package eventManager

import (
	"context"
	"errors"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	eventManagerModel "github.com/cybericebox/backend/internal/model/eventManager"
	"github.com/cybericebox/backend/internal/model/rbac"
)

// MembershipReader is the narrow port needed to authorize a management action.
// It is implemented by the event-manager repository in the next persistence slice.
type MembershipReader interface {
	Get(ctx context.Context, eventID, userID uuid.UUID) (eventManagerModel.EventManager, error)
}

type AccessUseCase struct {
	memberships MembershipReader
}

func NewAccessUseCase(memberships MembershipReader) *AccessUseCase {
	return &AccessUseCase{memberships: memberships}
}

// RequireManage permits only an owner or manager membership for the exact
// requested event. Missing membership is deliberately presented as forbidden,
// preventing event-management membership enumeration.
func (u *AccessUseCase) RequireManage(ctx context.Context, eventID, userID uuid.UUID) error {
	return u.RequireManageFor(ctx, eventID, userID, authz.EventSettingsUpdate, true)
}

// RequireManageFor is RequireManage with the key that decides under AUTHZ_MODE keys. With routeAnswers the route's own
// declaration answers first (the check repeats what the route gate asked); a use case that needs a more specific right
// than the route (the preview, the answers) passes false and names the key.
func (u *AccessUseCase) RequireManageFor(ctx context.Context, eventID, userID uuid.UUID, key authz.Key, routeAnswers bool) error {
	return u.decide(ctx, "eventManager.RequireManage", eventID, userID, key, routeAnswers, u.legacyManage)
}

// decide runs today's check or the key check of the mode. The key check applies to the caller of the request only.
func (u *AccessUseCase) decide(ctx context.Context, site string, eventID, userID uuid.UUID, key authz.Key, routeAnswers bool, old func(context.Context, uuid.UUID, uuid.UUID) error) error {
	if claims, ok := rbac.CurrentUserSessionFromContext(ctx); !ok || claims.UserID != userID {
		return old(ctx, eventID, userID)
	}
	var oldErr error
	allowed, err := authz.Decide(ctx, site, func() (bool, error) {
		oldErr = old(ctx, eventID, userID)
		if oldErr != nil && !errors.Is(oldErr, eventManagerModel.ErrEventManagementForbidden.Err()) {
			return false, oldErr
		}
		return oldErr == nil, nil
	}, func(h authz.Holds) (bool, error) {
		if routeAnswers {
			if ok, known := h.Route(eventID); known {
				return ok, nil
			}
		}
		return h.Event(key, eventID)
	})
	if err != nil {
		return err
	}
	if allowed {
		return nil
	}
	return eventManagerModel.ErrEventManagementForbidden.Err()
}

func (u *AccessUseCase) legacyManage(ctx context.Context, eventID, userID uuid.UUID) error {
	membership, err := u.memberships.Get(ctx, eventID, userID)
	if err != nil {
		if errors.Is(err, eventManagerModel.ErrEventManagerNotFound.Err()) {
			return eventManagerModel.ErrEventManagementForbidden.Err()
		}
		return err
	}
	if !membership.CanManage() {
		return eventManagerModel.ErrEventManagementForbidden.Err()
	}
	return nil
}

// RequireRead permits owner, manager, and viewer memberships for the exact
// event. Platform staff holding events.read read every event without being
// assigned (an implicit viewer); this never grants write access. Missing
// membership remains indistinguishable from forbidden access.
func (u *AccessUseCase) RequireRead(ctx context.Context, eventID, userID uuid.UUID) error {
	return u.decide(ctx, "eventManager.RequireRead", eventID, userID, authz.EventRead, true, u.legacyRead)
}

func (u *AccessUseCase) legacyRead(ctx context.Context, eventID, userID uuid.UUID) error {
	if claims, ok := rbac.CurrentUserSessionFromContext(ctx); ok && claims.UserID == userID && claims.Role.HasPermission(rbac.PermEventsRead) {
		return nil
	}
	membership, err := u.memberships.Get(ctx, eventID, userID)
	if err != nil {
		if errors.Is(err, eventManagerModel.ErrEventManagerNotFound.Err()) {
			return eventManagerModel.ErrEventManagementForbidden.Err()
		}
		return err
	}
	if !membership.CanRead() {
		return eventManagerModel.ErrEventManagementForbidden.Err()
	}
	return nil
}
