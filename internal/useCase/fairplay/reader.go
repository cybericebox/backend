package fairplay

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
)

// StaffVisibleSettingKey is the platform setting (app_settings, a JSON boolean) that lets event staff see the findings. While
// it is off or missing (shadow mode, the default) the findings are recorded and only the platform admin can read them.
const StaffVisibleSettingKey = "fairplay_staff_visible"

// IReadRepository is what the readers need from the database.
type IReadRepository interface {
	GetPlatformSettingByKey(context.Context, string) (postgres.AppSetting, error)
	ListFairplayFindingsForStaff(context.Context, uuid.UUID) ([]postgres.ListFairplayFindingsForStaffRow, error)
	ListFairplayFindingsForAdmin(context.Context, uuid.UUID) ([]postgres.ListFairplayFindingsForAdminRow, error)
	ListFairplayEvidenceForAdmin(context.Context, uuid.UUID) ([]postgres.ListFairplayEvidenceForAdminRow, error)
	FairplayFindingExists(context.Context, uuid.UUID) (bool, error)
}

// Findings serves the findings. The staff view carries no address, no network prefix and no hash (the guard test of this
// package checks the type and the query); the evidence is a separate read for the platform admin.
type Findings struct{ repo IReadRepository }

func NewFindings(repo IReadRepository) *Findings { return &Findings{repo: repo} }

// StaffFinding is the staff part of a finding: facts and counts, nothing that identifies an address or a network.
type StaffFinding struct {
	ID                   uuid.UUID
	Kind                 string
	Strength             string
	Reason               string
	TeamIDs              []uuid.UUID
	UserIDs              []uuid.UUID
	DistinctNetworks     int
	Submissions          int
	LabTouches           int
	WindowFrom, WindowTo time.Time
	ClusterLabel         string
	VenueNetworkExcluded bool
	UpdatedAt            time.Time
}

// Evidence is one address behind a finding. Only the platform admin with platform.addresses.read reads it.
type Evidence struct {
	UserID                  uuid.UUID
	Surface, Address        string
	Network                 string
	FirstSeenAt, LastSeenAt time.Time
	Touches                 int
}

// FairplayFindingExists tells whether a finding with this id is recorded.
func (r *Findings) FairplayFindingExists(ctx context.Context, id uuid.UUID) (bool, error) {
	return r.repo.FairplayFindingExists(ctx, id)
}

// StaffVisible reports whether event staff may see the findings (default off).
func (r *Findings) StaffVisible(ctx context.Context) (bool, error) {
	row, err := r.repo.GetPlatformSettingByKey(ctx, StaffVisibleSettingKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var on bool
	if json.Unmarshal(row.Value, &on) != nil {
		return false, nil
	}
	return on, nil
}

// ListFairplayFindingsForStaff are the findings of one event for its staff: none while the shadow mode is on.
func (r *Findings) ListFairplayFindingsForStaff(ctx context.Context, eventID uuid.UUID) ([]StaffFinding, error) {
	visible, err := r.StaffVisible(ctx)
	if err != nil {
		return nil, err
	}
	if !visible {
		return []StaffFinding{}, nil
	}
	rows, err := r.repo.ListFairplayFindingsForStaff(ctx, eventID)
	if err != nil {
		return nil, err
	}
	out := make([]StaffFinding, 0, len(rows))
	for _, v := range rows {
		out = append(out, StaffFinding{
			ID: v.ID, Kind: v.Kind, Strength: v.Strength, Reason: v.Reason, TeamIDs: v.TeamIds, UserIDs: v.UserIds,
			DistinctNetworks: int(v.DistinctNetworks), Submissions: int(v.SubmissionCount), LabTouches: int(v.LabTouchCount),
			WindowFrom: v.WindowFrom, WindowTo: v.WindowTo, ClusterLabel: v.ClusterLabel,
			VenueNetworkExcluded: v.VenueNetworkExcluded, UpdatedAt: v.UpdatedAt,
		})
	}
	return out, nil
}

// ListFairplayFindingsForAdmin are the findings of one event for the platform admin, shadow mode or not.
func (r *Findings) ListFairplayFindingsForAdmin(ctx context.Context, eventID uuid.UUID) ([]StaffFinding, error) {
	rows, err := r.repo.ListFairplayFindingsForAdmin(ctx, eventID)
	if err != nil {
		return nil, err
	}
	out := make([]StaffFinding, 0, len(rows))
	for _, v := range rows {
		out = append(out, StaffFinding{
			ID: v.ID, Kind: v.Kind, Strength: v.Strength, Reason: v.Reason, TeamIDs: v.TeamIds, UserIDs: v.UserIds,
			DistinctNetworks: int(v.DistinctNetworks), Submissions: int(v.SubmissionCount), LabTouches: int(v.LabTouchCount),
			WindowFrom: v.WindowFrom, WindowTo: v.WindowTo, ClusterLabel: v.ClusterLabel,
			VenueNetworkExcluded: v.VenueNetworkExcluded, UpdatedAt: v.UpdatedAt,
		})
	}
	return out, nil
}

// ListFairplayEvidenceForAdmin are the addresses behind one finding. The caller holds platform.addresses.read and records
// the read in the admin journal.
func (r *Findings) ListFairplayEvidenceForAdmin(ctx context.Context, findingID uuid.UUID) ([]Evidence, error) {
	rows, err := r.repo.ListFairplayEvidenceForAdmin(ctx, findingID)
	if err != nil {
		return nil, err
	}
	out := make([]Evidence, 0, len(rows))
	for _, v := range rows {
		out = append(out, Evidence{
			UserID: v.UserID, Surface: v.Surface, Address: v.Address, Network: v.Network,
			FirstSeenAt: v.FirstSeenAt, LastSeenAt: v.LastSeenAt, Touches: int(v.Touches),
		})
	}
	return out, nil
}
