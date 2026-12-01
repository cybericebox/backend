package event_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	infraModel "github.com/cybericebox/backend/internal/model/infrastructure"
	"github.com/cybericebox/backend/internal/useCase/event"
)

// batchStandAgent is the stand agent with the batch capability: one DeployLabs call holds every lab of a pass.
type batchStandAgent struct {
	*standAgent
	batches [][]string
}

func (b *batchStandAgent) DeployLabs(ctx context.Context, labs []infraModel.LabDeploy) []error {
	keys := make([]string, len(labs))
	errs := make([]error, len(labs))
	for i, l := range labs {
		keys[i] = l.Group + "/" + l.Lab
		errs[i] = b.standAgent.DeployLab(ctx, l.Group, l.Lab, l.Meta, l.Topology)
	}
	b.batches = append(b.batches, keys)
	return errs
}

func (f *standFixture) useBatchAgent(budget int) *batchStandAgent {
	b := &batchStandAgent{standAgent: f.agent}
	f.uc = event.NewEventUseCase(event.Dependencies{
		Repo: f.db.Queries, UoW: postgres.NewUnitOfWorker[event.IRepository](postgres.NewUoWFactory(f.db.Pool)),
		Infra: b, InfrastructureCapability: standCapability{}, Topologies: f.topologies,
		SignalPublishers: event.NewOutboxSignalPublisherFactory(time.Now),
		StandPrewarmLead: 30 * time.Minute, StandDeployBudget: budget,
	})
	return b
}

// An infrastructure port with the batch capability gets every lab of the pass in one call and the bindings are recorded.
func TestStandEngine_BatchCapableInfraGetsOneCallPerPass(t *testing.T) {
	f := newStandFixture(t)
	b := f.useBatchAgent(200)
	f.pass(t)
	require.Len(t, b.batches, 1, "one DeployLabs call for the pass")
	require.NotEmpty(t, b.batches[0])
	require.ElementsMatch(t, b.batches[0], f.agent.deployed)
	_, _, _, deployed := f.bindingState(t, "Blue")
	require.True(t, deployed)
}

// The budget of the pass still bounds the labs that go into the batch.
func TestStandEngine_BatchRespectsTheDeployBudget(t *testing.T) {
	f := newStandFixture(t)
	b := f.useBatchAgent(1)
	f.pass(t)
	require.Len(t, b.batches, 1)
	require.Len(t, b.batches[0], 1)
}

// A lab of the batch that fails goes the way a failed single deploy goes; the others are deployed.
func TestStandEngine_BatchFailureOfOneLabLeavesTheOthers(t *testing.T) {
	f := newStandFixture(t)
	b := f.useBatchAgent(200)
	failed := false
	f.agent.beforeDeploy = func(context.Context, string, string) error {
		if !failed {
			failed = true
			return errors.New("boom")
		}
		return nil
	}
	f.pass(t)
	require.Len(t, b.batches, 1)
	require.Len(t, f.agent.deployed, len(b.batches[0])-1)
}
