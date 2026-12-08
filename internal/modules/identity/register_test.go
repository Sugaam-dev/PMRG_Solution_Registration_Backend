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

func TestCandidateRegistrationValidators(t *testing.T) {
	t.Run("full_name", func(t *testing.T) {
		for _, ok := range []string{"Aarav Sharma", "Sita Devi", "Mary Jane"} {
			if err := ValidateCandidateFullName(ok); err != nil {
				t.Fatalf("expected %q to pass, got %v", ok, err)
			}
		}
		for _, bad := range []string{"", "A", "Aarav123", "Aarav@Sharma", "John_Doe", "12345", "Jane.Doe"} {
			if err := ValidateCandidateFullName(bad); err == nil {
				t.Fatalf("expected %q to fail full_name validation", bad)
			}
		}
	})

	t.Run("email", func(t *testing.T) {
		for _, ok := range []string{"aarav@college.edu.in", "user.name+1@example.com"} {
			if err := ValidateCandidateEmail(ok); err != nil {
				t.Fatalf("expected %q to pass, got %v", ok, err)
			}
		}
		for _, bad := range []string{"", "invalid", "a@b", "a@localhost", "a..b@example.com", "a@b..com"} {
			if err := ValidateCandidateEmail(bad); err == nil {
				t.Fatalf("expected %q to fail email validation", bad)
			}
		}
	})

	t.Run("phone", func(t *testing.T) {
		for _, ok := range []string{"+919876543210", "+14155552671", "+447700900077"} {
			if err := ValidateCandidatePhone(ok); err != nil {
				t.Fatalf("expected %q to pass, got %v", ok, err)
			}
		}
		for _, bad := range []string{"", "9876543210", "+91987654321", "+9198765432101", "+911234567890", "+01234567"} {
			if err := ValidateCandidatePhone(bad); err == nil {
				t.Fatalf("expected %q to fail phone validation", bad)
			}
		}
	})

	t.Run("password", func(t *testing.T) {
		for _, ok := range []string{"CandPass!2026", "Strong@123"} {
			if err := ValidateCandidatePassword(ok); err != nil {
				t.Fatalf("expected %q to pass, got %v", ok, err)
			}
		}
		for _, bad := range []string{"Ab1!xyz", "lowercase123!", "UPPERCASE123!", "NoDigits!Here", "NoSpecial123", "Has Space!123"} {
			if err := ValidateCandidatePassword(bad); err == nil {
				t.Fatalf("expected %q to fail password validation", bad)
			}
		}
	})
}

func TestIsEligiblePendingStudentReregistration(t *testing.T) {
	cases := []struct {
		name             string
		status           string
		deletedAtValid   bool
		hasVerifiedEmail bool
		authSubjectValid bool
		roles            []string
		want             bool
	}{
		{"pending_student_allowed", "pending_verification", false, false, true, []string{"student"}, true},
		{"active_user_blocked", "active", false, false, true, []string{"student"}, false},
		{"suspended_user_blocked", "suspended", false, false, true, []string{"student"}, false},
		{"deleted_user_blocked", "pending_verification", true, false, true, []string{"student"}, false},
		{"verified_email_blocked", "pending_verification", false, true, true, []string{"student"}, false},
		{"missing_auth_subject_blocked", "pending_verification", false, false, false, []string{"student"}, false},
		{"admin_role_blocked", "pending_verification", false, false, true, []string{"admin"}, false},
		{"multi_role_blocked", "pending_verification", false, false, true, []string{"student", "mentor"}, false},
		{"empty_roles_blocked", "pending_verification", false, false, true, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := isEligiblePendingStudentReregistration(tc.status, tc.deletedAtValid, tc.hasVerifiedEmail, tc.authSubjectValid, tc.roles)
			if got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
