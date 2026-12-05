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
foreach ($line in Get-Content -LiteralPath .env) {
    if ($line -notmatch '^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=(.*)$') { continue }
    $name = $Matches[1]
    $value = $Matches[2].Trim()
    if ($value.Length -ge 2 -and (($value.StartsWith('"') -and $value.EndsWith('"')) -or
        ($value.StartsWith("'") -and $value.EndsWith("'")))) {
        $value = $value.Substring(1, $value.Length - 2)
    }
    [Environment]::SetEnvironmentVariable($name, $value, 'Process')
}

# Start HTTP API server
go run ./cmd/api

# In another terminal, verify worker skeleton startup & graceful shutdown
go run ./cmd/worker
```

### Transactional email and registration verification

`cmd/api` runs the email outbox worker. Copy the settings below into your existing, ignored `backend/.env`. Preserve its database and authentication configuration. Use a fresh PowerShell session to load the file with the commands above. For an approved external smoke test, use an isolated local database and set the recipient allowlist to the approved inbox before starting the API, since enabling SMTP also processes eligible existing outbox rows.

```ini
EMAIL_ENABLED=true
EMAIL_PROVIDER=smtp
SMTP_HOST=<provider SMTP hostname>
SMTP_PORT=587
SMTP_SECURITY=starttls
SMTP_AUTH_METHOD=plain
SMTP_USERNAME=<provider SMTP username>
SMTP_PASSWORD=<provider SMTP password or app password>
SMTP_FROM_EMAIL=<provider-authorized sender address>
SMTP_FROM_NAME="PMRG Solution"
SMTP_RECIPIENT_ALLOWLIST=<approved inbox address in lowercase>
EMAIL_OTP_SECRET=<a random secret of at least 32 characters for local auth>
```

For implicit TLS use `SMTP_SECURITY=tls` and the provider's port, typically `465`. Choose `plain` or `login` according to the provider's advertised SMTP AUTH mechanism. For `xoauth2`, supply `SMTP_USERNAME` and a valid `SMTP_OAUTH_TOKEN`, and leave `SMTP_PASSWORD` empty. Supply a fresh token before expiry and restart using the new value. The service consumes externally provisioned tokens. TLS requires a trusted certificate matching the configured host. The connection, authentication, and delivery budgets default to `4s`, `6s`, and `10s` and can be shortened or adjusted up to `5s`, `8s`, and `10s` using the timeout variables in the template. `SMTP_FROM` is accepted as a fallback when `SMTP_FROM_EMAIL` is unset.

- Personal Outlook.com uses `smtp-mail.outlook.com`, port `587`, STARTTLS and OAuth2. A mailbox password alone is insufficient for the documented SMTP setup. [Microsoft Outlook.com settings](https://support.microsoft.com/en-us/outlook/pop-imap-and-smtp-settings-for-outlook-com)
- Microsoft 365 uses `smtp.office365.com`, port `587` and STARTTLS for client submission. The mailbox must be eligible for SMTP AUTH and the authenticated identity needs permission to send as the configured From address. OAuth uses an SMTP-scoped access token and mailbox/tenant authorization. [Microsoft 365 SMTP submission](https://learn.microsoft.com/en-us/exchange/mail-flow-best-practices/how-to-set-up-a-multifunction-device-or-application-to-send-email-using-microsoft-365-or-office-365) · [Microsoft SMTP OAuth](https://learn.microsoft.com/en-us/exchange/client-developer/legacy-protocols/how-to-authenticate-an-imap-pop-smtp-application-by-using-oauth)
- Azure / Microsoft Graph (`EMAIL_PROVIDER=AZURE`) sends via `https://graph.microsoft.com/v1.0/users/<MAIL_SENDER>/sendMail` using OAuth2 client credentials (`AZURE_TENANT_ID`, `AZURE_CLIENT_ID`, `AZURE_CLIENT_SECRET`, and `MAIL_SENDER`). The Entra ID app registration needs the `Mail.Send` **Application** permission with admin consent (optionally scoped via Exchange ApplicationAccessPolicy). `SMTP_RECIPIENT_ALLOWLIST`, `SMTP_DELIVERY_TIMEOUT`, and `EMAIL_OTP_SECRET` (for `AUTH_PROVIDER=local_test`) apply identically.

For Mailpit set `EMAIL_ENABLED=true`, `SMTP_HOST=127.0.0.1`, `SMTP_PORT=1025`, `SMTP_SECURITY=none`, `SMTP_AUTH_METHOD=none`, and `SMTP_FROM_EMAIL=noreply@pmrg.test`. Leave the username, password and OAuth token empty. Use the [local Mailpit inbox](http://127.0.0.1:8025). For compatibility, an existing local/test setup that only exports `SMTP_HOST` for Mailpit or loopback can still opt in by leaving `EMAIL_ENABLED` and `SMTP_SECURITY` unset. `APP_ENV=test` only permits local Mailpit transport.

With `APP_ENV=local` and `AUTH_PROVIDER=local_test`, enabling SMTP queues a six-digit registration code in the same transaction as the account. The worker generates the email from the queued event without storing the code in PostgreSQL. Each code expires in ten minutes, allows five incorrect attempts, and is single-use. Resend can issue a replacement after 60 seconds. Keep the API running for the entire smoke test because local test credentials are in memory. To create a local smoke-test signing secret without printing it, put the value of `[Convert]::ToBase64String([Security.Cryptography.RandomNumberGenerator]::GetBytes(32))` into `.env` using PowerShell 7, or use an equivalent secure generator.

With `AUTH_PROVIDER=supabase`, Go still sends application notifications and Supabase owns token generation, verification, resend and recovery. Supabase email requires its own Auth SMTP configuration and a compatible confirmation template. The current PMRG admin-create registration path does not queue the initial Supabase confirmation in Go. Hosted signup delivery needs separate verification. [Supabase custom SMTP](https://supabase.com/docs/guides/auth/auth-smtp) · [Supabase email templates](https://supabase.com/docs/guides/auth/auth-email-templates)

#### Approved registration smoke test

1. From the repository root, start the local database with `docker compose -f backend/docker-compose.yml up -d postgres`. Apply migrations with `powershell -ExecutionPolicy Bypass -File backend/scripts/migrate.ps1 up` from a fresh shell with the default local migration DSN, or supply the equivalent Docker-network DSN for your isolated database. Confirm migration `8` is applied.
2. Set `APP_ENV=local`, `AUTH_PROVIDER=local_test`, the SMTP variables above, and the exact approved inbox in `SMTP_RECIPIENT_ALLOWLIST`. Load `backend/.env` in a fresh terminal and start `go run ./cmd/api` from `backend`. Generate a fresh random `EMAIL_OTP_SECRET` for this setup and keep it fixed during verification.
3. With the existing frontend dependencies installed, run `npm run dev` from the repository root. Next.js forwards `/api/v1` to `http://127.0.0.1:8080` by default. Open `http://localhost:3000/register` and register a fresh test candidate with the approved inbox address. In Mailpit mode, use a synthetic address instead.
4. Open the delivered registration message, enter its code in `/verify-email`, and confirm activation and login. Submitting the same code again should fail. Confirm inbox receipt as well as outbox `completed`, which means SMTP accepted the message.

Transient SMTP replies and network timeouts retry with the existing bounded backoff. Permanent delivery or authentication replies and addresses blocked by the allowlist dead-letter. Inspect `pmrg.outbox_events.status`, `attempts` and `last_error` on the local database. For operator troubleshooting these fields hold status codes such as `smtp_auth_535` or `smtp_recipient_550`. The worker keeps a stable Message-ID across retry attempts. A lost connection after provider acceptance or a failure to record acceptance can cause a duplicate delivery.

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
