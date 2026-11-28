package auth

import (
	"context"
	"errors"
	"time"

	"github.com/gofrs/uuid"
	"github.com/rs/zerolog/log"

	authModel "github.com/cybericebox/backend/internal/model/auth"
	secondFactorModel "github.com/cybericebox/backend/internal/model/secondFactor"
)

// Sign-in methods and outcomes of the attempt log.
const (
	attemptMethodPassword     = "password"
	attemptMethodRecoveryCode = "recovery-code"

	attemptSuccess = "success"
	attemptInvalid = "invalid"
	attemptLocked  = "locked"
	attemptBlocked = "blocked"
)

// trackSignIn logs one sign-in attempt with the client's public address (meta.IP). The caller defers done with the
// attempt's final error and calls setUser once the account is known; an attempt that failed for a platform reason
// (not the person's doing) is not logged. Logging is best effort: a failure never changes the sign-in answer.
func (u *AuthUseCase) trackSignIn(method string, meta authModel.SessionMetadata) (setUser func(uuid.UUID), done func(error)) {
	var userID uuid.UUID
	setUser = func(id uuid.UUID) { userID = id }
	done = func(err error) {
		outcome := ""
		switch {
		case err == nil:
			outcome = attemptSuccess
		case errors.Is(err, authModel.ErrAuthAccountBlocked.Err()):
			outcome = attemptBlocked
		case errors.Is(err, authModel.ErrAuthTooManyRequests.Err()):
			outcome = attemptLocked
		case errors.Is(err, authModel.ErrAuthInvalidUserCredentials.Err()),
			errors.Is(err, secondFactorModel.ErrRecoverySignInFailed.Err()):
			outcome = attemptInvalid
		default:
			return
		}
		// The record must outlive a client that went away.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), 5*time.Second)
		defer cancel()
		if rerr := u.sessions.RecordSignInAttempt(ctx, userID, method, outcome, meta.IP, time.Now()); rerr != nil {
			log.Warn().Err(rerr).Msg("Failed to record a sign-in attempt")
		}
	}
	return setUser, done
}
