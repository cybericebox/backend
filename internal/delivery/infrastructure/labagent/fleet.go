package labagent

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	labpb "github.com/cybericebox/laboratory/pkg/agent/protobuf"

	"github.com/gofrs/uuid"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	eventLabModel "github.com/cybericebox/backend/internal/model/eventLab"
	exerciseModel "github.com/cybericebox/backend/internal/model/exercise"
	infraModel "github.com/cybericebox/backend/internal/model/infrastructure"
	labAccessModel "github.com/cybericebox/backend/internal/model/labAccess"
	resourcesModel "github.com/cybericebox/backend/internal/model/resources"
)

// Member is one agent of the fleet: its registry identity, whether new groups may be placed on it,
// and its client. Priority orders the agents (smaller first).
type Member struct {
	ID       uuid.UUID
	Name     string
	Priority int
	// Enabled agents receive new groups; a disabled one only serves the groups it already holds,
	// so they can be read and torn down.
	Enabled bool
	Client  *Client
	// Tenant is the agent's tenant name (its certificate CN) and the issuer of the lab access tokens;
	// AccessKeyID and AccessKey are the key that signs them. Empty for a member that cannot sign
	// (no key configured): its labs then get no web links.
	Tenant      string
	AccessKeyID string
	AccessKey   ed25519.PrivateKey
	// Features is what the agent last reported it offers the platform; shared by the copies of the member.
	Features *FeatureCell
	// Profiles is what the agent last reported about the node profiles it can run; shared by the copies of the member.
	Profiles *ProfileCell
}

// PlacementStore remembers which agent holds a lab group. A group lives on exactly one agent for
// its whole life: the whole team's group, labs and VPN clients come from the same cluster.
type PlacementStore interface {
	// Get returns the agent of the group; found is false for a group that is not placed yet.
	Get(ctx context.Context, group string) (agent uuid.UUID, found bool, err error)
	// Claim places the group on agent unless it is already placed, and returns the agent that holds
	// it afterwards (the winner when two callers race).
	Claim(ctx context.Context, group string, agent uuid.UUID) (uuid.UUID, error)
	// Release forgets the group after it was torn down.
	Release(ctx context.Context, group string) error
}

// Picker chooses the agent for a group that is not placed yet, among the enabled members ordered by
// priority. It must not return a member it did not get.
type Picker func(ctx context.Context, group string, members []*Member) (*Member, error)

// FirstByPriority places on the first agent of the priority order that answers its health check.
func FirstByPriority(ctx context.Context, _ string, members []*Member) (*Member, error) {
	var lastErr error
	for _, m := range members {
		if lastErr = m.Client.Health(ctx); lastErr == nil {
			return m, nil
		}
	}
	if lastErr != nil {
		return nil, fmt.Errorf("no healthy infrastructure agent: %w", lastErr)
	}
	return nil, infraModel.ErrInfrastructureUnavailable.Err()
}

// errNoPlacement marks a group the fleet does not know: it was never created.
var errNoPlacement = errors.New("lab group has no agent")

// Fleet is the infrastructure port over several agents: it finds the agent of a lab group and
// forwards the call to it, so the use cases address groups only and never agents. With one
// member it needs no placement store.
type Fleet struct {
	store  PlacementStore
	picker Picker
	// parts resolves the reservation a group or lab runs under to its agent and part id; nil: groups are placed
	// by the picker and carry no reservation.
	parts infraModel.PartResolver

	mu sync.RWMutex
	// prewarmSkipLogged remembers the agents whose cache-off skip was logged already.
	prewarmSkipLogged sync.Map
	// limitWarned remembers the agents whose proxy limits already caused a warning about the configured TTLs.
	limitWarned sync.Map
	members     []*Member // ordered by priority, then name
	// policy is the platform's device resources settings (the frame an agent must meet, the presets).
	policy resourcesModel.Policy
	// stream is the lab status the monitoring streams reported (see StreamLabStatus).
	stream streamLabs
}

// NewFleet builds a fleet. store may be nil only while the fleet has at most one member.
func NewFleet(store PlacementStore, picker Picker, members ...*Member) *Fleet {
	if picker == nil {
		picker = FirstByPriority
	}
	f := &Fleet{store: store, picker: picker, policy: resourcesModel.DefaultPolicy()}
	f.Replace(members)
	return f
}

// SetPartResolver wires the calendar's cluster reservations: a new group that names a reservation is placed on
// the agent of its unit, and every group and lab carries its part id.
func (f *Fleet) SetPartResolver(r infraModel.PartResolver) { f.parts = r }

// Replace swaps the members (a changed agent list). Clients of members that are gone are the
// caller's to close.
func (f *Fleet) Replace(members []*Member) {
	sorted := append([]*Member(nil), members...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Priority != sorted[j].Priority {
			return sorted[i].Priority < sorted[j].Priority
		}
		return sorted[i].Name < sorted[j].Name
	})
	f.mu.Lock()
	f.members = sorted
	f.mu.Unlock()
}

// Members returns the current members in priority order.
func (f *Fleet) Members() []*Member {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return append([]*Member(nil), f.members...)
}

func (f *Fleet) member(id uuid.UUID) *Member {
	for _, m := range f.Members() {
		if m.ID == id {
			return m
		}
	}
	return nil
}

// route finds the agent of an existing group. A fleet of one agent needs no lookup.
func (f *Fleet) route(ctx context.Context, group string) (*Client, error) {
	m, err := f.routeWith(ctx, group, false)
	if err != nil {
		return nil, err
	}
	return m.Client, nil
}

// memberOf finds the member that holds an existing group.
func (f *Fleet) memberOf(ctx context.Context, group string) (*Member, error) {
	return f.routeWith(ctx, group, false)
}

// routeWith is route; forCreate lets the search for an unrecorded group ignore an agent that does
// not answer (a new group may be placed while an agent is down), while a read must not conclude that
// a group is absent because an agent could not be asked.
func (f *Fleet) routeWith(ctx context.Context, group string, forCreate bool) (*Member, error) {
	members := f.Members()
	switch {
	case len(members) == 0:
		return nil, infraModel.ErrInfrastructureUnavailable.Err()
	case len(members) == 1:
		return members[0], nil
	case f.store == nil:
		return nil, errors.New("lab group placement store is not configured")
	}
	id, found, err := f.store.Get(ctx, group)
	if err != nil {
		return nil, fmt.Errorf("lab group placement: %w", err)
	}
	if !found {
		return f.locate(ctx, group, forCreate)
	}
	m := f.member(id)
	if m == nil {
		return nil, fmt.Errorf("lab group %q is placed on agent %s that is not in the fleet", group, id)
	}
	return m, nil
}

// locate finds a group that has no placement record by asking the agents: a group created while the
// fleet had one agent was never recorded. The agent that knows it is recorded now. A group no agent
// knows was never created.
func (f *Fleet) locate(ctx context.Context, group string, forCreate bool) (*Member, error) {
	var unreachable error
	for _, m := range f.Members() {
		if _, err := m.Client.getGroup(ctx, group); err != nil {
			if !errors.Is(err, errNotFound) && unreachable == nil {
				unreachable = err
			}
			continue
		}
		winner, err := f.store.Claim(ctx, group, m.ID)
		if err != nil {
			return nil, fmt.Errorf("place lab group: %w", err)
		}
		if winner == m.ID {
			return m, nil
		}
		if held := f.member(winner); held != nil {
			return held, nil
		}
		return nil, fmt.Errorf("lab group %q is placed on agent %s that is not in the fleet", group, winner)
	}
	if unreachable != nil && !forCreate {
		return nil, unreachable
	}
	return nil, fmt.Errorf("lab group %q: %w", group, errNoPlacement)
}

// memberForCreate finds the agent of a group, placing the group when it has none yet.
func (f *Fleet) memberForCreate(ctx context.Context, group string) (*Member, error) {
	m, err := f.routeWith(ctx, group, true)
	if err == nil {
		return m, nil
	}
	if !errors.Is(err, errNoPlacement) {
		return nil, err
	}
	// Only an agent that meets the platform requirements is used, and among them only one whose device
	// maxima hold what the group will run: a team lives on one agent.
	enabled := f.eligible()
	if len(enabled) == 0 {
		return nil, infraModel.ErrInfrastructureUnavailable.Err()
	}
	need := infraModel.PlacementNeedFrom(ctx)
	// A group lives on one agent for good: it goes only to an agent that can run every node profile the event's
	// tasks use. None: refuse now, nothing is created.
	runners, runnersErr := profileRunners(enabled, need.Profiles)
	if runnersErr != nil {
		return nil, runnersErr
	}
	enabled = runners
	if need.ConsoleLines || need.KernelLog {
		if enabled, err = consoleRunners(ctx, enabled, exerciseModel.LabNeeds{ConsoleLines: true, KernelLog: need.KernelLog}); err != nil {
			return nil, err
		}
	}
	if need.Known() {
		var fitting []*Member
		var worst *infraModel.FitViolation
		for _, m := range enabled {
			v := f.fitOf(m, need)
			if v == nil {
				fitting = append(fitting, m)
			} else if worst == nil || v.Max > worst.Max {
				worst = v
			}
		}
		if len(fitting) == 0 {
			return nil, noAgentFits(worst)
		}
		enabled = fitting
	}
	picked, err := f.pick(ctx, group, enabled)
	if err != nil {
		return nil, err
	}
	winner, err := f.store.Claim(ctx, group, picked.ID)
	if err != nil {
		return nil, fmt.Errorf("place lab group: %w", err)
	}
	if winner == picked.ID {
		return picked, nil
	}
	held := f.member(winner)
	if held == nil {
		return nil, fmt.Errorf("lab group %q is placed on agent %s that is not in the fleet", group, winner)
	}
	return held, nil
}

// pick chooses the agent of a new group: the agent of its reservation's unit (placement follows the parts), else the
// picker (a group without a reservation).
func (f *Fleet) pick(ctx context.Context, group string, enabled []*Member) (*Member, error) {
	ref, reserved := infraModel.GroupReservationFrom(ctx)
	if !reserved || f.parts == nil {
		return f.picker(ctx, group, enabled)
	}
	agentID, _, err := f.parts.Resolve(ctx, ref, nil)
	if err != nil {
		return nil, err
	}
	for _, m := range enabled {
		if m.ID == agentID {
			return m, nil
		}
	}
	return nil, fmt.Errorf("lab group %q: the agent %s of its reservation takes no new groups: %w", group, agentID, infraModel.ErrNoClusterReservation)
}

// partOn resolves a ref to its part id on the member the group lives on; an empty ref, or a fleet without the
// calendar, sends no reservation.
func (f *Fleet) partOn(ctx context.Context, m *Member, ref infraModel.ReservationRef) (string, error) {
	if ref.Empty() || f.parts == nil {
		return "", nil
	}
	pinned := m.ID
	agent, part, err := f.parts.Resolve(ctx, ref, &pinned)
	if err != nil {
		return "", err
	}
	// The reservation's part is on another agent than the group (a group made before the reservations): the group
	// is not moved, it must be recreated.
	if agent != m.ID {
		return "", fmt.Errorf("lab group on agent %s, its reservation on %s: %w", m.ID, agent, infraModel.ErrPlacementMismatch)
	}
	return part.String(), nil
}

// GroupAgent is the agent that holds an existing group; found is false for a group that is not placed.
func (f *Fleet) GroupAgent(ctx context.Context, group string) (uuid.UUID, bool, error) {
	members := f.Members()
	switch {
	case len(members) == 1:
		return members[0].ID, true, nil
	case len(members) == 0 || f.store == nil:
		return uuid.Nil, false, nil
	}
	return f.store.Get(ctx, group)
}

// Available is true while the fleet has at least one agent; with none, infrastructure is not
// configured.
func (f *Fleet) Available() bool { return len(f.Members()) > 0 }

// Health is nil while at least one agent answers.
func (f *Fleet) Health(ctx context.Context) error {
	members := f.Members()
	if len(members) == 0 {
		return infraModel.ErrInfrastructureUnavailable.Err()
	}
	var last error
	for _, m := range members {
		if last = m.Client.Health(ctx); last == nil {
			return nil
		}
	}
	return last
}

func (f *Fleet) DeployLab(ctx context.Context, group, lab string, meta infraModel.LabMeta, topo exerciseModel.Topology) error {
	p, err := f.prepareLab(ctx, group, lab, meta, topo, nil)
	if err != nil {
		return err
	}
	err = p.member.Client.DeployLab(p.in.ctx, group, lab, p.in.meta, p.in.topo)
	f.refreshAfterRefusal(ctx, p.member, err)
	return err
}

// refreshAfterRefusal reads the features of an agent again when it refused a lab for what it offers.
func (f *Fleet) refreshAfterRefusal(ctx context.Context, m *Member, err error) {
	if errors.Is(err, infraModel.ErrDevicePersistenceUnavailable.Err()) || errors.Is(err, exerciseModel.ErrConsoleUnavailable.Err()) ||
		errors.Is(err, exerciseModel.ErrKernelLogUnavailable.Err()) {
		// The agent itself refused: what it offers changed since the cached report; the next try sees the truth.
		refreshOnRefusal(ctx, m.Features, time.Now(), featuresReader(m))
	}
}

// preparedLab is a lab that passed every check of the fleet and has its agent.
type preparedLab struct {
	member *Member
	in     batchLab
}

// DeployLabs deploys many labs at once: every lab passes the checks and the placement of DeployLab on its own (a lab that
// fails one gets its own error), then the labs of each agent are sent in a few batch calls (Client.deployBatch). The
// answer holds one error (or nil) per lab, in order.
func (f *Fleet) DeployLabs(ctx context.Context, labs []infraModel.LabDeploy) []error {
	errs := make([]error, len(labs))
	started := time.Now()
	placed := map[string]*Member{}
	byMember := map[*Member][]int{}
	var order []*Member
	prepared := make([]preparedLab, len(labs))
	for i, l := range labs {
		p, err := f.prepareLab(ctx, l.Group, l.Lab, l.Meta, l.Topology, placed)
		if err != nil {
			errs[i] = err
			continue
		}
		prepared[i] = p
		if _, ok := byMember[p.member]; !ok {
			order = append(order, p.member)
		}
		byMember[p.member] = append(byMember[p.member], i)
	}
	checked := time.Since(started)
	var wg sync.WaitGroup
	for _, m := range order {
		idxs := byMember[m]
		wg.Add(1)
		go func() {
			defer wg.Done()
			batch := make([]batchLab, len(idxs))
			for j, i := range idxs {
				batch[j] = prepared[i].in
			}
			for j, err := range m.Client.deployBatch(ctx, batch) {
				errs[idxs[j]] = err
				f.refreshAfterRefusal(ctx, m, err)
			}
		}()
	}
	wg.Wait()
	log.Info().Int("labs", len(labs)).Int("agents", len(order)).Dur("checks_and_placement", checked).Dur("total", time.Since(started)).Msg("Lab batch dispatched")
	return errs
}

// prepareLab runs everything DeployLab decides before it calls the agent: the checks of the lab against its agent, the
// placement of its group, the reservations. placed (may be nil) remembers the agent of each group already placed in this
// batch, so a group is placed once and its other labs follow it, as they would after the first lab claimed it.
func (f *Fleet) prepareLab(ctx context.Context, group, lab string, meta infraModel.LabMeta, topo exerciseModel.Topology, placed map[string]*Member) (preparedLab, error) {
	// Console lines first, before any agent work: no agent that is used serves them, or none takes this many cables.
	if err := f.requireConsoleLinesFresh(ctx, topo); err != nil {
		return preparedLab{}, err
	}
	// The need is read from the presets; then the agent gets explicit resources: requests equal limits, the
	// size of the preset.
	policy := f.Policy()
	need := labNeed(policy, topo)
	topo = policy.Explicitly(topo)
	ctx = infraModel.WithPlacementNeed(ctx, withLab(infraModel.PlacementNeedFrom(ctx), need))
	if !meta.GroupReservation.Empty() {
		ctx = infraModel.WithGroupReservation(ctx, meta.GroupReservation)
	}
	if err := f.requireProfilesSomewhere(topo); err != nil {
		return preparedLab{}, err
	}
	m := placed[group]
	if m == nil {
		var err error
		if m, err = f.memberForCreate(ctx, group); err != nil {
			return preparedLab{}, err
		}
		if placed != nil {
			placed[group] = m
		}
	}
	var err error
	if err = requireProfiles(m, topo); err != nil {
		return preparedLab{}, err
	}
	// A group that lives on an agent stays there: a lab that passes its maxima is refused here, with the
	// same error the placement gives.
	if v := f.fitOf(m, infraModel.PlacementNeedFrom(ctx)); v != nil {
		return preparedLab{}, noAgentFits(v)
	}
	// The agent says what it offers: a topology that needs more is refused here, before anything is created.
	if feat := m.Features.Get(); feat != nil && !feat.Persistence.Available && wantsPersistence(topo) {
		// The cached report may be old: persistence can become available after the agent started. Read it again
		// (once per window) before refusing.
		feat = refreshOnRefusal(ctx, m.Features, time.Now(), featuresReader(m))
		if feat != nil && !feat.Persistence.Available {
			return preparedLab{}, infraModel.ErrDevicePersistenceUnavailable.Err()
		}
	}
	// The same for the options of contract 1.5: checks, terminal, bootstrap and their sizes; and the console lines of contract 3.1.
	needs := exerciseModel.NeedsOf(topo, meta.Checks)
	if err = f.requireLabOptions(ctx, m, needs); err != nil {
		return preparedLab{}, err
	}
	if err = f.requireConsoleLines(ctx, m, needs); err != nil {
		return preparedLab{}, err
	}
	if meta.GroupPartID, err = f.partOn(ctx, m, meta.GroupReservation); err != nil {
		return preparedLab{}, err
	}
	if meta.PartID, err = f.partOn(ctx, m, meta.Reservation); err != nil {
		return preparedLab{}, err
	}
	// The key that allows connections from the lab to the VPN clients can only be sent to an agent known to accept it, and
	// without it a capable agent blocks them: a lab whose exercise needs them is not created before the features are known.
	feat := m.Features.Get()
	if feat == nil && wantsVPNReverse(topo) {
		feat = refreshOnRefusal(ctx, m.Features, time.Now(), featuresReader(m))
		if feat == nil {
			return preparedLab{}, status.Error(codes.Unavailable, "the features of the laboratory agent are not known yet")
		}
	}
	if feat != nil {
		meta.AgentEnforcesVPNReverse = feat.EnforcesVPNReverse()
	}
	return preparedLab{member: m, in: batchLab{ctx: f.withSizes(ctx, m), group: group, lab: lab, meta: meta, topo: topo}}, nil
}

// requireLabOptions refuses a lab that needs an option of the laboratory the agent does not offer. An agent that has not
// reported is not refused here (it refuses on its own). The cached report may be old (an option can be switched on after
// the agent started): it is read again, once per window, before a refusal stands.
func (f *Fleet) requireLabOptions(ctx context.Context, m *Member, needs exerciseModel.LabNeeds) error {
	feat := m.Features.Get()
	if feat == nil {
		return nil
	}
	err := feat.RequireLabOptions(needs)
	if err == nil {
		return nil
	}
	if fresh := refreshOnRefusal(ctx, m.Features, time.Now(), featuresReader(m)); fresh != nil {
		return fresh.RequireLabOptions(needs)
	}
	return err
}

// requireGroupServers refuses a group whose planned servers the laboratory does not run (contract 2.8). An agent that has not
// reported is not refused here (it refuses on its own); the cached report may be old, so it is read again once per window.
func (f *Fleet) requireGroupServers(ctx context.Context, m *Member) error {
	feat := m.Features.Get()
	if feat == nil {
		return nil
	}
	needInternet := infraModel.PlacementNeedFrom(ctx).Plan.InternetLabs > 0
	refuse := func(f infraModel.AgentFeatures) error {
		var refused []string
		if !f.ServesVPN() {
			refused = append(refused, "vpn")
		}
		if needInternet && !f.ServesInternet() {
			refused = append(refused, "internet")
		}
		if len(refused) == 0 {
			return nil
		}
		return exerciseModel.ErrLabOptionUnavailable.WithPublicContext("options", strings.Join(refused, "; ")).Err()
	}
	err := refuse(*feat)
	if err == nil {
		return nil
	}
	if fresh := refreshOnRefusal(ctx, m.Features, time.Now(), featuresReader(m)); fresh != nil {
		return refuse(*fresh)
	}
	return err
}

// EnsureVPNGroup creates a team's group; the reservation it runs under comes with ctx (WithGroupReservation).
func (f *Fleet) EnsureVPNGroup(ctx context.Context, group string) error {
	m, err := f.memberForCreate(ctx, group)
	if err != nil {
		return err
	}
	if v := f.fitOf(m, infraModel.PlacementNeedFrom(ctx)); v != nil {
		return noAgentFits(v)
	}
	// The group is made with its VPN on, and with the internet gateway when the plan has internet labs: a laboratory that serves
	// neither refuses it, so it is not asked.
	if err = f.requireGroupServers(ctx, m); err != nil {
		return err
	}
	ref, _ := infraModel.GroupReservationFrom(ctx)
	part, err := f.partOn(ctx, m, ref)
	if err != nil {
		return err
	}
	return m.Client.EnsureVPNGroupUnder(f.withSizes(ctx, m), group, part)
}

func (f *Fleet) LabStatus(ctx context.Context, group, lab string) (exerciseModel.LabDeployStatus, error) {
	m, err := f.memberOf(ctx, group)
	if err != nil {
		return exerciseModel.LabDeployStatus{}, err
	}
	feat := m.Features.Get()
	return m.Client.labStatus(ctx, group, lab, feat != nil && feat.EnforcesVPNReverse())
}

// RunLabChecks asks the agent that holds the group to run checks of a lab now.
func (f *Fleet) RunLabChecks(ctx context.Context, group, lab string, ids []string) error {
	c, err := f.route(ctx, group)
	if err != nil {
		return err
	}
	return c.RunLabChecks(ctx, group, lab, ids)
}

func (f *Fleet) ListGroupLabs(ctx context.Context, group string) ([]string, error) {
	c, err := f.route(ctx, group)
	if errors.Is(err, errNoPlacement) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return c.ListGroupLabs(ctx, group)
}

func (f *Fleet) EnsureLabClient(ctx context.Context, group, client string) (string, error) {
	c, err := f.route(ctx, group)
	if err != nil {
		return "", err
	}
	return c.EnsureLabClient(ctx, group, client)
}

// DestroyLabGroup tears the group down on its agent and forgets its placement. A group that was
// never placed is already gone.
func (f *Fleet) DestroyLabGroup(ctx context.Context, group string) error {
	c, err := f.route(ctx, group)
	if errors.Is(err, errNoPlacement) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = c.DestroyLabGroup(ctx, group); err != nil {
		return err
	}
	if f.store != nil && len(f.Members()) > 1 {
		return f.store.Release(ctx, group)
	}
	return nil
}

func (f *Fleet) DeleteLab(ctx context.Context, group, lab string) error {
	c, err := f.route(ctx, group)
	if errors.Is(err, errNoPlacement) {
		return nil
	}
	if err != nil {
		return err
	}
	return c.DeleteLab(ctx, group, lab)
}

func (f *Fleet) DeleteLabClient(ctx context.Context, group, client string) error {
	c, err := f.route(ctx, group)
	if errors.Is(err, errNoPlacement) {
		return nil
	}
	if err != nil {
		return err
	}
	return c.DeleteLabClient(ctx, group, client)
}

func (f *Fleet) ReconcileLabGroupAccess(ctx context.Context, group string, policies []labAccessModel.ClientPolicy) error {
	c, err := f.route(ctx, group)
	if err != nil {
		return err
	}
	return c.ReconcileLabGroupAccess(ctx, group, policies)
}

func (f *Fleet) LabClientHandshake(ctx context.Context, group, client string) (time.Time, error) {
	c, err := f.route(ctx, group)
	if errors.Is(err, errNoPlacement) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return c.LabClientHandshake(ctx, group, client)
}

// LabGroupExists asks the agent that holds the group. A group without placement is gone; once the agent no
// longer knows a group, its placement is released as well.
func (f *Fleet) LabGroupExists(ctx context.Context, group string) (bool, error) {
	c, err := f.route(ctx, group)
	if errors.Is(err, errNoPlacement) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	exists, err := c.LabGroupExists(ctx, group)
	if err == nil && !exists && f.store != nil && len(f.Members()) > 1 {
		err = f.store.Release(ctx, group)
	}
	return exists, err
}

// LabExists asks the agent that holds the group; a group without placement has no Lab.
func (f *Fleet) LabExists(ctx context.Context, group, lab string) (bool, error) {
	c, err := f.route(ctx, group)
	if errors.Is(err, errNoPlacement) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return c.LabExists(ctx, group, lab)
}

func (f *Fleet) GetVPNClientSubnet(ctx context.Context, group string) (string, error) {
	c, err := f.route(ctx, group)
	if err != nil {
		return "", err
	}
	return c.GetVPNClientSubnet(ctx, group)
}

// SetLabGroupSuspended suspends or resumes a group; a group that was never placed has nothing to
// suspend (the same as a group the agent does not know).
func (f *Fleet) SetLabGroupSuspended(ctx context.Context, group string, suspended bool) error {
	c, err := f.route(ctx, group)
	if errors.Is(err, errNoPlacement) && suspended {
		return nil
	}
	if err != nil {
		return err
	}
	return c.SetLabGroupSuspended(ctx, group, suspended)
}

func (f *Fleet) SetLabGroupVPNDisabled(ctx context.Context, group string, disabled bool) error {
	c, err := f.route(ctx, group)
	if errors.Is(err, errNoPlacement) && disabled {
		return nil
	}
	if err != nil {
		return err
	}
	return c.SetLabGroupVPNDisabled(ctx, group, disabled)
}

func (f *Fleet) ResetDevice(ctx context.Context, group, lab, device string) error {
	c, err := f.route(ctx, group)
	if errors.Is(err, errNoPlacement) {
		return infraModel.ErrDeviceNotFound.WithError(err).Err()
	}
	if err != nil {
		return err
	}
	return c.ResetDevice(ctx, group, lab, device)
}

func (f *Fleet) RescueDevice(ctx context.Context, group, lab, device string, enable bool) error {
	c, err := f.route(ctx, group)
	if errors.Is(err, errNoPlacement) {
		return infraModel.ErrDeviceNotFound.WithError(err).Err()
	}
	if err != nil {
		return err
	}
	return c.RescueDevice(ctx, group, lab, device, enable)
}

// PrewarmImages asks every enabled agent's image cache to fetch the images: whichever agent a team
// is placed on needs them. An image is reported with the least advanced state among the agents.
func (f *Fleet) PrewarmImages(ctx context.Context, images []string, creds []infraModel.RegistryCredential) ([]infraModel.ImagePrewarm, error) {
	var merged []infraModel.ImagePrewarm
	var firstErr error
	answered, skipped := 0, 0
	for _, m := range f.Members() {
		if !m.Enabled {
			continue
		}
		// The agent says its image cache is off: nodes pull directly, so there is nothing to warm.
		if feat := m.Features.Get(); feat != nil && !feat.ImageCache.Enabled {
			skipped++
			if _, logged := f.prewarmSkipLogged.LoadOrStore(m.ID, true); !logged {
				log.Info().Str("agent", m.Name).Msg("Image prewarm skipped: the agent reports its image cache is off")
			}
			continue
		}
		got, err := m.Client.PrewarmImages(ctx, images, creds)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("agent %s: %w", m.Name, err)
			}
			continue
		}
		answered++
		merged = mergePrewarm(merged, got)
	}
	if answered == 0 && firstErr != nil {
		return nil, firstErr
	}
	if answered == 0 && skipped > 0 {
		for _, image := range images {
			merged = append(merged, infraModel.ImagePrewarm{Image: image, State: infraModel.PrewarmSkipped})
		}
	}
	return merged, nil
}

// prewarmRank orders the states from the least to the most advanced; failed counts as the worst.
var prewarmRank = map[string]int{
	infraModel.PrewarmFailed: 0, infraModel.PrewarmQueued: 1, infraModel.PrewarmWarming: 2,
	infraModel.PrewarmDone: 3, infraModel.PrewarmSkipped: 4,
}

func mergePrewarm(into, more []infraModel.ImagePrewarm) []infraModel.ImagePrewarm {
	if into == nil {
		return append([]infraModel.ImagePrewarm(nil), more...)
	}
	index := make(map[string]int, len(into))
	for i, image := range into {
		index[image.Image] = i
	}
	for _, image := range more {
		i, seen := index[image.Image]
		if !seen {
			into = append(into, image)
			continue
		}
		if prewarmRank[image.State] < prewarmRank[into[i].State] {
			into[i] = image
		}
	}
	return into
}

func (f *Fleet) StopLab(ctx context.Context, in eventLabModel.StopRequest) error {
	c, err := f.lifecycleRoute(ctx, in.Target.Ref.Group)
	if err != nil {
		return err
	}
	return c.StopLab(ctx, in)
}
func (f *Fleet) StartLab(ctx context.Context, in eventLabModel.Target) error {
	c, err := f.lifecycleRoute(ctx, in.Ref.Group)
	if err != nil {
		return err
	}
	return c.StartLab(ctx, in)
}
func (f *Fleet) ObserveLab(ctx context.Context, ref eventLabModel.Ref) (eventLabModel.Observation, error) {
	c, err := f.lifecycleRoute(ctx, ref.Group)
	if err != nil {
		return unknownObservation(ref), err
	}
	return c.ObserveLab(ctx, ref)
}

// Lifecycle reads/mutations use existing placement only. Legacy locate may
// claim a placement, so it is deliberately not used here.
func (f *Fleet) lifecycleRoute(ctx context.Context, group string) (*Client, error) {
	members := f.Members()
	if len(members) == 0 {
		return nil, infraModel.ErrInfrastructureUnavailable.Err()
	}
	if len(members) == 1 {
		return members[0].Client, nil
	}
	if f.store == nil {
		return nil, fmt.Errorf("lab group placement store is not configured")
	}
	id, found, err := f.store.Get(ctx, group)
	if err != nil {
		return nil, fmt.Errorf("lab group placement: %w", err)
	}
	if !found {
		return nil, errNoPlacement
	}
	m := f.member(id)
	if m == nil {
		return nil, fmt.Errorf("lab group %q agent unavailable", group)
	}
	return m.Client, nil
}

func (f *Fleet) ReconcileLabGroupAccessRevision(ctx context.Context, group string, policies []labAccessModel.ClientPolicy, target eventLabModel.AccessTarget) error {
	c, err := f.route(ctx, group)
	if err != nil {
		return err
	}
	return c.ReconcileLabGroupAccessRevision(ctx, group, policies, target)
}

// featuresReader reads the features of the member's agent again; a member without a client reads nothing.
func featuresReader(m *Member) func(context.Context) (*labpb.FeaturesResponse, error) {
	return func(ctx context.Context) (*labpb.FeaturesResponse, error) {
		if m.Client == nil {
			return nil, errors.New("the agent has no client")
		}
		return m.Client.GetFeatures(ctx, &labpb.Empty{})
	}
}
