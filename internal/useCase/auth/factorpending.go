package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog/log"

	"github.com/cybericebox/backend/pkg/err"

	"github.com/cybericebox/backend/internal/delivery/repository/secondFactorRepo"
	"github.com/cybericebox/backend/internal/model"
	dispatchModel "github.com/cybericebox/backend/internal/model/notification/dispatch"
	notificationTypes "github.com/cybericebox/backend/internal/model/notification/types"
	notificationPayloads "github.com/cybericebox/backend/internal/model/notification/types/payloads"
	passkeyModel "github.com/cybericebox/backend/internal/model/passkey"
	secondFactorModel "github.com/cybericebox/backend/internal/model/secondFactor"
)

// The first second factor of a platform super administrator is confirmed out of band: after the person proved the
// factor (the authenticator code, the passkey) it is held pending (second_factor_pending), and a one-time link goes to
// the address of the account. Only following the link, on the same session, activates the factor and issues the
// recovery codes; until then the account is still held at enrolment. Every other factor is activated at once.

// confirmURLPath is the page of the ID site that applies the link (POST /auth/second-factor/confirm).
const confirmURLPath = "/confirm-second-factor/?token="

type pendingTOTPPayload struct {
	// Sealed is the sealed authenticator secret the code was proven against; Step is the time step of that code.
	Sealed string
	Step   int64
}

type pendingPasskeyPayload struct {
	ID             uuid.UUID
	CredentialID   []byte
	PublicKey      []byte
	SignCount      uint32
	AAGUID         []byte
	Transports     []string
	BackupEligible bool
	BackupState    bool
	Name           string
	CreatedAt      time.Time
}

// ConfirmedFactor is the result of the mailbox confirmation.
type ConfirmedFactor struct {
	// Kind is secondFactorModel.PendingTOTP or PendingPasskey.
	Kind string
	// RecoveryCodes are shown once; empty when the account had a factor already.
	RecoveryCodes []string
}

func newConfirmToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", model.ErrPlatform.WithError(err).WithMessage("Failed to generate the confirmation token").Err()
	}
	return hex.EncodeToString(buf), nil
}

// needsMailboxConfirmation reports that the factor being added is the first one of a platform super administrator.
// Without mail it fails loudly: a first factor that cannot be confirmed from the mailbox must not be activated.
func (u *AuthUseCase) needsMailboxConfirmation(ctx context.Context, userID uuid.UUID, factorsBefore int) (bool, error) {
	if factorsBefore != 0 {
		return false, nil
	}
	super, err := u.isSuperAdmin(ctx, userID)
	if err != nil || !super {
		return false, err
	}
	if u.notifier == nil {
		return false, model.ErrPlatform.WithMessage("The second factor of a super administrator needs mail to confirm it").Err()
	}
	return true, nil
}

// holdFirstFactor stores the pending factor in the transaction of the enrolment and returns the token of its link.
func (u *AuthUseCase) holdFirstFactor(ctx context.Context, tx factorTx, userID uuid.UUID, kind string, payload any) (string, error) {
	sessionID, err := currentSession(ctx)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", model.ErrPlatform.WithError(err).WithMessage("Failed to encode the pending factor").Err()
	}
	token, err := newConfirmToken()
	if err != nil {
		return "", err
	}
	now := time.Now()
	// The mail budget is the person's, not the row's: a restart while the older pending factor lives carries its
	// counter and last-mail time over, so starting again does not buy more mails.
	held, err := tx.factors.PutPending(ctx, secondFactorRepo.Pending{
		UserID: userID, SessionID: sessionID, Kind: kind, Payload: raw, TokenHash: hashTemporalCode(token),
		ExpiresAt: now.Add(secondFactorModel.SecondFactorConfirmTTL),
	}, now, now.Add(-secondFactorModel.ConfirmResendInterval), secondFactorModel.ConfirmMaxSends)
	if err != nil {
		return "", model.ErrPlatform.WithError(err).WithMessage("Failed to hold the factor for confirmation").Err()
	}
	if !held {
		return "", u.restartRefused(ctx, tx, userID, now)
	}
	counted, err := tx.factors.CountStart(ctx, userID, now, secondFactorModel.ConfirmStartsWindow, secondFactorModel.ConfirmMaxStarts)
	if err != nil {
		return "", model.ErrPlatform.WithError(err).WithMessage("Failed to count the start of the enrolment").Err()
	}
	if !counted {
		opened, found, sErr := tx.factors.StartsWindowOpened(ctx, userID)
		if sErr != nil || !found {
			return "", model.ErrPlatform.WithError(sErr).WithMessage("Failed to read the starts of the enrolment").Err()
		}
		return "", mailLimit(opened.Add(secondFactorModel.ConfirmStartsWindow).Sub(now))
	}
	return token, nil
}

// mailLimit is the answer once the confirmation mails of the person are used up; wait is when a new setup may start.
func mailLimit(wait time.Duration) error {
	seconds := max(int64(math.Ceil(wait.Seconds())), 1)
	return secondFactorModel.ErrSecondFactorMailLimit.WithDetail(err.DetailRetryAfterSeconds, seconds).Err()
}

// restartRefused explains why the enrolment could not be held: the last mail went less than the resend interval ago
// (a short wait), or the mails of the still living pending factor are used up (wait for its link to expire).
func (u *AuthUseCase) restartRefused(ctx context.Context, tx factorTx, userID uuid.UUID, now time.Time) error {
	old, found, err := tx.factors.GetPending(ctx, userID)
	if err != nil || !found {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to read the pending factor").Err()
	}
	if old.Sends >= secondFactorModel.ConfirmMaxSends {
		return mailLimit(old.ExpiresAt.Sub(now))
	}
	return tooManyRequests(old.LastSentAt.Add(secondFactorModel.ConfirmResendInterval).Sub(now))
}

// sendConfirmation mails the link; the mail goes whatever the notification preferences say.
func (u *AuthUseCase) sendConfirmation(ctx context.Context, userID uuid.UUID, token string) error {
	user, err := u.users.GetByID(ctx, userID)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get user").Err()
	}
	if err = u.notifier.Notify(ctx, userID, notificationPayloads.SecondFactorConfirmationPayload{
		Name:       user.FirstName,
		ConfirmURL: u.cfg.Hosts.IDURL(confirmURLPath + token),
		Minutes:    strconv.Itoa(int(secondFactorModel.SecondFactorConfirmTTL / time.Minute)),
	}, dispatchModel.WithOverrideChannels(notificationTypes.NotificationChannelEmail)); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to send the confirmation mail").Err()
	}
	u.journal(ctx, secondFactorModel.ActionConfirmationSent, userID, "")
	return nil
}

// mailPending mails the link of a just held first factor and returns what the client shows of it.
func (u *AuthUseCase) mailPending(ctx context.Context, userID uuid.UUID, token string) (*secondFactorModel.Pending, error) {
	if err := u.sendConfirmation(ctx, userID, token); err != nil {
		return nil, err
	}
	p, found, err := u.pendingOfSession(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, secondFactorModel.ErrSecondFactorNoPending.Err()
	}
	return u.pendingView(ctx, userID, p)
}

// pendingView is what the client shows of the pending factor of this session.
func (u *AuthUseCase) pendingView(ctx context.Context, userID uuid.UUID, p secondFactorRepo.Pending) (*secondFactorModel.Pending, error) {
	user, err := u.users.GetByID(ctx, userID)
	if err != nil {
		return nil, model.ErrPlatform.WithError(err).WithMessage("Failed to get user").Err()
	}
	view := &secondFactorModel.Pending{Kind: p.Kind, Email: maskEmail(user.Email), ExpiresAt: p.ExpiresAt}
	if p.Sends < secondFactorModel.ConfirmMaxSends {
		view.ResendAvailableAt = p.LastSentAt.Add(secondFactorModel.ConfirmResendInterval)
	}
	return view, nil
}

// pendingOfSession returns the pending factor of the person when it belongs to the current session.
func (u *AuthUseCase) pendingOfSession(ctx context.Context, userID uuid.UUID) (secondFactorRepo.Pending, bool, error) {
	sessionID, err := currentSession(ctx)
	if err != nil {
		return secondFactorRepo.Pending{}, false, err
	}
	p, found, err := u.factors.GetPending(ctx, userID)
	if err != nil {
		return p, false, model.ErrPlatform.WithError(err).WithMessage("Failed to read the pending factor").Err()
	}
	return p, found && p.SessionID == sessionID, nil
}

// ConfirmSecondFactor applies the link of the confirmation mail: the pending first factor of this session becomes a
// factor and the recovery codes are issued (shown once). The link works once, for the session that started the
// enrolment, and while it lives (SecondFactorConfirmTTL).
func (u *AuthUseCase) ConfirmSecondFactor(ctx context.Context, userID uuid.UUID, token string) (ConfirmedFactor, error) {
	if err := u.requireFactorCipher(); err != nil {
		return ConfirmedFactor{}, err
	}
	sessionID, err := currentSession(ctx)
	if err != nil {
		return ConfirmedFactor{}, err
	}
	invalid := func(why string) error {
		return secondFactorModel.ErrSecondFactorConfirmInvalid.WithError(errors.New(why)).Err()
	}
	if !validTemporalCode(token) {
		return ConfirmedFactor{}, invalid("confirm: malformed token")
	}
	hash := hashTemporalCode(token)
	p, found, err := u.pendingOfSession(ctx, userID)
	if err != nil {
		return ConfirmedFactor{}, err
	}
	if !found || subtle.ConstantTimeCompare([]byte(p.TokenHash), []byte(hash)) != 1 {
		return ConfirmedFactor{}, invalid("confirm: no such pending factor for this session and token")
	}
	if time.Now().After(p.ExpiresAt) {
		return ConfirmedFactor{}, secondFactorModel.ErrSecondFactorConfirmExpired.Err()
	}
	var out ConfirmedFactor
	var action secondFactorModel.JournalAction
	var reason string
	err = u.inFactorChange(ctx, userID, func(ctx context.Context, tx factorTx) error {
		now := time.Now()
		claimed, ok, cErr := tx.factors.ClaimPending(ctx, userID, sessionID, hash, now)
		if cErr != nil {
			return model.ErrPlatform.WithError(cErr).WithMessage("Failed to claim the pending factor").Err()
		}
		if !ok {
			return invalid("confirm: pending factor claimed or expired meanwhile")
		}
		n, cErr := countFactors(ctx, tx.factors, userID)
		if cErr != nil {
			return cErr
		}
		out.Kind = claimed.Kind
		switch claimed.Kind {
		case secondFactorModel.PendingTOTP:
			var pl pendingTOTPPayload
			if cErr = json.Unmarshal(claimed.Payload, &pl); cErr != nil {
				return model.ErrPlatform.WithError(cErr).WithMessage("Failed to read the pending authenticator").Err()
			}
			confirmed, cErr := tx.factors.Confirm(ctx, userID, pl.Sealed, pl.Step, now)
			if cErr != nil {
				return model.ErrPlatform.WithError(cErr).WithMessage("Failed to confirm the authenticator").Err()
			}
			if !confirmed {
				return secondFactorModel.ErrTOTPEnrolmentExpired.WithError(errors.New("totp setup changed meanwhile")).Err()
			}
			action = secondFactorModel.ActionTOTPEnrolled
		case secondFactorModel.PendingPasskey:
			var pl pendingPasskeyPayload
			if cErr = json.Unmarshal(claimed.Payload, &pl); cErr != nil {
				return model.ErrPlatform.WithError(cErr).WithMessage("Failed to read the pending passkey").Err()
			}
			if cErr = u.insertPendingPasskey(ctx, tx, userID, pl); cErr != nil {
				return cErr
			}
			action, reason = secondFactorModel.ActionPasskeyAdded, pl.ID.String()
		default:
			return invalid("confirm: unknown pending kind")
		}
		if n == 0 {
			if out.RecoveryCodes, cErr = u.issueRecoveryCodes(ctx, tx.factors, userID); cErr != nil {
				return cErr
			}
		}
		// The journal entry commits with the factor: no factor without its trace.
		if cErr = tx.journal.RecordFactorEvent(ctx, secondFactorModel.JournalEvent{
			Action: action, UserID: userID, At: now, Reason: reason,
		}); cErr != nil {
			return model.ErrPlatform.WithError(cErr).WithMessage("Failed to journal the confirmed factor").Err()
		}
		return afterFactorChange(ctx, tx, userID)
	})
	if err != nil {
		return ConfirmedFactor{}, err
	}
	u.noticeFactorChange(ctx, userID, factorAdded)
	return out, nil
}

func (u *AuthUseCase) insertPendingPasskey(ctx context.Context, tx factorTx, userID uuid.UUID, pl pendingPasskeyPayload) error {
	_, within, err := tx.passkeys.Create(ctx, passkeyModel.Passkey{
		ID: pl.ID, UserID: userID, CredentialID: pl.CredentialID, PublicKey: pl.PublicKey, SignCount: pl.SignCount,
		AAGUID: pl.AAGUID, Transports: pl.Transports, UserVerified: true, BackupEligible: pl.BackupEligible,
		BackupState: pl.BackupState, Name: pl.Name, CreatedAt: pl.CreatedAt,
	}, passkeyModel.MaxPerUser)
	if err != nil {
		if pgErr, isPg := errors.AsType[*pgconn.PgError](err); isPg && pgErr.Code == pgerrcode.UniqueViolation {
			return passkeyModel.ErrPasskeyRegistrationFailed.
				WithError(errors.New("passkey confirmation: credential is already registered")).Err()
		}
		return model.ErrPlatform.WithError(err).WithMessage("Failed to store passkey").Err()
	}
	if !within {
		return passkeyModel.ErrPasskeyLimit.Err()
	}
	return nil
}

// ResendSecondFactorConfirmation mails a new link for the pending factor of this session (the old link stops working).
// At least ConfirmResendInterval apart and at most ConfirmMaxSends mails per pending factor, counted in the database
// so the limit holds across replicas.
func (u *AuthUseCase) ResendSecondFactorConfirmation(ctx context.Context, userID uuid.UUID) (*secondFactorModel.Pending, error) {
	sessionID, err := currentSession(ctx)
	if err != nil {
		return nil, err
	}
	p, found, err := u.pendingOfSession(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, secondFactorModel.ErrSecondFactorNoPending.Err()
	}
	now := time.Now()
	if p.Sends >= secondFactorModel.ConfirmMaxSends {
		return nil, mailLimit(max(time.Until(p.ExpiresAt), secondFactorModel.ConfirmResendInterval))
	}
	if wait := p.LastSentAt.Add(secondFactorModel.ConfirmResendInterval).Sub(now); wait > 0 {
		return nil, tooManyRequests(wait)
	}
	token, err := newConfirmToken()
	if err != nil {
		return nil, err
	}
	renewed, err := u.factors.RenewPending(ctx, userID, sessionID, hashTemporalCode(token),
		now.Add(secondFactorModel.SecondFactorConfirmTTL), now, now.Add(-secondFactorModel.ConfirmResendInterval),
		secondFactorModel.ConfirmMaxSends)
	if err != nil {
		return nil, model.ErrPlatform.WithError(err).WithMessage("Failed to renew the pending factor").Err()
	}
	if !renewed {
		// A parallel resend won, or the limit was reached meanwhile.
		if again, found, gErr := u.factors.GetPending(ctx, userID); gErr == nil && found && again.Sends >= secondFactorModel.ConfirmMaxSends {
			return nil, mailLimit(max(time.Until(again.ExpiresAt), secondFactorModel.ConfirmResendInterval))
		}
		return nil, tooManyRequests(secondFactorModel.ConfirmResendInterval)
	}
	return u.mailPending(ctx, userID, token)
}

type factorChange int

const (
	factorAdded factorChange = iota
	factorRemoved
	factorReset
)

// noticeFactorChange mails the account about a change of its second factors, whatever the notification preferences
// say. Best effort: the change already happened.
func (u *AuthUseCase) noticeFactorChange(ctx context.Context, userID uuid.UUID, change factorChange) {
	if u.notifier == nil {
		return
	}
	user, err := u.users.GetByID(ctx, userID)
	if err != nil {
		log.Warn().Err(err).Str("user_id", userID.String()).Msg("Failed to load the account for a second-factor notice")
		return
	}
	url := u.cfg.Hosts.IDURL("/profile/")
	var payload notificationTypes.NotificationPayload
	switch change {
	case factorAdded:
		payload = notificationPayloads.SecondFactorAddedPayload{Name: user.FirstName, SecurityURL: url}
	case factorRemoved:
		payload = notificationPayloads.SecondFactorRemovedPayload{Name: user.FirstName, SecurityURL: url}
	default:
		payload = notificationPayloads.SecondFactorResetPayload{Name: user.FirstName, SecurityURL: url}
	}
	if err = u.notifier.Notify(ctx, userID, payload,
		dispatchModel.WithOverrideChannels(notificationTypes.NotificationChannelEmail)); err != nil {
		log.Error().Err(err).Str("user_id", userID.String()).Msg("Failed to send a second-factor notice")
	}
}
