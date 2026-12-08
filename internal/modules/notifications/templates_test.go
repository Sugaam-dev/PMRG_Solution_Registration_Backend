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

func TestRenderEmailHTML_PaymentActivated(t *testing.T) {
	paymentHTML := renderEmailHTML(db.ClaimEmailNotificationRow{
		EventType:    "payment_available",
		PrimaryEmail: "student@example.com",
		Title:        "Payment Activated - Complete Your Admission Payment",
		Body: "Dear Pamir Nayak,\n\n" +
			"Your admission payment window is now activated. Please check your dashboard and complete your payment before the deadline to confirm your internship seat.\n\n" +
			"Candidate: Pamir Nayak\n" +
			"Programme: PMRG 6-Month Engineering Internship\n" +
			"Batch: Batch 2026 - Intake 1\n" +
			"Base Fee: INR 10,000.00\n" +
			"GST (18%): INR 1,800.00\n" +
			"Total Payable: INR 11,800.00\n" +
			"Payment Deadline: 09 Dec 2026, 10:00 PM IST (24 hours window)\n" +
			"Status: Payment Activated - Complete Payment on Dashboard\n" +
			"Dashboard Link: https://www.pmrgsolution.com/dashboard\n" +
			"Payments Link: https://www.pmrgsolution.com/payments",
	})
	for _, want := range []string{
		"Payment Activated",
		"PMRG 6-Month Engineering Internship",
		"Base Fee",
		"INR 10,000.00",
		"GST (18%)",
		"INR 1,800.00",
		"Total Payable",
		"INR 11,800.00",
		"Complete Payment Now",
		"https://www.pmrgsolution.com/payments",
		"https://www.pmrgsolution.com/dashboard",
	} {
		if !strings.Contains(paymentHTML, want) {
			t.Fatalf("payment email HTML missing %q", want)
		}
	}
}
