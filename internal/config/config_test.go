package config

import (
	"net/url"
	"os"
	"reflect"
	"testing"
	"time"

	retentionModel "github.com/cybericebox/backend/internal/model/retention"
)

// testHosts is the set every test config starts with: the domain is required, so MustGetConfig
// stops without it.
var testHosts = map[string]string{
	// The image default is production (weak test secrets stop it); the tests run as a developer does.
	"ENV":               "development",
	"POSTGRES_PASSWORD": "test-password", "SUPPORT_EMAIL": "support@example.test", "DOMAIN": "example.test",
	// The cookie key is required in every environment.
	"SESSION_ENCRYPTION_KEY": "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f",
	"RENDER_SECRET":          "0123456789abcdef0123456789abcdef-render-secret",
}

func TestMain(m *testing.M) {
	for k, v := range testHosts {
		_ = os.Setenv(k, v)
	}
	os.Exit(m.Run())
}

func setTestHosts(t *testing.T) {
	t.Helper()
	for k, v := range testHosts {
		t.Setenv(k, v)
	}
}

func TestAuthConfig_ParsedFromEnv(t *testing.T) {
	setTestHosts(t)
	t.Setenv("JWT_TOKEN_SIGNATURE", "sig")
	t.Setenv("OAUTH_STATE_SIGNATURE", "oauth-sig")
	t.Setenv("GOOGLE_CLIENT_ID", "gcid")
	t.Setenv("RECAPTCHA_SECRET", "rsecret")

	cfg := MustGetConfig()
	if cfg.Auth.Hosts.API != "api.example.test" || cfg.Auth.Hosts.EventDomain != "example.test" {
		t.Fatalf("Hosts: got %+v", cfg.Auth.Hosts)
	}
	if cfg.Auth.TokenSignature != "sig" {
		t.Fatalf("TokenSignature: got %q", cfg.Auth.TokenSignature)
	}
	if cfg.Auth.SessionIdleTTL != 12*time.Hour {
		t.Fatalf("SessionIdleTTL default: got %v want 12h", cfg.Auth.SessionIdleTTL)
	}
	if cfg.Auth.TemporalCodeTTL != time.Hour {
		t.Fatalf("TemporalCodeTTL default: got %v want 1h", cfg.Auth.TemporalCodeTTL)
	}
	if cfg.Auth.OAuth.StateSignature != "oauth-sig" {
		t.Fatalf("OAuth.StateSignature: got %q", cfg.Auth.OAuth.StateSignature)
	}
	if cfg.Auth.OAuth.StateTTL != 15*time.Minute {
		t.Fatalf("OAuth.StateTTL default: got %v want 15m", cfg.Auth.OAuth.StateTTL)
	}
	if cfg.Auth.OAuth.Google.ClientID != "gcid" {
		t.Fatalf("OAuth.Google.ClientID: got %q", cfg.Auth.OAuth.Google.ClientID)
	}
	if cfg.Auth.Recaptcha.SecretKey != "rsecret" {
		t.Fatalf("Recaptcha.SecretKey: got %q", cfg.Auth.Recaptcha.SecretKey)
	}
	if cfg.Auth.Recaptcha.Score != 0.5 {
		t.Fatalf("Recaptcha.Score default: got %v want 0.5", cfg.Auth.Recaptcha.Score)
	}
	if cfg.Auth.OAuth.RedirectURLTemplate != "https://api.example.test/api/auth/%s/callback" {
		t.Fatalf("RedirectURLTemplate: got %q", cfg.Auth.OAuth.RedirectURLTemplate)
	}
}

func TestPasswordConfig_Defaults(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")

	got := MustGetConfig().Auth.Password
	want := PasswordConfig{
		MinLength:            8,
		MaxLength:            72,
		MinCapitalLetters:    1,
		MinSmallLetters:      1,
		MinDigits:            1,
		MinSpecialCharacters: 0,
	}
	if got != want {
		t.Fatalf("Password defaults: got %+v want %+v", got, want)
	}
}

func TestPasswordConfig_ParsedFromEnv(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	t.Setenv("PASSWORD_MIN_LENGTH", "12")
	t.Setenv("PASSWORD_MAX_LENGTH", "64")
	t.Setenv("PASSWORD_MIN_CAPITAL_LETTERS", "2")
	t.Setenv("PASSWORD_MIN_SMALL_LETTERS", "3")
	t.Setenv("PASSWORD_MIN_DIGITS", "4")
	t.Setenv("PASSWORD_MIN_SPECIAL_CHARACTERS", "5")

	got := MustGetConfig().Auth.Password
	want := PasswordConfig{
		MinLength:            12,
		MaxLength:            64,
		MinCapitalLetters:    2,
		MinSmallLetters:      3,
		MinDigits:            4,
		MinSpecialCharacters: 5,
	}
	if got != want {
		t.Fatalf("Password from env: got %+v want %+v", got, want)
	}
}

// The access-control switches are off until they are turned on (plan P7: both ship off).
func TestAuthzSwitches_OffByDefaultAndReadFromEnv(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	if got := MustGetConfig().Auth.Authz; got != (AuthzConfig{Mode: "gate"}) {
		t.Fatalf("Authz defaults: got %+v, want everything off and the gate deciding", got)
	}
	t.Setenv("AUTHZ_STEP_UP_REQUIRED", "true")
	t.Setenv("AUTHZ_SECOND_FACTOR_REQUIRED", "true")
	t.Setenv("AUTHZ_MODE", "compare")
	if got := MustGetConfig().Auth.Authz; got != (AuthzConfig{Mode: "compare", StepUpRequired: true, SecondFactorRequired: true}) {
		t.Fatalf("Authz from env: got %+v", got)
	}
}

func TestExerciseFlagPolicy_DefaultsAndRejectsInvalidValues(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	got := MustGetConfig().Exercise
	if got.FlagRandomBytes != 20 || got.FlagWarningBits != 20 || got.Validate() != nil {
		t.Fatalf("invalid default policy: %+v", got)
	}
	for _, invalid := range []ExerciseConfig{
		{FlagRandomBytes: 0, FlagWarningBits: 20},
		{FlagRandomBytes: 20, FlagWarningBits: 0},
		{FlagRandomBytes: 1025, FlagWarningBits: 20},
	} {
		if invalid.Validate() == nil {
			t.Fatalf("accepted invalid policy: %+v", invalid)
		}
	}
}

func TestFlagRateLimit_DefaultsEnvAndRejectsInvalidValues(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	got := MustGetConfig().FlagRateLimit
	want := FlagRateLimitConfig{ChallengeAttempts: 5, ChallengeWindow: 30 * time.Second, TeamAttempts: 20, TeamWindow: time.Minute}
	if got != want || got.Validate() != nil {
		t.Fatalf("default flag rate limit: got %+v want %+v", got, want)
	}

	t.Setenv("FLAG_RATE_LIMIT_CHALLENGE_ATTEMPTS", "3")
	t.Setenv("FLAG_RATE_LIMIT_TEAM_WINDOW", "2m")
	got = MustGetConfig().FlagRateLimit
	if got.ChallengeAttempts != 3 || got.TeamWindow != 2*time.Minute {
		t.Fatalf("flag rate limit from env: %+v", got)
	}

	for _, invalid := range []FlagRateLimitConfig{
		{ChallengeAttempts: 0, ChallengeWindow: time.Second, TeamAttempts: 1, TeamWindow: time.Second},
		{ChallengeAttempts: 1, ChallengeWindow: time.Second, TeamAttempts: 1, TeamWindow: 0},
	} {
		if invalid.Validate() == nil {
			t.Fatalf("accepted invalid flag rate limit: %+v", invalid)
		}
	}
}

func TestRetentionConfig_DefaultsMatchPrivacyPolicy(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")

	if got, want := MustGetConfig().Retention.Policy(), retentionModel.DefaultPolicy(); got != want {
		t.Fatalf("retention defaults: got %+v, want %+v", got, want)
	}
}

func TestRetentionConfig_ParsedFromEnv(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	t.Setenv("RETENTION_DELIVERY_LOG", "720h")
	t.Setenv("RETENTION_BATCH_SIZE", "50")

	got := MustGetConfig().Retention
	if got.DeliveryLog != 720*time.Hour || got.BatchSize != 50 {
		t.Fatalf("retention env overrides: got %+v", got)
	}
}

func TestSecretKeys_AreThreeSeparateEnvVars(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	t.Setenv("EXERCISE_SECRETS_KEY", "aa")
	t.Setenv("VPN_SECRETS_KEY", "bb")
	t.Setenv("PLATFORM_SECRETS_KEY", "cc")
	cfg := MustGetConfig()
	if cfg.Exercise.SecretsKey != "aa" || cfg.VPN.SecretsKey != "bb" || cfg.Platform.SecretsKey != "cc" {
		t.Fatalf("each family reads its own variable: %q %q %q", cfg.Exercise.SecretsKey, cfg.VPN.SecretsKey, cfg.Platform.SecretsKey)
	}
}

// A deployment that still sets the retired own-registry variables (PLATFORM_REGISTRY_*) or LAB_ACCESS_TOKEN_TTL starts as if
// they were not there: the feature is gone from the code, so they cannot enable anything.
func TestRetiredVariablesAreIgnored(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	want := MustGetConfig()
	t.Setenv("PLATFORM_REGISTRY_HOST", "laboratory-registry.lab.svc:5000")
	t.Setenv("PLATFORM_REGISTRY_USERNAME", "platform-writer")
	t.Setenv("PLATFORM_REGISTRY_PASSWORD", "pw")
	t.Setenv("LAB_ACCESS_TOKEN_TTL", "5m")
	got := MustGetConfig()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("a retired variable changed the configuration:\n got %+v\nwant %+v", got, want)
	}
}

func TestExerciseMaxActiveTestDeploys_DefaultsToThreeAndIsValidated(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	got := MustGetConfig().Exercise
	if got.MaxActiveTestDeploys != 3 || got.Validate() != nil {
		t.Fatalf("default limit: %+v", got)
	}
	t.Setenv("EXERCISE_MAX_ACTIVE_TEST_DEPLOYS", "5")
	if MustGetConfig().Exercise.MaxActiveTestDeploys != 5 {
		t.Fatal("the limit is read from the environment")
	}
	for _, bad := range []int{0, -1, 21} {
		c := got
		c.MaxActiveTestDeploys = bad
		if c.Validate() == nil {
			t.Fatalf("accepted limit %d", bad)
		}
	}
}

func TestAgentBootstrapConfig(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	t.Setenv("AGENT_ENDPOINT", "ctl.example.test:443")
	t.Setenv("AGENT_ENROLLMENT_TOKEN", "one-time")
	t.Setenv("AGENT_CA_FILE", "/ca/ca.crt")
	agent := MustGetConfig().Infrastructure.Agent
	if agent.Endpoint != "ctl.example.test:443" || agent.EnrollmentToken != "one-time" || agent.CAFile != "/ca/ca.crt" || agent.Name != "default" || agent.InstanceID != "cybericebox" {
		t.Fatalf("agent bootstrap config = %+v", agent)
	}
	t.Setenv("AGENT_NAME", "eu-1")
	if got := MustGetConfig().Infrastructure.Agent.Name; got != "eu-1" {
		t.Fatalf("name = %q", got)
	}
	if agent.ServerName != "" {
		t.Fatalf("server name = %q, want empty by default (the host of AGENT_ENDPOINT)", agent.ServerName)
	}
	t.Setenv("AGENT_ENDPOINT", "laboratory-agent.laboratory-agent.svc:5454")
	t.Setenv("AGENT_SERVER_NAME", " CTL.Example.Test ")
	if got := MustGetConfig().Infrastructure.Agent; got.ServerName != "ctl.example.test" || got.Endpoint != "laboratory-agent.laboratory-agent.svc:5454" {
		t.Fatalf("agent = %+v", got)
	}
}

func TestAgentConfigServerNameIsAHostName(t *testing.T) {
	for _, name := range []string{"", "ctl.example.test", "CTL.Example.Test", "agent"} {
		if err := (AgentConfig{InstanceID: "cybericebox", ServerName: name}).Validate(); err != nil {
			t.Errorf("%q rejected: %v", name, err)
		}
	}
	for _, name := range []string{"ctl.example.test:5454", "https://ctl.example.test", "has space", "-ctl.example.test", "ctl..example.test"} {
		if (AgentConfig{InstanceID: "cybericebox", ServerName: name}).Validate() == nil {
			t.Errorf("%q accepted", name)
		}
	}
}

func TestBrainConfig_DefaultsEnvAndRejectsInvalidEndpoint(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	off := MustGetConfig().Brain
	if off != (BrainConfig{ConsoleMaxLifetime: 8 * time.Hour, RunGrace: time.Minute, RunMaxDuration: 30 * time.Minute, OpponentActions: 100, OpponentTokens: 500000, OpponentSeconds: 1200}) || off.Validate() != nil {
		t.Fatalf("the brain is off by default: %+v", off)
	}

	t.Setenv("BRAIN_ENDPOINT", "brain.example.test:8443")
	t.Setenv("BRAIN_ENROLLMENT_TOKEN", "one-time")
	t.Setenv("BRAIN_CA_FILE", "/ca/brain.crt")
	t.Setenv("BRAIN_GRPC_ENDPOINT", "brain.example.test:9443")
	t.Setenv("BRAIN_RUN_GRACE", "90s")
	t.Setenv("BRAIN_RUN_MAX_DURATION", "45m")
	got := MustGetConfig().Brain
	if got.RunGrace != 90*time.Second || got.RunMaxDuration != 45*time.Minute {
		t.Fatalf("the run settings come from the environment: %+v", got)
	}
	if got.Endpoint != "brain.example.test:8443" || got.GRPCEndpoint != "brain.example.test:9443" || got.EnrollmentToken != "one-time" || got.CAFile != "/ca/brain.crt" {
		t.Fatalf("brain config from env: %+v", got)
	}

	for _, bad := range []string{"brain.example.test", ":443", "brain.example.test:", "https://brain.example.test:443"} {
		if (BrainConfig{Endpoint: bad}).Validate() == nil {
			t.Fatalf("accepted endpoint %q", bad)
		}
	}
	if (BrainConfig{Endpoint: "brain.example.test:443", RunGrace: -time.Second}).Validate() == nil {
		t.Fatal("accepted a negative grace")
	}
	if (BrainConfig{Endpoint: "brain.example.test:443", OpponentTokens: -1}).Validate() == nil {
		t.Fatal("accepted a negative opponent budget")
	}
	if (BrainConfig{Endpoint: "[::1]:443"}).Validate() != nil {
		t.Fatal("rejected an IPv6 endpoint")
	}
	for _, bad := range []string{"brain.example.test", ":9443", "grpcs://brain.example.test:9443"} {
		if (BrainConfig{Endpoint: "brain.example.test:443", GRPCEndpoint: bad}).Validate() == nil {
			t.Fatalf("accepted gRPC endpoint %q", bad)
		}
	}
	if (BrainConfig{Endpoint: "brain.example.test:443", GRPCEndpoint: "brain.example.test:9443"}).Validate() != nil {
		t.Fatal("rejected a gRPC endpoint")
	}
}

func TestExerciseConfigStandDeployBudgetBounds(t *testing.T) {
	valid := ExerciseConfig{FlagRandomBytes: 20, FlagWarningBits: 20, MaxActiveTestDeploys: 3, StandDeployBudget: 200, LabSweepInterval: 10 * time.Minute, LabSweepGrace: 15 * time.Minute, TestDeployTTL: 2 * time.Hour, TestDeployTTLMax: 8 * time.Hour}
	if err := valid.Validate(); err != nil {
		t.Fatalf("default budget rejected: %v", err)
	}
	for _, budget := range []int{0, -1, 5001} {
		bad := valid
		bad.StandDeployBudget = budget
		if bad.Validate() == nil {
			t.Errorf("budget %d accepted", budget)
		}
	}
}

func TestExerciseConfigStandPrewarmLeadBounds(t *testing.T) {
	valid := ExerciseConfig{FlagRandomBytes: 20, FlagWarningBits: 20, MaxActiveTestDeploys: 3, StandDeployBudget: 200, LabSweepInterval: 10 * time.Minute, LabSweepGrace: 15 * time.Minute, TestDeployTTL: 2 * time.Hour, TestDeployTTLMax: 8 * time.Hour}
	for _, lead := range []time.Duration{0, 30 * time.Minute, 24 * time.Hour} {
		ok := valid
		ok.StandPrewarmLead = lead
		if err := ok.Validate(); err != nil {
			t.Errorf("lead %v rejected: %v", lead, err)
		}
	}
	for _, lead := range []time.Duration{-time.Minute, 25 * time.Hour} {
		bad := valid
		bad.StandPrewarmLead = lead
		if bad.Validate() == nil {
			t.Errorf("lead %v accepted", lead)
		}
	}
}

func TestStandPrewarmWaitAndLabLifecycleWorkersBounds(t *testing.T) {
	valid := ExerciseConfig{FlagRandomBytes: 20, FlagWarningBits: 20, MaxActiveTestDeploys: 3, StandDeployBudget: 200, LabSweepInterval: 10 * time.Minute, LabSweepGrace: 15 * time.Minute, TestDeployTTL: 2 * time.Hour, TestDeployTTLMax: 8 * time.Hour}
	for _, wait := range []time.Duration{0, 10 * time.Minute, 2 * time.Hour} {
		ok := valid
		ok.StandPrewarmWait = wait
		if err := ok.Validate(); err != nil {
			t.Errorf("wait %v rejected: %v", wait, err)
		}
	}
	for _, wait := range []time.Duration{-time.Second, 3 * time.Hour} {
		bad := valid
		bad.StandPrewarmWait = wait
		if bad.Validate() == nil {
			t.Errorf("wait %v accepted", wait)
		}
	}
	lc := LabLifecycleConfig{Interval: 2 * time.Second, Batch: 100, RetryMin: 10 * time.Second, RetryMax: 5 * time.Minute, Workers: 16}
	if err := lc.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, workers := range []int{0, -1, 129} {
		bad := lc
		bad.Workers = workers
		if bad.Validate() == nil {
			t.Errorf("workers %d accepted", workers)
		}
	}
}

func TestAgentConfigInstanceIDMustBeALabelValue(t *testing.T) {
	for _, id := range []string{"cybericebox", "prod-1", "a", "A.b_c"} {
		if err := (AgentConfig{Endpoint: "agent:443", InstanceID: id}).Validate(); err != nil {
			t.Errorf("%q rejected: %v", id, err)
		}
	}
	for _, id := range []string{"", "-a", "a-", "has space", "x/y", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"} {
		if (AgentConfig{Endpoint: "agent:443", InstanceID: id}).Validate() == nil {
			t.Errorf("%q accepted", id)
		}
	}
	// The instance id is also the label of agents configured in the admin: it must always be valid.
	if (AgentConfig{}).Validate() == nil {
		t.Error("an empty instance id is invalid even without the environment agent")
	}
}

func TestTunablesDefaultsAndOverrides(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	cfg := MustGetConfig()
	tn := cfg.Tunables
	if tn.SSEMaxLifetime != 30*time.Minute || tn.EventStandDeployTimeout != 20*time.Minute || tn.LiveScreenLinkMaxTTL != 1440*time.Hour ||
		tn.EventDefaultMaxTeamSize != 5 || tn.FlagAnswerMaxBytes != 512 || tn.ImageMaxPixels != 16000000 || len(tn.SMTPAllowedPorts) != 4 || tn.SMTPAllowedPorts[2] != 587 ||
		tn.MailMaxRateWait != 20*time.Second || tn.MailQuotaWindow != 24*time.Hour || tn.AvatarMaxBytes != 5<<20 ||
		tn.EmailImageUploadMaxBytes != 10<<20 || tn.EmailImageMaxBytes != 300<<10 || tn.EmailImageMaxWidth != 1200 {
		t.Fatalf("defaults drifted from the env template: %+v", tn)
	}
	if cfg.Auth.SetupTokenTTL != 168*time.Hour || cfg.LabSession.TTL != 24*time.Hour ||
		cfg.Exercise.TestDeployTTL != 2*time.Hour || cfg.Exercise.TestDeployTTLMax != 8*time.Hour {
		t.Fatalf("TTL defaults drifted: %v %v", cfg.Auth.SetupTokenTTL, cfg.LabSession.TTL)
	}
	t.Setenv("SSE_MAX_LIFETIME", "5m")
	t.Setenv("SETUP_TOKEN_TTL", "1h")
	t.Setenv("LAB_SESSION_TTL", "2h")
	cfg = MustGetConfig()
	if cfg.Tunables.SSEMaxLifetime != 5*time.Minute || cfg.Auth.SetupTokenTTL != time.Hour || cfg.LabSession.TTL != 2*time.Hour {
		t.Fatal("env overrides are not read")
	}
	bad := cfg.Tunables
	bad.AvatarMaxBytes = 0
	if bad.Validate() == nil {
		t.Fatal("a zero upload limit must be rejected")
	}
}

func TestAuthWeaknesses(t *testing.T) {
	strong := "0123456789abcdef0123456789abcdef"
	other := "fedcba9876543210fedcba9876543210"
	ok := AuthConfig{TokenSignature: strong, OAuth: OAuthConfig{StateSignature: other}, Recaptcha: RecaptchaConfig{Score: 0.5}}
	if w := ok.Weaknesses(); len(w) != 0 {
		t.Fatalf("a strong configuration reported %v", w)
	}
	for name, mutate := range map[string]func(*AuthConfig){
		"short jwt secret":        func(c *AuthConfig) { c.TokenSignature = "short" },
		"empty jwt secret":        func(c *AuthConfig) { c.TokenSignature = "" },
		"short oauth secret":      func(c *AuthConfig) { c.OAuth.StateSignature = "short" },
		"google without state":    func(c *AuthConfig) { c.OAuth.StateSignature = ""; c.OAuth.Google.ClientID = "id" },
		"secrets reused":          func(c *AuthConfig) { c.OAuth.StateSignature = strong },
		"recaptcha score zero":    func(c *AuthConfig) { c.Recaptcha.Score = 0 },
		"recaptcha score too low": func(c *AuthConfig) { c.Recaptcha.Score = 0.1 },
	} {
		c := ok
		mutate(&c)
		if len(c.Weaknesses()) == 0 {
			t.Errorf("%s was not reported", name)
		}
	}
	// No Google client: an empty OAuth secret is just "Google off".
	c := ok
	c.OAuth.StateSignature = ""
	if w := c.Weaknesses(); len(w) != 0 {
		t.Errorf("Google not configured must not be a weakness: %v", w)
	}
}

func TestSessionAndDocsDefaults(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	cfg := MustGetConfig()
	if cfg.Auth.SessionIdleTTL != 12*time.Hour || cfg.Auth.SessionAbsoluteTTL != 168*time.Hour || cfg.Auth.SignupSetupTokenTTL != 24*time.Hour {
		t.Fatalf("session defaults: idle %v absolute %v signup setup %v", cfg.Auth.SessionIdleTTL, cfg.Auth.SessionAbsoluteTTL, cfg.Auth.SignupSetupTokenTTL)
	}
	if cfg.Auth.SessionMaxPerUser != 10 {
		t.Fatalf("SESSION_MAX_PER_USER default: %d", cfg.Auth.SessionMaxPerUser)
	}
	if !cfg.HTTPController.EnableSwaggerDocs {
		t.Fatal("docs are on in development")
	}
	for _, env := range []string{Production, "stage"} {
		t.Setenv("ENV", env)
		t.Setenv("JWT_TOKEN_SIGNATURE", "0123456789abcdef0123456789abcdef")
		if MustGetConfig().HTTPController.EnableSwaggerDocs {
			t.Fatalf("docs must be off in %s", env)
		}
	}
}

func TestPostgresDSNEscapesWhatNeedsEscaping(t *testing.T) {
	dsn := PostgresConfig{Host: "db.example.test", Port: "5432", User: "app user", Password: "p@ss:w/rd?#%", Database: "cyber ice", SSLMode: "verify-full"}.DSN()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("the DSN must parse: %v (%s)", err, dsn)
	}
	password, _ := parsed.User.Password()
	if parsed.User.Username() != "app user" || password != "p@ss:w/rd?#%" || parsed.Host != "db.example.test:5432" ||
		parsed.Path != "/cyber ice" || parsed.Query().Get("sslmode") != "verify-full" {
		t.Fatalf("parsed back wrongly: %s", dsn)
	}
	ipv6 := PostgresConfig{Host: "::1", Port: "5432", User: "u", Password: "p", Database: "d", SSLMode: "disable"}.DSN()
	if parsed, err = url.Parse(ipv6); err != nil || parsed.Host != "[::1]:5432" {
		t.Fatalf("IPv6 host: %s %v", ipv6, err)
	}
}

func TestPostgresDefaultsAreSafe(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	cfg := MustGetConfig()
	if cfg.Infrastructure.Postgres.SSLMode != "verify-full" {
		t.Fatalf("sslmode default = %q", cfg.Infrastructure.Postgres.SSLMode)
	}
	t.Setenv("POSTGRES_SSL_MODE", "disable")
	if got := MustGetConfig().Infrastructure.Postgres.SSLMode; got != "disable" {
		t.Fatalf("an operator may override it: %q", got)
	}
}

func TestErrorJournalConfig_DefaultsAndEnv(t *testing.T) {
	setTestHosts(t)
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	cfg := MustGetConfig()
	ej := cfg.ErrorJournal
	if ej.SamplesPerGroup != 5 || ej.Retention != 720*time.Hour || ej.NotifyCooldown != 15*time.Minute ||
		ej.SpikeThreshold != 20 || ej.SpikeWindow != 5*time.Minute || ej.BufferSize != 1024 ||
		ej.QueueStallAfter != 5*time.Minute || ej.QueueBacklogLimit != 1000 || ej.CertExpiryWarn != 336*time.Hour ||
		ej.AgentOfflineAfter != 2*time.Minute || ej.WatchInterval != time.Minute || ej.NotFoundFlushInterval != 10*time.Second {
		t.Fatalf("error journal defaults: got %+v", ej)
	}
	if cfg.Telegram.BotToken != "" {
		t.Fatal("the Telegram channel must be off without TELEGRAM_BOT_TOKEN")
	}

	t.Setenv("TELEGRAM_BOT_TOKEN", "123:abc")
	t.Setenv("ERROR_JOURNAL_RETENTION", "48h")
	cfg = MustGetConfig()
	if cfg.Telegram.BotToken != "123:abc" || cfg.ErrorJournal.Retention != 48*time.Hour {
		t.Fatalf("error journal env: got %+v / token set %v", cfg.ErrorJournal, cfg.Telegram.BotToken != "")
	}
}

func TestErrorJournalConfig_ValidateRejectsZero(t *testing.T) {
	good := ErrorJournalConfig{
		SamplesPerGroup: 1, Retention: time.Hour, NotifyCooldown: time.Minute, SpikeThreshold: 1, SpikeWindow: time.Minute,
		BufferSize: 1, NotFoundFlushInterval: time.Second, QueueStallAfter: time.Minute, QueueBacklogLimit: 1,
		CertExpiryWarn: time.Hour, AgentOfflineAfter: time.Minute, WatchInterval: time.Minute,
	}
	if err := good.Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	for name, mutate := range map[string]func(*ErrorJournalConfig){
		"retention": func(c *ErrorJournalConfig) { c.Retention = 0 },
		"samples":   func(c *ErrorJournalConfig) { c.SamplesPerGroup = 0 },
		"buffer":    func(c *ErrorJournalConfig) { c.BufferSize = 0 },
		"cooldown":  func(c *ErrorJournalConfig) { c.NotifyCooldown = -time.Second },
	} {
		c := good
		mutate(&c)
		if c.Validate() == nil {
			t.Errorf("%s: zero must be rejected", name)
		}
	}
}

func TestValidateSession(t *testing.T) {
	good := AuthConfig{
		SessionEncryptionKey:        "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f",
		RenderSecret:                "0123456789abcdef0123456789abcdef-render-secret",
		SessionIdleTTL:              12 * time.Hour,
		SessionAbsoluteTTL:          168 * time.Hour,
		SessionRevocationStaleAfter: 30 * time.Second,
	}
	if err := good.ValidateSession(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*AuthConfig){
		"no key":            func(c *AuthConfig) { c.SessionEncryptionKey = "" },
		"no render secret":  func(c *AuthConfig) { c.RenderSecret = "" },
		"short render":      func(c *AuthConfig) { c.RenderSecret = "short" },
		"short key":         func(c *AuthConfig) { c.SessionEncryptionKey = "abcd" },
		"idle too short":    func(c *AuthConfig) { c.SessionIdleTTL = time.Second },
		"absolute < idle":   func(c *AuthConfig) { c.SessionAbsoluteTTL = time.Hour },
		"stale limit small": func(c *AuthConfig) { c.SessionRevocationStaleAfter = time.Second },
	} {
		c := good
		mutate(&c)
		if c.ValidateSession() == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// The base domain is the only host input: every host derives from it.
func TestMustGetConfig_HostsFromDomain(t *testing.T) {
	setTestHosts(t)
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	t.Setenv("DOMAIN", "base.example")
	cfg := MustGetConfig()
	h := cfg.Auth.Hosts
	if h.Root != "base.example" || h.API != "api.base.example" || h.ID != "id.base.example" || h.Admin != "admin.base.example" ||
		h.Exercises != "exercises.base.example" || h.EventDomain != "base.example" {
		t.Fatalf("Hosts: got %+v", h)
	}
}

func TestExerciseConfigLabSweepBounds(t *testing.T) {
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	got := MustGetConfig().Exercise
	if got.LabSweepInterval != 30*time.Second || got.LabSweepGrace != 15*time.Minute || got.Validate() != nil {
		t.Fatalf("defaults: %+v", got)
	}
	for _, d := range []time.Duration{0, -time.Minute, 5 * time.Second, 25 * time.Hour} {
		bad := got
		bad.LabSweepInterval = d
		if bad.Validate() == nil {
			t.Errorf("interval %v accepted", d)
		}
		bad = got
		bad.LabSweepGrace = d
		if bad.Validate() == nil {
			t.Errorf("grace %v accepted", d)
		}
	}
	short := got
	short.LabSweepGrace = 30 * time.Second
	if short.Validate() == nil {
		t.Error("a grace under a minute accepted: the sweep must not race a group that is still being created")
	}
}

// Every new setting is optional: the default configuration starts without them, and each is read from its own variable.
func TestMustGetConfig_SiteLinks(t *testing.T) {
	setTestHosts(t)
	t.Setenv("RECAPTCHA_SECRET", "rsecret")
	got := MustGetConfig().Auth
	if got.MainSiteURL != "" || got.TermsURL != "" || got.PrivacyURL != "" {
		t.Fatalf("defaults must be empty: %+v", got)
	}
	t.Setenv("MAIN_SITE_URL", "https://example.org")
	t.Setenv("TERMS_URL", "https://example.org/terms")
	t.Setenv("PRIVACY_URL", "https://example.org/privacy")
	got = MustGetConfig().Auth
	if got.MainSiteURL != "https://example.org" || got.TermsURL != "https://example.org/terms" || got.PrivacyURL != "https://example.org/privacy" {
		t.Fatalf("read: %+v", got)
	}
}
