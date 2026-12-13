package app

import (
	"context"
	"github.com/cybericebox/backend/internal/delivery/repository/accessGrantRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/secondFactorRepo"
	"github.com/cybericebox/backend/internal/useCase/keyrotation"
	"github.com/cybericebox/backend/internal/useCase/notification/startupdefaults"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/cybericebox/backend/internal/advisory"
	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/config"
	"github.com/cybericebox/backend/internal/delivery/controller"
	"github.com/cybericebox/backend/internal/delivery/infrastructure/agentfleet"
	"github.com/cybericebox/backend/internal/delivery/infrastructure/labagent"
	"github.com/cybericebox/backend/internal/delivery/repository"
	"github.com/cybericebox/backend/internal/delivery/repository/agentProfileRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventLabObservationRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/infrastructureAgentRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/keyRotationRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/labActivityRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/labCheckRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/labPlacementRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/labTrafficRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	"github.com/cybericebox/backend/internal/delivery/repository/sessionRepo"
	jobsRegistry "github.com/cybericebox/backend/internal/jobs"
	errorjournalJob "github.com/cybericebox/backend/internal/jobs/errorjournal"
	"github.com/cybericebox/backend/internal/leader"
	"github.com/cybericebox/backend/internal/limits"
	challengeAttempt "github.com/cybericebox/backend/internal/model/challengeAttempt"
	errorJournal "github.com/cybericebox/backend/internal/model/errorJournal"
	exerciseModel "github.com/cybericebox/backend/internal/model/exercise"
	infraModel "github.com/cybericebox/backend/internal/model/infrastructure"
	labMonitoringModel "github.com/cybericebox/backend/internal/model/labMonitoring"
	resourcesModel "github.com/cybericebox/backend/internal/model/resources"
	labMonitoring "github.com/cybericebox/backend/internal/monitoring/lab"
	"github.com/cybericebox/backend/internal/session"
	"github.com/cybericebox/backend/internal/useCase"
	calendarUseCase "github.com/cybericebox/backend/internal/useCase/resourceCalendar"
	"github.com/cybericebox/backend/internal/useCase/secretkeys"
	"github.com/cybericebox/backend/pkg/labaccess"
	"github.com/cybericebox/backend/pkg/secret"
	"github.com/cybericebox/backend/pkg/telegram"
	"github.com/cybericebox/backend/pkg/worker"
	labpb "github.com/cybericebox/laboratory/pkg/agent/protobuf"
	"github.com/gofrs/uuid"
)

func Run(cfg *config.Config) {
	ctx := context.Background()
	runtimeCtx, stopRuntime := context.WithCancel(context.Background())
	defer stopRuntime()

	// ── repository ──
	repo := repository.NewRepository(
		repository.Dependencies{PostgresConfig: &cfg.Infrastructure.Postgres},
	)
	defer repo.Close()
	// The busy state of the connection pools: a warning while a pool is nearly full or statements wait for a connection.
	go repo.WatchPools(ctx, postgres.PoolWatchInterval, advisory.HeldCount)

	// Migrations are a deliberate, separate step owned by the repository — not
	// pulled directly from postgres in the bootstrap.
	if err := repo.Migrate(); err != nil {
		log.Fatal().Err(err).Msg("Failed to run migrations")
	}

	// ── clients ──
	cls := setupClients(cfg)

	// A key that was dropped while values sealed with it remain is otherwise silent: see SECRETS_GUARD.
	if err := guardSecrets(ctx, cfg.Keys.SecretsGuard, newSecretKeys(repo, secretkeys.Ciphers{
		Platform: cls.platformCipher, VPN: cls.vpnCipher, Exercise: cls.exerciseCipher, Files: cls.filesCipher,
	})); err != nil {
		log.Fatal().Err(err).Msg("Secrets guard: refusing to start")
	}
	// Stored authenticator secrets cannot be opened without the platform key: every step-up with an app would fail.
	if err := guardTOTPKey(ctx, secondFactorRepo.New(repo), cls.platformCipher); err != nil {
		log.Fatal().Err(err).Msg("Second factor: refusing to start")
	}

	// job worker client
	// Every failed attempt, discard and panic of a job goes to the error journal. River runs on the job pool;
	// a job enqueued inside a use-case transaction still joins that transaction (InsertTx takes the caller's tx).
	wc := worker.NewWorkerClient(repo.JobPool(), worker.Retention{
		Completed: cfg.Tunables.JobCompletedRetention, Failed: cfg.Tunables.JobFailedRetention,
	}).WithErrorHandler(errorjournalJob.ErrorHandler{}).WithDefaultWorkers(cfg.Tunables.JobDefaultWorkers)

	// Flag rate limits are process-wide settings read by the submit paths.
	challengeAttempt.ChallengeRateLimit = challengeAttempt.RateLimit{Attempts: cfg.FlagRateLimit.ChallengeAttempts, Window: cfg.FlagRateLimit.ChallengeWindow}
	challengeAttempt.TeamRateLimit = challengeAttempt.RateLimit{Attempts: cfg.FlagRateLimit.TeamAttempts, Window: cfg.FlagRateLimit.TeamWindow}

	limits.Set(cfg.Limits)

	// The device resources settings were validated with the configuration.
	resourcesPolicy, err := cfg.Resources.Policy()
	if err != nil {
		log.Fatal().Err(err).Msg("Invalid device resources settings")
	}
	// The agents report what a node profile adds to a pod; the policy (shared by value) reads it.
	resourcesPolicy.Overheads = resourcesModel.NewProfileOverheads()

	// ── sessions ──
	// The cookie is the session: it is decrypted with this key and trusted while its session is not in the
	// revocation set every replica polls. The set is loaded before the replica serves.
	sessionCipher, err := secret.New(cfg.Auth.SessionEncryptionKey)
	if err != nil {
		log.Fatal().Err(err).Msg("SESSION_ENCRYPTION_KEY is invalid")
	}
	// The poll runs on the job pool: a flood of requests holding the main pool cannot make it stale.
	sessions := session.NewRuntime(session.RuntimeConfig{
		Sealer:     sessionCipher,
		Source:     sessionRepo.New(postgres.New(repo.JobPool())),
		StaleAfter: cfg.Auth.SessionRevocationStaleAfter,
	})
	if err = sessions.Start(runtimeCtx); err != nil {
		log.Fatal().Err(err).Msg("Failed to load the revoked sessions")
	}

	// The key check of AUTHZ_MODE compare and keys: the grants of the database (a person's own and their groups'),
	// cached per access_version. Always built: GET /auth/access reads it in every mode, and the access groups use it
	// for the delegation rule.
	authorizer := authz.NewEvaluator(authz.NewCachedStore(accessGrantRepo.New(repo.Queries), 0), nil)

	// ── useCases ──
	deps := useCase.Dependencies{
		Repo:               repo,
		Authorizer:         authorizer,
		EnqueuerFactory:    wc,
		SMTPEnv:            cfg.Infrastructure.SMTP,
		OAuth:              cls.oauthClient,
		Storage:            cls.storageClient,
		Token:              cls.tokenClient,
		Password:           cls.passwordClient,
		AuthConfig:         cfg.Auth,
		Sessions:           sessions,
		MediaConfig:        cfg.Media,
		LabLifecycleConfig: cfg.LabLifecycle,
		ExerciseConfig:     cfg.Exercise,
		ResourcesPolicy:    resourcesPolicy,
		Calendar:           calendarConfig(cfg.Calendar, cfg.Exercise),
		SMTPAllowedPorts:   cfg.Tunables.SMTPAllowedPorts,
		RetentionPolicy:    cfg.Retention.Policy(),
		ExerciseCipher:     cls.exerciseCipher,
		VPNCipher:          cls.vpnCipher,
		PlatformCipher:     cls.platformCipher,
		FilesCipher:        cls.filesCipher,
		ErrorJournal:       errorJournalConfig(cfg),
		Telegram:           telegram.New(cfg.Telegram.BotToken),
	}
	withBrainConfig(&deps, cfg)
	applyTunables(cfg.Tunables)
	labIssuer, err := labaccess.New(labaccess.Config{
		SessionTTL: cfg.LabSession.TTL,
	})
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to configure the lab access grant issuer")
	}
	var ucs *useCase.UseCase // set below; the monitors start only after it exists
	// The infrastructure port is the agent fleet: every enrolled agent in the database. It reports
	// itself unavailable while it has no agent, so agents can be added in the admin without a restart.
	fleet := labagent.NewFleet(labPlacementRepo.New(repo.Queries), nil)
	fleet.SetPolicy(resourcesPolicy)
	trafficIngest := labMonitoring.NewTrafficIngest(labTrafficRepo.New(repo.Queries))
	observations := eventLabObservationRepo.New(repo.Queries)
	featureGaps := newFeatureGapReporter()
	agentProfiles := agentProfileRepo.New(repo.Pool())
	profileCells := labagent.NewProfileCells(
		func(agent uuid.UUID, v map[exerciseModel.NodeProfile]labagent.ProfileCapacity) {
			overheads := make(map[exerciseModel.NodeProfile]resourcesModel.Amount, len(v))
			for profile, reported := range v {
				overheads[profile] = reported.Overhead
			}
			resourcesPolicy.Overheads.Set(agent, overheads)
		},
	)
	agentManager := agentfleet.New(agentfleet.Config{
		Profiles:      profileCells,
		ProfileSource: agentProfiles,
		Instance:      cfg.Infrastructure.Agent.InstanceID,
		Registry:      infrastructureAgentRepo.New(repo.Queries),
		Cipher:        cipherOrNil(cls.platformCipher),
		Fleet:         fleet,
		Enroll:        labagent.Enroll,
		EnvAgent:      agentfleet.EnvAgent{Endpoint: cfg.Infrastructure.Agent.Endpoint, ServerName: cfg.Infrastructure.Agent.ServerName},
		Monitor: func(ctx context.Context, member *labagent.Member) error {
			runner := labMonitoring.NewRunner(repo.Pool(), func(ctx context.Context, request *labpb.MonitoringRequest) (labMonitoring.Stream, error) {
				return member.Client.Monitoring(ctx, request)
			}, observations).
				WithSelector(member.Client.MonitoringSelector()).
				WithTraffic(trafficIngest)
			runner = runner.WithCapacitySink(func(ctx context.Context, capacity *labpb.CapacityResponse, observedAt time.Time) error {
				// The recorded capacity is the tenant quota; no quota means no limit on that resource.
				var cpu, memory *int64
				if capacity.GetHasCpuQuota() {
					v := capacity.GetCpuQuotaMillicores()
					cpu = &v
				}
				if capacity.GetHasMemoryQuota() {
					v := capacity.GetMemoryQuotaBytes()
					memory = &v
				}
				profiles := labagent.ProfilesOf(capacity)
				profileCells.Update(member.ID, profiles, observedAt)
				if saveErr := agentProfiles.Save(ctx, member.ID, labagent.EncodeProfiles(profiles), observedAt); saveErr != nil {
					log.Warn().Err(saveErr).Str("agent", member.Name).Msg("Failed to store the node profile report of the agent")
				}
				if err := ucs.AgentsUseCase.RecordAgentCapacity(ctx, member.ID, cpu, memory, observedAt); err != nil {
					return err
				}
				// The largest device the agent can place, for the calendar (an older agent reports none).
				return ucs.AgentsUseCase.RecordAgentMaxDevice(ctx, member.ID, labagent.MaxDeviceOf(capacity))
			})
			// The agent reports a capacity only on change; every other message (a heartbeat) keeps it seen.
			runner = runner.WithSeenSink(func(ctx context.Context, at time.Time) {
				if err := ucs.AgentsUseCase.TouchAgentSeen(ctx, member.ID, at); err != nil {
					log.Error().Err(err).Msg("Failed to refresh the agent last seen")
				}
			})
			// What the agent offers (persistence, image cache, scheduler, endpoints): the live member gets it at
			// once, the registry keeps the last report.
			applyFeatures := func(ctx context.Context, features *labpb.FeaturesResponse, observedAt time.Time) error {
				f := labagent.FeaturesOf(features)
				member.Features.Set(f)
				featureGaps.report(ucs.Journal, member.ID, member.Name, f)
				return ucs.AgentsUseCase.RecordAgentFeatures(ctx, member.ID, f, observedAt)
			}
			runner = runner.WithFeaturesSink(applyFeatures)
			// The maintenance windows the cluster operator announces are read once a minute (the agent has no change
			// feed) while the agent is monitored; the calendar gives the agent no capacity inside them.
			pollCtx, stopPolling := context.WithCancel(ctx)
			defer stopPolling()
			// What the agent offers is live (persistence can become available after it started): read it again every
			// minute, not only when the agent pushes a change.
			go labagent.PollFeatures(pollCtx, member.Name, labagent.FeaturesInterval,
				func(ctx context.Context) (*labpb.FeaturesResponse, error) {
					return member.Client.GetFeatures(ctx, &labpb.Empty{})
				},
				func(ctx context.Context, features *labpb.FeaturesResponse) error {
					return applyFeatures(ctx, features, time.Now().UTC())
				})
			go labagent.PollMaintenance(pollCtx, member.Name, labagent.MaintenanceInterval,
				func(ctx context.Context) (*labpb.MaintenanceWindowList, error) {
					return member.Client.ListMaintenanceWindows(ctx, &labpb.ListMaintenanceWindowsRequest{})
				},
				func(ctx context.Context, windows []infraModel.AgentMaintenanceWindow) error {
					return ucs.AgentsUseCase.RecordAgentMaintenance(ctx, member.ID, windows)
				})
			// Everything stored carries the registry id of the agent.
			runner = runner.WithErrorsSink(func(ctx context.Context, report *labpb.ErrorJournal) {
				ucs.Journal.ReportAgentErrors(ctx, member.Name, agentErrors(report))
			})
			// A group of labs withdrawn again and again (no node in time) alerts the platform admins once per series.
			runner = runner.WithWithdrawalSink(func(ctx context.Context, withdrawals []labMonitoringModel.Withdrawal) {
				ucs.AgentsUseCase.ReportWithdrawals(ctx, member.ID, member.Name, withdrawals)
			})
			// The results of the checks of the labs (contract 1.5) are recorded per lab; the task state is read from them.
			runner = runner.WithChecksSink(labMonitoring.NewChecksRecorder(labCheckRepo.New(repo.Pool()), time.Now))
			// The public address a participant's VPN peer comes from: kept for the person and the platform admin only.
			runner = runner.WithAddressesSink(labMonitoring.NewAddressesRecorder(labActivityRepo.New(repo), time.Now))
			runner = runner.WithLinkSink(agentLink{journal: ucs.Journal, id: member.ID, name: member.Name, fleet: fleet})
			// Readiness of the labs comes from the stream; a stream that is down is not believed.
			runner = runner.WithLabsSink(func(_ context.Context, snapshot bool, labs []*labpb.Lab, deleted []*labpb.MonitoringDeletedKey, observedAt time.Time) {
				fleet.ObserveStreamLabs(member, snapshot, labs, deleted, observedAt)
			})
			// The agent's reservations: their phase, the ending notice and the usage drive the calendar's parts.
			runner = runner.WithReservationsSink(func(ctx context.Context, snapshot bool, reservations []*labpb.Reservation, deleted []string) error {
				listed, gone := labagent.ReservationsOf(reservations, deleted)
				return ucs.ObserveClusterReservations(ctx, member.ID, snapshot, listed, gone)
			})
			// A device that its CPU limit starves is written to the error journal (super admins only), once per device
			// per window: the limit is the task author's, no organizer or admin on duty can fix it.
			runner = runner.WithThrottleWatcher(labMonitoring.NewThrottleWatcher(member.ID.String(), labMonitoring.ThrottleJournal(errorJournal.Report, time.Now)))
			return runner.WithAgentID(member.ID.String()).Run(ctx)
		},
	})
	deps.LabAgent = fleet
	deps.AgentFleet = agentManager
	deps.AgentRemote = agentManager
	// Web links are signed with the access key of the agent that holds the lab group.
	deps.LabSessions = labagent.SessionIssuer{Fleet: fleet, Issuer: labIssuer}
	ucs = useCase.NewUseCase(deps)
	// The pass that encrypts older objects shows its counts next to the key re-encryption in `keys status`.
	ucs.MediaUseCase.SetProgressStore(keyRotationRepo.New(repo.Pool(), keyrotation.Contexts()))
	// The error journal: capture points anywhere in the process report to it without waiting; its writer and its
	// periodic checks (job queue, agent certificates) run until shutdown.
	errorJournal.SetReporter(ucs.Journal)
	journalDone := make(chan struct{})

	bootstrapAgent(ctx, cfg.Infrastructure.Agent, ucs.AgentsUseCase)
	bootstrapBrain(ctx, cfg.Brain, ucs.Assistant)

	if err := startupdefaults.Seed(ctx, repo.Queries); err != nil {
		log.Error().Err(err).Msg("Failed to seed the startup notification defaults")
	}
	// ── bootstrap: promote designated super-admin if the account already exists ──
	if err := ucs.PromoteSuperAdminIfDesignated(ctx); err != nil {
		log.Error().Err(err).Msg("Failed to promote designated super admin")
	}
	// job worker registry
	wr := jobsRegistry.NewWorkerRegistry(ucs, true, cfg.Exercise.LabSweepInterval, cfg.LabLifecycle.Interval)

	// ── jobs ──
	// The full ucs aggregate is handed to every worker registrar; each worker
	// narrows it via worker's hidden useCase port (e.g., ProcessNotification).
	// Late-bind the enqueuer's client so Notify can enqueue jobs after River starts.
	wc.Initialize(ctx, wr)
	// Startup capture stays buffered until River can atomically accept notification commands.
	go func() {
		defer close(journalDone)
		ucs.Journal.Run(runtimeCtx)
	}()

	// ── delivery ──
	// Only compare and keys let the key check decide a route.
	if mode, _ := authz.ParseMode(cfg.Auth.Authz.Mode); mode != authz.ModeGate {
		log.Info().Str("mode", string(mode)).Msg("Access control: key check on")
	}
	ctrl := controller.NewController(
		controller.Dependencies{
			UseCase:              ucs,
			HTTPControllerConfig: cfg.HTTPController,
			AuthConfig:           cfg.Auth,
			RateLimit:            cfg.RateLimit,
			Inflight:             cfg.Inflight,
			ErrorJournal:         ucs.Journal,
			Authorizer:           authorizer,
		},
	)
	ctrl.Start()
	log.Info().Msg("Server started")

	// The agent manager loads the fleet and follows the registry on every replica (requests and jobs use the
	// connections).
	monitoringDone := make(chan struct{})
	go func() {
		defer close(monitoringDone)
		agentManager.Run(runtimeCtx)
	}()
	// The loops that poll the agents or write shared state on a timer run on one replica only, the one that holds
	// the leadership lock in the database: the monitoring stream of every agent (with its maintenance polling, link
	// reports and capacity writes) and the journal's periodic checks. A replica that loses the lock stops them; the
	// others keep trying to take it over.
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		lock := leader.PostgresLock{Pool: repo.Pool(), Key: leader.BackgroundKey()}
		elector := leader.New(lock, leader.Config{Name: "background"})
		elector.Run(runtimeCtx, func(ctx context.Context) {
			var loops sync.WaitGroup
			loops.Add(1)
			go func() {
				defer loops.Done()
				ucs.Journal.Watch(ctx)
			}()
			// cyber-brain: the certificate upkeep, the saves and statistics, the outbox, and the runs with their labs. All
			// of them keep their state in the database, so the next leader resumes them; each is a no-op without a brain.
			for _, loop := range []func(context.Context){ucs.Assistant.MaintainBrain, ucs.Assistant.WatchOutbox, ucs.Assistant.DriveRuns} {
				loops.Add(1)
				go func() {
					defer loops.Done()
					loop(ctx)
				}()
			}
			// the laboratory's activity reports, pulled for the statistics (a no-op without an agent that serves them)
			loops.Add(1)
			go func() {
				defer loops.Done()
				ucs.LabActivity.Run(ctx)
			}()
			agentManager.Lead(ctx)
			loops.Wait()
		})
	}()

	// ── graceful shutdown ──
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Info().Msg("Shutting down server")
	stopRuntime()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	wc.Stop(shutdownCtx)
	ctrl.Stop(shutdownCtx)
	// The requests are done: write the last_seen times still held in memory.
	sessions.Stop(shutdownCtx)
	// The writer drains what the last requests and jobs reported.
	select {
	case <-journalDone:
	case <-shutdownCtx.Done():
		log.Warn().Msg("Timed out flushing the error journal")
	}
	select {
	case <-leaderDone:
	case <-shutdownCtx.Done():
		log.Warn().Msg("Timed out stopping the leader loops")
	}
	select {
	case <-monitoringDone:
	case <-shutdownCtx.Done():
		log.Warn().Msg("Timed out stopping laboratory monitoring")
	}
}

// calendarConfig hands the resource calendar settings to the use case. TestLabLease (EXERCISE_TEST_DEPLOY_TTL) is
// only the fallback: the calendar reads the test run lease in force (the platform settings) through the exercise use
// case (SetTestLabLease), the same lease every admission holds.
func calendarConfig(c config.CalendarConfig, ex config.ExerciseConfig) calendarUseCase.Config {
	return calendarUseCase.Config{
		BufferPercent: c.BufferPercent, TailGap: c.TailGap, LeadMargin: c.LeadMargin, SearchHorizon: c.SearchHorizon,
		AgentFresh: c.AgentFresh, TestLabLease: ex.TestDeployTTL,
	}
}
