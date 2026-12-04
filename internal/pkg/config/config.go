package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"findJobs/internal/pkg/resilience"
)

type Config struct {
	Environment string
	Server      ServerConfig
	Database    DatabaseConfig
	Redis       RedisConfig
	IAM         IAMConfig
	RateLimit   RateLimitConfig
	// PlatformAdminIDs are the IAM ecosystem IDs (JWT sub) allowed into the
	// findJobs /admin routes. Separate from IAM's own admin list.
	PlatformAdminIDs []string
	Session          SessionConfig
	Resilience       resilience.ResilienceConfig
	// FXEndpoint returns exchange rates with INR as the base (open.er-api.com format).
	FXEndpoint string
	// StorageDir is where the local-disk ObjectStore keeps uploads (when no S3 bucket is set).
	StorageDir string
	// S3 is an S3-compatible bucket for uploads (Cloudflare R2 and the like);
	// empty Bucket keeps the local disk.
	S3            S3Config
	ReferenceS3   S3Config
	ReferenceSync time.Duration
	Razorpay      RazorpayConfig
	// JobPostFeePaise is the paid job-post fee (₹2 by default). It comes from
	// here for now, not the admin settings; 0 publishes paid posts free.
	JobPostFeePaise int64
	// LegalDocuments are the mandatory documents at their current versions,
	// from LEGAL_DOCUMENTS ("terms:2026-11-02,privacy:2026-11-02,cookies:2026-11-02").
	// A user must accept each current version to use the app; empty: no gate.
	LegalDocuments []LegalDocument
}

// LegalDocument is one entry of LEGAL_DOCUMENTS.
type LegalDocument struct {
	ID, Version string
}

// S3Config is the uploads bucket. Endpoint, bucket and both keys are set
// together, or none. R2: endpoint https://<account id>.r2.cloudflarestorage.com, region auto.
type S3Config struct {
	Endpoint, Region, Bucket, AccessKeyID, SecretAccessKey string
}

// RazorpayConfig is the payment gateway account. All three are set together,
// or none: without them wallets are readable but top-ups return 503.
type RazorpayConfig struct {
	KeyID         string
	KeySecret     string
	WebhookSecret string // set per webhook in the Razorpay dashboard
}

type SessionConfig struct {
	// TokenEncKeys is "kid:base64key[,...]" (32-byte keys); the first one
	// encrypts IAM tokens at rest. Required: there is deliberately no default.
	TokenEncKeys string
	// IdleTimeout ends sessions unused this long (IAM's 30-day absolute limit still applies).
	IdleTimeout time.Duration
}

type ServerConfig struct {
	Port            string
	Host            string
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration
	ShutdownTimeout time.Duration
	HTTP3CertFile   string
	HTTP3KeyFile    string
	// TrustedProxies are the CIDRs/IPs (SvelteKit server, Cloudflare) whose
	// X-Forwarded-For is believed. Empty: trust none, use the TCP peer.
	TrustedProxies []string
}

type DatabaseConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	DBName   string
	SSLMode  string
	// MaxConns caps the pool; MinConns are kept open even when idle. Every
	// instance can hold MaxConns, so instances × MaxConns must stay under
	// Postgres's max_connections (100 by default).
	MaxConns        int
	MinConns        int
	ConnMaxLifetime time.Duration
	// StatementTimeout makes Postgres cancel any statement running longer
	// (lock waits included). 0 disables it. Migrations always run without it.
	StatementTimeout time.Duration
}

type RedisConfig struct {
	Host         string
	Port         int
	Password     string
	DB           int
	MaxRetries   int
	PoolSize     int
	MinIdleConns int
	DialTimeout  time.Duration
}

type IAMConfig struct {
	Endpoint string // IAM base URL, server-to-server
	AppID    string // this app's id registered in IAM_ALLOWED_APPS
	Issuer   string // must match IAM's JWT_ISSUER
	Audience string // IAM tokens always carry aud "app-registry"
}

type RateLimitConfig struct {
	RequestsPerMinute int
	Burst             int
}

// Environments the code distinguishes: "dev" relaxes the Secure cookie flag
// and logs to the console; "prod" enables the safety checks in validate.
const (
	EnvDev  = "dev"
	EnvProd = "prod"
)

// Defaults that are only acceptable in dev.
const (
	devDBPassword = "dbpass"
	// devTokenKey is the dev-only key committed in docker-compose.yml.
	devTokenKey = "swISuuCHgTpq4kwV3Rc6UqWdjxuB2Ko4spxYswfM9wM="
)

// Load reads the configuration from the environment. It fails, listing every
// problem at once, when ENVIRONMENT is missing or unknown, when a value can't
// be parsed, or when prod is configured with dev-only settings.
func Load() (*Config, error) {
	l := &loader{}
	cfg := &Config{
		Environment: os.Getenv("ENVIRONMENT"),
		Server: ServerConfig{
			Port:            l.str("SERVER_PORT", "8081"),
			Host:            l.str("SERVER_HOST", "0.0.0.0"),
			ReadTimeout:     l.duration("SERVER_READ_TIMEOUT", 15*time.Second),
			WriteTimeout:    l.duration("SERVER_WRITE_TIMEOUT", 15*time.Second),
			ShutdownTimeout: l.duration("SERVER_SHUTDOWN_TIMEOUT", 10*time.Second),
			HTTP3CertFile:   os.Getenv("SERVER_HTTP3_CERT_FILE"),
			HTTP3KeyFile:    os.Getenv("SERVER_HTTP3_KEY_FILE"),
			TrustedProxies:  getEnvList("TRUSTED_PROXIES"),
		},
		Database: DatabaseConfig{
			Host:             l.str("DB_HOST", "localhost"),
			Port:             l.int("DB_PORT", 5432),
			Username:         l.str("DB_USERNAME", "dbuser"),
			Password:         l.str("DB_PASSWORD", devDBPassword),
			DBName:           l.str("DB_NAME", "jportal"),
			SSLMode:          l.str("DB_SSL_MODE", "disable"),
			MaxConns:         l.int("DB_MAX_CONNS", 25),
			MinConns:         l.int("DB_MIN_CONNS", 2),
			ConnMaxLifetime:  l.duration("DB_CONN_MAX_LIFETIME", 5*time.Minute),
			StatementTimeout: l.duration("DB_STATEMENT_TIMEOUT", 10*time.Second),
		},
		Redis: RedisConfig{
			Host:         l.str("REDIS_HOST", "localhost"),
			Port:         l.int("REDIS_PORT", 6379),
			Password:     l.str("REDIS_PASSWORD", ""),
			DB:           l.int("REDIS_DB", 0),
			MaxRetries:   l.int("REDIS_MAX_RETRIES", 3),
			PoolSize:     l.int("REDIS_POOL_SIZE", 10),
			MinIdleConns: l.int("REDIS_MIN_IDLE_CONNS", 5),
			DialTimeout:  l.duration("REDIS_DIAL_TIMEOUT", 5*time.Second),
		},
		IAM: IAMConfig{
			Endpoint: l.str("IAM_ENDPOINT", "http://localhost:8080"),
			AppID:    l.str("IAM_APP_ID", "jportal"),
			Issuer:   l.str("IAM_ISSUER", "https://auth.company.com"),
			Audience: l.str("IAM_AUDIENCE", "app-registry"),
		},
		RateLimit: RateLimitConfig{
			RequestsPerMinute: l.int("RATE_LIMIT_RPM", 100),
			Burst:             l.int("RATE_LIMIT_BURST", 20),
		},
		PlatformAdminIDs: getEnvList("PLATFORM_ADMIN_IDS"),
		FXEndpoint:       l.str("FX_ENDPOINT", "https://open.er-api.com/v6/latest/INR"),
		StorageDir:       l.str("STORAGE_DIR", "./uploads"),
		S3: S3Config{
			Endpoint:        os.Getenv("S3_ENDPOINT"),
			Region:          l.str("S3_REGION", "auto"),
			Bucket:          os.Getenv("S3_BUCKET"),
			AccessKeyID:     os.Getenv("S3_ACCESS_KEY_ID"),
			SecretAccessKey: os.Getenv("S3_SECRET_ACCESS_KEY"),
		},
		ReferenceS3: S3Config{
			Endpoint:        os.Getenv("REFERENCE_S3_ENDPOINT"),
			Region:          l.str("REFERENCE_S3_REGION", "auto"),
			Bucket:          os.Getenv("REFERENCE_S3_BUCKET"),
			AccessKeyID:     os.Getenv("REFERENCE_S3_ACCESS_KEY_ID"),
			SecretAccessKey: os.Getenv("REFERENCE_S3_SECRET_ACCESS_KEY"),
		},
		ReferenceSync: l.duration("REFERENCE_SYNC_INTERVAL", 5*time.Minute),
		Razorpay: RazorpayConfig{
			KeyID:         os.Getenv("RAZORPAY_KEY_ID"),
			KeySecret:     os.Getenv("RAZORPAY_KEY_SECRET"),
			WebhookSecret: os.Getenv("RAZORPAY_WEBHOOK_SECRET"),
		},
		JobPostFeePaise: int64(l.int("JOB_POST_FEE_PAISE", 200)),
		LegalDocuments:  l.legalDocuments("LEGAL_DOCUMENTS"),
		Session: SessionConfig{
			TokenEncKeys: os.Getenv("TOKEN_ENC_KEYS"),
			IdleTimeout:  l.duration("SESSION_IDLE_TIMEOUT", 168*time.Hour),
		},
		Resilience: resilience.ResilienceConfig{
			CircuitFailureThreshold: l.int("RESILIENCE_CIRCUIT_FAILURE_THRESHOLD", 5),
			CircuitRecoveryTimeout:  l.duration("RESILIENCE_CIRCUIT_RECOVERY_TIMEOUT", 30*time.Second),
			CircuitSuccessThreshold: l.int("RESILIENCE_CIRCUIT_SUCCESS_THRESHOLD", 3),
			RetryMaxRetries:         l.int("RESILIENCE_RETRY_MAX_RETRIES", 3),
			RetryBackoffBase:        l.duration("RESILIENCE_RETRY_BACKOFF_BASE", 100*time.Millisecond),
			RetryBackoffMax:         l.duration("RESILIENCE_RETRY_BACKOFF_MAX", 5*time.Second),
			RetryJitterPercentage:   l.int("RESILIENCE_RETRY_JITTER_PERCENTAGE", 15),
			RetryTimeout:            l.duration("RESILIENCE_RETRY_TIMEOUT", 30*time.Second),
		},
	}
	if !allSetOrNone(cfg.Server.HTTP3CertFile, cfg.Server.HTTP3KeyFile) {
		l.errs = append(l.errs, errors.New("set SERVER_HTTP3_CERT_FILE and SERVER_HTTP3_KEY_FILE together, or neither"))
	}
	if err := errors.Join(append(append(l.errs, cfg.validatePool()...), cfg.validate()...)...); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}
	return cfg, nil
}

// validatePool checks the DB pool sizes, the gateway keys and the job-post fee in every environment.
func (c *Config) validatePool() []error {
	var errs []error
	if c.Database.MaxConns < 1 {
		errs = append(errs, fmt.Errorf("DB_MAX_CONNS must be at least 1, got %d", c.Database.MaxConns))
	}
	if c.Database.MinConns < 0 || c.Database.MinConns > c.Database.MaxConns {
		errs = append(errs, fmt.Errorf("DB_MIN_CONNS must be 0 to DB_MAX_CONNS (%d), got %d", c.Database.MaxConns, c.Database.MinConns))
	}
	if rp := c.Razorpay; (rp.KeyID == "") != (rp.KeySecret == "") || (rp.KeyID == "") != (rp.WebhookSecret == "") {
		errs = append(errs, errors.New("set RAZORPAY_KEY_ID, RAZORPAY_KEY_SECRET and RAZORPAY_WEBHOOK_SECRET together, or none of them"))
	}
	if s := c.S3; !allSetOrNone(s.Endpoint, s.Bucket, s.AccessKeyID, s.SecretAccessKey) {
		errs = append(errs, errors.New("set S3_ENDPOINT, S3_BUCKET, S3_ACCESS_KEY_ID and S3_SECRET_ACCESS_KEY together, or none of them"))
	}
	if s := c.ReferenceS3; !allSetOrNone(s.Endpoint, s.Bucket, s.AccessKeyID, s.SecretAccessKey) {
		errs = append(errs, errors.New(
			"set REFERENCE_S3_ENDPOINT, REFERENCE_S3_BUCKET, REFERENCE_S3_ACCESS_KEY_ID and REFERENCE_S3_SECRET_ACCESS_KEY together, or none of them",
		))
	} else if s.Bucket != "" {
		endpoint, err := url.Parse(s.Endpoint)
		if err != nil || endpoint.Host == "" || endpoint.User != nil || endpoint.RawQuery != "" ||
			endpoint.Fragment != "" || (endpoint.Scheme != "https" && (endpoint.Scheme != "http" || c.Environment == EnvProd)) {
			errs = append(errs, errors.New("REFERENCE_S3_ENDPOINT must be an HTTP(S) URL and use HTTPS in prod"))
		}
		if s.Bucket == c.S3.Bucket &&
			strings.EqualFold(strings.TrimRight(s.Endpoint, "/"), strings.TrimRight(c.S3.Endpoint, "/")) {
			errs = append(errs, errors.New("REFERENCE_S3_BUCKET must be separate from the private upload bucket"))
		}
		if c.ReferenceSync <= 0 {
			errs = append(errs, errors.New("REFERENCE_SYNC_INTERVAL must be positive"))
		}
	}
	// The same bound as every admin-set fee (settings.MaxFeePaise).
	if c.JobPostFeePaise < 0 || c.JobPostFeePaise > 10_000_000 {
		errs = append(errs, fmt.Errorf("JOB_POST_FEE_PAISE must be 0 to 10000000 (paise), got %d", c.JobPostFeePaise))
	}
	return errs
}

func allSetOrNone(values ...string) bool {
	set := 0
	for _, v := range values {
		if v != "" {
			set++
		}
	}
	return set == 0 || set == len(values)
}

// validate checks the environment, and in prod rejects dev-only settings.
func (c *Config) validate() []error {
	switch c.Environment {
	case EnvDev:
		return nil
	case EnvProd:
	case "":
		return []error{errors.New("ENVIRONMENT is required (dev or prod)")}
	default:
		return []error{fmt.Errorf("ENVIRONMENT must be dev or prod, got %q", c.Environment)}
	}
	var errs []error
	if c.Database.Password == devDBPassword {
		errs = append(errs, errors.New("DB_PASSWORD is the dev default; set a real password in prod"))
	}
	if c.Database.SSLMode == "disable" {
		errs = append(errs, errors.New("DB_SSL_MODE=disable is not allowed in prod; use require or verify-full"))
	}
	if c.Session.TokenEncKeys == "" {
		errs = append(errs, errors.New("TOKEN_ENC_KEYS is required"))
	} else if strings.Contains(c.Session.TokenEncKeys, devTokenKey) {
		errs = append(errs, errors.New("TOKEN_ENC_KEYS contains the dev key from docker-compose.yml; use a key from the secret manager in prod"))
	}
	// In prod, IAM credentials and tokens are sent to the endpoint; require HTTPS.
	if !strings.HasPrefix(c.IAM.Endpoint, "https://") {
		errs = append(errs, errors.New("IAM_ENDPOINT must use https:// in prod; credentials must not be sent over cleartext"))
	}
	return errs
}

// loader reads environment variables, recording a value that fails to parse
// instead of silently using the default.
type loader struct {
	errs []error
}

func (l *loader) str(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

func (l *loader) int(key string, defaultValue int) int {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("%s=%q is not an integer", key, value))
	}
	return n
}

func (l *loader) duration(key string, defaultValue time.Duration) time.Duration {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("%s=%q is not a duration (e.g. 15s, 5m, 168h)", key, value))
	}
	return d
}

// getEnvList splits a comma-separated variable, dropping blanks.
var (
	legalDocID      = regexp.MustCompile(`^[a-z][a-z0-9-]{0,29}$`)
	legalDocVersion = regexp.MustCompile(`^[A-Za-z0-9._-]{1,40}$`)
)

// legalDocuments parses "id:version,..." (each id once).
func (l *loader) legalDocuments(key string) []LegalDocument {
	var docs []LegalDocument
	seen := map[string]bool{}
	for _, item := range getEnvList(key) {
		id, version, _ := strings.Cut(item, ":")
		if !legalDocID.MatchString(id) || !legalDocVersion.MatchString(version) || seen[id] {
			l.errs = append(l.errs, fmt.Errorf("%s: %q must be a unique id:version, e.g. terms:2026-11-02", key, item)) //goperfcheck:ignore
			continue
		}
		seen[id] = true
		docs = append(docs, LegalDocument{ID: id, Version: version})
	}
	return docs
}

func getEnvList(key string) []string {
	var list []string
	for _, item := range strings.Split(os.Getenv(key), ",") {
		if item = strings.TrimSpace(item); item != "" {
			list = append(list, item)
		}
	}
	return list
}
