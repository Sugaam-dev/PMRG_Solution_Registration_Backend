//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/mail"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity/auth"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/notifications"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/httpserver"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

func TestRegistrationSMTPOutbox(t *testing.T) {
	if os.Getenv("PMRG_INTEGRATION_POSTGRES_ADMIN_DSN") != "" {
		t.Skip("Mailpit Testcontainer requires direct Docker access; covered in the host integration suite")
	}
	ctx, admin, appDSN, _, _, _, _, _ := setupPhase2TestEnv(t)
	mailpit, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image: "axllent/mailpit:v1.21", ExposedPorts: []string{"1025/tcp", "8025/tcp"},
			WaitingFor: wait.ForHTTP("/livez").WithPort("8025/tcp"),
		}, Started: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mailpit.Terminate(context.Background()) })
	smtpPort, err := mailpit.MappedPort(ctx, "1025/tcp")
	if err != nil {
		t.Fatal(err)
	}
	mailpitPort, err := mailpit.MappedPort(ctx, "8025/tcp")
	if err != nil {
		t.Fatal(err)
	}
	mailpitURL := "http://127.0.0.1:" + mailpitPort.Port()
	const email = "smtp-registration@example.test"
	const password = "SyntheticRegPass!2026"
	cfg, err := config.LoadFromLookup(func(key string) (string, bool) {
		values := map[string]string{"APP_ENV": "test", "DATABASE_URL": appDSN, "AUTH_RATE_LIMIT_PER_MIN": "100",
			"EMAIL_ENABLED": "true", "SMTP_SECURITY": "none", "SMTP_HOST": "127.0.0.1",
			"SMTP_PORT": smtpPort.Port(), "SMTP_RECIPIENT_ALLOWLIST": email}
		v, ok := values[key]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := database.NewPool(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	// Use the issuer from the loaded config for both token issuance and verification.
	provider, err := auth.NewLocalTestProvider(cfg.AuthIssuer, cfg.AuthAudience, cfg.AccessTokenTTL)
	if err != nil {
		t.Fatal(err)
	}
	svc := identity.NewService(pool, provider, cfg, logger)
	router := httpserver.NewRouter(cfg, logger, httpserver.NewDBReadinessChecker(pool), func(v1 chi.Router) {
		identity.RegisterRoutes(v1, svc)
	})
	post := func(path string, payload any, status int) {
		t.Helper()
		response := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/"+path, payload, nil, nil)
		if response.Code != status {
			t.Fatalf("%s returned %d, want %d", path, response.Code, status)
		}
	}
	post("register", map[string]any{"email": email, "phone": "+919000000088", "password": password, "full_name": "SMTP Candidate",
		"date_of_birth": "1999-01-01", "accepted_terms": true, "accepted_privacy": true}, http.StatusCreated)
	resend := func() { post("resend-verification", map[string]string{"email": email}, http.StatusAccepted) }
	resend()
	var eventID string
	var queued int
	if err := admin.QueryRow(ctx, `SELECT id::text FROM pmrg.outbox_events WHERE event_type = 'registration_verification' AND payload = '{}'`).Scan(&eventID); err != nil {
		t.Fatal("registration did not enqueue a verification event with an empty payload", err)
	}
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM pmrg.outbox_events WHERE event_type = 'registration_verification'`).Scan(&queued); err != nil || queued != 1 {
		t.Fatal("resend during cooldown created an extra verification event", queued, err)
	}
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM pmrg.notifications WHERE event_type = 'registration_verification'`).Scan(&queued); err != nil || queued != 0 {
		t.Fatal("verification reached the in-app notification table", queued, err)
	}
	verify := func(code string, status int) {
		post("verify-email", map[string]string{"email": email, "type": "signup", "token": code}, status)
	}
	verify("valid-otp", http.StatusBadRequest)
	startWorker := func(settings config.Config) func() {
		workerCtx, cancel := context.WithCancel(ctx)
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			notifications.Run(workerCtx, pool, settings, logger)
		}()
		stop := func() { cancel(); <-stopped }
		t.Cleanup(stop)
		return stop
	}
	// A bound socket with no greeting reliably simulates a transient connection timeout.
	stall, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer stall.Close()
	failed := cfg
	failed.SMTP.Port = stall.Addr().(*net.TCPAddr).Port
	failed.SMTP.ConnectTimeout = 150 * time.Millisecond
	stopFailed := startWorker(failed)
	assertOutboxState(t, admin, eventID, "pending", 1, "smtp_connect_timeout")
	stopFailed()
	if _, err := admin.Exec(ctx, `UPDATE pmrg.outbox_events SET next_attempt_at = now() WHERE id = $1`, eventID); err != nil {
		t.Fatal(err)
	}
	startWorker(cfg)
	assertOutboxState(t, admin, eventID, "completed", 2, "")
	code := readMailpitCode(t, mailpitURL, eventID)
	results := make(chan int, 2)
	for range 2 {
		go func() {
			result := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/verify-email",
				map[string]string{"email": email, "type": "signup", "token": code}, nil, nil)
			results <- result.Code
		}()
	}
	first, second := <-results, <-results
	if min(first, second) != http.StatusOK || max(first, second) != http.StatusBadRequest {
		t.Fatalf("concurrent verification returned %d and %d", first, second)
	}
	verify(code, http.StatusBadRequest)
	post("login", map[string]string{"email": email, "password": password}, http.StatusOK)
	resend()
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM pmrg.outbox_events WHERE event_type = 'registration_verification'`).Scan(&queued); err != nil || queued != 1 {
		t.Fatal("resend after verification created an extra event", queued, err)
	}

	// Force a database clock checkpoint to exercise expiry and the account attempt cap.
	const expiredEmail = "expired@example.test"
	post("register", map[string]any{"email": expiredEmail, "phone": "+919000000089", "password": password, "full_name": "Expired Candidate",
		"date_of_birth": "1999-01-01", "accepted_terms": true, "accepted_privacy": true}, http.StatusCreated)
	var expiredEvent db.GetRegistrationVerificationRow
	if err := admin.QueryRow(ctx, `SELECT v.event_id FROM pmrg.registration_verifications v JOIN pmrg.app_users u ON u.id = v.user_id WHERE u.primary_email = $1`, expiredEmail).Scan(&expiredEvent.EventID); err != nil {
		t.Fatal(err)
	}
	assertOutboxState(t, admin, expiredEvent.EventID.String(), "dead_letter", 1, "smtp_recipient_not_allowed")
	for range 5 {
		post("verify-email", map[string]string{"email": expiredEmail, "type": "signup", "token": "invalid"}, http.StatusBadRequest)
	}
	expiredCode := notifications.RegistrationCode(cfg.SMTP.OTPSecret, expiredEvent.EventID.Bytes)
	post("verify-email", map[string]string{"email": expiredEmail, "type": "signup", "token": expiredCode}, http.StatusBadRequest)
	if _, err := admin.Exec(ctx, `UPDATE pmrg.registration_verifications SET failed_attempts = 0,
		issued_at = now() - interval '11 minutes', expires_at = now() - interval '1 second' WHERE event_id = $1`, expiredEvent.EventID); err != nil {
		t.Fatal(err)
	}
	post("verify-email", map[string]string{"email": expiredEmail, "type": "signup", "token": expiredCode}, http.StatusBadRequest)
	post("resend-verification", map[string]string{"email": expiredEmail}, http.StatusAccepted)
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM pmrg.outbox_events WHERE event_type = 'registration_verification'`).Scan(&queued); err != nil || queued != 3 {
		t.Fatal("resend after expiry did not queue a replacement event", queued, err)
	}
}

func assertOutboxState(t *testing.T, admin *pgx.Conn, eventID, status string, attempts int, reason string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		var actualStatus, actualReason string
		var actualAttempts int
		err := admin.QueryRow(ctx, `SELECT status, attempts, coalesce(last_error, '') FROM pmrg.outbox_events WHERE id = $1`, eventID).
			Scan(&actualStatus, &actualAttempts, &actualReason)
		if err != nil {
			t.Fatal(err)
		}
		if actualStatus == status && actualAttempts == attempts && actualReason == reason {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("outbox did not reach %s after %d attempts with reason %q", status, attempts, reason)
}

func readMailpitCode(t *testing.T, origin, eventID string) string {
	t.Helper()
	client := &http.Client{Timeout: 3 * time.Second}
	get := func(path string, dst any) {
		t.Helper()
		resp, err := client.Get(origin + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(dst) != nil {
			t.Fatal("unexpected Mailpit API response")
		}
	}
	var list struct{ Messages []struct{ ID string } }
	get("/api/v1/messages", &list)
	if len(list.Messages) != 1 {
		t.Fatal("expected exactly one Mailpit delivery", len(list.Messages))
	}
	var message struct {
		Text, MessageID string
		From            mail.Address
	}
	get("/api/v1/message/"+list.Messages[0].ID, &message)
	match := regexp.MustCompile(`Your verification code is ([0-9]{6})\.`).FindStringSubmatch(message.Text)
	if len(match) != 2 || message.From.Name != "PMRG Solution" || !strings.Contains(message.MessageID, eventID) {
		t.Fatal("Mailpit did not receive the expected registration email")
	}
	return match[1]
}
