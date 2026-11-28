// Package retentionRepo runs the data retention statements (Privacy Policy,
// "Retention"). Every method is a set operation over at most batchSize rows,
// not an aggregate mutation: the purges delete rows past their period, and
// the inactivity-warning marks are narrow writes to users.inactivity_warned_at,
// a column outside the user aggregate's UPDATE set (like last_seen).
package retentionRepo

import (
	"context"
	"encoding/json"
	"time"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	eventAnalyticsModel "github.com/cybericebox/backend/internal/model/eventAnalytics"
	retentionModel "github.com/cybericebox/backend/internal/model/retention"
)

type Queries interface {
	PurgeExpiredSessions(context.Context, postgres.PurgeExpiredSessionsParams) (int64, error)
	EraseAdminAuditAddresses(context.Context, postgres.EraseAdminAuditAddressesParams) (int64, error)
	EraseChallengeAttemptAddresses(context.Context, postgres.EraseChallengeAttemptAddressesParams) (int64, error)
	PurgeSignInAttempts(context.Context, postgres.PurgeSignInAttemptsParams) (int64, error)
	PurgeLabClientAddresses(context.Context, postgres.PurgeLabClientAddressesParams) (int64, error)
	PurgeFairplayEvidence(context.Context, postgres.PurgeFairplayEvidenceParams) (int64, error)
	PurgeFairplayFootprints(context.Context, postgres.PurgeFairplayFootprintsParams) (int64, error)
	PurgeFairplayFindings(context.Context, postgres.PurgeFairplayFindingsParams) (int64, error)
	PurgeFairplayVenueNetworks(context.Context, postgres.PurgeFairplayVenueNetworksParams) (int64, error)
	PurgeEventLabObservations(context.Context, postgres.PurgeEventLabObservationsParams) (int64, error)
	PurgeRolledUpEventLabObservations(context.Context, postgres.PurgeRolledUpEventLabObservationsParams) (int64, error)
	PurgePlatformLabCapacityObservations(context.Context, postgres.PurgePlatformLabCapacityObservationsParams) (int64, error)
	PurgeNotificationDispatches(context.Context, postgres.PurgeNotificationDispatchesParams) (int64, error)
	PurgeFinishedSignals(context.Context, postgres.PurgeFinishedSignalsParams) (int64, error)
	PurgeEventActivity(context.Context, postgres.PurgeEventActivityParams) (int64, error)
	PurgeEventStandTransitions(context.Context, postgres.PurgeEventStandTransitionsParams) (int64, error)
	PurgeEventVPNSessions(context.Context, postgres.PurgeEventVPNSessionsParams) (int64, error)
	ListLabTelemetryErasures(context.Context, postgres.ListLabTelemetryErasuresParams) ([]postgres.LabTelemetryErasure, error)
	ListLabArchiveChunksForScrub(context.Context, postgres.ListLabArchiveChunksForScrubParams) ([]postgres.ListLabArchiveChunksForScrubRow, error)
	GetLabArchiveChunkForScrub(context.Context, uuid.UUID) (postgres.GetLabArchiveChunkForScrubRow, error)
	DeleteLabArchiveChunk(context.Context, uuid.UUID) error
	UpdateLabArchiveChunkData(context.Context, postgres.UpdateLabArchiveChunkDataParams) (int64, error)
	ListLateLabObservations(context.Context, postgres.ListLateLabObservationsParams) ([]postgres.ListLateLabObservationsRow, error)
	SaveLateLabObservationArchive(context.Context, postgres.SaveLateLabObservationArchiveParams) error
	CountStaleLabObservations(context.Context, time.Time) (int64, error)
	ScrubRawLabObservations(context.Context, postgres.ScrubRawLabObservationsParams) (int64, error)
	ScrubLabMonitoringCurrent(context.Context, postgres.ScrubLabMonitoringCurrentParams) (int64, error)
	RenameErasedLabClient(context.Context, postgres.RenameErasedLabClientParams) error
	CollectLabClientIPWindows(context.Context, postgres.CollectLabClientIPWindowsParams) ([]postgres.CollectLabClientIPWindowsRow, error)
	SetLabTelemetryErasureWindows(context.Context, postgres.SetLabTelemetryErasureWindowsParams) error
	ListSettledLabTelemetryErasures(context.Context, postgres.ListSettledLabTelemetryErasuresParams) ([]postgres.ListSettledLabTelemetryErasuresRow, error)
	CountLabTelemetryErasuresQueuedBefore(context.Context, time.Time) (int64, error)
	DeleteLabTelemetryErasures(context.Context, []byte) error
	QueueLabTelemetryErasure(context.Context, uuid.UUID) (postgres.QueueLabTelemetryErasureRow, error)
	PurgeEventLabUsageMinutes(context.Context, postgres.PurgeEventLabUsageMinutesParams) (int64, error)
	PurgeEventLabMinutes(context.Context, postgres.PurgeEventLabMinutesParams) (int64, error)
	PurgeEventVPNClientMinutes(context.Context, postgres.PurgeEventVPNClientMinutesParams) (int64, error)
	PurgeEventLabTransitions(context.Context, postgres.PurgeEventLabTransitionsParams) (int64, error)
	PurgeEventLabJournalStates(context.Context, postgres.PurgeEventLabJournalStatesParams) (int64, error)
	PurgeEventLabObservationArchives(context.Context, postgres.PurgeEventLabObservationArchivesParams) (int64, error)
	PurgeEventLabTouches(context.Context, postgres.PurgeEventLabTouchesParams) (int64, error)
	PurgeEventLabTrafficCoverage(context.Context, postgres.PurgeEventLabTrafficCoverageParams) (int64, error)
	PurgeEventFormAnswers(context.Context, postgres.PurgeEventFormAnswersParams) (int64, error)
	PurgeEventAnswerFiles(context.Context, postgres.PurgeEventAnswerFilesParams) (int64, error)
	PurgeDeletedAccountsPersonalData(context.Context, postgres.PurgeDeletedAccountsPersonalDataParams) (int64, error)
	ClearReturnedInactivityWarnings(context.Context) (int64, error)
	ListInactiveAccountsToWarn(context.Context, postgres.ListInactiveAccountsToWarnParams) ([]postgres.ListInactiveAccountsToWarnRow, error)
	MarkInactivityWarned(context.Context, postgres.MarkInactivityWarnedParams) (int64, error)
	ListInactiveAccountsToDelete(context.Context, postgres.ListInactiveAccountsToDeleteParams) ([]postgres.ListInactiveAccountsToDeleteRow, error)
	PurgeExpiredEventInvitations(context.Context, postgres.PurgeExpiredEventInvitationsParams) (int64, error)
	PurgeExpiredTemporalCodes(context.Context, postgres.PurgeExpiredTemporalCodesParams) (int64, error)
	PurgeSecondFactorPending(context.Context, postgres.PurgeSecondFactorPendingParams) (int64, error)
	PurgeSecondFactorStarts(context.Context, postgres.PurgeSecondFactorStartsParams) (int64, error)
	PurgeUnconfirmedAccounts(context.Context, postgres.PurgeUnconfirmedAccountsParams) (int64, error)
}

type Repository struct{ q Queries }

func New(q Queries) *Repository { return &Repository{q: q} }

func (r *Repository) PurgeExpiredSessions(ctx context.Context, expiredBefore time.Time, batchSize int32) (int64, error) {
	return r.q.PurgeExpiredSessions(ctx, postgres.PurgeExpiredSessionsParams{ExpiredBefore: expiredBefore, BatchSize: batchSize})
}

// EraseAdminAuditAddresses clears the client address of admin journal entries made before createdBefore.
func (r *Repository) EraseAdminAuditAddresses(ctx context.Context, createdBefore time.Time, batchSize int32) (int64, error) {
	return r.q.EraseAdminAuditAddresses(ctx, postgres.EraseAdminAuditAddressesParams{CreatedBefore: createdBefore, BatchSize: batchSize})
}

// EraseChallengeAttemptAddresses clears the client address of flag attempts made before createdBefore.
func (r *Repository) EraseChallengeAttemptAddresses(ctx context.Context, createdBefore time.Time, batchSize int32) (int64, error) {
	return r.q.EraseChallengeAttemptAddresses(ctx, postgres.EraseChallengeAttemptAddressesParams{CreatedBefore: createdBefore, BatchSize: batchSize})
}

// PurgeSignInAttempts deletes the sign-in attempts made before createdBefore.
func (r *Repository) PurgeSignInAttempts(ctx context.Context, createdBefore time.Time, batchSize int32) (int64, error) {
	return r.q.PurgeSignInAttempts(ctx, postgres.PurgeSignInAttemptsParams{CreatedBefore: createdBefore, BatchSize: batchSize})
}

// PurgeLabClientAddresses deletes the lab client addresses last seen before seenBefore.
func (r *Repository) PurgeLabClientAddresses(ctx context.Context, seenBefore time.Time, batchSize int32) (int64, error) {
	return r.q.PurgeLabClientAddresses(ctx, postgres.PurgeLabClientAddressesParams{SeenBefore: seenBefore, BatchSize: batchSize})
}

// PurgeFairplayAddresses deletes the fair play address evidence and footprints last seen before seenBefore and the findings
// last updated before it (a finding never outlives the data it was derived from). The count is the largest of the three
// batches, so the caller keeps going while any of them is full.
func (r *Repository) PurgeFairplayAddresses(ctx context.Context, seenBefore time.Time, batchSize int32) (int64, error) {
	evidence, err := r.q.PurgeFairplayEvidence(ctx, postgres.PurgeFairplayEvidenceParams{SeenBefore: seenBefore, BatchSize: batchSize})
	if err != nil {
		return 0, err
	}
	footprints, err := r.q.PurgeFairplayFootprints(ctx, postgres.PurgeFairplayFootprintsParams{SeenBefore: seenBefore, BatchSize: batchSize})
	if err != nil {
		return evidence, err
	}
	findings, err := r.q.PurgeFairplayFindings(ctx, postgres.PurgeFairplayFindingsParams{UpdatedBefore: seenBefore, BatchSize: batchSize})
	if err != nil {
		return max(evidence, footprints), err
	}
	venues, err := r.q.PurgeFairplayVenueNetworks(ctx, postgres.PurgeFairplayVenueNetworksParams{FoundBefore: seenBefore, BatchSize: batchSize})
	return max(evidence, footprints, findings, venues), err
}

func (r *Repository) PurgeEventLabObservations(ctx context.Context, observedBefore time.Time, batchSize int32) (int64, error) {
	return r.q.PurgeEventLabObservations(ctx, postgres.PurgeEventLabObservationsParams{ObservedBefore: observedBefore, BatchSize: batchSize})
}

// PurgeRolledUpEventLabObservations removes raw lab snapshots received before
// receivedBefore that the rollups have consumed, keeping the latest one of
// every lab group.
func (r *Repository) PurgeRolledUpEventLabObservations(
	ctx context.Context, receivedBefore time.Time, batchSize int32,
) (int64, error) {
	params := postgres.PurgeRolledUpEventLabObservationsParams{
		ReceivedBefore: receivedBefore, BatchSize: batchSize,
	}
	return r.q.PurgeRolledUpEventLabObservations(ctx, params)
}

func (r *Repository) PurgePlatformLabCapacityObservations(ctx context.Context, observedBefore time.Time, batchSize int32) (int64, error) {
	return r.q.PurgePlatformLabCapacityObservations(ctx, postgres.PurgePlatformLabCapacityObservationsParams{ObservedBefore: observedBefore, BatchSize: batchSize})
}

func (r *Repository) PurgeNotificationDispatches(ctx context.Context, createdBefore time.Time, batchSize int32) (int64, error) {
	return r.q.PurgeNotificationDispatches(ctx, postgres.PurgeNotificationDispatchesParams{CreatedBefore: createdBefore, BatchSize: batchSize})
}

// PurgeFinishedSignals removes signals finished and created before
// createdBefore, with their hook executions.
func (r *Repository) PurgeFinishedSignals(ctx context.Context, createdBefore time.Time, batchSize int32) (int64, error) {
	return r.q.PurgeFinishedSignals(ctx, postgres.PurgeFinishedSignalsParams{CreatedBefore: createdBefore, BatchSize: batchSize})
}

// PurgeEventAnalytics removes the analytics logs (activity, stand
// transitions, VPN sessions, lab access aggregates and their coverage) of events that ended before endedBefore: up to batchSize rows
// of each log per call. The sum reaches batchSize while either log may hold
// more, so the drain loop runs until both are clear.
func (r *Repository) PurgeEventAnalytics(ctx context.Context, endedBefore time.Time, batchSize int32) (int64, error) {
	activity, err := r.q.PurgeEventActivity(ctx, postgres.PurgeEventActivityParams{EndedBefore: endedBefore, BatchSize: batchSize})
	if err != nil {
		return activity, err
	}
	transitions, err := r.q.PurgeEventStandTransitions(ctx, postgres.PurgeEventStandTransitionsParams{EndedBefore: endedBefore, BatchSize: batchSize})
	if err != nil {
		return activity + transitions, err
	}
	sessions, err := r.q.PurgeEventVPNSessions(ctx, postgres.PurgeEventVPNSessionsParams{EndedBefore: endedBefore, BatchSize: batchSize})
	if err != nil {
		return activity + transitions + sessions, err
	}
	touches, err := r.q.PurgeEventLabTouches(ctx, postgres.PurgeEventLabTouchesParams{EndedBefore: endedBefore, BatchSize: batchSize})
	if err != nil {
		return activity + transitions + sessions + touches, err
	}
	coverage, err := r.q.PurgeEventLabTrafficCoverage(ctx, postgres.PurgeEventLabTrafficCoverageParams{EndedBefore: endedBefore, BatchSize: batchSize})
	total := activity + transitions + sessions + touches + coverage
	return total, err
}

// PurgeEventLabTelemetry removes the derived lab telemetry of finished events: the data about containers, labs
// and teams once it is older than closedBefore, the data about participants (client minutes, client transitions
// and states, the raw archive) once it is older than participantsBefore. Events with no end lose only rows older
// than the cutoffs. Up to batchSize rows of each table per call; the sum reaches batchSize while any table may
// hold more, so the drain loop runs until all are clear.
func (r *Repository) PurgeEventLabTelemetry(ctx context.Context, closedBefore, participantsBefore time.Time, batchSize int32) (int64, error) {
	var total int64
	for _, purge := range []func() (int64, error){
		func() (int64, error) {
			return r.q.PurgeEventLabUsageMinutes(ctx, postgres.PurgeEventLabUsageMinutesParams{ClosedBefore: closedBefore, BatchSize: batchSize})
		},
		func() (int64, error) {
			return r.q.PurgeEventLabMinutes(ctx, postgres.PurgeEventLabMinutesParams{ClosedBefore: closedBefore, BatchSize: batchSize})
		},
		func() (int64, error) {
			return r.q.PurgeEventLabTransitions(ctx, postgres.PurgeEventLabTransitionsParams{ClosedBefore: closedBefore, BatchSize: batchSize})
		},
		func() (int64, error) {
			return r.q.PurgeEventLabJournalStates(ctx, postgres.PurgeEventLabJournalStatesParams{ClosedBefore: closedBefore, BatchSize: batchSize})
		},
		func() (int64, error) {
			return r.q.PurgeEventVPNClientMinutes(ctx, postgres.PurgeEventVPNClientMinutesParams{ClosedBefore: participantsBefore, BatchSize: batchSize})
		},
		func() (int64, error) {
			return r.q.PurgeEventLabTransitions(ctx, postgres.PurgeEventLabTransitionsParams{
				ClosedBefore: participantsBefore, WithClients: true, BatchSize: batchSize,
			})
		},
		func() (int64, error) {
			return r.q.PurgeEventLabJournalStates(ctx, postgres.PurgeEventLabJournalStatesParams{
				ClosedBefore: participantsBefore, WithClients: true, BatchSize: batchSize,
			})
		},
		func() (int64, error) {
			return r.q.PurgeEventLabObservationArchives(ctx, postgres.PurgeEventLabObservationArchivesParams{ClosedBefore: participantsBefore, BatchSize: batchSize})
		},
	} {
		n, err := purge()
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func (r *Repository) PurgeEventFormAnswers(ctx context.Context, endedBefore time.Time, batchSize int32) (int64, error) {
	return r.q.PurgeEventFormAnswers(ctx, postgres.PurgeEventFormAnswersParams{EndedBefore: endedBefore, BatchSize: batchSize})
}

// PurgeEventAnswerFiles releases the answer files of events that ended
// before endedBefore and the uploads never used in an answer.
func (r *Repository) PurgeEventAnswerFiles(ctx context.Context, endedBefore, unusedBefore time.Time, batchSize int32) (int64, error) {
	return r.q.PurgeEventAnswerFiles(ctx, postgres.PurgeEventAnswerFilesParams{EndedBefore: endedBefore, PendingBefore: unusedBefore, BatchSize: batchSize})
}

// PurgeDeletedAccounts removes the residual personal data of up to batchSize
// deleted accounts and returns how many accounts it processed.
func (r *Repository) PurgeDeletedAccounts(ctx context.Context, now time.Time, batchSize int32) (int64, error) {
	return r.q.PurgeDeletedAccountsPersonalData(ctx, postgres.PurgeDeletedAccountsPersonalDataParams{PurgedAt: now, BatchSize: batchSize})
}

func (r *Repository) ClearReturnedInactivityWarnings(ctx context.Context) (int64, error) {
	return r.q.ClearReturnedInactivityWarnings(ctx)
}

func (r *Repository) ListInactiveAccountsToWarn(ctx context.Context, inactiveSince time.Time, batchSize int32) ([]retentionModel.InactiveAccount, error) {
	rows, err := r.q.ListInactiveAccountsToWarn(ctx, postgres.ListInactiveAccountsToWarnParams{InactiveSince: inactiveSince, BatchSize: batchSize})
	if err != nil {
		return nil, err
	}
	out := make([]retentionModel.InactiveAccount, 0, len(rows))
	for _, row := range rows {
		out = append(out, retentionModel.InactiveAccount{UserID: row.ID, FirstName: row.FirstName, LastSeen: row.LastSeen})
	}
	return out, nil
}

// MarkInactivityWarned records the warning; false when the account was
// already warned or deleted meanwhile.
func (r *Repository) MarkInactivityWarned(ctx context.Context, userID uuid.UUID, warnedAt time.Time) (bool, error) {
	n, err := r.q.MarkInactivityWarned(ctx, postgres.MarkInactivityWarnedParams{ID: userID, WarnedAt: warnedAt})
	return n == 1, err
}

func (r *Repository) ListInactiveAccountsToDelete(ctx context.Context, warnedBefore time.Time, batchSize int32) ([]retentionModel.WarnedAccount, error) {
	rows, err := r.q.ListInactiveAccountsToDelete(ctx, postgres.ListInactiveAccountsToDeleteParams{WarnedBefore: warnedBefore, BatchSize: batchSize})
	if err != nil {
		return nil, err
	}
	out := make([]retentionModel.WarnedAccount, 0, len(rows))
	for _, row := range rows {
		out = append(out, retentionModel.WarnedAccount{UserID: row.ID, WarnedAt: row.WarnedAt})
	}
	return out, nil
}

// PurgeExpiredEventInvitations removes pending invitations that can no longer
// be accepted since before expiredBefore.
func (r *Repository) PurgeExpiredEventInvitations(ctx context.Context, expiredBefore time.Time, batchSize int32) (int64, error) {
	return r.q.PurgeExpiredEventInvitations(ctx, postgres.PurgeExpiredEventInvitationsParams{ExpiredBefore: expiredBefore, BatchSize: batchSize})
}

// PurgeExpiredTemporalCodes removes up to batchSize one-time codes (reset, confirmation, email change, setup
// links) that expired before expiredBefore.
func (r *Repository) PurgeExpiredTemporalCodes(ctx context.Context, expiredBefore time.Time, batchSize int32) (int64, error) {
	return r.q.PurgeExpiredTemporalCodes(ctx, postgres.PurgeExpiredTemporalCodesParams{ExpiredBefore: expiredBefore, BatchSize: batchSize})
}

// PurgeUnconfirmedAccounts removes up to batchSize accounts whose
// registration was never finished, created before createdBefore and holding
// no invitation live at now; their teams are handed over or removed in the
// same statement. It returns how many accounts it removed.
func (r *Repository) PurgeUnconfirmedAccounts(ctx context.Context, createdBefore, now time.Time, batchSize int32) (int64, error) {
	return r.q.PurgeUnconfirmedAccounts(ctx, postgres.PurgeUnconfirmedAccountsParams{CreatedBefore: createdBefore, NowAt: now, BatchSize: batchSize})
}

// LabTelemetryErasure is a person erased from the lab telemetry whose data still gets rewritten: ClientName becomes
// Pseudonym. The entry exists only until the cleanup has settled.
type LabTelemetryErasure struct {
	UserID     uuid.UUID
	ClientName string
	Pseudonym  string
	EventIDs   []uuid.UUID
	QueuedAt   time.Time
	// EraseIP: the IP assigned to the client goes too (erasure on request); an account deletion leaves the IPs.
	EraseIP bool
	// Windows are the periods the client held its IPs in each lab group, collected for erasure on request.
	Windows []eventAnalyticsModel.LabIPWindow
}

// LabArchiveChunk is an archive chunk to scrub.
type LabArchiveChunk struct {
	ID    uuid.UUID
	Codec string
	Data  []byte
}

// LabTelemetryErasures lists up to batchSize queued entries after the given (queued_at, user_id), oldest first.
func (r *Repository) LabTelemetryErasures(ctx context.Context, after LabTelemetryErasure, batchSize int32) ([]LabTelemetryErasure, error) {
	rows, err := r.q.ListLabTelemetryErasures(ctx, postgres.ListLabTelemetryErasuresParams{
		AfterQueuedAt: after.QueuedAt, AfterUserID: after.UserID, BatchSize: batchSize,
	})
	if err != nil {
		return nil, err
	}
	out := make([]LabTelemetryErasure, 0, len(rows))
	for _, row := range rows {
		out = append(out, LabTelemetryErasure{
			UserID: row.UserID, ClientName: row.ClientName, Pseudonym: row.Pseudonym, EventIDs: row.EventIds, QueuedAt: row.QueuedAt, EraseIP: row.EraseIp, Windows: windowsOf(row.IpWindows),
		})
	}
	return out, nil
}

// SettledLabTelemetryErasures lists the entries (user and queue time) that may be closed after the pass that
// follows: settled by settledBefore, or older than forceBefore whatever the archive says.
func (r *Repository) SettledLabTelemetryErasures(ctx context.Context, settledBefore, forceBefore time.Time) ([]LabTelemetryErasure, error) {
	rows, err := r.q.ListSettledLabTelemetryErasures(ctx, postgres.ListSettledLabTelemetryErasuresParams{
		SettledBefore: settledBefore, ForceBefore: forceBefore,
	})
	if err != nil {
		return nil, err
	}
	out := make([]LabTelemetryErasure, 0, len(rows))
	for _, row := range rows {
		out = append(out, LabTelemetryErasure{UserID: row.UserID, QueuedAt: row.QueuedAt})
	}
	return out, nil
}

// LabTelemetryErasuresQueuedBefore counts the entries older than the given time.
func (r *Repository) LabTelemetryErasuresQueuedBefore(ctx context.Context, before time.Time) (int64, error) {
	return r.q.CountLabTelemetryErasuresQueuedBefore(ctx, before)
}

// DeleteLabTelemetryErasures closes the entries, matched by user and queue time: one queued again meanwhile stays.
// The link between the person and the pseudonym goes with them.
func (r *Repository) DeleteLabTelemetryErasures(ctx context.Context, entries []LabTelemetryErasure) error {
	type entry struct {
		UserID   uuid.UUID `json:"user_id"`
		QueuedAt time.Time `json:"queued_at"`
	}
	list := make([]entry, 0, len(entries))
	for _, e := range entries {
		list = append(list, entry{UserID: e.UserID, QueuedAt: e.QueuedAt})
	}
	data, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return r.q.DeleteLabTelemetryErasures(ctx, data)
}

// QueueLabTelemetryErasure erases one person on request (see the statement) and returns the queued entry.
func (r *Repository) QueueLabTelemetryErasure(ctx context.Context, userID uuid.UUID) (LabTelemetryErasure, error) {
	row, err := r.q.QueueLabTelemetryErasure(ctx, userID)
	if err != nil {
		return LabTelemetryErasure{}, err
	}
	return LabTelemetryErasure{
		UserID: row.UserID, ClientName: row.ClientName, Pseudonym: row.Pseudonym, EventIDs: row.EventIds, QueuedAt: row.QueuedAt, EraseIP: row.EraseIp, Windows: windowsOf(row.IpWindows),
	}, nil
}

// ScrubRawLabObservations rewrites up to batchSize raw observations of the events that carry the client name.
func (r *Repository) ScrubRawLabObservations(ctx context.Context, e LabTelemetryErasure, batchSize int32) (int64, error) {
	return r.q.ScrubRawLabObservations(ctx, postgres.ScrubRawLabObservationsParams{
		ClientName: e.ClientName, Pseudonym: e.Pseudonym, EventIds: e.EventIDs, BatchSize: batchSize, Windows: windowsJSON(e),
	})
}

// ScrubLabMonitoringCurrent rewrites the current state of the events that carries the client name.
func (r *Repository) ScrubLabMonitoringCurrent(ctx context.Context, e LabTelemetryErasure) (int64, error) {
	return r.q.ScrubLabMonitoringCurrent(ctx, postgres.ScrubLabMonitoringCurrentParams{
		ClientName: e.ClientName, Pseudonym: e.Pseudonym, EventIds: e.EventIDs, Windows: windowsJSON(e),
	})
}

// windowsJSON is the entry's IP windows as the statements read them, never null.
func windowsJSON(e LabTelemetryErasure) []byte {
	if len(e.Windows) == 0 {
		return []byte("[]")
	}
	data, err := json.Marshal(e.Windows)
	if err != nil {
		return []byte("[]")
	}
	return data
}

func windowsOf(data []byte) []eventAnalyticsModel.LabIPWindow {
	var out []eventAnalyticsModel.LabIPWindow
	if len(data) == 0 || json.Unmarshal(data, &out) != nil {
		return nil
	}
	return out
}

// CollectLabClientIPWindows lists when the live telemetry (raw rows and current state) gave which IP to the erased
// client in which lab group.
func (r *Repository) CollectLabClientIPWindows(ctx context.Context, e LabTelemetryErasure) ([]eventAnalyticsModel.LabIPWindow, error) {
	rows, err := r.q.CollectLabClientIPWindows(ctx, postgres.CollectLabClientIPWindowsParams{
		EventIds: e.EventIDs, ClientName: e.ClientName, Pseudonym: e.Pseudonym,
	})
	if err != nil {
		return nil, err
	}
	out := make([]eventAnalyticsModel.LabIPWindow, 0, len(rows))
	for _, row := range rows {
		out = append(out, eventAnalyticsModel.LabIPWindow{
			TeamID: row.TeamID, Group: row.LabGroupName, IP: row.Ip, From: row.FirstAt, To: row.LastAt,
		})
	}
	return out, nil
}

// SetLabTelemetryErasureWindows stores the entry's IP windows.
func (r *Repository) SetLabTelemetryErasureWindows(ctx context.Context, userID uuid.UUID, windows []eventAnalyticsModel.LabIPWindow) error {
	return r.q.SetLabTelemetryErasureWindows(ctx, postgres.SetLabTelemetryErasureWindowsParams{
		UserID: userID, Windows: windowsJSON(LabTelemetryErasure{Windows: windows}),
	})
}

// RenameErasedLabClient gives the rollup rows still named after the client its pseudonym.
func (r *Repository) RenameErasedLabClient(ctx context.Context, e LabTelemetryErasure) error {
	return r.q.RenameErasedLabClient(ctx, postgres.RenameErasedLabClientParams{ClientName: e.ClientName, Pseudonym: e.Pseudonym})
}

// LabArchiveChunksForScrub pages through an event's archive chunks by id.
func (r *Repository) LabArchiveChunksForScrub(ctx context.Context, eventID, afterID uuid.UUID, pageSize int32) ([]LabArchiveChunk, error) {
	rows, err := r.q.ListLabArchiveChunksForScrub(ctx, postgres.ListLabArchiveChunksForScrubParams{
		EventID: eventID, AfterID: afterID, PageSize: pageSize,
	})
	if err != nil {
		return nil, err
	}
	out := make([]LabArchiveChunk, 0, len(rows))
	for _, row := range rows {
		out = append(out, LabArchiveChunk{ID: row.ID, Codec: row.Codec, Data: row.Data})
	}
	return out, nil
}

// LabArchiveChunk reads one chunk to scrub.
func (r *Repository) LabArchiveChunk(ctx context.Context, id uuid.UUID) (LabArchiveChunk, error) {
	row, err := r.q.GetLabArchiveChunkForScrub(ctx, id)
	if err != nil {
		return LabArchiveChunk{}, err
	}
	return LabArchiveChunk{ID: row.ID, Codec: row.Codec, Data: row.Data}, nil
}

// SaveScrubbedLabArchiveChunk replaces the data of a chunk if it still is what was read; false means another scrub
// changed it meanwhile and the caller reads it again.
func (r *Repository) SaveScrubbedLabArchiveChunk(ctx context.Context, id uuid.UUID, oldData, data []byte) (bool, error) {
	n, err := r.q.UpdateLabArchiveChunkData(ctx, postgres.UpdateLabArchiveChunkDataParams{ID: id, Data: data, OldData: oldData})
	return n > 0, err
}

// LateLabObservation is a raw row no archive chunk holds although the archive cursor is past it.
type LateLabObservation struct {
	ID         uuid.UUID
	ReceivedAt time.Time
	Line       string
}

// LateLabObservations lists up to limit raw rows of one event (returned) that were committed behind the archive
// cursor and are in no chunk, older than receivedBefore.
func (r *Repository) LateLabObservations(ctx context.Context, receivedBefore time.Time, limit int32) (uuid.UUID, []LateLabObservation, error) {
	rows, err := r.q.ListLateLabObservations(ctx, postgres.ListLateLabObservationsParams{ReceivedBefore: receivedBefore, RowLimit: limit})
	if err != nil || len(rows) == 0 {
		return uuid.Nil, nil, err
	}
	out := make([]LateLabObservation, 0, len(rows))
	for _, row := range rows {
		out = append(out, LateLabObservation{ID: row.ID, ReceivedAt: row.ReceivedAt, Line: row.Line})
	}
	return rows[0].EventID, out, nil
}

// SaveLateLabArchive stores the late rows as a chunk of their own (the archive cursor stays where it is).
func (r *Repository) SaveLateLabArchive(ctx context.Context, eventID uuid.UUID, rows []LateLabObservation, codec string, data []byte) error {
	first, last := rows[0], rows[len(rows)-1]
	ids := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	start := first.ReceivedAt.UTC().Truncate(time.Hour)
	return r.q.SaveLateLabObservationArchive(ctx, postgres.SaveLateLabObservationArchiveParams{
		ID: uuid.Must(uuid.NewV7()), EventID: eventID, PeriodStart: start, PeriodEnd: start.Add(time.Hour),
		RowCount:        int32(len(rows)), //nolint:gosec // bounded by the page size
		FirstReceivedAt: first.ReceivedAt, FirstID: first.ID, LastReceivedAt: last.ReceivedAt, LastID: last.ID,
		Codec: codec, Data: data, RowIds: ids,
	})
}

// StaleLabObservations counts the raw rows observed before the given time that are still there.
func (r *Repository) StaleLabObservations(ctx context.Context, before time.Time) (int64, error) {
	return r.q.CountStaleLabObservations(ctx, before)
}

// DeleteLabArchiveChunk drops a chunk that cannot be read.
func (r *Repository) DeleteLabArchiveChunk(ctx context.Context, id uuid.UUID) error {
	return r.q.DeleteLabArchiveChunk(ctx, id)
}

// PurgeSecondFactorPending removes up to batchSize first factors that wait for the mailbox confirmation and whose link
// expired before expiredBefore, or whose session is gone.
func (r *Repository) PurgeSecondFactorPending(ctx context.Context, expiredBefore time.Time, batchSize int32) (int64, error) {
	return r.q.PurgeSecondFactorPending(ctx, postgres.PurgeSecondFactorPendingParams{ExpiredBefore: expiredBefore, BatchSize: batchSize})
}

// PurgeSecondFactorStarts removes up to batchSize counts of enrolment starts whose window opened before windowBefore.
func (r *Repository) PurgeSecondFactorStarts(ctx context.Context, windowBefore time.Time, batchSize int32) (int64, error) {
	return r.q.PurgeSecondFactorStarts(ctx, postgres.PurgeSecondFactorStartsParams{WindowBefore: windowBefore, BatchSize: batchSize})
}
