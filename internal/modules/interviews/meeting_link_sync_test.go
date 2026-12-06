package interviews

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
)

func TestFormatInterviewWindowISTIncludesMeetingLinkWhenProvided(t *testing.T) {
	// 05:30 UTC == 11:00 AM IST
	startsAt := time.Date(2026, 12, 7, 5, 30, 0, 0, time.UTC)
	endsAt := startsAt.Add(30 * time.Minute)

	withLink := formatInterviewWindowIST(startsAt, endsAt, 30, " https://meet.google.com/abc-defg-hij ")
	for _, expected := range []string{
		"Date: Mon, 07 Dec 2026",
		"Time: 11:00 AM – 11:30 AM IST",
		"Duration: 30 minutes",
		"Meeting Link: https://meet.google.com/abc-defg-hij",
	} {
		if !strings.Contains(withLink, expected) {
			t.Fatalf("expected output to contain %q, got:\n%s", expected, withLink)
		}
	}

	withoutLink := formatInterviewWindowIST(startsAt, endsAt, 30, "   ")
	if strings.Contains(withoutLink, "Meeting Link:") {
		t.Fatalf("did not expect Meeting Link line when URL is blank, got:\n%s", withoutLink)
	}
}

func TestMergeSlotMeetingURL(t *testing.T) {
	t.Run("prefers_primary_url_when_non_empty", func(t *testing.T) {
		prov, url := mergeSlotMeetingURL(
			pgtype.Text{String: "google_meet", Valid: true},
			pgtype.Text{String: "  https://meet.google.com/primary-slot  ", Valid: true},
			pgtype.Text{String: "zoom", Valid: true},
			pgtype.Text{String: "https://zoom.us/j/123", Valid: true},
		)
		if prov.String != "google_meet" || !url.Valid || url.String != "https://meet.google.com/primary-slot" {
			t.Fatalf("unexpected result: prov=%+v url=%+v", prov, url)
		}
	})

	t.Run("falls_back_when_primary_blank_or_null", func(t *testing.T) {
		prov, url := mergeSlotMeetingURL(
			pgtype.Text{Valid: false},
			pgtype.Text{String: "   ", Valid: true},
			pgtype.Text{String: "google_meet", Valid: true},
			pgtype.Text{String: "https://meet.google.com/fallback-slot", Valid: true},
		)
		if prov.String != "google_meet" || !url.Valid || url.String != "https://meet.google.com/fallback-slot" {
			t.Fatalf("unexpected fallback result: prov=%+v url=%+v", prov, url)
		}
	})

	t.Run("returns_invalid_when_both_empty", func(t *testing.T) {
		_, url := mergeSlotMeetingURL(
			pgtype.Text{Valid: false},
			pgtype.Text{Valid: false},
			pgtype.Text{Valid: false},
			pgtype.Text{String: "", Valid: true},
		)
		if url.Valid {
			t.Fatalf("expected invalid url when both empty, got %+v", url)
		}
	})
}

func TestDeleteUnbookedInterviewDayGuards(t *testing.T) {
	svc := &Service{}
	actor := identity.AuthenticatedUser{UserID: uuid.New(), Roles: []string{"admin"}}
	if _, _, err := svc.DeleteUnbookedInterviewDay(context.Background(), actor, uuid.Nil, "127.0.0.1", "test", "req"); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for nil dayID, got %v", err)
	}
	if _, err := svc.DeleteAllUnbookedSlots(context.Background(), actor, nil, nil, "127.0.0.1", "test", "req"); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation without pool in DeleteAllUnbookedSlots, got %v", err)
	}
}
