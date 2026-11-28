package fairplay

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
)

type fakeReadRepo struct {
	setting []byte
	missing bool
	staff   []postgres.ListFairplayFindingsForStaffRow
}

func (f *fakeReadRepo) GetPlatformSettingByKey(context.Context, string) (postgres.AppSetting, error) {
	if f.missing {
		return postgres.AppSetting{}, pgx.ErrNoRows
	}
	return postgres.AppSetting{Value: f.setting}, nil
}

func (f *fakeReadRepo) ListFairplayFindingsForStaff(context.Context, uuid.UUID) ([]postgres.ListFairplayFindingsForStaffRow, error) {
	return f.staff, nil
}

func (f *fakeReadRepo) ListFairplayFindingsForAdmin(context.Context, uuid.UUID) ([]postgres.ListFairplayFindingsForAdminRow, error) {
	return nil, nil
}

func (f *fakeReadRepo) FairplayFindingExists(context.Context, uuid.UUID) (bool, error) {
	return true, nil
}

func (f *fakeReadRepo) ListFairplayEvidenceForAdmin(context.Context, uuid.UUID) ([]postgres.ListFairplayEvidenceForAdminRow, error) {
	return nil, nil
}

// Shadow mode is the default: with no setting, an off setting or a broken one, staff get nothing.
func TestStaffSeesFindingsOnlyWhenTheSettingIsOn(t *testing.T) {
	rows := []postgres.ListFairplayFindingsForStaffRow{{ID: id(1), Kind: KindTeamsShared, Strength: StrengthNotable}}
	for name, tc := range map[string]struct {
		repo *fakeReadRepo
		want int
	}{
		"no setting":    {&fakeReadRepo{missing: true, staff: rows}, 0},
		"off":           {&fakeReadRepo{setting: []byte("false"), staff: rows}, 0},
		"not a boolean": {&fakeReadRepo{setting: []byte(`"yes"`), staff: rows}, 0},
		"on":            {&fakeReadRepo{setting: []byte("true"), staff: rows}, 1},
	} {
		got, err := NewFindings(tc.repo).ListFairplayFindingsForStaff(context.Background(), id(7))
		if err != nil || len(got) != tc.want {
			t.Errorf("%s: %d findings (%v), want %d", name, len(got), err, tc.want)
		}
	}
}
