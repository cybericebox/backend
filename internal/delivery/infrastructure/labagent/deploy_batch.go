package labagent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/uuid"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	labclient "github.com/cybericebox/laboratory/pkg/agent/client"
	labpb "github.com/cybericebox/laboratory/pkg/agent/protobuf"

	exerciseModel "github.com/cybericebox/backend/internal/model/exercise"
	infraModel "github.com/cybericebox/backend/internal/model/infrastructure"
)

// A batch deploy sends the labs of one agent in a few calls instead of four to six calls per lab. One CreateLabs call
// carries at most deployChunkItems labs (the agent takes labclient.MaxItems) and at most deployChunkBytes of request
// (the agent reads labclient.MaxRequestSize), so one lost call costs a bounded part of the batch.
// The stand run (laboratory hack/stand/launch-speed.sh) tunes both numbers.
const (
	deployChunkItems = 500
	deployChunkBytes = labclient.MaxRequestSize * 3 / 4
)

// batchLab is one lab of a batch with the context the fleet prepared for it (sizes, placement need, reservations).
type batchLab struct {
	ctx   context.Context
	group string
	lab   string
	meta  infraModel.LabMeta
	topo  exerciseModel.Topology
}

// batchStage is a lab of a batch on its way: what is built once and what the later calls need.
type batchStage struct {
	idx              int
	in               batchLab
	needVPN          bool
	needInternet     bool
	servers          infraModel.GroupServers
	build            LabBuild
	specJSON         []byte
	expectedGroupUID string
}

// batchGroup is one lab group of a batch: created once, whatever number of its labs the batch carries.
type batchGroup struct {
	name         string
	stages       []*batchStage
	needVPN      bool
	needInternet bool
	internet     bool
	err          error
	live         *labpb.LabGroup
}

// deployBatch creates the labs of a batch on this agent: one CreateLabGroups for the groups that need it, one wait until
// all their namespaces exist, one UpdateLabGroups for the switches, the BeforeCreate of every managed lab, then CreateLabs
// in chunks of labs that share a variant. The answer holds one error (or nil) per lab, in order. A whole call that fails
// for a reason about the transport gives every lab of the call that error; any other whole-call refusal is split until the
// lab that causes it is alone, so one bad lab never fails the others.
func (c *Client) deployBatch(ctx context.Context, labs []batchLab) []error {
	errs := make([]error, len(labs))
	started := time.Now()
	var stats batchStats
	stats.labs = len(labs)
	defer func() {
		for _, e := range errs {
			if e == nil {
				stats.ok++
			} else {
				stats.failed++
			}
		}
		stats.total = time.Since(started)
		stats.log()
	}()

	var stages []*batchStage
	for i, l := range labs {
		st, err := c.stageLab(i, l)
		if err != nil {
			errs[i] = err
			continue
		}
		stages = append(stages, st)
	}
	groups := groupStages(stages)
	stats.groups = len(groups)

	t := time.Now()
	c.createGroups(ctx, groups)
	stats.createGroups = time.Since(t)

	t = time.Now()
	c.awaitGroups(ctx, groups)
	stats.namespaceWait = time.Since(t)

	t = time.Now()
	c.turnOnServers(ctx, groups)
	stats.servers = time.Since(t)
	for _, g := range groups {
		if g.err != nil {
			for _, st := range g.stages {
				errs[st.idx] = g.err
			}
		}
	}

	// A managed lab is recorded before it is sent: the dispatch carries the group identity and the definition hash.
	t = time.Now()
	var sends []labSend
	for _, g := range groups {
		if g.err != nil {
			continue
		}
		for _, st := range g.stages {
			if st.in.meta.InitialLifecycle != nil {
				if g.live.GetUid() == "" {
					errs[st.idx] = fmt.Errorf("managed create group identity unavailable")
					continue
				}
				st.expectedGroupUID = g.live.GetUid()
				hash, err := labclient.CreationDefinitionHash(st.specJSON, st.in.meta.DeployGroup, nil)
				if err == nil {
					err = st.in.meta.BeforeCreate(st.in.ctx, infraModel.LabCreateDispatch{GroupUID: st.expectedGroupUID, DefinitionHash: hash})
				}
				if err != nil {
					errs[st.idx] = err
					continue
				}
			}
			sends = append(sends, newLabSend(st))
		}
	}
	// Labs go in the order of the batch inside a variant; variants are kept together so each is sent once per call.
	sort.SliceStable(sends, func(i, j int) bool { return sends[i].key < sends[j].key })
	stats.beforeCreate = time.Since(t)

	t = time.Now()
	for _, chunk := range chunkSends(sends) {
		stats.createCalls++
		for i, err := range c.createLabsChunk(ctx, chunk, &stats) {
			errs[chunk[i].idx] = err
		}
	}
	stats.createLabs = time.Since(t)
	return errs
}

// stageLab builds what a lab sends and what its group needs, as DeployLab does before its first call.
func (c *Client) stageLab(idx int, l batchLab) (*batchStage, error) {
	meta := l.meta
	if meta.InitialLifecycle != nil &&
		(meta.InitialLifecycle.OperationID == uuid.Nil || meta.InitialLifecycle.Revision != 1 || meta.BeforeCreate == nil) {
		return nil, fmt.Errorf("managed initial lifecycle requires a persisted operation and revision1")
	}
	st := &batchStage{idx: idx, in: l}
	st.needVPN, st.needInternet = l.topo.HasGateway(exerciseModel.DeviceTypeVPNGateway), l.topo.HasGateway(exerciseModel.DeviceTypeInternetGateway)
	servers, _ := infraModel.GroupServersFrom(l.ctx)
	st.servers = infraModel.GroupServers{
		VPN: true, Internet: servers.Internet || st.needInternet || infraModel.PlacementNeedFrom(l.ctx).Plan.InternetLabs > 0,
	}
	build, err := BuildLabFor(l.topo, meta.Checks, meta.AgentEnforcesVPNReverse)
	if err != nil {
		return nil, fmt.Errorf("build lab spec: %w", err)
	}
	st.build, st.specJSON = build, build.SpecJSON
	if meta.InitialLifecycle != nil {
		var spec labSpec
		if err = json.Unmarshal(st.specJSON, &spec); err != nil {
			return nil, err
		}
		spec.Lifecycle = &labInitialLifecycle{
			DesiredState: "Running",
			OperationID:  meta.InitialLifecycle.OperationID.String(),
			Revision:     meta.InitialLifecycle.Revision,
		}
		if st.specJSON, err = json.Marshal(spec); err != nil {
			return nil, err
		}
	}
	return st, nil
}

func groupStages(stages []*batchStage) []*batchGroup {
	var out []*batchGroup
	by := map[string]*batchGroup{}
	for _, st := range stages {
		g := by[st.in.group]
		if g == nil {
			g = &batchGroup{name: st.in.group}
			by[g.name] = g
			out = append(out, g)
		}
		g.stages = append(g.stages, st)
		g.needVPN = g.needVPN || st.needVPN
		g.needInternet = g.needInternet || st.needInternet
		g.internet = g.internet || st.servers.Internet
	}
	return out
}

// createGroups makes every group of the batch in one call (more only above the item limit). A group that exists with
// another spec is adopted as it is, as a single deploy does.
func (c *Client) createGroups(ctx context.Context, groups []*batchGroup) {
	for start := 0; start < len(groups); start += labclient.MaxItems {
		part := groups[start:min(start+labclient.MaxItems, len(groups))]
		items := make([]*labpb.LabGroupItem, len(part))
		for i, g := range part {
			first := g.stages[0]
			gctx := infraModel.WithGroupServers(first.in.ctx, infraModel.GroupServers{VPN: true, Internet: g.internet})
			items[i] = groupItem(gctx, g.name, first.in.meta.GroupLabels, first.in.meta.GroupPartID)
		}
		res, err := c.CreateLabGroups(ctx, &labpb.CreateLabGroupsRequest{Labels: c.requestLabels(), Items: items})
		if err != nil {
			err = agentErr("create lab group", err)
			for _, g := range part {
				g.err = err
			}
			continue
		}
		if len(res.GetResults()) != len(part) {
			err = fmt.Errorf("create lab group: %d results for %d items", len(res.GetResults()), len(part))
			for _, g := range part {
				g.err = err
			}
			continue
		}
		for i, g := range part {
			g.err = resultErr("create lab group", res.GetResults()[i])
			if g.err != nil && strings.Contains(g.err.Error(), groupSpecDiffers) {
				first := g.stages[0]
				gctx := infraModel.WithGroupServers(first.in.ctx, infraModel.GroupServers{VPN: true, Internet: g.internet})
				g.err = c.adoptExistingGroup(gctx, g.name, g.err)
			}
		}
	}
}

// awaitGroups waits, once for all the groups, until each has its namespace, bounded by namespaceWait. A group that does
// not make it (or is unknown, or cannot be read) fails only its own labs.
func (c *Client) awaitGroups(ctx context.Context, groups []*batchGroup) {
	pending := map[string]*batchGroup{}
	var order []string
	for _, g := range groups {
		if g.err == nil {
			pending[g.name] = g
			order = append(order, g.name)
		}
	}
	if len(pending) == 0 {
		return
	}
	failAll := func(mk func(name string) error) {
		for name, g := range pending {
			g.err = mk(name)
		}
	}
	deadline := time.NewTimer(namespaceWait)
	defer deadline.Stop()
	tick := time.NewTicker(namespacePollTick)
	defer tick.Stop()
	for {
		names := make([]string, 0, len(pending))
		for _, n := range order {
			if pending[n] != nil {
				names = append(names, n)
			}
		}
		listed := map[string]*labpb.LabGroup{}
		var listErr error
		for start := 0; start < len(names); start += labclient.MaxItems {
			refs := make([]*labpb.ItemRef, 0, labclient.MaxItems)
			for _, n := range names[start:min(start+labclient.MaxItems, len(names))] {
				refs = append(refs, &labpb.ItemRef{Name: n})
			}
			list, err := c.ListLabGroups(ctx, &labpb.ListRequest{Items: refs})
			if err != nil {
				listErr = fmt.Errorf("get lab group: %w", err)
				break
			}
			for _, g := range list.GetItems() {
				listed[g.GetName()] = g
			}
		}
		if listErr != nil {
			failAll(func(string) error { return listErr })
			return
		}
		for _, n := range names {
			g := listed[n]
			switch {
			case g == nil:
				pending[n].err = fmt.Errorf("get lab group %q: %w", n, errNotFound)
				delete(pending, n)
			case g.GetStatus().GetNamespace() != "":
				pending[n].live = g
				delete(pending, n)
			}
		}
		if len(pending) == 0 {
			return
		}
		select {
		case <-ctx.Done():
			failAll(func(string) error { return ctx.Err() })
			return
		case <-deadline.C:
			failAll(func(n string) error {
				return fmt.Errorf("lab group %q namespace not provisioned within %s", n, namespaceWait)
			})
			return
		case <-tick.C:
		}
	}
}

// turnOnServers switches on, in one call, what the labs of the ready groups need (see ensureServersOn).
func (c *Client) turnOnServers(ctx context.Context, groups []*batchGroup) {
	var todo []*batchGroup
	var items []*labpb.UpdateLabGroupItem
	for _, g := range groups {
		if g.err != nil || g.live == nil || (!g.needVPN && !g.needInternet) {
			continue
		}
		if changes := serverChanges(g.live, g.needVPN, g.needInternet); changes != nil {
			todo = append(todo, g)
			items = append(items, &labpb.UpdateLabGroupItem{Name: g.name, Changes: changes})
		}
	}
	for start := 0; start < len(todo); start += labclient.MaxItems {
		end := min(start+labclient.MaxItems, len(todo))
		res, err := c.UpdateLabGroups(ctx, &labpb.UpdateLabGroupsRequest{Items: items[start:end]})
		for i, g := range todo[start:end] {
			switch {
			case err != nil:
				g.err = agentErr("turn on the lab group servers", err)
			case len(res.GetResults()) != end-start:
				g.err = fmt.Errorf("turn on the lab group servers: %d results for %d items", len(res.GetResults()), end-start)
			default:
				g.err = resultErr("turn on the lab group servers", res.GetResults()[i])
			}
		}
	}
}

// labSend is a lab ready to go into a CreateLabs call. key names its variant (spec and credentials).
type labSend struct {
	idx   int
	key   string
	spec  []byte
	creds []*labpb.RegistryCredential
	item  *labpb.LabItem
}

func newLabSend(st *batchStage) labSend {
	meta := st.in.meta
	creds := registryCredentials(meta.PullCredentials)
	h := sha256.New()
	h.Write(st.specJSON)
	for _, cr := range creds {
		h.Write([]byte{0})
		h.Write([]byte(cr.GetRegistry() + "\x00" + cr.GetUsername() + "\x00" + cr.GetPassword()))
	}
	return labSend{
		idx: st.idx, key: string(h.Sum(nil)), spec: st.specJSON, creds: creds,
		item: &labpb.LabItem{
			ExpectedGroupUid: st.expectedGroupUID,
			LabGroup:         st.in.group,
			Name:             st.in.lab,
			Env:              st.build.Env,
			Bootstrap:        st.build.Bootstrap,
			Checks:           st.build.Checks,
			Labels:           withVPNReverseLabel(meta.Labels, st.in.topo, st.build.ReverseSent),
			DeployGroup:      meta.DeployGroup,
			ReservationId:    meta.PartID,
		},
	}
}

// chunkSends cuts the sends into calls under the item and size limits; a lab alone above the size limit still goes (the
// agent answers for it).
func chunkSends(sends []labSend) [][]labSend {
	var out [][]labSend
	var cur []labSend
	size := 0
	seen := map[string]bool{}
	for _, s := range sends {
		add := proto.Size(s.item) + 8
		if !seen[s.key] {
			add += len(s.spec) + 16
			for _, cr := range s.creds {
				add += proto.Size(cr) + 4
			}
		}
		if len(cur) > 0 && (len(cur) >= deployChunkItems || size+add > deployChunkBytes) {
			out = append(out, cur)
			cur, size, seen = nil, 0, map[string]bool{}
			add = proto.Size(s.item) + 8 + len(s.spec) + 16
			for _, cr := range s.creds {
				add += proto.Size(cr) + 4
			}
		}
		cur = append(cur, s)
		size += add
		seen[s.key] = true
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

func labsRequest(labels map[string]string, sends []labSend) *labpb.CreateLabsRequest {
	req := &labpb.CreateLabsRequest{Labels: labels}
	ids := map[string]string{}
	for _, s := range sends {
		id, ok := ids[s.key]
		if !ok {
			id = fmt.Sprintf("v%d", len(ids))
			ids[s.key] = id
			req.Variants = append(req.Variants, &labpb.LabVariant{VariantId: id, SpecJson: s.spec, RegistryCredentials: s.creds})
		}
		item := proto.Clone(s.item).(*labpb.LabItem)
		item.VariantId = id
		req.Items = append(req.Items, item)
	}
	return req
}

// createLabsChunk sends one call and returns an error (or nil) per lab of it.
func (c *Client) createLabsChunk(ctx context.Context, sends []labSend, stats *batchStats) []error {
	out, refusal := c.tryLabsChunk(ctx, sends, stats)
	if refusal != nil {
		out = make([]error, len(sends))
		e := agentErr("create lab", refusal)
		for i := range out {
			out[i] = e
		}
	}
	return out
}

// itemOfRefusal reads which item the agent names in a refusal of the whole call ("item 3 (group/lab): ..."); false when
// it names none.
var itemOfRefusal = regexp.MustCompile(`^item (\d+)\b`)

func failingItem(err error, n int) (int, bool) {
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.InvalidArgument {
		return 0, false
	}
	m := itemOfRefusal.FindStringSubmatch(st.Message())
	if m == nil {
		return 0, false
	}
	i, convErr := strconv.Atoi(m[1])
	if convErr != nil || i < 0 || i >= n {
		return 0, false
	}
	return i, true
}

// tryLabsChunk sends one call. refusal is set (and out is nil) when the call as a whole has no verdict per lab: the agent
// does not answer, a single lab is refused, or every part of the call is refused for the same reason (a systemic refusal
// that splitting cannot cure). A refusal that names the failing lab drops exactly that lab and sends the rest again; one
// that names none is split by halves until the lab that causes it is alone.
func (c *Client) tryLabsChunk(ctx context.Context, sends []labSend, stats *batchStats) (out []error, refusal error) {
	res, err := c.CreateLabs(ctx, labsRequest(c.requestLabels(), sends))
	return c.settleLabsChunk(ctx, sends, res, err, stats)
}

// settleLabsChunk reads the answer of the call that carried sends (see tryLabsChunk).
func (c *Client) settleLabsChunk(ctx context.Context, sends []labSend, res *labpb.BatchResult, err error, stats *batchStats) (out []error, refusal error) {
	if err != nil {
		if wholeCallFailure(err) || len(sends) == 1 {
			return nil, err
		}
		stats.splitCalls++
		if bad, named := failingItem(err, len(sends)); named {
			out = make([]error, len(sends))
			out[bad] = agentErr("create lab", err)
			rest := make([]labSend, 0, len(sends)-1)
			restIdx := make([]int, 0, len(sends)-1)
			for i, s := range sends {
				if i != bad {
					rest = append(rest, s)
					restIdx = append(restIdx, i)
				}
			}
			for j, e := range c.createLabsChunk(ctx, rest, stats) {
				out[restIdx[j]] = e
			}
			return out, nil
		}
		mid := len(sends) / 2
		// Both halves are sent first: when both are refused with the same code the refusal is systemic (the labs share
		// what the agent refuses) and splitting further would only repeat it.
		leftRes, leftErr := c.CreateLabs(ctx, labsRequest(c.requestLabels(), sends[:mid]))
		rightRes, rightErr := c.CreateLabs(ctx, labsRequest(c.requestLabels(), sends[mid:]))
		if leftErr != nil && rightErr != nil && status.Code(leftErr) == status.Code(rightErr) {
			return nil, err
		}
		left, leftRefusal := c.settleLabsChunk(ctx, sends[:mid], leftRes, leftErr, stats)
		right, rightRefusal := c.settleLabsChunk(ctx, sends[mid:], rightRes, rightErr, stats)
		fill := func(part []error, refusal error, n int) []error {
			if refusal == nil {
				return part
			}
			part = make([]error, n)
			e := agentErr("create lab", refusal)
			for i := range part {
				part[i] = e
			}
			return part
		}
		return append(fill(left, leftRefusal, mid), fill(right, rightRefusal, len(sends)-mid)...), nil
	}
	out = make([]error, len(sends))
	if len(res.GetResults()) != len(sends) {
		e := fmt.Errorf("create lab: %d results for %d items", len(res.GetResults()), len(sends))
		for i := range out {
			out[i] = e
		}
		return out, nil
	}
	for i, r := range res.GetResults() {
		out[i] = resultErr("create lab", r)
	}
	return out, nil
}

// wholeCallFailure tells a call that did not reach a verdict about its labs (the agent does not answer, is busy or is
// waiting) from a refusal of the request: the first one is the same for every lab of the call.
func wholeCallFailure(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || labclient.IsTerminating(err) {
		return true
	}
	if st, ok := status.FromError(err); ok {
		switch st.Code() {
		case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled, codes.ResourceExhausted, codes.Aborted:
			return true
		}
	}
	return false
}

// batchStats are the stage durations of one batch on one agent; they split a launch into the dispatch of the backend and
// the work the laboratory does afterwards.
type batchStats struct {
	labs, groups, ok, failed, createCalls, splitCalls int
	createGroups, namespaceWait, servers              time.Duration
	beforeCreate, createLabs, total                   time.Duration
}

func (s batchStats) log() {
	log.Info().
		Int("labs", s.labs).Int("groups", s.groups).Int("ok", s.ok).Int("failed", s.failed).
		Int("create_labs_calls", s.createCalls).Int("split_calls", s.splitCalls).
		Dur("create_groups", s.createGroups).Dur("namespace_wait", s.namespaceWait).Dur("servers", s.servers).
		Dur("before_create", s.beforeCreate).Dur("create_labs", s.createLabs).Dur("total", s.total).
		Msg("Lab batch deployed on an agent")
}
