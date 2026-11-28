package auth_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybericebox/backend/internal/config"
	"github.com/cybericebox/backend/internal/model/rbac"
	secondFactorModel "github.com/cybericebox/backend/internal/model/secondFactor"
	"github.com/cybericebox/backend/internal/useCase/auth"
	"github.com/cybericebox/backend/pkg/password"
	"github.com/cybericebox/backend/pkg/token"
)

// makeSuperAdmin gives the person of the environment the platform super_admin role.
func (e *factorEnv) makeSuperAdmin() {
	e.t.Helper()
	_, err := e.db.Pool.Exec(context.Background(), `UPDATE users SET role = 'super_admin', status = 'active' WHERE id = $1`, e.userID)
	require.NoError(e.t, err)
}

func (e *factorEnv) claims(role rbac.Role) rbac.Claims {
	return rbac.Claims{UserID: e.userID, SessionID: e.session, Role: role, SignedInAt: time.Now()}
}

// A super administrator without a passkey or an authenticator app is held at enrolment; any other role never is.
func TestEnrolmentIsRequiredOfASuperAdminWithoutAFactorOnly(t *testing.T) {
	e := newFactorEnv(t, true)
	e.makeSuperAdmin()
	ctx := context.Background()

	required, err := e.uc.EnrolmentRequired(ctx, e.claims(rbac.RoleSuperAdmin))
	require.NoError(t, err)
	require.True(t, required)
	required, err = e.uc.EnrolmentRequired(ctx, e.claims(rbac.RoleAdmin))
	require.NoError(t, err)
	require.False(t, required, "only a super administrator is held")

	status, err := e.uc.SecondFactorStatus(rbac.ContextWithCurrentUserSession(ctx, e.claims(rbac.RoleSuperAdmin)), e.userID)
	require.NoError(t, err)
	require.True(t, status.EnrolmentRequired)

	e.enrol(rbac.ContextWithCurrentUserSession(ctx, e.claims(rbac.RoleSuperAdmin)), factorPass)
	required, err = e.uc.EnrolmentRequired(ctx, e.claims(rbac.RoleSuperAdmin))
	require.NoError(t, err)
	require.False(t, required, "the first confirmed factor lifts the hold")
	status, err = e.uc.SecondFactorStatus(rbac.ContextWithCurrentUserSession(ctx, e.claims(rbac.RoleSuperAdmin)), e.userID)
	require.NoError(t, err)
	require.False(t, status.EnrolmentRequired)
}

// The last factor of a super administrator stays, whatever the key catalogue says (the keys stub answers "no").
func TestTheLastFactorOfASuperAdminIsKept(t *testing.T) {
	e := newFactorEnv(t, true)
	e.makeSuperAdmin()
	enrolment, _ := e.enrol(e.ctx(), factorPass)
	require.NoError(t, e.totpStepUp(enrolment, 1))
	wantErr(t, e.uc.RemoveTOTP(e.ctx(), e.userID), secondFactorModel.ErrLastFactor)

	// A second factor first, then the first can go.
	e.addPasskey(e.signedIn(0))
	has, err := e.uc.HasSecondFactor(context.Background(), e.userID)
	require.NoError(t, err)
	require.True(t, has)
}

// A passkey as the first factor issues the recovery codes (as the authenticator app does); a further passkey none.
func TestAPasskeyAsTheFirstFactorIssuesRecoveryCodes(t *testing.T) {
	e := newFactorEnv(t, true)
	a, _ := e.addPasskey(e.signedIn(0))
	require.Equal(t, secondFactorModel.RecoveryCodeCount, e.count(`SELECT count(*) FROM user_recovery_codes WHERE user_id = $1`))

	require.NoError(t, e.passkeyStepUp(a))
	before := e.count(`SELECT count(*) FROM user_recovery_codes WHERE user_id = $1 AND used_at IS NULL`)
	e.addPasskey(e.signedIn(0))
	require.Equal(t, before, e.count(`SELECT count(*) FROM user_recovery_codes WHERE user_id = $1 AND used_at IS NULL`), "a further factor leaves the codes alone")
}

// The break-glass command removes every factor and every session of the configured super administrator.
func TestBreakGlassRemovesTheFactorsAndTheSessionsOfTheSuperAdmin(t *testing.T) {
	e := newFactorEnv(t, true)
	e.makeSuperAdmin()
	e.enrol(e.ctx(), factorPass)

	uc := auth.NewAuthUseCase(auth.Dependencies{
		Repo:     e.db.Queries,
		Token:    token.MustNew(token.Config{TokenSignature: "test-signing-key-that-is-long-enough"}),
		Password: password.New(password.Config{HashCost: 4}),
		Sessions: testSessions(t),
		Config:   config.AuthConfig{SessionIdleTTL: time.Hour, Hosts: testHosts("example.test"), SuperAdminEmail: e.email},
	})
	uc.SetFactorJournal(e.journal)
	require.NoError(t, uc.ResetSuperAdminSecondFactor(context.Background()))

	has, err := e.uc.HasSecondFactor(context.Background(), e.userID)
	require.NoError(t, err)
	require.False(t, has)
	require.Zero(t, e.count(`SELECT count(*) FROM user_recovery_codes WHERE user_id = $1`))
	require.Zero(t, e.count(`SELECT count(*) FROM sessions WHERE user_id = $1`))
	require.Contains(t, e.journal.actions(), secondFactorModel.ActionBreakGlassReset)

	required, err := e.uc.EnrolmentRequired(context.Background(), e.claims(rbac.RoleSuperAdmin))
	require.NoError(t, err)
	require.True(t, required, "the next sign-in must enrol a new factor")
}

// Only the super administrator of SUPER_ADMIN_EMAIL, and only one with a password.
func TestBreakGlassRefusesOtherAccounts(t *testing.T) {
	e := newFactorEnv(t, true)
	uc := auth.NewAuthUseCase(auth.Dependencies{
		Repo:     e.db.Queries,
		Token:    token.MustNew(token.Config{TokenSignature: "test-signing-key-that-is-long-enough"}),
		Password: password.New(password.Config{HashCost: 4}),
		Sessions: testSessions(t),
		Config:   config.AuthConfig{SessionIdleTTL: time.Hour, Hosts: testHosts("example.test"), SuperAdminEmail: e.email},
	})
	require.ErrorIs(t, uc.ResetSuperAdminSecondFactor(context.Background()), auth.ErrBreakGlassNotSuperAdmin, "an ordinary user")
}
