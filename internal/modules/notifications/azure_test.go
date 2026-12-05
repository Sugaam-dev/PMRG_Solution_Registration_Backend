package notifications

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

func TestAzureSenderDelivery(t *testing.T) {
	var tokenHits atomic.Int32
	var sendHits atomic.Int32
	var rejectFirstSend atomic.Bool
	var sendStatus atomic.Int32
	sendStatus.Store(http.StatusAccepted)

	var gotSubject, gotBody, gotRecipient, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tenant-1/oauth2/v2.0/token":
			n := tokenHits.Add(1)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			if r.Form.Get("client_id") != "client-1" || r.Form.Get("client_secret") != "secret-1" ||
				r.Form.Get("grant_type") != "client_credentials" || r.Form.Get("scope") != "https://graph.microsoft.com/.default" {
				http.Error(w, "invalid client", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"tok-` + string(rune('0'+n)) + `","expires_in":3600}`))
		case "/v1.0/users/sender@pmrgsolution.com/sendMail":
			sendHits.Add(1)
			if rejectFirstSend.Swap(false) {
				http.Error(w, "expired", http.StatusUnauthorized)
				return
			}
			gotAuth = r.Header.Get("Authorization")
			var payload struct {
				Message struct {
					Subject string `json:"subject"`
					Body    struct {
						ContentType string `json:"contentType"`
						Content     string `json:"content"`
					} `json:"body"`
					ToRecipients []struct {
						EmailAddress struct {
							Address string `json:"address"`
						} `json:"emailAddress"`
					} `json:"toRecipients"`
				} `json:"message"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			gotSubject = payload.Message.Subject
			gotBody = payload.Message.Body.Content
			if len(payload.Message.ToRecipients) == 1 {
				gotRecipient = payload.Message.ToRecipients[0].EmailAddress.Address
			}
			w.WriteHeader(int(sendStatus.Load()))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	otpSecret := strings.Repeat("k", 32)
	cfg := config.SMTPConfig{
		Enabled:           true,
		Provider:          "azure",
		AzureTenantID:     "tenant-1",
		AzureClientID:     "client-1",
		AzureClientSecret: "secret-1",
		From:              mail.Address{Address: "sender@pmrgsolution.com"},
		DeliveryTimeout:   5 * time.Second,
		OTPSecret:         otpSecret,
	}
	sender := newAzureSender(cfg)
	sender.tokenBaseURL = srv.URL
	sender.graphBaseURL = srv.URL
	sender.client = srv.Client()

	eventID := pgtype.UUID{Bytes: [16]byte{1, 2, 3, 4}, Valid: true}
	msg := db.ClaimEmailNotificationRow{
		ID:           eventID,
		EventType:    "registration_verification",
		PrimaryEmail: "user@example.com",
		Title:        "ignored",
		Body:         "ignored",
	}
	if failure := sender.Send(t.Context(), msg); failure.code != "" {
		t.Fatalf("expected successful Azure delivery, got %+v", failure)
	}
	if gotAuth != "Bearer tok-1" || gotRecipient != "user@example.com" ||
		gotSubject != "Verify your PMRG Solution account" ||
		!strings.Contains(gotBody, RegistrationCode(otpSecret, eventID.Bytes)) {
		t.Fatalf("unexpected Graph payload: auth=%q recipient=%q subject=%q", gotAuth, gotRecipient, gotSubject)
	}

	// Second call reuses cached token.
	msg2 := db.ClaimEmailNotificationRow{
		ID:           eventID,
		EventType:    "interview_scheduled",
		PrimaryEmail: "user@example.com",
		Title:        "Interview\r\nScheduled",
		Body:         "Hello",
	}
	if failure := sender.Send(t.Context(), msg2); failure.code != "" {
		t.Fatalf("expected cached token delivery to succeed, got %+v", failure)
	}
	if tokenHits.Load() != 1 || gotSubject != "Interview Scheduled" {
		t.Fatalf("expected 1 token fetch and normalized subject, got hits=%d subject=%q", tokenHits.Load(), gotSubject)
	}

	// Cached 401 refreshes token and retries once.
	rejectFirstSend.Store(true)
	if failure := sender.Send(t.Context(), msg2); failure.code != "" {
		t.Fatalf("expected 401 retry to succeed, got %+v", failure)
	}
	if tokenHits.Load() != 2 || gotAuth != "Bearer tok-2" {
		t.Fatalf("expected refreshed token, got hits=%d auth=%q", tokenHits.Load(), gotAuth)
	}

	// Transient 429 vs permanent 403.
	sendStatus.Store(http.StatusTooManyRequests)
	if f := sender.Send(t.Context(), msg2); f.code != "azure_send_429" || f.permanent {
		t.Fatalf("expected transient 429 failure, got %+v", f)
	}
	sendStatus.Store(http.StatusForbidden)
	if f := sender.Send(t.Context(), msg2); f.code != "azure_send_403" || !f.permanent {
		t.Fatalf("expected permanent 403 failure, got %+v", f)
	}

	// Allowlist blocks before HTTP call.
	sender.cfg.RecipientAllowlist = []string{"approved@example.com"}
	if f := sender.Send(t.Context(), msg2); f.code != "smtp_recipient_not_allowed" || !f.permanent {
		t.Fatalf("expected allowlist rejection, got %+v", f)
	}
}
