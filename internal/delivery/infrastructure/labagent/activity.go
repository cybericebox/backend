package labagent

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	labpb "github.com/cybericebox/laboratory/pkg/agent/protobuf"

	infraModel "github.com/cybericebox/backend/internal/model/infrastructure"
)

// GroupActivity asks the agent for the raw activity facts of one lab group since a cursor (contract 2.5). The cursor is the one
// the agent gave, passed back unchanged; empty starts from the oldest event it keeps.
func (c *Client) GroupActivity(ctx context.Context, group, cursor string, limit int32) (infraModel.ActivityPage, error) {
	return c.groupActivity(ctx, group, cursor, limit, statisticsKinds)
}

// GroupClientAddresses asks for the client address facts only (contract 3.3), with a cursor of their own.
func (c *Client) GroupClientAddresses(ctx context.Context, group, cursor string, limit int32) (infraModel.ActivityPage, error) {
	return c.groupActivity(ctx, group, cursor, limit, []labpb.ActivityKind{labpb.ActivityKind_ACTIVITY_KIND_CLIENT_ADDRESS})
}

// statisticsKinds are the facts the figures of the statistics are built from: never the client addresses (personal data).
var statisticsKinds = []labpb.ActivityKind{
	labpb.ActivityKind_ACTIVITY_KIND_INTERNET_EGRESS,
	labpb.ActivityKind_ACTIVITY_KIND_CONSOLE_SESSION,
	labpb.ActivityKind_ACTIVITY_KIND_DEVICE_TOUCH,
}

func (c *Client) groupActivity(ctx context.Context, group, cursor string, limit int32, kinds []labpb.ActivityKind) (infraModel.ActivityPage, error) {
	res, err := c.GetLabGroupActivity(ctx, &labpb.GetLabGroupActivityRequest{LabGroupName: group, Cursor: cursor, Limit: limit, Kinds: kinds})
	if err != nil {
		switch status.Code(err) {
		case codes.FailedPrecondition:
			return infraModel.ActivityPage{}, infraModel.ErrActivityDisabled
		case codes.NotFound:
			return infraModel.ActivityPage{}, infraModel.ErrActivityGroupGone
		case codes.InvalidArgument:
			return infraModel.ActivityPage{}, infraModel.ErrActivityCursor
		}
		return infraModel.ActivityPage{}, agentErr("get the lab group activity", err)
	}
	return ActivityPageOf(res), nil
}

// ActivityPageOf converts the agent's answer.
func ActivityPageOf(res *labpb.GetLabGroupActivityResponse) infraModel.ActivityPage {
	page := infraModel.ActivityPage{NextCursor: res.GetNextCursor(), HasMore: res.GetHasMore(), Gap: res.GetGap()}
	for _, e := range res.GetEvents() {
		ev := infraModel.ActivityEvent{AtMs: e.GetAtMs(), Lab: e.GetLabName()}
		switch {
		case e.GetEgress() != nil:
			x := e.GetEgress()
			ev.Egress = &infraModel.InternetEgress{SourceAddress: x.GetSourceAddress(), DstAddress: x.GetDstAddress(), DstPort: x.GetDstPort(), BytesUp: x.GetBytesUp(), BytesDown: x.GetBytesDown()}
		case e.GetConsole() != nil:
			x := e.GetConsole()
			ev.Console = &infraModel.ConsoleSession{SessionID: x.GetSessionId(), Device: x.GetDevice(), Client: x.GetClient(), OpenedAtMs: x.GetOpenedAtMs(), ClosedAtMs: x.GetClosedAtMs()}
		case e.GetTouch() != nil:
			x := e.GetTouch()
			ev.Touch = &infraModel.DeviceTouch{Client: x.GetClient(), DstAddress: x.GetDstAddress(), BytesOut: x.GetBytesOut(), BytesIn: x.GetBytesIn(), ConnectionsOut: x.GetConnectionsOut(), ConnectionsIn: x.GetConnectionsIn()}
		case e.GetClientAddress() != nil:
			x := e.GetClientAddress()
			ev.Address = &infraModel.ClientAddress{Client: x.GetClient(), Address: x.GetClientAddress(), Surface: x.GetSurface(), SessionID: x.GetSessionId(), FirstSeenMs: x.GetFirstSeenMs(), LastSeenMs: x.GetLastSeenMs()}
		default:
			continue // a fact kind this daemon does not know yet
		}
		page.Events = append(page.Events, ev)
	}
	return page
}

// ActivityFeature is what the agent that holds the group says of its activity reports (contract 2.5/2.6). An agent older than the
// reports, one that has not reported its features, or a group without an agent has none: the zero value (not enabled).
func (f *Fleet) ActivityFeature(ctx context.Context, group string) (infraModel.ActivityFeature, error) {
	m, err := f.memberOf(ctx, group)
	if errors.Is(err, errNoPlacement) {
		return infraModel.ActivityFeature{}, nil
	}
	if err != nil {
		return infraModel.ActivityFeature{}, err
	}
	feat := m.Features.Get()
	if feat == nil {
		res, readErr := featuresReader(m)(ctx)
		if readErr != nil {
			return infraModel.ActivityFeature{}, readErr
		}
		read := FeaturesOf(res)
		feat = &read
	}
	if feat.Activity == nil {
		return infraModel.ActivityFeature{}, nil
	}
	return *feat.Activity, nil
}

// GroupActivity is the agent's page of the group's activity. A group without an agent is gone.
func (f *Fleet) GroupActivity(ctx context.Context, group, cursor string, limit int32) (infraModel.ActivityPage, error) {
	c, err := f.route(ctx, group)
	if errors.Is(err, errNoPlacement) {
		return infraModel.ActivityPage{}, infraModel.ErrActivityGroupGone
	}
	if err != nil {
		return infraModel.ActivityPage{}, err
	}
	return c.GroupActivity(ctx, group, cursor, limit)
}

// GroupClientAddresses is the agent's page of the group's client address facts. A group without an agent is gone.
func (f *Fleet) GroupClientAddresses(ctx context.Context, group, cursor string, limit int32) (infraModel.ActivityPage, error) {
	c, err := f.route(ctx, group)
	if errors.Is(err, errNoPlacement) {
		return infraModel.ActivityPage{}, infraModel.ErrActivityGroupGone
	}
	if err != nil {
		return infraModel.ActivityPage{}, err
	}
	return c.GroupClientAddresses(ctx, group, cursor, limit)
}
