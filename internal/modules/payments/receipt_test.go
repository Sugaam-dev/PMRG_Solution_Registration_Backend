package payments

import (
	"bytes"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

func TestBuildReceiptPDFContainsBrandingAndDetails(t *testing.T) {
	completed := time.Date(2026, 12, 8, 10, 45, 0, 0, time.UTC)
	issued := time.Date(2026, 12, 8, 10, 46, 0, 0, time.UTC)

	pdfBytes, err := buildReceiptPDF(receiptData{
		Core: db.PaymentReceiptRow{
			ID:                pgtype.UUID{Bytes: uuid.MustParse("11111111-2222-3333-4444-555555555555"), Valid: true},
			Issuer:            "PMRG Solution",
			CreatedAt:         pgtype.Timestamptz{Time: issued, Valid: true},
			EnrollmentID:      pgtype.UUID{Bytes: uuid.MustParse("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"), Valid: true},
			CandidateName:     "Pamir Nayak",
			ProgrammeName:     "PMRG 6-Month Engineering Internship",
			MerchantOrderID:   pgtype.UUID{Bytes: uuid.MustParse("99999999-8888-7777-6666-555555555555"), Valid: true},
			ProviderPaymentID: "cf_pay_987654321",
			AmountPaise:       1180000,
			Currency:          "INR",
			CompletedAt:       pgtype.Timestamptz{Time: completed, Valid: true},
		},
		BaseAmountPaise:   1000000,
		GstRateBps:        1800,
		GstAmountPaise:    180000,
		CandidateEmail:    "pamir@example.com",
		CandidatePhone:    "+91 9876543210",
		InternCode:        "PMRG-INT-2026-001",
		College:           "NIT Rourkela",
		City:              "Pune",
		ProgrammeCode:     "pmrg-intern-2026",
		CohortName:        "Batch 2026 - Intake 1",
		CohortCode:        "cohort-2026-01",
		DurationMonths:    6,
		Tracks:            "Agentic AI Systems, Cloud & DevOps",
		ReservationStatus: "confirmed",
		Provider:          "cashfree_sandbox",
		ProviderOrderID:   "order_cf_123456",
		VerifiedAt:        &issued,
	})
	if err != nil {
		t.Fatalf("buildReceiptPDF failed: %v", err)
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		t.Fatalf("expected PDF header, got %q", pdfBytes[:min(16, len(pdfBytes))])
	}
	if !bytes.Contains(pdfBytes, []byte("/Subtype /Image")) {
		t.Fatal("expected embedded company logo image in receipt PDF")
	}
}

func TestFormatHelpers(t *testing.T) {
	if got := formatCurrency("INR", 1199700); got != "INR 11,997.00" {
		t.Fatalf("formatCurrency mismatch: %q", got)
	}
	if got := formatCurrency("INR", 123456789); got != "INR 12,34,567.89" {
		t.Fatalf("formatCurrency Indian grouping mismatch: %q", got)
	}
	if got := amountInWords("INR", 1199700); got != "Rupees Eleven Thousand Nine Hundred Ninety Seven Only" {
		t.Fatalf("amountInWords mismatch: %q", got)
	}
}

func TestCalculateFeeWithGST(t *testing.T) {
	cases := []struct {
		base, wantGST, wantTotal int64
	}{
		{1000000, 180000, 1180000},
		{1199700, 215946, 1415646},
		{12345, 2222, 14567},
		{100, 18, 118},
		{9007199254740991, 1621295865853378, 10628495120594369},
	}
	for _, tc := range cases {
		gst, total := calculateFeeWithGST(tc.base, defaultGSTRateBPS)
		if gst != tc.wantGST || total != tc.wantTotal {
			t.Fatalf("calculateFeeWithGST(%d) = (%d, %d), want (%d, %d)", tc.base, gst, total, tc.wantGST, tc.wantTotal)
		}
	}
}

func TestBuildPaymentActivatedNotification(t *testing.T) {
	en := db.PaymentEnrollmentRow{
		FullName:                 "Pamir Nayak",
		ProgrammeName:            "PMRG 6-Month Engineering Internship",
		CohortName:               "Batch 2026 - Intake 1",
		ReservationDurationHours: pgtype.Int4{Int32: 24, Valid: true},
	}
	ob := db.PmrgPaymentObligation{
		BaseAmountPaise: 1000000,
		GstRateBps:      1800,
		GstAmountPaise:  180000,
		AmountPaise:     1180000,
		Currency:        "INR",
		DeadlineAt:      pgtype.Timestamptz{Time: time.Date(2026, 12, 9, 16, 30, 0, 0, time.UTC), Valid: true},
	}
	title, body := buildPaymentActivatedNotification(en, ob, "https://www.pmrgsolution.com/payments")
	if title == "" {
		t.Fatal("expected non-empty notification title")
	}
	for _, want := range []string{
		"Programme: PMRG 6-Month Engineering Internship",
		"Batch: Batch 2026 - Intake 1",
		"Base Fee: INR 10,000.00",
		"GST (18%): INR 1,800.00",
		"Total Payable: INR 11,800.00",
		"24 hours window",
		"Dashboard Link: https://www.pmrgsolution.com/dashboard",
		"Payments Link: https://www.pmrgsolution.com/payments",
	} {
		if !bytes.Contains([]byte(body), []byte(want)) {
			t.Fatalf("notification body missing %q\nbody:\n%s", want, body)
		}
	}

	reopenTitle, reopenBody := buildPaymentWindowNotification(en, ob, 48, "https://www.pmrgsolution.com/payments", true)
	if reopenTitle != "Payment Window Re-opened - Complete Your Admission Payment" {
		t.Fatalf("unexpected reopen title: %q", reopenTitle)
	}
	for _, want := range []string{
		"re-opened",
		"48 hours window",
		"Status: Payment Window Re-opened - Complete Payment on Dashboard",
	} {
		if !bytes.Contains([]byte(reopenBody), []byte(want)) {
			t.Fatalf("reopen notification body missing %q\nbody:\n%s", want, reopenBody)
		}
	}
}
