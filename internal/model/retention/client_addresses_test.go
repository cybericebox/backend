package retentionModel_test

import (
	"testing"
	"time"

	retentionModel "github.com/cybericebox/backend/internal/model/retention"
)

func TestClientAddressesKeptNinetyDays(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	got := retentionModel.DefaultPolicy().Cutoffs(now).ClientAddressesBefore
	if want := now.Add(-90 * 24 * time.Hour); !got.Equal(want) {
		t.Fatalf("ClientAddressesBefore = %s, want %s", got, want)
	}
}
