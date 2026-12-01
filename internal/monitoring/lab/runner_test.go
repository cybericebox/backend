package lab

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"google.golang.org/protobuf/encoding/protojson"

	labMonitoringModel "github.com/cybericebox/backend/internal/model/labMonitoring"
	labpb "github.com/cybericebox/laboratory/pkg/agent/protobuf"
)

type scriptedStream struct {
	updates []*labpb.MonitoringUpdate
	next    int
}

func (s *scriptedStream) Recv() (*labpb.MonitoringUpdate, error) {
	if s.next >= len(s.updates) {
		return nil, io.EOF
	}
	update := s.updates[s.next]
	s.next++
	return update, nil
}

type appliedCurrent struct {
	group    string
	agent    string
	sequence int64
	snapshot bool
	payload  string
}

type recordingStore struct {
	appended   []labMonitoringModel.Observation
	capacities []labMonitoringModel.CapacityObservation
	applied    []appliedCurrent
	pruned     []string
}

func (s *recordingStore) ApplyCurrent(_ context.Context, group, agent string, sequence int64, _, _ time.Time, snapshot bool, payload json.RawMessage) error {
	s.applied = append(s.applied, appliedCurrent{group: group, agent: agent, sequence: sequence, snapshot: snapshot, payload: string(payload)})
	return nil
}
func (s *recordingStore) PruneCurrent(_ context.Context, agent string, _ time.Time) error {
	s.pruned = append(s.pruned, agent)
	return nil
}

func (s *recordingStore) ActiveTeams(context.Context, string, time.Time) ([]labMonitoringModel.EventTeam, error) {
	return []labMonitoringModel.EventTeam{{EventID: uuid.Must(uuid.NewV7()), EventTeamID: uuid.Must(uuid.NewV7())}}, nil
}
func (s *recordingStore) Append(_ context.Context, observation labMonitoringModel.Observation) (labMonitoringModel.Observation, error) {
	s.appended = append(s.appended, observation)
	return observation, nil
}
func (s *recordingStore) AppendCapacity(_ context.Context, observation labMonitoringModel.CapacityObservation) (labMonitoringModel.CapacityObservation, error) {
	s.capacities = append(s.capacities, observation)
	return observation, nil
}

func TestConsumePersistsClusterCapacityWithoutAnEventTeam(t *testing.T) {
	store := &recordingStore{}
	stream := &scriptedStream{updates: []*labpb.MonitoringUpdate{{
		AgentId: "agent-a", Sequence: 1, ObservedAtUnixMs: time.Now().UnixMilli(), SchemaVersion: 1, Snapshot: true,
		Capacity: &labpb.CapacityResponse{Tenant: "platform", HasCpuQuota: true, CpuQuotaMillicores: 4000, CpuReservedMillicores: 1500},
	}}}
	runner := NewRunner(nil, func(context.Context, *labpb.MonitoringRequest) (Stream, error) { return stream, nil }, store)
	if err := runner.consume(context.Background()); err != io.EOF {
		t.Fatalf("consume error = %v, want EOF after the scripted stream", err)
	}
	if len(store.capacities) != 1 || string(store.capacities[0].Payload) == "" {
		t.Fatalf("capacity observations = %#v, want one durable record", store.capacities)
	}
}

func update(epoch string, sequence int64, snapshot bool, groups ...string) *labpb.MonitoringUpdate {
	u := &labpb.MonitoringUpdate{AgentId: "agent-a", AgentEpoch: epoch, Sequence: sequence, ObservedAtUnixMs: time.Now().UnixMilli(), SchemaVersion: 1, Snapshot: snapshot}
	for _, g := range groups {
		u.Groups = append(u.Groups, &labpb.LabGroup{Name: g, Generation: sequence}) // every message changes the group, as a real delta does
	}
	return u
}

func openOnce(stream Stream, requests *[]*labpb.MonitoringRequest) OpenStream {
	return func(_ context.Context, request *labpb.MonitoringRequest) (Stream, error) {
		*requests = append(*requests, request)
		return stream, nil
	}
}

func TestConsumeAcceptsSkippedSequencesBecauseTheSelectorFiltersUpdates(t *testing.T) {
	store := &recordingStore{}
	stream := &scriptedStream{updates: []*labpb.MonitoringUpdate{update("e1", 1, true, "group-a"), update("e1", 9, false, "group-a")}}
	var requests []*labpb.MonitoringRequest
	runner := NewRunner(nil, openOnce(stream, &requests), store).WithSelector("platform/instance=prod")
	if err := runner.consume(context.Background()); err != io.EOF {
		t.Fatalf("consume error = %v, want EOF after both updates", err)
	}
	if len(store.appended) != 2 {
		t.Fatalf("observations = %d, want the snapshot and the delta after a gap in the numbers", len(store.appended))
	}
	if requests[0].GetSelector() != "platform/instance=prod" || requests[0].GetAgentEpoch() != "" || requests[0].GetResumeAfterSequence() != 0 {
		t.Fatalf("first request = %+v, want the selector and no resume", requests[0])
	}
}

func TestConsumeResumesAfterTheLastProcessedPosition(t *testing.T) {
	store := &recordingStore{}
	var requests []*labpb.MonitoringRequest
	runner := NewRunner(nil, openOnce(&scriptedStream{updates: []*labpb.MonitoringUpdate{update("e1", 1, true, "group-a"), update("e1", 7, false, "group-a")}}, &requests), store)
	_ = runner.consume(context.Background())
	// The reconnect asks to resume; the agent replays the missed updates without a snapshot.
	runner.open = openOnce(&scriptedStream{updates: []*labpb.MonitoringUpdate{update("e1", 12, false, "group-a")}}, &requests)
	if err := runner.consume(context.Background()); err != io.EOF {
		t.Fatalf("resumed consume error = %v, want EOF", err)
	}
	if got := requests[1]; got.GetAgentEpoch() != "e1" || got.GetResumeAfterSequence() != 7 {
		t.Fatalf("resume request = %+v, want epoch e1 after sequence 7", got)
	}
	if len(store.applied) != 3 || store.applied[2].snapshot || store.applied[2].sequence != 12 {
		t.Fatalf("applied = %+v, want the replayed delta applied on top", store.applied)
	}
	// The agent could not resume and sends a full snapshot of a new epoch: it replaces what we hold.
	runner.open = openOnce(&scriptedStream{updates: []*labpb.MonitoringUpdate{update("e2", 3, true, "group-b")}}, &requests)
	if err := runner.consume(context.Background()); err != io.EOF {
		t.Fatalf("snapshot after resume error = %v", err)
	}
	if runner.position != (position{epoch: "e2", sequence: 3}) || len(store.pruned) != 2 {
		t.Fatalf("position = %+v pruned = %v", runner.position, store.pruned)
	}
}

func TestConsumeRequiresASnapshotWhenTheEpochChangesOrNothingIsHeld(t *testing.T) {
	var requests []*labpb.MonitoringRequest
	fresh := NewRunner(nil, openOnce(&scriptedStream{updates: []*labpb.MonitoringUpdate{update("e1", 4, false, "group-a")}}, &requests), &recordingStore{})
	if err := fresh.consume(context.Background()); err == nil || err == io.EOF {
		t.Fatalf("a first delta without a snapshot must be refused, err=%v", err)
	}
	store := &recordingStore{}
	runner := NewRunner(nil, openOnce(&scriptedStream{updates: []*labpb.MonitoringUpdate{update("e1", 1, true, "group-a"), update("e2", 2, false, "group-a")}}, &requests), store)
	err := runner.consume(context.Background())
	if err == nil || err == io.EOF || len(store.appended) != 1 {
		t.Fatalf("a delta of another epoch must stop the stream, err=%v observations=%d", err, len(store.appended))
	}
	if runner.position != (position{}) {
		t.Fatalf("position = %+v, the next connect must ask for a fresh snapshot", runner.position)
	}
}

func TestConsumePersistsDeletionOnlyMonitoringUpdate(t *testing.T) {
	store := &recordingStore{}
	stream := &scriptedStream{updates: []*labpb.MonitoringUpdate{
		{AgentId: "agent-a", Sequence: 1, ObservedAtUnixMs: time.Now().UnixMilli(), SchemaVersion: 1, Snapshot: true, Groups: []*labpb.LabGroup{{Name: "group-a"}}},
		{AgentId: "agent-a", Sequence: 2, ObservedAtUnixMs: time.Now().UnixMilli(), SchemaVersion: 1, DeletedKeys: []*labpb.MonitoringDeletedKey{{Kind: "lab", LabGroupName: "group-a", Namespace: "ns-a", Name: "lab-a"}}},
	}}
	runner := NewRunner(nil, func(context.Context, *labpb.MonitoringRequest) (Stream, error) { return stream, nil }, store)
	if err := runner.consume(context.Background()); err != io.EOF {
		t.Fatalf("consume error = %v, want EOF", err)
	}
	if len(store.appended) != 2 {
		t.Fatalf("stored observations = %d, want snapshot plus deletion", len(store.appended))
	}
	var persisted labpb.MonitoringUpdate
	if err := protojson.Unmarshal(store.appended[1].Payload, &persisted); err != nil {
		t.Fatalf("decode deletion observation: %v", err)
	}
	if got := persisted.GetDeletedKeys(); len(got) != 1 || got[0].GetKind() != "lab" || got[0].GetLabGroupName() != "group-a" || got[0].GetName() != "lab-a" {
		t.Fatalf("stored deletion = %+v", got)
	}
}

func TestConsumeAppliesEveryUpdateToTheCurrentStateAndPrunesOnSnapshots(t *testing.T) {
	store := &recordingStore{}
	now := time.Now().UnixMilli()
	stream := &scriptedStream{updates: []*labpb.MonitoringUpdate{
		{AgentId: "agent-a", Sequence: 1, ObservedAtUnixMs: now, SchemaVersion: 1, Snapshot: true, Groups: []*labpb.LabGroup{{Name: "group-a"}}},
		{AgentId: "agent-a", Sequence: 2, ObservedAtUnixMs: now, SchemaVersion: 1, Labs: []*labpb.Lab{{Name: "web", LabGroupName: "group-a"}}},
	}}
	runner := NewRunner(nil, func(context.Context, *labpb.MonitoringRequest) (Stream, error) { return stream, nil }, store)
	if err := runner.consume(context.Background()); err != io.EOF {
		t.Fatalf("consume error = %v, want EOF", err)
	}
	if len(store.applied) != 2 || !store.applied[0].snapshot || store.applied[1].snapshot || store.applied[1].sequence != 2 || store.applied[1].group != "group-a" {
		t.Fatalf("current-state applications = %+v, want snapshot then delta for group-a", store.applied)
	}
	if len(store.pruned) != 1 || store.pruned[0] != "agent-a" {
		t.Fatalf("pruned = %v, want exactly one prune after the snapshot", store.pruned)
	}
}

func TestConsumePrunesOnAnEmptySnapshot(t *testing.T) {
	store := &recordingStore{}
	stream := &scriptedStream{updates: []*labpb.MonitoringUpdate{
		{AgentId: "agent-a", Sequence: 1, ObservedAtUnixMs: time.Now().UnixMilli(), SchemaVersion: 1, Snapshot: true},
	}}
	runner := NewRunner(nil, func(context.Context, *labpb.MonitoringRequest) (Stream, error) { return stream, nil }, store)
	if err := runner.consume(context.Background()); err != io.EOF {
		t.Fatalf("consume error = %v, want EOF", err)
	}
	if len(store.applied) != 0 || len(store.pruned) != 1 {
		t.Fatalf("applied=%v pruned=%v, want a prune and nothing applied", store.applied, store.pruned)
	}
}

func TestWithAgentIDReplacesTheAgentsOwnIDEverywhere(t *testing.T) {
	store := &recordingStore{}
	stream := &scriptedStream{updates: []*labpb.MonitoringUpdate{update("e1", 1, true, "group-a")}}
	var requests []*labpb.MonitoringRequest
	runner := NewRunner(nil, openOnce(stream, &requests), store).WithAgentID("registry-id-1")
	if err := runner.consume(context.Background()); err != io.EOF {
		t.Fatalf("consume error = %v", err)
	}
	if store.appended[0].AgentID != "registry-id-1" || store.applied[0].agent != "registry-id-1" || store.pruned[0] != "registry-id-1" {
		t.Fatalf("stored under %q / %q / %q, want the registry id", store.appended[0].AgentID, store.applied[0].agent, store.pruned[0])
	}
	other := NewRunner(nil, nil, store).WithAgentID("registry-id-2")
	if other.lockKey == runner.lockKey || other.lockKey == advisoryLockKey {
		t.Fatal("each followed agent leads with its own advisory lock")
	}
}

func TestCapacitySinkReceivesTheReportedCapacity(t *testing.T) {
	store := &recordingStore{}
	stream := &scriptedStream{updates: []*labpb.MonitoringUpdate{{
		AgentId: "agent-a", Sequence: 1, ObservedAtUnixMs: 1_700_000_000_000, SchemaVersion: 1, Snapshot: true,
		Capacity: &labpb.CapacityResponse{Tenant: "platform", HasCpuQuota: true, CpuQuotaMillicores: 8000},
	}}}
	var got *labpb.CapacityResponse
	var at time.Time
	runner := NewRunner(nil, func(context.Context, *labpb.MonitoringRequest) (Stream, error) { return stream, nil }, store).
		WithCapacitySink(func(_ context.Context, c *labpb.CapacityResponse, observed time.Time) error {
			got, at = c, observed
			return io.ErrUnexpectedEOF
		})
	if err := runner.consume(context.Background()); err != io.EOF {
		t.Fatalf("a failing sink must not stop the stream: %v", err)
	}
	if got == nil || got.GetCpuQuotaMillicores() != 8000 || !at.Equal(time.UnixMilli(1_700_000_000_000)) || len(store.capacities) != 1 {
		t.Fatalf("sink got %+v at %v, observations %d", got, at, len(store.capacities))
	}
}

func TestFeaturesSinkReceivesTheReportedFeatures(t *testing.T) {
	store := &recordingStore{}
	stream := &scriptedStream{updates: []*labpb.MonitoringUpdate{{
		AgentId: "agent-a", Sequence: 1, ObservedAtUnixMs: 1_700_000_000_000, SchemaVersion: 1, Snapshot: true,
		Features: &labpb.FeaturesResponse{Tenant: "platform", StatePersistence: &labpb.StatePersistenceFeature{Available: true}},
	}}}
	var got *labpb.FeaturesResponse
	var at time.Time
	runner := NewRunner(nil, func(context.Context, *labpb.MonitoringRequest) (Stream, error) { return stream, nil }, store).
		WithFeaturesSink(func(_ context.Context, f *labpb.FeaturesResponse, observed time.Time) error {
			got, at = f, observed
			return io.ErrUnexpectedEOF
		})
	if err := runner.consume(context.Background()); err != io.EOF {
		t.Fatalf("a failing sink must not stop the stream: %v", err)
	}
	if got == nil || !got.GetStatePersistence().GetAvailable() || !at.Equal(time.UnixMilli(1_700_000_000_000)) {
		t.Fatalf("sink got %+v at %v", got, at)
	}
}

type linkRecorder struct{ ups, downs int }

func (l *linkRecorder) Down(error) { l.downs++ }
func (l *linkRecorder) Up()        { l.ups++ }

func TestLinkSinkHearsUpOnceWhenTheAgentDeliversAndNeverForAnOpenFailure(t *testing.T) {
	link := &linkRecorder{}
	store := &recordingStore{}
	stream := &scriptedStream{updates: []*labpb.MonitoringUpdate{update("e1", 1, true, "group-a"), update("e1", 2, false, "group-a")}}
	var requests []*labpb.MonitoringRequest
	runner := NewRunner(nil, openOnce(stream, &requests), store).WithLinkSink(link)
	if err := runner.consume(context.Background()); err != io.EOF {
		t.Fatalf("consume error = %v, want EOF", err)
	}
	if link.ups != 1 || link.downs != 0 {
		t.Fatalf("link up/down = %d/%d, want 1/0 (up once, not per message)", link.ups, link.downs)
	}

	failing := &linkRecorder{}
	broken := NewRunner(nil, func(context.Context, *labpb.MonitoringRequest) (Stream, error) { return nil, io.ErrClosedPipe }, store).WithLinkSink(failing)
	if err := broken.consume(context.Background()); err != io.ErrClosedPipe {
		t.Fatalf("consume error = %v, want the open error", err)
	}
	if failing.ups != 0 {
		t.Fatalf("a link that never opened must not report up, got %d", failing.ups)
	}
}

func TestErrorsSinkReceivesTheAgentsErrorJournalReport(t *testing.T) {
	var got []*labpb.ErrorJournal
	stream := &scriptedStream{updates: []*labpb.MonitoringUpdate{
		{AgentId: "agent-a", Sequence: 1, ObservedAtUnixMs: time.Now().UnixMilli(), SchemaVersion: 1, Snapshot: true,
			Errors: &labpb.ErrorJournal{ClientCertNotAfterUnix: 42, DeployFailures: []*labpb.DeployFailure{{LabGroup: "g", ReasonCode: "ImagePull"}}}},
		update("", 2, false),
	}}
	var requests []*labpb.MonitoringRequest
	runner := NewRunner(nil, openOnce(stream, &requests), &recordingStore{}).WithErrorsSink(func(_ context.Context, r *labpb.ErrorJournal) { got = append(got, r) })
	_ = runner.consume(context.Background())
	if len(got) != 1 || got[0].GetClientCertNotAfterUnix() != 42 || got[0].GetDeployFailures()[0].GetReasonCode() != "ImagePull" {
		t.Fatalf("errors sink got %#v, want the one report", got)
	}
}

func TestSeenSinkHearsMessagesWithoutCapacityOnly(t *testing.T) {
	store := &recordingStore{}
	first := update("e1", 1, true, "group-a")
	first.Capacity = &labpb.CapacityResponse{Tenant: "platform"}
	stream := &scriptedStream{updates: []*labpb.MonitoringUpdate{first, update("e1", 2, false, "group-a"), update("e1", 3, false, "group-a")}}
	seen := 0
	runner := NewRunner(nil, func(context.Context, *labpb.MonitoringRequest) (Stream, error) { return stream, nil }, store).
		WithSeenSink(func(context.Context, time.Time) { seen++ })
	if err := runner.consume(context.Background()); err != io.EOF {
		t.Fatalf("consume error = %v", err)
	}
	if seen != 2 {
		t.Fatalf("only the two messages without a capacity refresh the agent: heard %d", seen)
	}
}

type reservationReport struct {
	snapshot bool
	ids      []string
	deleted  []string
}

// The reservations of a message reach their sink (all of them in a snapshot, the deleted ones by id); a deleted
// reservation belongs to no lab group.
func TestReservationsSinkReceivesReservationsAndDeletes(t *testing.T) {
	store := &recordingStore{}
	first := update("e1", 1, true, "group-a")
	first.Reservations = []*labpb.Reservation{{Id: "r-1"}, {Id: "r-2"}}
	second := update("e1", 2, false)
	second.DeletedKeys = []*labpb.MonitoringDeletedKey{{Kind: "Reservation", Name: "r-2"}}
	third := update("e1", 3, false, "group-a") // no reservation news: the sink is not called
	stream := &scriptedStream{updates: []*labpb.MonitoringUpdate{first, second, third}}
	var got []reservationReport
	runner := NewRunner(nil, func(context.Context, *labpb.MonitoringRequest) (Stream, error) { return stream, nil }, store).
		WithReservationsSink(func(_ context.Context, snapshot bool, rs []*labpb.Reservation, deleted []string) error {
			r := reservationReport{snapshot: snapshot, deleted: deleted}
			for _, v := range rs {
				r.ids = append(r.ids, v.GetId())
			}
			got = append(got, r)
			return nil
		})
	if err := runner.consume(context.Background()); err != io.EOF {
		t.Fatalf("consume error = %v", err)
	}
	if len(got) != 2 || !got[0].snapshot || len(got[0].ids) != 2 || got[1].snapshot || len(got[1].deleted) != 1 || got[1].deleted[0] != "r-2" {
		t.Fatalf("reservation reports %+v", got)
	}
	for _, applied := range store.applied {
		if applied.group == "" {
			t.Fatalf("a deleted reservation became a lab group update: %+v", store.applied)
		}
	}
}
