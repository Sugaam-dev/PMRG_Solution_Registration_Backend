package notifications

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net"
	"net/http/httptest"
	"net/mail"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

func TestSMTPDelivery(t *testing.T) {
	certificateSource := httptest.NewTLSServer(nil)
	certificateSource.Close()
	serverTLS := &tls.Config{Certificates: certificateSource.TLS.Certificates, MinVersion: tls.VersionTLS12}
	roots := x509.NewCertPool()
	roots.AddCert(certificateSource.Certificate())
	for _, tt := range []struct {
		name, security, auth, reply, want string
		permanent                         bool
	}{
		{"Mailpit protocol", "none", "none", "", "", false},
		{"STARTTLS PLAIN", "starttls", "plain", "", "", false},
		{"implicit TLS LOGIN", "tls", "login", "", "", false},
		{"XOAUTH2", "starttls", "xoauth2", "", "", false},
		{"no downgrade", "starttls", "plain", "no-starttls", "smtp_starttls_required", true},
		{"untrusted certificate", "tls", "plain", "untrusted", "smtp_tls_failed", false},
		{"wrong TLS server name", "starttls", "plain", "wrong-name", "smtp_tls_failed", false},
		{"AUTH rejected", "starttls", "plain", "535 sensitive-auth-reply", "smtp_auth_535", true},
		{"XOAUTH2 rejected", "tls", "xoauth2", "xoauth2-challenge", "smtp_auth_535", true},
		{"temporary AUTH failure", "tls", "login", "454 sensitive-auth-reply", "smtp_auth_454", false},
		{"temporary recipient failure", "tls", "plain", "450 sensitive-recipient-reply", "smtp_recipient_450", false},
		{"permanent recipient failure", "tls", "plain", "550 sensitive-recipient-reply", "smtp_recipient_550", true},
		{"temporary DATA rejection", "tls", "plain", "451 sensitive-body-reply", "smtp_delivery_451", false},
		{"permanent DATA rejection", "tls", "plain", "554 sensitive-body-reply", "smtp_delivery_554", true},
		{"greeting timeout", "starttls", "plain", "wait-connect", "smtp_connect_timeout", false},
		{"authentication timeout", "starttls", "plain", "wait-auth", "smtp_auth_timeout", false},
		{"delivery timeout", "tls", "plain", "wait-delivery", "smtp_delivery_timeout", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			const secret = "synthetic-otp-secret-never-logged"
			id := pgtype.UUID{Bytes: uuid.New(), Valid: true}
			done := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err == nil {
					defer conn.Close()
					err = runSMTPFixture(conn, serverTLS, tt.security, tt.auth, tt.reply, RegistrationCode(secret, id.Bytes))
				}
				done <- err
			}()
			cfg := config.SMTPConfig{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port,
				Security: tt.security, AuthMethod: tt.auth, Username: "fixture-user", Password: "fixture-password",
				OAuthToken: "fixture-oauth-token", OTPSecret: secret,
				From:           mail.Address{Name: "PMRG Solution", Address: "sender@example.test"},
				ConnectTimeout: time.Second, AuthTimeout: time.Second, DeliveryTimeout: time.Second}
			clientTLS := &tls.Config{ServerName: cfg.Host, RootCAs: roots, MinVersion: tls.VersionTLS12}
			if tt.reply == "untrusted" {
				clientTLS.RootCAs = x509.NewCertPool()
			}
			if tt.reply == "wrong-name" {
				clientTLS.ServerName = "wrong.example.test"
			}
			if tt.reply == "wait-connect" {
				cfg.ConnectTimeout = 150 * time.Millisecond
			}
			if tt.reply == "wait-auth" {
				cfg.AuthTimeout = 150 * time.Millisecond
			}
			if tt.reply == "wait-delivery" {
				cfg.DeliveryTimeout = 150 * time.Millisecond
			}
			got := sendSMTP(t.Context(), cfg, db.ClaimEmailNotificationRow{
				ID: id, PrimaryEmail: "candidate@example.test", EventType: "registration_verification",
			}, clientTLS)
			if got.code != tt.want || got.permanent != tt.permanent {
				t.Errorf("delivery result = %+v, want %q permanent=%v", got, tt.want, tt.permanent)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func runSMTPFixture(conn net.Conn, tlsConfig *tls.Config, security, auth, failure, otp string) error {
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return err
	}
	if security == "tls" {
		conn = tls.Server(conn, tlsConfig)
	}
	wire := textproto.NewConn(conn)
	line := func(prefix string) error {
		got, err := wire.ReadLine()
		if err == nil && !strings.HasPrefix(got, prefix) {
			return fmt.Errorf("expected SMTP command %q", strings.Fields(prefix)[0])
		}
		return err
	}
	waitForDisconnect := func() error {
		if _, err := wire.ReadLine(); err == nil {
			return fmt.Errorf("unexpected SMTP command while waiting for disconnect")
		}
		return nil
	}
	if failure == "wait-connect" {
		return waitForDisconnect()
	}
	if err := wire.PrintfLine("220 localhost SMTP fixture"); err != nil {
		if failure == "untrusted" {
			return nil
		}
		return err
	}
	if err := line("EHLO "); err != nil {
		return err
	}
	if security == "starttls" && failure != "no-starttls" {
		_ = wire.PrintfLine("250-localhost\r\n250 STARTTLS")
		if err := line("STARTTLS"); err != nil {
			return err
		}
		_ = wire.PrintfLine("220 ready")
		wire = textproto.NewConn(tls.Server(conn, tlsConfig))
		if err := line("EHLO "); err != nil {
			if failure == "wrong-name" {
				return nil
			}
			return err
		}
	}
	_ = wire.PrintfLine("250-localhost\r\n250 AUTH PLAIN LOGIN XOAUTH2")
	if failure == "no-starttls" {
		return waitForDisconnect()
	}
	encoded := base64.StdEncoding.EncodeToString
	switch auth {
	case "plain":
		if err := line("AUTH PLAIN " + encoded([]byte("\x00fixture-user\x00fixture-password"))); err != nil {
			return err
		}
	case "login":
		if err := line("AUTH LOGIN"); err != nil {
			return err
		}
		_ = wire.PrintfLine("334 %s", encoded([]byte("Username:")))
		if err := line(encoded([]byte("fixture-user"))); err != nil {
			return fmt.Errorf("unexpected LOGIN username response")
		}
		_ = wire.PrintfLine("334 %s", encoded([]byte("Password:")))
		if err := line(encoded([]byte("fixture-password"))); err != nil {
			return fmt.Errorf("unexpected LOGIN password response")
		}
	case "xoauth2":
		if err := line("AUTH XOAUTH2 " + encoded([]byte("user=fixture-user\x01auth=Bearer fixture-oauth-token\x01\x01"))); err != nil {
			return err
		}
	}
	if failure == "wait-auth" {
		return waitForDisconnect()
	}
	if failure == "xoauth2-challenge" {
		_ = wire.PrintfLine("334 %s", encoded([]byte(`{"status":"401"}`)))
		got, err := wire.ReadLine()
		if err != nil || got != "" {
			return fmt.Errorf("XOAUTH2 error challenge did not receive an empty response")
		}
		return wire.PrintfLine("535 sensitive-auth-reply")
	}
	if strings.HasSuffix(failure, "auth-reply") {
		return wire.PrintfLine("%s", failure)
	}
	if auth != "none" {
		_ = wire.PrintfLine("235 authenticated")
	}
	if err := line("MAIL FROM:<sender@example.test>"); err != nil {
		return err
	}
	_ = wire.PrintfLine("250 ok")
	if err := line("RCPT TO:<candidate@example.test>"); err != nil {
		return err
	}
	if strings.HasSuffix(failure, "recipient-reply") {
		return wire.PrintfLine("%s", failure)
	}
	_ = wire.PrintfLine("250 ok")
	if err := line("DATA"); err != nil {
		return err
	}
	_ = wire.PrintfLine("354 send")
	content, err := wire.ReadDotBytes()
	if err != nil {
		return err
	}
	if !strings.Contains(string(content), "Your verification code is "+otp) ||
		!strings.Contains(string(content), "From: \"PMRG Solution\" <sender@example.test>") {
		return fmt.Errorf("SMTP payload missing expected sender or verification content")
	}
	if strings.HasSuffix(failure, "body-reply") {
		return wire.PrintfLine("%s", failure)
	}
	if failure == "wait-delivery" {
		return waitForDisconnect()
	}
	return wire.PrintfLine("250 queued")
}

func TestSMTPRecipientAndHeaders(t *testing.T) {
	var cfg config.SMTPConfig
	cfg.RecipientAllowlist = []string{"approved@example.test"}
	message := db.ClaimEmailNotificationRow{PrimaryEmail: "different@example.test"}
	if got := send(t.Context(), cfg, message); got.code != "smtp_recipient_not_allowed" || !got.permanent {
		t.Fatal("recipient allowlist did not block delivery before connection")
	}
	message.PrimaryEmail = "approved@example.test\r\nBcc: other@example.test"
	if got := send(t.Context(), cfg, message); got.code != "smtp_invalid_recipient" || !got.permanent {
		t.Fatal("invalid recipient did not fail before connection")
	}
	message.Title = "Hello\r\nBcc: other@example.test"
	var output strings.Builder
	if err := writeEmail(&output, mail.Address{Address: "sender@example.test"}, mail.Address{Address: "approved@example.test"}, message); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "\r\nBcc:") {
		t.Fatal("subject created an extra header")
	}
}

func TestPlaintextSMTPRoutes(t *testing.T) {
	if !localSMTPDestination("localhost", net.ParseIP("127.0.0.1")) ||
		!localSMTPDestination("mailpit", net.ParseIP("172.17.0.2")) ||
		localSMTPDestination("mailpit", net.ParseIP("203.0.113.10")) ||
		localSMTPDestination("localhost", net.ParseIP("172.17.0.2")) {
		t.Fatal("plaintext SMTP destination policy differs from loopback and private Docker Mailpit")
	}
}

func TestPrepareEmailPasswordResetOTP(t *testing.T) {
	var id [16]byte
	id[0] = 7
	secret := "test-otp-secret"
	cfg := config.SMTPConfig{OTPSecret: secret}
	row := db.ClaimEmailNotificationRow{
		PrimaryEmail: "student@example.com",
		EventType:    "password_reset_otp",
	}
	row.ID.Bytes = id
	row.ID.Valid = true

	to, prepared, failure := prepareEmail(cfg, row)
	if failure.code != "" || to.Address != "student@example.com" {
		t.Fatalf("expected password_reset_otp prepareEmail to succeed, got failure=%+v to=%+v", failure, to)
	}
	expectedCode := PasswordResetCode(secret, id)
	if len(expectedCode) != 6 || expectedCode == RegistrationCode(secret, id) {
		t.Fatalf("expected distinct 6-digit password reset code, got %q", expectedCode)
	}
	if !strings.Contains(prepared.Body, expectedCode) {
		t.Fatalf("prepared email body did not include password reset code %q", expectedCode)
	}
	rendered := renderEmailHTML(prepared)
	if !strings.Contains(rendered, expectedCode) || !strings.Contains(rendered, "Password Recovery") {
		t.Fatal("rendered HTML email missing password reset OTP block or theme badge")
	}
}
