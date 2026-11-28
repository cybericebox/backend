package auth_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybericebox/backend/internal/config"
	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	"github.com/cybericebox/backend/internal/delivery/repository/secondFactorRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/sessionRepo"
	authModel "github.com/cybericebox/backend/internal/model/auth"
	notificationTypes "github.com/cybericebox/backend/internal/model/notification/types"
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
		Notifier: e.mail,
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
	_, err := e.db.Pool.Exec(context.Background(), `ALTER TABLE factor_journal ADD CONSTRAINT factor_journal_closed CHECK (false) NOT VALID`)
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
	_, _, _, err = e.uc.FinishPasskeyRegistration(e.ctx(), e.userID, reg.CeremonyID, "Laptop", a.create(reg.Options))
	require.Error(t, err)
	require.Zero(t, e.count(`SELECT count(*) FROM user_passkeys WHERE user_id = $1`))
}

// types lists the notification types the spy saw, in order.
func (m *mailSpy) types() []notificationTypes.NotificationType {
	out := make([]notificationTypes.NotificationType, 0, len(m.all))
	for _, n := range m.all {
		out = append(out, n.NotificationType())
	}
	return out
}

// startTOTP begins an authenticator setup and proves its first code; for a super administrator the factor is held.
func (e *factorEnv) startTOTP(ctx context.Context) (auth.TOTPEnrolment, []string, *secondFactorModel.Pending, error) {
	e.t.Helper()
	enrolment, err := e.uc.BeginTOTPEnrolment(ctx, e.userID, factorPass)
	require.NoError(e.t, err)
	codes, pending, err := e.uc.FinishTOTPEnrolment(ctx, e.userID, code(e.t, enrolment, 0))
	return enrolment, codes, pending, err
}

// otherSession is the context of a second session of the same person.
func (e *factorEnv) otherSession() context.Context {
	e.t.Helper()
	s, err := sessionRepo.New(e.db.Queries).Create(context.Background(), authModel.NewSession(e.userID, authModel.SessionMetadata{}, time.Hour, time.Now()))
	require.NoError(e.t, err)
	return rbac.ContextWithCurrentUserSession(context.Background(), rbac.Claims{
		UserID: e.userID, SessionID: s.ID, Role: rbac.RoleSuperAdmin, SignedInAt: time.Now(),
	})
}

// The first factor of a super administrator is held until the link of the mail is followed; only then it counts and the
// recovery codes are issued, and the link works once.
func TestFirstFactorOfASuperAdminWaitsForTheMailboxLink(t *testing.T) {
	e := newFactorEnv(t, true)
	e.makeSuperAdmin()
	ctx := e.ctx()

	_, codes, pending, err := e.startTOTP(ctx)
	require.NoError(t, err)
	require.Empty(t, codes, "no recovery codes before the confirmation")
	require.NotNil(t, pending)
	require.Equal(t, secondFactorModel.PendingTOTP, pending.Kind)
	require.Equal(t, "a***@example.test", pending.Email)
	require.Contains(t, e.mail.types(), notificationTypes.NotificationTypeSecondFactorConfirmation)
	require.Equal(t, []notificationTypes.NotificationChannel{notificationTypes.NotificationChannelEmail}, e.mail.forced, "the mail ignores the preferences")

	has, err := e.uc.HasSecondFactor(context.Background(), e.userID)
	require.NoError(t, err)
	require.False(t, has, "held, not active")
	required, err := e.uc.EnrolmentRequired(context.Background(), e.claims(rbac.RoleSuperAdmin))
	require.NoError(t, err)
	require.True(t, required, "the gate still blocks")
	status, err := e.uc.SecondFactorStatus(rbac.ContextWithCurrentUserSession(context.Background(), e.claims(rbac.RoleSuperAdmin)), e.userID)
	require.NoError(t, err)
	require.NotNil(t, status.Pending)
	require.True(t, status.HasPassword)
	require.Zero(t, e.count(`SELECT count(*) FROM user_recovery_codes WHERE user_id = $1`))

	token := e.mailedToken()
	confirmed, err := e.uc.ConfirmSecondFactor(ctx, e.userID, token)
	require.NoError(t, err)
	require.Equal(t, secondFactorModel.PendingTOTP, confirmed.Kind)
	require.Len(t, confirmed.RecoveryCodes, secondFactorModel.RecoveryCodeCount)
	has, err = e.uc.HasSecondFactor(context.Background(), e.userID)
	require.NoError(t, err)
	require.True(t, has)
	required, err = e.uc.EnrolmentRequired(context.Background(), e.claims(rbac.RoleSuperAdmin))
	require.NoError(t, err)
	require.False(t, required)
	require.Contains(t, e.mail.types(), notificationTypes.NotificationTypeSecondFactorAdded)
	require.Zero(t, e.count(`SELECT count(*) FROM second_factor_pending WHERE user_id = $1`))

	_, err = e.uc.ConfirmSecondFactor(ctx, e.userID, token)
	wantErr(t, err, secondFactorModel.ErrSecondFactorConfirmInvalid)
}

// The link is bound to the session, the token and its lifetime.
func TestMailboxLinkIsBoundToSessionTokenAndTime(t *testing.T) {
	e := newFactorEnv(t, true)
	e.makeSuperAdmin()
	_, _, _, err := e.startTOTP(e.ctx())
	require.NoError(t, err)
	token := e.mailedToken()

	_, err = e.uc.ConfirmSecondFactor(e.otherSession(), e.userID, token)
	wantErr(t, err, secondFactorModel.ErrSecondFactorConfirmInvalid)
	_, err = e.uc.ConfirmSecondFactor(e.ctx(), e.userID, strings.Repeat("0", len(token)))
	wantErr(t, err, secondFactorModel.ErrSecondFactorConfirmInvalid)
	_, err = e.uc.ConfirmSecondFactor(e.ctx(), e.userID, "short")
	wantErr(t, err, secondFactorModel.ErrSecondFactorConfirmInvalid)

	_, err = e.db.Pool.Exec(context.Background(), `UPDATE second_factor_pending SET expires_at = now() - interval '1 minute' WHERE user_id = $1`, e.userID)
	require.NoError(t, err)
	_, err = e.uc.ConfirmSecondFactor(e.ctx(), e.userID, token)
	wantErr(t, err, secondFactorModel.ErrSecondFactorConfirmExpired)
	has, err := e.uc.HasSecondFactor(context.Background(), e.userID)
	require.NoError(t, err)
	require.False(t, has)
}

// A new link replaces the old one; the mails are spaced and limited in the database.
func TestMailboxLinkResendIsSpacedAndLimited(t *testing.T) {
	e := newFactorEnv(t, true)
	e.makeSuperAdmin()
	ctx := e.ctx()
	_, _, _, err := e.startTOTP(ctx)
	require.NoError(t, err)
	first := e.mailedToken()

	_, err = e.uc.ResendSecondFactorConfirmation(ctx, e.userID)
	wantErr(t, err, authModel.ErrAuthTooManyRequests)

	_, err = e.uc.ResendSecondFactorConfirmation(e.otherSession(), e.userID)
	wantErr(t, err, secondFactorModel.ErrSecondFactorNoPending)

	back := func() {
		_, bErr := e.db.Pool.Exec(context.Background(), `UPDATE second_factor_pending SET last_sent_at = now() - interval '2 minutes' WHERE user_id = $1`, e.userID)
		require.NoError(t, bErr)
	}
	back()
	view, err := e.uc.ResendSecondFactorConfirmation(ctx, e.userID)
	require.NoError(t, err)
	require.NotNil(t, view)
	second := e.mailedToken()
	require.NotEqual(t, first, second)
	_, err = e.uc.ConfirmSecondFactor(ctx, e.userID, first)
	wantErr(t, err, secondFactorModel.ErrSecondFactorConfirmInvalid)

	for range secondFactorModel.ConfirmMaxSends {
		back()
		if _, err = e.uc.ResendSecondFactorConfirmation(ctx, e.userID); err != nil {
			break
		}
	}
	wantErr(t, err, secondFactorModel.ErrSecondFactorMailLimit)
	require.Equal(t, secondFactorModel.ConfirmMaxSends, e.count(`SELECT sends FROM second_factor_pending WHERE user_id = $1`))
}

func (e *factorEnv) exec(sql string) {
	e.t.Helper()
	_, err := e.db.Pool.Exec(context.Background(), sql, e.userID)
	require.NoError(e.t, err)
}

// Starting the enrolment again does not buy more mails: the counter and the time of the last mail belong to the person
// and carry over while the pending factor has not expired; only an expired one starts the count again.
func TestRestartingTheEnrolmentKeepsTheMailBudget(t *testing.T) {
	e := newFactorEnv(t, true)
	e.makeSuperAdmin()
	ctx := e.ctx()
	_, _, _, err := e.startTOTP(ctx)
	require.NoError(t, err)

	// Right after the first mail: a short wait, nothing replaced.
	first := e.mailedToken()
	_, _, _, err = e.startTOTP(ctx)
	wantErr(t, err, authModel.ErrAuthTooManyRequests)
	require.Equal(t, 1, e.count(`SELECT sends FROM second_factor_pending WHERE user_id = $1`))

	// Spaced restarts count one mail each, up to the limit.
	for want := 2; want <= secondFactorModel.ConfirmMaxSends; want++ {
		e.exec(`UPDATE second_factor_pending SET last_sent_at = now() - interval '2 minutes' WHERE user_id = $1`)
		_, _, _, err = e.startTOTP(ctx)
		require.NoError(t, err)
		require.Equal(t, want, e.count(`SELECT sends FROM second_factor_pending WHERE user_id = $1`))
	}
	require.NotEqual(t, first, e.mailedToken())
	mails := len(e.mail.types())

	// The limit holds against a restart too, with the distinct error and a wait until the link expires.
	e.exec(`UPDATE second_factor_pending SET last_sent_at = now() - interval '2 minutes' WHERE user_id = $1`)
	_, _, _, err = e.startTOTP(ctx)
	wantErr(t, err, secondFactorModel.ErrSecondFactorMailLimit)
	require.Equal(t, secondFactorModel.ConfirmMaxSends, e.count(`SELECT sends FROM second_factor_pending WHERE user_id = $1`))
	require.Len(t, e.mail.types(), mails, "no mail went")

	// Once the pending factor expired (and the hour of starts ended), a new setup starts counting again.
	e.exec(`UPDATE second_factor_pending SET expires_at = now() - interval '1 minute' WHERE user_id = $1`)
	e.exec(`UPDATE second_factor_starts SET window_start = now() - interval '2 hours' WHERE user_id = $1`)
	_, _, _, err = e.startTOTP(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, e.count(`SELECT sends FROM second_factor_pending WHERE user_id = $1`))
}

// At most ConfirmMaxStarts enrolments may be started per hour whatever happens to the pending factor in between
// (confirmed, expired, replaced); the count outlives the row and a new hour starts a new count.
func TestEnrolmentStartsAreCappedPerHour(t *testing.T) {
	e := newFactorEnv(t, true)
	e.makeSuperAdmin()
	ctx := e.ctx()
	for range secondFactorModel.ConfirmMaxStarts {
		_, _, _, err := e.startTOTP(ctx)
		require.NoError(t, err)
		e.exec(`DELETE FROM second_factor_pending WHERE user_id = $1`)
	}
	_, _, _, err := e.startTOTP(ctx)
	wantErr(t, err, secondFactorModel.ErrSecondFactorMailLimit)
	require.Zero(t, e.count(`SELECT count(*) FROM second_factor_pending WHERE user_id = $1`), "the refused start left nothing behind")
	require.Equal(t, secondFactorModel.ConfirmMaxStarts, e.count(`SELECT starts FROM second_factor_starts WHERE user_id = $1`))

	e.exec(`UPDATE second_factor_starts SET window_start = now() - interval '61 minutes' WHERE user_id = $1`)
	_, _, _, err = e.startTOTP(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, e.count(`SELECT starts FROM second_factor_starts WHERE user_id = $1`))
}

// The journal row of the confirmation commits with the factor; when it cannot be written the confirmation fails and
// the factor stays pending.
func TestConfirmationFailsWhenItsJournalRowCannotBeWritten(t *testing.T) {
	e := newFactorEnv(t, true)
	e.makeSuperAdmin()
	ctx := e.ctx()
	_, _, _, err := e.startTOTP(ctx)
	require.NoError(t, err)
	token := e.mailedToken()
	_, err = e.db.Pool.Exec(context.Background(), `ALTER TABLE factor_journal ADD CONSTRAINT factor_journal_closed CHECK (false) NOT VALID`)
	require.NoError(t, err)

	_, err = e.uc.ConfirmSecondFactor(ctx, e.userID, token)
	require.Error(t, err)
	has, err := e.uc.HasSecondFactor(context.Background(), e.userID)
	require.NoError(t, err)
	require.False(t, has, "no factor without its journal row")
	require.Equal(t, 1, e.count(`SELECT count(*) FROM second_factor_pending WHERE user_id = $1`), "the link is not spent")
}

// A passkey as the first factor of a super administrator is stored only when the link is followed.
func TestFirstPasskeyOfASuperAdminWaitsForTheMailboxLink(t *testing.T) {
	e := newFactorEnv(t, true)
	e.makeSuperAdmin()
	a := newSoftAuthenticator(t, passkeyOrigin, passkeyRPID)
	a.userHandle = e.userID.Bytes()
	reg, err := e.uc.BeginPasskeyRegistration(e.ctx(), e.userID, factorPass)
	require.NoError(t, err)
	key, codes, pending, err := e.uc.FinishPasskeyRegistration(e.ctx(), e.userID, reg.CeremonyID, "Laptop", a.create(reg.Options))
	require.NoError(t, err)
	require.NotNil(t, pending)
	require.Equal(t, secondFactorModel.PendingPasskey, pending.Kind)
	require.Empty(t, codes)
	require.Zero(t, e.count(`SELECT count(*) FROM user_passkeys WHERE user_id = $1`))

	confirmed := e.followMailedLink(e.ctx())
	require.Equal(t, secondFactorModel.PendingPasskey, confirmed.Kind)
	require.Len(t, confirmed.RecoveryCodes, secondFactorModel.RecoveryCodeCount)
	require.Equal(t, 1, e.count(`SELECT count(*) FROM user_passkeys WHERE user_id = $1`))
	var stored int
	require.NoError(t, e.db.Pool.QueryRow(context.Background(), `SELECT count(*) FROM user_passkeys WHERE id = $1`, key.ID).Scan(&stored))
	require.Equal(t, 1, stored, "the key keeps the id it was shown with")
}

// An account that is no super administrator keeps the immediate flow, and every change is mailed to it.
func TestOrdinaryAccountActivatesAtOnceAndEveryChangeIsMailed(t *testing.T) {
	e := newFactorEnv(t, true)
	enrolment, codes, pending, err := e.startTOTP(e.ctx())
	require.NoError(t, err)
	require.Nil(t, pending)
	require.Len(t, codes, secondFactorModel.RecoveryCodeCount)
	require.Equal(t, []notificationTypes.NotificationType{notificationTypes.NotificationTypeSecondFactorAdded}, e.mail.types())

	require.NoError(t, e.totpStepUp(enrolment, 1))
	a, _ := e.addPasskey(e.signedIn(0))
	require.NoError(t, e.passkeyStepUp(a))
	require.NoError(t, e.uc.RemoveTOTP(e.ctx(), e.userID))
	require.Equal(t, []notificationTypes.NotificationType{
		notificationTypes.NotificationTypeSecondFactorAdded,
		notificationTypes.NotificationTypeSecondFactorAdded,
		notificationTypes.NotificationTypeSecondFactorRemoved,
	}, e.mail.types())
}

// Break-glass drops a pending factor and mails the reset notice.
func TestBreakGlassDropsThePendingFactorAndMailsTheOwner(t *testing.T) {
	e := newFactorEnv(t, true)
	e.makeSuperAdmin()
	_, _, _, err := e.startTOTP(e.ctx())
	require.NoError(t, err)
	require.NoError(t, e.breakGlassUC().ResetSuperAdminSecondFactor(context.Background()))
	require.Zero(t, e.count(`SELECT count(*) FROM second_factor_pending WHERE user_id = $1`))
	types := e.mail.types()
	require.Equal(t, notificationTypes.NotificationTypeSecondFactorReset, types[len(types)-1])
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
