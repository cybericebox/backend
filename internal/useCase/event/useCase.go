// Package event implements the platform Event tenancy application layer:
// identity CRUD, the event config (participant-visible settings, 1:1 with an
// Event), and their mutateEvent/mutateEventConfig optimistic-lock write paths.
package event

import (
	"context"
	"errors"
	"github.com/cybericebox/backend/internal/authz"
	inboxUseCase "github.com/cybericebox/backend/internal/useCase/notification/inbox"
	"io"
	"time"

	"github.com/cybericebox/backend/internal/delivery/repository/autoRecreateRepo"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog/log"

	"github.com/cybericebox/backend/internal/delivery/repository/challengeAttemptRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/emailTemplateRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventActivityRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventAnswerFileRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventChallengeGroupRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventChallengeRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventConfigRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventContentRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventExerciseRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventFormRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventLabAllocationRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventLabGroupRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventLabObservationRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventLabRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventLabRetentionRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventLabRevealRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventManagerRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventNotificationRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventResultRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventStageRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventStandRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/eventTeamRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/exerciseRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/flagFilterRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/inAppTemplateRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/labAccessSyncRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/labBindingRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/liveScreenRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/mailRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/participantPreviewRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/participantRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/platformSettingsRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	"github.com/cybericebox/backend/internal/delivery/repository/requestIdempotencyRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/revealDeclineRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/scoreboardRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/signalOutboxRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/teamChallengeRepo"
	repositoryTools "github.com/cybericebox/backend/internal/delivery/repository/tools"
	"github.com/cybericebox/backend/internal/delivery/repository/userRepo"
	"github.com/cybericebox/backend/internal/model"
	eventModel "github.com/cybericebox/backend/internal/model/event"
	eventActivityModel "github.com/cybericebox/backend/internal/model/eventActivity"
	eventConfigModel "github.com/cybericebox/backend/internal/model/eventConfig"
	eventLabModel "github.com/cybericebox/backend/internal/model/eventLab"
	eventStandModel "github.com/cybericebox/backend/internal/model/eventStand"
	exerciseModel "github.com/cybericebox/backend/internal/model/exercise"
	infraModel "github.com/cybericebox/backend/internal/model/infrastructure"
	mediaModel "github.com/cybericebox/backend/internal/model/media"
	dispatchModel "github.com/cybericebox/backend/internal/model/notification/dispatch"
	notificationTypes "github.com/cybericebox/backend/internal/model/notification/types"
	resourcesModel "github.com/cybericebox/backend/internal/model/resources"
	signalModel "github.com/cybericebox/backend/internal/model/signal"
	vpnModel "github.com/cybericebox/backend/internal/model/vpn"
	eventManagerUseCase "github.com/cybericebox/backend/internal/useCase/eventManager"
	emailUseCase "github.com/cybericebox/backend/internal/useCase/notification/channels/email"
	signalUseCase "github.com/cybericebox/backend/internal/useCase/signal"
)

// IRepository is the narrow data port: the three aggregate repos' query slices
// (each now including its list/count shapes), so the use case holds no postgres.*
// types. The gomock Querier and the real Queries both satisfy it structurally.
type IRepository interface {
	eventCopyQueries
	participantPreviewRepo.Queries
	platformSettingsRepo.Queries
	eventLabAllocationRepo.Queries
	eventLabRevealRepo.Queries
	revealDeclineRepo.Queries
	eventLabGroupRepo.Queries
	eventLabRetentionRepo.Queries
	userRepo.Queries
	eventRepo.Queries
	eventConfigRepo.Queries
	liveScreenRepo.Queries
	eventManagerRepo.Queries
	participantRepo.Queries
	eventTeamRepo.Queries
	eventExerciseRepo.Queries
	eventFormRepo.Queries
	eventAnswerFileRepo.Queries
	eventChallengeRepo.Queries
	emailTemplateRepo.Queries
	inAppTemplateRepo.Queries
	eventNotificationRepo.Queries
	eventContentRepo.Queries
	eventChallengeGroupRepo.Queries
	challengeAttemptRepo.Queries
	requestIdempotencyRepo.Queries
	eventResultRepo.Queries
	scoreboardRepo.Queries
	labBindingRepo.Queries
	eventLabRepo.Queries
	labAccessSyncRepo.Queries
	eventLabObservationRepo.Queries
	eventStandRepo.Queries
	eventStageRepo.Queries
	teamChallengeRepo.Queries
	flagFilterRepo.Queries
	exerciseRepo.Queries
	signalOutboxRepo.CreateQueries
	mailRepo.Queries
	eventActivityRepo.Queries
}

// SignalPublisher is deliberately limited to emitting a prepared typed signal;
// event use cases never enqueue notification jobs directly.
type SignalPublisher interface {
	Publish(context.Context, signalModel.Type, signalModel.Payload) error
}

// SignalPublisherFactory binds a publisher to the active transaction's narrow
// repository. The production factory writes to signal_outbox in that same tx.
type SignalPublisherFactory func(IRepository) SignalPublisher

type InvitationNotifier interface {
	Notify(context.Context, uuid.UUID, notificationTypes.NotificationPayload, ...dispatchModel.NotifyOption) error
}

func NewOutboxSignalPublisherFactory(now func() time.Time) SignalPublisherFactory {
	return func(repo IRepository) SignalPublisher {
		return signalUseCase.NewPublisher(signalOutboxRepo.New(repo), now)
	}
}

// RequireManageEvent authorizes the authenticated user for the explicit event
// ID supplied by a management route. Origin and host never participate.
func (u *EventUseCase) RequireManageEvent(ctx context.Context, eventID, userID uuid.UUID) error {
	return eventManagerUseCase.NewAccessUseCase(u.managers).RequireManage(ctx, eventID, userID)
}

// RequireManageEventFor is RequireManageEvent for a decision that needs a more specific key than the route: under
// AUTHZ_MODE keys the key decides, whatever the route's own declaration admitted.
func (u *EventUseCase) RequireManageEventFor(ctx context.Context, eventID, userID uuid.UUID, key authz.Key) error {
	return eventManagerUseCase.NewAccessUseCase(u.managers).RequireManageFor(ctx, eventID, userID, key, false)
}

// RequireEventWritable refuses a write to an archived event: an archived event is read-only for its managers (reads,
// analytics and exports still work). Archiving is final here; only the admin's date edit of the event moves it out.
func (u *EventUseCase) RequireEventWritable(ctx context.Context, eventID uuid.UUID) error {
	e, err := u.events.GetByID(ctx, eventID)
	if err != nil {
		if repositoryTools.IsObjectNotFoundError(err) {
			return eventModel.ErrEventNotFound.Err()
		}
		return model.ErrPlatform.WithError(err).WithMessage("Failed to get event").Err()
	}
	if e.Status(time.Now()) == eventModel.EventArchivedStatus {
		return eventModel.ErrEventArchived.Err()
	}
	return nil
}

func (u *EventUseCase) RequireReadEvent(ctx context.Context, eventID, userID uuid.UUID) error {
	return eventManagerUseCase.NewAccessUseCase(u.managers).RequireRead(ctx, eventID, userID)
}

type EventUseCase struct {
	previewLabs                                PreviewTestLabs
	lifecycleControls                          bool
	repo                                       IRepository
	allocationAccounting                       bool
	labLifecycleWake                           func(context.Context) error
	labLifecycleBatch                          int32
	labLifecycleRetryMin, labLifecycleRetryMax time.Duration
	labLifecycleWorkers                        int
	// labBusy holds the labs a pass is handling now, so a lab is never moved by two workers at once (a slow pass overlapping the next).
	labBusy *labBusySet
	// labPolls paces the safety-net status polls of pending labs the monitoring stream does not report.
	labPolls *labPollTimes
	// labCleanupWake runs the queued laboratory group teardown now instead of at the next periodic tick; nil: no wake.
	labCleanupWake func(context.Context) error
	// cancelNotices cancels the queued notices of a deleted event; nil: nothing is cancelled.
	cancelNotices func(ctx context.Context, eventID uuid.UUID) (int64, error)
	// resourceGate checks a new task of a running event against the event's resource reservation; nil: unchecked.
	resourceGate ResourceGate
	// reservationWait replaces the reservation check in tests; nil: the real one.
	reservationWait   func(ctx context.Context, eventID uuid.UUID) bool
	observations      *eventLabObservationRepo.Repository
	standDeployBudget int
	prewarmLead       time.Duration
	prewarmWait       time.Duration
	labSweepGrace     time.Duration
	prewarm           *prewarmState
	images            ImageAccess // nil: labs deploy without image checks or pull credentials
	imageWaits        *imageWaits
	placement         *placementCache
	labAccessBackoff  *labAccessBackoff
	events            *eventRepo.Repository
	configs           *eventConfigRepo.Repository
	participants      *participantRepo.Repository
	userProfiles      interface {
		GetUserByID(context.Context, uuid.UUID) (postgres.User, error)
	}
	users                    *userRepo.Repository
	managers                 *eventManagerRepo.Repository
	teams                    *eventTeamRepo.Repository
	eventExercises           *eventExerciseRepo.Repository
	forms                    *eventFormRepo.Repository
	answerFiles              *eventAnswerFileRepo.Repository
	eventChallenges          *eventChallengeRepo.Repository
	content                  *eventContentRepo.Repository
	liveScreens              *liveScreenRepo.Repository
	liveScreenTokens         *liveScreenTokenSet
	teamChallenges           *teamChallengeRepo.Repository
	attempts                 *challengeAttemptRepo.Repository
	idempotency              *requestIdempotencyRepo.Repository
	results                  *eventResultRepo.Repository
	scoreboard               *scoreboardRepo.Repository
	labBindings              *labBindingRepo.Repository
	labs                     *eventLabRepo.Repository
	labAccessSyncs           *labAccessSyncRepo.Repository
	labObservations          *eventLabObservationRepo.Repository
	stands                   *eventStandRepo.Repository
	stages                   *eventStageRepo.Repository
	infra                    Infrastructure
	infrastructureCapability InfrastructureCapability
	topologies               TopologyResolver
	vpn                      VPNStore
	challengeGroups          *eventChallengeGroupRepo.Repository
	notificationDefaults     *eventNotificationRepo.Repository
	emailTemplates           *emailTemplateRepo.Repository
	emailImages              *emailUseCase.TemplateImages
	emailFooters             emailUseCase.FooterSource
	brandMedia               BrandMedia
	publicAPIBaseURL         string
	eventDomain              string
	idHost                   string
	setupTokens              interface {
		GenerateSetupToken(ctx context.Context, userID uuid.UUID, ttl time.Duration) (string, error)
	}
	labSessions        LabSessionIssuer
	invitationNotifier InvitationNotifier
	// standInbox closes failed-laboratory requests on re-creation; nil until wired.
	standInbox StandInbox
	// revealTimeoutInbox raises the organizers' alarm of a task set opened at the reveal timeout; nil sends none.
	revealTimeoutInbox RevealTimeoutInbox
	inAppTemplates     *inAppTemplateRepo.Repository
	exercises          *exerciseRepo.Repository
	uow                postgres.IUnitOfWorker[IRepository]
	signalPublishers   SignalPublisherFactory
	flagRandomBytes    int
	mail               *mailRepo.Repository
	// resultsCache shares results reads between the viewers of an event.
	resultsCache *resultsCache
	// activity is the event activity log (analytics); taskOpens dedupes the
	// task open beacon in process.
	activity  ActivityLog
	taskOpens *taskOpenThrottle
	// tagListener is told when an event is created, deleted or retagged.
	tagListener TagListener
	// resources is the platform's device resources settings (zero: the owner's defaults, see resourcePolicy);
	// elevations reads the approved elevations of exercises (nil: none exist).
	resources resourcesModel.Policy
	// autoRecreate counts the automatic recreations of failed Labs (nil: off).
	autoRecreate AutoRecreateStore
	waitDetails  WaitDetailStore
	// standVariables pins the variables of a team's stand (nil: drawn on every build).
	standVariables StandVariableStore
	// labChecks limits the manual runs of checks (nil: a manual run is refused).
	labChecks LabCheckStore
	// revealDecline keeps the teams declined from a cohort (nil: off).
	revealDecline RevealDeclineStore
	elevations    ApprovalStore
}

// AutoRecreateStore counts the automatic recreations of failed team Labs. Nil: a failed Lab is not recreated by itself.
type AutoRecreateStore interface {
	Candidates(ctx context.Context, eventID uuid.UUID, now time.Time) ([]autoRecreateRepo.Candidate, error)
	Track(ctx context.Context, teamID, exerciseID uuid.UUID, reason string, now time.Time) error
	Bump(ctx context.Context, teamID, exerciseID uuid.UUID, reason string, now time.Time) error
	Reset(ctx context.Context, teamID, exerciseID uuid.UUID) error
	ResetTeam(ctx context.Context, teamID uuid.UUID) error
}

// WaitDetailStore keeps what a waiting stand Lab needs and what the event reservation has left. Nil: not kept.
type WaitDetailStore interface {
	Set(ctx context.Context, bindingID uuid.UUID, d eventStandModel.WaitDetail, now time.Time) error
	Clear(ctx context.Context, bindingID uuid.UUID) error
}

// StandVariableStore keeps the variables of the infrastructure drawn once for a team's stand of an event exercise, so a lab
// that is rebuilt or reset gets the same values. Nil: they are drawn on every build.
type StandVariableStore interface {
	Stand(ctx context.Context, teamID, eventExerciseID uuid.UUID) (map[string]string, error)
	PinStand(ctx context.Context, teamID, eventExerciseID uuid.UUID, drawn map[string]string, now time.Time) (map[string]string, error)
}

// RevealDeclineStore keeps the teams declined from a task's cohort for lack of room. Nil: nobody is declined.
type RevealDeclineStore interface {
	Decline(ctx context.Context, eventID, setID, teamID uuid.UUID, reason string, now time.Time) error
}

type Dependencies struct {
	// WaitDetails keeps the need and the room of a waiting Lab; nil keeps nothing.
	WaitDetails WaitDetailStore
	// StandVariables pins the variables of the infrastructure per team and event exercise; nil draws them on every build.
	StandVariables StandVariableStore
	// LabChecks limits the manual runs of checks per team and task; nil refuses a manual run.
	LabChecks LabCheckStore
	// RevealDecline keeps the teams declined from a cohort; nil switches the decline off (the cohort is all or nothing).
	RevealDecline RevealDeclineStore
	// AutoRecreate counts the automatic recreations of failed Labs; nil switches them off.
	AutoRecreate                               AutoRecreateStore
	PreviewLabs                                PreviewTestLabs
	LabLifecycleBatch                          int32
	LabLifecycleRetryMin, LabLifecycleRetryMax time.Duration
	// LabLifecycleWorkers is how many labs one lifecycle pass handles at once; 0 means the default.
	LabLifecycleWorkers      int
	Repo                     IRepository
	UoW                      postgres.IUnitOfWorker[IRepository]
	Infra                    Infrastructure
	InfrastructureCapability InfrastructureCapability
	Topologies               TopologyResolver
	VPN                      VPNStore
	SignalPublishers         SignalPublisherFactory
	FlagRandomBytes          int
	// StandDeployBudget is the Lab deploy calls per event and engine pass; 0 means the default.
	StandDeployBudget int
	// StandPrewarmLead is how long before an event's stand deploy time its images are prewarmed in
	// the image cache; 0 turns prewarming off.
	StandPrewarmLead time.Duration
	// StandPrewarmWait is the longest the initial stand deploy of an event waits for its image prewarm to settle; 0: it never waits.
	StandPrewarmWait time.Duration
	// LabSweepGrace is how old a lab group must be before the orphan sweep may judge it; 0 means the default.
	LabSweepGrace time.Duration
	// Media backs Event email template images (validation and references).
	Media            emailUseCase.TemplateMedia
	BrandMedia       BrandMedia
	PublicAPIBaseURL string
	EventDomain      string
	// IDHost is ID_HOST, the sign-in app host of invitation links.
	IDHost      string
	SetupTokens interface {
		GenerateSetupToken(ctx context.Context, userID uuid.UUID, ttl time.Duration) (string, error)
	}
	// LabSessions signs the proxy tokens of the web side of lab access; nil
	// when unconfigured.
	LabSessions LabSessionIssuer
	// Resources are the platform's device resources settings; Elevations reads approved resource elevations.
	Resources  resourcesModel.Policy
	Elevations ApprovalStore
}

// BrandMedia owns the event logo reference independently of email template images.
type BrandMedia interface {
	UploadFile(context.Context, string, string, io.Reader, uuid.UUID) (mediaModel.File, error)
	UploadPublicImage(context.Context, string, string, string, io.Reader, uuid.UUID) (mediaModel.File, error)
	GetFile(context.Context, uuid.UUID) (mediaModel.File, error)
	StreamFile(context.Context, uuid.UUID) (io.ReadCloser, mediaModel.File, error)
	GetReferences(context.Context, string, uuid.UUID) ([]uuid.UUID, error)
	AddReference(context.Context, string, uuid.UUID, uuid.UUID) error
	ReplaceReferences(context.Context, string, uuid.UUID, []uuid.UUID) error
	// DiscardFile removes at once a file its owner stored and nothing references (an answer upload refused when
	// its row is written).
	DiscardFile(ctx context.Context, id, owner uuid.UUID) error
}

type Infrastructure interface {
	DeployLab(context.Context, string, string, infraModel.LabMeta, exerciseModel.Topology) error
	LabStatus(context.Context, string, string) (exerciseModel.LabDeployStatus, error)
	EnsureVPNGroup(context.Context, string) error
	EnsureLabClient(context.Context, string, string) (string, error)
	DestroyLabGroup(context.Context, string) error
}

// InfrastructureCapability is intentionally narrower than the command port:
// event planning only asks whether Laboratories are usable right now.
type InfrastructureCapability interface {
	RequireLaboratories(context.Context) error
}

func infraUnavailable() error { return infraModel.ErrInfrastructureUnavailable.Err() }

type VPNStore interface {
	StoreConfig(context.Context, uuid.UUID, vpnModel.Scope, uuid.NullUUID, string) error
	GetConfig(context.Context, uuid.UUID, vpnModel.Scope, uuid.NullUUID) (string, error)
}

// TopologyResolver supplies a pinned variant's deployable topology. Its
// implementation remains in the exercise use case, which owns encryption.
type TopologyResolver interface {
	ResolveDeployedTopology(context.Context, uuid.UUID, int32) (exerciseModel.Topology, error)
}

type VersionTopologyResolver interface {
	ResolveVersionTopologies(context.Context, uuid.UUID) ([]exerciseModel.Topology, error)
}

func NewEventUseCase(deps Dependencies) *EventUseCase {
	flagRandomBytes := deps.FlagRandomBytes
	if flagRandomBytes == 0 {
		flagRandomBytes = 20
	}
	standDeployBudget := deps.StandDeployBudget
	if standDeployBudget <= 0 {
		standDeployBudget = DefaultStandDeployBudget
	}
	batch, retryMin, retryMax := deps.LabLifecycleBatch, deps.LabLifecycleRetryMin, deps.LabLifecycleRetryMax
	if batch <= 0 {
		batch = 100
	}
	if retryMin <= 0 {
		retryMin = 10 * time.Second
	}
	if retryMax < retryMin {
		retryMax = 5 * time.Minute
	}
	return &EventUseCase{previewLabs: deps.PreviewLabs, repo: deps.Repo, labLifecycleBatch: batch, labLifecycleRetryMin: retryMin, labLifecycleRetryMax: retryMax, labLifecycleWorkers: labLifecycleWorkers(deps.LabLifecycleWorkers), labBusy: &labBusySet{}, labPolls: &labPollTimes{},
		standDeployBudget:        standDeployBudget,
		prewarmLead:              deps.StandPrewarmLead,
		prewarmWait:              deps.StandPrewarmWait,
		labSweepGrace:            labSweepGrace(deps.LabSweepGrace),
		prewarm:                  newPrewarmState(),
		imageWaits:               newImageWaits(),
		labAccessBackoff:         newLabAccessBackoff(),
		placement:                &placementCache{need: map[uuid.UUID]cachedNeed{}, plans: map[uuid.UUID]cachedLeadPlan{}},
		events:                   eventRepo.New(deps.Repo),
		configs:                  eventConfigRepo.New(deps.Repo),
		participants:             participantRepo.New(deps.Repo),
		userProfiles:             deps.Repo,
		users:                    userRepo.New(deps.Repo),
		managers:                 eventManagerRepo.New(deps.Repo),
		teams:                    eventTeamRepo.New(deps.Repo),
		eventExercises:           eventExerciseRepo.New(deps.Repo),
		forms:                    eventFormRepo.New(deps.Repo),
		answerFiles:              eventAnswerFileRepo.New(deps.Repo),
		eventChallenges:          eventChallengeRepo.New(deps.Repo),
		content:                  eventContentRepo.New(deps.Repo),
		liveScreens:              liveScreenRepo.New(deps.Repo),
		liveScreenTokens:         &liveScreenTokenSet{},
		teamChallenges:           teamChallengeRepo.New(deps.Repo),
		attempts:                 challengeAttemptRepo.New(deps.Repo),
		idempotency:              requestIdempotencyRepo.New(deps.Repo),
		results:                  eventResultRepo.New(deps.Repo),
		scoreboard:               scoreboardRepo.New(deps.Repo),
		labBindings:              labBindingRepo.New(deps.Repo),
		autoRecreate:             deps.AutoRecreate,
		waitDetails:              deps.WaitDetails,
		standVariables:           deps.StandVariables,
		labChecks:                deps.LabChecks,
		revealDecline:            deps.RevealDecline,
		labs:                     eventLabRepo.New(deps.Repo),
		observations:             eventLabObservationRepo.New(deps.Repo),
		labAccessSyncs:           labAccessSyncRepo.New(deps.Repo),
		labObservations:          eventLabObservationRepo.New(deps.Repo),
		stands:                   eventStandRepo.New(deps.Repo),
		stages:                   eventStageRepo.New(deps.Repo),
		infra:                    deps.Infra,
		infrastructureCapability: deps.InfrastructureCapability,
		topologies:               deps.Topologies,
		vpn:                      deps.VPN,
		challengeGroups:          eventChallengeGroupRepo.New(deps.Repo),
		notificationDefaults:     eventNotificationRepo.New(deps.Repo),
		emailTemplates:           emailTemplateRepo.New(deps.Repo),
		emailImages:              emailUseCase.NewTemplateImages(deps.Media, emailTemplateRepo.New(deps.Repo)),
		brandMedia:               deps.BrandMedia,
		publicAPIBaseURL:         deps.PublicAPIBaseURL,
		eventDomain:              deps.EventDomain,
		idHost:                   deps.IDHost,
		setupTokens:              deps.SetupTokens,
		labSessions:              deps.LabSessions,
		inAppTemplates:           inAppTemplateRepo.New(deps.Repo),
		exercises:                exerciseRepo.New(deps.Repo),
		flagRandomBytes:          flagRandomBytes,
		resultsCache:             newResultsCache(),
		uow:                      deps.UoW,
		signalPublishers:         deps.SignalPublishers,
		mail:                     mailRepo.New(deps.Repo),
		activity:                 eventActivityRepo.New(deps.Repo),
		taskOpens:                newTaskOpenThrottle(eventActivityModel.TaskOpenWindow),
		resources:                deps.Resources,
		elevations:               deps.Elevations,
	}
}

// StandInbox closes the failed-laboratory inbox request of a team for every
// recipient (satisfied by inbox.RequestRouter).
type StandInbox interface {
	StandRecreated(ctx context.Context, eventID, teamID, by uuid.UUID) error
}

// SetStandInbox wires the stand inbox after the dispatcher exists.
func (u *EventUseCase) SetStandInbox(inbox StandInbox) {
	u.standInbox = inbox
}

// RevealTimeoutInbox tells the organizers which teams did not get the tasks of a set opened at the reveal timeout
// (satisfied by inbox.RequestRouter).
type RevealTimeoutInbox interface {
	RevealTimedOut(ctx context.Context, alarm inboxUseCase.RevealTimeout) error
}

// SetRevealTimeoutInbox wires the reveal timeout alarm after the dispatcher exists; nil sends none.
func (u *EventUseCase) SetRevealTimeoutInbox(inbox RevealTimeoutInbox) {
	u.revealTimeoutInbox = inbox
}

// SetLabCleanupWake wires the immediate start of the laboratory cleanup job after a cleanup request is queued.
// The periodic pass stays: it picks up whatever the wake misses or the agent could not delete yet.
func (u *EventUseCase) SetLabCleanupWake(wake func(context.Context) error) {
	u.labCleanupWake = wake
}

// SetNoticeCanceller wires the cancellation of the queued notices of an event that is deleted.
func (u *EventUseCase) SetNoticeCanceller(cancel func(ctx context.Context, eventID uuid.UUID) (int64, error)) {
	u.cancelNotices = cancel
}

// cancelEventNotices drops the notices of a deleted event after the commit; best effort, a notice that still runs
// is dropped at send time because the event is gone.
func (u *EventUseCase) cancelEventNotices(ctx context.Context, eventID uuid.UUID) {
	if u.cancelNotices == nil {
		return
	}
	if _, err := u.cancelNotices(context.WithoutCancel(ctx), eventID); err != nil {
		log.Warn().Err(err).Msg("Failed to cancel the queued notices of the deleted event; they are dropped when sent")
	}
}

// wakeLabCleanup asks for a cleanup pass after the request is committed; best effort, the periodic pass retries.
func (u *EventUseCase) wakeLabCleanup(ctx context.Context) {
	if u.labCleanupWake == nil {
		return
	}
	if err := u.labCleanupWake(context.WithoutCancel(ctx)); err != nil {
		log.Warn().Err(err).Msg("Failed to wake the laboratory cleanup; the periodic pass handles it")
	}
}

func (u *EventUseCase) SetInvitationNotifier(notifier InvitationNotifier) {
	u.invitationNotifier = notifier
}

// SetEmailFooters wires the mail use case's footer builder for template
// previews (it is built after the Event use case).
func (u *EventUseCase) SetEmailFooters(footers emailUseCase.FooterSource) {
	u.emailFooters = footers
}

// mutateEvent: fetch → domain mutation → whole-identity write under the
// optimistic lock; zero rows re-reads to tell 404 from 409 (mutateExercise twin).
func (u *EventUseCase) mutateEvent(ctx context.Context, id uuid.UUID, mutate func(*eventModel.Event) error) (eventModel.Event, error) {
	e, err := u.events.GetByID(ctx, id)
	if err != nil {
		if repositoryTools.IsObjectNotFoundError(err) {
			return eventModel.Event{}, eventModel.ErrEventNotFound.Err()
		}
		return eventModel.Event{}, model.ErrPlatform.WithError(err).WithMessage("Failed to get event").Err()
	}
	expectedUpdatedAt := e.UpdatedAt
	previousAvailableFrom, previousArchiveAt := e.AvailableFrom, e.ArchiveAt
	if err = mutate(&e); err != nil {
		return eventModel.Event{}, err
	}
	var affected int64
	if e.Lifecycle.Configured && (!e.AvailableFrom.Equal(previousAvailableFrom) || !e.ArchiveAt.Equal(previousArchiveAt)) {
		affected, err = u.saveEventAvailabilityWithStages(ctx, e, expectedUpdatedAt)
		if err != nil {
			return eventModel.Event{}, err
		}
	} else {
		affected, err = u.events.Update(ctx, e, expectedUpdatedAt)
		if err != nil {
			return eventModel.Event{}, classifyEventWriteError(err, "update")
		}
	}
	if affected == 0 {
		if _, err = u.events.GetByID(ctx, id); err != nil {
			return eventModel.Event{}, eventModel.ErrEventNotFound.Err()
		}
		return eventModel.Event{}, eventModel.ErrEventModified.Err()
	}
	return e, nil
}

// Availability changes span the event and its stage windows. Validate and write under the
// event-row lock shared by stage mutations; no stage date or source is rewritten here.
func (u *EventUseCase) saveEventAvailabilityWithStages(ctx context.Context, e eventModel.Event, expected time.Time) (int64, error) {
	if u.uow == nil {
		return 0, model.ErrPlatform.WithMessage("Event transaction is not configured").Err()
	}
	txCtx, txRepo, unit, err := u.uow.UnitOfWork(ctx)
	if err != nil {
		return 0, err
	}
	defer unit.Restore()
	if _, err = txRepo.LockEventForLabSourceChange(txCtx, e.ID); err != nil {
		if repositoryTools.IsObjectNotFoundError(err) {
			return 0, nil
		}
		return 0, model.ErrPlatform.WithError(err).WithMessage("Failed to lock event availability").Err()
	}
	events := eventRepo.New(txRepo)
	current, err := events.GetByID(txCtx, e.ID)
	if err != nil {
		if repositoryTools.IsObjectNotFoundError(err) {
			return 0, nil
		}
		return 0, model.ErrPlatform.WithError(err).WithMessage("Failed to get event").Err()
	}
	if !current.UpdatedAt.Equal(expected) {
		return 0, nil
	}
	stages, err := eventStageRepo.New(txRepo).List(txCtx, e.ID)
	if err != nil {
		return 0, model.ErrPlatform.WithError(err).WithMessage("Failed to list event stages").Err()
	}
	if err = eventModel.ValidateStages(stages, e.Lifecycle.StartAt, e.Lifecycle.FinishAt, e.ArchiveAt); err != nil {
		return 0, err
	}
	affected, err := events.Update(txCtx, e, expected)
	if err != nil {
		return 0, classifyEventWriteError(err, "update")
	}
	if affected == 0 {
		return 0, nil
	}
	if err = unit.Save(); err != nil {
		return 0, model.ErrPlatform.WithError(err).WithMessage("Failed to update event availability").Err()
	}
	return affected, nil
}

// classifyEventWriteError maps tag-window collisions to the
// domain 409; anything else becomes a platform error. The single call path
// for BOTH create and update.
func classifyEventWriteError(err error, action string) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.ExclusionViolation && pgErr.ConstraintName == "events_tag_window_no_overlap" {
		return eventModel.ErrEventExists.Err()
	}
	if creator, ok := repositoryTools.UniqueViolationError(err, eventModel.ErrEventExists); ok {
		return creator.Err()
	}
	return model.ErrPlatform.WithError(err).WithMessage("Failed to " + action + " event").Err()
}

// mutateEventConfig: fetch → domain mutation → whole-config write under the
// optimistic lock; zero rows re-reads to tell 404 from 409 (mutateEvent twin).
// A missing initial fetch here (ErrEventConfigNotFound) is expected to be
// rare in practice: CreateEvent creates the config row alongside the event,
// and GetEventConfig self-heals a missing one on read — this path only fires
// if UpdateEventConfig is the very first call for an event whose config
// insert hasn't landed (or raced) yet.
func (u *EventUseCase) mutateEventConfig(ctx context.Context, eventID uuid.UUID, mutate func(*eventConfigModel.EventConfig) error) (eventConfigModel.EventConfig, error) {
	c, err := u.configs.Get(ctx, eventID)
	if err != nil {
		if repositoryTools.IsObjectNotFoundError(err) {
			return eventConfigModel.EventConfig{}, eventConfigModel.ErrEventConfigNotFound.Err()
		}
		return eventConfigModel.EventConfig{}, model.ErrPlatform.WithError(err).WithMessage("Failed to get event config").Err()
	}
	expected := c.UpdatedAt
	if err = mutate(&c); err != nil {
		return eventConfigModel.EventConfig{}, err
	}
	affected, err := u.configs.Update(ctx, c, expected)
	if err != nil {
		return eventConfigModel.EventConfig{}, model.ErrPlatform.WithError(err).WithMessage("Failed to update event config").Err()
	}
	if affected == 0 {
		if _, err = u.configs.Get(ctx, eventID); err != nil {
			return eventConfigModel.EventConfig{}, eventConfigModel.ErrEventConfigNotFound.Err()
		}
		return eventConfigModel.EventConfig{}, eventModel.ErrEventModified.Err()
	}
	return c, nil
}

// LabLifecyclePreparationCapability is a Task1 prerequisite for the producer
// adapter: REQUIRED must be checked against the selected group's lifecycle
// capture features before any participant lab is provisioned.
type LabLifecyclePreparationCapability interface {
	RequireLabLifecyclePreparation(context.Context, string, eventLabModel.Policy, exerciseModel.Topology) error
}

// ConsoleLinesCapability refuses a topology with console ports or cables while no laboratory offers them.
type ConsoleLinesCapability interface {
	RequireConsoleLines(exerciseModel.Topology) error
}

func (u *EventUseCase) validateLabPreparation(ctx context.Context, group string, policy eventLabModel.Policy, topology exerciseModel.Topology) error {
	// Console lines first, whatever the snapshot mode: the event fails when it is prepared, not at each stand.
	if capability, ok := u.infra.(ConsoleLinesCapability); ok {
		if err := capability.RequireConsoleLines(topology); err != nil {
			return err
		}
	}
	if err := policy.ValidatePreparation(topology, true); err != nil {
		return err
	}
	if policy.SnapshotMode != "required" {
		return nil
	}
	capability, ok := u.infra.(LabLifecyclePreparationCapability)
	if !ok {
		return policy.ValidatePreparation(topology, false)
	}
	return capability.RequireLabLifecyclePreparation(ctx, group, policy, topology)
}
