package admission

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

var (
	ErrNotFound              = errors.New("not found")
	ErrForbidden             = errors.New("forbidden")
	ErrConflict              = errors.New("conflict")
	ErrValidation            = errors.New("validation error")
	ErrProfileRequired       = errors.New("candidate profile must be completed first")
	ErrProgrammeNotOpen      = errors.New("programme or cohort is not open for registration")
	ErrConfigIncomplete      = errors.New("programme track limit configuration is missing or invalid")
	ErrTrackLimitExceeded    = errors.New("selected tracks exceed configured maximum")
	ErrDuplicateTracks       = errors.New("duplicate track selections are not permitted")
	ErrInvalidTrack          = errors.New("selected track is inactive or does not belong to programme")
	ErrApplicationImmutable  = errors.New("submitted application cannot be modified")
	ErrDocumentRequiredClean = errors.New("a scanned-clean resume document is required before submission")
)

type Service struct {
	pool    *pgxpool.Pool
	queries *db.Queries
	idSvc   *identity.Service
}

func NewService(pool *pgxpool.Pool, idSvc *identity.Service) *Service {
	return &Service{
		pool:    pool,
		queries: db.New(pool),
		idSvc:   idSvc,
	}
}

type UpsertProfileRequest struct {
	DateOfBirth    string     `json:"date_of_birth"`
	Phone          string     `json:"phone"`
	College        string     `json:"college"`
	Degree         string     `json:"degree"`
	GraduationYear int16      `json:"graduation_year"`
	City           string     `json:"city"`
	GitHubURL      string     `json:"github_url"`
	LinkedInURL    string     `json:"linkedin_url"`
	ResumeFileID   *uuid.UUID `json:"resume_file_id"`
}

func generateInternCode() string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("PMRG-%d-%s", time.Now().UTC().Year(), strings.ToUpper(hex.EncodeToString(b[:])))
}

func (s *Service) UpsertProfile(ctx context.Context, actor identity.AuthenticatedUser, req UpsertProfileRequest, clientIP, userAgent, reqID string) (db.UpsertStudentProfileRow, error) {
	dob, err := identity.ParseAndValidateAdultDOB(req.DateOfBirth, time.Now().UTC())
	if err != nil {
		return db.UpsertStudentProfileRow{}, err
	}
	college := strings.TrimSpace(req.College)
	degree := strings.TrimSpace(req.Degree)
	city := strings.TrimSpace(req.City)
	phone := strings.TrimSpace(req.Phone)
	if len(college) < 2 || len(degree) < 1 || len(city) < 2 || req.GraduationYear < 2000 || req.GraduationYear > 2100 {
		return db.UpsertStudentProfileRow{}, ErrValidation
	}
	if phone != "" && (len(phone) < 7 || len(phone) > 20) {
		return db.UpsertStudentProfileRow{}, ErrValidation
	}

	var resumePG pgtype.UUID
	if req.ResumeFileID != nil && *req.ResumeFileID != uuid.Nil {
		fileRow, err := s.queries.GetStoredFileByID(ctx, pgtype.UUID{Bytes: *req.ResumeFileID, Valid: true})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return db.UpsertStudentProfileRow{}, ErrNotFound
			}
			return db.UpsertStudentProfileRow{}, err
		}
		if uuid.UUID(fileRow.OwnerUserID.Bytes) != actor.UserID {
			return db.UpsertStudentProfileRow{}, ErrForbidden
		}
		resumePG = fileRow.ID
	}

	uid := pgtype.UUID{Bytes: actor.UserID, Valid: true}
	internCode := generateInternCode()
	if existing, err := s.queries.GetStudentProfileByUserID(ctx, uid); err == nil {
		internCode = existing.InternCode
	}

	row, err := s.queries.UpsertStudentProfile(ctx, db.UpsertStudentProfileParams{
		UserID:         uid,
		InternCode:     internCode,
		DateOfBirth:    pgtype.Date{Time: dob, Valid: true},
		College:        college,
		Degree:         degree,
		GraduationYear: req.GraduationYear,
		City:           city,
		GithubUrl:      pgtype.Text{String: strings.TrimSpace(req.GitHubURL), Valid: strings.TrimSpace(req.GitHubURL) != ""},
		LinkedinUrl:    pgtype.Text{String: strings.TrimSpace(req.LinkedInURL), Valid: strings.TrimSpace(req.LinkedInURL) != ""},
		ResumeFileID:   resumePG,
	})
	if err != nil {
		return db.UpsertStudentProfileRow{}, err
	}
	if phone != "" {
		_, _ = s.pool.Exec(ctx, `UPDATE pmrg.app_users SET phone = $2, date_of_birth = $3, updated_at = now() WHERE id = $1`, actor.UserID, phone, pgtype.Date{Time: dob, Valid: true})
	} else {
		_, _ = s.pool.Exec(ctx, `UPDATE pmrg.app_users SET date_of_birth = $2, updated_at = now() WHERE id = $1`, actor.UserID, pgtype.Date{Time: dob, Valid: true})
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "PROFILE_UPSERTED", "student_profile", uuid.UUID(row.ID.Bytes).String(), nil)
	return row, nil
}

func (s *Service) GetProfile(ctx context.Context, actor identity.AuthenticatedUser) (db.GetStudentProfileByUserIDRow, error) {
	row, err := s.queries.GetStudentProfileByUserID(ctx, pgtype.UUID{Bytes: actor.UserID, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.GetStudentProfileByUserIDRow{}, ErrNotFound
		}
		return db.GetStudentProfileByUserIDRow{}, err
	}
	return row, nil
}

type ApplicationTrackDTO struct {
	ID         uuid.UUID `json:"id"`
	Slug       string    `json:"slug"`
	Title      string    `json:"title"`
	ShortTitle string    `json:"short_title"`
	IsPrimary  bool      `json:"is_primary"`
}

type ApplicationDTO struct {
	ID                uuid.UUID             `json:"id"`
	CohortID          uuid.UUID             `json:"cohort_id"`
	CohortCode        string                `json:"cohort_code"`
	CohortName        string                `json:"cohort_name"`
	ProgrammeID       uuid.UUID             `json:"programme_id"`
	ProgrammeCode     string                `json:"programme_code"`
	ProgrammeName     string                `json:"programme_name"`
	ApplicationStatus string                `json:"application_status"`
	OnboardingStage   string                `json:"onboarding_stage"`
	SubmittedAt       *time.Time            `json:"submitted_at,omitempty"`
	Tracks            []ApplicationTrackDTO `json:"tracks"`
	CreatedAt         time.Time             `json:"created_at"`
	UpdatedAt         time.Time             `json:"updated_at"`
}

type CreateApplicationRequest struct {
	CohortID uuid.UUID   `json:"cohort_id"`
	TrackIDs []uuid.UUID `json:"track_ids"`
}

type UpdateApplicationRequest struct {
	TrackIDs []uuid.UUID `json:"track_ids"`
}

func validateTracksForProgramme(ctx context.Context, q *db.Queries, prog db.PmrgProgramme, trackIDs []uuid.UUID) ([]uuid.UUID, error) {
	if !prog.MaxTracksSelectable.Valid || prog.MaxTracksSelectable.Int32 <= 0 {
		return nil, ErrConfigIncomplete
	}
	if len(trackIDs) == 0 {
		return nil, ErrValidation
	}
	if int32(len(trackIDs)) > prog.MaxTracksSelectable.Int32 {
		return nil, ErrTrackLimitExceeded
	}
	seen := make(map[uuid.UUID]struct{}, len(trackIDs))
	for _, tid := range trackIDs {
		if tid == uuid.Nil {
			return nil, ErrInvalidTrack
		}
		if _, dup := seen[tid]; dup {
			return nil, ErrDuplicateTracks
		}
		seen[tid] = struct{}{}
		tRow, err := q.GetTrackByID(ctx, pgtype.UUID{Bytes: tid, Valid: true})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, ErrInvalidTrack
			}
			return nil, err
		}
		if !tRow.IsActive || uuid.UUID(tRow.ProgrammeID.Bytes) != uuid.UUID(prog.ID.Bytes) {
			return nil, ErrInvalidTrack
		}
	}
	return trackIDs, nil
}

func (s *Service) CreateApplication(ctx context.Context, actor identity.AuthenticatedUser, req CreateApplicationRequest, clientIP, userAgent, reqID string) (ApplicationDTO, error) {
	if req.CohortID == uuid.Nil {
		return ApplicationDTO{}, ErrValidation
	}
	profile, err := s.queries.GetStudentProfileByUserID(ctx, pgtype.UUID{Bytes: actor.UserID, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ApplicationDTO{}, ErrProfileRequired
		}
		return ApplicationDTO{}, err
	}
	if _, err := identity.ParseAndValidateAdultDOB(profile.DateOfBirth.Time.Format("2006-01-02"), time.Now().UTC()); err != nil {
		return ApplicationDTO{}, err
	}

	cohort, err := s.queries.GetCohortByID(ctx, pgtype.UUID{Bytes: req.CohortID, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ApplicationDTO{}, ErrNotFound
		}
		return ApplicationDTO{}, err
	}
	if cohort.Status != "open" || !cohort.RegistrationOpen {
		return ApplicationDTO{}, ErrProgrammeNotOpen
	}
	prog, err := s.queries.GetProgrammeByID(ctx, cohort.ProgrammeID)
	if err != nil {
		return ApplicationDTO{}, err
	}
	if !prog.IsActive {
		return ApplicationDTO{}, ErrProgrammeNotOpen
	}
	validTracks, err := validateTracksForProgramme(ctx, s.queries, prog, req.TrackIDs)
	if err != nil {
		return ApplicationDTO{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ApplicationDTO{}, err
	}
	defer tx.Rollback(ctx)
	qtx := s.queries.WithTx(tx)

	enr, err := qtx.CreateEnrollment(ctx, db.CreateEnrollmentParams{
		StudentID: profile.ID,
		CohortID:  cohort.ID,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ApplicationDTO{}, ErrConflict
		}
		return ApplicationDTO{}, err
	}

	for i, tid := range validTracks {
		if err := qtx.AddEnrollmentTrack(ctx, db.AddEnrollmentTrackParams{
			EnrollmentID: enr.ID,
			TrackID:      pgtype.UUID{Bytes: tid, Valid: true},
			IsPrimary:    i == 0,
		}); err != nil {
			return ApplicationDTO{}, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return ApplicationDTO{}, err
	}

	enrID := uuid.UUID(enr.ID.Bytes)
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "APPLICATION_CREATED", "enrollment", enrID.String(), map[string]any{"cohort_id": req.CohortID.String(), "track_count": len(validTracks)})
	return s.GetApplication(ctx, actor, enrID)
}

func (s *Service) UpdateApplication(ctx context.Context, actor identity.AuthenticatedUser, appID uuid.UUID, req UpdateApplicationRequest, clientIP, userAgent, reqID string) (ApplicationDTO, error) {
	profile, err := s.queries.GetStudentProfileByUserID(ctx, pgtype.UUID{Bytes: actor.UserID, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ApplicationDTO{}, ErrProfileRequired
		}
		return ApplicationDTO{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ApplicationDTO{}, err
	}
	defer tx.Rollback(ctx)
	qtx := s.queries.WithTx(tx)

	enr, err := qtx.GetEnrollmentByIDForUpdate(ctx, pgtype.UUID{Bytes: appID, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ApplicationDTO{}, ErrNotFound
		}
		return ApplicationDTO{}, err
	}
	if uuid.UUID(enr.StudentID.Bytes) != uuid.UUID(profile.ID.Bytes) {
		return ApplicationDTO{}, ErrForbidden
	}
	if enr.ApplicationStatus != "draft" {
		return ApplicationDTO{}, ErrApplicationImmutable
	}

	cohort, err := qtx.GetCohortByID(ctx, enr.CohortID)
	if err != nil {
		return ApplicationDTO{}, err
	}
	prog, err := qtx.GetProgrammeByID(ctx, cohort.ProgrammeID)
	if err != nil {
		return ApplicationDTO{}, err
	}
	validTracks, err := validateTracksForProgramme(ctx, qtx, prog, req.TrackIDs)
	if err != nil {
		return ApplicationDTO{}, err
	}

	if err := qtx.DeleteEnrollmentTracks(ctx, enr.ID); err != nil {
		return ApplicationDTO{}, err
	}
	for i, tid := range validTracks {
		if err := qtx.AddEnrollmentTrack(ctx, db.AddEnrollmentTrackParams{
			EnrollmentID: enr.ID,
			TrackID:      pgtype.UUID{Bytes: tid, Valid: true},
			IsPrimary:    i == 0,
		}); err != nil {
			return ApplicationDTO{}, err
		}
	}
	if _, err := qtx.TouchEnrollmentUpdatedAt(ctx, enr.ID); err != nil {
		return ApplicationDTO{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return ApplicationDTO{}, err
	}

	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "APPLICATION_UPDATED", "enrollment", appID.String(), map[string]any{"track_count": len(validTracks)})
	return s.GetApplication(ctx, actor, appID)
}

func (s *Service) SubmitApplication(ctx context.Context, actor identity.AuthenticatedUser, appID uuid.UUID, clientIP, userAgent, reqID string) (ApplicationDTO, error) {
	profile, err := s.queries.GetStudentProfileByUserID(ctx, pgtype.UUID{Bytes: actor.UserID, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ApplicationDTO{}, ErrProfileRequired
		}
		return ApplicationDTO{}, err
	}
	if _, err := identity.ParseAndValidateAdultDOB(profile.DateOfBirth.Time.Format("2006-01-02"), time.Now().UTC()); err != nil {
		return ApplicationDTO{}, err
	}
	if !profile.ResumeFileID.Valid {
		return ApplicationDTO{}, ErrDocumentRequiredClean
	}
	resumeFile, err := s.queries.GetStoredFileByID(ctx, profile.ResumeFileID)
	if err != nil || uuid.UUID(resumeFile.OwnerUserID.Bytes) != actor.UserID || resumeFile.UploadStatus != "uploaded" || resumeFile.ScanStatus != "clean" {
		return ApplicationDTO{}, ErrDocumentRequiredClean
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ApplicationDTO{}, err
	}
	defer tx.Rollback(ctx)
	qtx := s.queries.WithTx(tx)

	enr, err := qtx.GetEnrollmentByIDForUpdate(ctx, pgtype.UUID{Bytes: appID, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ApplicationDTO{}, ErrNotFound
		}
		return ApplicationDTO{}, err
	}
	if uuid.UUID(enr.StudentID.Bytes) != uuid.UUID(profile.ID.Bytes) {
		return ApplicationDTO{}, ErrForbidden
	}
	if enr.ApplicationStatus != "draft" {
		return ApplicationDTO{}, ErrApplicationImmutable
	}

	cohort, err := qtx.GetCohortByID(ctx, enr.CohortID)
	if err != nil {
		return ApplicationDTO{}, err
	}
	if cohort.Status != "open" || !cohort.RegistrationOpen {
		return ApplicationDTO{}, ErrProgrammeNotOpen
	}
	prog, err := qtx.GetProgrammeByID(ctx, cohort.ProgrammeID)
	if err != nil {
		return ApplicationDTO{}, err
	}
	if !prog.MaxTracksSelectable.Valid || prog.MaxTracksSelectable.Int32 <= 0 {
		return ApplicationDTO{}, ErrConfigIncomplete
	}

	tracks, err := qtx.ListEnrollmentTracks(ctx, enr.ID)
	if err != nil {
		return ApplicationDTO{}, err
	}
	if len(tracks) == 0 {
		return ApplicationDTO{}, ErrValidation
	}
	if int32(len(tracks)) > prog.MaxTracksSelectable.Int32 {
		return ApplicationDTO{}, ErrTrackLimitExceeded
	}

	if _, err := qtx.SubmitEnrollment(ctx, enr.ID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ApplicationDTO{}, ErrApplicationImmutable
		}
		return ApplicationDTO{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return ApplicationDTO{}, err
	}

	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "APPLICATION_SUBMITTED", "enrollment", appID.String(), map[string]any{"cohort_id": uuid.UUID(cohort.ID.Bytes).String()})
	return s.GetApplication(ctx, actor, appID)
}

func (s *Service) ListApplications(ctx context.Context, actor identity.AuthenticatedUser) ([]ApplicationDTO, error) {
	profile, err := s.queries.GetStudentProfileByUserID(ctx, pgtype.UUID{Bytes: actor.UserID, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return []ApplicationDTO{}, nil
		}
		return nil, err
	}
	rows, err := s.queries.ListEnrollmentsByStudent(ctx, profile.ID)
	if err != nil {
		return nil, err
	}
	out := make([]ApplicationDTO, 0, len(rows))
	enrIDs := make([]pgtype.UUID, 0, len(rows))
	for _, r := range rows {
		enrIDs = append(enrIDs, r.ID)
	}
	tracksByEnr, err := s.listAppTracksBatch(ctx, enrIDs)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		tracks := tracksByEnr[uuid.UUID(r.ID.Bytes)]
		if tracks == nil {
			tracks = []ApplicationTrackDTO{}
		}
		var subAt *time.Time
		if r.SubmittedAt.Valid {
			t := r.SubmittedAt.Time.UTC()
			subAt = &t
		}
		out = append(out, ApplicationDTO{
			ID:                uuid.UUID(r.ID.Bytes),
			CohortID:          uuid.UUID(r.CohortID.Bytes),
			CohortCode:        r.CohortCode,
			CohortName:        r.CohortName,
			ProgrammeID:       uuid.UUID(r.ProgrammeID.Bytes),
			ProgrammeCode:     r.ProgrammeCode,
			ProgrammeName:     r.ProgrammeName,
			ApplicationStatus: r.ApplicationStatus,
			OnboardingStage:   r.OnboardingStage,
			SubmittedAt:       subAt,
			Tracks:            tracks,
			CreatedAt:         r.CreatedAt.Time.UTC(),
			UpdatedAt:         r.UpdatedAt.Time.UTC(),
		})
	}
	return out, nil
}

func (s *Service) GetApplication(ctx context.Context, actor identity.AuthenticatedUser, appID uuid.UUID) (ApplicationDTO, error) {
	apps, err := s.ListApplications(ctx, actor)
	if err != nil {
		return ApplicationDTO{}, err
	}
	for _, a := range apps {
		if a.ID == appID {
			return a, nil
		}
	}
	if _, err := s.queries.GetEnrollmentByID(ctx, pgtype.UUID{Bytes: appID, Valid: true}); err == nil {
		return ApplicationDTO{}, ErrForbidden
	}
	return ApplicationDTO{}, ErrNotFound
}

func (s *Service) listAppTracksBatch(ctx context.Context, enrIDs []pgtype.UUID) (map[uuid.UUID][]ApplicationTrackDTO, error) {
	tracksByEnr := make(map[uuid.UUID][]ApplicationTrackDTO, len(enrIDs))
	if len(enrIDs) == 0 {
		return tracksByEnr, nil
	}
	rows, err := s.queries.ListEnrollmentTracksByEnrollmentIDs(ctx, enrIDs)
	if err != nil {
		return nil, err
	}
	for _, t := range rows {
		eid := uuid.UUID(t.EnrollmentID.Bytes)
		tracksByEnr[eid] = append(tracksByEnr[eid], ApplicationTrackDTO{
			ID:         uuid.UUID(t.ID.Bytes),
			Slug:       t.Slug,
			Title:      t.Title,
			ShortTitle: t.ShortTitle,
			IsPrimary:  t.IsPrimary,
		})
	}
	return tracksByEnr, nil
}

func (s *Service) listAppTracks(ctx context.Context, enrID pgtype.UUID) ([]ApplicationTrackDTO, error) {
	rows, err := s.queries.ListEnrollmentTracks(ctx, enrID)
	if err != nil {
		return nil, err
	}
	out := make([]ApplicationTrackDTO, 0, len(rows))
	for _, t := range rows {
		out = append(out, ApplicationTrackDTO{
			ID:         uuid.UUID(t.ID.Bytes),
			Slug:       t.Slug,
			Title:      t.Title,
			ShortTitle: t.ShortTitle,
			IsPrimary:  t.IsPrimary,
		})
	}
	return out, nil
}

type RegistrationSummaryResponse struct {
	Candidate    map[string]any   `json:"candidate"`
	Profile      any              `json:"profile"`
	Applications []ApplicationDTO `json:"applications"`
	Documents    any              `json:"documents"`
	NextStages   map[string]bool  `json:"next_stages_available"`
}

func (s *Service) GetCandidateRegistration(ctx context.Context, actor identity.AuthenticatedUser) (RegistrationSummaryResponse, error) {
	var profileAny any
	profile, err := s.queries.GetStudentProfileByUserID(ctx, pgtype.UUID{Bytes: actor.UserID, Valid: true})
	if err == nil {
		profileAny = profile
	}
	apps, err := s.ListApplications(ctx, actor)
	if err != nil {
		return RegistrationSummaryResponse{}, err
	}
	docs, err := s.queries.ListStoredFilesByOwner(ctx, pgtype.UUID{Bytes: actor.UserID, Valid: true})
	if err != nil {
		return RegistrationSummaryResponse{}, err
	}

	var registeredPhone, registeredDOB string
	var phoneVal pgtype.Text
	var dobVal pgtype.Date
	if err := s.pool.QueryRow(ctx, `SELECT phone, date_of_birth FROM pmrg.app_users WHERE id = $1`, actor.UserID).Scan(&phoneVal, &dobVal); err == nil {
		if phoneVal.Valid {
			registeredPhone = phoneVal.String
		}
		if dobVal.Valid {
			registeredDOB = dobVal.Time.Format("2006-01-02")
		}
	}

	return RegistrationSummaryResponse{
		Candidate: map[string]any{
			"user_id":       actor.UserID,
			"email":         actor.PrimaryEmail,
			"name":          actor.FullName,
			"phone":         registeredPhone,
			"date_of_birth": registeredDOB,
			"status":        actor.Status,
			"roles":         actor.Roles,
		},
		Profile:      profileAny,
		Applications: apps,
		Documents:    docs,
		NextStages: map[string]bool{
			"interview_scheduling": true,
			"selection":            true,
			"payment":              false,
			"onboarding":           false,
		},
	}, nil
}
