package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/gofrs/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog/log"

	"github.com/cybericebox/backend/internal/config"
	repositoryTools "github.com/cybericebox/backend/internal/delivery/repository/tools"
	"github.com/cybericebox/backend/internal/model"
	authModel "github.com/cybericebox/backend/internal/model/auth"
	"github.com/cybericebox/backend/internal/model/errorJournal"
	passkeyModel "github.com/cybericebox/backend/internal/model/passkey"
	"github.com/cybericebox/backend/internal/model/rbac"
	secondFactorModel "github.com/cybericebox/backend/internal/model/secondFactor"
	temporalCodeModel "github.com/cybericebox/backend/internal/model/temporalCode"
	userModel "github.com/cybericebox/backend/internal/model/user"
	"github.com/cybericebox/backend/pkg/tools"
)

// passkeyCeremonyTTL is how long the server keeps the challenge of a passkey ceremony: the person has this
// long to answer the authenticator prompt.
const passkeyCeremonyTTL = 5 * time.Minute

// relyingPartyName is the name authenticators show for the platform (the brand never wraps: non-breaking spaces).
const relyingPartyName = "Cyber ICE Box"

// PasskeyCeremony is what the browser needs to start a ceremony: the one-time id of the server half and the
// WebAuthn options (the JSON of PublicKeyCredentialCreationOptions / RequestOptions, wrapped as {"publicKey":...}).
type PasskeyCeremony struct {
	CeremonyID string
	Options    json.RawMessage
}

// newWebAuthn builds the relying party from the single DOMAIN (hosts.Root is DOMAIN): the RP ID is the platform domain itself (not a
// wider registrable domain, so no sibling site can use the keys) and the only origin that may ask for a ceremony
// is the sign-in site. Registration needs a discoverable key with user verification, no attestation.
func newWebAuthn(hosts config.HostsConfig) (*webauthn.WebAuthn, error) {
	if hosts.Root == "" || hosts.ID == "" {
		return nil, errors.New("hosts are not resolved")
	}
	required := true
	return webauthn.New(&webauthn.Config{
		RPID:                  hosts.Root,
		RPDisplayName:         relyingPartyName,
		RPOrigins:             []string{hosts.IDURL("")},
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			RequireResidentKey: &required,
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			UserVerification:   protocol.VerificationRequired,
		},
		Timeouts: webauthn.TimeoutsConfig{
			Login: webauthn.TimeoutConfig{
				Enforce:    true,
				Timeout:    passkeyCeremonyTTL,
				TimeoutUVD: passkeyCeremonyTTL,
			},
			Registration: webauthn.TimeoutConfig{
				Enforce:    true,
				Timeout:    passkeyCeremonyTTL,
				TimeoutUVD: passkeyCeremonyTTL,
			},
		},
	})
}

// passkeyUser adapts an account to the WebAuthn library. The user handle is the account id: an opaque random
// UUID that carries nothing about the person.
type passkeyUser struct {
	user  userModel.User
	creds []webauthn.Credential
}

func (p passkeyUser) WebAuthnID() []byte                         { return p.user.ID.Bytes() }
func (p passkeyUser) WebAuthnName() string                       { return p.user.Email }
func (p passkeyUser) WebAuthnCredentials() []webauthn.Credential { return p.creds }
func (p passkeyUser) WebAuthnDisplayName() string {
	if name := p.user.FirstName + " " + p.user.LastName; len(name) > 1 {
		return name
	}
	return p.user.Email
}

func toCredential(p passkeyModel.Passkey) webauthn.Credential {
	flags := protocol.FlagUserPresent
	if p.UserVerified {
		flags |= protocol.FlagUserVerified
	}
	if p.BackupEligible {
		flags |= protocol.FlagBackupEligible
	}
	if p.BackupState {
		flags |= protocol.FlagBackupState
	}
	transports := make([]protocol.AuthenticatorTransport, 0, len(p.Transports))
	for _, t := range p.Transports {
		transports = append(transports, protocol.AuthenticatorTransport(t))
	}
	return webauthn.Credential{
		ID:        p.CredentialID,
		PublicKey: p.PublicKey,
		Transport: transports,
		Flags:     webauthn.NewCredentialFlags(flags),
		Authenticator: webauthn.Authenticator{
			AAGUID:    p.AAGUID,
			SignCount: p.SignCount,
		},
	}
}

func descriptors(passkeys []passkeyModel.Passkey) []protocol.CredentialDescriptor {
	out := make([]protocol.CredentialDescriptor, 0, len(passkeys))
	for _, p := range passkeys {
		cred := toCredential(p)
		out = append(out, cred.Descriptor())
	}
	return out
}

// passkeyRegistrationCeremony is the stored server half of a registration: it belongs to one person and one
// session, so a ceremony cannot be finished by someone else or from another session.
type passkeyRegistrationCeremony struct {
	UserID    uuid.UUID
	SessionID uuid.UUID
	Session   webauthn.SessionData
}

// passkeyLoginCeremony is the stored server half of a sign-in: only the challenge, the person is not known yet.
type passkeyLoginCeremony struct {
	Session webauthn.SessionData
}

func (u *AuthUseCase) requirePasskeys() error {
	if u.webauthn == nil {
		return model.ErrPlatform.WithMessage("Passkeys are not configured").Err()
	}
	return nil
}

// createPasskeyCeremony stores the server half of a ceremony for passkeyCeremonyTTL and returns its one-time id.
func (u *AuthUseCase) createPasskeyCeremony(
	ctx context.Context,
	codeType int32,
	data any,
) (string, error) {
	return u.createTemporalCodeTTL(ctx, codeType, data, passkeyCeremonyTTL)
}

// consumePasskeyCeremony claims the stored server half once. Unknown, used, expired and mistyped ids look the
// same to the caller; a database failure stays a platform error.
func (u *AuthUseCase) consumePasskeyCeremony(
	ctx context.Context,
	id string,
	codeType int32,
	into any,
) error {
	data, err := u.consumeTemporalCode(ctx, id, codeType)
	if err != nil {
		if errors.Is(err, temporalCodeModel.ErrTemporalCodeInvalidCode.Err()) ||
			errors.Is(err, temporalCodeModel.ErrTemporalCodeExpired.Err()) {
			return passkeyModel.ErrPasskeyCeremonyInvalid.WithError(err).Err()
		}
		return err
	}
	if err = json.Unmarshal(data, into); err != nil {
		return passkeyModel.ErrPasskeyCeremonyInvalid.WithError(err).Err()
	}
	return nil
}

// BeginPasskeyRegistration starts adding a passkey to the signed-in account. The owner is re-confirmed first
// (the password, or a sign-in from the last minutes for an account without one): a stolen session alone must not
// be able to plant its own key.
func (u *AuthUseCase) BeginPasskeyRegistration(
	ctx context.Context,
	userID uuid.UUID,
	currentPassword string,
) (PasskeyCeremony, error) {
	if err := u.requirePasskeys(); err != nil {
		return PasskeyCeremony{}, err
	}
	claims, ok := rbac.CurrentUserSessionFromContext(ctx)
	if !ok || claims.SessionID == uuid.Nil {
		return PasskeyCeremony{}, authModel.ErrAuthReauthRequired.Err()
	}
	// An account that has a second factor adds another one only with a step-up made with it; the first factor is
	// confirmed with the password (a recent sign-in without one).
	if err := u.confirmNewFactor(ctx, userID, currentPassword); err != nil {
		return PasskeyCeremony{}, err
	}
	user, err := u.users.GetByID(ctx, userID)
	if err != nil {
		return PasskeyCeremony{}, model.ErrPlatform.WithError(err).
			WithMessage("Failed to get user").
			Err()
	}
	existing, err := u.passkeys.ListByUser(ctx, userID)
	if err != nil {
		return PasskeyCeremony{}, model.ErrPlatform.WithError(err).
			WithMessage("Failed to list passkeys").
			Err()
	}
	if len(existing) >= passkeyModel.MaxPerUser {
		return PasskeyCeremony{}, passkeyModel.ErrPasskeyLimit.Err()
	}

	required := true
	creation, session, err := u.webauthn.BeginRegistration(
		passkeyUser{user: user},
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			RequireResidentKey: &required,
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			UserVerification:   protocol.VerificationRequired,
		}),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
		webauthn.WithExclusions(descriptors(existing)),
	)
	if err != nil {
		return PasskeyCeremony{}, model.ErrPlatform.WithError(err).
			WithMessage("Failed to begin passkey registration").
			Err()
	}
	return u.passkeyCeremonyOf(
		ctx,
		temporalCodeModel.PasskeyRegistrationCodeType,
		passkeyRegistrationCeremony{
			UserID:    userID,
			SessionID: claims.SessionID,
			Session:   *session,
		},
		creation,
	)
}

func (u *AuthUseCase) passkeyCeremonyOf(
	ctx context.Context,
	codeType int32,
	stored, options any,
) (PasskeyCeremony, error) {
	raw, err := json.Marshal(options)
	if err != nil {
		return PasskeyCeremony{}, model.ErrPlatform.WithError(err).
			WithMessage("Failed to encode passkey options").
			Err()
	}
	id, err := u.createPasskeyCeremony(ctx, codeType, stored)
	if err != nil {
		return PasskeyCeremony{}, err
	}
	return PasskeyCeremony{CeremonyID: id, Options: raw}, nil
}

// FinishPasskeyRegistration verifies the authenticator's answer (origin, RP ID hash, challenge, user
// verification) and stores the new passkey under the person-given name. When the passkey is the first second factor of
// the account (no confirmed authenticator app, no other passkey that counts) the 10 recovery codes are issued too and
// returned, shown once (the authenticator app does the same, FinishTOTPEnrolment); a further factor returns none.
func (u *AuthUseCase) FinishPasskeyRegistration(
	ctx context.Context,
	userID uuid.UUID,
	ceremonyID, name string,
	credential []byte,
) (passkeyModel.Passkey, []string, *secondFactorModel.Pending, error) {
	if err := u.requirePasskeys(); err != nil {
		return passkeyModel.Passkey{}, nil, nil, err
	}
	name, ok := passkeyModel.NormalizeName(name)
	if !ok {
		return passkeyModel.Passkey{}, nil, nil, passkeyModel.ErrPasskeyInvalidName.Err()
	}
	claims, ok := rbac.CurrentUserSessionFromContext(ctx)
	if !ok || claims.SessionID == uuid.Nil {
		return passkeyModel.Passkey{}, nil, nil, authModel.ErrAuthReauthRequired.Err()
	}

	var ceremony passkeyRegistrationCeremony
	if err := u.consumePasskeyCeremony(
		ctx,
		ceremonyID,
		temporalCodeModel.PasskeyRegistrationCodeType,
		&ceremony,
	); err != nil {
		return passkeyModel.Passkey{}, nil, nil, err
	}
	if ceremony.UserID != userID || ceremony.SessionID != claims.SessionID {
		return passkeyModel.Passkey{}, nil, nil, passkeyModel.ErrPasskeyCeremonyInvalid.
			WithError(
				errors.New("passkey registration: ceremony belongs to another person or session"),
			).Err()
	}

	user, err := u.users.GetByID(ctx, userID)
	if err != nil {
		return passkeyModel.Passkey{}, nil, nil, model.ErrPlatform.WithError(err).
			WithMessage("Failed to get user").
			Err()
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(credential)
	if err != nil {
		return passkeyModel.Passkey{}, nil, nil, passkeyModel.ErrPasskeyRegistrationFailed.WithError(err).
			Err()
	}
	created, err := u.webauthn.CreateCredential(passkeyUser{user: user}, ceremony.Session, parsed)
	if err != nil {
		return passkeyModel.Passkey{}, nil, nil, passkeyModel.ErrPasskeyRegistrationFailed.WithError(err).
			Err()
	}
	// A key that did not prove user verification is no sign-in method of its own.
	if !created.Flags.UserVerified {
		return passkeyModel.Passkey{}, nil, nil, passkeyModel.ErrPasskeyRegistrationFailed.
			WithError(errors.New("passkey registration: user verification missing")).Err()
	}

	// Recovery codes back up the first factor; without the platform key they cannot be issued, so refuse the first
	// passkey instead of enrolling it without them. (Checked by the caller's enrolment flow before the ceremony too.)
	if u.factorCipher == nil {
		return passkeyModel.Passkey{}, nil, nil, u.requireFactorCipher()
	}

	transports := make([]string, 0, len(created.Transport))
	for _, t := range created.Transport {
		transports = append(transports, string(t))
	}
	var stored passkeyModel.Passkey
	var codes []string
	var pendingToken string
	// One transaction with the account row locked: "first factor" is decided where the key is inserted, so two
	// concurrent registrations cannot both think they are first (or both skip the recovery codes).
	err = u.inFactorChange(ctx, userID, func(ctx context.Context, tx factorTx) error {
		factorsBefore, cErr := countFactors(ctx, tx.factors, userID)
		if cErr != nil {
			return cErr
		}
		firstFactor := factorsBefore == 0
		key := passkeyModel.Passkey{
			ID:             tools.NewUUIDv7(),
			UserID:         userID,
			CredentialID:   created.ID,
			PublicKey:      created.PublicKey,
			SignCount:      created.Authenticator.SignCount,
			AAGUID:         created.Authenticator.AAGUID,
			Transports:     transports,
			UserVerified:   true,
			BackupEligible: created.Flags.BackupEligible,
			BackupState:    created.Flags.BackupState,
			Name:           name,
			CreatedAt:      time.Now(),
		}
		mailbox, sErr := u.needsMailboxConfirmation(ctx, userID, factorsBefore)
		if sErr != nil {
			return sErr
		}
		if mailbox {
			// The first factor of a super administrator waits for the confirmation from the mailbox; it is stored
			// only when the link is followed.
			stored = key
			pendingToken, sErr = u.holdFirstFactor(ctx, tx, userID, secondFactorModel.PendingPasskey, pendingPasskeyPayload{
				ID: key.ID, CredentialID: key.CredentialID, PublicKey: key.PublicKey, SignCount: key.SignCount,
				AAGUID: key.AAGUID, Transports: key.Transports, BackupEligible: key.BackupEligible,
				BackupState: key.BackupState, Name: key.Name, CreatedAt: key.CreatedAt,
			})
			return sErr
		}
		var within bool
		stored, within, sErr = tx.passkeys.Create(ctx, key, passkeyModel.MaxPerUser)
		if sErr != nil {
			if pgErr, isPg := errors.AsType[*pgconn.PgError](sErr); isPg && pgErr.Code == pgerrcode.UniqueViolation {
				return passkeyModel.ErrPasskeyRegistrationFailed.
					WithError(errors.New("passkey registration: credential is already registered")).Err()
			}
			return model.ErrPlatform.WithError(sErr).WithMessage("Failed to store passkey").Err()
		}
		if !within {
			return passkeyModel.ErrPasskeyLimit.Err()
		}
		// A new factor: the step-ups made before it confirm nothing after it.
		if sErr = tx.factors.ClearStepUps(ctx, userID); sErr != nil {
			return model.ErrPlatform.WithError(sErr).WithMessage("Failed to clear the step-ups").Err()
		}
		if firstFactor && stored.UserVerified {
			if codes, sErr = u.issueRecoveryCodes(ctx, tx.factors, userID); sErr != nil {
				return sErr
			}
		}
		return nil
	})
	if err != nil {
		return passkeyModel.Passkey{}, nil, nil, err
	}
	if pendingToken != "" {
		view, hErr := u.mailPending(ctx, userID, pendingToken)
		if hErr != nil {
			return passkeyModel.Passkey{}, nil, nil, hErr
		}
		return stored, nil, view, nil
	}
	u.journal(ctx, secondFactorModel.ActionPasskeyAdded, userID, stored.ID.String())
	u.noticeFactorChange(ctx, userID, factorAdded)
	return stored, codes, nil, nil
}

// BeginPasskeySignIn starts a usernameless sign-in: the browser asks the authenticator for any passkey of this
// site, with user verification required.
func (u *AuthUseCase) BeginPasskeySignIn(ctx context.Context) (PasskeyCeremony, error) {
	if err := u.requirePasskeys(); err != nil {
		return PasskeyCeremony{}, err
	}
	assertion, session, err := u.webauthn.BeginDiscoverableLogin(
		webauthn.WithUserVerification(protocol.VerificationRequired),
	)
	if err != nil {
		return PasskeyCeremony{}, model.ErrPlatform.WithError(err).
			WithMessage("Failed to begin passkey sign-in").
			Err()
	}
	return u.passkeyCeremonyOf(
		ctx,
		temporalCodeModel.PasskeyLoginCodeType,
		passkeyLoginCeremony{Session: *session},
		assertion,
	)
}

// passkeyAssertion is what the discoverable-credential lookup found while the library verified an assertion.
type passkeyAssertion struct {
	stored passkeyModel.Passkey
	owner  userModel.User
	// backend is a database failure inside the lookup: unlike a missing key it is a platform error.
	backend error
}

// lookup is the library's DiscoverableUserHandler: it finds the key by its credential id, checks that the user
// handle names its owner and loads the live (not deleted) account.
func (u *AuthUseCase) lookup(
	ctx context.Context,
	found *passkeyAssertion,
) webauthn.DiscoverableUserHandler {
	return func(rawID, userHandle []byte) (webauthn.User, error) {
		var err error
		if found.stored, err = u.passkeys.GetByCredentialID(ctx, rawID); err != nil {
			return nil, found.lookupFailed(err, "unknown credential")
		}
		if found.stored.CompromisedAt != nil {
			return nil, errors.New("the key is marked compromised")
		}
		handle, handleErr := uuid.FromBytes(userHandle)
		if handleErr != nil || handle != found.stored.UserID {
			return nil, errors.New("user handle does not own the credential")
		}
		if found.owner, err = u.users.GetByID(ctx, found.stored.UserID); err != nil {
			return nil, found.lookupFailed(err, "account is gone")
		}
		return passkeyUser{
			user:  found.owner,
			creds: []webauthn.Credential{toCredential(found.stored)},
		}, nil
	}
}

func (a *passkeyAssertion) lookupFailed(err error, reason string) error {
	if !repositoryTools.IsObjectNotFoundError(err) {
		a.backend = err
	}
	return errors.New(reason)
}

// PasskeySignIn verifies the assertion and, on success, creates the session exactly as password and Google
// sign-in do. Every way the assertion can be wrong answers the same ErrPasskeySignInFailed: the client learns
// nothing about which keys or accounts exist.
func (u *AuthUseCase) PasskeySignIn(
	ctx context.Context,
	ceremonyID, redirect string,
	assertion []byte,
	meta authModel.SessionMetadata,
) (string, string, error) {
	if err := u.requirePasskeys(); err != nil {
		return "", "", err
	}
	safeRedirect := u.resolveRedirect(redirect)

	var ceremony passkeyLoginCeremony
	if err := u.consumePasskeyCeremony(
		ctx,
		ceremonyID,
		temporalCodeModel.PasskeyLoginCodeType,
		&ceremony,
	); err != nil {
		return "", "", err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(assertion)
	if err != nil {
		return "", "", passkeyModel.ErrPasskeySignInFailed.WithError(err).Err()
	}

	var found passkeyAssertion
	_, verified, err := u.webauthn.ValidatePasskeyLogin(
		u.lookup(ctx, &found),
		ceremony.Session,
		parsed,
	)
	if found.backend != nil {
		return "", "", model.ErrPlatform.WithError(found.backend).
			WithMessage("Failed to look up passkey").
			Err()
	}
	if err != nil {
		return "", "", passkeyModel.ErrPasskeySignInFailed.WithError(err).Err()
	}

	// Only after the signature checked out: revealing "blocked" earlier would let anyone probe account status.
	if err = refuseBlocked(&found.owner); err != nil {
		return "", "", err
	}
	if err = u.recordPasskeyUse(ctx, found.stored, verified); err != nil {
		return "", "", err
	}

	cookie, err := u.createSession(ctx, found.owner.ID, meta)
	if err != nil {
		return "", "", err
	}
	return cookie, safeRedirect, nil
}

// recordPasskeyUse stores the new counter. A counter that did not advance means a second copy of the key exists
// (or the assertion is a replay): refuse and report.
func (u *AuthUseCase) recordPasskeyUse(
	ctx context.Context,
	stored passkeyModel.Passkey,
	verified *webauthn.Credential,
) error {
	if verified.Authenticator.CloneWarning {
		u.condemnPasskey(ctx, stored, "the signature counter did not advance")
		return passkeyModel.ErrPasskeySignInFailed.WithError(errors.New("passkey counter regression")).
			Err()
	}
	advanced, err := u.passkeys.RecordUse(
		ctx,
		stored.ID,
		verified.Authenticator.SignCount,
		verified.Flags.BackupState,
		time.Now(),
	)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to record passkey use").Err()
	}
	if !advanced {
		u.condemnPasskey(ctx, stored, "the same counter value was used twice")
		return passkeyModel.ErrPasskeySignInFailed.WithError(errors.New("passkey counter replay")).
			Err()
	}
	return nil
}

// condemnPasskey marks the key compromised for good (it never signs in again, the person removes it) and reports it.
func (u *AuthUseCase) condemnPasskey(ctx context.Context, p passkeyModel.Passkey, why string) {
	if err := u.passkeys.MarkCompromised(ctx, p.ID, time.Now()); err != nil {
		log.Error().
			Err(err).
			Str("passkey_id", p.ID.String()).
			Msg("Failed to mark a passkey compromised")
	}
	u.reportPasskeyClone(p, why)
}

// reportPasskeyClone writes a counter regression to the error journal (one group per passkey, announced when
// new) and the log. The person's other sign-in methods are untouched.
func (u *AuthUseCase) reportPasskeyClone(p passkeyModel.Passkey, why string) {
	uid := p.UserID
	log.Warn().
		Str("user_id", uid.String()).
		Str("passkey_id", p.ID.String()).
		Msg("Passkey clone suspected: " + why)
	errorJournal.Report(errorJournal.Event{
		Kind:       errorJournal.KindHTTP403,
		Source:     "POST /api/auth/passkeys/sign-in/finish",
		Method:     "POST",
		Route:      "/api/auth/passkeys/sign-in/finish",
		HTTPStatus: http.StatusUnauthorized,
		Message:    fmt.Sprintf("Passkey clone suspected: %s", why),
		UserID:     &uid,
		Key:        "passkey-clone:" + p.ID.String(),
		Details:    map[string]string{"passkey_id": p.ID.String()},
	})
}

// ListPasskeys returns the account's passkeys, oldest first.
func (u *AuthUseCase) ListPasskeys(
	ctx context.Context,
	userID uuid.UUID,
) ([]passkeyModel.Passkey, error) {
	items, err := u.passkeys.ListByUser(ctx, userID)
	if err != nil {
		return nil, model.ErrPlatform.WithError(err).WithMessage("Failed to list passkeys").Err()
	}
	return items, nil
}

// RemovePasskey deletes the account's passkey, refusing when it is the last way to sign in (lockout guard) or the last
// second factor of a holder of a second-factor key. An account with a second factor confirms with a step-up made with
// a factor (or a recovery code); one without (only compromised keys) with the password, or a sign-in from the last
// minutes for an account without one. With the last factor the recovery codes go.
func (u *AuthUseCase) RemovePasskey(
	ctx context.Context,
	userID, passkeyID uuid.UUID,
	currentPassword string,
) error {
	has, err := u.HasSecondFactor(ctx, userID)
	if err != nil {
		return err
	}
	if has {
		err = u.requireFactorChangeStepUp(ctx, userID)
	} else {
		err = u.reauthenticate(ctx, userID, currentPassword)
	}
	if err != nil {
		return err
	}
	owned, err := u.passkeys.ListByUser(ctx, userID)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to list passkeys").Err()
	}
	var target *passkeyModel.Passkey
	for i := range owned {
		if owned[i].ID == passkeyID {
			target = &owned[i]
			break
		}
	}
	if target == nil {
		return passkeyModel.ErrPasskeyNotFound.Err()
	}
	methods, err := u.users.CountLoginMethods(ctx, userID)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to count login methods").Err()
	}
	if methods <= 1 {
		return authModel.ErrNoLoginMethod.WithError(errors.New("passkey-remove: would leave account without any login method")).
			Err()
	}
	isFactor := target.UserVerified && target.CompromisedAt == nil
	err = u.inFactorChange(ctx, userID, func(ctx context.Context, tx factorTx) error {
		if gErr := u.guardLastFactor(ctx, tx, userID, isFactor, "passkey-remove: the last second factor of a holder of a second-factor key"); gErr != nil {
			return gErr
		}
		found, dErr := tx.passkeys.Delete(ctx, userID, passkeyID)
		if dErr != nil {
			return model.ErrPlatform.WithError(dErr).WithMessage("Failed to remove passkey").Err()
		}
		if !found {
			return passkeyModel.ErrPasskeyNotFound.Err()
		}
		return afterFactorChange(ctx, tx, userID)
	})
	if err != nil {
		return err
	}
	u.journal(ctx, secondFactorModel.ActionPasskeyRemoved, userID, passkeyID.String())
	if isFactor {
		u.noticeFactorChange(ctx, userID, factorRemoved)
	}
	return nil
}
