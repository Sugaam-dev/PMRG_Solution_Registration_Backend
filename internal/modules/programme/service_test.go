package programme

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestSlugRegex(t *testing.T) {
	for _, valid := range []string{"cohort-2026-01", "pmrg-2027", "backend-engineering", "ai1"} {
		if !slugRegex.MatchString(valid) {
			t.Fatalf("expected slug %q to match", valid)
		}
	}
	for _, invalid := range []string{"", "Batch 2026", "UPPERCASE", "slug_with_underscore", "bad/slug"} {
		if slugRegex.MatchString(invalid) {
			t.Fatalf("expected slug %q to be rejected", invalid)
		}
	}
}

func TestMapPGError(t *testing.T) {
	if err := mapPGError(&pgconn.PgError{Code: "23505"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for 23505, got %v", err)
	}
	if err := mapPGError(&pgconn.PgError{Code: "23503"}); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for 23503, got %v", err)
	}
	if err := mapPGError(&pgconn.PgError{Code: "23514"}); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for 23514, got %v", err)
	}
	sentinel := errors.New("other error")
	if err := mapPGError(sentinel); !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel unchanged, got %v", err)
	}
}
