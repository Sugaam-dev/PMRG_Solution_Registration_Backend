# PMRG Solution Platform — Go Backend (`backend/`)

Phase 1 foundation for the PMRG Solution Platform backend: Go modular monolith (`cmd/api`, `cmd/worker`), Chi v5 HTTP server, PostgreSQL (`pgx/v5` + `sqlc` + `golang-migrate`), least-privilege database roles (`pmrg_migrator`, `pmrg_app`), RLS + append-only `pmrg.audit_logs`, and local Docker Compose infrastructure.

---

## 1. Local Infrastructure (Docker Compose)

All local containers bind strictly to `127.0.0.1`. Host port `5433` is used by default for PostgreSQL to avoid conflicting with any host-installed PostgreSQL on `5432`.

| Service | Container | Host Binding | Purpose | Profile |
| :--- | :--- | :--- | :--- | :--- |
| PostgreSQL 16 | `pmrg-postgres` | `127.0.0.1:5433` | Local relational DB (`pmrg_dev`, schema `pmrg`) | default |
| pgAdmin 4 | `pmrg-pgadmin` | `http://127.0.0.1:5050` | Local DB inspection UI | default |
| Mailpit | `pmrg-mailpit` | SMTP `127.0.0.1:1025`, UI `http://127.0.0.1:8025` | Local SMTP capture (zero external email) | default |
| ClamAV | `pmrg-clamav` | `127.0.0.1:3310` | Local antivirus `INSTREAM` scanner | `security` |

### Start & Stop Services (Windows PowerShell)

```powershell
# Start core stack (Postgres, pgAdmin, Mailpit)
docker compose -f backend/docker-compose.yml up -d

# Optionally include ClamAV (downloads ~200-300MB virus definitions on first start)
docker compose -f backend/docker-compose.yml --profile security up -d

# Check container health
docker compose -f backend/docker-compose.yml ps

# Stop services (preserves volumes)
docker compose -f backend/docker-compose.yml down
```

### pgAdmin Access & Connection

1. Open `http://127.0.0.1:5050` in a browser.
2. Sign in with `PGADMIN_DEFAULT_EMAIL` (`admin@example.com` by default) and `PGADMIN_DEFAULT_PASSWORD` (`pmrg_pgadmin_local_pw` by default).
3. Register a new server:
   - **Host name/address:** `postgres` (Docker network) or `host.docker.internal`
   - **Port:** `5432` (inside Docker network)
   - **Maintenance database:** `pmrg_dev`
   - **Username:** `pmrg_app` (read/insert inspection) or `pmrg_migrator` (schema inspection)

---

## 2. Database Roles, Schema & Migrations

- **`pmrg_migrator`**: Owns schema `pmrg` and executes `golang-migrate` DDL migrations. Never used by `cmd/api` or `cmd/worker`.
- **`pmrg_app`**: Restricted runtime role (`NOSUPERUSER`, `NOCREATEDB`, `NOCREATEROLE`, `NOBYPASSRLS`). Has `USAGE` on `pmrg` and `SELECT, INSERT` only on `pmrg.audit_logs` (no `UPDATE`, `DELETE`, `TRUNCATE`, or DDL).

### Safeguards & Running Migrations

Always ensure `MIGRATION_DATABASE_URL` points to your local Docker database (`127.0.0.1:5433`), never a hosted database.

Using the canonical migration helper ([scripts/migrate.ps1](scripts/migrate.ps1)), which standardizes on `migrate/migrate:v4.19.1` (matching `github.com/golang-migrate/migrate/v4 v4.19.1` in `go.mod`) and refuses non-local hosts:

```powershell
# Apply migrations to local Docker PostgreSQL (pmrg_migrator)
powershell -ExecutionPolicy Bypass -File backend/scripts/migrate.ps1 up

# Check migration version
powershell -ExecutionPolicy Bypass -File backend/scripts/migrate.ps1 version
```

---

## 3. Running the API & Worker Locally (Windows PowerShell)

1. Copy `backend/.env.example` to `backend/.env` (`.env` is gitignored).
2. Load environment variables into your PowerShell session and start the API:

```powershell
Set-Location backend
Get-Content .env | Where-Object { $_ -and $_ -notmatch '^#' } | ForEach-Object {
    $name, $value = $_ -split '=', 2
    [Environment]::SetEnvironmentVariable($name.Trim(), $value.Trim(), 'Process')
}

# Start HTTP API server
go run ./cmd/api

# In another terminal, verify worker skeleton startup & graceful shutdown
go run ./cmd/worker
```

### Verify Health & Readiness Endpoints

```powershell
Invoke-RestMethod http://127.0.0.1:8080/health
Invoke-RestMethod http://127.0.0.1:8080/ready
Invoke-RestMethod http://127.0.0.1:8080/api/v1/health
Invoke-RestMethod http://127.0.0.1:8080/api/v1/ready
```

---

## 4. Code Generation, Verification & Testing

Effective project Go toolchain: **`go 1.26.11`** (via `go.mod` `GOTOOLCHAIN`, leaving host Go untouched; Linux CGO `-race` runs in `golang:1.26.11-bookworm`).

```powershell
# Fast development checks (no Docker required): gofmt, mod verify, vet, unit tests, build
powershell -ExecutionPolicy Bypass -File backend/scripts/verify-fast.ps1

# Full backend acceptance verification (requires Docker Compose Postgres running):
# gofmt, mod verify, vet, unit tests, Testcontainers PG integration tests,
# Linux Docker -race (unit + integration), build, sqlc generate, OpenAPI lint, govulncheck
powershell -ExecutionPolicy Bypass -File backend/scripts/verify-all.ps1
```

---

## 5. Implemented Scope vs. Deferred Functionality

- **Implemented in Phase 1 & Phase 2 (Local):**
  - Phase 1: `GET /health`, `/ready`, `/api/v1/health`, `/api/v1/ready`, security/CORS/request-id/logging/recovery middlewares, `pmrg.audit_logs`
  - Phase 2: Interchangeable `auth.Provider` (`local_test` for `local`/`test` only; `supabase` GoTrue HTTP adapter verified via contract tests), `JWTVerifier` (`ES256`/`RS256` + bounded `RemoteJWKS`), migration `000003_identity_and_consent`, dual-email alias login (`ARCH-02`), compensating identity provisioning (`ARCH-03`), same-second `user_sessions` + `tokens_valid_after` revocation (`ARCH-05`), append-only `consent_records` (`ARCH-06`), `HttpOnly` cookie BFF + CSRF + `aal2` MFA + DB RBAC, `/api/v1/auth/*`, `/api/v1/privacy/*`, `/api/v1/admin/users/*`
  - Environment templates: [.env.example](.env.example) (`local_test`) and [.env.supabase.example](.env.supabase.example) (`supabase` — see [docs/SUPABASE_INTEGRATION_CHECKLIST.md](../docs/SUPABASE_INTEGRATION_CHECKLIST.md))
- **Deferred / Pending Live Verification:**
  - Live Supabase Auth/JWKS/MFA integration verification (pending hosted/local Supabase dev tenant)
  - Programme registration, scheduling, ClamAV scanning, outbox email dispatch (Phase 3)
  - Onboarding, payments/webhooks/refunds, internship evaluations/stipends/credentials (Phases 4–6)

---

## 6. Troubleshooting

- **Port 5432 already in use:** Local Compose binds PostgreSQL to `127.0.0.1:5433` by default. Override `POSTGRES_PORT` in `.env` if needed.
- **pgAdmin rejects email:** `PGADMIN_DEFAULT_EMAIL` must use a valid public-looking TLD (e.g., `admin@example.com`, not `.local`).
- **Integration tests fail to pull Docker image:** Ensure Docker Desktop is running and `docker ps` succeeds.
