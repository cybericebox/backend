package config

import (
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/rs/zerolog/log"

	"github.com/cybericebox/backend/internal/delivery/controller/http/clientaddr"
	eventModel "github.com/cybericebox/backend/internal/model/event"
	resourcesModel "github.com/cybericebox/backend/internal/model/resources"
	retentionModel "github.com/cybericebox/backend/internal/model/retention"
	"github.com/cybericebox/backend/pkg/secret"
)

type (
	Config struct {
		// Environment (ENV): production (default) | stage | development. It also
		// sets gin and log output (SetupLogger, middleware.ForMode): development
		// runs gin debug mode with the [GIN-debug] route dump, gin's coloured
		// request lines and console logs; any other value runs gin release mode
		// and logs everything, requests included, as zerolog JSON (debug level
		// on stage, info on production). The image default is the safe one: a local
		// run sets ENV=development in daemon/.env.
		Environment    string               `env:"ENV" envDefault:"production"`
		HTTPController HTTPControllerConfig `                                   envPrefix:""`
		Infrastructure InfrastructureConfig `                                   envPrefix:""`
		Auth           AuthConfig           `                                   envPrefix:""`
		Media          MediaConfig          `                                   envPrefix:"MEDIA_"`
		LabLifecycle   LabLifecycleConfig   `envPrefix:"EVENT_LAB_LIFECYCLE_"`
		Exercise       ExerciseConfig       `                                   envPrefix:"EXERCISE_"`
		Resources      ResourcesConfig      `                                   envPrefix:"RESOURCES_"`
		Calendar       CalendarConfig       `                                   envPrefix:"CALENDAR_"`
		FlagRateLimit  FlagRateLimitConfig  `                                   envPrefix:"FLAG_RATE_LIMIT_"`
		Limits         LimitsConfig         `                                   envPrefix:"LIMIT_"`
		RateLimit      RateLimitConfig      `                                   envPrefix:"RATE_LIMIT_"`
		Inflight       InflightConfig       `                                   envPrefix:"HTTP_INFLIGHT_"`
		Retention      RetentionConfig      `                                   envPrefix:"RETENTION_"`
		LabSession     LabSessionConfig     `                                   envPrefix:"LAB_SESSION_"`
		Tunables       TunablesConfig       `                                   envPrefix:""`
		Files          FilesConfig          `                                   envPrefix:"FILES_"`
		VPN            VPNConfig            `                                   envPrefix:"VPN_"`
		Platform       PlatformConfig       `                                   envPrefix:"PLATFORM_"`
		Keys           KeysConfig           `                                   envPrefix:""`
		ErrorJournal   ErrorJournalConfig   `                                   envPrefix:"ERROR_JOURNAL_"`
		Telegram       TelegramConfig       `                                   envPrefix:"TELEGRAM_"`
		Brain          BrainConfig          `                                   envPrefix:"BRAIN_"`
	}

	// BrainConfig connects the platform to cyber-brain, the external service behind the authoring assistant. The
	// connection lives in the database like a lab agent: with Endpoint and EnrollmentToken set and no stored
	// connection for that endpoint, the daemon enrolls once at start-up. The token is ignored afterwards. Without an
	// Endpoint the assistant is off and its routes answer 503.
	BrainConfig struct {
		// Endpoint is host:port of cyber-brain's HTTPS endpoint: the authoring chat (/v1/assistant/*), the enrollment and the
		// renewal. Empty switches the feature off.
		Endpoint string `env:"ENDPOINT"`
		// GRPCEndpoint is host:port of cyber-brain's gRPC control plane (pkg/brainapi/v1): the runs, the outbox, the statistics,
		// the task archives and the opponents, over mutual TLS with the same certificate. It is stored with the connection.
		// Empty: the chat works, the machine control plane is off.
		GRPCEndpoint string `env:"GRPC_ENDPOINT"`
		// EnrollmentToken is the one-time enrollment token of the platform's tenant at the brain.
		EnrollmentToken string `env:"ENROLLMENT_TOKEN"`
		// CAFile verifies the brain's server certificate for the first enrollment only; empty means the system roots. The
		// CA the brain returns is then pinned for every later call and renewal.
		CAFile string `env:"CA_FILE"`
		// RunGrace is how long the platform keeps trying to reopen the event stream of a run before it tears the run's lab
		// down and marks the run failed (brain_unreachable).
		RunGrace time.Duration `env:"RUN_GRACE" envDefault:"60s"`
		// ConsoleMaxLifetime is how long a console session may last in the laboratory (the chart's terminal.limits.maxLifetime,
		// 8h by default); the statistics cap a console session that never reported its end at it.
		ConsoleMaxLifetime time.Duration `env:"CONSOLE_MAX_LIFETIME" envDefault:"8h"`
		// RunMaxDuration is the longest a run may last, the start of its lab included; then it is torn down as failed.
		RunMaxDuration time.Duration `env:"RUN_MAX_DURATION" envDefault:"30m"`
		// ToolsImage is the image of the platform tools device an automated actor works from (a container with the tools and
		// the runner, reached over the lab network). Deprecated: an opponent run deploys the image the brain gives (GetOpponent);
		// this one is only the fallback while the brain answers GetOpponent with Unimplemented, and the image of a provide_device
		// tools lab. It has no default: unset, those answer not_supported_yet.
		ToolsImage string `env:"TOOLS_IMAGE"`
		// OpponentActions, OpponentTokens and OpponentSeconds are the budget every opponent run gets (the author never sets
		// one): how many actions and tokens it may spend and for how long (seconds).
		OpponentActions int `env:"OPPONENT_ACTIONS" envDefault:"100"`
		OpponentTokens  int `env:"OPPONENT_TOKENS" envDefault:"500000"`
		OpponentSeconds int `env:"OPPONENT_SECONDS" envDefault:"1200"`
	}

	// TelegramConfig is the one bot of the platform's operator notifications (the error journal).
	TelegramConfig struct {
		// BotToken is a secret (TELEGRAM_BOT_TOKEN). Empty disables the Telegram channel: chat ids are kept in
		// the settings but nothing is sent. It is never logged.
		BotToken string `env:"BOT_TOKEN"`
	}

	// ErrorJournalConfig tunes the platform error journal (ERROR_JOURNAL_*): what is kept, for how long, and when
	// a message goes to the operators. The chat ids and addresses are not here: super admins edit them in the
	// admin settings.
	ErrorJournalConfig struct {
		// SamplesPerGroup is how many recent samples each error group keeps.
		SamplesPerGroup int `env:"SAMPLES_PER_GROUP" envDefault:"5"`
		// Retention is how long groups, samples and 404 counters are kept before the purge deletes them.
		Retention time.Duration `env:"RETENTION" envDefault:"720h"`
		// NotifyCooldown is the least time between two messages about one fingerprint: a storm becomes one
		// message with a count.
		NotifyCooldown time.Duration `env:"NOTIFY_COOLDOWN" envDefault:"15m"`
		// SpikeThreshold occurrences of one fingerprint within SpikeWindow are a spike (told for 5xx and 429).
		SpikeThreshold int           `env:"SPIKE_THRESHOLD" envDefault:"20"`
		SpikeWindow    time.Duration `env:"SPIKE_WINDOW"    envDefault:"5m"`
		// BufferSize is the capture queue; events beyond it are dropped (counted in the log) rather than
		// slowing a request down.
		BufferSize int `env:"BUFFER_SIZE" envDefault:"1024"`
		// NotFoundFlushInterval is how often the in-memory 404 counters are written.
		NotFoundFlushInterval time.Duration `env:"NOT_FOUND_FLUSH_INTERVAL" envDefault:"10s"`
		// QueueStallAfter: a job ready to run that waits longer than this means the workers stalled.
		// QueueBacklogLimit: more waiting jobs than this is a growing queue.
		QueueStallAfter   time.Duration `env:"QUEUE_STALL_AFTER"   envDefault:"5m"`
		QueueBacklogLimit int           `env:"QUEUE_BACKLOG_LIMIT" envDefault:"1000"`
		// CertExpiryWarn: a laboratory agent certificate that ends within this is reported.
		CertExpiryWarn time.Duration `env:"CERT_EXPIRY_WARN" envDefault:"336h"`
		// AgentOfflineAfter: a laboratory agent unreachable this long is reported offline.
		AgentOfflineAfter time.Duration `env:"AGENT_OFFLINE_AFTER" envDefault:"2m"`
		// WatchInterval is how often the queue and certificate checks run.
		WatchInterval time.Duration `env:"WATCH_INTERVAL" envDefault:"1m"`
	}

	// LabSessionConfig is how long a lab access grant lasts when the caller names no end (LAB_SESSION_TTL).
	LabSessionConfig struct {
		TTL time.Duration `env:"TTL" envDefault:"24h"`
	}

	InfrastructureConfig struct {
		Postgres PostgresConfig `envPrefix:"POSTGRES_"`
		SMTP     SMTPConfig     `envPrefix:"SMTP_"`
		Storage  StorageConfig  `envPrefix:"STORAGE_"`
		Agent    AgentConfig    `envPrefix:"AGENT_"`
	}

	// AgentConfig bootstraps the first infrastructure agent from the deployment config. Agents live in
	// the database: they are enrolled in the admin, or, when Endpoint and EnrollmentToken are set here and
	// no live agent with that endpoint exists yet, enrolled once at startup with the one-time token. The
	// token is ignored afterwards (a still-set token is logged once). Without any agent the daemon runs
	// fine (catalog, event setup, exercise authoring), but whatever needs to deploy a lab fails with
	// ErrInfrastructureUnavailable.
	AgentConfig struct {
		// Endpoint is the host:port the agent is dialed at: its public name, or, inside the cluster, its
		// Kubernetes Service (laboratory-agent.laboratory-agent.svc:5454).
		Endpoint string `env:"ENDPOINT"`
		// ServerName is the host name the agent's server certificate is verified against (and sent as SNI),
		// e.g. ctl.<domain> while Endpoint is the Service address. Empty means the host of Endpoint. It applies to
		// this agent only; agents added in the admin are verified against the host of their own endpoint.
		ServerName string `env:"SERVER_NAME"`
		// EnrollmentToken is the one-time enrollment token of the agent's tenant (from the cluster
		// administrator's kit).
		EnrollmentToken string `env:"ENROLLMENT_TOKEN"`
		// Name labels the bootstrapped agent in the admin.
		Name string `env:"NAME" envDefault:"default"`
		// CAFile verifies the agent's server certificate; empty means the system roots (a publicly
		// trusted certificate). Needed for self-signed development stands only.
		CAFile string `env:"CA_FILE"`
		// InstanceID is the immutable platform-instance label put on every object this daemon
		// creates in the infrastructure (platform/instance); its Monitoring subscription
		// selects by it, so two platform instances can share one cluster. Never change it for a
		// running deployment.
		InstanceID string `env:"INSTANCE_ID" envDefault:"cybericebox"`
	}

	// TunablesConfig holds the operator-set limits and timings that have no other section. The
	// defaults mirror the values of the deployment env template.
	TunablesConfig struct {
		// EventStandDeployTimeout fails a Lab the agent accepted but never reported ready.
		EventStandDeployTimeout time.Duration `env:"EVENT_STAND_DEPLOY_TIMEOUT" envDefault:"20m"`
		// EventLabRevealTimeout is how long an all_ready task set waits, after it would have opened (the event start,
		// its stage opening or the freeze of its cohort, whichever is last), for every team's lab to be Ready. Then it
		// opens for the teams whose labs are Ready, each stuck team gets the tasks once its own lab is Ready, and the
		// organizers get one alarm naming the stuck teams.
		EventLabRevealTimeout time.Duration `env:"EVENT_LAB_REVEAL_TIMEOUT" envDefault:"5m"`
		// SSEMaxLifetime bounds one event stream; the client reconnects with Last-Event-ID.
		SSEMaxLifetime time.Duration `env:"SSE_MAX_LIFETIME" envDefault:"30m"`
		// LongOperationTimeout is how long a route that works on a whole big file on the server (assembling and
		// promoting a chunked upload, importing an archive) may take: it lifts the server WriteTimeout for that
		// response and bounds the work itself, which runs detached from the client connection.
		LongOperationTimeout time.Duration `env:"LONG_OPERATION_TIMEOUT" envDefault:"15m"`
		// LiveScreenLinkMaxTTL caps «until the event ends» of a live screen link.
		LiveScreenLinkMaxTTL time.Duration `env:"LIVE_SCREEN_LINK_MAX_TTL" envDefault:"1440h"`
		// EventDefaultMaxTeamSize is the team size limit of a new event.
		EventLabSnapshotMode     string `env:"EVENT_LAB_SNAPSHOT_MODE" envDefault:"skip"`
		EventLabMaxActive        int32  `env:"EVENT_LAB_MAX_ACTIVE" envDefault:"0"`
		EventLabRetentionMinutes int32  `env:"EVENT_LAB_RETENTION_MINUTES" envDefault:"60"`
		EventDefaultMaxTeamSize  int32  `env:"EVENT_DEFAULT_MAX_TEAM_SIZE" envDefault:"5"`

		// JobCompletedRetention and JobFailedRetention are how long the job queue keeps finished jobs: the
		// arguments of a notification job hold an address, a name and a link, so they do not stay for days.
		JobCompletedRetention time.Duration `env:"JOB_COMPLETED_RETENTION" envDefault:"1h"`
		JobFailedRetention    time.Duration `env:"JOB_FAILED_RETENTION"    envDefault:"24h"`
		// JobDefaultWorkers is how many jobs of the default queue one replica runs at once (the durable notice
		// and image queues keep their own 2 each).
		JobDefaultWorkers int `env:"JOB_DEFAULT_WORKERS" envDefault:"6"`
		// SMTPAllowedPorts are the ports an organizer may use for an event SMTP server.
		SMTPAllowedPorts []int `env:"SMTP_ALLOWED_PORTS" envDefault:"25,465,587,2525"`

		// The mail send limiter: the longest a worker waits for its turn, how long a message waits
		// when the daily quota is used, how often the delivered count is re-read, the quota window,
		// and the upper bounds an admin may set for the provider limits.
		MailMaxRateWait       time.Duration `env:"MAIL_MAX_RATE_WAIT"       envDefault:"20s"`
		MailQuotaRetryAfter   time.Duration `env:"MAIL_QUOTA_RETRY_AFTER"   envDefault:"10m"`
		MailQuotaRecheck      time.Duration `env:"MAIL_QUOTA_RECHECK"       envDefault:"30s"`
		MailQuotaWindow       time.Duration `env:"MAIL_QUOTA_WINDOW"        envDefault:"24h"`
		MailMaxPerSecondLimit float64       `env:"MAIL_MAX_PER_SECOND_LIMIT" envDefault:"10000"`
		MailDailyQuotaLimit   int           `env:"MAIL_DAILY_QUOTA_LIMIT"   envDefault:"1000000000"`

		// FlagAnswerMaxBytes is the longest answer to a task that is accepted; a longer one is refused before it is stored.
		FlagAnswerMaxBytes int `env:"FLAG_ANSWER_MAX_BYTES" envDefault:"512"`

		// ImageMaxPixels is the most pixels (width times height) an uploaded picture may have.
		ImageMaxPixels int64 `env:"IMAGE_MAX_PIXELS" envDefault:"16000000"`

		// Upload limits, bytes.
		AvatarMaxBytes              int64 `env:"AVATAR_MAX_BYTES"                envDefault:"5242880"`
		EventLogoMaxBytes           int   `env:"EVENT_LOGO_MAX_BYTES"            envDefault:"2097152"`
		EventPreviewPictureMaxBytes int   `env:"EVENT_PREVIEW_PICTURE_MAX_BYTES" envDefault:"5242880"`
		EventContentImageMaxBytes   int   `env:"EVENT_CONTENT_IMAGE_MAX_BYTES"   envDefault:"5242880"`
		LiveLogoMaxBytes            int   `env:"LIVE_LOGO_MAX_BYTES"             envDefault:"1048576"`
		// Participant answer files still waiting for an answer: the uploads of one question, and their bytes per person
		// in one event (256 MiB) and in all events together (512 MiB).
		AnswerFilePendingPerField         int   `env:"ANSWER_FILE_PENDING_PER_FIELD"           envDefault:"5"`
		AnswerFileMaxPendingBytesPerEvent int64 `env:"ANSWER_FILE_MAX_PENDING_BYTES_PER_EVENT" envDefault:"268435456"`
		AnswerFileMaxPendingBytesPerUser  int64 `env:"ANSWER_FILE_MAX_PENDING_BYTES_PER_USER"  envDefault:"536870912"`
		// Email template images: the raw upload, the processed image, its width and the decoded pixels.
		EmailImageUploadMaxBytes int `env:"EMAIL_IMAGE_UPLOAD_MAX_BYTES" envDefault:"10485760"`
		EmailImageMaxBytes       int `env:"EMAIL_IMAGE_MAX_BYTES"        envDefault:"307200"`
		EmailImageMaxWidth       int `env:"EMAIL_IMAGE_MAX_WIDTH"        envDefault:"1200"`
		EmailImageMaxPixels      int `env:"EMAIL_IMAGE_MAX_PIXELS"       envDefault:"24000000"`
	}

	// StorageConfig holds the S3/MinIO object store used for user avatars.
	// Empty Endpoint disables storage (avatar upload/serve becomes unavailable).
	StorageConfig struct {
		Endpoint  string `env:"ENDPOINT"`
		AccessKey string `env:"ACCESS_KEY"`
		SecretKey string `env:"SECRET_KEY"`
		Bucket    string `env:"BUCKET"     envDefault:"cybericebox"`
		Region    string `env:"REGION"     envDefault:"us-east-1"`
		UseSSL    bool   `env:"USE_SSL"    envDefault:"false"`
	}

	SMTPConfig struct {
		Host        string `env:"HOST"`
		Port        int    `env:"PORT"           envDefault:"587"`
		Username    string `env:"USERNAME"`
		Password    string `env:"PASSWORD"`
		SenderName  string `env:"SENDER_NAME"`
		SenderEmail string `env:"SENDER_EMAIL"`
		// ReplyToName and ReplyToEmail are the Reply-To of the env provider, like the Reply-To of a provider saved
		// in the admin mail settings; empty (the default) falls back to SUPPORT_EMAIL.
		ReplyToName  string `env:"REPLY_TO_NAME"`
		ReplyToEmail string `env:"REPLY_TO_EMAIL"`
		// MaxPerSecond and DailyQuota are the provider send limits of the env
		// transport (Amazon SES: Sending quota); 0 = no limit.
		MaxPerSecond float64 `env:"MAX_PER_SECOND"`
		// Insecure lets the env transport go on without TLS when the server does not offer STARTTLS (a
		// development mail catcher). Never set it for a real provider: credentials would travel in the clear.
		Insecure   bool `env:"INSECURE"`
		DailyQuota int  `env:"DAILY_QUOTA"`
	}

	PostgresConfig struct {
		Host string `env:"HOST"     envDefault:"localhost"`
		Port string `env:"PORT"     envDefault:"5432"`
		User string `env:"USER"     envDefault:"postgres"`
		// Password has no default: a database with a well-known password is not a default to ship.
		Password string `env:"PASSWORD,required"`
		Database string `env:"DB"       envDefault:"cybericebox"`
		// SSLMode defaults to verify-full: the connection is encrypted and the server's certificate and name are
		// checked. An operator that talks to a database on a trusted local network sets another mode (disable
		// for a development database). The database name defaults to the one the deploy creates (cybericebox).
		SSLMode string `env:"SSL_MODE" envDefault:"verify-full"`
		// MaxConns sizes the pool requests and use cases share. A statement waits at most AcquireTimeout for a
		// free connection, then the request is answered 503 (Retry-After) instead of queueing until the client
		// gives up. Connections are replaced after MaxConnLifetime and closed after MaxConnIdleTime unused.
		MaxConns        int           `env:"MAX_CONNS"          envDefault:"24"`
		AcquireTimeout  time.Duration `env:"ACQUIRE_TIMEOUT"    envDefault:"3s"`
		MaxConnLifetime time.Duration `env:"MAX_CONN_LIFETIME"  envDefault:"30m"`
		MaxConnIdleTime time.Duration `env:"MAX_CONN_IDLE_TIME" envDefault:"5m"`
		// JobMaxConns sizes the separate pool of the job queue and the session revocation poll, so neither can
		// be starved by requests or starve them.
		JobMaxConns    int    `env:"JOB_MAX_CONNS" envDefault:"8"`
		MigrationsPath string // derived in populateForAllConfig
	}

	AuthConfig struct {
		Hosts HostsConfig `                                            envPrefix:""`
		// SupportEmail is the default Reply-To of all mail and the contact in the mail footer.
		SupportEmail string `env:"SUPPORT_EMAIL,required"`
		// MainSiteURL (MAIN_SITE_URL, optional) is the address of the installation's own public site. Set: mail footers use
		// it as {site_url}. Empty: the ID site is used where mail needs a site address. Nothing else follows from it
		// (no origin, cookie or redirect), see Hosts.Root for the root domain.
		MainSiteURL string `env:"MAIN_SITE_URL"`
		// TermsURL (TERMS_URL) and PrivacyURL (PRIVACY_URL), optional, are the installation's Terms and Privacy Policy.
		// Empty means the document does not exist: it is not linked and not required on account creation.
		TermsURL   string `env:"TERMS_URL"`
		PrivacyURL string `env:"PRIVACY_URL"`
		// TokenSignature (JWT_TOKEN_SIGNATURE) is deprecated: the signature of the setup links now comes from the master key
		// (purpose jwt-setup, see SetupTokenKeys). Set next to a master key it only verifies the links already mailed, and
		// can be removed once SETUP_TOKEN_TTL has passed. Without a master key it is the one signing value, as before.
		TokenSignature string `env:"JWT_TOKEN_SIGNATURE"`
		// SetupTokenKeys are the signing keys of the setup links, current first, settled by ResolveKeys.
		SetupTokenKeys []secret.SigningKey
		// SetupTokenTTL is the life of a setup link (account setup and invitations).
		SetupTokenTTL time.Duration `env:"SETUP_TOKEN_TTL" envDefault:"168h"`
		// SessionIdleTTL is the life of a session cookie after it was issued: a cookie in use is re-issued, so the
		// session ends this long after the last request. SessionAbsoluteTTL ends it this long after sign-in however
		// busy it is. A stolen cookie therefore cannot be kept alive for ever by using it.
		SessionIdleTTL     time.Duration `env:"SESSION_IDLE_TTL"     envDefault:"12h"`
		SessionAbsoluteTTL time.Duration `env:"SESSION_ABSOLUTE_TTL" envDefault:"168h"`
		// SessionEncryptionKey seals the session cookie (AES-256-GCM): one 64-hex-char key, or a keyring of
		// id:hex entries whose first key seals and every key opens (rotation without signing everyone out). Secret.
		SessionEncryptionKey string `env:"SESSION_ENCRYPTION_KEY"`
		// SessionEncryptionKeyDir (SESSION_ENCRYPTION_KEY_DIR) is the same keyring read from a directory (one <id>.key
		// file per key and a CURRENT file naming the sealing key); it wins over SESSION_ENCRYPTION_KEY.
		SessionEncryptionKeyDir string `env:"SESSION_ENCRYPTION_KEY_DIR"`
		// SessionEncryptionSeal (SESSION_ENCRYPTION_SEAL) is "derived" (default with a master key: the key derived from
		// SECRETS_MASTER_KEY seals, the explicit key above only opens) or "explicit" (the explicit key seals).
		SessionEncryptionSeal string `env:"SESSION_ENCRYPTION_SEAL"`
		// RenderSecret is shared with the event-frontend server, the only caller of /api/render/*. Secret.
		RenderSecret string `env:"RENDER_SECRET"`
		// RenderSecretNext (RENDER_SECRET_NEXT) is a second value of the render secret that is accepted too: rotation puts
		// the new value here, switches the event frontend, then moves it to RENDER_SECRET and clears this one. Empty: off.
		RenderSecretNext string `env:"RENDER_SECRET_NEXT"`
		// SessionRevocationStaleAfter is how long the poll of the revoked-session list may keep failing before the
		// replica refuses signed-in requests rather than trust a stale list.
		SessionRevocationStaleAfter time.Duration `env:"SESSION_REVOCATION_STALE_AFTER" envDefault:"30s"`
		// SessionMaxPerUser is how many sessions one account keeps at once; signing in over the cap
		// ends the oldest. 0 means no cap.
		SessionMaxPerUser int `env:"SESSION_MAX_PER_USER" envDefault:"10"`
		// SignupSetupTokenTTL is the life of the setup link mailed to someone who signed up (or came
		// through Google) by themselves; invitations keep SetupTokenTTL.
		SignupSetupTokenTTL time.Duration   `env:"SIGNUP_SETUP_TOKEN_TTL" envDefault:"24h"`
		TemporalCodeTTL     time.Duration   `env:"TEMPORAL_CODE_TTL"   envDefault:"1h"`
		SuperAdminEmail     string          `env:"SUPER_ADMIN_EMAIL"`
		OAuth               OAuthConfig     `                                            envPrefix:""`
		Captcha             CaptchaConfig   `                                            envPrefix:"CAPTCHA_"`
		Recaptcha           RecaptchaConfig `                                            envPrefix:"RECAPTCHA_"`
		Turnstile           TurnstileConfig `                                            envPrefix:"TURNSTILE_"`
		Password            PasswordConfig  `                                            envPrefix:"PASSWORD_"`
		// Authz are the switches of the access-control rollout (AUTHZ_*).
		Authz AuthzConfig `envPrefix:"AUTHZ_"`
	}

	// PasswordConfig is the password complexity policy enforced on
	// registration / password change and published at GET /api/auth/password/policy.
	// MaxLength defaults to 72 — bcrypt ignores bytes beyond that.
	PasswordConfig struct {
		MinLength            int `env:"MIN_LENGTH"             envDefault:"8"`
		MaxLength            int `env:"MAX_LENGTH"             envDefault:"72"`
		MinCapitalLetters    int `env:"MIN_CAPITAL_LETTERS"    envDefault:"1"`
		MinSmallLetters      int `env:"MIN_SMALL_LETTERS"      envDefault:"1"`
		MinDigits            int `env:"MIN_DIGITS"             envDefault:"1"`
		MinSpecialCharacters int `env:"MIN_SPECIAL_CHARACTERS" envDefault:"0"`
	}

	// AuthzConfig switches parts of the access-control model on one at a time (access-control plan, "Flags"). Every
	// switch is off by default: nothing changes until it is turned on, and turning it off again loses no data.
	AuthzConfig struct {
		// Mode (AUTHZ_MODE) says which check decides a route: "gate" (the default; today's role gate decides), "compare"
		// (the gate decides and the key check runs beside it, every disagreement is logged and counted) or "keys" (the
		// key check decides). Read at start, so an environment switches without a rebuild.
		Mode string `env:"MODE" envDefault:"gate"`
		// StepUpRequired (AUTHZ_STEP_UP_REQUIRED): grant, role, group and owner changes need a step-up made on the
		// session in the last 5 minutes (protection.RequireStepUp). Off: those routes do not ask for one.
		StepUpRequired bool `env:"STEP_UP_REQUIRED" envDefault:"false"`
		// SecondFactorRequired (AUTHZ_SECOND_FACTOR_REQUIRED): keys with the second_factor flag are effective only for a
		// person with a second factor (a passkey or an authenticator app). Read by the access evaluator; off until the
		// holders were notified and enrolled.
		SecondFactorRequired bool `env:"SECOND_FACTOR_REQUIRED" envDefault:"false"`
	}

	// OAuthConfig keeps the historical flat env names (GOOGLE_CLIENT_ID,
	// OAUTH_STATE_SIGNATURE) — the Google prefix is provider-level, not nested
	// under OAUTH_, so deployments keep working.
	OAuthConfig struct {
		Google              OAuthProviderConfig `envPrefix:"GOOGLE_"`
		RedirectURLTemplate string              // derived from Domain in MustGetConfig
		// StateSignature (OAUTH_STATE_SIGNATURE) is deprecated: the state is now signed with a key derived from the master
		// key (purpose oauth-state, see StateKeys). Set next to a master key it only verifies states already issued;
		// without a master key it is the one signing value, as before.
		StateSignature string `                    env:"OAUTH_STATE_SIGNATURE"`
		// StateKeys are the signing keys of the Google sign-in state, current first, settled by ResolveKeys.
		StateKeys []secret.SigningKey
		StateTTL  time.Duration `                    env:"OAUTH_STATE_TTL"       envDefault:"15m"`
	}

	OAuthProviderConfig struct {
		ClientID     string `env:"CLIENT_ID"`
		ClientSecret string `env:"SECRET"`
	}

	// CaptchaConfig picks the one bot check of the whole platform: the sign-in, sign-up and password-reset
	// forms use it. CAPTCHA_PROVIDER is turnstile | recaptcha | none (none is local
	// development and tests only).
	CaptchaConfig struct {
		Provider string `env:"PROVIDER" envDefault:"recaptcha"`
	}

	// TurnstileConfig is the Cloudflare Turnstile secret; the site key lives in the frontends.
	TurnstileConfig struct {
		Secret string `env:"SECRET"`
	}

	RecaptchaConfig struct {
		SecretKey string  `env:"SECRET"`
		SiteKey   string  `env:"SITE_KEY"`
		ProjectID string  `env:"PROJECT"`
		APIKey    string  `env:"API_KEY"`
		Score     float32 `env:"SCORE"    envDefault:"0.5"`
	}

	HTTPControllerConfig struct {
		Server            HTTPServerConfig `envPrefix:"HTTP_SERVER_"`
		EnableSwaggerDocs bool
		// HealthBind is the address the optional health listener and the optional internal listener bind to
		// (HEALTH_BIND); the deploy sets it to the pod IP.
		HealthBind string `env:"HEALTH_BIND" envDefault:"0.0.0.0"`
		// MaxBodyBytes caps every request body; an upload route states its own larger cap.
		MaxBodyBytes int64 `env:"MAX_REQUEST_BODY_BYTES" envDefault:"10485760"`
		// ClientIPTrust (CLIENT_IP_TRUST) lists the rules "who -> header" that say when a forwarding header gives the
		// client address: see clientaddr.Parse. Empty means clientaddr.DefaultTrust (a verified client certificate
		// -> CF-Connecting-IP), applied by clientaddr.Parse; "none" trusts no header.
		ClientIPTrust string `env:"CLIENT_IP_TRUST"`
	}

	HTTPServerConfig struct {
		Host string `env:"HOST" envDefault:"0.0.0.0"`
		// Port is the plain-HTTP listener (HTTP_SERVER_PORT). Unset it is off when TLS is on (TLS only) and 8080
		// otherwise; set but empty turns it off. The default is applied in populateForAllConfig: the env tag
		// cannot tell unset from empty.
		Port         string        `env:"PORT"`
		ReadTimeout  time.Duration `env:"READ_TIMEOUT"  envDefault:"10s"`
		WriteTimeout time.Duration `env:"WRITE_TIMEOUT" envDefault:"10s"`
		// IdleTimeout keeps an idle keep-alive connection open (IDLE_TIMEOUT). Unset, Go falls back to ReadTimeout and
		// closes Cloudflare's origin connection after every 10 s pause; the next request then waits for a new one.
		// Keep it under the load balancer's 350 s TCP idle timeout.
		IdleTimeout        time.Duration `env:"IDLE_TIMEOUT" envDefault:"300s"`
		MaxHeaderMegabytes int           `env:"MAX_HEADER_MB" envDefault:"1"`
		// HTTPSPort is the TLS listener (default 8443); it runs only when TLS.CertFile and TLS.KeyFile are both set.
		HTTPSPort string              `env:"HTTPS_PORT" envDefault:"8443"`
		TLS       HTTPServerTLSConfig `                  envPrefix:"TLS_"`
		// HealthPort, when set, opens an extra plain-HTTP listener on HEALTH_BIND that serves only the health
		// route (kubelet probes cannot present a client certificate). The image sets it to 8081; empty is off.
		HealthPort string `env:"HEALTH_PORT"`
		// InternalPort, when set, opens a second plain-HTTP listener on HEALTH_BIND with the same API handler for
		// in-cluster callers (the event-frontend server rendering). Empty (default) is off.
		InternalPort string `env:"INTERNAL_PORT"`
		// HTTP3 is the optional HTTP/3 (QUIC, UDP) listener next to the HTTPS one (HTTP_SERVER_HTTP3_*).
		HTTP3 HTTP3Config `envPrefix:"HTTP3_"`
		// Entry is the optional transparent proxy by server name (HTTP_SERVER_ENTRY_*); off by default.
		Entry EntryConfig `envPrefix:"ENTRY_"`
	}

	// EntryConfig is the optional transparent proxy by TLS server name (HTTP_SERVER_ENTRY_*) for the platform's own
	// frontends: the backend owns the public HTTPS port, terminates TLS for its own API host and passes the TLS
	// stream of a frontend host, untouched, to the address set here for that host's class. Each value is host:port
	// of the frontend service. A class left empty is not served: its host gets a TLS alert. All empty (the
	// default) is off and the backend is the only thing on the port. The host names are never set here: they derive
	// from DOMAIN (main = DOMAIN, id, admin, exercises, and one label under DOMAIN for an event site).
	EntryConfig struct {
		Main      string `env:"MAIN"`
		ID        string `env:"ID"`
		Admin     string `env:"ADMIN"`
		Exercises string `env:"EXERCISES"`
		Event     string `env:"EVENT"`
	}

	// HTTP3Config is the HTTP/3 listener: it serves the same handler with the same certificate as the HTTPS
	// listener, so it needs TLS. The TCP responses then carry Alt-Svc.
	HTTP3Config struct {
		Enabled bool `env:"ENABLED"`
		// Port is the UDP port the daemon listens on; empty is the HTTPS port.
		Port string `env:"PORT"`
		// AdvertisedPort is the UDP port clients are told in Alt-Svc: the one outside the load balancer, which
		// can differ from the pod port.
		AdvertisedPort string `env:"ADVERTISED_PORT" envDefault:"443"`
	}

	// HTTPServerTLSConfig is the optional TLS of the HTTP server (HTTP_SERVER_TLS_*): on only when the
	// certificate and the key are both set. Unset, they default to DefaultTLSCertFile and DefaultTLSKeyFile
	// when both files exist, and the client CA to DefaultClientCAFile when that file exists (client
	// certificates are then required): a container with the secrets mounted at the standard paths needs no
	// setting at all.
	HTTPServerTLSConfig struct {
		CertFile string `env:"CERT_FILE"`
		KeyFile  string `env:"KEY_FILE"`
		// MinVersion is the lowest protocol version: "1.2" or "1.3".
		MinVersion string `env:"MIN_VERSION" envDefault:"1.2"`
		// ClientCAFile is the PEM bundle of the roots (and intermediates) that signed the client certificates.
		ClientCAFile string `env:"CLIENT_CA_FILE"`
		// ClientAuth: "off", "optional" (verify a presented certificate) or "require" (refuse without a valid one).
		ClientAuth string `env:"CLIENT_AUTH" envDefault:"off"`
	}

	// MediaConfig bounds uploads and schedules unreferenced-file GC for the
	// media subsystem (exercise attachments).
	MediaConfig struct {
		// MaxUploadBytes is the limit of one file (MEDIA_MAX_UPLOAD_BYTES). It is not bound by the request body
		// limit: a file larger than one chunk goes up in chunks through the API.
		MaxUploadBytes int64 `env:"MAX_UPLOAD_BYTES" envDefault:"536870912"` // 512 MiB
		// UploadChunkBytes is the size of a chunk of a resumable upload, and the most a single-request upload may
		// carry. At most 50 MiB: the edge limits a request body to 100 MB.
		UploadChunkBytes int64 `env:"UPLOAD_CHUNK_BYTES" envDefault:"52428800"` // 50 MiB
		// UploadTTL is how long an unfinished upload waits for its next chunk before it is dropped.
		UploadTTL time.Duration `env:"UPLOAD_TTL"       envDefault:"24h"`
		GCGrace   time.Duration `env:"GC_GRACE"         envDefault:"24h"`
	}

	// FilesConfig is the key that wraps the per-file keys of the objects in the files bucket. The files themselves are
	// sealed with a random key of their own; this key only wraps those keys, which sit in the database.
	FilesConfig struct {
		SecretsKey string `env:"SECRETS_KEY"` // 64 hex chars → AES-256
		// SecretsKeyDir (FILES_SECRETS_KEY_DIR) is the keyring read from a directory instead; it wins over the key above.
		SecretsKeyDir string `env:"SECRETS_KEY_DIR"`
		// SecretsSeal (FILES_SECRETS_SEAL) is "derived" (default with a master key) or "explicit": see SessionEncryptionSeal.
		SecretsSeal string `env:"SECRETS_SEAL"`
	}

	// VPNConfig seals the stored VPN client configs (participants' and test deploys'
	// keys). Empty key disables VPN config storage; an invalid one is fatal.
	VPNConfig struct {
		SecretsKey string `env:"SECRETS_KEY"` // 64 hex chars → AES-256
		// SecretsKeyDir (VPN_SECRETS_KEY_DIR) is the keyring read from a directory instead; it wins over the key above.
		SecretsKeyDir string `env:"SECRETS_KEY_DIR"`
		// SecretsSeal (…_SECRETS_SEAL) is "derived" (default with a master key) or "explicit": see SessionEncryptionSeal.
		SecretsSeal string `env:"SECRETS_SEAL"`
	}

	// KeysConfig is how the daemon treats the keys of the sealed data (see the key directories above).
	KeysConfig struct {
		// SecretsMasterKey (SECRETS_MASTER_KEY) is the one key of the platform: one 64-hex-char key, or a keyring of
		// id:hex master versions whose first one is current. The key of each purpose (platform, vpn, exercise, session, files)
		// is derived from it with HKDF-SHA256. The per-purpose variables stay as the way to load keys sealed before the
		// master key existed, or to override one purpose. Secret.
		SecretsMasterKey string `env:"SECRETS_MASTER_KEY"`
		// SecretsMasterKeyDir (SECRETS_MASTER_KEY_DIR) is the master keyring read from a directory (one <id>.key file
		// per master version and a CURRENT file); it wins over SECRETS_MASTER_KEY.
		SecretsMasterKeyDir string `env:"SECRETS_MASTER_KEY_DIR"`
		// SecretsGuard (SECRETS_GUARD) is what start-up does when stored ciphertext names a key that is not loaded, or
		// belongs to a family with no key: "warn" logs an error and starts (default), "refuse" stops the start, "off"
		// skips the check. A lost key is otherwise silent: a registry token reads as not set, an agent is skipped.
		SecretsGuard string `env:"SECRETS_GUARD" envDefault:"warn"`
	}

	// PlatformConfig seals platform-level settings secrets (SMTP/mail passwords and
	// the like). Empty key disables them; an invalid one is fatal.
	PlatformConfig struct {
		SecretsKey string `env:"SECRETS_KEY"` // 64 hex chars → AES-256
		// SecretsKeyDir (PLATFORM_SECRETS_KEY_DIR) is the keyring read from a directory instead; it wins over the key above.
		SecretsKeyDir string `env:"SECRETS_KEY_DIR"`
		// SecretsSeal (…_SECRETS_SEAL) is "derived" (default with a master key) or "explicit": see SessionEncryptionSeal.
		SecretsSeal string `env:"SECRETS_SEAL"`
	}

	// ResourcesConfig is the platform's device resources model (RESOURCES_*): a device is one of the preset sizes,
	// there is no custom size.
	ResourcesConfig struct {
		// Presets are the allowed device sizes as id=memory (Kubernetes quantities) separated by commas; the ids are
		// translated by the frontends. Memory is binary and is the packing dimension, every size divides the next
		// larger one. The CPU of a size follows from its memory (1000m per 4Gi, rounded down); it is not configured.
		Presets string `env:"PRESETS" envDefault:"nano=32Mi,micro=64Mi,small=128Mi,standard=256Mi,medium=512Mi,large=1Gi,xlarge=2Gi,max=4Gi"`
		// DefaultPreset is the size of a device that picked none.
		DefaultPreset string `env:"DEFAULT_PRESET" envDefault:"micro"`
		// FramePreset is the largest size a device gets without approval; an agent whose device maximum is below
		// it does not meet the platform requirements.
		FramePreset string `env:"FRAME_PRESET" envDefault:"large"`
		// CeilingPreset is the largest size an approved elevation may give a device.
		CeilingPreset string `env:"CEILING_PRESET" envDefault:"max"`
	}

	// CalendarConfig is the resource calendar (CALENDAR_*): how an event reservation is sized and windowed, and
	// when an agent counts as connected.
	CalendarConfig struct {
		// BufferPercent is an optional buffer added to the size of an event reservation (the plan x teams). It is 0 by default:
		// the 15% packing reserve belongs to the agent, which hides it from the platform.
		BufferPercent int `env:"BUFFER_PERCENT" envDefault:"0"`
		// TailGap is the gap kept after the event end, so events never run back to back on the same
		// resources; the platform admin may set more for one event, never less.
		TailGap time.Duration `env:"TAIL_GAP" envDefault:"1h"`
		// LeadMargin is added before the stand deploy lead: the capacity must be connected that much earlier.
		LeadMargin time.Duration `env:"LEAD_MARGIN" envDefault:"30m"`
		// SearchHorizon is how far ahead the nearest free window of a test laboratory is looked for.
		SearchHorizon time.Duration `env:"SEARCH_HORIZON" envDefault:"168h"`
		// AgentFresh is how recent the capacity read of an agent must be for it to count as connected (agents
		// are read at least every 5 minutes).
		AgentFresh time.Duration `env:"AGENT_FRESH" envDefault:"15m"`
	}

	// ExerciseConfig holds catalog secret handling and flag generation policy.
	// Empty key disables exercise secret env vars (saving one yields a 409).
	ExerciseConfig struct {
		SecretsKey string `env:"SECRETS_KEY"` // 64 hex chars → AES-256
		// SecretsKeyDir (EXERCISE_SECRETS_KEY_DIR) is the keyring read from a directory instead; it wins over the key above.
		SecretsKeyDir string `env:"SECRETS_KEY_DIR"`
		// SecretsSeal (EXERCISE_SECRETS_SEAL) is "derived" (default with a master key) or "explicit".
		SecretsSeal     string `env:"SECRETS_SEAL"`
		FlagRandomBytes int    `env:"FLAG_RANDOM_BYTES" envDefault:"20"`
		FlagWarningBits int    `env:"FLAG_WARNING_BITS" envDefault:"20"`
		// MaxActiveTestDeploys is how many test labs one user may run at the same time.
		MaxActiveTestDeploys int `env:"MAX_ACTIVE_TEST_DEPLOYS" envDefault:"3"`
		// StandDeployBudget caps the Lab deploy calls the stand engine sends to the agent per event and
		// pass (a pass runs every 10 seconds). It only protects the agent API from a burst: the launch
		// pacing (order, waves, image preparation) is done by the Laboratory operator, which queues the
		// Labs, so the backend hands them over quickly.
		StandDeployBudget int `env:"STAND_DEPLOY_BUDGET" envDefault:"200"`
		// StandPrewarmLead is how long before an event's stand deploy time its images are fetched
		// into the platform image cache (the agent's PrewarmImages); 0 turns it off. With the
		// default 30 minutes deploy lead the images are warmed an hour before the start.
		StandPrewarmLead time.Duration `env:"STAND_PREWARM_LEAD" envDefault:"30m"`
		// StandPrewarmWait is the longest an event's initial stand deploy waits for the prewarm of its images to settle (all
		// done, or failed): the deploy then goes on anyway and says so in the log. 0: the deploy never waits. The wait counts
		// from the deploy time, ends at the event start, and does not apply when there is no image cache to warm.
		StandPrewarmWait time.Duration `env:"STAND_PREWARM_WAIT" envDefault:"10m"`
		// LabSweepInterval is how often the backend looks for stand and test lab groups whose event,
		// team or test deploy is gone, and deletes them; LabSweepGrace is how old a group must be
		// before it is judged (so a deploy that is still creating its group is never raced).
		LabSweepInterval time.Duration `env:"LAB_SWEEP_INTERVAL" envDefault:"30s"`
		LabSweepGrace    time.Duration `env:"LAB_SWEEP_GRACE"    envDefault:"15m"`
		// TestDeployTTL is the lease of a catalog author's test lab; extending it never goes past
		// TestDeployTTLMax counted from the start. Both are defaults: leases saved in the platform
		// panel override them.
		TestDeployTTL    time.Duration `env:"TEST_DEPLOY_TTL"     envDefault:"2h"`
		TestDeployTTLMax time.Duration `env:"TEST_DEPLOY_TTL_MAX" envDefault:"8h"`
	}
)

// FlagRateLimitConfig bounds flag submissions in sliding windows: per team
// and challenge (also the moderators board check) and per team overall.
type FlagRateLimitConfig struct {
	ChallengeAttempts int32         `env:"CHALLENGE_ATTEMPTS" envDefault:"5"`
	ChallengeWindow   time.Duration `env:"CHALLENGE_WINDOW"   envDefault:"30s"`
	TeamAttempts      int32         `env:"TEAM_ATTEMPTS"      envDefault:"20"`
	TeamWindow        time.Duration `env:"TEAM_WINDOW"        envDefault:"1m"`
}

// LimitsConfig holds the abuse limits that are not flag submissions. No limit
// is keyed on a client address (a whole on-site event sits behind one router):
// they count per account, per recipient, per screen link or per event. Nothing
// here limits what an organizer or admin sends.
type LimitsConfig struct {
	// SignInMaxFailures wrong passwords for one account (or one signed-in user's
	// password checks) within SignInFailureWindow lock it for SignInLockBase,
	// doubling up to SignInLockMax.
	SignInMaxFailures   int           `env:"SIGN_IN_MAX_FAILURES"   envDefault:"5"`
	SignInFailureWindow time.Duration `env:"SIGN_IN_FAILURE_WINDOW" envDefault:"15m"`
	SignInLockBase      time.Duration `env:"SIGN_IN_LOCK_BASE"      envDefault:"1m"`
	SignInLockMax       time.Duration `env:"SIGN_IN_LOCK_MAX"       envDefault:"15m"`
	// AccountMailGap is the least time between two requests of account mail
	// (sign-up confirmation, password reset, email change, and their resends) for one address;
	// AccountMailPerHour caps them per hour, all kinds together.
	AccountMailGap     time.Duration `env:"ACCOUNT_MAIL_GAP"      envDefault:"1m"`
	AccountMailPerHour int           `env:"ACCOUNT_MAIL_PER_HOUR" envDefault:"5"`
	// EmailChangesPerHour bounds the email-change mails one account can cause.
	EmailChangesPerHour int `env:"EMAIL_CHANGES_PER_HOUR" envDefault:"5"`
	// AccountActions requests per AccountActionsWindow of one signed-in user on
	// the password-change and email-change routes.
	AccountActions       int           `env:"ACCOUNT_ACTIONS"        envDefault:"20"`
	AccountActionsWindow time.Duration `env:"ACCOUNT_ACTIONS_WINDOW" envDefault:"10m"`
	// Open live streams: per signed-in account, per screen link, for all
	// anonymous readers of one event together, and the staff journals.
	StreamsPerUser           int `env:"STREAMS_PER_USER"            envDefault:"8"`
	StreamsPerScreen         int `env:"STREAMS_PER_SCREEN"          envDefault:"10"`
	StreamsAnonymousPerEvent int `env:"STREAMS_ANONYMOUS_PER_EVENT" envDefault:"500"`
	AttemptStreamsPerUser    int `env:"ATTEMPT_STREAMS_PER_USER"    envDefault:"6"`
	ErrorStreamsPerUser      int `env:"ERROR_STREAMS_PER_USER"      envDefault:"3"`
	// LiveScreenPerMinute requests per minute of one screen link, shared by
	// every screen opened with it (about 10 screens at the fastest refresh).
	LiveScreenPerMinute int `env:"LIVE_SCREEN_PER_MINUTE" envDefault:"600"`
}

func (c LimitsConfig) Validate() error {
	for name, v := range map[string]int{
		"LIMIT_SIGN_IN_MAX_FAILURES": c.SignInMaxFailures, "LIMIT_ACCOUNT_MAIL_PER_HOUR": c.AccountMailPerHour,
		"LIMIT_EMAIL_CHANGES_PER_HOUR": c.EmailChangesPerHour, "LIMIT_ACCOUNT_ACTIONS": c.AccountActions,
		"LIMIT_STREAMS_PER_USER":   c.StreamsPerUser,
		"LIMIT_STREAMS_PER_SCREEN": c.StreamsPerScreen, "LIMIT_STREAMS_ANONYMOUS_PER_EVENT": c.StreamsAnonymousPerEvent,
		"LIMIT_ATTEMPT_STREAMS_PER_USER": c.AttemptStreamsPerUser, "LIMIT_ERROR_STREAMS_PER_USER": c.ErrorStreamsPerUser,
		"LIMIT_LIVE_SCREEN_PER_MINUTE": c.LiveScreenPerMinute,
	} {
		if v < 1 {
			return fmt.Errorf("limits: %s must be at least 1", name)
		}
	}
	for name, v := range map[string]time.Duration{
		"LIMIT_SIGN_IN_FAILURE_WINDOW": c.SignInFailureWindow, "LIMIT_SIGN_IN_LOCK_BASE": c.SignInLockBase,
		"LIMIT_SIGN_IN_LOCK_MAX": c.SignInLockMax, "LIMIT_ACCOUNT_MAIL_GAP": c.AccountMailGap,
		"LIMIT_ACCOUNT_ACTIONS_WINDOW": c.AccountActionsWindow,
	} {
		if v < time.Second {
			return fmt.Errorf("limits: %s must be at least 1s", name)
		}
	}
	return nil
}

// RateLimitConfig is the general request limiter, a token bucket: a steady rate per minute plus a burst.
// Every signed-in user has a bucket of their own. Requests without a session share two buckets (never per
// client address: an on-site event sits behind one router): ANON for the routes usable without a session
// (public reads, sign-in) and CLOSED for the routes that need one and for unknown paths, so a flood of
// cookie-less 401s cannot drain the budget the public readers share. In memory, per replica.
type RateLimitConfig struct {
	UserPerMinute   int `env:"USER_PER_MINUTE"   envDefault:"1200"`
	UserBurst       int `env:"USER_BURST"        envDefault:"600"`
	AnonPerMinute   int `env:"ANON_PER_MINUTE"   envDefault:"6000"`
	AnonBurst       int `env:"ANON_BURST"        envDefault:"1500"`
	ClosedPerMinute int `env:"CLOSED_PER_MINUTE" envDefault:"3000"`
	ClosedBurst     int `env:"CLOSED_BURST"      envDefault:"600"`
}

func (c RateLimitConfig) Validate() error {
	if c.UserPerMinute < 1 || c.UserBurst < 1 || c.AnonPerMinute < 1 || c.AnonBurst < 1 ||
		c.ClosedPerMinute < 1 || c.ClosedBurst < 1 {
		return errors.New(
			"rate limit: RATE_LIMIT_{USER,ANON,CLOSED}_{PER_MINUTE,BURST} must be at least 1",
		)
	}
	return nil
}

// InflightConfig bounds the requests one replica serves at once, so a flood is answered with a fast 503
// instead of piling up on the database. Four separate caps: general requests (a request waits up to Wait
// for a slot), live streams (refused at once), uploads/downloads/exports (wait like general ones) and public
// media (wait up to SubcapWait). Inside the general cap, anonymous requests hold at most AnonShare percent of
// it and one session at most PerSession requests at once (the internal listener is exempt from both); a
// request waits up to SubcapWait for those. 0 turns that cap off. /api/health is never limited. In memory,
// per replica.
type InflightConfig struct {
	Max          int           `env:"MAX"           envDefault:"64"`
	Wait         time.Duration `env:"WAIT"          envDefault:"50ms"`
	StreamsMax   int           `env:"STREAMS_MAX"   envDefault:"200"`
	TransfersMax int           `env:"TRANSFERS_MAX" envDefault:"32"`
	MediaMax     int           `env:"MEDIA_MAX"     envDefault:"64"`
	AnonShare    int           `env:"ANON_SHARE"    envDefault:"25"`
	PerSession   int           `env:"PER_SESSION"   envDefault:"8"`
	SubcapWait   time.Duration `env:"SUBCAP_WAIT"   envDefault:"1s"`
}

// maxSubcapWait is the longest HTTP_INFLIGHT_SUBCAP_WAIT.
const maxSubcapWait = 5 * time.Second

func (c InflightConfig) Validate() error {
	if c.Max < 0 || c.StreamsMax < 0 || c.TransfersMax < 0 || c.MediaMax < 0 || c.PerSession < 0 {
		return errors.New(
			"in-flight limit: HTTP_INFLIGHT_{MAX,STREAMS_MAX,TRANSFERS_MAX,MEDIA_MAX,PER_SESSION} " +
				"must not be negative",
		)
	}
	if c.AnonShare < 0 || c.AnonShare > 100 {
		return errors.New("in-flight limit: HTTP_INFLIGHT_ANON_SHARE must be between 0 and 100")
	}
	if c.Wait < 0 || c.Wait > time.Second {
		return errors.New("in-flight limit: HTTP_INFLIGHT_WAIT must be between 0 and 1s")
	}
	if c.SubcapWait < 0 || c.SubcapWait > maxSubcapWait {
		return errors.New("in-flight limit: HTTP_INFLIGHT_SUBCAP_WAIT must be between 0 and 5s")
	}
	return nil
}

// RetentionConfig holds the data retention periods of the Privacy Policy. They are
// defaults: periods saved in the platform panel override them on the next purge pass.
// The env defaults are the published periods; change them only together with the
// policy text.
type RetentionConfig struct {
	SessionAfterExpiry       time.Duration `env:"SESSION_AFTER_EXPIRY"         envDefault:"2160h"`  // 90 days
	LabTelemetry             time.Duration `env:"LAB_TELEMETRY"                envDefault:"8760h"`  // 365 days
	LabTelemetryParticipants time.Duration `env:"LAB_TELEMETRY_PARTICIPANTS"   envDefault:"2160h"`  // 90 days
	DeliveryLog              time.Duration `env:"DELIVERY_LOG"                 envDefault:"4320h"`  // 180 days
	FormAnswersAfterEventEnd time.Duration `env:"FORM_ANSWERS_AFTER_EVENT_END" envDefault:"8760h"`  // 365 days
	InactiveAccount          time.Duration `env:"INACTIVE_ACCOUNT"             envDefault:"26280h"` // 3 x 365 days
	InactivityGrace          time.Duration `env:"INACTIVITY_GRACE"             envDefault:"720h"`   // 30 days
	ExpiredInvitation        time.Duration `env:"EXPIRED_INVITATION"           envDefault:"168h"`   // 7 days
	PendingAccount           time.Duration `env:"PENDING_ACCOUNT"              envDefault:"720h"`   // 30 days
	UnusedAnswerFile         time.Duration `env:"UNUSED_ANSWER_FILE"           envDefault:"24h"`    // 1 day
	SignalHistory            time.Duration `env:"SIGNAL_HISTORY"               envDefault:"8760h"`  // 365 days
	EventAnalyticsAfterEnd   time.Duration `env:"EVENT_ANALYTICS_AFTER_END"    envDefault:"8760h"`  // 365 days
	BatchSize                int32         `env:"BATCH_SIZE"                   envDefault:"1000"`
}

func (c FlagRateLimitConfig) Validate() error {
	if c.ChallengeAttempts < 1 || c.TeamAttempts < 1 {
		return errors.New("flag rate limit: FLAG_RATE_LIMIT_*_ATTEMPTS must be at least 1")
	}
	if c.ChallengeWindow < time.Second || c.TeamWindow < time.Second {
		return errors.New("flag rate limit: FLAG_RATE_LIMIT_*_WINDOW must be at least 1s")
	}
	return nil
}

// Validate checks the endpoint is host:port when the feature is on. Without an endpoint the other settings are unused.
func (c BrainConfig) Validate() error {
	if strings.TrimSpace(c.Endpoint) == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(strings.TrimSpace(c.Endpoint))
	if err != nil || host == "" || port == "" {
		return errors.New("cyber-brain: BRAIN_ENDPOINT must be host:port")
	}
	if grpc := strings.TrimSpace(c.GRPCEndpoint); grpc != "" {
		if host, port, err = net.SplitHostPort(grpc); err != nil || host == "" || port == "" {
			return errors.New("cyber-brain: BRAIN_GRPC_ENDPOINT must be host:port")
		}
	}
	if c.OpponentActions < 0 || c.OpponentTokens < 0 || c.OpponentSeconds < 0 {
		return errors.New("cyber-brain: BRAIN_OPPONENT_ACTIONS, BRAIN_OPPONENT_TOKENS and BRAIN_OPPONENT_SECONDS must not be negative")
	}
	if c.RunGrace < 0 || c.RunMaxDuration < 0 || c.ConsoleMaxLifetime < 0 {
		return errors.New("cyber-brain: BRAIN_RUN_GRACE, BRAIN_RUN_MAX_DURATION and BRAIN_CONSOLE_MAX_LIFETIME must not be negative")
	}
	return nil
}

var instanceIDPattern = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)

// serverNamePattern is a DNS host name (or an IPv4 address, which matches the same shape): dot-separated labels of
// letters, digits and '-', no label starting or ending with '-'.
var serverNamePattern = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([-A-Za-z0-9]{0,61}[A-Za-z0-9])?)*$`)

// Validate checks the instance id is a valid Kubernetes label value (it is used as one) and the server name, when
// set, is a host name without a port.
func (c AgentConfig) Validate() error {
	if !instanceIDPattern.MatchString(c.InstanceID) {
		return errors.New("infrastructure agent: AGENT_INSTANCE_ID must be a label value (1-63 characters of letters, digits, '-', '_' or '.', starting and ending with a letter or digit)")
	}
	if c.ServerName != "" && (len(c.ServerName) > 253 || !serverNamePattern.MatchString(c.ServerName)) {
		return errors.New("infrastructure agent: AGENT_SERVER_NAME must be a host name without a port or scheme (the name in the agent's certificate, e.g. ctl.<domain>)")
	}
	return nil
}

// Validate checks the proxy list and the body cap.
func (c HTTPControllerConfig) Validate() error {
	if c.MaxBodyBytes < 1 {
		return errors.New("MAX_REQUEST_BODY_BYTES must be at least 1")
	}
	if _, err := clientaddr.Parse(c.ClientIPTrust); err != nil {
		return fmt.Errorf("CLIENT_IP_TRUST: %w", err)
	}
	return c.Server.validate()
}

// TLSEnabled reports whether the TLS listener runs: the certificate and the key are both set.
func (c HTTPServerConfig) TLSEnabled() bool { return c.TLS.CertFile != "" && c.TLS.KeyFile != "" }

// Enabled reports whether the proxy mode is on: at least one upstream is set.
func (e EntryConfig) Enabled() bool {
	return e.Main != "" || e.ID != "" || e.Admin != "" || e.Exercises != "" || e.Event != ""
}

// validate checks every set upstream is host:port with a numeric port.
func (e EntryConfig) validate() error {
	for name, value := range map[string]string{
		"HTTP_SERVER_ENTRY_MAIN": e.Main, "HTTP_SERVER_ENTRY_ID": e.ID, "HTTP_SERVER_ENTRY_ADMIN": e.Admin,
		"HTTP_SERVER_ENTRY_EXERCISES": e.Exercises, "HTTP_SERVER_ENTRY_EVENT": e.Event,
	} {
		if value == "" {
			continue
		}
		host, port, err := net.SplitHostPort(value)
		if err != nil || host == "" {
			return fmt.Errorf("%s must be host:port, got %q", name, value)
		}
		if n, convErr := strconv.Atoi(port); convErr != nil || n < 1 || n > 65535 {
			return fmt.Errorf("%s: %q is not a port", name, port)
		}
	}
	return nil
}

// ClientAuthOn reports whether client certificates are asked for (optional or require).
func (c HTTPServerConfig) ClientAuthOn() bool {
	return c.TLSEnabled() && (c.TLS.ClientAuth == "optional" || c.TLS.ClientAuth == "require")
}

func (c HTTPServerConfig) validate() error {
	if err := c.Entry.validate(); err != nil {
		return err
	}
	if c.Entry.Enabled() && !c.TLSEnabled() {
		return errors.New("HTTP_SERVER_ENTRY_* needs HTTP_SERVER_TLS_CERT_FILE and HTTP_SERVER_TLS_KEY_FILE")
	}
	if (c.TLS.CertFile == "") != (c.TLS.KeyFile == "") {
		return errors.New("HTTP_SERVER_TLS_CERT_FILE and HTTP_SERVER_TLS_KEY_FILE must be set together")
	}
	switch c.TLS.MinVersion {
	case "1.2", "1.3":
	default:
		return fmt.Errorf("HTTP_SERVER_TLS_MIN_VERSION must be 1.2 or 1.3, got %q", c.TLS.MinVersion)
	}
	switch c.TLS.ClientAuth {
	case "off":
	case "optional", "require":
		if !c.TLSEnabled() {
			return errors.New("HTTP_SERVER_TLS_CLIENT_AUTH needs HTTP_SERVER_TLS_CERT_FILE and HTTP_SERVER_TLS_KEY_FILE")
		}
		if c.TLS.ClientCAFile == "" {
			return errors.New("HTTP_SERVER_TLS_CLIENT_AUTH needs HTTP_SERVER_TLS_CLIENT_CA_FILE")
		}
	default:
		return fmt.Errorf("HTTP_SERVER_TLS_CLIENT_AUTH must be off, optional or require, got %q", c.TLS.ClientAuth)
	}
	if c.HTTP3.Enabled && !c.TLSEnabled() {
		return errors.New("HTTP_SERVER_HTTP3_ENABLED needs HTTP_SERVER_TLS_CERT_FILE and HTTP_SERVER_TLS_KEY_FILE")
	}
	if c.Port == "" && !c.TLSEnabled() {
		return errors.New("no listener: HTTP_SERVER_PORT is empty and TLS is off")
	}
	return nil
}

// Validate rejects values that would turn a limit off by accident.
func (c TunablesConfig) Validate() error {
	durations := map[string]time.Duration{
		"EVENT_STAND_DEPLOY_TIMEOUT": c.EventStandDeployTimeout, "EVENT_LAB_REVEAL_TIMEOUT": c.EventLabRevealTimeout, "SSE_MAX_LIFETIME": c.SSEMaxLifetime, "LONG_OPERATION_TIMEOUT": c.LongOperationTimeout,
		"LIVE_SCREEN_LINK_MAX_TTL": c.LiveScreenLinkMaxTTL, "MAIL_MAX_RATE_WAIT": c.MailMaxRateWait,
		"MAIL_QUOTA_RETRY_AFTER": c.MailQuotaRetryAfter, "MAIL_QUOTA_RECHECK": c.MailQuotaRecheck,
		"MAIL_QUOTA_WINDOW": c.MailQuotaWindow, "JOB_COMPLETED_RETENTION": c.JobCompletedRetention, "JOB_FAILED_RETENTION": c.JobFailedRetention,
	}
	for name, v := range durations {
		if v <= 0 {
			return fmt.Errorf("%s must be positive", name)
		}
	}
	sizes := map[string]int64{
		"IMAGE_MAX_PIXELS":            c.ImageMaxPixels,
		"FLAG_ANSWER_MAX_BYTES":       int64(c.FlagAnswerMaxBytes),
		"EVENT_DEFAULT_MAX_TEAM_SIZE": int64(c.EventDefaultMaxTeamSize), "MAIL_DAILY_QUOTA_LIMIT": int64(c.MailDailyQuotaLimit),
		"AVATAR_MAX_BYTES": c.AvatarMaxBytes, "EVENT_LOGO_MAX_BYTES": int64(c.EventLogoMaxBytes),
		"EVENT_PREVIEW_PICTURE_MAX_BYTES": int64(c.EventPreviewPictureMaxBytes),
		"EVENT_CONTENT_IMAGE_MAX_BYTES":   int64(c.EventContentImageMaxBytes), "LIVE_LOGO_MAX_BYTES": int64(c.LiveLogoMaxBytes),
		"EMAIL_IMAGE_UPLOAD_MAX_BYTES": int64(c.EmailImageUploadMaxBytes), "EMAIL_IMAGE_MAX_BYTES": int64(c.EmailImageMaxBytes),
		"EMAIL_IMAGE_MAX_WIDTH": int64(c.EmailImageMaxWidth), "EMAIL_IMAGE_MAX_PIXELS": int64(c.EmailImageMaxPixels),
		"ANSWER_FILE_PENDING_PER_FIELD": int64(c.AnswerFilePendingPerField), "ANSWER_FILE_MAX_PENDING_BYTES_PER_EVENT": c.AnswerFileMaxPendingBytesPerEvent,
		"ANSWER_FILE_MAX_PENDING_BYTES_PER_USER": c.AnswerFileMaxPendingBytesPerUser,
	}
	for name, v := range sizes {
		if v < 1 {
			return fmt.Errorf("%s must be at least 1", name)
		}
	}
	if (c.EventLabSnapshotMode != "skip" && c.EventLabSnapshotMode != "required") || c.EventLabMaxActive < 0 || c.EventLabMaxActive > 1000 || c.EventLabRetentionMinutes < 0 || c.EventLabRetentionMinutes > 10080 {
		return errors.New("invalid event lab policy defaults")
	}
	for _, port := range c.SMTPAllowedPorts {
		if port < 1 || port > 65535 {
			return errors.New("SMTP_ALLOWED_PORTS must list ports between 1 and 65535")
		}
	}
	if c.MailMaxPerSecondLimit <= 0 {
		return errors.New("MAIL_MAX_PER_SECOND_LIMIT must be positive")
	}
	if c.JobDefaultWorkers < 1 || c.JobDefaultWorkers > 64 {
		return errors.New("JOB_DEFAULT_WORKERS must be between 1 and 64")
	}
	return nil
}

// Validate keeps the pools usable: a few connections at least, and an acquire timeout long enough for a busy
// moment but short enough to answer before the client gives up.
func (c PostgresConfig) Validate() error {
	if c.MaxConns < 4 || c.JobMaxConns < 4 {
		return errors.New("POSTGRES_MAX_CONNS and POSTGRES_JOB_MAX_CONNS must be at least 4")
	}
	if c.AcquireTimeout < 100*time.Millisecond || c.AcquireTimeout > 30*time.Second {
		return errors.New("POSTGRES_ACQUIRE_TIMEOUT must be between 100ms and 30s")
	}
	if c.MaxConnLifetime <= 0 || c.MaxConnIdleTime <= 0 {
		return errors.New(
			"POSTGRES_MAX_CONN_LIFETIME and POSTGRES_MAX_CONN_IDLE_TIME must be positive",
		)
	}
	return nil
}

// Validate rejects values that would switch the journal's limits off by accident.
func (c ErrorJournalConfig) Validate() error {
	durations := map[string]time.Duration{
		"ERROR_JOURNAL_RETENTION": c.Retention, "ERROR_JOURNAL_NOTIFY_COOLDOWN": c.NotifyCooldown,
		"ERROR_JOURNAL_SPIKE_WINDOW": c.SpikeWindow, "ERROR_JOURNAL_NOT_FOUND_FLUSH_INTERVAL": c.NotFoundFlushInterval,
		"ERROR_JOURNAL_QUEUE_STALL_AFTER": c.QueueStallAfter, "ERROR_JOURNAL_CERT_EXPIRY_WARN": c.CertExpiryWarn,
		"ERROR_JOURNAL_AGENT_OFFLINE_AFTER": c.AgentOfflineAfter, "ERROR_JOURNAL_WATCH_INTERVAL": c.WatchInterval,
	}
	for name, v := range durations {
		if v <= 0 {
			return fmt.Errorf("%s must be positive", name)
		}
	}
	counts := map[string]int{
		"ERROR_JOURNAL_SAMPLES_PER_GROUP": c.SamplesPerGroup, "ERROR_JOURNAL_SPIKE_THRESHOLD": c.SpikeThreshold,
		"ERROR_JOURNAL_BUFFER_SIZE": c.BufferSize, "ERROR_JOURNAL_QUEUE_BACKLOG_LIMIT": c.QueueBacklogLimit,
	}
	for name, v := range counts {
		if v < 1 {
			return fmt.Errorf("%s must be at least 1", name)
		}
	}
	return nil
}

// Policy parses the device resources settings.
func (c ResourcesConfig) Policy() (resourcesModel.Policy, error) {
	policy, err := resourcesModel.ParsePolicy(c.Presets, c.DefaultPreset, c.FramePreset, c.CeilingPreset)
	if err != nil {
		return resourcesModel.Policy{}, fmt.Errorf("resources: RESOURCES_*: %w", err)
	}
	return policy, nil
}

func (c CalendarConfig) Validate() error {
	switch {
	case c.BufferPercent < 0 || c.BufferPercent > 200:
		return errors.New("calendar: CALENDAR_BUFFER_PERCENT must be between 0 and 200")
	case c.TailGap < 15*time.Minute || c.TailGap > 7*24*time.Hour:
		return errors.New("calendar: CALENDAR_TAIL_GAP must be between 15m and 168h")
	case c.LeadMargin < 0 || c.LeadMargin > 24*time.Hour:
		return errors.New("calendar: CALENDAR_LEAD_MARGIN must be between 0 and 24h")
	case c.SearchHorizon < time.Hour || c.SearchHorizon > 90*24*time.Hour:
		return errors.New("calendar: CALENDAR_SEARCH_HORIZON must be between 1h and 2160h")
	case c.AgentFresh < 6*time.Minute || c.AgentFresh > 24*time.Hour:
		return errors.New("calendar: CALENDAR_AGENT_FRESH must be between 6m and 24h")
	}
	return nil
}

func (c ExerciseConfig) Validate() error {
	if c.FlagRandomBytes < 1 || c.FlagRandomBytes > 1024 {
		return errors.New("exercise: EXERCISE_FLAG_RANDOM_BYTES must be between 1 and 1024")
	}
	if c.FlagWarningBits < 1 || c.FlagWarningBits > 1024 {
		return errors.New("exercise: EXERCISE_FLAG_WARNING_BITS must be between 1 and 1024")
	}
	if c.MaxActiveTestDeploys < 1 || c.MaxActiveTestDeploys > 20 {
		return errors.New("exercise: EXERCISE_MAX_ACTIVE_TEST_DEPLOYS must be between 1 and 20")
	}
	if c.StandPrewarmLead < 0 || c.StandPrewarmLead > 24*time.Hour {
		return errors.New("exercise: EXERCISE_STAND_PREWARM_LEAD must be between 0 and 24h")
	}
	if c.StandPrewarmWait < 0 || c.StandPrewarmWait > 2*time.Hour {
		return errors.New("exercise: EXERCISE_STAND_PREWARM_WAIT must be between 0 and 2h")
	}
	if c.LabSweepInterval < 10*time.Second || c.LabSweepInterval > 24*time.Hour {
		return errors.New("exercise: EXERCISE_LAB_SWEEP_INTERVAL must be between 10s and 24h")
	}
	if c.LabSweepGrace < time.Minute || c.LabSweepGrace > 24*time.Hour {
		return errors.New("exercise: EXERCISE_LAB_SWEEP_GRACE must be between 1m and 24h")
	}
	if c.StandDeployBudget < 1 || c.StandDeployBudget > 5000 {
		return errors.New("exercise: EXERCISE_STAND_DEPLOY_BUDGET must be between 1 and 5000")
	}
	if c.TestDeployTTL <= 0 || c.TestDeployTTLMax < c.TestDeployTTL {
		return errors.New("exercise: EXERCISE_TEST_DEPLOY_TTL must be positive and not above EXERCISE_TEST_DEPLOY_TTL_MAX")
	}
	return nil
}

const (
	CaptchaTurnstile = "turnstile"
	CaptchaRecaptcha = "recaptcha"
	CaptchaNone      = "none"
)

// ValidateCaptcha checks the provider name and that the chosen provider has its secrets. Only the chosen provider's
// keys are required.
func (c AuthConfig) ValidateCaptcha() error {
	switch c.Captcha.Provider {
	case CaptchaTurnstile:
		if c.Turnstile.Secret == "" {
			return errors.New("captcha: CAPTCHA_PROVIDER=turnstile requires TURNSTILE_SECRET")
		}
		return nil
	case CaptchaRecaptcha:
		return c.Recaptcha.Validate()
	case CaptchaNone:
		return nil
	}
	return fmt.Errorf("captcha: CAPTCHA_PROVIDER must be turnstile, recaptcha or none, got %q", c.Captcha.Provider)
}

// Validate ensures exactly one reCAPTCHA mode is fully configured. The mode is
// selected by ProjectID: set → Enterprise (needs APIKey + SiteKey); unset →
// classic v3 (needs SecretKey). reCAPTCHA is mandatory in every environment.
func (c RecaptchaConfig) Validate() error {
	if c.ProjectID != "" {
		if c.APIKey == "" || c.SiteKey == "" {
			return errors.New(
				"recaptcha: Enterprise mode (RECAPTCHA_PROJECT set) requires RECAPTCHA_API_KEY and RECAPTCHA_SITE_KEY",
			)
		}
		return nil
	}
	if c.SecretKey == "" {
		return errors.New(
			"recaptcha: configure classic (RECAPTCHA_SECRET) or Enterprise (RECAPTCHA_PROJECT + RECAPTCHA_API_KEY + RECAPTCHA_SITE_KEY) — reCAPTCHA is mandatory",
		)
	}
	return nil
}

// MaxUploadChunkBytes is the largest chunk of a resumable upload: half of the 100 MB the edge allows in one
// request body.
const MaxUploadChunkBytes = 50 << 20

// Validate checks the upload limits.
func (c MediaConfig) Validate() error {
	if c.MaxUploadBytes < 1 {
		return errors.New("media: MEDIA_MAX_UPLOAD_BYTES must be at least 1")
	}
	if c.UploadChunkBytes < 1<<20 || c.UploadChunkBytes > MaxUploadChunkBytes {
		return fmt.Errorf("media: MEDIA_UPLOAD_CHUNK_BYTES must be between 1 MiB and %d MiB", MaxUploadChunkBytes>>20)
	}
	if c.UploadTTL < time.Minute {
		return errors.New("media: MEDIA_UPLOAD_TTL must be at least 1m")
	}
	return nil
}

// MinRenderSecretLen is the shortest RENDER_SECRET (and RENDER_SECRET_NEXT) accepted.
const MinRenderSecretLen = 32

// ValidateSession checks the session lifetimes and that the cookie key opens as a key or keyring.
func (c AuthConfig) ValidateSession() error {
	if c.SessionEncryptionKey == "" {
		return errors.New("session: SESSION_ENCRYPTION_KEY is required (one 64-hex-char key, or a keyring of id:hex entries)")
	}
	if _, err := secret.New(c.SessionEncryptionKey); err != nil {
		return fmt.Errorf("session: SESSION_ENCRYPTION_KEY is invalid (one 64-hex-char key, or a keyring of id:hex entries): %w", err)
	}
	if len(c.RenderSecret) < MinRenderSecretLen {
		return errors.New("render: RENDER_SECRET is required (at least 32 characters, shared with the event frontend)")
	}
	if c.RenderSecretNext != "" {
		if len(c.RenderSecretNext) < MinRenderSecretLen {
			return fmt.Errorf("render: RENDER_SECRET_NEXT must be at least %d characters", MinRenderSecretLen)
		}
		if c.RenderSecretNext == c.RenderSecret {
			return errors.New("render: RENDER_SECRET_NEXT must differ from RENDER_SECRET")
		}
	}
	if c.SessionIdleTTL < time.Minute {
		return errors.New("session: SESSION_IDLE_TTL must be at least 1m")
	}
	if c.SessionAbsoluteTTL < c.SessionIdleTTL {
		return errors.New("session: SESSION_ABSOLUTE_TTL must not be shorter than SESSION_IDLE_TTL")
	}
	if c.SessionRevocationStaleAfter < 5*time.Second {
		return errors.New("session: SESSION_REVOCATION_STALE_AFTER must be at least 5s")
	}
	return nil
}

// MinSigningSecretBytes is the least a signing secret (JWT_TOKEN_SIGNATURE,
// OAUTH_STATE_SIGNATURE) may be: an HMAC-SHA256 key shorter than its hash is
// brute-forceable offline from one issued token.
const MinSigningSecretBytes = 32

// MinRecaptchaScore is the lowest accepted RECAPTCHA_SCORE: below it (0 accepts
// every bot) the check no longer separates anyone.
const MinRecaptchaScore = 0.3

// Weaknesses lists the settings that make the authentication weaker than it
// should be. In production every one of them stops the start; elsewhere they are
// logged, so a throw-away development key keeps working.
func (c AuthConfig) Weaknesses() []string {
	var out []string
	// The signing keys come from the master key, or from the explicit value. An explicit value is checked wherever it is
	// set: next to a master key it still verifies, so a weak one would still be accepted.
	switch {
	case c.TokenSignature != "" && len(c.TokenSignature) < MinSigningSecretBytes:
		out = append(out, fmt.Sprintf("JWT_TOKEN_SIGNATURE must be random and at least %d bytes", MinSigningSecretBytes))
	case c.TokenSignature == "" && len(c.SetupTokenKeys) == 0:
		out = append(out, "there is no key for the setup links: set a master key (SECRETS_MASTER_KEY) or JWT_TOKEN_SIGNATURE")
	}
	switch {
	case c.OAuth.Google.ClientID != "" && c.OAuth.StateSignature == "" && len(c.OAuth.StateKeys) == 0:
		out = append(out, "GOOGLE_CLIENT_ID is set but there is no key for the sign-in state: set a master key or OAUTH_STATE_SIGNATURE; Google sign-in would be silently disabled")
	case c.OAuth.StateSignature != "" && len(c.OAuth.StateSignature) < MinSigningSecretBytes:
		out = append(out, fmt.Sprintf("OAUTH_STATE_SIGNATURE must be random and at least %d bytes", MinSigningSecretBytes))
	}
	if c.OAuth.StateSignature != "" && c.OAuth.StateSignature == c.TokenSignature {
		out = append(out, "OAUTH_STATE_SIGNATURE must differ from JWT_TOKEN_SIGNATURE")
	}
	if c.Captcha.Provider == CaptchaNone {
		out = append(out, "CAPTCHA_PROVIDER=none turns the bot check off; use turnstile or recaptcha")
	}
	if c.Captcha.Provider != CaptchaTurnstile && c.Captcha.Provider != CaptchaNone && c.Recaptcha.Score < MinRecaptchaScore {
		out = append(out, fmt.Sprintf("RECAPTCHA_SCORE must be at least %.1f", MinRecaptchaScore))
	}
	return out
}

// Policy is the configured retention policy.
func (c RetentionConfig) Policy() retentionModel.Policy {
	return retentionModel.Policy{
		SessionAfterExpiry:       c.SessionAfterExpiry,
		LabTelemetry:             c.LabTelemetry,
		LabTelemetryParticipants: c.LabTelemetryParticipants,
		DeliveryLog:              c.DeliveryLog,
		FormAnswersAfterEventEnd: c.FormAnswersAfterEventEnd,
		InactiveAccount:          c.InactiveAccount,
		InactivityGrace:          c.InactivityGrace,
		ExpiredInvitation:        c.ExpiredInvitation,
		PendingAccount:           c.PendingAccount,
		UnusedAnswerFile:         c.UnusedAnswerFile,
		SignalHistory:            c.SignalHistory,
		EventAnalyticsAfterEnd:   c.EventAnalyticsAfterEnd,
		BatchSize:                c.BatchSize,
	}
}

// DSN builds a pgx connection string.
func (p PostgresConfig) DSN() string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(p.User, p.Password),
		Host:     net.JoinHostPort(p.Host, p.Port),
		Path:     "/" + p.Database,
		RawQuery: url.Values{"sslmode": {p.SSLMode}}.Encode(),
	}
	return u.String()
}

func MustGetConfig() *Config {
	log.Info().Msg("Reading daemon configuration")

	// ParseAs takes the struct type itself (a pointer type parameter fails at
	// runtime with "expected a pointer to a Struct"). No RequiredIfNoDef:
	// most settings are optional with code-level validation (e.g. Recaptcha).
	cfg, err := env.ParseAs[Config]()
	if err != nil {
		log.Fatal().Err(err).Msg("Config: invalid environment variables")
		return nil
	}
	instance := &cfg
	// A host name is case-insensitive: compared and sent as SNI in lower case.
	instance.Infrastructure.Agent.ServerName = strings.ToLower(strings.TrimSpace(instance.Infrastructure.Agent.ServerName))

	if err = instance.Auth.Hosts.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid host configuration")
	}
	eventModel.SetExtraReservedTags(instance.Auth.Hosts.ExtraReservedTags)
	if addr, perr := mail.ParseAddress(instance.Auth.SupportEmail); perr != nil || addr.Address != instance.Auth.SupportEmail {
		log.Fatal().Msg("Config: SUPPORT_EMAIL must be a bare email address")
	}

	if err = instance.Auth.ValidateSiteLinks(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid site links")
	}

	if err = instance.ResolveKeys(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid keys")
	}
	if err = instance.Keys.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid key settings")
	}

	instance.populateForAllConfig()

	if err = instance.Auth.ValidateCaptcha(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid bot check configuration")
	}
	if err = instance.Media.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid media configuration")
	}
	if err = instance.Auth.ValidateSession(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid session configuration")
	}
	switch instance.Auth.Authz.Mode {
	case "gate", "compare", "keys":
	default:
		log.Fatal().Str("mode", instance.Auth.Authz.Mode).Msg("Config: AUTHZ_MODE is not gate, compare or keys")
	}
	for _, weakness := range instance.Auth.Weaknesses() {
		if instance.Environment == Production {
			log.Fatal().Msg("Config: weak authentication setting: " + weakness)
		}
		log.Warn().Msg("Config: weak authentication setting (fatal in production): " + weakness)
	}
	if err = instance.HTTPController.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid HTTP controller configuration")
	}
	if err = instance.HTTPController.Server.ValidateFiles(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid TLS files")
	}
	log.Info().Str("mode", instance.HTTPController.Server.Mode()).Msg("Config: listener mode")
	if err = instance.Infrastructure.Postgres.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid postgres pool configuration")
	}
	if err = instance.Tunables.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid limits and timings")
	}
	if err = instance.ErrorJournal.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid error journal configuration")
	}
	if err = instance.LabLifecycle.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid laboratory lifecycle configuration")
	}
	if err = instance.Exercise.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid exercise configuration")
	}
	if _, err = instance.Resources.Policy(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid device resources settings")
	}
	if err = instance.Calendar.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid resource calendar configuration")
	}
	if err = instance.Limits.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid abuse limits")
	}
	if err = instance.RateLimit.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid rate limit configuration")
	}
	if err = instance.Inflight.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid in-flight limit configuration")
	}
	if err = instance.FlagRateLimit.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid flag rate limit configuration")
	}
	if err = instance.Infrastructure.Agent.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid infrastructure agent configuration")
	}
	if err = instance.Brain.Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid cyber-brain configuration")
	}
	if err = instance.Retention.Policy().Validate(); err != nil {
		log.Fatal().Err(err).Msg("Config: invalid retention configuration")
	}

	return instance
}

func (c *Config) populateForAllConfig() {
	// The API docs describe every route, internal ones included: development only (not stage either).
	c.HTTPController.EnableSwaggerDocs = c.Environment == Development

	c.HTTPController.Server.applyTLSDefaults()

	// HTTP_SERVER_PORT: unset is "no plain listener" under TLS and 8080 otherwise; set but empty is "no plain
	// listener" too (the env tag default cannot tell them apart).
	if _, set := os.LookupEnv("HTTP_SERVER_PORT"); !set {
		c.HTTPController.Server.Port = "8080"
		if c.HTTPController.Server.TLSEnabled() {
			c.HTTPController.Server.Port = ""
		}
	}

	if c.Environment == Development {
		c.Infrastructure.Postgres.MigrationsPath = "internal/delivery/repository/postgres/migrations"
	} else {
		c.Infrastructure.Postgres.MigrationsPath = "migrations"
	}

	c.Auth.OAuth.RedirectURLTemplate = c.Auth.Hosts.APIURL("/api/auth/%s/callback")
}

// LabLifecycleConfig bounds durable stop convergence independently of stand rollout.
type LabLifecycleConfig struct {
	Interval time.Duration `env:"INTERVAL" envDefault:"2s"`
	Batch    int32         `env:"BATCH" envDefault:"100"`
	RetryMin time.Duration `env:"RETRY_MIN" envDefault:"10s"`
	RetryMax time.Duration `env:"RETRY_MAX" envDefault:"5m"`
	// Workers is how many labs one pass observes and moves at the same time (each lab is handled by one worker).
	Workers int `env:"WORKERS" envDefault:"16"`
}

func (c LabLifecycleConfig) Validate() error {
	if c.Interval < time.Second || c.Interval > time.Hour || c.Batch < 1 || c.Batch > 1000 || c.RetryMin < time.Second || c.RetryMax < c.RetryMin || c.RetryMax > time.Hour || c.Workers < 1 || c.Workers > 128 {
		return fmt.Errorf("invalid EVENT_LAB_LIFECYCLE interval, batch, workers or retry bounds")
	}
	return nil
}
