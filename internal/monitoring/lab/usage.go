package lab

import (
	"google.golang.org/protobuf/proto"

	labpb "github.com/cybericebox/laboratory/pkg/agent/protobuf"
)

// The agent reports the live usage of every device (and of the VPN and gateway pods of a group) raw, so a busy lab changes at
// every reading and its record is never equal to the last one. The analytics read the peak per device, which a movement under
// one step does not change visibly, so such a movement is not a change: it neither updates the current state nor adds an
// observation row per active team.
const (
	// usageCPUStep is 5 % of a core.
	usageCPUStep int64 = 50
	// usageMemoryStep is 8 MiB.
	usageMemoryStep int64 = 8 << 20
)

const (
	deletedKindGroup = "lab_group"
	deletedKindLab   = "lab"
)

type recordKey struct{ kind, namespace, name string }

// usageGate remembers the last record of every group and lab it let through and drops a delta record that differs from it only
// by usage movements under the step. A value that moved by a step or more is a change, so the stored usage is never more than
// one step away from what the agent reported at the time of the last change. It belongs to one consume loop (one goroutine).
type usageGate struct {
	last map[recordKey]proto.Message
}

func newUsageGate() *usageGate { return &usageGate{last: map[recordKey]proto.Message{}} }

func (g *usageGate) reset() { g.last = map[recordKey]proto.Message{} }

// filter returns the update without the records that did not change. A snapshot is always kept whole and becomes the new
// reference. The input is not modified.
func (g *usageGate) filter(update *labpb.MonitoringUpdate) *labpb.MonitoringUpdate {
	if update.GetSnapshot() {
		g.reset()
		for _, group := range update.GetGroups() {
			g.last[recordKey{kind: deletedKindGroup, name: group.GetName()}] = proto.Clone(group)
		}
		for _, lab := range update.GetLabs() {
			g.last[recordKey{kind: deletedKindLab, namespace: lab.GetNamespace(), name: lab.GetName()}] = proto.Clone(lab)
		}
		return update
	}
	for _, deleted := range update.GetDeletedKeys() {
		switch deleted.GetKind() {
		case deletedKindGroup:
			delete(g.last, recordKey{kind: deletedKindGroup, name: deleted.GetName()})
		case deletedKindLab:
			delete(g.last, recordKey{kind: deletedKindLab, namespace: deleted.GetNamespace(), name: deleted.GetName()})
		}
	}
	out := proto.Clone(update).(*labpb.MonitoringUpdate)
	out.Groups, out.Labs = nil, nil
	for _, group := range update.GetGroups() {
		key := recordKey{kind: deletedKindGroup, name: group.GetName()}
		if g.unchanged(key, group, func(previous proto.Message) proto.Message {
			held := proto.Clone(group).(*labpb.LabGroup)
			holdPodUsage(held.GetStatus().GetPods(), previous.(*labpb.LabGroup).GetStatus().GetPods())
			return held
		}) {
			continue
		}
		g.last[key] = proto.Clone(group)
		out.Groups = append(out.Groups, group)
	}
	for _, lab := range update.GetLabs() {
		key := recordKey{kind: deletedKindLab, namespace: lab.GetNamespace(), name: lab.GetName()}
		if g.unchanged(key, lab, func(previous proto.Message) proto.Message {
			held := proto.Clone(lab).(*labpb.Lab)
			holdDeviceUsage(held.GetStatus().GetDevices(), previous.(*labpb.Lab).GetStatus().GetDevices())
			return held
		}) {
			continue
		}
		g.last[key] = proto.Clone(lab)
		out.Labs = append(out.Labs, lab)
	}
	return out
}

// unchanged is true when a record was let through before and, with its usage held at the earlier values where the movement is
// under a step, equals it.
func (g *usageGate) unchanged(key recordKey, _ proto.Message, held func(previous proto.Message) proto.Message) bool {
	previous, known := g.last[key]
	if !known {
		return false
	}
	return proto.Equal(held(previous), previous)
}

func holdDeviceUsage(devices, previous []*labpb.LabDeviceStatus) {
	byName := make(map[string]*labpb.LabDeviceStatus, len(previous))
	for _, d := range previous {
		byName[d.GetName()] = d
	}
	for _, d := range devices {
		before, ok := byName[d.GetName()]
		if !ok || d.GetUsageAvailable() != before.GetUsageAvailable() {
			continue
		}
		d.CpuMillicores = holdUnder(d.GetCpuMillicores(), before.GetCpuMillicores(), usageCPUStep)
		d.MemoryBytes = holdUnder(d.GetMemoryBytes(), before.GetMemoryBytes(), usageMemoryStep)
	}
}

func holdPodUsage(pods, previous []*labpb.LabGroupPod) {
	byName := make(map[string]*labpb.LabGroupPod, len(previous))
	for _, p := range previous {
		byName[p.GetName()] = p
	}
	for _, p := range pods {
		before, ok := byName[p.GetName()]
		if !ok || p.GetUsageAvailable() != before.GetUsageAvailable() {
			continue
		}
		p.CpuMillicores = holdUnder(p.GetCpuMillicores(), before.GetCpuMillicores(), usageCPUStep)
		p.MemoryBytes = holdUnder(p.GetMemoryBytes(), before.GetMemoryBytes(), usageMemoryStep)
	}
}

// holdUnder keeps the earlier value while the new one is less than a step away from it.
func holdUnder(now, before, step int64) int64 {
	if d := now - before; d > -step && d < step {
		return before
	}
	return now
}
