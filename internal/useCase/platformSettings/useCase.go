package platformSettingsUseCase

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/delivery/repository/platformSettingsRepo"
	repositoryTools "github.com/cybericebox/backend/internal/delivery/repository/tools"
	"github.com/cybericebox/backend/internal/model"
	exerciseModel "github.com/cybericebox/backend/internal/model/exercise"
	preview "github.com/cybericebox/backend/internal/model/participantPreview"
	"github.com/cybericebox/backend/internal/model/platformSettings"
	"github.com/cybericebox/backend/internal/model/rbac"
	retentionModel "github.com/cybericebox/backend/internal/model/retention"
)

type (
	PlatformSettingsUseCase struct {
		settings          *platformSettingsRepo.Repository
		retentionDefaults retentionModel.Policy
		testRunDefaults   exerciseModel.TestRunLeases
		maxUploadBytes    int64
		profiles          IProfileAvailability
		// warnedRows is the stored row version last warned about, per key (warnStored).
		warnedRows sync.Map
		now        func() time.Time
	}
	Dependencies struct {
		Repo platformSettingsRepo.Queries
		// RetentionDefaults and TestRunDefaults are in force while no typed setting is saved (env RETENTION_*,
		// EXERCISE_TEST_DEPLOY_TTL(_MAX)); the archive limits default to the domain constants. A test run lease of 0
		// (no config) is 2h, its total 8h.
		RetentionDefaults retentionModel.Policy
		TestRunDefaults   exerciseModel.TestRunLeases
		// MaxUploadBytes is the limit of one stored file (MEDIA_MAX_UPLOAD_BYTES): one archive entry may not be larger.
		// Zero: no such bound.
		MaxUploadBytes int64
		// Profiles says which node profiles a connected laboratory agent can run now. Nil: unknown, nothing is
		// reported as runnable.
		Profiles IProfileAvailability
		// Now is the clock; nil: time.Now.
		Now func() time.Time
	}
)

func NewPlatformSettingsUseCase(deps Dependencies) *PlatformSettingsUseCase {
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	testRuns := deps.TestRunDefaults
	if testRuns.Lease <= 0 {
		testRuns.Lease = defaultTestRunLease
	}
	if testRuns.Max <= 0 {
		testRuns.Max = defaultTestRunLeaseMax
	}
	u := &PlatformSettingsUseCase{
		settings:          platformSettingsRepo.New(deps.Repo),
		retentionDefaults: deps.RetentionDefaults,
		testRunDefaults:   testRuns,
		maxUploadBytes:    deps.MaxUploadBytes,
		profiles:          deps.Profiles,
		now:               now,
	}
	warnDefaultsOutOfRange(u.retentionSetting())
	warnDefaultsOutOfRange(u.archiveLimitSetting())
	warnDefaultsOutOfRange(u.testRunSetting())
	warnDefaultsOutOfRange(u.nodeProfileSetting())
	return u
}

// ListPlatformSettings returns only settings the caller (from context) may read: the caller must hold the setting's
// ReadPermission. An empty required_permission means an administrator (platform.settings.read), never anonymous.
func (u *PlatformSettingsUseCase) ListPlatformSettings(
	ctx context.Context,
) ([]platformSettingsModel.PlatformSetting, error) {
	settings, err := u.settings.List(ctx)
	if err != nil {
		return nil, model.ErrPlatform.WithError(err).WithMessage("Failed to list settings").Err()
	}
	out := make([]platformSettingsModel.PlatformSetting, 0, len(settings))
	for _, s := range settings {
		if canReadSetting(ctx, s) {
			out = append(out, s)
		}
	}
	return out, nil
}

// GetPlatformSetting loads a setting by key and enforces the read-access permission. The
// caller's role is derived from the request context, never passed in. A caller
// who may not read it gets ErrSettingNotFound (never leaks existence).
func (u *PlatformSettingsUseCase) GetPlatformSetting(
	ctx context.Context,
	key string,
) (*platformSettingsModel.PlatformSetting, error) {
	setting, err := u.settings.GetByKey(ctx, key)
	if err != nil {
		if repositoryTools.IsObjectNotFoundError(err) {
			return nil, platformSettingsModel.ErrSettingNotFound.Err()
		}
		return nil, model.ErrPlatform.WithError(err).WithMessage("Failed to get setting").Err()
	}
	if !canReadSetting(ctx, setting) {
		return nil, platformSettingsModel.ErrSettingNotFound.Err()
	}
	return &setting, nil
}

func (u *PlatformSettingsUseCase) GetPlatformSettingValue(
	ctx context.Context,
	key string,
) (json.RawMessage, error) {
	setting, err := u.GetPlatformSetting(ctx, key)
	if err != nil {
		return nil, err
	}
	return setting.Value, nil
}

// UpsertPlatformSetting is one atomic statement now (key is UNIQUE): the old
// read→create|update transaction and its unit of work are gone.
func (u *PlatformSettingsUseCase) UpsertPlatformSetting(
	ctx context.Context,
	in UpsertInput,
) (*platformSettingsModel.PlatformSetting, error) {
	if in.Key == preview.SettingKey {
		return nil, preview.ErrTypedSettingsRequired.Err()
	}
	if platformSettingsModel.IsTypedKey(in.Key) {
		return nil, platformSettingsModel.ErrTypedSettingNotGeneric.WithPublicContext("key", in.Key).Err()
	}
	if !platformSettingsModel.ValidReadPermission(in.RequiredPermission) {
		return nil, platformSettingsModel.ErrSettingAccessInvalid.Err()
	}
	saved, err := u.settings.Upsert(
		ctx,
		platformSettingsModel.NewPlatformSetting(in.Key, in.Value, in.RequiredPermission, u.now()),
	)
	if err != nil {
		return nil, model.ErrPlatform.WithError(err).WithMessage("Failed to upsert setting").Err()
	}
	return &saved, nil
}

// canReadSetting is the row filter of the settings: the read permission of the setting (today), the key of that level
// under AUTHZ_MODE keys (platform.settings.read, or platform.settings.update for a setting that only writers read).
func canReadSetting(ctx context.Context, s platformSettingsModel.PlatformSetting) bool {
	old := rbac.HasPermissionInContext(ctx, rbac.Permission(s.ReadPermission()))
	key := authz.PlatformSettingsRead
	if s.ReadPermission() == string(rbac.PermPlatformSettingsWrite) {
		key = authz.PlatformSettingsUpdate
	}
	return authz.PlatformKey(ctx, "platformSettings.read", old, key)
}
