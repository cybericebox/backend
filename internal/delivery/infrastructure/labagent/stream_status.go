package labagent

import (
	"sync"
	"time"

	"github.com/gofrs/uuid"

	exerciseModel "github.com/cybericebox/backend/internal/model/exercise"
	labpb "github.com/cybericebox/laboratory/pkg/agent/protobuf"
)

// streamLabs keeps the last status every monitoring stream reported for each lab, so the platform reads readiness
// from the stream instead of asking the agent for it. An agent whose stream is down is not believed (its entries
// may be old): the callers fall back to asking.
type streamLabs struct {
	mu   sync.RWMutex
	labs map[streamLabKey]streamLab
	down map[uuid.UUID]bool
	// up is the agents whose stream delivered a message on this replica and has not broken since.
	up map[uuid.UUID]bool
}

type streamLabKey struct{ group, lab string }

type streamLab struct {
	agent  uuid.UUID
	status exerciseModel.LabDeployStatus
	at     time.Time
}

// ObserveStreamLabs folds the labs of one monitoring message of agent m into the stream view: a snapshot replaces what
// the agent reported before, a delta upserts the labs it carries and drops the deleted ones.
func (f *Fleet) ObserveStreamLabs(m *Member, snapshot bool, labs []*labpb.Lab, deleted []*labpb.MonitoringDeletedKey, at time.Time) {
	feat := m.Features.Get()
	enforces := feat != nil && feat.EnforcesVPNReverse()
	s := &f.stream
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.labs == nil {
		s.labs = map[streamLabKey]streamLab{}
	}
	if snapshot {
		for k, v := range s.labs {
			if v.agent == m.ID {
				delete(s.labs, k)
			}
		}
	}
	for _, d := range deleted {
		switch d.GetKind() {
		case "lab":
			delete(s.labs, streamLabKey{group: d.GetLabGroupName(), lab: d.GetName()})
		case "lab_group":
			for k := range s.labs {
				if k.group == d.GetName() {
					delete(s.labs, k)
				}
			}
		}
	}
	for _, l := range labs {
		s.labs[streamLabKey{group: l.GetLabGroupName(), lab: l.GetName()}] = streamLab{agent: m.ID, status: statusOfLab(l, enforces), at: at}
	}
}

// SetStreamDown says whether the monitoring stream of agent is down; its labs are not served from the stream meanwhile.
func (f *Fleet) SetStreamDown(agent uuid.UUID, down bool) {
	s := &f.stream
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down == nil {
		s.down = map[uuid.UUID]bool{}
	}
	s.down[agent] = down
	if s.up == nil {
		s.up = map[uuid.UUID]bool{}
	}
	s.up[agent] = !down
}

// StreamsAllLive is true when this replica holds a live monitoring stream of every agent of the fleet. Only then is a lab
// that the stream does not report worth waiting for; otherwise (another replica leads the stream, or it is down) the
// stream says nothing about the lab and the caller must ask the agent.
func (f *Fleet) StreamsAllLive() bool {
	members := f.Members()
	if len(members) == 0 {
		return false
	}
	s := &f.stream
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range members {
		if !s.up[m.ID] {
			return false
		}
	}
	return true
}

// StreamLabStatus is the status the monitoring stream last reported for the lab; ok is false when the stream has not
// reported the lab or its agent's stream is down. The group image warning is not part of it (it comes from the group).
func (f *Fleet) StreamLabStatus(group, lab string) (exerciseModel.LabDeployStatus, bool) {
	s := &f.stream
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.labs[streamLabKey{group: group, lab: lab}]
	if !ok || s.down[v.agent] {
		return exerciseModel.LabDeployStatus{}, false
	}
	return v.status, true
}
