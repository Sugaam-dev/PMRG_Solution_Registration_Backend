package admission

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

var (
	allowedApplicationStatuses = map[string]bool{
		"none":         true,
		"draft":        true,
		"submitted":    true,
		"under_review": true,
		"withdrawn":    true,
	}
	allowedOnboardingStages = map[string]bool{
		"registered_unverified": true,
		"slot_booked":           true,
		"selected":              true,
		"rejected":              true,
		"paid_awaiting_email":   true,
		"onboarded":             true,
		"completed":             true,
		"withdrawn":             true,
		"suspended":             true,
	}
	allowedDocumentStatuses = map[string]bool{
		"missing":     true,
		"initiated":   true,
		"pending":     true,
		"clean":       true,
		"infected":    true,
		"scan_failed": true,
	}
	allowedSortFields = map[string]bool{
		"registered_at":      true,
		"submitted_at":       true,
		"full_name":          true,
		"application_status": true,
		"intern_code":        true,
	}
	allowedSortOrders = map[string]bool{
		"asc":  true,
		"desc": true,
	}
)

type AdminListStudentsFilter struct {
	Search            string
	Programme         string
	Cohort            string
	Track             string
	ApplicationStatus string
	OnboardingStage   string
	DocumentStatus    string
	RegisteredFrom    *time.Time
	RegisteredTo      *time.Time
	SortBy            string
	SortOrder         string
	Page              int32
	PageSize          int32
}

type AdminStatsFilter struct {
	Programme      string
	Cohort         string
	RegisteredFrom *time.Time
	RegisteredTo   *time.Time
}

type AdminStudentListItem struct {
	UserID            uuid.UUID             `json:"user_id"`
	FullName          string                `json:"full_name"`
	Email             string                `json:"email"`
	Phone             *string               `json:"phone,omitempty"`
	UserStatus        string                `json:"user_status"`
	EmailVerified     bool                  `json:"email_verified"`
	EmailVerifiedAt   *time.Time            `json:"email_verified_at,omitempty"`
	RegisteredAt      time.Time             `json:"registered_at"`
	ProfileCompleted  bool                  `json:"profile_completed"`
	InternCode        *string               `json:"intern_code,omitempty"`
	College           *string               `json:"college,omitempty"`
	Degree            *string               `json:"degree,omitempty"`
	GraduationYear    *int16                `json:"graduation_year,omitempty"`
	City              *string               `json:"city,omitempty"`
	EnrollmentID      *uuid.UUID            `json:"enrollment_id"`
	HasApplication    bool                  `json:"has_application"`
	ApplicationStatus *string               `json:"application_status"`
	OnboardingStage   *string               `json:"onboarding_stage"`
	InteractionStatus *string               `json:"interaction_status,omitempty"`
	SubmittedAt       *time.Time            `json:"submitted_at,omitempty"`
	ProgrammeID       *uuid.UUID            `json:"programme_id,omitempty"`
	ProgrammeCode     *string               `json:"programme_code"`
	ProgrammeName     *string               `json:"programme_name,omitempty"`
	CohortID          *uuid.UUID            `json:"cohort_id,omitempty"`
	CohortCode        *string               `json:"cohort_code"`
	CohortName        *string               `json:"cohort_name,omitempty"`
	Tracks            []ApplicationTrackDTO `json:"tracks"`
	ResumeFileID      *uuid.UUID            `json:"resume_file_id"`
	DocumentStatus    string                `json:"document_status"`
	ResumeScanStatus  *string               `json:"resume_scan_status,omitempty"`
}

type AdminDocumentMetaDTO struct {
	FileID           uuid.UUID  `json:"file_id"`
	Purpose          string     `json:"purpose"`
	OriginalFilename string     `json:"original_filename"`
	DeclaredMimeType string     `json:"declared_mime_type"`
	DetectedMimeType *string    `json:"detected_mime_type,omitempty"`
	SizeBytes        int64      `json:"size_bytes"`
	SHA256Hex        *string    `json:"sha256_hex,omitempty"`
	UploadStatus     string     `json:"upload_status"`
	ScanStatus       string     `json:"scan_status"`
	ScanDetail       *string    `json:"scan_detail,omitempty"`
	UploadedAt       *time.Time `json:"uploaded_at,omitempty"`
	ScannedAt        *time.Time `json:"scanned_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
}

type RegistrationCompletenessDTO struct {
	EmailVerified        bool     `json:"email_verified"`
	ProfileCompleted     bool     `json:"profile_completed"`
	AgeEligible18Plus    bool     `json:"age_eligible_18_plus"`
	ResumeUploaded       bool     `json:"resume_uploaded"`
	ResumeScanClean      bool     `json:"resume_scan_clean"`
	ApplicationCreated   bool     `json:"application_created"`
	ApplicationSubmitted bool     `json:"application_submitted"`
	ReadyForSubmission   bool     `json:"ready_for_submission"`
	MissingRequirements  []string `json:"missing_requirements"`
}

func escapeLikePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func deriveDocumentStatus(resumeID pgtype.UUID, uploadStatus, scanStatus pgtype.Text) string {
	if !resumeID.Valid || !uploadStatus.Valid {
		return "missing"
	}
	if uploadStatus.String == "initiated" {
		return "initiated"
	}
	if uploadStatus.String == "uploaded" && scanStatus.Valid {
		switch scanStatus.String {
		case "clean":
			return "clean"
		case "infected":
			return "infected"
		case "scan_failed":
			return "scan_failed"
		case "pending", "scanning":
			return "pending"
		}
	}
	return "missing"
}

func validateAdminListFilter(f AdminListStudentsFilter) (AdminListStudentsFilter, error) {
	f.Search = strings.TrimSpace(f.Search)
	if len(f.Search) > 100 {
		return f, ErrValidation
	}
	f.Programme = strings.TrimSpace(f.Programme)
	f.Cohort = strings.TrimSpace(f.Cohort)
	f.Track = strings.TrimSpace(f.Track)
	f.ApplicationStatus = strings.ToLower(strings.TrimSpace(f.ApplicationStatus))
	f.OnboardingStage = strings.ToLower(strings.TrimSpace(f.OnboardingStage))
	f.DocumentStatus = strings.ToLower(strings.TrimSpace(f.DocumentStatus))
	f.SortBy = strings.ToLower(strings.TrimSpace(f.SortBy))
	f.SortOrder = strings.ToLower(strings.TrimSpace(f.SortOrder))

	if f.ApplicationStatus != "" && !allowedApplicationStatuses[f.ApplicationStatus] {
		return f, ErrValidation
	}
	if f.OnboardingStage != "" && !allowedOnboardingStages[f.OnboardingStage] {
		return f, ErrValidation
	}
	if f.DocumentStatus != "" && !allowedDocumentStatuses[f.DocumentStatus] {
		return f, ErrValidation
	}
	if f.RegisteredFrom != nil && f.RegisteredTo != nil && f.RegisteredFrom.After(*f.RegisteredTo) {
		return f, ErrValidation
	}
	if f.SortBy == "" {
		f.SortBy = "registered_at"
	} else if !allowedSortFields[f.SortBy] {
		return f, ErrValidation
	}
	if f.SortOrder == "" {
		f.SortOrder = "desc"
	} else if !allowedSortOrders[f.SortOrder] {
		return f, ErrValidation
	}
	if f.Page == 0 {
		f.Page = 1
	} else if f.Page < 1 {
		return f, ErrValidation
	}
	if f.PageSize == 0 {
		f.PageSize = 20
	} else if f.PageSize < 1 || f.PageSize > 100 {
		return f, ErrValidation
	}
	return f, nil
}

func pgTimestamptzFromPtr(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}

func pgTextPtr(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	v := t.String
	return &v
}

func pgUUIDPtr(u pgtype.UUID) *uuid.UUID {
	if !u.Valid {
		return nil
	}
	v := uuid.UUID(u.Bytes)
	return &v
}

func pgTimePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time.UTC()
	return &v
}

func (s *Service) AdminListStudents(ctx context.Context, rawFilter AdminListStudentsFilter) (map[string]any, error) {
	f, err := validateAdminListFilter(rawFilter)
	if err != nil {
		return nil, err
	}
	offset := (f.Page - 1) * f.PageSize
	sortKey := f.SortBy + "_" + f.SortOrder
	searchLike := escapeLikePattern(f.Search)
	regFrom := pgTimestamptzFromPtr(f.RegisteredFrom)
	regTo := pgTimestamptzFromPtr(f.RegisteredTo)

	rows, err := s.queries.ListAdminRegisteredStudentsFiltered(ctx, db.ListAdminRegisteredStudentsFilteredParams{
		Search:            f.Search,
		SearchLike:        searchLike,
		ProgrammeFilter:   f.Programme,
		CohortFilter:      f.Cohort,
		TrackFilter:       f.Track,
		ApplicationStatus: f.ApplicationStatus,
		OnboardingStage:   f.OnboardingStage,
		DocumentStatus:    f.DocumentStatus,
		RegisteredFrom:    regFrom,
		RegisteredTo:      regTo,
		SortKey:           sortKey,
		LimitVal:          f.PageSize,
		OffsetVal:         offset,
	})
	if err != nil {
		return nil, err
	}

	total, err := s.queries.CountAdminRegisteredStudentsFiltered(ctx, db.CountAdminRegisteredStudentsFilteredParams{
		Search:            f.Search,
		SearchLike:        searchLike,
		ProgrammeFilter:   f.Programme,
		CohortFilter:      f.Cohort,
		TrackFilter:       f.Track,
		ApplicationStatus: f.ApplicationStatus,
		OnboardingStage:   f.OnboardingStage,
		DocumentStatus:    f.DocumentStatus,
		RegisteredFrom:    regFrom,
		RegisteredTo:      regTo,
	})
	if err != nil {
		return nil, err
	}

	enrIDs := make([]pgtype.UUID, 0, len(rows))
	for _, r := range rows {
		if r.EnrollmentID.Valid {
			enrIDs = append(enrIDs, r.EnrollmentID)
		}
	}
	tracksByEnr, err := s.listAppTracksBatch(ctx, enrIDs)
	if err != nil {
		return nil, err
	}

	items := make([]AdminStudentListItem, 0, len(rows))
	for _, r := range rows {
		var gradYear *int16
		if r.GraduationYear.Valid {
			v := r.GraduationYear.Int16
			gradYear = &v
		}
		tracks := []ApplicationTrackDTO{}
		if r.EnrollmentID.Valid {
			if list, ok := tracksByEnr[uuid.UUID(r.EnrollmentID.Bytes)]; ok {
				tracks = list
			}
		}
		items = append(items, AdminStudentListItem{
			UserID:            uuid.UUID(r.UserID.Bytes),
			FullName:          r.FullName,
			Email:             r.PrimaryEmail,
			Phone:             pgTextPtr(r.Phone),
			UserStatus:        r.UserStatus,
			EmailVerified:     r.UserStatus == "active" && r.EmailVerifiedAt.Valid,
			EmailVerifiedAt:   pgTimePtr(r.EmailVerifiedAt),
			RegisteredAt:      r.RegisteredAt.Time.UTC(),
			ProfileCompleted:  r.StudentProfileID.Valid,
			InternCode:        pgTextPtr(r.InternCode),
			College:           pgTextPtr(r.College),
			Degree:            pgTextPtr(r.Degree),
			GraduationYear:    gradYear,
			City:              pgTextPtr(r.City),
			EnrollmentID:      pgUUIDPtr(r.EnrollmentID),
			HasApplication:    r.EnrollmentID.Valid,
			ApplicationStatus: pgTextPtr(r.ApplicationStatus),
			OnboardingStage:   pgTextPtr(r.OnboardingStage),
			InteractionStatus: pgTextPtr(r.InteractionStatus),
			SubmittedAt:       pgTimePtr(r.SubmittedAt),
			ProgrammeID:       pgUUIDPtr(r.ProgrammeID),
			ProgrammeCode:     pgTextPtr(r.ProgrammeCode),
			ProgrammeName:     pgTextPtr(r.ProgrammeName),
			CohortID:          pgUUIDPtr(r.CohortID),
			CohortCode:        pgTextPtr(r.CohortCode),
			CohortName:        pgTextPtr(r.CohortName),
			Tracks:            tracks,
			ResumeFileID:      pgUUIDPtr(r.ResumeFileID),
			DocumentStatus:    deriveDocumentStatus(r.ResumeFileID, r.ResumeUploadStatus, r.ResumeScanStatus),
			ResumeScanStatus:  pgTextPtr(r.ResumeScanStatus),
		})
	}

	return map[string]any{
		"students":   items,
		"page":       f.Page,
		"page_size":  f.PageSize,
		"total":      total,
		"sort_by":    f.SortBy,
		"sort_order": f.SortOrder,
	}, nil
}

func buildDocumentMetaDTO(f db.ListStoredFilesByOwnerRow) AdminDocumentMetaDTO {
	return AdminDocumentMetaDTO{
		FileID:           uuid.UUID(f.ID.Bytes),
		Purpose:          f.Purpose,
		OriginalFilename: f.OriginalFilename,
		DeclaredMimeType: f.DeclaredMimeType,
		DetectedMimeType: pgTextPtr(f.DetectedMimeType),
		SizeBytes:        f.SizeBytes,
		SHA256Hex:        pgTextPtr(f.Sha256Hex),
		UploadStatus:     f.UploadStatus,
		ScanStatus:       f.ScanStatus,
		ScanDetail:       pgTextPtr(f.ScanDetail),
		UploadedAt:       pgTimePtr(f.UploadedAt),
		ScannedAt:        pgTimePtr(f.ScannedAt),
		CreatedAt:        f.CreatedAt.Time.UTC(),
	}
}

func computeCompleteness(emailVerified bool, profile *db.GetStudentProfileByUserIDRow, resume *AdminDocumentMetaDTO, apps []ApplicationDTO) RegistrationCompletenessDTO {
	comp := RegistrationCompletenessDTO{
		EmailVerified:       emailVerified,
		MissingRequirements: []string{},
	}
	if !emailVerified {
		comp.MissingRequirements = append(comp.MissingRequirements, "email_verification")
	}
	if profile != nil {
		comp.ProfileCompleted = true
		if _, err := identity.ParseAndValidateAdultDOB(profile.DateOfBirth.Time.Format("2006-01-02"), time.Now().UTC()); err == nil {
			comp.AgeEligible18Plus = true
		} else {
			comp.MissingRequirements = append(comp.MissingRequirements, "age_18_plus")
		}
	} else {
		comp.MissingRequirements = append(comp.MissingRequirements, "candidate_profile")
	}
	if resume != nil && resume.UploadStatus == "uploaded" {
		comp.ResumeUploaded = true
		if resume.ScanStatus == "clean" {
			comp.ResumeScanClean = true
		} else {
			comp.MissingRequirements = append(comp.MissingRequirements, "resume_scan_clean")
		}
	} else {
		comp.MissingRequirements = append(comp.MissingRequirements, "resume_upload")
	}
	for _, a := range apps {
		comp.ApplicationCreated = true
		if a.ApplicationStatus == "submitted" || a.ApplicationStatus == "under_review" {
			comp.ApplicationSubmitted = true
		}
	}
	if !comp.ApplicationCreated {
		comp.MissingRequirements = append(comp.MissingRequirements, "application_draft")
	}
	comp.ReadyForSubmission = comp.EmailVerified && comp.ProfileCompleted && comp.AgeEligible18Plus && comp.ResumeUploaded && comp.ResumeScanClean
	return comp
}

func (s *Service) AdminGetStudentDetail(ctx context.Context, actor identity.AuthenticatedUser, id uuid.UUID, clientIP, userAgent, reqID string) (map[string]any, error) {
	if id == uuid.Nil {
		return nil, ErrValidation
	}
	row, err := s.queries.GetAdminRegisteredStudentDetail(ctx, pgtype.UUID{Bytes: id, Valid: true})
	if err == nil {
		return s.buildAdminDetailFromEnrollment(ctx, actor, row, clientIP, userAgent, reqID)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	// Fallback: allow lookup by candidate user_id so pre-application registered candidates are accessible without fabricating an enrollment.
	return s.AdminGetCandidateDetail(ctx, actor, id, clientIP, userAgent, reqID)
}

func (s *Service) AdminGetCandidateDetail(ctx context.Context, actor identity.AuthenticatedUser, userID uuid.UUID, clientIP, userAgent, reqID string) (map[string]any, error) {
	if userID == uuid.Nil {
		return nil, ErrValidation
	}
	cand, err := s.queries.GetAdminCandidateByUserID(ctx, pgtype.UUID{Bytes: userID, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	var profilePtr *db.GetStudentProfileByUserIDRow
	var profileOut any
	var apps []ApplicationDTO = []ApplicationDTO{}
	if cand.StudentProfileID.Valid {
		if prof, err := s.queries.GetStudentProfileByUserID(ctx, cand.UserID); err == nil {
			profilePtr = &prof
			profileOut = map[string]any{
				"id":              uuid.UUID(prof.ID.Bytes),
				"intern_code":     prof.InternCode,
				"date_of_birth":   prof.DateOfBirth.Time.Format("2006-01-02"),
				"college":         prof.College,
				"degree":          prof.Degree,
				"graduation_year": prof.GraduationYear,
				"city":            prof.City,
				"github_url":      pgTextPtr(prof.GithubUrl),
				"linkedin_url":    pgTextPtr(prof.LinkedinUrl),
				"resume_file_id":  pgUUIDPtr(prof.ResumeFileID),
				"created_at":      prof.CreatedAt.Time.UTC(),
				"updated_at":      prof.UpdatedAt.Time.UTC(),
			}
			enrRows, err := s.queries.ListEnrollmentsByStudent(ctx, prof.ID)
			if err != nil {
				return nil, err
			}
			enrIDs := make([]pgtype.UUID, 0, len(enrRows))
			for _, er := range enrRows {
				enrIDs = append(enrIDs, er.ID)
			}
			tracksByEnr, err := s.listAppTracksBatch(ctx, enrIDs)
			if err != nil {
				return nil, err
			}
			for _, er := range enrRows {
				tracks := tracksByEnr[uuid.UUID(er.ID.Bytes)]
				if tracks == nil {
					tracks = []ApplicationTrackDTO{}
				}
				apps = append(apps, ApplicationDTO{
					ID:                uuid.UUID(er.ID.Bytes),
					CohortID:          uuid.UUID(er.CohortID.Bytes),
					CohortCode:        er.CohortCode,
					CohortName:        er.CohortName,
					ProgrammeID:       uuid.UUID(er.ProgrammeID.Bytes),
					ProgrammeCode:     er.ProgrammeCode,
					ProgrammeName:     er.ProgrammeName,
					ApplicationStatus: er.ApplicationStatus,
					OnboardingStage:   er.OnboardingStage,
					SubmittedAt:       pgTimePtr(er.SubmittedAt),
					Tracks:            tracks,
					CreatedAt:         er.CreatedAt.Time.UTC(),
					UpdatedAt:         er.UpdatedAt.Time.UTC(),
				})
			}
		}
	}

	fileRows, err := s.queries.ListStoredFilesByOwner(ctx, cand.UserID)
	if err != nil {
		return nil, err
	}
	docs := make([]AdminDocumentMetaDTO, 0, len(fileRows))
	var resumeMeta *AdminDocumentMetaDTO
	for _, fr := range fileRows {
		dm := buildDocumentMetaDTO(fr)
		docs = append(docs, dm)
		if cand.ResumeFileID.Valid && uuid.UUID(fr.ID.Bytes) == uuid.UUID(cand.ResumeFileID.Bytes) {
			cp := dm
			resumeMeta = &cp
		}
	}

	emailVerified := cand.UserStatus == "active" && cand.EmailVerifiedAt.Valid
	completeness := computeCompleteness(emailVerified, profilePtr, resumeMeta, apps)

	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "ADMIN_REGISTRATION_VIEWED", "app_user", userID.String(), map[string]any{"lookup": "candidate_user_id"})
	return map[string]any{
		"candidate": map[string]any{
			"user_id":           uuid.UUID(cand.UserID.Bytes),
			"full_name":         cand.FullName,
			"primary_email":     cand.PrimaryEmail,
			"phone":             pgTextPtr(cand.Phone),
			"user_status":       cand.UserStatus,
			"email_verified":    emailVerified,
			"email_verified_at": pgTimePtr(cand.EmailVerifiedAt),
			"registered_at":     cand.RegisteredAt.Time.UTC(),
		},
		"profile":      profileOut,
		"enrollment":   nil,
		"applications": apps,
		"documents":    docs,
		"resume":       resumeMeta,
		"completeness": completeness,
		"review": map[string]any{
			"mode":                     "read_only",
			"review_workflow_approved": false,
			"unresolved_note":          "Administrative registration review outcomes, notes, and correction workflows are pending stakeholder approval.",
		},
		"next_stages_available": map[string]bool{
			"interview_scheduling": true,
			"selection":            true,
			"payment":              false,
			"onboarding":           false,
		},
	}, nil
}

func (s *Service) buildAdminDetailFromEnrollment(ctx context.Context, actor identity.AuthenticatedUser, row db.GetAdminRegisteredStudentDetailRow, clientIP, userAgent, reqID string) (map[string]any, error) {
	tracks, err := s.listAppTracks(ctx, row.EnrollmentID)
	if err != nil {
		return nil, err
	}
	fileRows, err := s.queries.ListStoredFilesByOwner(ctx, row.UserID)
	if err != nil {
		return nil, err
	}
	docs := make([]AdminDocumentMetaDTO, 0, len(fileRows))
	var resumeMeta *AdminDocumentMetaDTO
	for _, fr := range fileRows {
		dm := buildDocumentMetaDTO(fr)
		docs = append(docs, dm)
		if row.ResumeFileID.Valid && uuid.UUID(fr.ID.Bytes) == uuid.UUID(row.ResumeFileID.Bytes) {
			cp := dm
			resumeMeta = &cp
		}
	}

	cand, _ := s.queries.GetAdminCandidateByUserID(ctx, row.UserID)
	emailVerified := row.UserStatus == "active" && cand.EmailVerifiedAt.Valid
	var profPtr *db.GetStudentProfileByUserIDRow
	if p, err := s.queries.GetStudentProfileByUserID(ctx, row.UserID); err == nil {
		profPtr = &p
	}
	appDTO := ApplicationDTO{
		ID:                uuid.UUID(row.EnrollmentID.Bytes),
		CohortID:          uuid.UUID(row.CohortID.Bytes),
		CohortCode:        row.CohortCode,
		CohortName:        row.CohortName,
		ProgrammeID:       uuid.UUID(row.ProgrammeID.Bytes),
		ProgrammeCode:     row.ProgrammeCode,
		ProgrammeName:     row.ProgrammeName,
		ApplicationStatus: row.ApplicationStatus,
		OnboardingStage:   row.OnboardingStage,
		SubmittedAt:       pgTimePtr(row.SubmittedAt),
		Tracks:            tracks,
		CreatedAt:         row.ApplicationCreatedAt.Time.UTC(),
		UpdatedAt:         row.ApplicationUpdatedAt.Time.UTC(),
	}
	completeness := computeCompleteness(emailVerified, profPtr, resumeMeta, []ApplicationDTO{appDTO})

	enrID := uuid.UUID(row.EnrollmentID.Bytes)
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "ADMIN_REGISTRATION_VIEWED", "enrollment", enrID.String(), nil)
	return map[string]any{
		"registration": row,
		"candidate": map[string]any{
			"user_id":           uuid.UUID(row.UserID.Bytes),
			"full_name":         row.FullName,
			"primary_email":     row.PrimaryEmail,
			"phone":             pgTextPtr(row.Phone),
			"user_status":       row.UserStatus,
			"email_verified":    emailVerified,
			"email_verified_at": pgTimePtr(cand.EmailVerifiedAt),
			"registered_at":     row.RegisteredAt.Time.UTC(),
		},
		"profile": map[string]any{
			"id":              uuid.UUID(row.StudentProfileID.Bytes),
			"intern_code":     row.InternCode,
			"date_of_birth":   row.DateOfBirth.Time.Format("2006-01-02"),
			"college":         row.College,
			"degree":          row.Degree,
			"graduation_year": row.GraduationYear,
			"city":            row.City,
			"github_url":      pgTextPtr(row.GithubUrl),
			"linkedin_url":    pgTextPtr(row.LinkedinUrl),
			"resume_file_id":  pgUUIDPtr(row.ResumeFileID),
		},
		"enrollment":   appDTO,
		"tracks":       tracks,
		"documents":    docs,
		"resume":       resumeMeta,
		"completeness": completeness,
		"review": map[string]any{
			"mode":                     "read_only",
			"review_workflow_approved": false,
			"unresolved_note":          "Administrative registration review outcomes, notes, and correction workflows are pending stakeholder approval.",
		},
		"next_stages_available": map[string]bool{
			"interview_scheduling": true,
			"selection":            true,
			"payment":              false,
			"onboarding":           false,
		},
	}, nil
}

func (s *Service) AdminGetRegistrationStats(ctx context.Context, f AdminStatsFilter) (map[string]any, error) {
	if f.RegisteredFrom != nil && f.RegisteredTo != nil && f.RegisteredFrom.After(*f.RegisteredTo) {
		return nil, ErrValidation
	}
	f.Programme = strings.TrimSpace(f.Programme)
	f.Cohort = strings.TrimSpace(f.Cohort)
	regFrom := pgTimestamptzFromPtr(f.RegisteredFrom)
	regTo := pgTimestamptzFromPtr(f.RegisteredTo)

	summary, err := s.queries.GetAdminRegistrationSummaryStats(ctx, db.GetAdminRegistrationSummaryStatsParams{
		RegisteredFrom:  regFrom,
		RegisteredTo:    regTo,
		ProgrammeFilter: f.Programme,
		CohortFilter:    f.Cohort,
	})
	if err != nil {
		return nil, err
	}
	byProgramme, err := s.queries.GetAdminRegistrationCountsByProgramme(ctx, db.GetAdminRegistrationCountsByProgrammeParams{
		RegisteredFrom:  regFrom,
		RegisteredTo:    regTo,
		ProgrammeFilter: f.Programme,
		CohortFilter:    f.Cohort,
	})
	if err != nil {
		return nil, err
	}
	byCohort, err := s.queries.GetAdminRegistrationCountsByCohort(ctx, db.GetAdminRegistrationCountsByCohortParams{
		RegisteredFrom:  regFrom,
		RegisteredTo:    regTo,
		ProgrammeFilter: f.Programme,
		CohortFilter:    f.Cohort,
	})
	if err != nil {
		return nil, err
	}
	byTrack, err := s.queries.GetAdminApplicationCountsByTrack(ctx, db.GetAdminApplicationCountsByTrackParams{
		RegisteredFrom:  regFrom,
		RegisteredTo:    regTo,
		ProgrammeFilter: f.Programme,
		CohortFilter:    f.Cohort,
	})
	if err != nil {
		return nil, err
	}

	return map[string]any{
		"summary": summary,
		"breakdowns": map[string]any{
			"by_programme": byProgramme,
			"by_cohort":    byCohort,
			"by_track":     byTrack,
		},
		"metric_definitions": map[string]string{
			"total_registered_candidates":              "Distinct active/pending non-deleted app_users holding the student role.",
			"verified_identity_candidates":             "Distinct student accounts with status='active' and verified personal email.",
			"candidates_without_profile":               "Distinct student accounts without a student_profiles row.",
			"candidates_without_application":           "Distinct student accounts without any enrollments row.",
			"candidates_with_draft_application":        "Distinct student accounts with at least one draft enrollment.",
			"candidates_with_submitted_application":    "Distinct student accounts with at least one submitted enrollment.",
			"applications_with_incomplete_documents":   "Distinct enrollments missing a resume or with upload_status != 'uploaded'.",
			"applications_with_pending_document_scans": "Distinct enrollments with uploaded resume awaiting malware scan ('pending'/'scanning').",
			"applications_with_quarantined_documents":  "Distinct enrollments whose resume scan_status is 'infected' or 'scan_failed'.",
			"by_track": "Application counts per track; sum across tracks may exceed unique candidates/applications when multi-track selection is enabled.",
		},
		"future_stages": map[string]any{
			"interview_scheduling": map[string]any{"available": true, "sprint": "A3"},
			"selection":            map[string]any{"available": true, "sprint": "A3"},
			"payments":             map[string]any{"available": false, "sprint": "A4"},
			"onboarding":           map[string]any{"available": false, "sprint": "Deferred"},
		},
	}, nil
}

// AdminDeleteCandidate soft-deletes a candidate account, releases booked interview slots and reserved seats,
// revokes sessions/roles, frees their email for potential future registration, and removes auth credentials.
func (s *Service) AdminDeleteCandidate(ctx context.Context, actor identity.AuthenticatedUser, userID uuid.UUID, clientIP, userAgent, reqID string) error {
	if s.pool == nil || userID == uuid.Nil {
		return ErrValidation
	}
	if actor.UserID == userID {
		return ErrForbidden
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	pgUserID := pgtype.UUID{Bytes: userID, Valid: true}
	var authSubject pgtype.UUID
	var primaryEmail string
	err = tx.QueryRow(ctx, `
		SELECT auth_subject, primary_email
		FROM pmrg.app_users
		WHERE id = $1 AND deleted_at IS NULL
		FOR UPDATE
	`, pgUserID).Scan(&authSubject, &primaryEmail)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}

	roleRows, err := tx.Query(ctx, `
		SELECT role
		FROM pmrg.user_roles
		WHERE user_id = $1 AND revoked_at IS NULL
	`, pgUserID)
	if err != nil {
		return err
	}
	hasStudent := false
	hasStaff := false
	for roleRows.Next() {
		var r string
		if scanErr := roleRows.Scan(&r); scanErr != nil {
			roleRows.Close()
			return scanErr
		}
		switch r {
		case "student":
			hasStudent = true
		case "admin", "hr", "mentor":
			hasStaff = true
		}
	}
	if err := roleRows.Err(); err != nil {
		roleRows.Close()
		return err
	}
	roleRows.Close()

	if !hasStudent || hasStaff {
		return ErrForbidden
	}

	enrRows, err := tx.Query(ctx, `
		SELECT e.id
		FROM pmrg.enrollments e
		JOIN pmrg.student_profiles sp ON sp.id = e.student_id
		WHERE sp.user_id = $1
		FOR UPDATE OF e
	`, pgUserID)
	if err != nil {
		return err
	}
	var enrollmentIDs []pgtype.UUID
	for enrRows.Next() {
		var eid pgtype.UUID
		if scanErr := enrRows.Scan(&eid); scanErr != nil {
			enrRows.Close()
			return scanErr
		}
		if eid.Valid {
			enrollmentIDs = append(enrollmentIDs, eid)
		}
	}
	if err := enrRows.Err(); err != nil {
		enrRows.Close()
		return err
	}
	enrRows.Close()

	if len(enrollmentIDs) > 0 {
		// Delete un-evaluated interview bookings for the deleted candidate so their slots become
		// cleanly unbooked (and deletable), while preserving bookings tied to evaluations or decisions.
		slotRows, err := tx.Query(ctx, `
			WITH deleted AS (
				DELETE FROM pmrg.interview_bookings b
				WHERE b.enrollment_id = ANY($1::uuid[])
				  AND NOT EXISTS (SELECT 1 FROM pmrg.interview_evaluations ev WHERE ev.booking_id = b.id)
				  AND NOT EXISTS (SELECT 1 FROM pmrg.selection_decisions sd WHERE sd.booking_id = b.id)
				RETURNING b.slot_id
			),
			cancelled AS (
				UPDATE pmrg.interview_bookings b
				SET status = 'cancelled', cancelled_at = COALESCE(b.cancelled_at, now()), updated_at = now()
				WHERE b.enrollment_id = ANY($1::uuid[])
				  AND b.status IN ('confirmed', 'completed')
				  AND (
				    EXISTS (SELECT 1 FROM pmrg.interview_evaluations ev WHERE ev.booking_id = b.id)
				    OR EXISTS (SELECT 1 FROM pmrg.selection_decisions sd WHERE sd.booking_id = b.id)
				  )
				RETURNING b.slot_id
			)
			SELECT slot_id FROM deleted
			UNION
			SELECT slot_id FROM cancelled
			UNION
			SELECT DISTINCT slot_id
			FROM pmrg.interview_bookings
			WHERE enrollment_id = ANY($1::uuid[]) AND status = 'cancelled'
		`, enrollmentIDs)
		if err != nil {
			return err
		}
		var touchedSlotIDs []pgtype.UUID
		for slotRows.Next() {
			var sid pgtype.UUID
			if scanErr := slotRows.Scan(&sid); scanErr != nil {
				slotRows.Close()
				return scanErr
			}
			if sid.Valid {
				touchedSlotIDs = append(touchedSlotIDs, sid)
			}
		}
		if err := slotRows.Err(); err != nil {
			slotRows.Close()
			return err
		}
		slotRows.Close()

		// Separate query so PostgreSQL's command snapshot sees the deleted/cancelled bookings above.
		if len(touchedSlotIDs) > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE pmrg.interview_slots s
				SET booked_count = (
						SELECT count(*)::int
						FROM pmrg.interview_bookings b
						WHERE b.slot_id = s.id AND b.status IN ('confirmed', 'completed')
					),
					status = CASE WHEN s.status = 'cancelled' THEN s.status ELSE 'open' END,
					updated_at = now()
				WHERE s.id = ANY($1::uuid[])
			`, touchedSlotIDs); err != nil {
				return err
			}
		}

		// Release any reserved/confirmed batch seats held by this candidate.
		resRows, err := tx.Query(ctx, `
			SELECT id, cohort_id, status
			FROM pmrg.cohort_seat_reservations
			WHERE enrollment_id = ANY($1::uuid[]) AND status IN ('reserved', 'confirmed')
			FOR UPDATE
		`, enrollmentIDs)
		if err != nil {
			return err
		}
		type seatRelease struct {
			cohortID  pgtype.UUID
			oldStatus string
		}
		var releases []seatRelease
		for resRows.Next() {
			var resID, cohID pgtype.UUID
			var st string
			if scanErr := resRows.Scan(&resID, &cohID, &st); scanErr != nil {
				resRows.Close()
				return scanErr
			}
			releases = append(releases, seatRelease{cohortID: cohID, oldStatus: st})
		}
		if err := resRows.Err(); err != nil {
			resRows.Close()
			return err
		}
		resRows.Close()

		if len(releases) > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE pmrg.cohort_seat_reservations
				SET status = 'released', payment_eligible = false, released_at = now()
				WHERE enrollment_id = ANY($1::uuid[]) AND status IN ('reserved', 'confirmed')
			`, enrollmentIDs); err != nil {
				return err
			}
			for _, rel := range releases {
				col := "reserved_seats"
				if rel.oldStatus == "confirmed" {
					col = "confirmed_seats"
				}
				if _, err := tx.Exec(ctx, fmt.Sprintf(`
					UPDATE pmrg.cohorts
					SET %s = GREATEST(0, %s - 1), updated_at = now()
					WHERE id = $1
				`, col, col), rel.cohortID); err != nil {
					return err
				}
			}
		}

		if _, err := tx.Exec(ctx, `
			UPDATE pmrg.enrollments
			SET application_status = 'withdrawn',
				onboarding_stage = 'withdrawn',
				interaction_status = CASE
					WHEN interaction_status IN ('pending', 'slot_selected') THEN 'cancelled'
					ELSE interaction_status
				END,
				withdrawn_at = COALESCE(withdrawn_at, now()),
				updated_at = now()
			WHERE id = ANY($1::uuid[])
		`, enrollmentIDs); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE pmrg.stored_files
		SET upload_status = 'deleted', deleted_at = now()
		WHERE owner_user_id = $1 AND deleted_at IS NULL
	`, pgUserID); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `UPDATE pmrg.user_roles SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, pgUserID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE pmrg.user_sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, pgUserID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM pmrg.user_emails WHERE user_id = $1`, pgUserID); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE pmrg.app_users
		SET status = 'deleted',
			deleted_at = now(),
			tokens_valid_after = date_trunc('second', now()) + interval '1 second',
			primary_email = 'deleted+' || id::text || '@deleted.invalid',
			updated_at = now()
		WHERE id = $1
	`, pgUserID); err != nil {
		return err
	}

	if authSubject.Valid {
		if err := s.idSvc.DeleteAuthSubject(ctx, uuid.UUID(authSubject.Bytes).String()); err != nil {
			return err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if authSubject.Valid {
		s.idSvc.RevokeSubjectInMemory(uuid.UUID(authSubject.Bytes).String())
	}

	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "ADMIN_CANDIDATE_DELETED", "app_user", userID.String(), map[string]any{
		"deleted_email":    primaryEmail,
		"enrollments_count": len(enrollmentIDs),
	})
	return nil
}
