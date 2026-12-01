package lab

import (
	"context"
	"io"
	"testing"
	"time"

	labpb "github.com/cybericebox/laboratory/pkg/agent/protobuf"
)

func labUpdate(sequence int64, snapshot bool, ready bool, cpu, memory int64) *labpb.MonitoringUpdate {
	u := update("e1", sequence, snapshot)
	u.Labs = []*labpb.Lab{{Namespace: "ns", Name: "lab-1", LabGroupName: "group-a", Status: &labpb.LabStatus{
		Phase: "Ready", Ready: ready,
		Devices: []*labpb.LabDeviceStatus{{Name: "web", Ready: true, UsageAvailable: true, CpuMillicores: cpu, MemoryBytes: memory}},
	}}}
	return u
}

func TestUsageJitterWritesNothing(t *testing.T) {
	store := &recordingStore{}
	stream := &scriptedStream{updates: []*labpb.MonitoringUpdate{
		labUpdate(1, true, true, 100, 100<<20),
		labUpdate(2, false, true, 110, 103<<20),  // under both steps
		labUpdate(3, false, true, 95, 98<<20),    // still under a step from the stored values
		labUpdate(4, false, true, 400, 100<<20),  // CPU moved by more than a step: a change
		labUpdate(5, false, true, 410, 101<<20),  // jitter again
		labUpdate(6, false, false, 410, 101<<20), // readiness flipped: a change
	}}
	var requests []*labpb.MonitoringRequest
	runner := NewRunner(nil, openOnce(stream, &requests), store)
	if err := runner.consume(context.Background()); err != io.EOF {
		t.Fatalf("consume error = %v, want EOF", err)
	}
	var sequences []int64
	for _, a := range store.applied {
		sequences = append(sequences, a.sequence)
	}
	want := []int64{1, 4, 6}
	if len(sequences) != len(want) || len(store.appended) != len(want) {
		t.Fatalf("applied %v, appended %d rows, want sequences %v", sequences, len(store.appended), want)
	}
	for i := range want {
		if sequences[i] != want[i] {
			t.Fatalf("applied %v, want %v", sequences, want)
		}
	}
}

func TestUsageGateKeepsTheFirstDeltaAfterAReconnect(t *testing.T) {
	store := &recordingStore{}
	runner := NewRunner(nil, nil, store)
	runner.usage.reset()
	u := labUpdate(2, false, true, 100, 100<<20)
	u.ObservedAtUnixMs = time.Now().UnixMilli()
	if err := runner.persist(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	if len(store.applied) != 1 {
		t.Fatalf("a delta with no reference must be stored, applied = %d", len(store.applied))
	}
}
