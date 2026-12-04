package interviews

import "testing"

func TestValidateMeetingURL(t *testing.T) {
	allowed := []string{"meet.google.com", "teams.microsoft.com", "zoom.us"}

	validCases := []struct {
		url      string
		provider string
	}{
		{"https://meet.google.com/abc-defg-hij", "google_meet"},
		{"https://teams.microsoft.com/l/meetup-join/123", "microsoft_teams"},
		{"https://us02web.zoom.us/j/123456789", "zoom"},
	}
	for _, tc := range validCases {
		got, err := ValidateMeetingURL(tc.url, allowed, false)
		if err != nil {
			t.Fatalf("expected valid URL %q, got error: %v", tc.url, err)
		}
		if got.Provider != tc.provider {
			t.Fatalf("expected provider %q for %q, got %q", tc.provider, tc.url, got.Provider)
		}
	}

	invalidCases := []string{
		"",
		"http://meet.google.com/abc-defg-hij",
		"javascript:alert(1)",
		"data:text/html,<h1>x</h1>",
		"file:///etc/passwd",
		"https://user:pass@meet.google.com/abc",
		"https://meet.google.com.evil.com/abc",
		"https://evil.com/?next=https://meet.google.com/abc",
		"https://localhost/meet",
		"https://127.0.0.1/meet",
		"https://10.0.0.1/meet",
		"https://meet.google.com/abc def",
	}
	for _, raw := range invalidCases {
		if _, err := ValidateMeetingURL(raw, allowed, false); err == nil {
			t.Fatalf("expected error for invalid URL %q", raw)
		}
	}
}
