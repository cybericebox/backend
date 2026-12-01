package event_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"

	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	"github.com/cybericebox/backend/internal/delivery/repository/resourceCalendarRepo"
	infraModel "github.com/cybericebox/backend/internal/model/infrastructure"
	calModel "github.com/cybericebox/backend/internal/model/resourceCalendar"
	"github.com/cybericebox/backend/internal/useCase/event"
)

// batchStandAgent is the stand agent with the batch capability: one DeployLabs call holds every lab of a pass.
type batchStandAgent struct {
	*standAgent
	batches [][]string
	// beforeSend sees the whole batch before any lab of it is created.
	beforeSend func(ctx context.Context, labs []infraModel.LabDeploy)
}

func (b *batchStandAgent) DeployLabs(ctx context.Context, labs []infraModel.LabDeploy) []error {
	if b.beforeSend != nil {
		b.beforeSend(ctx, labs)
	}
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

// The quota of every lab of the batch is admitted, in the pending order of the pass, before the first lab is sent: the
// batch path decides first (phase A) and sends after.
func TestStandEngine_BatchAdmitsQuotaBeforeTheSend(t *testing.T) {
	f := newStandFixture(t)
	f.uc.SetAllocationAccounting(true)
	ctx := context.Background()
	now := time.Now()
	r, err := calModel.NewEventReservation(calModel.EventInput{EventID: f.eventID, Window: calModel.Window{Start: now.Add(-time.Hour), End: now.Add(time.Hour)}, Teams: 20, PerTeam: calModel.Amount{CPUMillicores: 10000, MemoryBytes: 10 << 30}}, f.ownerID, now)
	require.NoError(t, err)
	r.SetPlacement([]calModel.Share{{AgentID: uuid.Must(uuid.NewV7()), Units: 20}}, 0, now)
	require.NoError(t, resourceCalendarRepo.New(f.db.Queries).CreateReservation(ctx, r))
	b := f.useBatchAgent(200)
	f.uc.SetAllocationAccounting(true)
	var admittedAtSend int
	var sent int
	b.beforeSend = func(ctx context.Context, labs []infraModel.LabDeploy) {
		sent = len(labs)
		for _, l := range labs {
			var state string
			require.NoError(t, f.db.Pool.QueryRow(ctx, `SELECT allocation->>'RuntimeState' FROM event_team_labs WHERE lab_group_name=$1 AND lab_name=$2`, l.Group, l.Lab).Scan(&state))
			if state == "Admitted" {
				admittedAtSend++
			}
		}
	}
	f.pass(t)
	require.Len(t, b.batches, 1)
	require.NotZero(t, sent)
	require.Equal(t, sent, admittedAtSend, "every lab of the batch is admitted before the first one is sent")
}
