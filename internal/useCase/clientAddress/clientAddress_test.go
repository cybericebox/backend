package clientAddress_test

import (
	"context"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	"github.com/cybericebox/backend/internal/useCase/clientAddress"
)

type fakeRepo struct {
	lab     postgres.ListLabClientAddressesForAdminParams
	signIn  postgres.ListSignInAttemptsForAdminParams
	labCall int
	inCall  int
}

func (f *fakeRepo) ListLabClientAddressesForAdmin(_ context.Context, p postgres.ListLabClientAddressesForAdminParams) ([]postgres.ListLabClientAddressesForAdminRow, error) {
	f.lab, f.labCall = p, f.labCall+1
	return []postgres.ListLabClientAddressesForAdminRow{{Surface: "web", Address: "203.0.113.7"}}, nil
}

func (f *fakeRepo) ListSignInAttemptsForAdmin(_ context.Context, p postgres.ListSignInAttemptsForAdminParams) ([]postgres.ListSignInAttemptsForAdminRow, error) {
	f.signIn, f.inCall = p, f.inCall+1
	return []postgres.ListSignInAttemptsForAdminRow{{Method: "password", Outcome: "success", CreatedAt: time.Now()}}, nil
}

func TestSurfaceSelectsTheLists(t *testing.T) {
	user := uuid.Must(uuid.NewV7())
	for surface, want := range map[string][2]int{"": {1, 1}, "web": {1, 0}, "vpn": {1, 0}, clientAddress.SurfaceSignIn: {0, 1}} {
		repo := &fakeRepo{}
		res, err := clientAddress.New(repo).ListClientAddresses(context.Background(), clientAddress.Filter{UserID: user, Surface: surface})
		require.NoError(t, err)
		assert.Equal(t, want, [2]int{repo.labCall, repo.inCall}, surface)
		assert.Len(t, res.LabAddresses, want[0])
		assert.Len(t, res.SignInAttempts, want[1])
	}
}

func TestTheLimitIsBoundedAndTheFilterValidated(t *testing.T) {
	user := uuid.Must(uuid.NewV7())
	repo := &fakeRepo{}
	uc := clientAddress.New(repo)
	_, err := uc.ListClientAddresses(context.Background(), clientAddress.Filter{UserID: user})
	require.NoError(t, err)
	assert.EqualValues(t, clientAddress.DefaultLimit, repo.lab.RowLimit)
	_, err = uc.ListClientAddresses(context.Background(), clientAddress.Filter{UserID: user, Limit: 10_000})
	require.NoError(t, err)
	assert.EqualValues(t, clientAddress.MaxLimit, repo.lab.RowLimit)
	assert.True(t, repo.lab.Surface.Valid == false)

	later, earlier := time.Now(), time.Now().Add(-time.Hour)
	for _, f := range []clientAddress.Filter{{}, {UserID: user, Surface: "bogus"}, {UserID: user, From: &later, To: &earlier}} {
		_, err = uc.ListClientAddresses(context.Background(), f)
		assert.ErrorIs(t, err, clientAddress.ErrInvalidFilter)
	}
}
