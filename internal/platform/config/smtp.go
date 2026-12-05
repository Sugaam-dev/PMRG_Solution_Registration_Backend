package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/mail"
	"strconv"
	"strings"
	"time"
)

type SMTPConfig struct {
	Enabled                                      bool
	Host, Security, AuthMethod                   string
	Port                                         int
	From                                         mail.Address
	Username, Password, OAuthToken               string
	ConnectTimeout, AuthTimeout, DeliveryTimeout time.Duration
	RecipientAllowlist                           []string
	OTPSecret                                    string
}

func (c SMTPConfig) LogValue() slog.Value {
	return slog.GroupValue(slog.Bool("enabled", c.Enabled), slog.String("security", c.Security))
}

func loadSMTP(cfg Config, get func(string, string) string, lookup func(string) (string, bool)) (SMTPConfig, error) {
	var c SMTPConfig
	var err error
	c.Host = strings.ToLower(get("SMTP_HOST", ""))
	localHost := c.Host == "localhost" || c.Host == "127.0.0.1" || c.Host == "::1" || c.Host == "mailpit"
	localTest := (cfg.AppEnv == "local" || cfg.AppEnv == "test") && cfg.AuthProvider == "local_test" &&
		ValidateLocalDevSeedDatabaseURL(cfg.DatabaseURL) == nil
	// Preserve existing local scripts that explicitly select a Mailpit host.
	_, explicitEnable := lookup("EMAIL_ENABLED")
	legacyMailpit := !explicitEnable && localTest && localHost && get("SMTP_SECURITY", "") == ""
	switch strings.ToLower(get("EMAIL_ENABLED", strconv.FormatBool(legacyMailpit))) {
	case "true":
		c.Enabled = true
	case "false":
		return c, nil
	default:
		return c, errors.New("EMAIL_ENABLED must be true or false")
	}
	if get("EMAIL_PROVIDER", "smtp") != "smtp" {
		return c, errors.New("EMAIL_PROVIDER must be smtp")
	}
	if !validSMTPHost(c.Host) {
		return c, errors.New("SMTP_HOST must be a hostname or an IP address without a port")
	}
	defaultSecurity, defaultPort, defaultAuth, defaultFrom := "starttls", "587", "plain", ""
	if legacyMailpit {
		defaultSecurity = "none"
	}
	c.Security = strings.ToLower(get("SMTP_SECURITY", defaultSecurity))
	switch c.Security {
	case "none":
		if !localTest || !localHost {
			return c, errors.New("SMTP_SECURITY=none requires local/test auth, a local development database, and a Mailpit or loopback host")
		}
		defaultPort, defaultAuth, defaultFrom = "1025", "none", "noreply@pmrg.test"
	case "tls":
		defaultPort = "465"
	case "starttls":
	default:
		return c, errors.New("SMTP_SECURITY must be starttls, tls, or none")
	}
	if cfg.AppEnv == "test" && c.Security != "none" {
		return c, errors.New("APP_ENV=test supports only local Mailpit SMTP")
	}
	c.Port, err = strconv.Atoi(get("SMTP_PORT", defaultPort))
	if err != nil || c.Port < 1 || c.Port > 65535 {
		return c, errors.New("SMTP_PORT must be between 1 and 65535")
	}
	from, ok := lookup("SMTP_FROM_EMAIL")
	if !ok {
		from, _ = lookup("SMTP_FROM")
		if from == "" {
			from = defaultFrom
		}
	}
	name, hasName := lookup("SMTP_FROM_NAME")
	address, err := mail.ParseAddress(from)
	if err != nil || strings.ContainsAny(from+name, "\r\n\x00") || !validEnvelope(address.Address) ||
		(ok && address.Address != from) || len(name) > 120 {
		return c, errors.New("SMTP_FROM_EMAIL and SMTP_FROM_NAME must specify a valid sender")
	}
	c.From = *address
	if hasName {
		c.From.Name = name
	} else if c.From.Name == "" {
		c.From.Name = "PMRG Solution"
	}
	c.AuthMethod = strings.ToLower(get("SMTP_AUTH_METHOD", defaultAuth))
	c.Username, _ = lookup("SMTP_USERNAME")
	c.Password, _ = lookup("SMTP_PASSWORD")
	c.OAuthToken, _ = lookup("SMTP_OAUTH_TOKEN")
	if strings.ContainsAny(c.Username+c.Password+c.OAuthToken, "\r\n\x00\x01") {
		return c, errors.New("SMTP credentials contain invalid characters")
	}
	switch c.AuthMethod {
	case "none":
		if c.Security != "none" || c.Username != "" || c.Password != "" || c.OAuthToken != "" {
			return c, errors.New("SMTP_AUTH_METHOD=none is for credential-free local Mailpit only")
		}
	case "plain", "login", "xoauth2":
		if c.Security == "none" || strings.TrimSpace(c.Username) == "" {
			return c, errors.New("SMTP authentication requires encrypted transport and SMTP_USERNAME")
		}
		if c.AuthMethod == "xoauth2" && (c.OAuthToken == "" || c.Password != "" || strings.ContainsAny(c.OAuthToken, " \t")) {
			return c, errors.New("SMTP_AUTH_METHOD=xoauth2 requires SMTP_OAUTH_TOKEN and an empty SMTP_PASSWORD")
		}
		if c.AuthMethod != "xoauth2" && (strings.TrimSpace(c.Password) == "" || c.OAuthToken != "") {
			return c, errors.New("SMTP password authentication requires SMTP_PASSWORD and an empty SMTP_OAUTH_TOKEN")
		}
	default:
		return c, errors.New("SMTP_AUTH_METHOD must be plain, login, xoauth2, or none")
	}
	for _, setting := range []struct {
		key, fallback string
		max           time.Duration
		value         *time.Duration
	}{
		{"SMTP_CONNECT_TIMEOUT", "4s", 5 * time.Second, &c.ConnectTimeout},
		{"SMTP_AUTH_TIMEOUT", "6s", 8 * time.Second, &c.AuthTimeout},
		{"SMTP_DELIVERY_TIMEOUT", "10s", 10 * time.Second, &c.DeliveryTimeout},
	} {
		*setting.value, err = time.ParseDuration(get(setting.key, setting.fallback))
		if err != nil || *setting.value <= 0 || *setting.value > setting.max {
			return c, fmt.Errorf("%s must be a positive duration of at most %s", setting.key, setting.max)
		}
	}
	if raw := get("SMTP_RECIPIENT_ALLOWLIST", ""); raw != "" {
		for _, item := range strings.Split(raw, ",") {
			email := strings.TrimSpace(item)
			if !validEnvelope(email) {
				return c, errors.New("SMTP_RECIPIENT_ALLOWLIST must contain comma-separated email addresses")
			}
			c.RecipientAllowlist = append(c.RecipientAllowlist, email)
		}
	}
	if cfg.AuthProvider == "local_test" {
		c.OTPSecret = get("EMAIL_OTP_SECRET", "")
		if c.Security == "none" && c.OTPSecret == "" {
			c.OTPSecret = cfg.CSRFSecret
		}
		if len(c.OTPSecret) < 32 {
			return c, errors.New("EMAIL_OTP_SECRET must have at least 32 characters for local registration with external SMTP")
		}
	}
	return c, nil
}

func validEnvelope(value string) bool {
	a, err := mail.ParseAddress(value)
	return err == nil && a.Address == value && !strings.ContainsAny(value, "<> \t\r\n\x00") && len(value) <= 254
}

func validSMTPHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	if len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
				return false
			}
		}
	}
	return true
}
