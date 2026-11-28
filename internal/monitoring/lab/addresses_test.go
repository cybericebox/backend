package lab

import (
	"context"
	"testing"
	"time"

	labpb "github.com/cybericebox/laboratory/pkg/agent/protobuf"
	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybericebox/backend/internal/delivery/repository/labActivityRepo"
	labBindingModel "github.com/cybericebox/backend/internal/model/labBinding"
)

type addressStore struct {
	calls []map[string][]labActivityRepo.Sighting
	err   error
}

func (s *addressStore) RecordAddresses(_ context.Context, group string, sightings []labActivityRepo.Sighting) error {
	if s.err != nil {
		return s.err
	}
	s.calls = append(s.calls, map[string][]labActivityRepo.Sighting{group: sightings})
	return nil
}

func peer(group, name, endpoint string) *labpb.LabGroupClient {
	return &labpb.LabGroupClient{LabGroupName: group, Name: name, Status: &labpb.LabGroupClientStatus{Statistics: &labpb.LabGroupClientStatistics{Endpoint: endpoint}}}
}

func TestTheVPNEndpointOfAParticipantIsKeptOnceAndOnlyWhenPublic(t *testing.T) {
	user := uuid.Must(uuid.NewV7())
	name := labBindingModel.ParticipantClientName(user)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	clock := now
	store := &addressStore{}
	sink := NewAddressesRecorder(store, func() time.Time { return clock })
	seen := time.UnixMilli(1_700_000_000_000)
	clients := []*labpb.LabGroupClient{
		peer("g-1", name, "203.0.113.7"),
		peer("g-1", labBindingModel.ParticipantClientName(uuid.Must(uuid.NewV7())), ""),
		peer("g-1", labBindingModel.ParticipantClientName(uuid.Must(uuid.NewV7())), "10.1.2.3"),
		peer("g-1", "staff-1", "203.0.113.9"),
	}
	require.NoError(t, sink(context.Background(), clients, seen))
	require.Len(t, store.calls, 1)
	assert.Equal(t, []labActivityRepo.Sighting{{UserID: user, Surface: "vpn", Address: "203.0.113.7", FirstMs: seen.UnixMilli(), LastMs: seen.UnixMilli()}}, store.calls[0]["g-1"])

	require.NoError(t, sink(context.Background(), clients, seen))
	assert.Len(t, store.calls, 1, "a repeat inside the interval is not written again")
	clock = now.Add(AddressesRepeat + time.Second)
	require.NoError(t, sink(context.Background(), clients, seen.Add(time.Minute)))
	assert.Len(t, store.calls, 2)
}

func TestAFailedWriteIsTriedAgainWithTheNextMessage(t *testing.T) {
	name := labBindingModel.ParticipantClientName(uuid.Must(uuid.NewV7()))
	store := &addressStore{err: assert.AnError}
	sink := NewAddressesRecorder(store, time.Now)
	clients := []*labpb.LabGroupClient{peer("g-1", name, "203.0.113.7")}
	require.Error(t, sink(context.Background(), clients, time.Now()))
	store.err = nil
	require.NoError(t, sink(context.Background(), clients, time.Now()))
	assert.Len(t, store.calls, 1)
}

// The address never stays in the monitoring payload that is stored and shown to administrators.
func TestDropEndpointsErasesThePeerAddress(t *testing.T) {
	clients := []*labpb.LabGroupClient{peer("g-1", "p-x", "203.0.113.7"), {Name: "no-status"}}
	dropEndpoints(clients)
	assert.Empty(t, clients[0].GetStatus().GetStatistics().GetEndpoint())
}
