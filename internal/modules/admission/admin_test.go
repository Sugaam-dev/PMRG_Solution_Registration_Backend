package admission

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

func TestEscapeLikePattern(t *testing.T) {
	got := escapeLikePattern(`100%_test\path`)
	want := `100\%\_test\\path`
	if got != want {
		t.Fatalf("escapeLikePattern = %q, want %q", got, want)
	}
}

func TestDeriveDocumentStatus(t *testing.T) {
	uid := pgtype.UUID{Bytes: uuid.New(), Valid: true}
	cases := []struct {
		name   string
		id     pgtype.UUID
		upload pgtype.Text
		scan   pgtype.Text
		want   string
	}{
		{"missing_id", pgtype.UUID{}, pgtype.Text{}, pgtype.Text{}, "missing"},
		{"initiated", uid, pgtype.Text{String: "initiated", Valid: true}, pgtype.Text{String: "pending", Valid: true}, "initiated"},
		{"pending", uid, pgtype.Text{String: "uploaded", Valid: true}, pgtype.Text{String: "pending", Valid: true}, "pending"},
		{"scanning", uid, pgtype.Text{String: "uploaded", Valid: true}, pgtype.Text{String: "scanning", Valid: true}, "pending"},
		{"clean", uid, pgtype.Text{String: "uploaded", Valid: true}, pgtype.Text{String: "clean", Valid: true}, "clean"},
		{"infected", uid, pgtype.Text{String: "uploaded", Valid: true}, pgtype.Text{String: "infected", Valid: true}, "infected"},
		{"scan_failed", uid, pgtype.Text{String: "uploaded", Valid: true}, pgtype.Text{String: "scan_failed", Valid: true}, "scan_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := deriveDocumentStatus(tc.id, tc.upload, tc.scan); got != tc.want {
				t.Fatalf("deriveDocumentStatus() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestValidateAdminListFilter(t *testing.T) {
	f, err := validateAdminListFilter(AdminListStudentsFilter{})
	if err != nil {
		t.Fatalf("unexpected error on empty filter: %v", err)
	}
	if f.Page != 1 || f.PageSize != 20 || f.SortBy != "registered_at" || f.SortOrder != "desc" {
		t.Fatalf("unexpected defaults: %+v", f)
	}

	now := time.Now().UTC()
	earlier := now.Add(-24 * time.Hour)

	invalid := []AdminListStudentsFilter{
		{ApplicationStatus: "approved"},
		{OnboardingStage: "hired"},
		{DocumentStatus: "bypassed"},
		{SortBy: "password_hash"},
		{SortOrder: "random"},
		{Page: -1},
		{PageSize: 101},
		{RegisteredFrom: &now, RegisteredTo: &earlier},
		{Search: string(make([]byte, 101))},
	}
	for i, tc := range invalid {
		if _, err := validateAdminListFilter(tc); err == nil {
			t.Fatalf("case %d: expected validation error, got nil", i)
		}
	}
}

func TestComputeCompleteness(t *testing.T) {
	adultDOB := pgtype.Date{Time: time.Date(2000, 1, 15, 0, 0, 0, 0, time.UTC), Valid: true}
	prof := &db.GetStudentProfileByUserIDRow{DateOfBirth: adultDOB}
	cleanDoc := &AdminDocumentMetaDTO{UploadStatus: "uploaded", ScanStatus: "clean"}
	pendingDoc := &AdminDocumentMetaDTO{UploadStatus: "uploaded", ScanStatus: "pending"}

	c1 := computeCompleteness(false, nil, nil, nil)
	if c1.ReadyForSubmission || c1.ProfileCompleted || c1.EmailVerified {
		t.Fatalf("expected incomplete candidate, got %+v", c1)
	}

	c2 := computeCompleteness(true, prof, pendingDoc, nil)
	if c2.ReadyForSubmission || !c2.ResumeUploaded || c2.ResumeScanClean {
		t.Fatalf("expected pending scan to block readiness, got %+v", c2)
	}

	c3 := computeCompleteness(true, prof, cleanDoc, []ApplicationDTO{{ApplicationStatus: "submitted"}})
	if !c3.ReadyForSubmission || !c3.ApplicationSubmitted || len(c3.MissingRequirements) != 0 {
		t.Fatalf("expected fully complete submitted state, got %+v", c3)
	}
}

func TestPGTypeUUIDSliceEncodePlan(t *testing.T) {
	m := pgtype.NewMap()
	id := pgtype.UUID{Bytes: uuid.New(), Valid: true}
	if plan := m.PlanEncode(pgtype.UUIDOID, pgtype.BinaryFormatCode, id); plan == nil {
		t.Fatal("expected binary encode plan for pgtype.UUID")
	}
	ids := []pgtype.UUID{id}
	if plan := m.PlanEncode(pgtype.UUIDArrayOID, pgtype.BinaryFormatCode, ids); plan == nil {
		t.Fatal("expected binary encode plan for []pgtype.UUID")
	}
}
