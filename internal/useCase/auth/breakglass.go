package auth

import (
	"context"
	"errors"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/cybericebox/backend/internal/delivery/repository/sessionRepo"
	repositoryTools "github.com/cybericebox/backend/internal/delivery/repository/tools"
	"github.com/cybericebox/backend/internal/model"
	"github.com/cybericebox/backend/internal/model/rbac"
	secondFactorModel "github.com/cybericebox/backend/internal/model/secondFactor"
	userModel "github.com/cybericebox/backend/internal/model/user"
)

var (
	// ErrBreakGlassNotSuperAdmin: the account of SUPER_ADMIN_EMAIL does not exist, is not active or is not a super_admin.
	ErrBreakGlassNotSuperAdmin = errors.New("SUPER_ADMIN_EMAIL is not an active super administrator")
	// ErrBreakGlassNoPassword: the account has no password, so removing its passkeys could lock it out for good.
	ErrBreakGlassNoPassword = errors.New("the account has no password; reset it by mail first")
)

// ResetSuperAdminSecondFactor is the break-glass of the mandatory second factor, for a super administrator who lost the
// authenticator app, the passkeys and the recovery codes. It is an operator command (daemon admin-reset-factor): it
// takes no address (only the account of SUPER_ADMIN_EMAIL, like the setup link), needs the database, and so the server
// access of the operator. It removes the authenticator app, every passkey and the recovery codes, clears the
// step-ups and ends every session of the account. The password stays, so the next sign-in works and the person is
// forced to enrol a new factor (ErrSecondFactorEnrolmentRequired) before anything else. The reset is logged by user
// id only.
func (u *AuthUseCase) ResetSuperAdminSecondFactor(ctx context.Context) error {
	if u.cfg.SuperAdminEmail == "" {
		return ErrAdminLinkNoSuperAdmin
	}
	emailAddr, err := parseEmail(u.cfg.SuperAdminEmail)
	if err != nil {
		return err
	}
	user, err := u.users.GetByEmail(ctx, emailAddr)
	if err != nil {
		if repositoryTools.IsObjectNotFoundError(err) {
			return ErrBreakGlassNotSuperAdmin
		}
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get user by email").Err()
	}
	if user.Role != rbac.RoleSuperAdmin || user.Status != userModel.UserStatusActive {
		return ErrBreakGlassNotSuperAdmin
	}
	if !user.HasPassword() {
		return ErrBreakGlassNoPassword
	}
	// One transaction with the account row locked: every factor goes, the sessions end and the journal row is written
	// together, or nothing happens (a journal that cannot be written fails the command).
	var revoked []sessionRepo.Revoked
	err = u.inFactorChange(ctx, user.ID, func(ctx context.Context, tx factorTx) error {
		if dErr := tx.factors.DeleteAll(ctx, user.ID); dErr != nil {
			return model.ErrPlatform.WithError(dErr).WithMessage("Failed to remove the authenticator and the recovery codes").Err()
		}
		if _, dErr := tx.passkeys.DeleteAll(ctx, user.ID); dErr != nil {
			return model.ErrPlatform.WithError(dErr).WithMessage("Failed to remove the passkeys").Err()
		}
		if dErr := tx.factors.ClearStepUps(ctx, user.ID); dErr != nil {
			return model.ErrPlatform.WithError(dErr).WithMessage("Failed to clear the step-ups").Err()
		}
		rows, dErr := tx.sessions.RevokeAllForUser(ctx, user.ID, u.lifetimes())
		if dErr != nil {
			return model.ErrPlatform.WithError(dErr).WithMessage("Failed to end the sessions").Err()
		}
		revoked = rows
		if dErr = tx.factors.DeletePending(ctx, user.ID); dErr != nil {
			return model.ErrPlatform.WithError(dErr).WithMessage("Failed to drop the pending factor").Err()
		}
		if dErr = tx.journal.RecordFactorEvent(ctx, secondFactorModel.JournalEvent{
			Action: secondFactorModel.ActionBreakGlassReset, UserID: user.ID, At: time.Now(), Reason: "operator command",
		}); dErr != nil {
			return model.ErrPlatform.WithError(dErr).WithMessage("Failed to journal the reset").Err()
		}
		return nil
	})
	if err != nil {
		return err
	}
	u.noticeFactorChange(ctx, user.ID, factorReset)
	// The committed revocations also reach this replica's set at once.
	if _, err = u.noted(revoked, nil); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to end the sessions").Err()
	}
	log.Warn().Str("user_id", user.ID.String()).Msg("Break-glass: the second factor of the super administrator was removed")
	return nil
}
