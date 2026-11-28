package lab

import (
	"context"
	"sync"
	"time"

	labpb "github.com/cybericebox/laboratory/pkg/agent/protobuf"

	"github.com/cybericebox/backend/internal/delivery/repository/labActivityRepo"
	"github.com/cybericebox/backend/internal/model/clientip"
	labBindingModel "github.com/cybericebox/backend/internal/model/labBinding"
)

// SurfaceVPN is the surface of an address seen on a VPN peer.
const SurfaceVPN = "vpn"

// AddressesRepeat is how often the same (group, person, address) is written again while the peer stays on it.
const AddressesRepeat = 5 * time.Minute

// AddressesStore keeps the addresses participants were seen from (labActivityRepo.Repository).
type AddressesStore interface {
	RecordAddresses(ctx context.Context, group string, sightings []labActivityRepo.Sighting) error
}

// AddressesSink hears the clients of every monitoring message: the public address a VPN peer's packets come from is in
// Status.Statistics.Endpoint. It must not block for long; a failure is logged by the runner and never ends the stream.
type AddressesSink func(ctx context.Context, clients []*labpb.LabGroupClient, observedAt time.Time) error

type addressKey struct{ group, client, address string }

// NewAddressesRecorder records the public address of every participant's VPN peer as a sighting on the vpn surface. The
// address is personal data: only public unicast addresses are kept (an empty endpoint, an internal one or a staff client is
// dropped), and a repeat inside AddressesRepeat is not written again.
func NewAddressesRecorder(store AddressesStore, now func() time.Time) AddressesSink {
	var mu sync.Mutex
	written := map[addressKey]time.Time{}
	return func(ctx context.Context, clients []*labpb.LabGroupClient, observedAt time.Time) error {
		stamp := now()
		byGroup := map[string][]labActivityRepo.Sighting{}
		var fresh []addressKey
		mu.Lock()
		for k, at := range written {
			if stamp.Sub(at) > 2*AddressesRepeat {
				delete(written, k)
			}
		}
		for _, c := range clients {
			user, ok := labBindingModel.ParseParticipantClientName(c.GetName())
			address := clientip.Public(c.GetStatus().GetStatistics().GetEndpoint())
			if !ok || address == "" {
				continue
			}
			k := addressKey{c.GetLabGroupName(), c.GetName(), address}
			if at, seen := written[k]; seen && stamp.Sub(at) < AddressesRepeat {
				continue
			}
			ms := observedAt.UnixMilli()
			byGroup[k.group] = append(byGroup[k.group], labActivityRepo.Sighting{UserID: user, Surface: SurfaceVPN, Address: address, FirstMs: ms, LastMs: ms})
			fresh = append(fresh, k)
		}
		mu.Unlock()
		var firstErr error
		failed := map[string]bool{}
		for group, sightings := range byGroup {
			if err := store.RecordAddresses(ctx, group, sightings); err != nil {
				failed[group] = true
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		mu.Lock()
		for _, k := range fresh {
			if !failed[k.group] {
				written[k] = stamp
			}
		}
		mu.Unlock()
		return firstErr
	}
}

// dropEndpoints erases the peer address from the clients of a message once it is handed over: the address lives in the
// table of lab client addresses only (retention, export and erasure of an account are decided there), never in the stored
// monitoring payload.
func dropEndpoints(clients []*labpb.LabGroupClient) {
	for _, c := range clients {
		if s := c.GetStatus().GetStatistics(); s != nil {
			s.Endpoint = ""
		}
	}
}
