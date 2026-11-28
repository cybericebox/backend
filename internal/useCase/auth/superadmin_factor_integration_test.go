package auth_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybericebox/backend/internal/config"
	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	"github.com/cybericebox/backend/internal/delivery/repository/secondFactorRepo"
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

// breakGlassUC is the use case of the operator command: the real unit of work and the real database journal.
func (e *factorEnv) breakGlassUC() *auth.AuthUseCase {
	uc := auth.NewAuthUseCase(auth.Dependencies{
		Repo:     e.db.Queries,
		Token:    token.MustNew(token.Config{TokenSignature: "test-signing-key-that-is-long-enough"}),
		Password: password.New(password.Config{HashCost: 4}),
		Sessions: testSessions(e.t),
		Config:   config.AuthConfig{SessionIdleTTL: time.Hour, Hosts: testHosts("example.test"), SuperAdminEmail: e.email},
	})
	uc.SetFactorJournal(secondFactorRepo.New(e.db.Queries))
	uc.SetFactorUnitOfWork(postgres.NewUnitOfWorker[auth.IRepository](postgres.NewUoWFactory(e.db.Pool)))
	return uc
}

// The break-glass command removes every factor and every session of the configured super administrator, writes the
// journal row, and the gate sees the reset on the very next request (no cached "has a factor" answer).
func TestBreakGlassRemovesTheFactorsAndTheSessionsOfTheSuperAdmin(t *testing.T) {
	e := newFactorEnv(t, true)
	e.makeSuperAdmin()
	e.enrol(e.ctx(), factorPass)

	required, err := e.uc.EnrolmentRequired(context.Background(), e.claims(rbac.RoleSuperAdmin))
	require.NoError(t, err)
	require.False(t, required, "enrolled before the reset")

	require.NoError(t, e.breakGlassUC().ResetSuperAdminSecondFactor(context.Background()))

	has, err := e.uc.HasSecondFactor(context.Background(), e.userID)
	require.NoError(t, err)
	require.False(t, has)
	require.Zero(t, e.count(`SELECT count(*) FROM user_recovery_codes WHERE user_id = $1`))
	require.Zero(t, e.count(`SELECT count(*) FROM sessions WHERE user_id = $1`))
	require.Equal(t, 1, e.count(`SELECT count(*) FROM factor_journal WHERE user_id = $1 AND action = 'factor.break-glass-reset'`))

	required, err = e.uc.EnrolmentRequired(context.Background(), e.claims(rbac.RoleSuperAdmin))
	require.NoError(t, err)
	require.True(t, required, "the reset holds the very next request, the next sign-in must enrol a new factor")
}

// A journal row that cannot be written fails the command and leaves everything as it was (one transaction).
func TestBreakGlassFailsAndChangesNothingWhenTheJournalCannotBeWritten(t *testing.T) {
	e := newFactorEnv(t, true)
	e.makeSuperAdmin()
	e.enrol(e.ctx(), factorPass)
	_, err := e.db.Pool.Exec(context.Background(), `ALTER TABLE factor_journal ADD CONSTRAINT factor_journal_closed CHECK (false)`)
	require.NoError(t, err)

	require.Error(t, e.breakGlassUC().ResetSuperAdminSecondFactor(context.Background()))

	has, err := e.uc.HasSecondFactor(context.Background(), e.userID)
	require.NoError(t, err)
	require.True(t, has, "the authenticator is still there")
	require.Equal(t, 1, e.count(`SELECT count(*) FROM sessions WHERE user_id = $1`), "the session is still there")
	require.Positive(t, e.count(`SELECT count(*) FROM user_recovery_codes WHERE user_id = $1`))
}

// The factor events of the use case land in factor_journal.
func TestFactorEventsAreStoredInTheDatabaseJournal(t *testing.T) {
	e := newFactorEnv(t, true)
	e.uc.SetFactorJournal(secondFactorRepo.New(e.db.Queries))
	e.enrol(e.ctx(), factorPass)
	require.Equal(t, 1, e.count(`SELECT count(*) FROM factor_journal WHERE user_id = $1 AND action = 'factor.totp-enrolled'`))
}

// Without the platform key the first passkey is refused: it would be issued without recovery codes.
func TestFirstPasskeyIsRefusedWithoutThePlatformKey(t *testing.T) {
	e := newFactorEnv(t, true)
	a := newSoftAuthenticator(t, passkeyOrigin, passkeyRPID)
	a.userHandle = e.userID.Bytes()
	reg, err := e.uc.BeginPasskeyRegistration(e.ctx(), e.userID, factorPass)
	require.NoError(t, err)
	e.uc.SetSecondFactorCipher(nil)
	_, _, err = e.uc.FinishPasskeyRegistration(e.ctx(), e.userID, reg.CeremonyID, "Laptop", a.create(reg.Options))
	require.Error(t, err)
	require.Zero(t, e.count(`SELECT count(*) FROM user_passkeys WHERE user_id = $1`))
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
