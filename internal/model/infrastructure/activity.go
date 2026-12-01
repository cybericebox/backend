package infrastructure

import "errors"

// ErrActivityDisabled: the cluster runs without activity reports (the laboratory answers FailedPrecondition, or its features say
// the reports are off). It is not a failure: the figures that depend on them stay "not reported".
var ErrActivityDisabled = errors.New("the laboratory's activity reports are off")

// ActivityPage is one answer of GetLabGroupActivity: the raw facts since a cursor. NextCursor is passed back unchanged; HasMore
// says to ask again at once; Gap says the laboratory dropped events the cursor had not reached, so totals built from them are a
// lower bound.
type ActivityPage struct {
	Events     []ActivityEvent
	NextCursor string
	HasMore    bool
	Gap        bool
}

// ActivityEvent is one raw fact of a lab (exactly one of the three is set). Egress and Touch are deltas of the minute that ends at
// AtMs, Console is a point.
type ActivityEvent struct {
	AtMs    int64
	Lab     string
	Egress  *InternetEgress
	Console *ConsoleSession
	Touch   *DeviceTouch
	Address *ClientAddress
}

// InternetEgress is the traffic of a lab to the Internet through its gateway. The laboratory does not attribute it to a device
// (the source address is best effort), so nothing here may be mapped to a device or a user; the fact that the lab used the
// Internet is what counts.
type InternetEgress struct {
	SourceAddress, DstAddress string
	DstPort                   int32
	BytesUp, BytesDown        int64
}

// ConsoleSession: ClosedAtMs is 0 on the opening event.
type ConsoleSession struct {
	SessionID, Device, Client string
	OpenedAtMs, ClosedAtMs    int64
}

// DeviceTouch is what one VPN client exchanged with one lab address in a minute (BytesOut from the client, BytesIn from the lab).
// ConnectionsOut is the TCP connections the client started towards the device, ConnectionsIn the TCP connections the device
// started towards the client (contract 3.4; 0 from an older agent, which does not report them).
type DeviceTouch struct {
	Client, DstAddress             string
	BytesOut, BytesIn              int64
	ConnectionsOut, ConnectionsIn int64
}

// Touched says whether the exchange makes the device touched by the client: the client sent bytes to it, or the device opened a
// TCP connection to the client (a reverse shell). Lab-originated UDP or ICMP alone (bytes from the lab, nothing from the client,
// no connection) is the lab talking, not the participant reaching the device.
func (t DeviceTouch) Touched() bool {
	return t.BytesOut > 0 || t.ConnectionsIn > 0
}

// ClientAddress is where a participant was seen from on a laboratory entry (contract 3.3). Client is the LabGroupClient name,
// Address the public address as the entry saw it, Surface web or console; the times are the sighting, not a delta. It is personal
// data: it is kept for the person and the platform admin only, never folded into the statistics figures.
type ClientAddress struct {
	Client, Address, Surface, SessionID string
	FirstSeenMs, LastSeenMs             int64
}

// ErrActivityGroupGone: the laboratory does not know the group (it was removed, or belongs to another tenant). ErrActivityCursor:
// the laboratory did not give that cursor (another agent, or a restart); the pull starts from the oldest event it still keeps.
var (
	ErrActivityGroupGone = errors.New("the lab group is unknown to the laboratory")
	ErrActivityCursor    = errors.New("the laboratory does not know the activity cursor")
)
