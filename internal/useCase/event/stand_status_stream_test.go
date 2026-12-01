package event

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"

	"github.com/cybericebox/backend/internal/delivery/repository/labBindingRepo"
	eventStandModel "github.com/cybericebox/backend/internal/model/eventStand"
	exerciseModel "github.com/cybericebox/backend/internal/model/exercise"
	labBindingModel "github.com/cybericebox/backend/internal/model/labBinding"
)

// streamInfra serves statuses from a stream view and counts the calls that reach the agent.
type streamInfra struct {
	Infrastructure
	stream map[string]exerciseModel.LabDeployStatus
	asked  atomic.Int32
	// notLive says this replica holds no live stream.
	notLive bool
}

func (s *streamInfra) StreamsAllLive() bool { return !s.notLive }

func (s *streamInfra) StreamLabStatus(group, lab string) (exerciseModel.LabDeployStatus, bool) {
	v, ok := s.stream[group+"/"+lab]
	return v, ok
}

func (s *streamInfra) LabStatus(context.Context, string, string) (exerciseModel.LabDeployStatus, error) {
	s.asked.Add(1)
	return exerciseModel.LabDeployStatus{Phase: "Provisioning"}, nil
}

func deployedPendingLab(group, lab string, deployedAt time.Time) labBindingRepo.PendingLab {
	return labBindingRepo.PendingLab{Binding: labBindingModel.Binding{ID: uuid.Must(uuid.NewV7()), LabGroupName: group, LabName: lab, DeployedAt: &deployedAt}}
}

func TestReadinessComesFromTheStreamWithoutAskingTheAgent(t *testing.T) {
	now := time.Now()
	infra := &streamInfra{stream: map[string]exerciseModel.LabDeployStatus{"g/up": {Phase: "Ready", Ready: true}}}
	u := &EventUseCase{infra: infra}
	up := deployedPendingLab("g", "up", now.Add(-2*time.Second))
	got := u.fetchLabStatuses(context.Background(), []labBindingRepo.PendingLab{up}, now)
	require.Len(t, got, 1)
	outcome, _ := eventStandModel.Classify(got[up.Binding.ID].status, *up.Binding.DeployedAt, now)
	require.Equal(t, eventStandModel.OutcomeReady, outcome)
	require.Zero(t, infra.asked.Load(), "a lab the stream reports must not be polled")
}

func TestWithoutALiveStreamEveryPassAsksTheAgent(t *testing.T) {
	now := time.Now()
	infra := &streamInfra{notLive: true}
	u := &EventUseCase{infra: infra}
	lab := deployedPendingLab("g", "silent", now.Add(-5*time.Second))
	for i := range 3 {
		got := u.fetchLabStatuses(context.Background(), []labBindingRepo.PendingLab{lab}, now.Add(time.Duration(i)*10*time.Second))
		require.Len(t, got, 1)
	}
	require.EqualValues(t, 3, infra.asked.Load())
}

func TestUnreportedLabIsPolledOnlyAsASlowSafetyNet(t *testing.T) {
	now := time.Now()
	infra := &streamInfra{}
	u := &EventUseCase{infra: infra}
	lab := deployedPendingLab("g", "silent", now.Add(-5*time.Second))
	for i := range 5 { // passes every 10 s for the first 40 s
		got := u.fetchLabStatuses(context.Background(), []labBindingRepo.PendingLab{lab}, now.Add(time.Duration(i)*10*time.Second))
		require.Empty(t, got)
	}
	require.Zero(t, infra.asked.Load())
	got := u.fetchLabStatuses(context.Background(), []labBindingRepo.PendingLab{lab}, now.Add(61*time.Second))
	require.Len(t, got, 1)
	require.EqualValues(t, 1, infra.asked.Load())
	// not again within the interval
	require.Empty(t, u.fetchLabStatuses(context.Background(), []labBindingRepo.PendingLab{lab}, now.Add(71*time.Second)))
	require.EqualValues(t, 1, infra.asked.Load())
}
