package labagent

import (
	"testing"
	"time"

	"github.com/gofrs/uuid"

	labpb "github.com/cybericebox/laboratory/pkg/agent/protobuf"
)

func TestStreamLabStatusFollowsTheStream(t *testing.T) {
	f := &Fleet{}
	m := &Member{ID: uuid.Must(uuid.NewV7()), Features: &FeatureCell{}}
	lab := func(ready bool) *labpb.Lab {
		return &labpb.Lab{Namespace: "ns", Name: "l1", LabGroupName: "g", Status: &labpb.LabStatus{Phase: "Provisioning", Ready: ready}}
	}
	if _, ok := f.StreamLabStatus("g", "l1"); ok {
		t.Fatal("nothing reported yet")
	}
	f.ObserveStreamLabs(m, true, []*labpb.Lab{lab(false)}, nil, time.Now())
	if st, ok := f.StreamLabStatus("g", "l1"); !ok || st.Ready {
		t.Fatalf("snapshot status = %+v, %v", st, ok)
	}
	f.ObserveStreamLabs(m, false, []*labpb.Lab{lab(true)}, nil, time.Now())
	if st, ok := f.StreamLabStatus("g", "l1"); !ok || !st.Ready {
		t.Fatalf("delta status = %+v, %v; want ready", st, ok)
	}
	f.SetStreamDown(m.ID, true)
	if f.StreamsAllLive() {
		t.Fatal("a down stream is not live")
	}
	if _, ok := f.StreamLabStatus("g", "l1"); ok {
		t.Fatal("a down stream must not be believed")
	}
	f.SetStreamDown(m.ID, false)
	f.ObserveStreamLabs(m, false, nil, []*labpb.MonitoringDeletedKey{{Kind: "lab", LabGroupName: "g", Name: "l1"}}, time.Now())
	if _, ok := f.StreamLabStatus("g", "l1"); ok {
		t.Fatal("a deleted lab must be forgotten")
	}
	f.ObserveStreamLabs(m, false, []*labpb.Lab{lab(true)}, nil, time.Now())
	f.ObserveStreamLabs(m, true, nil, nil, time.Now())
	if _, ok := f.StreamLabStatus("g", "l1"); ok {
		t.Fatal("a snapshot replaces what the agent reported before")
	}
}
