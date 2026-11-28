package secondFactorModel

import (
	"net/http"

	"github.com/cybericebox/backend/pkg/err"

	"github.com/cybericebox/backend/internal/model"
)

// Error-code convention: see internal/model/auth/errors.go. Enforced by `mise run lint:errors`.
//
// SecondFactorObjectCode — next free detail code: 17.
//
//nolint:gochecknoglobals,mnd // the error registry: one var per code, parsed by tools/errorcatalog
var (
	// ErrStepUpRequired (STEP_UP_REQUIRED, HTTP 401) answers an action that needs a confirmation (a step-up) made on this
	// session in the last minutes, or one made with a second factor. The client confirms (POST /api/auth/step-up) and
	// repeats the request; it is not a dead session, so the sign-in URL is not advertised and the cookie stays.
	// multi-site: every action that needs a step-up returns it.
	ErrStepUpRequired = err.ErrUnauthenticated.WithObjectCode(model.SecondFactorObjectCode).
				WithMessage("Confirm it is you to continue").WithDetailCode(1)
	// ErrTOTPInvalidCode: the code of the authenticator app is wrong, outside the time window or already used.
	// multi-site (category A): the client must not tell these apart.
	ErrTOTPInvalidCode = err.ErrInvalidData.WithObjectCode(model.SecondFactorObjectCode).
				WithMessage("Invalid authenticator code").WithDetailCode(2)
	ErrTOTPAlreadyEnabled = err.ErrObjectExists.WithObjectCode(model.SecondFactorObjectCode).
				WithMessage("An authenticator app is already set up").WithDetailCode(3)
	ErrTOTPNotEnabled = err.ErrObjectNotFound.WithObjectCode(model.SecondFactorObjectCode).
				WithMessage("No authenticator app is set up").WithDetailCode(4)
	// ErrTOTPEnrolmentExpired: there is no setup to confirm (never started, too old, or replaced by a newer one).
	ErrTOTPEnrolmentExpired = err.ErrInvalidData.WithObjectCode(model.SecondFactorObjectCode).
				WithMessage("Authenticator setup expired, start again").WithDetailCode(5)
	// ErrLastFactor: removing this factor would leave no second factor to a holder of a key that needs one.
	// multi-site: the passkey and the authenticator removals both guard it.
	ErrLastFactor = err.ErrInvalidData.WithObjectCode(model.SecondFactorObjectCode).
			WithMessage("Your access needs a second factor: add another one before removing this one").WithDetailCode(6)
	// ErrRecoverySignInFailed (category A, security-indistinguishable): an unknown address, a wrong password, a wrong
	// or used recovery code. The reason goes to the logs via WithError.
	ErrRecoverySignInFailed = err.ErrUnauthenticated.WithObjectCode(model.SecondFactorObjectCode).
				WithMessage("Recovery sign-in failed").WithDetailCode(7)
	// ErrStepUpFailed (category A): the confirmation did not pass (a wrong code, a passkey answer that did not verify).
	ErrStepUpFailed = err.ErrInvalidData.WithObjectCode(model.SecondFactorObjectCode).
			WithMessage("Confirmation failed").WithDetailCode(8)
	// ErrStepUpMethodNotAllowed: the confirmation method cannot be used by this account: the password when the account
	// has a second factor, a passkey or an authenticator app it does not have, or an unknown method.
	ErrStepUpMethodNotAllowed = err.ErrInvalidData.WithObjectCode(model.SecondFactorObjectCode).
					WithMessage("Confirm with your passkey or authenticator app").WithDetailCode(9)
	// ErrNoSecondFactor: recovery codes back up a second factor, so the account needs one first.
	ErrNoSecondFactor = err.ErrInvalidData.WithObjectCode(model.SecondFactorObjectCode).
				WithMessage("Set up a passkey or an authenticator app first").WithDetailCode(10)
	// ErrTOTPCodeUsed: the code is right but its time step was used already (a double submit, or a copied code). It
	// does not count as a failure; the person waits for the next code.
	ErrTOTPCodeUsed = err.ErrInvalidData.WithObjectCode(model.SecondFactorObjectCode).
			WithMessage("This code was already used, wait for the next one").WithDetailCode(11)
	// ErrSecondFactorEnrolmentRequired (HTTP 403): the platform super administrator has no passkey or authenticator app
	// yet. The session exists but does nothing except enrol one (GET /auth/second-factor, the passkey and authenticator
	// enrolment routes, GET /auth/me, sign-out); every other route answers this until the first factor is confirmed.
	// multi-site: every gated route returns it.
	ErrSecondFactorEnrolmentRequired = err.ErrForbidden.WithObjectCode(model.SecondFactorObjectCode).
						WithMessage("Set up a passkey or an authenticator app to continue").WithDetailCode(12)
	// ErrSecondFactorConfirmInvalid (category A, HTTP 400): the confirmation link is wrong, already used, belongs to
	// another session or to a factor that was replaced. The client sends the person back to the enrolment.
	ErrSecondFactorConfirmInvalid = err.ErrInvalidData.WithObjectCode(model.SecondFactorObjectCode).
					WithMessage("This confirmation link is not valid").WithDetailCode(13)
	// ErrSecondFactorConfirmExpired (HTTP 400): the link is older than SecondFactorConfirmTTL. The client offers a new
	// link (POST /auth/second-factor/resend).
	ErrSecondFactorConfirmExpired = err.ErrInvalidData.WithObjectCode(model.SecondFactorObjectCode).
					WithMessage("This confirmation link has expired").WithDetailCode(14)
	// ErrSecondFactorNoPending (HTTP 400): this session has no first factor waiting for the mailbox confirmation (never
	// started, confirmed already, or started on another session). The client starts the enrolment again.
	ErrSecondFactorNoPending = err.ErrInvalidData.WithObjectCode(model.SecondFactorObjectCode).
					WithMessage("Nothing is waiting for confirmation").WithDetailCode(15)
	// ErrSecondFactorMailLimit (HTTP 429): the confirmation mails of this person are used up: ConfirmMaxSends for the
	// pending factor (resend), or ConfirmMaxStarts starts of the enrolment in ConfirmStartsWindow. Unlike
	// ErrAuthTooManyRequests it is not a short wait: the Retry-After detail says when a new setup may start (when
	// the current link expires, or when the window of starts ends). The client tells the person to start the setup
	// again later.
	ErrSecondFactorMailLimit = err.ErrInvalidData.WithObjectCode(model.SecondFactorObjectCode).
					WithMessage("Mail limit reached, restart the setup later").WithDetailCode(16).
					WithHTTPCode(http.StatusTooManyRequests)
)
