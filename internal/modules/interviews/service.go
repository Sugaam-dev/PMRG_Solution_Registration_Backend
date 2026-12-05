package interviews

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

var (
	ErrNotFound                = errors.New("not found")
	ErrForbidden               = errors.New("forbidden")
	ErrValidation              = errors.New("validation error")
	ErrConflict                = errors.New("conflict")
	ErrApplicationNotSubmitted = errors.New("submitted application required")
	ErrCohortMismatch          = errors.New("slot does not belong to candidate cohort")
	ErrSlotUnavailable         = errors.New("interview slot is unavailable or capacity exhausted")
	ErrSlotOccupied            = errors.New("occupied interview slot cannot be modified; use reschedule")
	ErrBookingExists           = errors.New("active interview booking already exists for this application")
	ErrInterviewerConflict     = errors.New("interviewer has an overlapping slot")
	ErrInvalidTransition       = errors.New("invalid interview or selection lifecycle transition")
	ErrEvaluationRequired      = errors.New("completed interview evaluation is required before final selection")
	ErrAlreadyEvaluated        = errors.New("interview has already been evaluated")
	ErrAlreadyDecided          = errors.New("final selection decision already recorded")
	ErrCohortCapacityFull      = errors.New("cohort seat capacity exhausted")
)

type Service struct {
	pool    *pgxpool.Pool
	queries *db.Queries
	idSvc   *identity.Service
	cfg     config.Config
	logger  *slog.Logger
}

func NewService(pool *pgxpool.Pool, idSvc *identity.Service, cfg config.Config, logger *slog.Logger) *Service {
	return &Service{
		pool:    pool,
		queries: db.New(pool),
		idSvc:   idSvc,
		cfg:     cfg,
		logger:  logger,
	}
}

func toPGUUID(id uuid.UUID) pgtype.UUID {
	return pgtype.UUID{Bytes: id, Valid: true}
}

func toOptPGUUID(id *uuid.UUID) pgtype.UUID {
	if id == nil || *id == uuid.Nil {
		return pgtype.UUID{Valid: false}
	}
	return pgtype.UUID{Bytes: *id, Valid: true}
}

func fromPGUUID(id pgtype.UUID) *uuid.UUID {
	if !id.Valid {
		return nil
	}
	u := uuid.UUID(id.Bytes)
	return &u
}

func fromPGText(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	s := t.String
	return &s
}

func fromPGTimestamptz(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}

func isAllowedDuration(d int16) bool {
	switch d {
	case 15, 30, 45, 60, 90:
		return true
	default:
		return false
	}
}

func mapPGConstraintErr(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			switch pgErr.ConstraintName {
			case "uq_interview_bookings_active_enrollment":
				return ErrBookingExists
			case "uq_interview_bookings_active_slot":
				return ErrSlotUnavailable
			default:
				return ErrConflict
			}
		case "23514":
			if pgErr.ConstraintName == "chk_cohorts_seat_bounds" {
				return ErrCohortCapacityFull
			}
			return ErrValidation
		case "23503":
			return ErrNotFound
		}
	}
	return err
}

// --- DTOs & Requests ---

type UpsertInterviewDayRequest struct {
	CohortID      uuid.UUID `json:"cohort_id"`
	InterviewDate string    `json:"interview_date"`
	DayLabel      string    `json:"day_label"`
	IsActive      *bool     `json:"is_active"`
}

type CreateInterviewSlotRequest struct {
	DayID             uuid.UUID  `json:"day_id"`
	InterviewerUserID *uuid.UUID `json:"interviewer_user_id"`
	StartsAt          string     `json:"starts_at"`
	DurationMinutes   *int16     `json:"duration_minutes"`
	MeetingJoinURL    string     `json:"meeting_join_url"`
}

type UpdateInterviewSlotRequest struct {
	InterviewerUserID *uuid.UUID `json:"interviewer_user_id"`
	ClearInterviewer  bool       `json:"clear_interviewer"`
	Status            *string    `json:"status"`
	MeetingJoinURL    *string    `json:"meeting_join_url"`
}

type BookSlotRequest struct {
	SlotID uuid.UUID `json:"slot_id"`
}

type AdminAssignSlotRequest struct {
	EnrollmentID      uuid.UUID  `json:"enrollment_id"`
	SlotID            uuid.UUID  `json:"slot_id"`
	InterviewerUserID *uuid.UUID `json:"interviewer_user_id"`
	MeetingJoinURL    string     `json:"meeting_join_url"`
}

type AdminRescheduleRequest struct {
	NewSlotID uuid.UUID `json:"new_slot_id"`
	Reason    string    `json:"reason"`
}

type UpdateMeetingLinkRequest struct {
	MeetingJoinURL string `json:"meeting_join_url"`
}

type SubmitEvaluationRequest struct {
	Score          int16  `json:"score"`
	Remarks        string `json:"remarks"`
	Recommendation string `json:"recommendation"`
}

type FinalSelectionRequest struct {
	Decision      string `json:"decision"`
	DecisionNotes string `json:"decision_notes"`
}

type PublicSlotDTO struct {
	ID              uuid.UUID `json:"id"`
	DayID           uuid.UUID `json:"day_id"`
	CohortID        uuid.UUID `json:"cohort_id"`
	InterviewDate   string    `json:"interview_date"`
	DayLabel        string    `json:"day_label"`
	StartsAt        time.Time `json:"starts_at"`
	EndsAt          time.Time `json:"ends_at"`
	DurationMinutes int16     `json:"duration_minutes"`
	Capacity        int32     `json:"capacity"`
	BookedCount     int32     `json:"booked_count"`
	AvailableSeats  int32     `json:"available_seats"`
	IsBooked        bool      `json:"is_booked"`
}

type BookingDTO struct {
	ID                       uuid.UUID  `json:"id"`
	EnrollmentID             uuid.UUID  `json:"enrollment_id"`
	SlotID                   uuid.UUID  `json:"slot_id"`
	CohortID                 uuid.UUID  `json:"cohort_id"`
	InterviewerUserID        *uuid.UUID `json:"interviewer_user_id,omitempty"`
	InterviewerName          *string    `json:"interviewer_name,omitempty"`
	Status                   string     `json:"status"`
	AssignmentSource         string     `json:"assignment_source"`
	MeetingProvider          *string    `json:"meeting_provider,omitempty"`
	MeetingJoinURL           *string    `json:"meeting_join_url,omitempty"`
	RescheduledFromBookingID *uuid.UUID `json:"rescheduled_from_booking_id,omitempty"`
	RescheduleReason         *string    `json:"reschedule_reason,omitempty"`
	StartsAt                 time.Time  `json:"starts_at"`
	EndsAt                   time.Time  `json:"ends_at"`
	DurationMinutes          int16      `json:"duration_minutes"`
	InterviewDate            string     `json:"interview_date"`
	DayLabel                 string     `json:"day_label"`
	BookedAt                 time.Time  `json:"booked_at"`
	CompletedAt              *time.Time `json:"completed_at,omitempty"`
}

type EvaluationDTO struct {
	ID              uuid.UUID `json:"id"`
	BookingID       uuid.UUID `json:"booking_id"`
	EnrollmentID    uuid.UUID `json:"enrollment_id"`
	EvaluatorUserID uuid.UUID `json:"evaluator_user_id"`
	EvaluatorName   string    `json:"evaluator_name"`
	Score           int16     `json:"score"`
	Remarks         string    `json:"remarks"`
	Recommendation  string    `json:"recommendation"`
	EvaluatedAt     time.Time `json:"evaluated_at"`
}

type SelectionDecisionDTO struct {
	ID            uuid.UUID `json:"id"`
	EnrollmentID  uuid.UUID `json:"enrollment_id"`
	BookingID     uuid.UUID `json:"booking_id"`
	EvaluationID  uuid.UUID `json:"evaluation_id"`
	Decision      string    `json:"decision"`
	DecisionNotes *string   `json:"decision_notes,omitempty"`
	DecidedByID   uuid.UUID `json:"decided_by_user_id"`
	DecidedByName string    `json:"decided_by_name,omitempty"`
	DecidedAt     time.Time `json:"decided_at"`
}

type SeatReservationDTO struct {
	ID                       uuid.UUID  `json:"id"`
	EnrollmentID             uuid.UUID  `json:"enrollment_id"`
	CohortID                 uuid.UUID  `json:"cohort_id"`
	SelectionDecisionID      uuid.UUID  `json:"selection_decision_id"`
	Status                   string     `json:"status"`
	ReservationDurationHours *int32     `json:"reservation_duration_hours_snapshot,omitempty"`
	PaymentDeadlineAt        *time.Time `json:"payment_deadline_at"`
	PaymentEligible          bool       `json:"payment_eligible"`
	ReservedAt               time.Time  `json:"reserved_at"`
}

// --- Slot & Day Management (Admin) ---

func (s *Service) UpsertInterviewDay(ctx context.Context, actor identity.AuthenticatedUser, req UpsertInterviewDayRequest, clientIP, userAgent, reqID string) (db.PmrgInterviewDay, error) {
	if req.CohortID == uuid.Nil {
		return db.PmrgInterviewDay{}, ErrValidation
	}
	parsedDate, err := time.Parse("2006-01-02", strings.TrimSpace(req.InterviewDate))
	if err != nil {
		return db.PmrgInterviewDay{}, ErrValidation
	}
	label := strings.TrimSpace(req.DayLabel)
	if len(label) < 1 || len(label) > 120 {
		return db.PmrgInterviewDay{}, ErrValidation
	}
	isActive := true
	if req.IsActive != nil {
		isActive = *req.IsActive
	}
	if _, err := s.queries.GetCohortByID(ctx, toPGUUID(req.CohortID)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.PmrgInterviewDay{}, ErrNotFound
		}
		return db.PmrgInterviewDay{}, err
	}
	day, err := s.queries.UpsertInterviewDay(ctx, db.UpsertInterviewDayParams{
		CohortID:      toPGUUID(req.CohortID),
		InterviewDate: pgtype.Date{Time: parsedDate, Valid: true},
		DayLabel:      label,
		IsActive:      isActive,
		CreatedBy:     toPGUUID(actor.UserID),
	})
	if err != nil {
		return db.PmrgInterviewDay{}, mapPGConstraintErr(err)
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "INTERVIEW_DAY_UPSERTED", "interview_day", uuid.UUID(day.ID.Bytes).String(), map[string]any{"cohort_id": req.CohortID.String(), "interview_date": req.InterviewDate})
	return day, nil
}

func (s *Service) ListInterviewDays(ctx context.Context, cohortID uuid.UUID) ([]db.PmrgInterviewDay, error) {
	return s.queries.ListInterviewDaysByCohort(ctx, toPGUUID(cohortID))
}

func (s *Service) verifyInterviewerEligible(ctx context.Context, userID uuid.UUID) error {
	staff, err := s.queries.ListStaffUsersForAssignment(ctx)
	if err != nil {
		return err
	}
	for _, u := range staff {
		if uuid.UUID(u.ID.Bytes) == userID {
			return nil
		}
	}
	return ErrValidation
}

func (s *Service) CreateInterviewSlot(ctx context.Context, actor identity.AuthenticatedUser, req CreateInterviewSlotRequest, clientIP, userAgent, reqID string) (db.PmrgInterviewSlot, error) {
	if req.DayID == uuid.Nil {
		return db.PmrgInterviewSlot{}, ErrValidation
	}
	startsAt, err := time.Parse(time.RFC3339, strings.TrimSpace(req.StartsAt))
	if err != nil {
		return db.PmrgInterviewSlot{}, ErrValidation
	}
	startsAt = startsAt.UTC()
	if !startsAt.After(time.Now().UTC()) {
		return db.PmrgInterviewSlot{}, ErrValidation
	}

	day, err := s.queries.GetInterviewDayByID(ctx, toPGUUID(req.DayID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.PmrgInterviewSlot{}, ErrNotFound
		}
		return db.PmrgInterviewSlot{}, err
	}
	cohort, err := s.queries.GetCohortByID(ctx, day.CohortID)
	if err != nil {
		return db.PmrgInterviewSlot{}, err
	}

	duration := cohort.SlotDurationMinutes
	if req.DurationMinutes != nil {
		duration = *req.DurationMinutes
	}
	if !isAllowedDuration(duration) {
		return db.PmrgInterviewSlot{}, ErrValidation
	}
	endsAt := startsAt.Add(time.Duration(duration) * time.Minute)

	if req.InterviewerUserID != nil && *req.InterviewerUserID != uuid.Nil {
		if err := s.verifyInterviewerEligible(ctx, *req.InterviewerUserID); err != nil {
			return db.PmrgInterviewSlot{}, err
		}
		overlaps, err := s.queries.CountOverlappingInterviewerSlots(ctx, db.CountOverlappingInterviewerSlotsParams{
			InterviewerUserID: toPGUUID(*req.InterviewerUserID),
			ExcludeSlotID:     pgtype.UUID{Valid: false},
			NewEndsAt:         pgtype.Timestamptz{Time: endsAt, Valid: true},
			NewStartsAt:       pgtype.Timestamptz{Time: startsAt, Valid: true},
		})
		if err != nil {
			return db.PmrgInterviewSlot{}, err
		}
		if overlaps > 0 {
			return db.PmrgInterviewSlot{}, ErrInterviewerConflict
		}
	}

	var meetingProvider, meetingURL pgtype.Text
	if strings.TrimSpace(req.MeetingJoinURL) != "" {
		validated, err := ValidateMeetingURL(req.MeetingJoinURL, s.cfg.AllowedMeetingHosts, s.cfg.AllowPrivateMeetingHosts)
		if err != nil {
			return db.PmrgInterviewSlot{}, err
		}
		meetingProvider = pgtype.Text{String: validated.Provider, Valid: true}
		meetingURL = pgtype.Text{String: validated.RawURL, Valid: true}
	}

	slot, err := s.queries.CreateInterviewSlot(ctx, db.CreateInterviewSlotParams{
		DayID:             day.ID,
		InterviewerUserID: toOptPGUUID(req.InterviewerUserID),
		StartsAt:          pgtype.Timestamptz{Time: startsAt, Valid: true},
		EndsAt:            pgtype.Timestamptz{Time: endsAt, Valid: true},
		DurationMinutes:   duration,
		Status:            "open",
		MeetingProvider:   meetingProvider,
		MeetingJoinUrl:    meetingURL,
		CreatedBy:         toPGUUID(actor.UserID),
	})
	if err != nil {
		return db.PmrgInterviewSlot{}, mapPGConstraintErr(err)
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "INTERVIEW_SLOT_CREATED", "interview_slot", uuid.UUID(slot.ID.Bytes).String(), map[string]any{"day_id": req.DayID.String(), "duration_minutes": duration})
	return slot, nil
}

func (s *Service) UpdateInterviewSlot(ctx context.Context, actor identity.AuthenticatedUser, slotID uuid.UUID, req UpdateInterviewSlotRequest, clientIP, userAgent, reqID string) (db.PmrgInterviewSlot, error) {
	slot, err := s.queries.GetInterviewSlotByID(ctx, toPGUUID(slotID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.PmrgInterviewSlot{}, ErrNotFound
		}
		return db.PmrgInterviewSlot{}, err
	}

	status := slot.Status
	if req.Status != nil {
		st := strings.TrimSpace(*req.Status)
		switch st {
		case "open", "blocked", "cancelled":
			if slot.BookedCount > 0 && st != slot.Status {
				return db.PmrgInterviewSlot{}, ErrSlotOccupied
			}
			status = st
		default:
			return db.PmrgInterviewSlot{}, ErrValidation
		}
	}

	interviewerID := slot.InterviewerUserID
	if req.ClearInterviewer {
		interviewerID = pgtype.UUID{Valid: false}
	} else if req.InterviewerUserID != nil && *req.InterviewerUserID != uuid.Nil {
		if err := s.verifyInterviewerEligible(ctx, *req.InterviewerUserID); err != nil {
			return db.PmrgInterviewSlot{}, err
		}
		overlaps, err := s.queries.CountOverlappingInterviewerSlots(ctx, db.CountOverlappingInterviewerSlotsParams{
			InterviewerUserID: toPGUUID(*req.InterviewerUserID),
			ExcludeSlotID:     slot.ID,
			NewEndsAt:         slot.EndsAt,
			NewStartsAt:       slot.StartsAt,
		})
		if err != nil {
			return db.PmrgInterviewSlot{}, err
		}
		if overlaps > 0 {
			return db.PmrgInterviewSlot{}, ErrInterviewerConflict
		}
		interviewerID = toPGUUID(*req.InterviewerUserID)
	}

	meetingProvider := slot.MeetingProvider
	meetingURL := slot.MeetingJoinUrl
	if req.MeetingJoinURL != nil {
		if strings.TrimSpace(*req.MeetingJoinURL) == "" {
			meetingProvider = pgtype.Text{Valid: false}
			meetingURL = pgtype.Text{Valid: false}
		} else {
			validated, err := ValidateMeetingURL(*req.MeetingJoinURL, s.cfg.AllowedMeetingHosts, s.cfg.AllowPrivateMeetingHosts)
			if err != nil {
				return db.PmrgInterviewSlot{}, err
			}
			meetingProvider = pgtype.Text{String: validated.Provider, Valid: true}
			meetingURL = pgtype.Text{String: validated.RawURL, Valid: true}
		}
	}

	updated, err := s.queries.UpdateInterviewSlot(ctx, db.UpdateInterviewSlotParams{
		ID:                slot.ID,
		InterviewerUserID: interviewerID,
		Status:            status,
		MeetingProvider:   meetingProvider,
		MeetingJoinUrl:    meetingURL,
	})
	if err != nil {
		return db.PmrgInterviewSlot{}, mapPGConstraintErr(err)
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "INTERVIEW_SLOT_UPDATED", "interview_slot", slotID.String(), map[string]any{"status": status})
	return updated, nil
}

func (s *Service) ListAdminInterviewSlots(ctx context.Context, cohortID *uuid.UUID) ([]db.ListAdminInterviewSlotsRow, error) {
	return s.queries.ListAdminInterviewSlots(ctx, toOptPGUUID(cohortID))
}

func (s *Service) ListStaffForAssignment(ctx context.Context) ([]db.ListStaffUsersForAssignmentRow, error) {
	return s.queries.ListStaffUsersForAssignment(ctx)
}

func (s *Service) ListAvailableSlotsForCandidate(ctx context.Context, actor identity.AuthenticatedUser) ([]PublicSlotDTO, error) {
	profile, err := s.queries.GetStudentProfileByUserID(ctx, toPGUUID(actor.UserID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrApplicationNotSubmitted
		}
		return nil, err
	}
	apps, err := s.queries.ListEnrollmentsByStudent(ctx, profile.ID)
	if err != nil {
		return nil, err
	}
	var targetCohort pgtype.UUID
	for _, a := range apps {
		if a.ApplicationStatus == "draft" || a.ApplicationStatus == "submitted" || a.ApplicationStatus == "under_review" {
			targetCohort = a.CohortID
			break
		}
	}
	if !targetCohort.Valid {
		return nil, ErrApplicationNotSubmitted
	}
	rows, err := s.pool.Query(ctx, `
		SELECT s.id, s.day_id, d.cohort_id, d.interview_date, d.day_label,
		       s.starts_at, s.ends_at, s.duration_minutes, s.capacity, s.booked_count, s.status
		FROM pmrg.interview_slots s
		JOIN pmrg.interview_days d ON d.id = s.day_id
		WHERE d.cohort_id = $1
		  AND d.is_active = true
		  AND s.status IN ('open', 'booked')
		  AND s.starts_at > now()
		ORDER BY s.starts_at ASC`, uuid.UUID(targetCohort.Bytes))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]PublicSlotDTO, 0)
	for rows.Next() {
		var dto PublicSlotDTO
		var ivDate pgtype.Date
		var status string
		if err := rows.Scan(
			&dto.ID, &dto.DayID, &dto.CohortID, &ivDate, &dto.DayLabel,
			&dto.StartsAt, &dto.EndsAt, &dto.DurationMinutes, &dto.Capacity, &dto.BookedCount, &status,
		); err != nil {
			return nil, err
		}
		dto.InterviewDate = ivDate.Time.Format("2006-01-02")
		avail := dto.Capacity - dto.BookedCount
		if avail < 0 {
			avail = 0
		}
		dto.AvailableSeats = avail
		dto.IsBooked = status != "open" || dto.BookedCount >= dto.Capacity
		out = append(out, dto)
	}
	return out, rows.Err()
}

// --- Shared Transactional Booking (Candidate Self-Book & Admin Assign) ---

func (s *Service) CandidateBookSlot(ctx context.Context, actor identity.AuthenticatedUser, slotID uuid.UUID, clientIP, userAgent, reqID string) (BookingDTO, error) {
	if slotID == uuid.Nil {
		return BookingDTO{}, ErrValidation
	}
	profile, err := s.queries.GetStudentProfileByUserID(ctx, toPGUUID(actor.UserID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return BookingDTO{}, ErrApplicationNotSubmitted
		}
		return BookingDTO{}, err
	}
	apps, err := s.queries.ListEnrollmentsByStudent(ctx, profile.ID)
	if err != nil {
		return BookingDTO{}, err
	}
	var enrollmentID uuid.UUID
	for _, a := range apps {
		if a.ApplicationStatus == "draft" || a.ApplicationStatus == "submitted" || a.ApplicationStatus == "under_review" {
			enrollmentID = uuid.UUID(a.ID.Bytes)
			break
		}
	}
	if enrollmentID == uuid.Nil {
		return BookingDTO{}, ErrApplicationNotSubmitted
	}
	return s.bookSlotShared(ctx, actor, enrollmentID, slotID, nil, "", "candidate_self_booked", clientIP, userAgent, reqID)
}

func (s *Service) AdminAssignSlot(ctx context.Context, actor identity.AuthenticatedUser, req AdminAssignSlotRequest, clientIP, userAgent, reqID string) (BookingDTO, error) {
	if req.EnrollmentID == uuid.Nil || req.SlotID == uuid.Nil {
		return BookingDTO{}, ErrValidation
	}
	if req.InterviewerUserID != nil && *req.InterviewerUserID != uuid.Nil {
		if err := s.verifyInterviewerEligible(ctx, *req.InterviewerUserID); err != nil {
			return BookingDTO{}, err
		}
	}
	return s.bookSlotShared(ctx, actor, req.EnrollmentID, req.SlotID, req.InterviewerUserID, req.MeetingJoinURL, "admin_assigned", clientIP, userAgent, reqID)
}

func (s *Service) bookSlotShared(
	ctx context.Context,
	actor identity.AuthenticatedUser,
	enrollmentID, slotID uuid.UUID,
	overrideInterviewer *uuid.UUID,
	overrideMeetingURL string,
	source string,
	clientIP, userAgent, reqID string,
) (BookingDTO, error) {
	var validatedOverride *ValidatedMeetingURL
	if strings.TrimSpace(overrideMeetingURL) != "" {
		v, err := ValidateMeetingURL(overrideMeetingURL, s.cfg.AllowedMeetingHosts, s.cfg.AllowPrivateMeetingHosts)
		if err != nil {
			return BookingDTO{}, err
		}
		validatedOverride = &v
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return BookingDTO{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.queries.WithTx(tx)

	// Consistent lock ordering: enrollments -> interview_slots
	enrollment, err := q.GetEnrollmentForUpdate(ctx, toPGUUID(enrollmentID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return BookingDTO{}, ErrNotFound
		}
		return BookingDTO{}, err
	}
	if enrollment.ApplicationStatus != "draft" && enrollment.ApplicationStatus != "submitted" && enrollment.ApplicationStatus != "under_review" {
		return BookingDTO{}, ErrApplicationNotSubmitted
	}

	slot, err := q.GetInterviewSlotForUpdate(ctx, toPGUUID(slotID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return BookingDTO{}, ErrNotFound
		}
		return BookingDTO{}, err
	}
	if uuid.UUID(slot.CohortID.Bytes) != uuid.UUID(enrollment.CohortID.Bytes) {
		return BookingDTO{}, ErrCohortMismatch
	}
	if !slot.DayIsActive || slot.Status != "open" || slot.BookedCount >= slot.Capacity || !slot.StartsAt.Time.After(time.Now().UTC()) {
		return BookingDTO{}, ErrSlotUnavailable
	}

	if _, err := q.GetActiveInterviewBookingByEnrollmentID(ctx, enrollment.ID); err == nil {
		return BookingDTO{}, ErrBookingExists
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return BookingDTO{}, err
	}

	if _, err := q.IncrementSlotBookedCount(ctx, slot.ID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return BookingDTO{}, ErrSlotUnavailable
		}
		return BookingDTO{}, mapPGConstraintErr(err)
	}

	interviewerID := slot.InterviewerUserID
	if overrideInterviewer != nil && *overrideInterviewer != uuid.Nil {
		interviewerID = toPGUUID(*overrideInterviewer)
	}

	meetingProv := slot.MeetingProvider
	meetingURL := slot.MeetingJoinUrl
	if validatedOverride != nil {
		meetingProv = pgtype.Text{String: validatedOverride.Provider, Valid: true}
		meetingURL = pgtype.Text{String: validatedOverride.RawURL, Valid: true}
	}

	booking, err := q.CreateInterviewBooking(ctx, db.CreateInterviewBookingParams{
		EnrollmentID:             enrollment.ID,
		SlotID:                   slot.ID,
		InterviewerUserID:        interviewerID,
		AssignmentSource:         source,
		MeetingProvider:          meetingProv,
		MeetingJoinUrl:           meetingURL,
		RescheduledFromBookingID: pgtype.UUID{Valid: false},
		RescheduleReason:         pgtype.Text{Valid: false},
		BookedByUserID:           toPGUUID(actor.UserID),
	})
	if err != nil {
		return BookingDTO{}, mapPGConstraintErr(err)
	}

	if _, err := q.UpdateEnrollmentInteractionBooked(ctx, enrollment.ID); err != nil {
		return BookingDTO{}, err
	}

	candUser, err := s.lookupEnrollmentCandidateUser(ctx, tx, enrollment.ID)
	if err != nil {
		return BookingDTO{}, err
	}
	bookingUUID := uuid.UUID(booking.ID.Bytes)
	dedupeKey := fmt.Sprintf("interview.%s.%s", source, bookingUUID.String())
	eventType := "interview_booked"
	title := "Interview Scheduled"
	if source == "admin_assigned" {
		eventType = "interview_assigned"
		title = "Interview Slot Assigned"
	}
	body := fmt.Sprintf("Your interview is scheduled for %s (%s UTC).", slot.StartsAt.Time.UTC().Format("2006-01-02 15:04"), slot.DayLabel)
	if err := s.dispatchNotification(ctx, q, candUser, eventType, title, body, dedupeKey, "interview_booking", bookingUUID, map[string]any{
		"booking_id":    bookingUUID.String(),
		"enrollment_id": enrollmentID.String(),
		"starts_at":     slot.StartsAt.Time.UTC().Format(time.RFC3339),
	}); err != nil {
		return BookingDTO{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return BookingDTO{}, err
	}

	auditEvent := "INTERVIEW_BOOKED"
	if source == "admin_assigned" {
		auditEvent = "INTERVIEW_ASSIGNED"
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, auditEvent, "interview_booking", bookingUUID.String(), map[string]any{"enrollment_id": enrollmentID.String(), "slot_id": slotID.String(), "source": source})

	return s.getBookingDTOByID(ctx, bookingUUID)
}

// --- Administrative Rescheduling ---

func (s *Service) AdminRescheduleBooking(ctx context.Context, actor identity.AuthenticatedUser, bookingID uuid.UUID, req AdminRescheduleRequest, clientIP, userAgent, reqID string) (BookingDTO, error) {
	if bookingID == uuid.Nil || req.NewSlotID == uuid.Nil {
		return BookingDTO{}, ErrValidation
	}
	reason := strings.TrimSpace(req.Reason)
	if len(reason) < 3 || len(reason) > 500 {
		return BookingDTO{}, ErrValidation
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return BookingDTO{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.queries.WithTx(tx)

	// Read booking first to discover enrollment_id and old_slot_id, then lock in canonical order.
	existing, err := q.GetInterviewBookingByID(ctx, toPGUUID(bookingID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return BookingDTO{}, ErrNotFound
		}
		return BookingDTO{}, err
	}
	oldSlotUUID := uuid.UUID(existing.SlotID.Bytes)
	if oldSlotUUID == req.NewSlotID {
		return BookingDTO{}, ErrValidation
	}

	enrollment, err := q.GetEnrollmentForUpdate(ctx, existing.EnrollmentID)
	if err != nil {
		return BookingDTO{}, err
	}

	// Lock both slots in ascending UUID order to prevent deadlocks.
	firstID, secondID := oldSlotUUID, req.NewSlotID
	if firstID.String() > secondID.String() {
		firstID, secondID = secondID, firstID
	}
	slotA, err := q.GetInterviewSlotForUpdate(ctx, toPGUUID(firstID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return BookingDTO{}, ErrNotFound
		}
		return BookingDTO{}, err
	}
	slotB, err := q.GetInterviewSlotForUpdate(ctx, toPGUUID(secondID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return BookingDTO{}, ErrNotFound
		}
		return BookingDTO{}, err
	}
	var newSlot db.GetInterviewSlotForUpdateRow
	if uuid.UUID(slotA.ID.Bytes) == req.NewSlotID {
		newSlot = slotA
	} else {
		newSlot = slotB
	}

	lockedBooking, err := q.GetInterviewBookingByIDForUpdate(ctx, toPGUUID(bookingID))
	if err != nil {
		return BookingDTO{}, err
	}
	if lockedBooking.Status != "confirmed" {
		return BookingDTO{}, ErrInvalidTransition
	}
	if uuid.UUID(newSlot.CohortID.Bytes) != uuid.UUID(enrollment.CohortID.Bytes) {
		return BookingDTO{}, ErrCohortMismatch
	}
	if !newSlot.DayIsActive || newSlot.Status != "open" || newSlot.BookedCount >= newSlot.Capacity || !newSlot.StartsAt.Time.After(time.Now().UTC()) {
		return BookingDTO{}, ErrSlotUnavailable
	}

	if _, err := q.MarkBookingRescheduled(ctx, db.MarkBookingRescheduledParams{
		ID:               lockedBooking.ID,
		RescheduleReason: pgtype.Text{String: reason, Valid: true},
	}); err != nil {
		return BookingDTO{}, err
	}
	if _, err := q.DecrementSlotBookedCount(ctx, lockedBooking.SlotID); err != nil {
		return BookingDTO{}, err
	}
	if _, err := q.IncrementSlotBookedCount(ctx, newSlot.ID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return BookingDTO{}, ErrSlotUnavailable
		}
		return BookingDTO{}, mapPGConstraintErr(err)
	}

	interviewerID := newSlot.InterviewerUserID
	if !interviewerID.Valid {
		interviewerID = lockedBooking.InterviewerUserID
	}
	meetingProv := newSlot.MeetingProvider
	meetingURL := newSlot.MeetingJoinUrl
	if !meetingURL.Valid {
		meetingProv = lockedBooking.MeetingProvider
		meetingURL = lockedBooking.MeetingJoinUrl
	}

	newBooking, err := q.CreateInterviewBooking(ctx, db.CreateInterviewBookingParams{
		EnrollmentID:             enrollment.ID,
		SlotID:                   newSlot.ID,
		InterviewerUserID:        interviewerID,
		AssignmentSource:         "admin_rescheduled",
		MeetingProvider:          meetingProv,
		MeetingJoinUrl:           meetingURL,
		RescheduledFromBookingID: lockedBooking.ID,
		RescheduleReason:         pgtype.Text{String: reason, Valid: true},
		BookedByUserID:           toPGUUID(actor.UserID),
	})
	if err != nil {
		return BookingDTO{}, mapPGConstraintErr(err)
	}

	candUser, err := s.lookupEnrollmentCandidateUser(ctx, tx, enrollment.ID)
	if err != nil {
		return BookingDTO{}, err
	}
	newBookingUUID := uuid.UUID(newBooking.ID.Bytes)
	dedupeKey := fmt.Sprintf("interview.rescheduled.%s", newBookingUUID.String())
	title := "Interview Rescheduled"
	body := fmt.Sprintf("Your interview has been rescheduled to %s UTC. Reason: %s", newSlot.StartsAt.Time.UTC().Format("2006-01-02 15:04"), reason)
	if err := s.dispatchNotification(ctx, q, candUser, "interview_rescheduled", title, body, dedupeKey, "interview_booking", newBookingUUID, map[string]any{
		"old_booking_id": bookingID.String(),
		"new_booking_id": newBookingUUID.String(),
		"starts_at":      newSlot.StartsAt.Time.UTC().Format(time.RFC3339),
	}); err != nil {
		return BookingDTO{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return BookingDTO{}, err
	}

	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "INTERVIEW_RESCHEDULED", "interview_booking", newBookingUUID.String(), map[string]any{"old_booking_id": bookingID.String(), "new_slot_id": req.NewSlotID.String(), "reason": reason})

	return s.getBookingDTOByID(ctx, newBookingUUID)
}

func (s *Service) UpdateBookingMeetingLink(ctx context.Context, actor identity.AuthenticatedUser, bookingID uuid.UUID, req UpdateMeetingLinkRequest, clientIP, userAgent, reqID string) (BookingDTO, error) {
	validated, err := ValidateMeetingURL(req.MeetingJoinURL, s.cfg.AllowedMeetingHosts, s.cfg.AllowPrivateMeetingHosts)
	if err != nil {
		return BookingDTO{}, err
	}
	updated, err := s.queries.UpdateBookingMeetingLink(ctx, db.UpdateBookingMeetingLinkParams{
		ID:              toPGUUID(bookingID),
		MeetingProvider: pgtype.Text{String: validated.Provider, Valid: true},
		MeetingJoinUrl:  pgtype.Text{String: validated.RawURL, Valid: true},
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			b, gerr := s.queries.GetInterviewBookingByID(ctx, toPGUUID(bookingID))
			if gerr != nil {
				return BookingDTO{}, ErrNotFound
			}
			if b.Status != "confirmed" {
				return BookingDTO{}, ErrInvalidTransition
			}
			return BookingDTO{}, err
		}
		return BookingDTO{}, err
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "INTERVIEW_MEETING_LINK_UPDATED", "interview_booking", bookingID.String(), map[string]any{"provider": validated.Provider})
	return s.getBookingDTOByID(ctx, uuid.UUID(updated.ID.Bytes))
}

// --- Interviewer Completion & Evaluation ---

func hasRole(actor identity.AuthenticatedUser, target string) bool {
	for _, r := range actor.Roles {
		if r == target {
			return true
		}
	}
	return false
}

func canActAsInterviewer(actor identity.AuthenticatedUser, assignedInterviewer pgtype.UUID) bool {
	if !assignedInterviewer.Valid {
		return false
	}
	return uuid.UUID(assignedInterviewer.Bytes) == actor.UserID
}

func (s *Service) ListInterviewerBookings(ctx context.Context, actor identity.AuthenticatedUser, cohortID *uuid.UUID, statusFilter string) ([]db.ListAdminInterviewBookingsRow, error) {
	var interviewerFilter pgtype.UUID
	if !hasRole(actor, "admin") {
		interviewerFilter = toPGUUID(actor.UserID)
	}
	return s.queries.ListAdminInterviewBookings(ctx, db.ListAdminInterviewBookingsParams{
		Column1: toOptPGUUID(cohortID),
		Column2: strings.TrimSpace(statusFilter),
		Column3: interviewerFilter,
	})
}

func (s *Service) CompleteInterview(ctx context.Context, actor identity.AuthenticatedUser, bookingID uuid.UUID, clientIP, userAgent, reqID string) (BookingDTO, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return BookingDTO{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.queries.WithTx(tx)

	booking, err := q.GetInterviewBookingByIDForUpdate(ctx, toPGUUID(bookingID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return BookingDTO{}, ErrNotFound
		}
		return BookingDTO{}, err
	}
	if !canActAsInterviewer(actor, booking.InterviewerUserID) {
		return BookingDTO{}, ErrForbidden
	}
	if booking.Status == "completed" {
		if err := tx.Commit(ctx); err != nil {
			return BookingDTO{}, err
		}
		return s.getBookingDTOByID(ctx, bookingID)
	}
	if booking.Status != "confirmed" {
		return BookingDTO{}, ErrInvalidTransition
	}

	if _, err := q.MarkBookingCompleted(ctx, booking.ID); err != nil {
		return BookingDTO{}, err
	}
	if _, err := q.UpdateEnrollmentInteractionCompleted(ctx, booking.EnrollmentID); err != nil {
		return BookingDTO{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return BookingDTO{}, err
	}

	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "INTERVIEW_COMPLETED", "interview_booking", bookingID.String(), map[string]any{"enrollment_id": uuid.UUID(booking.EnrollmentID.Bytes).String()})
	return s.getBookingDTOByID(ctx, bookingID)
}

func (s *Service) SubmitEvaluation(ctx context.Context, actor identity.AuthenticatedUser, bookingID uuid.UUID, req SubmitEvaluationRequest, clientIP, userAgent, reqID string) (EvaluationDTO, error) {
	if req.Score < 0 || req.Score > 100 {
		return EvaluationDTO{}, ErrValidation
	}
	remarks := strings.TrimSpace(req.Remarks)
	if len(remarks) < 1 || len(remarks) > 2000 {
		return EvaluationDTO{}, ErrValidation
	}
	rec := strings.TrimSpace(req.Recommendation)
	switch rec {
	case "recommend_select", "recommend_reject", "on_hold":
	default:
		return EvaluationDTO{}, ErrValidation
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EvaluationDTO{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.queries.WithTx(tx)

	booking, err := q.GetInterviewBookingByIDForUpdate(ctx, toPGUUID(bookingID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return EvaluationDTO{}, ErrNotFound
		}
		return EvaluationDTO{}, err
	}
	if !canActAsInterviewer(actor, booking.InterviewerUserID) {
		return EvaluationDTO{}, ErrForbidden
	}
	if booking.Status != "completed" {
		return EvaluationDTO{}, ErrInvalidTransition
	}

	if _, err := q.GetInterviewEvaluationByBookingID(ctx, booking.ID); err == nil {
		return EvaluationDTO{}, ErrAlreadyEvaluated
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return EvaluationDTO{}, err
	}

	ev, err := q.CreateInterviewEvaluation(ctx, db.CreateInterviewEvaluationParams{
		BookingID:       booking.ID,
		EnrollmentID:    booking.EnrollmentID,
		EvaluatorUserID: toPGUUID(actor.UserID),
		Score:           req.Score,
		Remarks:         remarks,
		Recommendation:  rec,
	})
	if err != nil {
		return EvaluationDTO{}, mapPGConstraintErr(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return EvaluationDTO{}, err
	}

	evUUID := uuid.UUID(ev.ID.Bytes)
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "INTERVIEW_EVALUATED", "interview_evaluation", evUUID.String(), map[string]any{"booking_id": bookingID.String(), "recommendation": rec, "score": req.Score})
	return EvaluationDTO{
		ID:              evUUID,
		BookingID:       bookingID,
		EnrollmentID:    uuid.UUID(ev.EnrollmentID.Bytes),
		EvaluatorUserID: actor.UserID,
		EvaluatorName:   actor.FullName,
		Score:           ev.Score,
		Remarks:         ev.Remarks,
		Recommendation:  ev.Recommendation,
		EvaluatedAt:     ev.EvaluatedAt.Time,
	}, nil
}

// --- Final Selection & Atomic Seat Reservation (Admin ONLY) ---

type FinalSelectionResult struct {
	Decision         SelectionDecisionDTO `json:"decision"`
	Reservation      *SeatReservationDTO  `json:"reservation,omitempty"`
	PaymentEligible  bool                 `json:"payment_eligible"`
	PaymentAvailable bool                 `json:"payment_available"`
	CohortCapacity   int32                `json:"cohort_max_seats"`
	CohortReserved   int32                `json:"cohort_reserved_seats"`
	CohortConfirmed  int32                `json:"cohort_confirmed_seats"`
}

func (s *Service) MakeFinalSelectionDecision(ctx context.Context, actor identity.AuthenticatedUser, enrollmentID uuid.UUID, req FinalSelectionRequest, clientIP, userAgent, reqID string) (FinalSelectionResult, error) {
	if !hasRole(actor, "admin") {
		return FinalSelectionResult{}, ErrForbidden
	}
	decision := strings.TrimSpace(req.Decision)
	if decision != "selected" && decision != "rejected" {
		return FinalSelectionResult{}, ErrValidation
	}
	notes := strings.TrimSpace(req.DecisionNotes)
	if len(notes) > 1000 {
		return FinalSelectionResult{}, ErrValidation
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return FinalSelectionResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.queries.WithTx(tx)

	// Read enrollment to get cohort_id, then lock in canonical order: cohorts -> enrollments.
	enrPeek, err := q.GetEnrollmentByID(ctx, toPGUUID(enrollmentID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return FinalSelectionResult{}, ErrNotFound
		}
		return FinalSelectionResult{}, err
	}

	cohort, err := q.GetCohortForUpdate(ctx, enrPeek.CohortID)
	if err != nil {
		return FinalSelectionResult{}, err
	}
	enrollment, err := q.GetEnrollmentForUpdate(ctx, enrPeek.ID)
	if err != nil {
		return FinalSelectionResult{}, err
	}

	// Idempotent retry check
	if existingDec, err := q.GetSelectionDecisionByEnrollmentID(ctx, enrollment.ID); err == nil {
		if existingDec.Decision != decision {
			return FinalSelectionResult{}, ErrAlreadyDecided
		}
		var resDTO *SeatReservationDTO
		if existingDec.Decision == "selected" {
			if res, rerr := q.GetCohortSeatReservationByEnrollmentID(ctx, enrollment.ID); rerr == nil {
				resDTO = mapReservationDTO(res)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return FinalSelectionResult{}, err
		}
		return FinalSelectionResult{
			Decision:         mapSelectionDecisionRow(existingDec),
			Reservation:      resDTO,
			PaymentEligible:  existingDec.Decision == "selected",
			PaymentAvailable: false,
			CohortCapacity:   cohort.MaxSeats,
			CohortReserved:   cohort.ReservedSeats,
			CohortConfirmed:  cohort.ConfirmedSeats,
		}, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return FinalSelectionResult{}, err
	}

	if enrollment.ApplicationStatus != "submitted" && enrollment.ApplicationStatus != "under_review" {
		return FinalSelectionResult{}, ErrApplicationNotSubmitted
	}

	booking, err := q.GetActiveInterviewBookingByEnrollmentID(ctx, enrollment.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return FinalSelectionResult{}, ErrInvalidTransition
		}
		return FinalSelectionResult{}, err
	}
	if booking.Status != "completed" {
		return FinalSelectionResult{}, ErrInvalidTransition
	}

	evaluation, err := q.GetInterviewEvaluationByBookingID(ctx, booking.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return FinalSelectionResult{}, ErrEvaluationRequired
		}
		return FinalSelectionResult{}, err
	}

	var resDTO *SeatReservationDTO
	reservedSeats := cohort.ReservedSeats
	if decision == "selected" {
		if cohort.ReservedSeats+cohort.ConfirmedSeats >= cohort.MaxSeats {
			return FinalSelectionResult{}, ErrCohortCapacityFull
		}
		incCohort, err := q.IncrementCohortReservedSeats(ctx, cohort.ID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return FinalSelectionResult{}, ErrCohortCapacityFull
			}
			return FinalSelectionResult{}, mapPGConstraintErr(err)
		}
		reservedSeats = incCohort.ReservedSeats

		if _, err := q.UpdateEnrollmentSelected(ctx, enrollment.ID); err != nil {
			return FinalSelectionResult{}, err
		}
	} else {
		if _, err := q.UpdateEnrollmentRejected(ctx, enrollment.ID); err != nil {
			return FinalSelectionResult{}, err
		}
	}

	decRow, err := q.CreateSelectionDecision(ctx, db.CreateSelectionDecisionParams{
		EnrollmentID:    enrollment.ID,
		BookingID:       booking.ID,
		EvaluationID:    evaluation.ID,
		Decision:        decision,
		DecisionNotes:   pgtype.Text{String: notes, Valid: notes != ""},
		DecidedByUserID: toPGUUID(actor.UserID),
	})
	if err != nil {
		return FinalSelectionResult{}, mapPGConstraintErr(err)
	}

	if decision == "selected" {
		resRow, err := q.CreateCohortSeatReservation(ctx, db.CreateCohortSeatReservationParams{
			EnrollmentID:                     enrollment.ID,
			CohortID:                         cohort.ID,
			SelectionDecisionID:              decRow.ID,
			ReservationDurationHoursSnapshot: cohort.ReservationDurationHours,
		})
		if err != nil {
			return FinalSelectionResult{}, mapPGConstraintErr(err)
		}
		resDTO = mapReservationDTO(resRow)
	}

	candUser, err := s.lookupEnrollmentCandidateUser(ctx, tx, enrollment.ID)
	if err != nil {
		return FinalSelectionResult{}, err
	}
	decUUID := uuid.UUID(decRow.ID.Bytes)
	dedupeKey := fmt.Sprintf("selection.%s.%s", decision, decUUID.String())
	title := "Internship Selection Update"
	body := "Your application was not selected for this cohort."
	if decision == "selected" {
		title = "Congratulations — Seat Reserved for PMRG Internship"
		body = "You have been selected for the PMRG Internship cohort and a seat has been reserved for you. Visit your internship Payments page for payment availability."
	}
	if err := s.dispatchNotification(ctx, q, candUser, "selection_decided", title, body, dedupeKey, "selection_decision", decUUID, map[string]any{
		"enrollment_id": enrollmentID.String(),
		"decision":      decision,
	}); err != nil {
		return FinalSelectionResult{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return FinalSelectionResult{}, err
	}

	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "FINAL_SELECTION_DECIDED", "selection_decision", decUUID.String(), map[string]any{
		"enrollment_id": enrollmentID.String(),
		"decision":      decision,
		"reserved":      decision == "selected",
	})

	return FinalSelectionResult{
		Decision: SelectionDecisionDTO{
			ID:            decUUID,
			EnrollmentID:  enrollmentID,
			BookingID:     uuid.UUID(decRow.BookingID.Bytes),
			EvaluationID:  uuid.UUID(decRow.EvaluationID.Bytes),
			Decision:      decRow.Decision,
			DecisionNotes: fromPGText(decRow.DecisionNotes),
			DecidedByID:   actor.UserID,
			DecidedByName: actor.FullName,
			DecidedAt:     decRow.DecidedAt.Time,
		},
		Reservation:      resDTO,
		PaymentEligible:  decision == "selected",
		PaymentAvailable: false,
		CohortCapacity:   cohort.MaxSeats,
		CohortReserved:   reservedSeats,
		CohortConfirmed:  cohort.ConfirmedSeats,
	}, nil
}

// --- Read APIs (Candidate & Admin) ---

type CandidateInterviewStatusResponse struct {
	EligibleForBooking bool                          `json:"eligible_for_booking"`
	EnrollmentID       *uuid.UUID                    `json:"enrollment_id,omitempty"`
	CohortID           *uuid.UUID                    `json:"cohort_id,omitempty"`
	ApplicationStatus  *string                       `json:"application_status,omitempty"`
	OnboardingStage    *string                       `json:"onboarding_stage,omitempty"`
	ActiveBooking      *BookingDTO                   `json:"active_booking,omitempty"`
	BookingHistory     []BookingDTO                  `json:"booking_history"`
	SelectionDecision  *SelectionDecisionDTO         `json:"selection_decision,omitempty"`
	SeatReservation    *SeatReservationDTO           `json:"seat_reservation,omitempty"`
	PaymentEligibility map[string]any                `json:"payment_eligibility"`
	Notifications      []db.ListUserNotificationsRow `json:"notifications"`
}

func (s *Service) GetCandidateInterviewStatus(ctx context.Context, actor identity.AuthenticatedUser) (CandidateInterviewStatusResponse, error) {
	resp := CandidateInterviewStatusResponse{
		BookingHistory: []BookingDTO{},
		Notifications:  []db.ListUserNotificationsRow{},
		PaymentEligibility: map[string]any{
			"eligible":          false,
			"payment_available": false,
			"reason":            "Payment eligibility requires final selection.",
		},
	}
	if notifs, err := s.queries.ListUserNotifications(ctx, toPGUUID(actor.UserID)); err == nil && notifs != nil {
		resp.Notifications = notifs
	}

	profile, err := s.queries.GetStudentProfileByUserID(ctx, toPGUUID(actor.UserID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return resp, nil
		}
		return resp, err
	}
	apps, err := s.queries.ListEnrollmentsByStudent(ctx, profile.ID)
	if err != nil || len(apps) == 0 {
		return resp, err
	}
	app := apps[0]
	enrID := uuid.UUID(app.ID.Bytes)
	cohID := uuid.UUID(app.CohortID.Bytes)
	resp.EnrollmentID = &enrID
	resp.CohortID = &cohID
	resp.ApplicationStatus = &app.ApplicationStatus
	resp.OnboardingStage = &app.OnboardingStage
	resp.EligibleForBooking = app.ApplicationStatus == "draft" || app.ApplicationStatus == "submitted" || app.ApplicationStatus == "under_review"

	history, err := s.queries.ListInterviewBookingsByEnrollmentID(ctx, app.ID)
	if err != nil {
		return resp, err
	}
	for _, h := range history {
		var meetingURL *string
		if h.Status == "confirmed" {
			meetingURL = fromPGText(h.MeetingJoinUrl)
		}
		dto := BookingDTO{
			ID:                       uuid.UUID(h.ID.Bytes),
			EnrollmentID:             enrID,
			SlotID:                   uuid.UUID(h.SlotID.Bytes),
			CohortID:                 cohID,
			InterviewerUserID:        fromPGUUID(h.InterviewerUserID),
			InterviewerName:          fromPGText(h.InterviewerName),
			Status:                   h.Status,
			AssignmentSource:         h.AssignmentSource,
			MeetingProvider:          fromPGText(h.MeetingProvider),
			MeetingJoinURL:           meetingURL,
			RescheduledFromBookingID: fromPGUUID(h.RescheduledFromBookingID),
			RescheduleReason:         fromPGText(h.RescheduleReason),
			StartsAt:                 h.StartsAt.Time,
			EndsAt:                   h.EndsAt.Time,
			DurationMinutes:          h.DurationMinutes,
			InterviewDate:            h.InterviewDate.Time.Format("2006-01-02"),
			DayLabel:                 h.DayLabel,
			BookedAt:                 h.BookedAt.Time,
			CompletedAt:              fromPGTimestamptz(h.CompletedAt),
		}
		resp.BookingHistory = append(resp.BookingHistory, dto)
		if (h.Status == "confirmed" || h.Status == "completed") && resp.ActiveBooking == nil {
			copyDTO := dto
			resp.ActiveBooking = &copyDTO
		}
	}

	if dec, err := s.queries.GetSelectionDecisionByEnrollmentID(ctx, app.ID); err == nil {
		d := mapSelectionDecisionRow(dec)
		d.DecisionNotes = nil // Keep internal admin notes private unless explicitly approved
		resp.SelectionDecision = &d
		if dec.Decision == "selected" {
			if res, rerr := s.queries.GetCohortSeatReservationByEnrollmentID(ctx, app.ID); rerr == nil {
				resp.SeatReservation = mapReservationDTO(res)
			}
			resp.PaymentEligibility = map[string]any{
				"eligible":          true,
				"payment_available": false,
				"reason":            "Selected and seat reserved. Online payment collection (Sprint A4) is not yet enabled.",
			}
		} else {
			resp.PaymentEligibility = map[string]any{
				"eligible":          false,
				"payment_available": false,
				"reason":            "Not selected for this cohort.",
			}
		}
	}

	return resp, nil
}

func (s *Service) GetAdminEnrollmentInterviewDetail(ctx context.Context, enrollmentID uuid.UUID) (map[string]any, error) {
	enr, err := s.queries.GetEnrollmentByID(ctx, toPGUUID(enrollmentID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	cohort, err := s.queries.GetCohortByID(ctx, enr.CohortID)
	if err != nil {
		return nil, err
	}
	var activeBooking *BookingDTO
	if b, err := s.queries.GetActiveInterviewBookingByEnrollmentID(ctx, enr.ID); err == nil {
		dto, _ := s.getBookingDTOByID(ctx, uuid.UUID(b.ID.Bytes))
		activeBooking = &dto
	}
	history, _ := s.queries.ListInterviewBookingsByEnrollmentID(ctx, enr.ID)
	var evalDTO *EvaluationDTO
	if ev, err := s.queries.GetInterviewEvaluationByEnrollmentID(ctx, enr.ID); err == nil {
		evalDTO = &EvaluationDTO{
			ID:              uuid.UUID(ev.ID.Bytes),
			BookingID:       uuid.UUID(ev.BookingID.Bytes),
			EnrollmentID:    enrollmentID,
			EvaluatorUserID: uuid.UUID(ev.EvaluatorUserID.Bytes),
			EvaluatorName:   ev.EvaluatorName,
			Score:           ev.Score,
			Remarks:         ev.Remarks,
			Recommendation:  ev.Recommendation,
			EvaluatedAt:     ev.EvaluatedAt.Time,
		}
	}
	var decDTO *SelectionDecisionDTO
	if dec, err := s.queries.GetSelectionDecisionByEnrollmentID(ctx, enr.ID); err == nil {
		d := mapSelectionDecisionRow(dec)
		decDTO = &d
	}
	var resDTO *SeatReservationDTO
	if res, err := s.queries.GetCohortSeatReservationByEnrollmentID(ctx, enr.ID); err == nil {
		resDTO = mapReservationDTO(res)
	}

	return map[string]any{
		"enrollment_id":      enrollmentID,
		"application_status": enr.ApplicationStatus,
		"onboarding_stage":   enr.OnboardingStage,
		"interaction_status": enr.InteractionStatus,
		"cohort": map[string]any{
			"id":                         uuid.UUID(cohort.ID.Bytes),
			"code":                       cohort.Code,
			"name":                       cohort.Name,
			"max_seats":                  cohort.MaxSeats,
			"reserved_seats":             cohort.ReservedSeats,
			"confirmed_seats":            cohort.ConfirmedSeats,
			"slot_duration_minutes":      cohort.SlotDurationMinutes,
			"reservation_duration_hours": cohort.ReservationDurationHours.Int32,
			"reservation_duration_set":   cohort.ReservationDurationHours.Valid,
		},
		"active_booking":     activeBooking,
		"booking_history":    history,
		"evaluation":         evalDTO,
		"selection_decision": decDTO,
		"seat_reservation":   resDTO,
		"payment_eligible":   decDTO != nil && decDTO.Decision == "selected",
		"payment_available":  false,
	}, nil
}

func (s *Service) GetAdminSprintA3Stats(ctx context.Context) (map[string]any, error) {
	stats, err := s.queries.GetSprintA3AdminStats(ctx)
	if err != nil {
		return nil, err
	}
	cohorts, err := s.queries.ListCohorts(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"summary": stats,
		"cohorts": cohorts,
	}, nil
}

// --- Helpers ---

func (s *Service) getBookingDTOByID(ctx context.Context, bookingID uuid.UUID) (BookingDTO, error) {
	b, err := s.queries.GetInterviewBookingByID(ctx, toPGUUID(bookingID))
	if err != nil {
		return BookingDTO{}, err
	}
	return BookingDTO{
		ID:                       uuid.UUID(b.ID.Bytes),
		EnrollmentID:             uuid.UUID(b.EnrollmentID.Bytes),
		SlotID:                   uuid.UUID(b.SlotID.Bytes),
		CohortID:                 uuid.UUID(b.CohortID.Bytes),
		InterviewerUserID:        fromPGUUID(b.InterviewerUserID),
		InterviewerName:          fromPGText(b.InterviewerName),
		Status:                   b.Status,
		AssignmentSource:         b.AssignmentSource,
		MeetingProvider:          fromPGText(b.MeetingProvider),
		MeetingJoinURL:           fromPGText(b.MeetingJoinUrl),
		RescheduledFromBookingID: fromPGUUID(b.RescheduledFromBookingID),
		RescheduleReason:         fromPGText(b.RescheduleReason),
		StartsAt:                 b.StartsAt.Time,
		EndsAt:                   b.EndsAt.Time,
		DurationMinutes:          b.DurationMinutes,
		InterviewDate:            b.InterviewDate.Time.Format("2006-01-02"),
		DayLabel:                 b.DayLabel,
		BookedAt:                 b.BookedAt.Time,
		CompletedAt:              fromPGTimestamptz(b.CompletedAt),
	}, nil
}

func (s *Service) lookupEnrollmentCandidateUser(ctx context.Context, tx pgx.Tx, enrollmentID pgtype.UUID) (uuid.UUID, error) {
	var userID pgtype.UUID
	err := tx.QueryRow(ctx, `
		SELECT sp.user_id
		FROM pmrg.enrollments e
		JOIN pmrg.student_profiles sp ON sp.id = e.student_id
		WHERE e.id = $1
	`, enrollmentID).Scan(&userID)
	return uuid.UUID(userID.Bytes), err
}

func mapSelectionDecisionRow(d db.GetSelectionDecisionByEnrollmentIDRow) SelectionDecisionDTO {
	return SelectionDecisionDTO{
		ID:            uuid.UUID(d.ID.Bytes),
		EnrollmentID:  uuid.UUID(d.EnrollmentID.Bytes),
		BookingID:     uuid.UUID(d.BookingID.Bytes),
		EvaluationID:  uuid.UUID(d.EvaluationID.Bytes),
		Decision:      d.Decision,
		DecisionNotes: fromPGText(d.DecisionNotes),
		DecidedByID:   uuid.UUID(d.DecidedByUserID.Bytes),
		DecidedByName: d.DecidedByName,
		DecidedAt:     d.DecidedAt.Time,
	}
}

func mapReservationDTO(r db.PmrgCohortSeatReservation) *SeatReservationDTO {
	var dur *int32
	if r.ReservationDurationHoursSnapshot.Valid {
		v := r.ReservationDurationHoursSnapshot.Int32
		dur = &v
	}
	return &SeatReservationDTO{
		ID:                       uuid.UUID(r.ID.Bytes),
		EnrollmentID:             uuid.UUID(r.EnrollmentID.Bytes),
		CohortID:                 uuid.UUID(r.CohortID.Bytes),
		SelectionDecisionID:      uuid.UUID(r.SelectionDecisionID.Bytes),
		Status:                   r.Status,
		ReservationDurationHours: dur,
		PaymentDeadlineAt:        fromPGTimestamptz(r.PaymentDeadlineAt),
		PaymentEligible:          r.PaymentEligible,
		ReservedAt:               r.ReservedAt.Time,
	}
}
