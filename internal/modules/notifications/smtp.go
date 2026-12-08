package notifications

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

type smtpFailure struct {
	code      string
	permanent bool
}

var errPlaintextRoute = errors.New("SMTP plaintext destination must be local")

func classifySMTPFailure(stage string, err error) smtpFailure {
	var reply *textproto.Error
	if errors.As(err, &reply) && reply.Code >= 400 && reply.Code < 600 {
		return smtpFailure{code: "smtp_" + stage + "_" + strconv.Itoa(reply.Code), permanent: reply.Code >= 500}
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return smtpFailure{code: "smtp_" + stage + "_timeout"}
	}
	return smtpFailure{code: "smtp_" + stage + "_failed"}
}

func hmacOTPCode(secret, domain string, eventID [16]byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(domain))
	mac.Write(eventID[:])
	return fmt.Sprintf("%06d", binary.BigEndian.Uint64(mac.Sum(nil))%1_000_000)
}

// RegistrationCode derives the same code on every retry without storing it in the outbox.
func RegistrationCode(secret string, eventID [16]byte) string {
	return hmacOTPCode(secret, "pmrg:registration-verification:v1\x00", eventID)
}

// PasswordResetCode derives a deterministic 6-digit password-reset OTP for an outbox event.
func PasswordResetCode(secret string, eventID [16]byte) string {
	return hmacOTPCode(secret, "pmrg:password-reset:v1\x00", eventID)
}

func send(ctx context.Context, cfg config.SMTPConfig, message db.ClaimEmailNotificationRow) smtpFailure {
	return sendSMTP(ctx, cfg, message, &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12})
}

func prepareEmail(cfg config.SMTPConfig, message db.ClaimEmailNotificationRow) (mail.Address, db.ClaimEmailNotificationRow, smtpFailure) {
	to, err := mail.ParseAddress(message.PrimaryEmail)
	if err != nil || to.Address != message.PrimaryEmail || strings.ContainsAny(to.Address, "<> \t\r\n\x00") {
		return mail.Address{}, message, smtpFailure{code: "smtp_invalid_recipient", permanent: true}
	}
	if len(cfg.RecipientAllowlist) != 0 && !slices.ContainsFunc(cfg.RecipientAllowlist, func(allowed string) bool {
		return allowed == to.Address
	}) {
		return mail.Address{}, message, smtpFailure{code: "smtp_recipient_not_allowed", permanent: true}
	}
	if message.EventType == "registration_verification" {
		if cfg.OTPSecret == "" {
			return mail.Address{}, message, smtpFailure{code: "registration_verification_disabled", permanent: true}
		}
		message.Title = "Verify your PMRG Solution account"
		message.Body = "Your verification code is " + RegistrationCode(cfg.OTPSecret, message.ID.Bytes) + ".\n\n" +
			"The code is valid for 10 minutes from the time it was requested. If you did not request it, you can ignore this email."
	} else if message.EventType == "password_reset_otp" {
		if cfg.OTPSecret == "" {
			return mail.Address{}, message, smtpFailure{code: "password_reset_disabled", permanent: true}
		}
		message.Title = "Reset your PMRG Solution password"
		message.Body = "Your password reset verification code is " + PasswordResetCode(cfg.OTPSecret, message.ID.Bytes) + ".\n\n" +
			"The code is valid for 10 minutes from the time it was requested. If you did not request a password reset, you can safely ignore this email."
	}
	return *to, message, smtpFailure{}
}

func sendSMTP(ctx context.Context, cfg config.SMTPConfig, message db.ClaimEmailNotificationRow, tlsConfig *tls.Config) smtpFailure {
	to, message, failure := prepareEmail(cfg, message)
	if failure.code != "" {
		return failure
	}

	host := cfg.Host
	if cfg.Security == "none" && host == "localhost" {
		host = "127.0.0.1"
	}
	connectDeadline := time.Now().Add(cfg.ConnectTimeout)
	dialer := net.Dialer{Deadline: connectDeadline}
	if cfg.Security == "none" {
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			ip, _, err := net.SplitHostPort(address)
			if err != nil || !localSMTPDestination(cfg.Host, net.ParseIP(ip)) {
				return errPlaintextRoute
			}
			return nil
		}
	}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(cfg.Port)))
	if err != nil {
		if errors.Is(err, errPlaintextRoute) {
			return smtpFailure{code: "smtp_plaintext_route_blocked", permanent: true}
		}
		return classifySMTPFailure("connect", err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := conn.SetDeadline(connectDeadline); err != nil {
		return classifySMTPFailure("connect", err)
	}
	var transport net.Conn = conn
	if cfg.Security == "tls" {
		secure := tls.Client(conn, tlsConfig)
		if err := secure.HandshakeContext(ctx); err != nil {
			return classifySMTPFailure("tls", err)
		}
		transport = secure
	}
	client, err := smtp.NewClient(transport, cfg.Host)
	if err != nil {
		return classifySMTPFailure("connect", err)
	}
	defer client.Close()
	if err := client.Hello("localhost"); err != nil {
		return classifySMTPFailure("connect", err)
	}
	if cfg.Security == "starttls" {
		if supported, _ := client.Extension("STARTTLS"); !supported {
			return smtpFailure{code: "smtp_starttls_required", permanent: true}
		}
		if err := client.StartTLS(tlsConfig); err != nil {
			return classifySMTPFailure("tls", err)
		}
	}
	if cfg.AuthMethod != "none" {
		if err := conn.SetDeadline(time.Now().Add(cfg.AuthTimeout)); err != nil {
			return classifySMTPFailure("auth", err)
		}
		mechanism := strings.ToUpper(cfg.AuthMethod)
		supported, advertised := client.Extension("AUTH")
		if !supported || !slices.Contains(strings.Fields(strings.ToUpper(advertised)), mechanism) {
			return smtpFailure{code: "smtp_auth_mechanism_unavailable", permanent: true}
		}
		var credentials smtp.Auth = smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)
		if mechanism != "PLAIN" {
			credentials = &smtpCredentials{mechanism: mechanism, username: cfg.Username, password: cfg.Password, token: cfg.OAuthToken}
		}
		if _, encrypted := client.TLSConnectionState(); !encrypted {
			return smtpFailure{code: "smtp_auth_requires_tls", permanent: true}
		}
		if err := client.Auth(credentials); err != nil {
			return classifySMTPFailure("auth", err)
		}
	}
	if err := conn.SetDeadline(time.Now().Add(cfg.DeliveryTimeout)); err != nil {
		return classifySMTPFailure("delivery", err)
	}
	if err := client.Mail(cfg.From.Address); err != nil {
		return classifySMTPFailure("sender", err)
	}
	if err := client.Rcpt(to.Address); err != nil {
		return classifySMTPFailure("recipient", err)
	}
	w, err := client.Data()
	if err != nil {
		return classifySMTPFailure("delivery", err)
	}
	if err := writeEmail(w, cfg.From, to, message); err != nil {
		return classifySMTPFailure("delivery", err)
	}
	if err := w.Close(); err != nil {
		return classifySMTPFailure("delivery", err)
	}
	return smtpFailure{}
}

func localSMTPDestination(host string, ip net.IP) bool {
	return ip.IsLoopback() || (host == "mailpit" && ip.IsPrivate())
}

func writeEmail(w io.Writer, from, to mail.Address, message db.ClaimEmailNotificationRow) error {
	subject := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, message.Title)
	domain := from.Address[strings.LastIndex(from.Address, "@")+1:]
	if _, err := fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@%s>\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n",
		from.String(), to.String(), mime.QEncoding.Encode("UTF-8", subject), time.Now().UTC().Format(time.RFC1123Z), message.ID.String(), domain); err != nil {
		return err
	}
	body := quotedprintable.NewWriter(w)
	if _, err := io.WriteString(body, renderEmailHTML(message)); err != nil {
		return err
	}
	return body.Close()
}

type smtpCredentials struct {
	mechanism, username, password, token string
	step                                 int
}

func (a *smtpCredentials) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errors.New("SMTP authentication requires TLS")
	}
	if a.mechanism == "XOAUTH2" {
		return a.mechanism, []byte("user=" + a.username + "\x01auth=Bearer " + a.token + "\x01\x01"), nil
	}
	return a.mechanism, nil, nil
}

func (a *smtpCredentials) Next(_ []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	a.step++
	if a.mechanism == "XOAUTH2" && a.step == 1 {
		return []byte{}, nil
	}
	if a.mechanism == "LOGIN" {
		switch a.step {
		case 1:
			return []byte(a.username), nil
		case 2:
			return []byte(a.password), nil
		}
	}
	return nil, errors.New("unexpected SMTP authentication challenge")
}
