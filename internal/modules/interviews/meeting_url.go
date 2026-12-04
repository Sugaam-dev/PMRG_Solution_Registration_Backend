package interviews

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

var (
	ErrInvalidMeetingURL = errors.New("invalid or unapproved meeting URL")
)

type ValidatedMeetingURL struct {
	RawURL   string
	Provider string
}

// ValidateMeetingURL enforces HTTPS-only, no embedded credentials, no localhost/private IPs,
// and exact hostname/subdomain matching against the configured allowlist.
func ValidateMeetingURL(raw string, allowedHosts []string, allowPrivate bool) (ValidatedMeetingURL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 {
		return ValidatedMeetingURL{}, ErrInvalidMeetingURL
	}
	if strings.ContainsAny(trimmed, "\r\n\t ") {
		return ValidatedMeetingURL{}, ErrInvalidMeetingURL
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return ValidatedMeetingURL{}, ErrInvalidMeetingURL
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return ValidatedMeetingURL{}, ErrInvalidMeetingURL
	}
	if u.User != nil {
		return ValidatedMeetingURL{}, ErrInvalidMeetingURL
	}

	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return ValidatedMeetingURL{}, ErrInvalidMeetingURL
	}

	if !allowPrivate {
		if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
			strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
			return ValidatedMeetingURL{}, ErrInvalidMeetingURL
		}
		if ip := net.ParseIP(host); ip != nil {
			return ValidatedMeetingURL{}, ErrInvalidMeetingURL
		}
	}

	matched := false
	for _, allowed := range allowedHosts {
		a := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(allowed, ".")))
		if a == "" {
			continue
		}
		if host == a || strings.HasSuffix(host, "."+a) {
			matched = true
			break
		}
	}
	if !matched {
		return ValidatedMeetingURL{}, ErrInvalidMeetingURL
	}

	return ValidatedMeetingURL{
		RawURL:   u.String(),
		Provider: inferMeetingProvider(host),
	}, nil
}

func inferMeetingProvider(host string) string {
	switch {
	case host == "meet.google.com" || strings.HasSuffix(host, ".meet.google.com"):
		return "google_meet"
	case host == "teams.microsoft.com" || strings.HasSuffix(host, ".teams.microsoft.com"):
		return "microsoft_teams"
	case host == "zoom.us" || strings.HasSuffix(host, ".zoom.us"):
		return "zoom"
	default:
		return "approved_https"
	}
}
