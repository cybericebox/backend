package jobsRegistry

import (
	"time"

	"github.com/riverqueue/river"

	"github.com/cybericebox/backend/internal/jobs/accountinactivity"
	"github.com/cybericebox/backend/internal/jobs/agentmaintenance"
	"github.com/cybericebox/backend/internal/jobs/broadcastsend"
	"github.com/cybericebox/backend/internal/jobs/clusterreservations"
	"github.com/cybericebox/backend/internal/jobs/dataretention"
	"github.com/cybericebox/backend/internal/jobs/draftkeygc"
	"github.com/cybericebox/backend/internal/jobs/errorjournal"
	"github.com/cybericebox/backend/internal/jobs/eventanalytics"
	"github.com/cybericebox/backend/internal/jobs/eventformdelivery"
	"github.com/cybericebox/backend/internal/jobs/eventmail"
	"github.com/cybericebox/backend/internal/jobs/eventscoringpopulation"
	"github.com/cybericebox/backend/internal/jobs/eventstands"
	"github.com/cybericebox/backend/internal/jobs/exerciseexport"
	"github.com/cybericebox/backend/internal/jobs/exerciseimport"
	"github.com/cybericebox/backend/internal/jobs/fairplayscan"
	"github.com/cybericebox/backend/internal/jobs/idempotencygc"
	"github.com/cybericebox/backend/internal/jobs/imageblobpush"
	"github.com/cybericebox/backend/internal/jobs/imageregistrygc"
	"github.com/cybericebox/backend/internal/jobs/labaccesssync"
	"github.com/cybericebox/backend/internal/jobs/labcleanup"
	"github.com/cybericebox/backend/internal/jobs/labgroupsweep"
	"github.com/cybericebox/backend/internal/jobs/lablifecycle"
	"github.com/cybericebox/backend/internal/jobs/mediaencrypt"
	"github.com/cybericebox/backend/internal/jobs/mediagc"
	"github.com/cybericebox/backend/internal/jobs/notify"
	"github.com/cybericebox/backend/internal/jobs/registrycheck"
	"github.com/cybericebox/backend/internal/jobs/resourcecalendar"
	"github.com/cybericebox/backend/internal/jobs/resultchangegc"
	"github.com/cybericebox/backend/internal/jobs/signalprocessing"
	"github.com/cybericebox/backend/internal/jobs/testdeployexpiry"
	"github.com/cybericebox/backend/internal/jobs/testdeploygc"
	"github.com/cybericebox/backend/internal/jobs/testdeployremovalcheck"
	jobsModel "github.com/cybericebox/backend/internal/model/jobs"
)

// iUseCase is the worker layer's hidden, unified requirement on the application's
// use-case aggregate — the union of every job's narrow port. It is satisfied
// structurally by the concrete *iUseCase.UseCase handed to RegisterAll (the worker
// package never imports the iUseCase package). Add a job's port here when wiring it.
type (
	iUseCase interface {
		notifyJob.IUseCase
		broadcastsendJob.IUseCase
		mediagcJob.IUseCase
		mediaencryptJob.IUseCase
		idempotencygcJob.IUseCase
		draftkeygcJob.IUseCase
		eventscoringpopulationJob.IUseCase
		eventformdeliveryJob.IUseCase
		eventstandsJob.IUseCase
		agentmaintenanceJob.IUseCase
		eventmailJob.IUseCase
		resultchangegcJob.IUseCase
		testdeploygcJob.IUseCase
		testdeployexpiryJob.IUseCase
		testdeployremovalcheckJob.IUseCase
		labcleanupJob.IUseCase
		labgroupsweepJob.IUseCase
		labaccesssyncJob.IUseCase
		lablifecycleJob.IUseCase
		signalprocessingJob.IUseCase
		dataretentionJob.IUseCase
		accountinactivityJob.IUseCase
		eventanalyticsJob.IUseCase
		errorjournalJob.IUseCase
		resourcecalendarJob.IUseCase
		clusterreservationsJob.IUseCase
		imageblobpushJob.IUseCase
		imageregistrygcJob.IUseCase
		registrycheckJob.IUseCase
		exerciseimportJob.IUseCase
		exerciseexportJob.IUseCase
		fairplayscanJob.IUseCase
	}
	workerRegistry struct {
		uc                   iUseCase
		laboratoriesEnabled  bool
		labSweepInterval     time.Duration
		labLifecycleInterval time.Duration
	}
)

// RegistryCheckInterval is the period of the check of the image registry credentials.
const RegistryCheckInterval = 6 * time.Hour

// ClusterReservationsInterval is the period of the reconcile of the cluster reservations with the agents.
const ClusterReservationsInterval = 5 * time.Minute

// DefaultLabSweepInterval is the period of the orphan lab group sweep when none is configured.
const DefaultLabSweepInterval = 30 * time.Second

// labTeardownInterval is the period of the periodic jobs that remove lab groups and labs (expired test labs,
// withdrawn events, queued group cleanups). Explicit triggers (terminate, delete, the job scheduled at a lease's
// end) run at once; this tick only bounds how long a missed one waits. Every pass starts with an indexed query
// and does nothing when nothing is due.
const labTeardownInterval = 30 * time.Second

// NewWorkerRegistry receives the configuration-time fact only. It never probes
// the agent: a temporary unhealthy agent should still have its durable work
// retained for recovery, while no configured agent must create no lab jobs.
//
// labSweepInterval is the period of the orphan lab group sweep (a non-positive value means the default).
func NewWorkerRegistry(uc iUseCase, laboratoriesEnabled bool, labSweepInterval time.Duration, lifecycleInterval ...time.Duration) *workerRegistry {
	if labSweepInterval <= 0 {
		labSweepInterval = DefaultLabSweepInterval
	}
	interval := 2 * time.Second
	if len(lifecycleInterval) > 0 && lifecycleInterval[0] > 0 {
		interval = lifecycleInterval[0]
	}
	return &workerRegistry{uc: uc, laboratoriesEnabled: laboratoriesEnabled, labSweepInterval: labSweepInterval, labLifecycleInterval: interval}
}

// RegisterAll adds every job's worker to the bundle — one AddWorker line per job.
// Each job's args type T is inferred from its constructor's return, so AddWorker is
// called here per job (a heterogeneous-T slice of bare workers is not expressible in
// Go). Adding a job = import it, embed its port in useCase, add one line below.
func (wr *workerRegistry) RegisterAll(workers *river.Workers) {
	river.AddWorker(workers, notifyJob.NewWorker(wr.uc))
	river.AddWorker(workers, broadcastsendJob.NewWorker(wr.uc))
	river.AddWorker(workers, mediagcJob.NewWorker(wr.uc))
	river.AddWorker(workers, mediaencryptJob.NewWorker(wr.uc))
	river.AddWorker(workers, idempotencygcJob.NewWorker(wr.uc))
	river.AddWorker(workers, draftkeygcJob.NewWorker(wr.uc))
	river.AddWorker(workers, eventscoringpopulationJob.NewWorker(wr.uc))
	river.AddWorker(workers, eventformdeliveryJob.NewWorker(wr.uc))
	// Stands also prepare static challenges, so the engine runs even without
	// a configured Laboratory agent.
	river.AddWorker(workers, eventstandsJob.NewWorker(wr.uc))
	river.AddWorker(workers, agentmaintenanceJob.NewWorker(wr.uc))
	river.AddWorker(workers, resultchangegcJob.NewWorker(wr.uc))
	river.AddWorker(workers, eventmailJob.NewWorker(wr.uc))
	if wr.laboratoriesEnabled {
		river.AddWorker(workers, testdeploygcJob.NewWorker(wr.uc))
		river.AddWorker(workers, testdeployexpiryJob.NewWorker(wr.uc))
		river.AddWorker(workers, testdeployremovalcheckJob.NewWorker(wr.uc))
		river.AddWorker(workers, labcleanupJob.NewWorker(wr.uc))
		river.AddWorker(workers, labgroupsweepJob.NewWorker(wr.uc))
		river.AddWorker(workers, labaccesssyncJob.NewWorker(wr.uc))
		river.AddWorker(workers, lablifecycleJob.NewWorker(wr.uc))
		river.AddWorker(workers, clusterreservationsJob.NewWorker(wr.uc))
	}
	river.AddWorker(workers, signalprocessingJob.NewWorker(wr.uc))
	river.AddWorker(workers, dataretentionJob.NewWorker(wr.uc))
	river.AddWorker(workers, accountinactivityJob.NewWorker(wr.uc))
	river.AddWorker(workers, eventanalyticsJob.NewWorker(wr.uc))
	river.AddWorker(workers, errorjournalJob.NewPurgeWorker(wr.uc))
	river.AddWorker(workers, resourcecalendarJob.NewWorker(wr.uc))
	river.AddWorker(workers, imageblobpushJob.NewWorker(wr.uc))
	river.AddWorker(workers, imageregistrygcJob.NewWorker(wr.uc))
	river.AddWorker(workers, registrycheckJob.NewWorker(wr.uc))
	river.AddWorker(workers, exerciseimportJob.NewWorker(wr.uc))
	river.AddWorker(workers, exerciseexportJob.NewWorker(wr.uc))
	river.AddWorker(workers, fairplayscanJob.NewWorker(wr.uc))
}

// PeriodicJobs declares the schedule-driven jobs (queried by the worker
// client at start).
func (wr *workerRegistry) PeriodicJobs() []*river.PeriodicJob {
	jobs := []*river.PeriodicJob{
		river.NewPeriodicJob(
			river.PeriodicInterval(time.Hour),
			func() (river.JobArgs, *river.InsertOpts) { return jobsModel.MediaGCArgs{}, nil },
			&river.PeriodicJobOpts{RunOnStart: true},
		),
		// Objects stored plain before file encryption existed move to encrypted ones, hourly, one pass at a time. A pass that
		// finds nothing plain ends at once.
		river.NewPeriodicJob(river.PeriodicInterval(time.Hour), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.MediaEncryptArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		// Unused platform registry tags (no version uses them, older than a day), hourly, one pass at a time.
		river.NewPeriodicJob(river.PeriodicInterval(time.Hour), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.ImageRegistryGCArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		// Registry credentials (platform push/pull tokens, organizer secrets of live events): authentication only,
		// every 6 hours, one pass at a time, no retries (the next tick checks again).
		river.NewPeriodicJob(river.PeriodicInterval(RegistryCheckInterval), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.RegistryCheckArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		river.NewPeriodicJob(river.PeriodicInterval(time.Hour), func() (river.JobArgs, *river.InsertOpts) { return jobsModel.IdempotencyGCArgs{}, standPassInsertOpts() }, &river.PeriodicJobOpts{RunOnStart: true}),
		// Draft keys nobody used for two days (a read deletes the stale keys of its person; this catches the rest), hourly.
		river.NewPeriodicJob(river.PeriodicInterval(time.Hour), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.DraftKeyGCArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		river.NewPeriodicJob(river.PeriodicInterval(5*time.Minute), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.ResultChangeGCArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		river.NewPeriodicJob(river.PeriodicInterval(time.Minute), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.EventScoringPopulationArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		river.NewPeriodicJob(river.PeriodicInterval(time.Minute), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.EventFormDeliveryArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		river.NewPeriodicJob(river.PeriodicInterval(2*time.Second), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.SignalProcessingArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		river.NewPeriodicJob(river.PeriodicInterval(10*time.Second), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.EventStandsArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		// Event mail notices: one pass at a time, no retries (state lives in
		// the database; the next minute re-derives what is due).
		// Agent upkeep: certificates that end soon, retired access keys. Hourly, one pass at a time.
		river.NewPeriodicJob(river.PeriodicInterval(time.Hour), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.AgentMaintenanceArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		river.NewPeriodicJob(river.PeriodicInterval(time.Minute), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.EventMailArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		// Data retention (Privacy Policy): batched purges every 6 hours, the
		// inactive-account warning/deletion pass daily. One pass at a time;
		// a failed pass is not retried, the next tick re-derives the work.
		river.NewPeriodicJob(river.PeriodicInterval(6*time.Hour), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.DataRetentionArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.AccountInactivityArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		// Error journal purge: groups, samples and 404 counters past the retention, once a day, one pass at a time.
		river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.ErrorJournalPurgeArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		// Event analytics rollups (5-minute buckets, VPN sessions): one pass a
		// minute, one at a time; the next tick re-derives what is due.
		river.NewPeriodicJob(river.PeriodicInterval(time.Minute), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.EventAnalyticsArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		// Fair play address scan: the footprints of the running events and the findings, every 5 minutes, one pass at a time.
		// Findings are only recorded; nobody is notified.
		river.NewPeriodicJob(river.PeriodicInterval(5*time.Minute), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.FairplayScanArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		// Resource calendar readiness check: alarms, completing the teams that had no agent, expired test lab
		// holds. One pass a minute, one at a time; the next tick re-derives everything.
		river.NewPeriodicJob(river.PeriodicInterval(time.Minute), func() (river.JobArgs, *river.InsertOpts) {
			return jobsModel.ResourceCalendarArgs{}, standPassInsertOpts()
		}, &river.PeriodicJobOpts{RunOnStart: true}),
	}
	if wr.laboratoriesEnabled {
		jobs = append(jobs,
			river.NewPeriodicJob(river.PeriodicInterval(wr.labLifecycleInterval), func() (river.JobArgs, *river.InsertOpts) { return jobsModel.LabLifecycleArgs{}, standPassInsertOpts() }, &river.PeriodicJobOpts{RunOnStart: true}),
			// Cluster reservations: every agent holds exactly the parts of the calendar. Changes are pushed at once;
			// this pass (every 5 minutes, one at a time) retries what failed and deletes orphans.
			river.NewPeriodicJob(river.PeriodicInterval(ClusterReservationsInterval), func() (river.JobArgs, *river.InsertOpts) {
				return jobsModel.ClusterReservationsArgs{}, standPassInsertOpts()
			}, &river.PeriodicJobOpts{RunOnStart: true}),
			// Test labs end at their lease through a scheduled TestDeployExpiryArgs job; this sweep is the safety
			// net (a lost job, a restart before the insert) and retries the labs whose agent deletion failed.
			river.NewPeriodicJob(river.PeriodicInterval(labTeardownInterval), func() (river.JobArgs, *river.InsertOpts) { return jobsModel.TestDeployGCArgs{}, standPassInsertOpts() }, &river.PeriodicJobOpts{RunOnStart: true}),
			river.NewPeriodicJob(river.PeriodicInterval(labTeardownInterval), func() (river.JobArgs, *river.InsertOpts) { return jobsModel.LabCleanupArgs{}, standPassInsertOpts() }, &river.PeriodicJobOpts{RunOnStart: true}),
			river.NewPeriodicJob(river.PeriodicInterval(2*time.Second), func() (river.JobArgs, *river.InsertOpts) { return jobsModel.LabAccessSyncArgs{}, standPassInsertOpts() }, &river.PeriodicJobOpts{RunOnStart: true}),
			// Orphan lab groups (a deleted event or team, an expired test lab): one pass at a time, never retried.
			river.NewPeriodicJob(river.PeriodicInterval(wr.labSweepInterval), func() (river.JobArgs, *river.InsertOpts) {
				return jobsModel.LabGroupSweepArgs{}, standPassInsertOpts()
			}, &river.PeriodicJobOpts{RunOnStart: false}),
		)
	}
	return jobs
}

// standPassInsertOpts keeps at most one pass queued or running, so a long
// pass is never overlapped by the next tick, and a failed pass is not retried
// (the next tick re-derives everything anyway). Shared by the stand, Event
// mail and data retention passes (unique by args, i.e. per job kind).
func standPassInsertOpts() *river.InsertOpts {
	opts := jobsModel.PassInsertOpts()
	return &opts
}
