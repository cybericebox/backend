package useCase

import (
	"context"
	assistantModel "github.com/cybericebox/backend/internal/model/assistant"
	"time"

	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/advisory"
	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/config"
	"github.com/cybericebox/backend/internal/delivery/repository"
	"github.com/cybericebox/backend/internal/delivery/repository/accessGrantRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/assistantRunRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/assistantSaveRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/assistantStatsRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/assistantSubjectRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/autoRecreateRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/brainConnectionRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/dashboardRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/emailTemplateRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/errorJournalRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventActivityRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventAnalyticsRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventConfigRepo"
	eventFormRepo "github.com/cybericebox/backend/internal/delivery/repository/eventFormRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventLabAllocationRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventLabObservationRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventManagerRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/exerciseRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/imageRegistryRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/infrastructureAgentRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/instanceValueRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/jobQueueRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/labActivityRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/labCheckRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/labPlacementRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/labTrafficRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/participantRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/platformAnalyticsRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/platformStandRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	"github.com/cybericebox/backend/internal/delivery/repository/resourceCalendarRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/retentionRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/revealDeclineRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/secondFactorRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/signalOutboxRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/testDeployRepo"
	repositoryTools "github.com/cybericebox/backend/internal/delivery/repository/tools"
	"github.com/cybericebox/backend/internal/delivery/repository/userRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/waitDetailRepo"
	exerciseModel "github.com/cybericebox/backend/internal/model/exercise"
	infraModel "github.com/cybericebox/backend/internal/model/infrastructure"
	jobsModel "github.com/cybericebox/backend/internal/model/jobs"
	mailModel "github.com/cybericebox/backend/internal/model/mail"
	participantModel "github.com/cybericebox/backend/internal/model/participant"
	resourcesModel "github.com/cybericebox/backend/internal/model/resources"
	retentionModel "github.com/cybericebox/backend/internal/model/retention"
	signalModel "github.com/cybericebox/backend/internal/model/signal"
	"github.com/cybericebox/backend/internal/session"
	accessGroupUseCase "github.com/cybericebox/backend/internal/useCase/accessGroup"
	adminAuditUseCase "github.com/cybericebox/backend/internal/useCase/adminAudit"
	adminDashboardUseCase "github.com/cybericebox/backend/internal/useCase/adminDashboard"
	assistantUseCase "github.com/cybericebox/backend/internal/useCase/assistant"
	authUseCase "github.com/cybericebox/backend/internal/useCase/auth"
	clientAddressUseCase "github.com/cybericebox/backend/internal/useCase/clientAddress"
	errorJournalUseCase "github.com/cybericebox/backend/internal/useCase/errorJournal"
	eventUseCase "github.com/cybericebox/backend/internal/useCase/event"
	eventAnalyticsUseCase "github.com/cybericebox/backend/internal/useCase/eventAnalytics"
	exerciseUseCase "github.com/cybericebox/backend/internal/useCase/exercise"
	fairplayUseCase "github.com/cybericebox/backend/internal/useCase/fairplay"
	imageRegistryUseCase "github.com/cybericebox/backend/internal/useCase/imageRegistry"
	infrastructureUseCase "github.com/cybericebox/backend/internal/useCase/infrastructure"
	labActivityUseCase "github.com/cybericebox/backend/internal/useCase/labActivity"
	mailUseCase "github.com/cybericebox/backend/internal/useCase/mail"
	mediaUseCase "github.com/cybericebox/backend/internal/useCase/media"
	bannerUseCase "github.com/cybericebox/backend/internal/useCase/notification/banner"
	broadcastUseCase "github.com/cybericebox/backend/internal/useCase/notification/broadcast"
	"github.com/cybericebox/backend/internal/useCase/notification/channels/email"
	"github.com/cybericebox/backend/internal/useCase/notification/channels/inapp"
	"github.com/cybericebox/backend/internal/useCase/notification/dispatcher"
	"github.com/cybericebox/backend/internal/useCase/notification/inbox"
	pulseUseCase "github.com/cybericebox/backend/internal/useCase/notification/pulse"
	"github.com/cybericebox/backend/internal/useCase/notification/settings"
	statsUseCase "github.com/cybericebox/backend/internal/useCase/notification/stats"
	platformAnalyticsUseCase "github.com/cybericebox/backend/internal/useCase/platformAnalytics"
	"github.com/cybericebox/backend/internal/useCase/platformSettings"
	calendarUseCase "github.com/cybericebox/backend/internal/useCase/resourceCalendar"
	retentionUseCase "github.com/cybericebox/backend/internal/useCase/retention"
	signalUseCase "github.com/cybericebox/backend/internal/useCase/signal"
	vpnUseCase "github.com/cybericebox/backend/internal/useCase/vpn"
	"github.com/cybericebox/backend/pkg/oauth"
	"github.com/cybericebox/backend/pkg/password"
	"github.com/cybericebox/backend/pkg/secret"
	"github.com/cybericebox/backend/pkg/storage"
	"github.com/cybericebox/backend/pkg/token"
	"github.com/cybericebox/backend/pkg/worker"
)

type (
	UseCase struct {
		*authUseCase.AuthUseCase
		*adminAuditUseCase.UseCase
		*platformSettingsUseCase.PlatformSettingsUseCase
		*dispatcherUseCase.NotificationDispatcher
		*inboxUseCase.NotificationInboxUseCase
		*settingsUseCase.NotificationSettingsUseCase
		*emailUseCase.NotificationEmailTemplateUseCase
		*emailUseCase.NotificationEmailPresetUseCase
		*inAppUseCase.NotificationInAppTemplateUseCase
		*statsUseCase.NotificationStatsUseCase
		*mediaUseCase.MediaUseCase
		*exerciseUseCase.ExerciseUseCase
		*eventUseCase.EventUseCase
		*infrastructureUseCase.InfrastructureUseCase
		*infrastructureUseCase.TestLabsUseCase
		*infrastructureUseCase.AgentsUseCase
		*signalUseCase.Processor
		*mailUseCase.MailUseCase
		*retentionUseCase.RetentionUseCase
		*eventAnalyticsUseCase.EventAnalyticsUseCase
		*platformAnalyticsUseCase.PlatformAnalyticsUseCase
		*broadcastUseCase.NotificationBroadcastUseCase
		*bannerUseCase.SiteBannerUseCase
		*pulseUseCase.PulseUseCase
		*errorJournalUseCase.Journal
		*calendarUseCase.ResourceCalendarUseCase
		*adminDashboardUseCase.Dashboard
		*imageRegistryUseCase.ImageRegistryUseCase
		// InboxRequests raises the staff inbox requests that come from the monitoring (the CPU throttling alert).
		InboxRequests *inboxUseCase.RequestRouter
		// Assistant is the authoring assistant: the connection to cyber-brain and the chat pass-through.
		Assistant *assistantUseCase.UseCase
		// LabActivity pulls the laboratory's activity reports for the statistics sent to cyber-brain.
		LabActivity *labActivityUseCase.UseCase
		// ClientAddress gives the platform admin the client addresses kept for one person.
		*clientAddressUseCase.Reader
		// AccessGroup: the access groups of the platform admin (groups, members, the grants of a group).
		*accessGroupUseCase.Groups
		// Fairplay: the address scan (a periodic job) and the readers of its findings.
		*fairplayUseCase.Scanner
		*fairplayUseCase.Findings
	}
	Dependencies struct {
		Repo            *repository.Repository
		EnqueuerFactory worker.IEnqueuerFactory
		// SMTPEnv is the bootstrap SMTP_* transport (used while the database
		// holds no platform mail settings).
		SMTPEnv    config.SMTPConfig
		OAuth      *oauth.Client
		Storage    *storage.Client
		Token      *token.Client
		Password   *password.Client
		AuthConfig config.AuthConfig
		// Sessions is the cookie codec, the revoked-session set and the last_seen batching of this replica.
		Sessions           *session.Runtime
		MediaConfig        config.MediaConfig
		LabLifecycleConfig config.LabLifecycleConfig
		ExerciseConfig     config.ExerciseConfig
		// ResourcesPolicy is the platform's device resources settings (presets, frame, ceiling); zero: the
		// owner's defaults.
		ResourcesPolicy resourcesModel.Policy
		// SMTPAllowedPorts are the ports an organizer may use for an event SMTP server.
		SMTPAllowedPorts []int
		// RetentionPolicy is the Privacy Policy's retention periods: the defaults the platform settings override.
		RetentionPolicy retentionModel.Policy
		// One cipher per secret family (separate keys); each nil when its key is unset.
		ExerciseCipher *secret.Cipher // exercise secret env vars
		VPNCipher      *secret.Cipher // VPN client configs
		PlatformCipher *secret.Cipher // platform settings secrets (SMTP, image registry tokens)
		FilesCipher    *secret.Cipher // wraps the per-file keys of the files bucket
		// LabAgent is the infrastructure port, the agent fleet; nil in tests without infrastructure.
		LabAgent infrastructureUseCase.Agent
		// AgentFleet applies the admin-configured agents to the live fleet and probes them; nil without one.
		AgentFleet infrastructureUseCase.AgentFleet
		// AgentRemote enrolls agents and keeps their certificates and access keys; nil without one.
		AgentRemote infrastructureUseCase.AgentRemote
		// LabSessions signs the tokens of the laboratory L7 proxy; nil when unconfigured.
		LabSessions eventUseCase.LabSessionIssuer
		// Calendar tunes the resource calendar (event reservation buffer, tail gap, lead margin).
		Calendar calendarUseCase.Config
		// ErrorJournal tunes the platform error journal; Telegram is its bot (nil or disabled: no Telegram messages).
		ErrorJournal errorJournalUseCase.Config
		Telegram     errorJournalUseCase.Telegram
		// Brain is the connection to cyber-brain (BRAIN_*); an empty endpoint switches the assistant off. It uses
		// PlatformCipher to seal its client key.
		Brain config.BrainConfig
		// Authorizer is the key check of the access model (the evaluator); nil: one over the grants of Repo.
		Authorizer authz.Authorizer
	}
)

// Both embedded infrastructure and exercise use cases expose this capability.
// Resolve the promoted-method ambiguity for the controller's exercise port.
func (u *UseCase) InfrastructureAvailable() bool {
	return u.ExerciseUseCase.InfrastructureAvailable()
}

// ArchiveLimits resolves the promoted-method ambiguity: both embedded platform settings and exercise use cases have
// it, and the controller's exercise port takes the exercise one (the limits in force, the defaults when the settings
// cannot be read).
func (u *UseCase) ArchiveLimits(ctx context.Context) exerciseModel.ArchiveLimits {
	return u.ExerciseUseCase.ArchiveLimits(ctx)
}

// buildNotificationHandlers assembles the channel handlers the dispatcher routes
// to. Both are always wired: the mail use case resolves the SMTP transport per
// message (database settings, else SMTP_*), and a message with no transport is
// journaled as an error. repo (the aggregate data port) satisfies each
// handler's narrow read port structurally; media serves the uploaded images the
// email handler embeds as inline parts.
func buildNotificationHandlers(
	repo *repository.Repository,
	mail *mailUseCase.MailUseCase,
	media *mediaUseCase.MediaUseCase,
	brands emailUseCase.EventBrandResolver,
) []dispatcherUseCase.Handler {
	return []dispatcherUseCase.Handler{
		inAppUseCase.NewHandler(repo),
		emailUseCase.NewHandler(repo, mail, media, brands),
	}
}

// broadcastEnqueue adapts the River enqueuer to the broadcast sender's port.
func broadcastEnqueue(enq worker.IEnqueuer) func(ctx context.Context, args jobsModel.BroadcastSendArgs) error {
	return func(ctx context.Context, args jobsModel.BroadcastSendArgs) error { return enq.Enqueue(ctx, args) }
}

// blobPushQueue adapts the River enqueuer to the image upload's blob push port: one push per digest while queued
// or running.
func blobPushQueue(enq worker.IEnqueuer) imageRegistryUseCase.BlobPushQueue {
	return func(ctx context.Context, args jobsModel.ImageBlobPushArgs) error {
		return enq.EnqueueUniqueAt(ctx, args, time.Now())
	}
}

// importQueue adapts the River enqueuer to the background archive import: one run per job while queued or running.
func importQueue(enq worker.IEnqueuer) exerciseUseCase.ImportJobQueue {
	return func(ctx context.Context, args jobsModel.ExerciseImportArgs) error {
		return enq.EnqueueUniqueAt(ctx, args, time.Now())
	}
}

// exportQueue adapts the River enqueuer to the background export "with images": one run per job while queued or running.
func exportQueue(enq worker.IEnqueuer) exerciseUseCase.ExportJobQueue {
	return func(ctx context.Context, args jobsModel.ExerciseExportArgs) error {
		return enq.EnqueueUniqueAt(ctx, args, time.Now())
	}
}

// imageExporter adapts the image registry use case to the export's port.
type imageExporter struct {
	uc *imageRegistryUseCase.ImageRegistryUseCase
}

func (e imageExporter) ExportedImage(ctx context.Context, reference string) (exerciseUseCase.ExportedImage, error) {
	image, err := e.uc.ResolveImageExport(ctx, reference)
	if err != nil {
		return nil, err
	}
	return image, nil
}

// testDeployExpiry adapts the River enqueuer to the exercise use case's test lab expiry port.
type testDeployExpiry struct{ enq worker.IEnqueuer }

func (t testDeployExpiry) ScheduleTestDeployExpiry(ctx context.Context, ownerID, deployID uuid.UUID, at time.Time) error {
	return t.enq.EnqueueAt(ctx, jobsModel.TestDeployExpiryArgs{DeployID: deployID, OwnerID: ownerID}, at)
}

// ScheduleTestDeployRemovalCheck queues the next follow-up check of a lab being removed; one waits per deploy.
func (t testDeployExpiry) ScheduleTestDeployRemovalCheck(ctx context.Context, ownerID, deployID uuid.UUID, attempt int, at time.Time) error {
	return t.enq.EnqueueUniqueAt(ctx, jobsModel.TestDeployRemovalCheckArgs{DeployID: deployID, OwnerID: ownerID, Attempt: attempt}, at)
}

func NewUseCase(deps Dependencies) *UseCase {
	authorizer := deps.Authorizer
	if authorizer == nil {
		authorizer = authz.NewEvaluator(authz.NewCachedStore(accessGrantRepo.New(deps.Repo), 0), nil)
	}
	// Which node profiles an agent can run now: the fleet knows, a test double without it reports none.
	profiles, _ := deps.LabAgent.(platformSettingsUseCase.IProfileAvailability)
	// The platform settings come first: the retention periods, the archive limits and the test run leases saved in
	// them are read live by the use cases below (the env values are their defaults).
	platformSettingsUC := platformSettingsUseCase.NewPlatformSettingsUseCase(
		platformSettingsUseCase.Dependencies{
			Repo:              deps.Repo,
			RetentionDefaults: deps.RetentionPolicy,
			TestRunDefaults:   exerciseModel.TestRunLeases{Lease: deps.ExerciseConfig.TestDeployTTL, Max: deps.ExerciseConfig.TestDeployTTLMax},
			MaxUploadBytes:    deps.MediaConfig.MaxUploadBytes,
			Profiles:          profiles,
		},
	)

	// mediaUC is built first: the email handler streams uploaded images from it
	// (inline CID parts), and the aggregate exposes it for the periodic GC job.
	mediaUC := mediaUseCase.NewMediaUseCase(
		mediaUseCase.Dependencies{
			Repo:        deps.Repo,
			Storage:     deps.Storage,
			FilesSealer: deps.FilesCipher,
			Config:      deps.MediaConfig,
		},
	)

	vpnUC := vpnUseCase.NewVPNUseCase(
		vpnUseCase.Dependencies{Repo: deps.Repo, Cipher: deps.VPNCipher},
	)

	// The same issuer signs the test-deploy tokens; nil when no proxy key is set.
	testSessions, _ := deps.LabSessions.(exerciseUseCase.ITestSessions)
	exerciseUC := exerciseUseCase.NewExerciseUseCase(
		exerciseUseCase.Dependencies{
			Repo:   deps.Repo,
			Cipher: deps.ExerciseCipher,
			Media:  mediaUC,
			// deps.LabAgent is a nil interface when infrastructure is absent, so
			// the exercise use case reports the test deploy as unavailable.
			Infra:      deps.LabAgent,
			VPNStore:   vpnUC,
			FlagConfig: deps.ExerciseConfig,
			Sessions:   testSessions,
			DeployUoW:  postgres.NewUnitOfWorker[testDeployRepo.Queries](deps.Repo.UoWFactory()),
			CatalogUoW: postgres.NewUnitOfWorker[exerciseUseCase.CatalogRepository](deps.Repo.UoWFactory()),
			Resources:  deps.ResourcesPolicy,
			Elevations: exerciseRepo.New(deps.Repo),
			// The per-task file store follows the media GC: a file past this window with no reference is gone soon.
			FileGCGrace: deps.MediaConfig.GCGrace,
			Settings:    platformSettingsUC,
		},
	)
	exerciseUC.SetVPNConfigAudit(eventActivityRepo.New(deps.Repo))
	// A task archive upload may be as large as the archive limit in force plus one image archive.
	mediaUC.SetArchiveUploadLimit(func(ctx context.Context) int64 { return exerciseUC.ArchiveLimits(ctx).WithImagesBytes() })

	infraUC := infrastructureUseCase.NewInfrastructureUseCase(
		infrastructureUseCase.Dependencies{Agent: deps.LabAgent, Agents: infrastructureAgentRepo.New(deps.Repo), Observations: eventLabObservationRepo.New(deps.Repo), Stands: platformStandRepo.New(deps.Repo)},
	)

	testLabsUC := infrastructureUseCase.NewTestLabsUseCase(
		infrastructureUseCase.TestLabsDependencies{Source: platformStandRepo.New(deps.Repo), Agent: deps.LabAgent, Destroyer: exerciseUC},
	)

	// Setup links of the sign-up, Google and invitation flows share one store: a new link for an
	// account replaces its old one, finishing the setup spends it.
	setupTokens := authUseCase.NewSetupTokenStore(deps.Repo, deps.Token)

	eventUC := eventUseCase.NewEventUseCase(
		eventUseCase.Dependencies{
			AutoRecreate:             autoRecreateRepo.New(deps.Repo.Pool()),
			WaitDetails:              waitDetailRepo.New(deps.Repo.Pool()),
			StandVariables:           instanceValueRepo.New(deps.Repo.Pool()),
			LabChecks:                labCheckRepo.New(deps.Repo.Pool()),
			RevealDecline:            revealDeclineRepo.New(deps.Repo),
			LabLifecycleBatch:        deps.LabLifecycleConfig.Batch,
			LabLifecycleRetryMin:     deps.LabLifecycleConfig.RetryMin,
			LabLifecycleWorkers:      deps.LabLifecycleConfig.Workers,
			LabLifecycleRetryMax:     deps.LabLifecycleConfig.RetryMax,
			Repo:                     deps.Repo,
			UoW:                      postgres.NewUnitOfWorker[eventUseCase.IRepository](deps.Repo.UoWFactory()),
			Infra:                    deps.LabAgent,
			InfrastructureCapability: infraUC,
			Topologies:               exerciseUC,
			PreviewLabs:              exerciseUC,
			VPN:                      vpnUC,
			SignalPublishers:         eventUseCase.NewOutboxSignalPublisherFactory(time.Now),
			FlagRandomBytes:          deps.ExerciseConfig.FlagRandomBytes,
			StandDeployBudget:        deps.ExerciseConfig.StandDeployBudget,
			StandPrewarmLead:         deps.ExerciseConfig.StandPrewarmLead,
			StandPrewarmWait:         deps.ExerciseConfig.StandPrewarmWait,
			LabSweepGrace:            deps.ExerciseConfig.LabSweepGrace,
			Media:                    mediaUC,
			BrandMedia:               mediaUC,
			PublicAPIBaseURL:         deps.AuthConfig.Hosts.APIURL(""),
			EventDomain:              deps.AuthConfig.Hosts.EventDomain,
			IDHost:                   deps.AuthConfig.Hosts.ID,
			SetupTokens:              setupTokens,
			LabSessions:              deps.LabSessions,
			Resources:                deps.ResourcesPolicy,
			Elevations:               exerciseRepo.New(deps.Repo),
		},
	)

	// The resource calendar: reservations of lab resources over time, placed over the agents by packing. It plans
	// from the event's resource plan, reads the agents' recorded capacity and tells the platform admins through the
	// inbox; the event use case asks it before a new task of a running event, the exercise use case before a test
	// laboratory, and an agent's deletion lists the reservations it would leave not covered.
	calendarUC := calendarUseCase.New(calendarUseCase.Dependencies{
		Store: resourceCalendarRepo.New(deps.Repo), Tx: calendarTx{uow: postgres.NewUnitOfWorker[resourceCalendarRepo.Queries](deps.Repo.UoWFactory())},
		Agents: infrastructureAgentRepo.New(deps.Repo), Events: eventRepo.New(deps.Repo), Configs: eventConfigRepo.New(deps.Repo),
		Planner: calendarNeeds{events: eventUC}, Usage: calendarUsage{observations: eventLabObservationRepo.New(deps.Repo), allocations: eventLabAllocationRepo.New(deps.Repo), events: eventUC},
		Config: deps.Calendar, Frame: deps.ResourcesPolicy.Frame, Policy: deps.ResourcesPolicy, Overhead: groupOverhead(deps.LabAgent),
	})
	eventUC.SetResourceGate(calendarUC)
	eventUC.SetAllocationAccounting(true)
	eventUC.SetLifecycleControls(true)
	eventUC.SetNoticeCanceller(jobQueueRepo.New(deps.Repo.Limited()).CancelEventNotifications)
	exerciseUC.SetTestLabGate(calendarUC)
	// A room check naming no lease answers for the lease in force (the platform settings), like the admission.
	calendarUC.SetTestLabLease(exerciseUC.TestLabLease)
	// The calendar's reservations are split per agent and sent to the agents' reservation API.
	if port, ok := deps.LabAgent.(interface {
		infraModel.ReservationPort
		ReservationNotice(agentID uuid.UUID) time.Duration
	}); ok {
		calendarUC.SetClusterReservations(port, port.ReservationNotice)
	}
	// Several replicas may push to one agent: the push also holds a database lock of that agent.
	calendarUC.SetAgentLocker(func(ctx context.Context, agent uuid.UUID) (func(), error) {
		key := advisory.Key("cluster-sync", agent.String())
		held, err := advisory.Lock(ctx, deps.Repo.Pool(), key)
		if err != nil {
			return nil, err
		}
		return held.Release, nil
	})
	// Placement follows the parts: a new group goes to the agent of its reservation's unit and every group and lab
	// carries its part id.
	if fleet, ok := deps.LabAgent.(interface{ SetPartResolver(infraModel.PartResolver) }); ok {
		fleet.SetPartResolver(calendarUC)
	}
	// The ending notice and the end of a part act on the test labs and the event stands.
	calendarUC.SetPartListener(partListener{exercises: exerciseUC, events: eventUC})
	// The lab jobs exist only with an infrastructure agent (see jobsRegistry); without one nothing is scheduled.
	if deps.LabAgent != nil {
		labJobs := deps.EnqueuerFactory.NewEnqueuer()
		exerciseUC.SetTestDeployExpiry(testDeployExpiry{enq: labJobs})
		exerciseUC.SetTestDeployRemovalCheck(testDeployExpiry{enq: labJobs})
		eventUC.SetLabLifecycleWake(func(ctx context.Context) error { return labJobs.Enqueue(ctx, jobsModel.LabLifecycleArgs{}) })
		eventUC.SetLabCleanupWake(func(ctx context.Context) error { return labJobs.Enqueue(ctx, jobsModel.LabCleanupArgs{}) })
	}

	var agentSealer infrastructureUseCase.AgentSealer
	// The registry settings work without a cipher (saving tokens is refused); a nil *Cipher must not become a
	// non-nil interface.
	var registrySealer secret.Sealer
	if deps.PlatformCipher != nil {
		agentSealer = deps.PlatformCipher
		registrySealer = deps.PlatformCipher
	}
	imageRegistryUC := imageRegistryUseCase.New(imageRegistryUseCase.Dependencies{
		Repo: deps.Repo, Cipher: registrySealer, Media: mediaUC, QueueBlobPush: blobPushQueue(deps.EnqueuerFactory.NewEnqueuer()),
		Configs:         imageRegistryRepo.NewImageConfigs(deps.Repo.Pool()),
		ExternalConfigs: imageRegistryRepo.NewExternalImageConfigs(deps.Repo.Pool()),
	})
	// Every lab deploy and prewarm checks its images first and sends exactly that lab's pull credentials.
	exerciseUC.SetImageAccess(imageRegistryUC)
	// A bootstrap file of the archive is read from the file store when a lab is built.
	exerciseUC.SetFileReader(mediaUC)
	// The results of the laboratory checks, shown to the author of a test and asked for on demand.
	exerciseUC.SetLabChecks(labCheckRepo.New(deps.Repo.Pool()))
	// Task archives naming device image files import in the background: images pushed through the registry use
	// case, the archive read where it lies, the password sealed with the platform cipher.
	exerciseUC.SetArchiveImport(exerciseUseCase.ArchiveImportDependencies{
		Images: imageRegistryUC, Sources: mediaUC, Queue: importQueue(deps.EnqueuerFactory.NewEnqueuer()), Sealer: registrySealer,
	})
	// Exports "with images" run in the background too: images read from the registry, the zip stored as a media file.
	exerciseUC.SetArchiveExport(exerciseUseCase.ArchiveExportDependencies{
		Images: imageExporter{uc: imageRegistryUC}, Files: mediaUC, Queue: exportQueue(deps.EnqueuerFactory.NewEnqueuer()), Sealer: registrySealer,
	})
	eventUC.SetImageAccess(imageRegistryUC)
	agentsUC := infrastructureUseCase.NewAgentsUseCase(infrastructureUseCase.AgentsDependencies{
		Store: infrastructureAgentRepo.New(deps.Repo), Placements: labPlacementRepo.New(deps.Repo),
		Sealer: agentSealer, Fleet: deps.AgentFleet, Remote: deps.AgentRemote, Frame: deps.ResourcesPolicy.Frame,
		Impacts: calendarUC,
	})

	mailUC := mailUseCase.NewMailUseCase(mailUseCase.Dependencies{
		Repo: deps.Repo, Cipher: deps.PlatformCipher, Env: deps.SMTPEnv, SMTPPolicy: mailModel.SMTPPolicy{AllowedPorts: deps.SMTPAllowedPorts},
		SiteURL: deps.AuthConfig.SiteURL(), PrivacyURL: deps.AuthConfig.PrivacyURL, SupportEmail: deps.AuthConfig.SupportEmail,
	})
	handlers := buildNotificationHandlers(deps.Repo, mailUC, mediaUC, eventUC)
	notificationDispatcher := dispatcherUseCase.NewNotificationDispatcher(
		dispatcherUseCase.Dependencies{
			UnitOfWorker: postgres.NewUnitOfWorker[dispatcherUseCase.Repository](deps.Repo.UoWFactory()),
			Repo:         deps.Repo,
			Enqueuer:     deps.EnqueuerFactory.NewEnqueuer(),
			Handlers:     handlers,
			Cipher:       deps.PlatformCipher,
		},
	)
	eventUC.SetInvitationNotifier(notificationDispatcher)
	// Inbox requests that reach every person who may act on them (Event
	// managers, platform admins) and close for all of them on decision.
	inboxRequests := inboxUseCase.NewRequestRouter(deps.Repo, notificationDispatcher)
	inboxRequests.SetAdminURL(deps.AuthConfig.Hosts.AdminURL("/"))
	eventUC.SetStandInbox(inboxRequests)
	// A task set shown at the reveal timeout without every team tells the organizers which teams still wait.
	eventUC.SetRevealTimeoutInbox(inboxRequests)
	exerciseUC.SetProposalInbox(inboxRequests)
	exerciseUC.SetElevationInbox(inboxRequests)
	exerciseUC.SetImportInbox(inboxRequests)
	calendarUC.SetNotifier(inboxRequests)
	// An author hears about the ending and the end of a test laboratory's reservation.
	exerciseUC.SetTestLabNotifier(inboxRequests)
	// The periodic registry credential check tells the people who can fix a credential when it breaks or recovers.
	imageRegistryUC.SetCheckNotifier(inboxRequests)
	// A group of labs a cluster withdrew again and again (no node in time) is a request to the platform admins.
	agentsUC.SetWithdrawalNotifier(inboxRequests)
	eventUC.SetEmailFooters(mailUC)
	emailTemplateUC := emailUseCase.NewNotificationEmailTemplateUseCase(deps.Repo, mediaUC)
	emailTemplateUC.SetFooterSource(mailUC)

	// The registries are intentionally code-owned. Payload registrations and
	// concrete hooks are added alongside their emitting domains; no signal is
	// published until that registration exists.
	signalHooks := signalModel.NewHookRegistry()
	signalHooks.RegisterWildcard(eventUseCase.NewFormDeliveryHook(
		eventUseCase.NewFormDeliveryRepositoryStore(eventFormRepo.New(deps.Repo), time.Now),
		signalModel.DefaultRegistry,
	))
	for _, typ := range inboxRequests.Signals() {
		signalHooks.RegisterExact(typ, inboxRequests)
	}
	signalUseCase.SetEventSiteDomain(deps.AuthConfig.Hosts.EventDomain)
	signalHooks.RegisterWildcard(signalUseCase.NewNotificationPlanner(deps.Repo, signalModel.DefaultRegistry, notificationDispatcher))
	signalProcessor := signalUseCase.NewProcessor(
		signalOutboxRepo.NewExecutionStore(deps.Repo),
		signalModel.DefaultRegistry,
		signalHooks,
		time.Now,
	)

	authUC := authUseCase.NewAuthUseCase(
		authUseCase.Dependencies{
			Repo:     deps.Repo,
			Token:    deps.Token,
			Password: deps.Password,
			Notifier: notificationDispatcher,
			OAuth:    deps.OAuth,
			Storage:  deps.Storage,
			Avatar:   mediaUC,
			Config:   deps.AuthConfig,
			Sessions: deps.Sessions,

			SetupTokens: setupTokens,
			// The sign-in attempt log never delays a sign-in.
			AttemptLog: func(write func()) { go write() },
		},
	)
	authUC.SetDeliveryQueue(deps.EnqueuerFactory.NewEnqueuer(), deps.PlatformCipher, postgres.NewUnitOfWorker[authUseCase.IRepository](deps.Repo.UoWFactory()))
	authUC.SetInboxRequests(inboxRequests)
	authUC.SetDraftKeyCipher(deps.PlatformCipher)
	authUC.SetSecondFactorCipher(deps.PlatformCipher)
	authUC.SetFactorJournal(secondFactorRepo.New(deps.Repo))
	authUC.SetFactorUnitOfWork(postgres.NewUnitOfWorker[authUseCase.IRepository](deps.Repo.UoWFactory()))

	// Inactive accounts leave through the same cascade as a deletion request.
	retentionUC := retentionUseCase.New(retentionUseCase.Dependencies{
		Store:     retentionRepo.New(deps.Repo),
		Notifier:  notificationDispatcher,
		Accounts:  authUC,
		Policies:  platformSettingsUC,
		SignInURL: deps.AuthConfig.Hosts.IDURL("/sign-in/"),
	})

	journalUC := errorJournalUseCase.New(errorJournalUseCase.Dependencies{
		Repo: errorJournalRepo.New(
			deps.Repo.Queries,
			deps.Repo.Limited(),
			deps.EnqueuerFactory.NewEnqueuer(),
		),
		Telegram: deps.Telegram,
		Mailer:   mailUC,
		Agents:   errorJournalUseCase.CertificatesOf(infrastructureAgentRepo.New(deps.Repo)),
		Config:   deps.ErrorJournal,
	})

	inboxUC := inboxUseCase.NewNotificationInboxUseCase(inboxUseCase.Dependencies{Repo: deps.Repo, Elevations: deps.Repo})
	eventManagers, eventParticipants := eventManagerRepo.New(deps.Repo), participantRepo.New(deps.Repo)
	bannerUC := bannerUseCase.NewSiteBannerUseCase(bannerUseCase.Dependencies{
		Repo: deps.Repo,
		// The audience of participants banners: an approved participant or a manager of the event.
		IsEventMember: func(ctx context.Context, eventID, userID uuid.UUID) (bool, error) {
			if _, err := eventManagers.Get(ctx, eventID, userID); err == nil {
				return true, nil
			} else if !repositoryTools.IsObjectNotFoundError(err) {
				return false, err
			}
			p, err := eventParticipants.Get(ctx, eventID, userID)
			if err != nil {
				if repositoryTools.IsObjectNotFoundError(err) {
					return false, nil
				}
				return false, err
			}
			return p.Status == participantModel.StatusApproved, nil
		},
	})

	adminAuditUC := adminAuditUseCase.New(deps.Repo)
	statsRepo := assistantStatsRepo.New(deps.Repo)
	// The activity reports of the laboratory (contract 2.5): pulled by the leader, read by the statistics and the grader runs.
	// Without infrastructure, or with an agent that lacks the call, nothing is pulled and the figures stay "not reported".
	var activityAgent labActivityUseCase.Agent
	if a, ok := deps.LabAgent.(labActivityUseCase.Agent); ok {
		activityAgent = a
	}
	labActivityUC := labActivityUseCase.New(labActivityUseCase.Dependencies{Agent: activityAgent, Store: labActivityRepo.New(deps.Repo), Modes: statsRepo, ConsoleMaxLifetime: deps.Brain.ConsoleMaxLifetime})
	assistantUC := assistantUseCase.New(assistantUseCase.Dependencies{
		Store: brainConnectionRepo.New(deps.Repo), Cipher: deps.PlatformCipher,
		Config:     assistantUseCase.Config{Endpoint: deps.Brain.Endpoint, GRPCEndpoint: deps.Brain.GRPCEndpoint, EnrollmentToken: deps.Brain.EnrollmentToken, CAFile: deps.Brain.CAFile},
		Stats:      assistantUseCase.MultiSource{assistantUseCase.EventsSource{Store: statsRepo, Exclusion: assistantUseCase.NoExclusion{}, Activity: labActivityUC}},
		StatsAdmin: statsRepo,
		Importer:   exerciseUC, Files: mediaUC, Saves: assistantSaveRepo.New(deps.Repo), Subjects: assistantSubjectRepo.New(deps.Repo), Audit: adminAuditUC.RecordAdminAction,
		// The grader runs: a test lab of the variant, a VPN client of its own, and the checker of the lab's flags.
		Runs: assistantRunRepo.New(deps.Repo).WithUnitOfWork(postgres.NewUnitOfWorker[assistantRunRepo.Queries](deps.Repo.UoWFactory())), Users: userRepo.New(deps.Repo), Labs: exerciseUC, LabActivity: labActivityUC, Tasks: exerciseUC, RunGrace: deps.Brain.RunGrace, RunMaxDuration: deps.Brain.RunMaxDuration,
		OpponentBudget: assistantModel.RunBudget{Actions: deps.Brain.OpponentActions, Tokens: deps.Brain.OpponentTokens, Time: deps.Brain.OpponentSeconds},
	})
	// A test lab's group policy keeps the clients of the active runs, or a run would lose its lab when the author deploys another.
	exerciseUC.SetLabClientSource(assistantUC.LabClients)
	exerciseUC.SetToolsImage(deps.Brain.ToolsImage)
	return &UseCase{
		authUC,
		adminAuditUC,
		platformSettingsUC,
		notificationDispatcher,
		inboxUC,
		settingsUseCase.NewNotificationSettingsUseCase(
			settingsUseCase.Dependencies{Repo: deps.Repo},
		),
		emailTemplateUC,
		emailUseCase.NewNotificationEmailPresetUseCase(deps.Repo, mediaUC),
		inAppUseCase.NewNotificationInAppTemplateUseCase(deps.Repo),
		statsUseCase.NewNotificationStatsUseCase(
			statsUseCase.Dependencies{Repo: deps.Repo, Resender: notificationDispatcher},
		),
		mediaUC,
		exerciseUC,
		eventUC,
		infraUC,
		testLabsUC,
		agentsUC,
		signalProcessor,
		mailUC,
		retentionUC,
		eventAnalyticsUseCase.New(eventAnalyticsUseCase.Dependencies{
			Store:        eventAnalyticsRepo.New(deps.Repo),
			Events:       eventRepo.New(deps.Repo),
			Configs:      eventConfigRepo.New(deps.Repo),
			Memberships:  eventManagerRepo.New(deps.Repo),
			LabTraffic:   labTrafficRepo.New(deps.Repo),
			Reservations: calendarUC,
		}),
		platformAnalyticsUseCase.New(platformAnalyticsUseCase.Dependencies{Store: platformAnalyticsRepo.New(deps.Repo), TestLabResources: testLabsUC.TotalResources}),
		broadcastUseCase.NewNotificationBroadcastUseCase(broadcastUseCase.Dependencies{
			Repo: deps.Repo, Notifier: notificationDispatcher, Enqueue: broadcastEnqueue(deps.EnqueuerFactory.NewEnqueuer()),
			UnitOfWorker: postgres.NewUnitOfWorker[broadcastUseCase.Repository](deps.Repo.UoWFactory()), Enqueuer: deps.EnqueuerFactory.NewEnqueuer(),
			EventDomain: deps.AuthConfig.Hosts.EventDomain,
			Images:      emailUseCase.NewBroadcastImages(mediaUC, emailTemplateRepo.New(deps.Repo), emailTemplateRepo.New(deps.Repo)),
		}),
		bannerUC,
		pulseUseCase.New(pulseUseCase.Dependencies{Banners: bannerUC, Freeze: eventUC, Inbox: inboxUC}),
		journalUC,
		calendarUC,
		adminDashboardUseCase.New(
			dashboardRepo.New(deps.Repo),
			platformAnalyticsRepo.New(deps.Repo),
		),
		imageRegistryUC,
		inboxRequests,
		assistantUC,
		labActivityUC,
		clientAddressUseCase.New(deps.Repo),
		accessGroupUseCase.New(deps.Repo, postgres.NewUnitOfWorker[accessGroupUseCase.Repository](deps.Repo.UoWFactory()), authorizer, nil),
		fairplayUseCase.NewScanner(deps.Repo, nil),
		fairplayUseCase.NewFindings(deps.Repo),
	}
}
