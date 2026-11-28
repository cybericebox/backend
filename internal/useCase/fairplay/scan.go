package fairplay

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
)

const (
	// ScanEventLimit bounds the events one pass works on.
	ScanEventLimit = 50
	// labOverlapSeconds: two networks on one credential overlap for at least this long (10 minutes).
	labOverlapSeconds = 600
	// ScanGrace: a finished event is scanned once more after its end, and not any more after this long.
	ScanGrace = 3 * 24 * time.Hour
	// eventTimeout bounds the database work of one event in one pass; the next pass starts again from the cursors.
	eventTimeout = 45 * time.Second
	// submissionLag keeps the submission cursor a little behind the clock, so a row committed late is not skipped.
	submissionLag = time.Minute
	// labCursorLag: the lab footprints of changed keys are recomputed exactly, so a cursor well behind the clock is harmless.
	labCursorLag = 10 * time.Minute
	// behaviourWindow bounds what the behaviour pairs look at.
	behaviourWindow = 14 * 24 * time.Hour
)

// IScanRepository is what the scan needs from the database.
type IScanRepository interface {
	ListFairplayEventsToScan(context.Context, postgres.ListFairplayEventsToScanParams) ([]postgres.ListFairplayEventsToScanRow, error)
	MarkFairplayEventScanned(context.Context, postgres.MarkFairplayEventScannedParams) error
	RefreshFairplaySubmissionFootprints(context.Context, postgres.RefreshFairplaySubmissionFootprintsParams) (int64, error)
	RefreshFairplayLabFootprints(context.Context, postgres.RefreshFairplayLabFootprintsParams) (int64, error)
	ListFairplayVenueNetworks(context.Context, uuid.UUID) ([]string, error)
	AddFairplayVenueNetworks(context.Context, postgres.AddFairplayVenueNetworksParams) error
	ListFairplayFootprints(context.Context, uuid.UUID) ([]postgres.ListFairplayFootprintsRow, error)
	ListFairplayLabOverlaps(context.Context, postgres.ListFairplayLabOverlapsParams) ([]postgres.ListFairplayLabOverlapsRow, error)
	ListFairplayBehaviourPairs(context.Context, postgres.ListFairplayBehaviourPairsParams) ([]postgres.ListFairplayBehaviourPairsRow, error)
	ListFairplayPriorAddresses(context.Context, postgres.ListFairplayPriorAddressesParams) ([]postgres.ListFairplayPriorAddressesRow, error)
	UpsertFairplayFinding(context.Context, postgres.UpsertFairplayFindingParams) (uuid.UUID, error)
	RefreshFairplayEvidence(context.Context, postgres.RefreshFairplayEvidenceParams) (int64, error)
}

// Scanner recomputes the address footprints of the running events and records the findings. It never notifies anybody:
// findings are only recorded (owner decision 2026-11-28).
type Scanner struct {
	repo   IScanRepository
	params Params
	now    func() time.Time
}

// NewScanner builds the scanner with the default thresholds. now may be nil (the wall clock).
func NewScanner(repo IScanRepository, now func() time.Time) *Scanner {
	if now == nil {
		now = time.Now
	}
	return &Scanner{repo: repo, params: DefaultParams(), now: now}
}

// ScanFairplayAddresses is the periodic job body: one pass over the events that still need one. An event that fails is
// logged and skipped; the next pass starts again from the data, so nothing is lost.
func (s *Scanner) ScanFairplayAddresses(ctx context.Context) error {
	now := s.now().UTC()
	events, err := s.repo.ListFairplayEventsToScan(ctx, postgres.ListFairplayEventsToScanParams{
		Now: now, NotBefore: now.Add(-ScanGrace), RowLimit: ScanEventLimit,
	})
	if err != nil {
		return fmt.Errorf("list the events to scan: %w", err)
	}
	var failed error
	for _, e := range events {
		n, scanErr := s.scanEvent(ctx, e.ID, e.StartAt, now)
		if scanErr != nil {
			failed = errors.Join(failed, fmt.Errorf("event %s: %w", e.ID, scanErr))
			continue
		}
		if markErr := s.repo.MarkFairplayEventScanned(ctx, postgres.MarkFairplayEventScannedParams{
			EventID: e.ID, ScannedAt: now, FinishedScanned: e.Finished,
		}); markErr != nil {
			failed = errors.Join(failed, markErr)
			continue
		}
		if n > 0 {
			log.Info().Str("event_id", e.ID.String()).Int("findings", n).Msg("fair play address scan recorded findings")
		}
	}
	return failed
}

func (s *Scanner) scanEvent(ctx context.Context, eventID uuid.UUID, startAt, now time.Time) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, eventTimeout)
	defer cancel()
	if _, err := s.repo.RefreshFairplaySubmissionFootprints(ctx, postgres.RefreshFairplaySubmissionFootprintsParams{
		EventID: eventID, Until: now.Add(-submissionLag),
	}); err != nil {
		return 0, fmt.Errorf("refresh the submission footprints: %w", err)
	}
	if _, err := s.repo.RefreshFairplayLabFootprints(ctx, postgres.RefreshFairplayLabFootprintsParams{
		EventID: eventID, Cursor: now.Add(-labCursorLag),
	}); err != nil {
		return 0, fmt.Errorf("refresh the lab footprints: %w", err)
	}
	fps, err := s.repo.ListFairplayFootprints(ctx, eventID)
	if err != nil {
		return 0, fmt.Errorf("read the footprints: %w", err)
	}
	if len(fps) == 0 {
		return 0, nil
	}
	in := Input{Now: now, Prior: map[uuid.UUID]map[string]bool{}, Behaviour: map[TeamPair]bool{}}
	networksOf := map[uuid.UUID]map[string]bool{}
	for _, f := range fps {
		in.Footprints = append(in.Footprints, Footprint{
			UserID: f.UserID, TeamID: f.TeamID, Surface: f.Surface, Network: f.Network,
			First: f.FirstSeenAt, Last: f.LastSeenAt, Touches: int(f.Touches),
		})
		if networksOf[f.UserID] == nil {
			networksOf[f.UserID] = map[string]bool{}
		}
		networksOf[f.UserID][f.Network] = true
	}
	overlaps, err := s.repo.ListFairplayLabOverlaps(ctx, postgres.ListFairplayLabOverlapsParams{
		MinOverlapSeconds: labOverlapSeconds, EventID: uuid.NullUUID{UUID: eventID, Valid: true},
	})
	if err != nil {
		return 0, fmt.Errorf("read the lab overlaps: %w", err)
	}
	for _, o := range overlaps {
		in.LabOverlap = append(in.LabOverlap, LabOverlap{
			UserID: o.UserID, TeamID: o.TeamID.UUID, Surface: o.Surface, NetworkA: o.NetworkA, NetworkB: o.NetworkB,
			Overlaps: int(o.Overlaps), From: o.FromAt, To: o.ToAt,
		})
	}
	since := maxTime(startAt, now.Add(-behaviourWindow))
	pairs, err := s.repo.ListFairplayBehaviourPairs(ctx, postgres.ListFairplayBehaviourPairsParams{EventID: eventID, Since: since})
	if err != nil {
		return 0, fmt.Errorf("read the behaviour pairs: %w", err)
	}
	for _, p := range pairs {
		in.Behaviour[NewTeamPair(p.TeamA, p.TeamB)] = true
	}
	// Only people who acted from many networks need the "seen before the event" check.
	var wide []uuid.UUID
	for u, nets := range networksOf {
		if len(nets) >= s.params.SpreadNetworks {
			wide = append(wide, u)
		}
	}
	if len(wide) > 0 {
		prior, priorErr := s.repo.ListFairplayPriorAddresses(ctx, postgres.ListFairplayPriorAddressesParams{UserIds: wide, Before: startAt})
		if priorErr != nil {
			return 0, fmt.Errorf("read the prior addresses: %w", priorErr)
		}
		for _, p := range prior {
			if n, ok := Network(p.Ip); ok {
				if in.Prior[p.UserID] == nil {
					in.Prior[p.UserID] = map[string]bool{}
				}
				in.Prior[p.UserID][n] = true
			}
		}
	}
	// A venue network found once stays a venue of the event.
	known, err := s.repo.ListFairplayVenueNetworks(ctx, eventID)
	if err != nil {
		return 0, fmt.Errorf("read the venue networks: %w", err)
	}
	in.Venue = map[string]bool{}
	for _, n := range known {
		in.Venue[n] = true
	}
	var fresh []string
	for _, n := range VenueNetworks(in, s.params) {
		if !in.Venue[n] {
			fresh = append(fresh, n)
		}
	}
	if len(fresh) > 0 {
		if err = s.repo.AddFairplayVenueNetworks(ctx, postgres.AddFairplayVenueNetworksParams{EventID: eventID, Networks: fresh, FoundAt: now}); err != nil {
			return 0, fmt.Errorf("store the venue networks: %w", err)
		}
	}
	return s.record(ctx, eventID, now, Detect(in, s.params))
}

func (s *Scanner) record(ctx context.Context, eventID uuid.UUID, now time.Time, findings []Finding) (int, error) {
	for _, f := range findings {
		from, to := f.From, f.To
		if from.IsZero() {
			from, to = now, now
		}
		id, err := s.repo.UpsertFairplayFinding(ctx, postgres.UpsertFairplayFindingParams{
			ID: uuid.Must(uuid.NewV7()), EventID: eventID, Kind: f.Kind, Strength: f.Strength, SubjectKey: f.SubjectKey,
			Reason: f.Reason, TeamIds: nonNil(f.TeamIDs), UserIds: nonNil(f.UserIDs), DistinctNetworks: int32(f.DistinctNetworks), //nolint:gosec // small counts
			SubmissionCount: int32(f.Submissions), LabTouchCount: int32(f.LabTouches), WindowFrom: from, WindowTo: to, //nolint:gosec // small counts
			ClusterLabel: defaultClusterLabel, VenueNetworkExcluded: f.VenueExcluded, Now: now,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			continue // nothing grew or changed: the finding and its evidence stay as they are
		}
		if err != nil {
			return 0, fmt.Errorf("record a finding: %w", err)
		}
		if len(f.UserIDs) == 0 || len(f.Networks) == 0 {
			continue
		}
		if _, err = s.repo.RefreshFairplayEvidence(ctx, postgres.RefreshFairplayEvidenceParams{
			FindingID: id, EventID: eventID, UserIds: f.UserIDs, Networks: f.Networks,
		}); err != nil {
			return 0, fmt.Errorf("record the evidence: %w", err)
		}
	}
	return len(findings), nil
}

func nonNil(in []uuid.UUID) []uuid.UUID {
	if in == nil {
		return []uuid.UUID{}
	}
	return in
}
