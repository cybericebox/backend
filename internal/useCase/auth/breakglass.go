package auth

import (
	"context"
	"errors"

	"github.com/rs/zerolog/log"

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
	if err = u.factors.DeleteAll(ctx, user.ID); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to remove the authenticator and the recovery codes").Err()
	}
	if _, err = u.passkeys.DeleteAll(ctx, user.ID); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to remove the passkeys").Err()
	}
	if err = u.factors.ClearStepUps(ctx, user.ID); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to clear the step-ups").Err()
	}
	if _, err = u.revokeAll(ctx, user.ID); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to end the sessions").Err()
	}
	u.journal(ctx, secondFactorModel.ActionBreakGlassReset, user.ID, "operator command")
	log.Warn().Str("user_id", user.ID.String()).Msg("Break-glass: the second factor of the super administrator was removed")
	return nil
}
