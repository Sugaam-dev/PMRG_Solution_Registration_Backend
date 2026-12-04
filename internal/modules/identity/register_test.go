package identity

import (
	"errors"
	"testing"
	"time"
)

func TestParseAndValidateAdultDOB(t *testing.T) {
	ref := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)

	t.Run("exact_18th_birthday_eligible", func(t *testing.T) {
		dob, err := ParseAndValidateAdultDOB("2008-03-01", ref)
		if err != nil {
			t.Fatalf("expected exact 18th birthday to be eligible, got: %v", err)
		}
		if dob.Format("2006-01-02") != "2008-03-01" {
			t.Fatalf("unexpected dob: %v", dob)
		}
	})

	t.Run("one_day_before_18th_birthday_rejected", func(t *testing.T) {
		_, err := ParseAndValidateAdultDOB("2008-03-02", ref)
		if !errors.Is(err, ErrUnderageCandidate) {
			t.Fatalf("expected ErrUnderageCandidate, got: %v", err)
		}
	})

	t.Run("leap_year_birthday_boundaries", func(t *testing.T) {
		// Born 2008-02-29: on 2026-02-28 (non-leap year) is still 17; on 2026-03-01 turns 18.
		feb28 := time.Date(2026, time.February, 28, 0, 0, 0, 0, time.UTC)
		if _, err := ParseAndValidateAdultDOB("2008-02-29", feb28); !errors.Is(err, ErrUnderageCandidate) {
			t.Fatalf("expected 2008-02-29 on 2026-02-28 to be underage, got: %v", err)
		}
		mar01 := time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC)
		if _, err := ParseAndValidateAdultDOB("2008-02-29", mar01); err != nil {
			t.Fatalf("expected 2008-02-29 on 2026-03-01 to be eligible, got: %v", err)
		}
	})

	t.Run("future_and_invalid_dates_rejected", func(t *testing.T) {
		for _, raw := range []string{"", "2026-03-02", "2099-01-01", "2020-02-30", "01-03-2000", "not-a-date"} {
			if _, err := ParseAndValidateAdultDOB(raw, ref); !errors.Is(err, ErrInvalidBirthDate) {
				t.Fatalf("expected ErrInvalidBirthDate for %q, got: %v", raw, err)
			}
		}
	})
}
