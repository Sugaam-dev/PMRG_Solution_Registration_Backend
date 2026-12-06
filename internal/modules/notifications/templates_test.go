package notifications

import (
	"strings"
	"testing"

	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

func TestRenderEmailHTML_InterviewBookingAndAdminAlert(t *testing.T) {
	meetURL := "https://meet.google.com/abc-defg-hij"

	candHTML := renderEmailHTML(db.ClaimEmailNotificationRow{
		EventType:    "interview_booked",
		PrimaryEmail: "cand@example.com",
		Title:        "Interview Scheduled",
		Body: "Your PMRG internship interview has been confirmed.\n" +
			"Date: Mon, 07 Dec 2026\n" +
			"Time: 10:00 AM – 10:30 AM IST\n" +
			"Duration: 30 minutes\n" +
			"Meeting Link: " + meetURL,
	})
	for _, want := range []string{"Join Interview Meeting", meetURL, "Mon, 07 Dec 2026", "10:00 AM"} {
		if !strings.Contains(candHTML, want) {
			t.Fatalf("candidate email HTML missing %q", want)
		}
	}

	adminHTML := renderEmailHTML(db.ClaimEmailNotificationRow{
		EventType:    "interview_booked_admin",
		PrimaryEmail: "admin@pmrgsolution.com",
		Title:        "Interview Slot Booked: Aarav Sharma (PMRG-2026-ABC123)",
		Body: "A candidate has booked an interview slot.\n" +
			"Candidate: Aarav Sharma (PMRG-2026-ABC123)\n" +
			"Email: cand@example.com\n" +
			"Batch: Batch 2026\n" +
			"Date: Mon, 07 Dec 2026\n" +
			"Time: 10:00 AM – 10:30 AM IST\n" +
			"Duration: 30 minutes\n" +
			"Meeting Link: " + meetURL,
	})
	for _, want := range []string{"Admin Slot Alert", "Aarav Sharma", "cand@example.com", "Batch 2026", meetURL} {
		if !strings.Contains(adminHTML, want) {
			t.Fatalf("admin email HTML missing %q", want)
		}
	}
}
