package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds validated runtime configuration for the Go backend.
// Secrets such as DatabaseURL are redacted in LogValue() and Redacted().
type Config struct {
	AppEnv             string
	HTTPHost           string
	HTTPPort           int
	DatabaseURL        string
	DBMaxConns         int32
	DBMinConns         int32
	DBMaxConnLifetime  time.Duration
	DBMaxConnIdleTime  time.Duration
	DBConnectTimeout   time.Duration
	DBQueryTimeout     time.Duration
	HTTPReadTimeout    time.Duration
	HTTPWriteTimeout   time.Duration
	HTTPIdleTimeout    time.Duration
	HTTPMaxBodyBytes   int64
	ShutdownTimeout    time.Duration
	LogLevel           slog.Level
	CORSAllowedOrigins []string
	TrustedProxies     []netip.Prefix

	// Phase 2: Authentication provider, JWKS, sessions, CSRF & rate limiting
	AuthProvider           string
	SupabaseURL            string
	SupabaseAnonKey        string
	SupabaseServiceRoleKey string
	AuthIssuer             string
	AuthAudience           string
	AuthJWKSURL            string
	AuthHTTPTimeout        time.Duration
	CookieSecure           bool
	CookieDomain           string
	CookiePath             string
	AccessTokenTTL         time.Duration
	RefreshTokenTTL        time.Duration
	CSRFSecret             string
	AuthRateLimitPerMin    int
	LocalDevSeedUsers      bool

	// Sprint A1: Private storage & file scanning
	StorageProvider      string
	LocalStorageDir      string
	StorageResumesBucket string
	StorageAppealsBucket string
	FileScanner          string
	ClamAVAddr           string
	ClamAVTimeout        time.Duration

	// Meeting link allowlist and notification delivery.
	AllowedMeetingHosts      []string
	AllowPrivateMeetingHosts bool
	SuperadminEmail          string
	SuperadminPassword       string
	SMTP                     SMTPConfig
	Payment                  PaymentConfig
}

// Address returns the host:port listen address for the HTTP server.
func (c Config) Address() string {
	return fmt.Sprintf("%s:%d", c.HTTPHost, c.HTTPPort)
}

// LogValue implements slog.LogValuer to prevent leaking credentials in logs.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("app_env", c.AppEnv),
		slog.String("http_addr", c.Address()),
		slog.String("database_url", "[REDACTED]"),
		slog.Int("db_max_conns", int(c.DBMaxConns)),
		slog.Int("db_min_conns", int(c.DBMinConns)),
		slog.Duration("db_connect_timeout", c.DBConnectTimeout),
		slog.Duration("db_query_timeout", c.DBQueryTimeout),
		slog.Duration("http_read_timeout", c.HTTPReadTimeout),
		slog.Duration("http_write_timeout", c.HTTPWriteTimeout),
		slog.Duration("http_idle_timeout", c.HTTPIdleTimeout),
		slog.Int64("http_max_body_bytes", c.HTTPMaxBodyBytes),
		slog.Duration("shutdown_timeout", c.ShutdownTimeout),
		slog.String("log_level", c.LogLevel.String()),
		slog.Int("cors_allowed_origins_count", len(c.CORSAllowedOrigins)),
		slog.Int("trusted_proxies_count", len(c.TrustedProxies)),
		slog.String("auth_provider", c.AuthProvider),
		slog.String("supabase_url", c.SupabaseURL),
		slog.String("supabase_anon_key", redactIfSet(c.SupabaseAnonKey)),
		slog.String("supabase_service_role_key", redactIfSet(c.SupabaseServiceRoleKey)),
		slog.String("auth_issuer", c.AuthIssuer),
		slog.String("auth_audience", c.AuthAudience),
		slog.String("auth_jwks_url", c.AuthJWKSURL),
		slog.Bool("cookie_secure", c.CookieSecure),
		slog.String("csrf_secret", redactIfSet(c.CSRFSecret)),
		slog.Bool("local_dev_seed_users", c.LocalDevSeedUsers),
		slog.String("storage_provider", c.StorageProvider),
		slog.String("file_scanner", c.FileScanner),
		slog.Bool("email_enabled", c.SMTP.Enabled),
		slog.String("smtp_security", c.SMTP.Security),
	)
}

func redactIfSet(v string) string {
	if v == "" {
		return ""
	}
	return "[REDACTED]"
}

// Load reads configuration from process environment variables and validates all fields.
func Load() (Config, error) {
	return LoadFromLookup(os.LookupEnv)
}

// LoadFromLookup reads configuration using a custom lookup function (useful for testing).
func LoadFromLookup(lookup func(string) (string, bool)) (Config, error) {
	var errs []error

	getStr := func(key, def string) string {
		if v, ok := lookup(key); ok {
			return strings.TrimSpace(v)
		}
		return def
	}

	appEnv := strings.ToLower(getStr("APP_ENV", "local"))
	switch appEnv {
	case "local", "test", "staging", "production":
	default:
		errs = append(errs, fmt.Errorf("APP_ENV must be one of local, test, staging, production (got %q)", appEnv))
	}

	httpHost := getStr("HTTP_HOST", "127.0.0.1")
	if httpHost == "" {
		errs = append(errs, errors.New("HTTP_HOST must not be empty"))
	}

	httpPort, err := parseInt(getStr("HTTP_PORT", "8080"), "HTTP_PORT")
	if err != nil {
		errs = append(errs, err)
	} else if httpPort < 1 || httpPort > 65535 {
		errs = append(errs, fmt.Errorf("HTTP_PORT must be between 1 and 65535 (got %d)", httpPort))
	}

	dbURL := getStr("DATABASE_URL", "")
	if dbURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	} else if err := validatePostgresURL(dbURL); err != nil {
		errs = append(errs, fmt.Errorf("DATABASE_URL invalid: %w", err))
	}

	dbMaxConns, err := parseInt(getStr("DB_MAX_CONNS", "20"), "DB_MAX_CONNS")
	if err != nil {
		errs = append(errs, err)
	} else if dbMaxConns < 1 || dbMaxConns > 500 {
		errs = append(errs, fmt.Errorf("DB_MAX_CONNS must be between 1 and 500 (got %d)", dbMaxConns))
	}

	dbMinConns, err := parseInt(getStr("DB_MIN_CONNS", "2"), "DB_MIN_CONNS")
	if err != nil {
		errs = append(errs, err)
	} else if dbMinConns < 0 {
		errs = append(errs, fmt.Errorf("DB_MIN_CONNS must be >= 0 (got %d)", dbMinConns))
	}
	if dbMinConns > dbMaxConns && dbMaxConns >= 1 {
		errs = append(errs, fmt.Errorf("DB_MIN_CONNS (%d) cannot exceed DB_MAX_CONNS (%d)", dbMinConns, dbMaxConns))
	}

	dbMaxLifetime, err := parsePositiveDuration(getStr("DB_MAX_CONN_LIFETIME", "30m"), "DB_MAX_CONN_LIFETIME")
	if err != nil {
		errs = append(errs, err)
	}
	dbMaxIdleTime, err := parsePositiveDuration(getStr("DB_MAX_CONN_IDLE_TIME", "5m"), "DB_MAX_CONN_IDLE_TIME")
	if err != nil {
		errs = append(errs, err)
	}
	dbConnectTimeout, err := parsePositiveDuration(getStr("DB_CONNECT_TIMEOUT", "5s"), "DB_CONNECT_TIMEOUT")
	if err != nil {
		errs = append(errs, err)
	}
	dbQueryTimeout, err := parsePositiveDuration(getStr("DB_QUERY_TIMEOUT", "5s"), "DB_QUERY_TIMEOUT")
	if err != nil {
		errs = append(errs, err)
	}

	httpReadTimeout, err := parsePositiveDuration(getStr("HTTP_READ_TIMEOUT", "10s"), "HTTP_READ_TIMEOUT")
	if err != nil {
		errs = append(errs, err)
	}
	httpWriteTimeout, err := parsePositiveDuration(getStr("HTTP_WRITE_TIMEOUT", "15s"), "HTTP_WRITE_TIMEOUT")
	if err != nil {
		errs = append(errs, err)
	}
	httpIdleTimeout, err := parsePositiveDuration(getStr("HTTP_IDLE_TIMEOUT", "60s"), "HTTP_IDLE_TIMEOUT")
	if err != nil {
		errs = append(errs, err)
	}

	httpMaxBodyBytes, err := parseInt64(getStr("HTTP_MAX_BODY_BYTES", "1048576"), "HTTP_MAX_BODY_BYTES")
	if err != nil {
		errs = append(errs, err)
	} else if httpMaxBodyBytes < 1024 || httpMaxBodyBytes > 50*1024*1024 {
		errs = append(errs, fmt.Errorf("HTTP_MAX_BODY_BYTES must be between 1024 and 52428800 (got %d)", httpMaxBodyBytes))
	}

	shutdownTimeout, err := parsePositiveDuration(getStr("SHUTDOWN_TIMEOUT", "15s"), "SHUTDOWN_TIMEOUT")
	if err != nil {
		errs = append(errs, err)
	}

	logLevel, err := parseLogLevel(getStr("LOG_LEVEL", "info"))
	if err != nil {
		errs = append(errs, err)
	}

	corsOrigins, err := parseOrigins(getStr("CORS_ALLOWED_ORIGINS", ""))
	if err != nil {
		errs = append(errs, err)
	}

	trustedProxies, err := parseTrustedProxies(getStr("TRUSTED_PROXIES", ""))
	if err != nil {
		errs = append(errs, err)
	}

	authProvider := strings.ToLower(getStr("AUTH_PROVIDER", "local_test"))
	switch authProvider {
	case "local_test":
		if appEnv != "local" && appEnv != "test" {
			errs = append(errs, fmt.Errorf("AUTH_PROVIDER=local_test is prohibited in APP_ENV=%q", appEnv))
		}
	case "supabase", "postgres":
	default:
		errs = append(errs, fmt.Errorf("AUTH_PROVIDER must be 'local_test', 'postgres', or 'supabase' (got %q)", authProvider))
	}

	supabaseURL := strings.TrimRight(getStr("SUPABASE_URL", ""), "/")
	supabaseAnonKey := getStr("SUPABASE_ANON_KEY", "")
	supabaseServiceKey := getStr("SUPABASE_SERVICE_ROLE_KEY", "")
	authIssuer := getStr("AUTH_ISSUER", "")
	authAudience := getStr("AUTH_AUDIENCE", "authenticated")
	authJWKSURL := getStr("AUTH_JWKS_URL", "")

	if authProvider == "supabase" {
		if supabaseURL == "" {
			errs = append(errs, errors.New("SUPABASE_URL is required when AUTH_PROVIDER=supabase"))
		} else if err := validateProviderURL(supabaseURL, appEnv == "staging" || appEnv == "production"); err != nil {
			errs = append(errs, fmt.Errorf("SUPABASE_URL invalid: %w", err))
		}
		if supabaseAnonKey == "" {
			errs = append(errs, errors.New("SUPABASE_ANON_KEY is required when AUTH_PROVIDER=supabase"))
		}
		if supabaseServiceKey == "" {
			errs = append(errs, errors.New("SUPABASE_SERVICE_ROLE_KEY is required when AUTH_PROVIDER=supabase"))
		}
		if authIssuer == "" && supabaseURL != "" {
			authIssuer = supabaseURL + "/auth/v1"
		}
		if authJWKSURL == "" && supabaseURL != "" {
			authJWKSURL = supabaseURL + "/auth/v1/.well-known/jwks.json"
		}
		if authIssuer == "" {
			errs = append(errs, errors.New("AUTH_ISSUER is required when AUTH_PROVIDER=supabase"))
		}
		if authJWKSURL == "" {
			errs = append(errs, errors.New("AUTH_JWKS_URL is required when AUTH_PROVIDER=supabase"))
		} else if err := validateJWKSURL(authJWKSURL, supabaseURL, appEnv == "staging" || appEnv == "production"); err != nil {
			errs = append(errs, fmt.Errorf("AUTH_JWKS_URL invalid: %w", err))
		}
		if authAudience == "" {
			errs = append(errs, errors.New("AUTH_AUDIENCE is required when AUTH_PROVIDER=supabase"))
		}
	} else {
		if authIssuer == "" {
			if authProvider == "postgres" {
				authIssuer = "pmrg-postgres-auth"
			} else {
				authIssuer = "pmrg-local-test-auth"
			}
		}
		if authAudience == "" {
			authAudience = "authenticated"
		}
	}

	authHTTPTimeout, err := parsePositiveDuration(getStr("AUTH_HTTP_TIMEOUT", "5s"), "AUTH_HTTP_TIMEOUT")
	if err != nil {
		errs = append(errs, err)
	}

	defaultCookieSecure := "true"
	if appEnv == "local" || appEnv == "test" {
		defaultCookieSecure = "false"
	}
	cookieSecure, err := parseBool(getStr("COOKIE_SECURE", defaultCookieSecure), "COOKIE_SECURE")
	if err != nil {
		errs = append(errs, err)
	} else if !cookieSecure && (appEnv == "staging" || appEnv == "production") {
		errs = append(errs, fmt.Errorf("COOKIE_SECURE=false is prohibited in APP_ENV=%q", appEnv))
	}

	cookieDomain := getStr("COOKIE_DOMAIN", "")
	cookiePath := getStr("COOKIE_PATH", "/api/v1")
	if cookiePath == "" || !strings.HasPrefix(cookiePath, "/") {
		errs = append(errs, errors.New("COOKIE_PATH must start with '/'"))
	}

	accessTokenTTL, err := parsePositiveDuration(getStr("ACCESS_TOKEN_TTL", "15m"), "ACCESS_TOKEN_TTL")
	if err != nil {
		errs = append(errs, err)
	}
	refreshTokenTTL, err := parsePositiveDuration(getStr("REFRESH_TOKEN_TTL", "168h"), "REFRESH_TOKEN_TTL")
	if err != nil {
		errs = append(errs, err)
	}

	csrfSecret := getStr("CSRF_SECRET", "")
	if csrfSecret == "" {
		if appEnv == "local" || appEnv == "test" {
			csrfSecret = "pmrg-local-dev-csrf-secret-not-for-prod-32b"
		} else {
			errs = append(errs, errors.New("CSRF_SECRET is required in staging and production"))
		}
	} else if len(csrfSecret) < 32 {
		errs = append(errs, errors.New("CSRF_SECRET must be at least 32 characters"))
	}

	authRateLimit, err := parseInt(getStr("AUTH_RATE_LIMIT_PER_MIN", "10"), "AUTH_RATE_LIMIT_PER_MIN")
	if err != nil {
		errs = append(errs, err)
	} else if authRateLimit < 1 || authRateLimit > 1000 {
		errs = append(errs, fmt.Errorf("AUTH_RATE_LIMIT_PER_MIN must be between 1 and 1000 (got %d)", authRateLimit))
	} else if authRateLimit > 10 && ((appEnv != "local" && appEnv != "test") ||
		authProvider != "local_test" || ValidateLocalDevSeedDatabaseURL(dbURL) != nil ||
		supabaseURL != "" || supabaseAnonKey != "" || supabaseServiceKey != "") {
		errs = append(errs, errors.New("elevated AUTH_RATE_LIMIT_PER_MIN is restricted to synthetic local databases and authentication"))
	}

	localDevSeedUsers, err := parseBool(getStr("LOCAL_DEV_SEED_USERS", "false"), "LOCAL_DEV_SEED_USERS")
	if err != nil {
		errs = append(errs, err)
	} else if localDevSeedUsers {
		if appEnv != "local" && appEnv != "test" {
			errs = append(errs, fmt.Errorf("LOCAL_DEV_SEED_USERS=true is prohibited in APP_ENV=%q", appEnv))
		}
		if authProvider != "local_test" {
			errs = append(errs, fmt.Errorf("LOCAL_DEV_SEED_USERS=true requires AUTH_PROVIDER=local_test (got %q)", authProvider))
		}
		if dbURL != "" {
			if err := ValidateLocalDevSeedDatabaseURL(dbURL); err != nil {
				errs = append(errs, fmt.Errorf("LOCAL_DEV_SEED_USERS=true prohibited against unauthorized database: %w", err))
			}
		}
	}

	clamAVAddr := getStr("CLAMAV_ADDR", "")
	clamAVTimeout, err := parsePositiveDuration(getStr("CLAMAV_TIMEOUT", "10s"), "CLAMAV_TIMEOUT")
	if err != nil {
		errs = append(errs, err)
	}

	defaultStorageProvider := "local"
	defaultFileScanner := "local_test"
	if appEnv == "staging" || appEnv == "production" {
		defaultStorageProvider = "supabase"
		if clamAVAddr != "" {
			defaultFileScanner = "clamav"
		} else {
			defaultFileScanner = "pdf_guard"
		}
	}

	storageProvider := strings.ToLower(getStr("STORAGE_PROVIDER", defaultStorageProvider))
	switch storageProvider {
	case "local":
		if appEnv != "local" && appEnv != "test" {
			errs = append(errs, fmt.Errorf("STORAGE_PROVIDER=local is prohibited in APP_ENV=%q", appEnv))
		}
	case "supabase":
		if supabaseURL == "" || supabaseServiceKey == "" {
			errs = append(errs, errors.New("SUPABASE_URL and SUPABASE_SERVICE_ROLE_KEY are required when STORAGE_PROVIDER=supabase"))
		}
	default:
		errs = append(errs, fmt.Errorf("STORAGE_PROVIDER must be 'local' or 'supabase' (got %q)", storageProvider))
	}

	localStorageDir := getStr("LOCAL_STORAGE_DIR", "")
	if storageProvider == "local" && localStorageDir == "" {
		localStorageDir = os.TempDir() + string(os.PathSeparator) + "pmrg-local-storage"
	}

	fileScanner := strings.ToLower(getStr("FILE_SCANNER", defaultFileScanner))
	switch fileScanner {
	case "local_test":
		if appEnv != "local" && appEnv != "test" {
			errs = append(errs, fmt.Errorf("FILE_SCANNER=local_test is prohibited in APP_ENV=%q", appEnv))
		}
	case "none", "clamav", "pdf_guard":
	default:
		errs = append(errs, fmt.Errorf("FILE_SCANNER must be 'local_test', 'pdf_guard', 'clamav', or 'none' (got %q)", fileScanner))
	}
	if fileScanner == "clamav" && clamAVAddr == "" {
		clamAVAddr = "127.0.0.1:3310"
	}

	rawMeetingHosts := getStr("MEETING_ALLOWED_HOSTS", "meet.google.com,teams.microsoft.com,zoom.us")
	var allowedMeetingHosts []string
	for _, part := range strings.Split(rawMeetingHosts, ",") {
		h := strings.ToLower(strings.TrimSpace(part))
		if h != "" {
			allowedMeetingHosts = append(allowedMeetingHosts, h)
		}
	}
	allowPrivateMeetingHosts, err := parseBool(getStr("ALLOW_PRIVATE_MEETING_HOSTS", "false"), "ALLOW_PRIVATE_MEETING_HOSTS")
	if err != nil {
		errs = append(errs, err)
	}
	if allowPrivateMeetingHosts && appEnv != "local" && appEnv != "test" {
		errs = append(errs, fmt.Errorf("ALLOW_PRIVATE_MEETING_HOSTS=true is prohibited in APP_ENV=%q", appEnv))
	}
	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}

	superadminEmail := strings.ToLower(strings.TrimSpace(getStr("SUPERADMIN_EMAIL", "")))
	superadminPassword, _ := lookup("SUPERADMIN_PASSWORD")
	if superadminEmail != "" || superadminPassword != "" {
		if superadminEmail == "" || len(superadminPassword) < 8 {
			errs = append(errs, errors.New("SUPERADMIN_EMAIL and SUPERADMIN_PASSWORD (min 8 chars) must both be set when configuring a superadmin"))
		}
	}

	cfg := Config{
		AppEnv:                   appEnv,
		HTTPHost:                 httpHost,
		HTTPPort:                 httpPort,
		DatabaseURL:              dbURL,
		DBMaxConns:               int32(dbMaxConns),
		DBMinConns:               int32(dbMinConns),
		DBMaxConnLifetime:        dbMaxLifetime,
		DBMaxConnIdleTime:        dbMaxIdleTime,
		DBConnectTimeout:         dbConnectTimeout,
		DBQueryTimeout:           dbQueryTimeout,
		HTTPReadTimeout:          httpReadTimeout,
		HTTPWriteTimeout:         httpWriteTimeout,
		HTTPIdleTimeout:          httpIdleTimeout,
		HTTPMaxBodyBytes:         httpMaxBodyBytes,
		ShutdownTimeout:          shutdownTimeout,
		LogLevel:                 logLevel,
		CORSAllowedOrigins:       corsOrigins,
		TrustedProxies:           trustedProxies,
		AuthProvider:             authProvider,
		SupabaseURL:              supabaseURL,
		SupabaseAnonKey:          supabaseAnonKey,
		SupabaseServiceRoleKey:   supabaseServiceKey,
		AuthIssuer:               authIssuer,
		AuthAudience:             authAudience,
		AuthJWKSURL:              authJWKSURL,
		AuthHTTPTimeout:          authHTTPTimeout,
		CookieSecure:             cookieSecure,
		CookieDomain:             cookieDomain,
		CookiePath:               cookiePath,
		AccessTokenTTL:           accessTokenTTL,
		RefreshTokenTTL:          refreshTokenTTL,
		CSRFSecret:               csrfSecret,
		AuthRateLimitPerMin:      authRateLimit,
		LocalDevSeedUsers:        localDevSeedUsers,
		StorageProvider:          storageProvider,
		LocalStorageDir:          localStorageDir,
		StorageResumesBucket:     getStr("STORAGE_RESUMES_BUCKET", "pmrg-resumes-private"),
		StorageAppealsBucket:     getStr("STORAGE_APPEALS_BUCKET", "pmrg-appeals-private"),
		FileScanner:              fileScanner,
		ClamAVAddr:               clamAVAddr,
		ClamAVTimeout:            clamAVTimeout,
		AllowedMeetingHosts:      allowedMeetingHosts,
		AllowPrivateMeetingHosts: allowPrivateMeetingHosts,
		SuperadminEmail:          superadminEmail,
		SuperadminPassword:       superadminPassword,
	}
	cfg.SMTP, err = loadSMTP(cfg, getStr, lookup)
	if err != nil {
		return Config{}, err
	}
	cfg.Payment, err = loadPayments(cfg, getStr)
	if err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// ValidateLocalDatabaseURL ensures a DSN targets only local/ephemeral hosts
// to prevent accidental hosted database mutations during local migrations or tests.
func ValidateLocalDatabaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse database URL: %w", err)
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "127.0.0.1", "localhost", "::1", "postgres", "pmrg-race-pg":
		return nil
	default:
		return fmt.Errorf("refusing non-local database host %q; only local hosts are permitted", host)
	}
}

// ValidateLocalDevSeedDatabaseURL enforces local host, expected local dev/test database name,
// and least-privilege runtime role (pmrg_app) for development user seeding.
func ValidateLocalDevSeedDatabaseURL(raw string) error {
	if err := ValidateLocalDatabaseURL(raw); err != nil {
		return err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse database URL: %w", err)
	}
	dbName := strings.TrimPrefix(strings.TrimSpace(u.Path), "/")
	switch dbName {
	case "pmrg_dev", "pmrg_test", "pmrg_race_init":
	default:
		return fmt.Errorf("refusing local dev seeding against unexpected database %q", dbName)
	}
	dbUser := ""
	if u.User != nil {
		dbUser = u.User.Username()
	}
	if dbUser != "pmrg_app" {
		return fmt.Errorf("refusing local dev seeding with database user %q (expected pmrg_app)", dbUser)
	}
	return nil
}

func validatePostgresURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("malformed URL")
	}
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return fmt.Errorf("scheme must be postgres or postgresql (got %q)", u.Scheme)
	}
	if u.Hostname() == "" {
		return errors.New("hostname is required")
	}
	return nil
}

func parseInt(raw, name string) (int, error) {
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", name)
	}
	return v, nil
}

func parseInt64(raw, name string) (int64, error) {
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", name)
	}
	return v, nil
}

func parsePositiveDuration(raw, name string) (time.Duration, error) {
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be a valid duration: %w", name, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%s must be > 0 (got %s)", name, d)
	}
	return d, nil
}

func parseLogLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("LOG_LEVEL must be one of debug, info, warn, error (got %q)", raw)
	}
}

func parseOrigins(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	origins := make([]string, 0, len(parts))
	for _, p := range parts {
		origin := strings.TrimSpace(p)
		if origin == "" {
			continue
		}
		if origin == "*" {
			return nil, errors.New("CORS_ALLOWED_ORIGINS must not contain wildcard '*'")
		}
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" {
			return nil, fmt.Errorf("CORS_ALLOWED_ORIGINS contains invalid origin %q", origin)
		}
		origins = append(origins, origin)
	}
	return origins, nil
}

func parseTrustedProxies(raw string) ([]netip.Prefix, error) {
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	prefixes := make([]netip.Prefix, 0, len(parts))
	for _, p := range parts {
		item := strings.TrimSpace(p)
		if item == "" {
			continue
		}
		if strings.Contains(item, "/") {
			pref, err := netip.ParsePrefix(item)
			if err != nil {
				return nil, fmt.Errorf("TRUSTED_PROXIES invalid CIDR %q: %w", item, err)
			}
			prefixes = append(prefixes, pref.Masked())
		} else {
			addr, err := netip.ParseAddr(item)
			if err != nil {
				return nil, fmt.Errorf("TRUSTED_PROXIES invalid IP %q: %w", item, err)
			}
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
		}
	}
	return prefixes, nil
}

func parseBool(raw, name string) (bool, error) {
	v, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean: %w", name, err)
	}
	return v, nil
}

func validateProviderURL(raw string, requireHTTPS bool) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("malformed URL")
	}
	if u.Hostname() == "" {
		return errors.New("hostname is required")
	}
	if requireHTTPS && u.Scheme != "https" {
		return fmt.Errorf("scheme must be https in staging/production (got %q)", u.Scheme)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("scheme must be http or https (got %q)", u.Scheme)
	}
	return nil
}

func validateJWKSURL(rawJWKS, supabaseURL string, requireHTTPS bool) error {
	if err := validateProviderURL(rawJWKS, requireHTTPS); err != nil {
		return err
	}
	jwksParsed, _ := url.Parse(rawJWKS)
	supaParsed, err := url.Parse(supabaseURL)
	if err == nil && supaParsed.Host != "" && !strings.EqualFold(jwksParsed.Host, supaParsed.Host) {
		return fmt.Errorf("JWKS host %q must match SUPABASE_URL host %q", jwksParsed.Host, supaParsed.Host)
	}
	return nil
}
