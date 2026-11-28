package auth

import (
	"context"
	"errors"
	"sync"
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

// Locked and blocked attempts repeat at the speed of an attacker: one row per address and account a minute is
// enough to show it. Success and invalid attempts are each logged.
const (
	attemptCoalesce    = time.Minute
	attemptWriteBudget = 2 * time.Second
	attemptSeenMax     = 10000
)

// attemptCoalescer remembers when a locked or blocked attempt was last logged for an address and account.
type attemptCoalescer struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

// allow reports whether the attempt of kind outcome from ip on user (Nil: unknown) is logged now.
func (c *attemptCoalescer) allow(outcome, ip string, user uuid.UUID, now time.Time) bool {
	if outcome != attemptLocked && outcome != attemptBlocked {
		return true
	}
	key := outcome + "|" + ip + "|" + user.String()
	c.mu.Lock()
	defer c.mu.Unlock()
	if last, ok := c.seen[key]; ok && now.Sub(last) < attemptCoalesce {
		return false
	}
	if c.seen == nil {
		c.seen = map[string]time.Time{}
	}
	if len(c.seen) >= attemptSeenMax {
		for k, at := range c.seen {
			if now.Sub(at) >= attemptCoalesce {
				delete(c.seen, k)
			}
		}
		if len(c.seen) >= attemptSeenMax { // a flood from many addresses: stop remembering, keep logging
			return true
		}
	}
	c.seen[key] = now
	return true
}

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
		at := time.Now()
		if !u.attempts.allow(outcome, meta.IP, userID, at) {
			return
		}
		// Off the request path: the answer never waits for the log, and the write outlives a client that went away.
		write := func() {
			ctx, cancel := context.WithTimeout(context.Background(), attemptWriteBudget)
			defer cancel()
			if rerr := u.sessions.RecordSignInAttempt(ctx, userID, method, outcome, meta.IP, at); rerr != nil {
				log.Warn().Err(rerr).Msg("Failed to record a sign-in attempt")
			}
		}
		if u.attemptAsync != nil {
			u.attemptAsync(write)
			return
		}
		write()
	}
	return setUser, done
}
