package labagent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	labclient "github.com/cybericebox/laboratory/pkg/agent/client"
	labpb "github.com/cybericebox/laboratory/pkg/agent/protobuf"

	exerciseModel "github.com/cybericebox/backend/internal/model/exercise"
	infraModel "github.com/cybericebox/backend/internal/model/infrastructure"
)

// batchAgent is a LabManager that keeps every call: groups it creates are ready at once unless named in stuck.
type batchAgent struct {
	labpb.LabManagerClient
	mu          sync.Mutex
	events      []string // "groups", "list", "update", "create", plus what tests append
	groupCalls  []*labpb.CreateLabGroupsRequest
	listCalls   int
	updateCalls int
	labCalls    []*labpb.CreateLabsRequest
	groups      map[string]*labpb.LabGroup
	stuck       map[string]bool // groups that never get a namespace
	failItem    map[string]string
	refuseNamed string // a call that carries this lab is refused as a whole
	nameItem    bool   // the refusal names the item by index, as the agent does
	refuseAll   bool   // every call is refused as a whole, naming no item
	callErr     error
}

func newBatchAgent() *batchAgent {
	return &batchAgent{groups: map[string]*labpb.LabGroup{}, stuck: map[string]bool{}, failItem: map[string]string{}}
}

func (a *batchAgent) Close() error { return nil }

func (a *batchAgent) CreateLabGroups(_ context.Context, in *labpb.CreateLabGroupsRequest, _ ...grpc.CallOption) (*labpb.BatchResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, "groups")
	a.groupCalls = append(a.groupCalls, in)
	out := &labpb.BatchResult{}
	for _, it := range in.GetItems() {
		g := &labpb.LabGroup{Name: it.GetName(), Uid: "uid-" + it.GetName(), VpnEnabled: it.VpnEnabled != nil && *it.VpnEnabled}
		if !a.stuck[it.GetName()] {
			g.Status = &labpb.LabGroupStatus{Namespace: "ns-" + it.GetName()}
		}
		a.groups[it.GetName()] = g
		out.Results = append(out.Results, &labpb.ItemResult{Ref: &labpb.ItemRef{Name: it.GetName()}, State: labpb.ItemState_ITEM_STATE_CREATED})
	}
	return out, nil
}

func (a *batchAgent) ListLabGroups(_ context.Context, in *labpb.ListRequest, _ ...grpc.CallOption) (*labpb.LabGroupList, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, "list")
	a.listCalls++
	out := &labpb.LabGroupList{}
	for _, ref := range in.GetItems() {
		if g := a.groups[ref.GetName()]; g != nil {
			out.Items = append(out.Items, g)
		}
	}
	return out, nil
}

func (a *batchAgent) UpdateLabGroups(_ context.Context, in *labpb.UpdateLabGroupsRequest, _ ...grpc.CallOption) (*labpb.BatchResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, "update")
	a.updateCalls++
	out := &labpb.BatchResult{}
	for _, it := range in.GetItems() {
		out.Results = append(out.Results, &labpb.ItemResult{Ref: &labpb.ItemRef{Name: it.GetName()}, State: labpb.ItemState_ITEM_STATE_UPDATED})
	}
	return out, nil
}

func (a *batchAgent) CreateLabs(_ context.Context, in *labpb.CreateLabsRequest, _ ...grpc.CallOption) (*labpb.BatchResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, "create")
	a.labCalls = append(a.labCalls, in)
	if a.callErr != nil {
		return nil, a.callErr
	}
	out := &labpb.BatchResult{}
	if a.refuseAll {
		return nil, status.Error(codes.InvalidArgument, "variant \"v0\": refused")
	}
	for i, it := range in.GetItems() {
		if a.refuseNamed != "" && it.GetName() == a.refuseNamed {
			if a.nameItem {
				return nil, status.Errorf(codes.InvalidArgument, "item %d (%s/%s): invalid", i, it.GetLabGroup(), it.GetName())
			}
			return nil, status.Error(codes.InvalidArgument, "invalid lab "+it.GetName())
		}
	}
	for _, it := range in.GetItems() {
		r := &labpb.ItemResult{Ref: &labpb.ItemRef{LabGroup: it.GetLabGroup(), Name: it.GetName()}, State: labpb.ItemState_ITEM_STATE_CREATED}
		if msg, bad := a.failItem[it.GetName()]; bad {
			r.State, r.Error = labpb.ItemState_ITEM_STATE_FAILED, msg
		}
		out.Results = append(out.Results, r)
	}
	return out, nil
}

func nodeTopology(image string) exerciseModel.Topology {
	return exerciseModel.Topology{Devices: []exerciseModel.Device{
		{Name: "web", Type: exerciseModel.DeviceTypeNode, Image: image},
		{ID: uuid.Must(uuid.NewV7()), Name: "attack", Type: exerciseModel.DeviceTypeVPNGateway},
	}}
}

func batchLabs(teams, perTeam int, topo func(i int) exerciseModel.Topology) []batchLab {
	var out []batchLab
	n := 0
	for t := 0; t < teams; t++ {
		for l := 0; l < perTeam; l++ {
			out = append(out, batchLab{ctx: context.Background(), group: fmt.Sprintf("team-%d", t), lab: fmt.Sprintf("lab-%d", n), topo: topo(n)})
			n++
		}
	}
	return out
}

func noErrors(t *testing.T, errs []error) {
	t.Helper()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("lab %d: %v", i, err)
		}
	}
}

func TestBatchCallsAreNotPerLab(t *testing.T) {
	a := newBatchAgent()
	labs := batchLabs(4, 3, func(i int) exerciseModel.Topology { return nodeTopology(fmt.Sprintf("img-%d", i%2)) })
	errs := newClient2(a).deployBatch(context.Background(), labs)
	noErrors(t, errs)
	if len(a.groupCalls) != 1 || len(a.groupCalls[0].GetItems()) != 4 {
		t.Fatalf("one CreateLabGroups for the 4 groups, got %d calls", len(a.groupCalls))
	}
	if a.listCalls != 1 || a.updateCalls != 0 {
		t.Fatalf("one shared namespace wait, no switch change: list=%d update=%d", a.listCalls, a.updateCalls)
	}
	if len(a.labCalls) != 1 || len(a.labCalls[0].GetItems()) != 12 || len(a.labCalls[0].GetVariants()) != 2 {
		t.Fatalf("one CreateLabs with 12 items and 2 variants, got %d calls", len(a.labCalls))
	}
	for _, it := range a.labCalls[0].GetItems() {
		found := false
		for _, v := range a.labCalls[0].GetVariants() {
			found = found || v.GetVariantId() == it.GetVariantId()
		}
		if !found {
			t.Fatalf("item %s names an unknown variant %q", it.GetName(), it.GetVariantId())
		}
	}
}

func TestBatchChunksUnderTheItemLimit(t *testing.T) {
	a := newBatchAgent()
	labs := batchLabs(3, 2*deployChunkItems/3+1, func(int) exerciseModel.Topology { return nodeTopology("img") })
	noErrors(t, newClient2(a).deployBatch(context.Background(), labs))
	want := (len(labs) + deployChunkItems - 1) / deployChunkItems
	if len(a.labCalls) != want || want < 2 {
		t.Fatalf("calls = %d, want %d (>1)", len(a.labCalls), want)
	}
	total := 0
	for _, c := range a.labCalls {
		if len(c.GetItems()) > deployChunkItems || len(c.GetItems()) > labclient.MaxItems {
			t.Fatalf("a call carries %d items", len(c.GetItems()))
		}
		total += len(c.GetItems())
	}
	if total != len(labs) {
		t.Fatalf("sent %d of %d", total, len(labs))
	}
}

func TestBatchPartialFailureMarksOnlyTheFailingLab(t *testing.T) {
	a := newBatchAgent()
	a.failItem["lab-4"] = "boom"
	labs := batchLabs(2, 4, func(int) exerciseModel.Topology { return nodeTopology("img") })
	errs := newClient2(a).deployBatch(context.Background(), labs)
	for i, err := range errs {
		if (i == 4) != (err != nil) {
			t.Fatalf("lab %d err = %v", i, err)
		}
	}
	if !strings.Contains(errs[4].Error(), "boom") {
		t.Fatalf("err = %v", errs[4])
	}
}

func TestBatchGroupWithoutNamespaceFailsOnlyItsLabs(t *testing.T) {
	oldWait, oldTick := namespaceWait, namespacePollTick
	namespaceWait, namespacePollTick = 60*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { namespaceWait, namespacePollTick = oldWait, oldTick })
	a := newBatchAgent()
	a.stuck["team-1"] = true
	labs := batchLabs(3, 2, func(int) exerciseModel.Topology { return nodeTopology("img") })
	errs := newClient2(a).deployBatch(context.Background(), labs)
	for i, err := range errs {
		inStuck := labs[i].group == "team-1"
		if inStuck != (err != nil) {
			t.Fatalf("lab %d (%s) err = %v", i, labs[i].group, err)
		}
		if inStuck && !strings.Contains(err.Error(), "namespace not provisioned within") {
			t.Fatalf("the error must read as a wait for the namespace: %v", err)
		}
	}
	if len(a.labCalls) != 1 || len(a.labCalls[0].GetItems()) != 4 {
		t.Fatalf("only the labs of ready groups are sent: %+v", a.labCalls)
	}
}

func TestBatchManagedLabsAreRecordedBeforeCreate(t *testing.T) {
	a := newBatchAgent()
	labs := batchLabs(2, 2, func(int) exerciseModel.Topology { return nodeTopology("img") })
	for i := range labs {
		name := labs[i].lab
		labs[i].meta = infraModel.LabMeta{
			InitialLifecycle: &infraModel.LabInitialLifecycle{OperationID: uuid.Must(uuid.NewV7()), Revision: 1},
			BeforeCreate: func(_ context.Context, d infraModel.LabCreateDispatch) error {
				a.mu.Lock()
				defer a.mu.Unlock()
				if d.GroupUID == "" || d.DefinitionHash == "" {
					return errors.New("dispatch without identity")
				}
				a.events = append(a.events, "before "+name)
				return nil
			},
		}
	}
	noErrors(t, newClient2(a).deployBatch(context.Background(), labs))
	before, create := 0, -1
	for i, e := range a.events {
		switch {
		case strings.HasPrefix(e, "before "):
			before++
			if create >= 0 {
				t.Fatalf("a dispatch was recorded after CreateLabs: %v", a.events)
			}
		case e == "create" && create < 0:
			create = i
		}
	}
	if before != len(labs) || create < 0 {
		t.Fatalf("before=%d create=%d events=%v", before, create, a.events)
	}
	// every managed lab has its own spec (its operation), so each carries its own variant
	if got := len(a.labCalls[0].GetVariants()); got != len(labs) {
		t.Fatalf("variants = %d", got)
	}
	for _, it := range a.labCalls[0].GetItems() {
		if it.GetExpectedGroupUid() == "" {
			t.Fatalf("item %s has no expected group uid", it.GetName())
		}
	}
}

func TestBatchBeforeCreateFailureKeepsThatLabOut(t *testing.T) {
	a := newBatchAgent()
	labs := batchLabs(1, 3, func(int) exerciseModel.Topology { return nodeTopology("img") })
	for i := range labs {
		fail := i == 1
		labs[i].meta = infraModel.LabMeta{
			InitialLifecycle: &infraModel.LabInitialLifecycle{OperationID: uuid.Must(uuid.NewV7()), Revision: 1},
			BeforeCreate: func(context.Context, infraModel.LabCreateDispatch) error {
				if fail {
					return errors.New("db down")
				}
				return nil
			},
		}
	}
	errs := newClient2(a).deployBatch(context.Background(), labs)
	if errs[0] != nil || errs[2] != nil || errs[1] == nil {
		t.Fatalf("errs = %v", errs)
	}
	if len(a.labCalls[0].GetItems()) != 2 {
		t.Fatalf("sent %d items", len(a.labCalls[0].GetItems()))
	}
}

func TestBatchRefusedAsAWholeIsSplitToTheBadLab(t *testing.T) {
	a := newBatchAgent()
	a.refuseNamed = "lab-3"
	labs := batchLabs(2, 4, func(int) exerciseModel.Topology { return nodeTopology("img") })
	errs := newClient2(a).deployBatch(context.Background(), labs)
	for i, err := range errs {
		if (i == 3) != (err != nil) {
			t.Fatalf("lab %d err = %v", i, err)
		}
	}
}

func TestBatchRefusalThatNamesTheItemDropsOnlyThatItem(t *testing.T) {
	a := newBatchAgent()
	a.refuseNamed, a.nameItem = "lab-3", true
	labs := batchLabs(2, 4, func(int) exerciseModel.Topology { return nodeTopology("img") })
	errs := newClient2(a).deployBatch(context.Background(), labs)
	for i, err := range errs {
		if (i == 3) != (err != nil) {
			t.Fatalf("lab %d err = %v", i, err)
		}
	}
	if len(a.labCalls) != 2 || len(a.labCalls[1].GetItems()) != 7 {
		t.Fatalf("one refused call and one resend of the other 7, got %d calls", len(a.labCalls))
	}
}

func TestBatchSystemicRefusalIsNotSplitFurther(t *testing.T) {
	a := newBatchAgent()
	a.refuseAll = true
	labs := batchLabs(2, 4, func(int) exerciseModel.Topology { return nodeTopology("img") })
	errs := newClient2(a).deployBatch(context.Background(), labs)
	for i, err := range errs {
		if err == nil {
			t.Fatalf("lab %d must carry the refusal", i)
		}
	}
	if len(a.labCalls) != 3 {
		t.Fatalf("the call and its two halves, no more: %d calls", len(a.labCalls))
	}
}

func TestBatchTransportErrorGivesEveryLabOfTheCallThatError(t *testing.T) {
	a := newBatchAgent()
	a.callErr = status.Error(codes.Unavailable, "agent down")
	labs := batchLabs(2, 3, func(int) exerciseModel.Topology { return nodeTopology("img") })
	errs := newClient2(a).deployBatch(context.Background(), labs)
	if len(a.labCalls) != 1 {
		t.Fatalf("a transport error is not split: %d calls", len(a.labCalls))
	}
	for i, err := range errs {
		if status.Code(errors.Unwrap(err)) != codes.Unavailable && !strings.Contains(fmt.Sprint(err), "agent down") {
			t.Fatalf("lab %d err = %v", i, err)
		}
	}
}

func TestFleetDeployLabsChecksEachLabThenSendsOneBatch(t *testing.T) {
	a := newBatchAgent()
	m := &Member{ID: uuid.Must(uuid.NewV7()), Name: "env", Enabled: true, Client: newClient2(a)}
	fleet := NewFleet(nil, nil, m)
	var labs []infraModel.LabDeploy
	for i := 0; i < 6; i++ {
		labs = append(labs, infraModel.LabDeploy{Group: fmt.Sprintf("tu-%d", i%2), Lab: fmt.Sprintf("l-%d", i), Topology: nodeTopology("img")})
	}
	errs := fleet.DeployLabs(context.Background(), labs)
	noErrors(t, errs)
	if len(a.groupCalls) != 1 || len(a.labCalls) != 1 || len(a.labCalls[0].GetItems()) != 6 {
		t.Fatalf("groups=%d labs=%d", len(a.groupCalls), len(a.labCalls))
	}
}

func newClient2(a *batchAgent) *Client {
	return &Client{Client: labclient.Client(a), instance: "prod"}
}
