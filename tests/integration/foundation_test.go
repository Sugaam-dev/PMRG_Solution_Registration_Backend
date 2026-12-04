//go:build integration

package integration_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/httpserver"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	migratorPass = "test_migrator_pw"
	appPass      = "test_app_pw"
	unauthPass   = "test_unauth_pw"
)

func mustReplaceCreds(t *testing.T, rawDSN, user, password string) string {
	t.Helper()
	dsn, err := replaceURLCredentials(rawDSN, user, password)
	if err != nil {
		t.Fatalf("replace credentials for %s: %v", user, err)
	}
	return dsn
}

func replaceURLCredentials(rawDSN, user, password string) (string, error) {
	u, err := url.Parse(rawDSN)
	if err != nil {
		return "", err
	}
	u.User = url.UserPassword(user, password)
	return u.String(), nil
}

func startIsolatedPostgres(t *testing.T) (adminDSN, migratorDSN, appDSN, unauthDSN string) {
	t.Helper()
	ctx := context.Background()

	// When running inside an isolated Linux Docker container (e.g. for -race verification)
	// without Docker socket access, use an explicitly provided local Postgres admin DSN
	// and create/drop a unique disposable database.
	if envAdminDSN := strings.TrimSpace(os.Getenv("PMRG_INTEGRATION_POSTGRES_ADMIN_DSN")); envAdminDSN != "" {
		if err := config.ValidateLocalDatabaseURL(envAdminDSN); err != nil {
			t.Fatalf("safety check failed for PMRG_INTEGRATION_POSTGRES_ADMIN_DSN: %v", err)
		}
		adminDSN = createDisposableDatabase(t, ctx, envAdminDSN)
	} else {
		pgContainer, err := tcpostgres.Run(ctx,
			"postgres:16-alpine",
			tcpostgres.WithDatabase("pmrg_test"),
			tcpostgres.WithUsername("postgres"),
			tcpostgres.WithPassword("postgres_test_pw"),
			testcontainers.WithWaitStrategy(
				wait.ForLog("database system is ready to accept connections").
					WithOccurrence(2).
					WithStartupTimeout(45*time.Second),
			),
		)
		if err != nil {
			t.Fatalf("failed to start postgres testcontainer: %v", err)
		}
		t.Cleanup(func() {
			_ = pgContainer.Terminate(context.Background())
		})

		adminDSN, err = pgContainer.ConnectionString(ctx, "sslmode=disable")
		if err != nil {
			t.Fatalf("connection string: %v", err)
		}
		if err := config.ValidateLocalDatabaseURL(adminDSN); err != nil {
			t.Fatalf("safety check failed for testcontainer DSN: %v", err)
		}
	}

	// Bootstrap pmrg_migrator, pmrg_app, and an unauthorized role (simulating anon/authenticated).
	conn, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatalf("connect as postgres admin: %v", err)
	}
	defer conn.Close(ctx)

	bootstrapSQL := fmt.Sprintf(`
		DO $$
		BEGIN
			IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_migrator') THEN
				CREATE ROLE pmrg_migrator WITH LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
			END IF;
			IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_app') THEN
				CREATE ROLE pmrg_app WITH LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
			END IF;
			IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'anon') THEN
				CREATE ROLE anon WITH NOLOGIN;
			END IF;
			IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'authenticated') THEN
				CREATE ROLE authenticated WITH NOLOGIN;
			END IF;
			IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_unauth') THEN
				CREATE ROLE pmrg_unauth WITH LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
			END IF;
			IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_auth_test') THEN
				CREATE ROLE pmrg_auth_test WITH LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
			END IF;
		END
		$$;
		GRANT anon TO pmrg_unauth;
		GRANT authenticated TO pmrg_auth_test;

		REVOKE CREATE ON SCHEMA public FROM PUBLIC;
		CREATE SCHEMA IF NOT EXISTS pmrg AUTHORIZATION pmrg_migrator;
		REVOKE ALL ON SCHEMA pmrg FROM PUBLIC;
		GRANT USAGE, CREATE ON SCHEMA pmrg TO pmrg_migrator;
		GRANT USAGE ON SCHEMA pmrg TO pmrg_app;

		ALTER ROLE pmrg_migrator SET search_path = pmrg;
		ALTER ROLE pmrg_app SET search_path = pmrg;
	`, migratorPass, appPass, unauthPass, unauthPass)

	if _, err := conn.Exec(ctx, bootstrapSQL); err != nil {
		t.Fatalf("bootstrap roles and schema: %v", err)
	}

	migratorDSN, err = replaceURLCredentials(adminDSN, "pmrg_migrator", migratorPass)
	if err != nil {
		t.Fatalf("build migrator DSN: %v", err)
	}
	appDSN, err = replaceURLCredentials(adminDSN, "pmrg_app", appPass)
	if err != nil {
		t.Fatalf("build app DSN: %v", err)
	}
	unauthDSN, err = replaceURLCredentials(adminDSN, "pmrg_unauth", unauthPass)
	if err != nil {
		t.Fatalf("build unauth DSN: %v", err)
	}

	return adminDSN, migratorDSN, appDSN, unauthDSN
}

func createDisposableDatabase(t *testing.T, ctx context.Context, adminBaseDSN string) string {
	t.Helper()
	dbName := fmt.Sprintf("pmrg_race_test_%d", time.Now().UnixNano())
	conn, err := pgx.Connect(ctx, adminBaseDSN)
	if err != nil {
		t.Fatalf("connect admin base DSN: %v", err)
	}
	defer conn.Close(ctx)

	if _, err := conn.Exec(ctx, "CREATE DATABASE "+dbName); err != nil {
		t.Fatalf("create disposable database %s: %v", dbName, err)
	}
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		c, err := pgx.Connect(cleanCtx, adminBaseDSN)
		if err != nil {
			return
		}
		defer c.Close(cleanCtx)
		_, _ = c.Exec(cleanCtx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, dbName)
		_, _ = c.Exec(cleanCtx, "DROP DATABASE IF EXISTS "+dbName)
	})

	u, err := url.Parse(adminBaseDSN)
	if err != nil {
		t.Fatalf("parse admin base DSN: %v", err)
	}
	u.Path = "/" + dbName
	return u.String()
}

func migrationsSourceURL(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs(filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatalf("resolve migrations path: %v", err)
	}
	return "file://" + filepath.ToSlash(abs)
}

func runMigrations(t *testing.T, migratorDSN string) *migrate.Migrate {
	t.Helper()
	m, err := migrate.New(migrationsSourceURL(t), migratorDSN)
	if err != nil {
		t.Fatalf("migrate.New failed: %v", err)
	}
	if err := m.Up(); err != nil {
		t.Fatalf("migrate.Up failed: %v", err)
	}
	return m
}

func TestFoundation_MigrationsRolesRLSAndAudit(t *testing.T) {
	ctx := context.Background()
	adminDSN, migratorDSN, appDSN, unauthDSN := startIsolatedPostgres(t)

	// 1. Fresh migration Up as pmrg_migrator.
	m := runMigrations(t, migratorDSN)
	defer func() { _, _ = m.Close() }()

	// 2. Disposable rollback (Down) and reapplication (Up) verification.
	if err := m.Down(); err != nil {
		t.Fatalf("migrate.Down failed: %v", err)
	}
	if err := m.Up(); err != nil {
		t.Fatalf("migrate.Up reapplication failed: %v", err)
	}

	// 3. Verify private schema existence and pmrg_app role attributes as admin.
	adminConn, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	defer adminConn.Close(ctx)

	var schemaExists bool
	if err := adminConn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.schemata WHERE schema_name = 'pmrg')`).Scan(&schemaExists); err != nil || !schemaExists {
		t.Fatalf("expected pmrg schema to exist, err=%v", err)
	}

	var rolSuper, rolBypassRLS, rolCreateRole, rolCreateDB bool
	err = adminConn.QueryRow(ctx, `
		SELECT rolsuper, rolbypassrls, rolcreaterole, rolcreatedb
		FROM pg_roles WHERE rolname = 'pmrg_app'
	`).Scan(&rolSuper, &rolBypassRLS, &rolCreateRole, &rolCreateDB)
	if err != nil {
		t.Fatalf("query pmrg_app attributes: %v", err)
	}
	if rolSuper || rolBypassRLS || rolCreateRole || rolCreateDB {
		t.Fatalf("pmrg_app has forbidden privileges: super=%v bypassrls=%v createrole=%v createdb=%v",
			rolSuper, rolBypassRLS, rolCreateRole, rolCreateDB)
	}

	var tableOwner string
	if err := adminConn.QueryRow(ctx, `SELECT tableowner FROM pg_tables WHERE schemaname='pmrg' AND tablename='audit_logs'`).Scan(&tableOwner); err != nil {
		t.Fatalf("query tableowner: %v", err)
	}
	if tableOwner == "pmrg_app" || tableOwner != "pmrg_migrator" {
		t.Fatalf("expected audit_logs owner=pmrg_migrator, got %q", tableOwner)
	}

	// 4. Initialize runtime pgxpool using restricted pmrg_app credentials.
	cfg := config.Config{
		AppEnv:            "test",
		HTTPHost:          "127.0.0.1",
		HTTPPort:          8080,
		DatabaseURL:       appDSN,
		DBMaxConns:        5,
		DBMinConns:        1,
		DBMaxConnLifetime: 5 * time.Minute,
		DBMaxConnIdleTime: 1 * time.Minute,
		DBConnectTimeout:  5 * time.Second,
		DBQueryTimeout:    5 * time.Second,
		HTTPReadTimeout:   5 * time.Second,
		HTTPWriteTimeout:  5 * time.Second,
		HTTPIdleTimeout:   30 * time.Second,
		HTTPMaxBodyBytes:  1048576,
		ShutdownTimeout:   5 * time.Second,
		LogLevel:          slog.LevelInfo,
	}

	pool, err := database.NewPool(ctx, cfg)
	if err != nil {
		t.Fatalf("database.NewPool failed: %v", err)
	}
	defer pool.Close()

	// 5. Intended sqlc queries succeed as pmrg_app under RLS (ARCH-01).
	queries := db.New(pool)
	readyRow, err := queries.CheckFoundationReady(ctx)
	if err != nil {
		t.Fatalf("CheckFoundationReady failed: %v", err)
	}
	if !readyRow.Ready || readyRow.DbUser != "pmrg_app" {
		t.Fatalf("unexpected readiness row: %+v", readyRow)
	}

	inserted, err := queries.InsertAuditLog(ctx, db.InsertAuditLogParams{
		ActorUserID:  pgtype.UUID{},
		ActorRole:    pgtype.Text{String: "system", Valid: true},
		RequestID:    pgtype.Text{String: "req_test_01", Valid: true},
		Column4:      "127.0.0.1",
		UserAgent:    pgtype.Text{String: "go-test", Valid: true},
		Action:       "FOUNDATION_CHECK",
		ResourceType: "system",
		ResourceID:   "phase-1",
		Metadata:     []byte(`{"verified":true}`),
	})
	if err != nil {
		t.Fatalf("InsertAuditLog failed under pmrg_app + RLS: %v", err)
	}
	if inserted.ID <= 0 {
		t.Fatalf("expected positive audit log ID, got %d", inserted.ID)
	}

	count, err := queries.CountAuditLogsByResource(ctx, db.CountAuditLogsByResourceParams{
		ResourceType: "system",
		ResourceID:   "phase-1",
	})
	if err != nil || count != 1 {
		t.Fatalf("CountAuditLogsByResource expected 1, got %d (err=%v)", count, err)
	}

	// 6. ARCH-06: pmrg_app CANNOT update, delete, truncate, or DDL pmrg.audit_logs.
	disallowedStmts := []struct {
		name string
		sql  string
	}{
		{"update_audit", `UPDATE pmrg.audit_logs SET action = 'TAMPERED' WHERE id = 1`},
		{"delete_audit", `DELETE FROM pmrg.audit_logs WHERE id = 1`},
		{"truncate_audit", `TRUNCATE TABLE pmrg.audit_logs`},
		{"drop_audit", `DROP TABLE pmrg.audit_logs`},
		{"alter_audit", `ALTER TABLE pmrg.audit_logs ADD COLUMN evil TEXT`},
		{"create_table", `CREATE TABLE pmrg.unauthorized_tbl (id INT)`},
	}
	for _, tc := range disallowedStmts {
		if _, err := pool.Exec(ctx, tc.sql); err == nil {
			t.Fatalf("%s: expected permission error for pmrg_app, but statement succeeded", tc.name)
		}
	}

	// 7. Unauthorized roles (anon and authenticated) CANNOT access pmrg schema or audit_logs.
	for _, role := range []struct {
		name string
		dsn  string
	}{
		{"anon_member", unauthDSN},
		{"authenticated_member", mustReplaceCreds(t, adminDSN, "pmrg_auth_test", unauthPass)},
	} {
		roleConn, err := pgx.Connect(ctx, role.dsn)
		if err != nil {
			t.Fatalf("connect %s role: %v", role.name, err)
		}
		var dummy int64
		if err := roleConn.QueryRow(ctx, `SELECT COUNT(*) FROM pmrg.audit_logs`).Scan(&dummy); err == nil {
			_ = roleConn.Close(ctx)
			t.Fatalf("expected %s SELECT on pmrg.audit_logs to be denied", role.name)
		}
		if _, err := roleConn.Exec(ctx, `INSERT INTO pmrg.audit_logs (action, resource_type, resource_id) VALUES ('x', 'y', 'z')`); err == nil {
			_ = roleConn.Close(ctx)
			t.Fatalf("expected %s INSERT on pmrg.audit_logs to be denied", role.name)
		}
		_ = roleConn.Close(ctx)
	}

	// 8. Readiness HTTP endpoint returns 200 when DB is available, 503 when pool is closed.
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	checker := httpserver.NewDBReadinessChecker(pool)
	router := httpserver.NewRouter(cfg, logger, checker)

	reqOK := httptest.NewRequest(http.MethodGet, "/api/v1/ready", nil)
	recOK := httptest.NewRecorder()
	router.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 /api/v1/ready with live DB, got %d (%s)", recOK.Code, recOK.Body.String())
	}

	// Close pool and verify /ready returns 503 without leaking credentials.
	pool.Close()
	reqDown := httptest.NewRequest(http.MethodGet, "/api/v1/ready", nil)
	recDown := httptest.NewRecorder()
	router.ServeHTTP(recDown, reqDown)
	if recDown.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 /api/v1/ready after pool close, got %d", recDown.Code)
	}
	if strings.Contains(recDown.Body.String(), appPass) {
		t.Fatal("readiness failure leaked database password")
	}
}
