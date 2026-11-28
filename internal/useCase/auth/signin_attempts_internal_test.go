package auth

import (
	"testing"
	"time"

	"github.com/gofrs/uuid"
)

func TestAttemptCoalescer_LockedAndBlockedOncePerMinute(t *testing.T) {
	var c attemptCoalescer
	now := time.Now()
	user := uuid.Must(uuid.NewV7())

	if !c.allow(attemptLocked, "203.0.113.7", user, now) {
		t.Fatal("the first locked attempt must be logged")
	}
	if c.allow(attemptLocked, "203.0.113.7", user, now.Add(30*time.Second)) {
		t.Fatal("a second locked attempt inside a minute must be coalesced")
	}
	if !c.allow(attemptLocked, "203.0.113.8", user, now.Add(30*time.Second)) {
		t.Fatal("another address is logged")
	}
	if !c.allow(attemptLocked, "203.0.113.7", uuid.Nil, now.Add(30*time.Second)) {
		t.Fatal("another account is logged")
	}
	if !c.allow(attemptBlocked, "203.0.113.7", user, now.Add(30*time.Second)) {
		t.Fatal("blocked is counted apart from locked")
	}
	if !c.allow(attemptLocked, "203.0.113.7", user, now.Add(61*time.Second)) {
		t.Fatal("after a minute the next one is logged")
	}
	for i := 0; i < 3; i++ {
		if !c.allow(attemptInvalid, "203.0.113.7", user, now) || !c.allow(attemptSuccess, "203.0.113.7", user, now) {
			t.Fatal("success and invalid attempts are never coalesced")
		}
	}
}
