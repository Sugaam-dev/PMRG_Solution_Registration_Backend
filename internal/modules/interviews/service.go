package interviews

import (
	"context"
	"crypto/sha256"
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

var istZone = func() *time.Location {
	if loc, err := time.LoadLocation("Asia/Kolkata"); err == nil {
		return loc
	}
	return time.FixedZone("IST", 5*3600+30*60)
}()

func formatInterviewWindowIST(startsAt, endsAt time.Time, durationMinutes int16, meetingURL string) string {
	sIST := startsAt.In(istZone)
	eIST := endsAt.In(istZone)
	lines := []string{
		fmt.Sprintf("Date: %s", sIST.Format("Mon, 02 Jan 2006")),
		fmt.Sprintf("Time: %s – %s IST", sIST.Format("03:04 PM"), eIST.Format("03:04 PM")),
		fmt.Sprintf("Duration: %d minutes", durationMinutes),
	}
	if strings.TrimSpace(meetingURL) != "" {
		lines = append(lines, fmt.Sprintf("Meeting Link: %s", strings.TrimSpace(meetingURL)))
	}
	return strings.Join(lines, "\n")
}

var (
	ErrNotFound                = errors.New("not found")
	ErrForbidden               = errors.New("forbidden")
	ErrValidation              = errors.New("validation error")
	ErrConflict                = errors.New("conflict")
	ErrApplicationNotSubmitted = errors.New("submitted application required")
	ErrCohortMismatch          = errors.New("slot does not belong to candidate cohort")
	ErrSlotUnavailable         = errors.New("interview slot is unavailable or capacity exhausted")
	ErrSlotOccupied            = errors.New("occupied interview slot cannot be modified; use reschedule")
	ErrSlotHasHistory          = errors.New("interview slot is referenced by active or payment-backed records")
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

func mergeSlotMeetingURL(primaryProv, primaryURL, fallbackProv, fallbackURL pgtype.Text) (pgtype.Text, pgtype.Text) {
	if primaryURL.Valid && strings.TrimSpace(primaryURL.String) != "" {
		clean := strings.TrimSpace(primaryURL.String)
		return primaryProv, pgtype.Text{String: clean, Valid: true}
	}
	if fallbackURL.Valid && strings.TrimSpace(fallbackURL.String) != "" {
		clean := strings.TrimSpace(fallbackURL.String)
		return fallbackProv, pgtype.Text{String: clean, Valid: true}
	}
	return primaryProv, pgtype.Text{Valid: false}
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

type TimeWindowInput struct {
	StartTime string `json:"start_time"`
	EndTime   string `json:"end_time"`
}

type BulkCreateSlotsRequest struct {
	CohortID          uuid.UUID         `json:"cohort_id"`
	StartDate         string            `json:"start_date"`
	EndDate           string            `json:"end_date"`
	WeekdaysOnly      bool              `json:"weekdays_only"`
	TimezoneOffsetMin int               `json:"timezone_offset_min"`
	DurationMinutes   int16             `json:"duration_minutes"`
	Windows           []TimeWindowInput `json:"windows"`
	InterviewerUserID *uuid.UUID        `json:"interviewer_user_id,omitempty"`
	MeetingJoinURL    string            `json:"meeting_join_url,omitempty"`
}

type BulkCreateSlotsResult struct {
	DaysCreated  int `json:"days_created"`
	SlotsCreated int `json:"slots_created"`
	SlotsUpdated int `json:"slots_updated"`
	SlotsSkipped int `json:"slots_skipped"`
}

func (s *Service) BulkCreateInterviewSlots(ctx context.Context, actor identity.AuthenticatedUser, req BulkCreateSlotsRequest, clientIP, userAgent, reqID string) (BulkCreateSlotsResult, error) {
	if req.CohortID == uuid.Nil || len(req.Windows) == 0 || len(req.Windows) > 10 {
		return BulkCreateSlotsResult{}, ErrValidation
	}
	if !isAllowedDuration(req.DurationMinutes) {
		return BulkCreateSlotsResult{}, ErrValidation
	}
	startDate, err := time.Parse("2006-01-02", strings.TrimSpace(req.StartDate))
	if err != nil {
		return BulkCreateSlotsResult{}, ErrValidation
	}
	endDateStr := strings.TrimSpace(req.EndDate)
	if endDateStr == "" {
		endDateStr = strings.TrimSpace(req.StartDate)
	}
	endDate, err := time.Parse("2006-01-02", endDateStr)
	if err != nil || endDate.Before(startDate) || endDate.Sub(startDate) > 180*24*time.Hour {
		return BulkCreateSlotsResult{}, ErrValidation
	}

	if _, err := s.queries.GetCohortByID(ctx, toPGUUID(req.CohortID)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return BulkCreateSlotsResult{}, ErrNotFound
		}
		return BulkCreateSlotsResult{}, err
	}

	if req.InterviewerUserID != nil && *req.InterviewerUserID != uuid.Nil {
		if err := s.verifyInterviewerEligible(ctx, *req.InterviewerUserID); err != nil {
			return BulkCreateSlotsResult{}, err
		}
	}

	var meetingProvider, meetingURL pgtype.Text
	if strings.TrimSpace(req.MeetingJoinURL) != "" {
		validated, err := ValidateMeetingURL(req.MeetingJoinURL, s.cfg.AllowedMeetingHosts, s.cfg.AllowPrivateMeetingHosts)
		if err != nil {
			return BulkCreateSlotsResult{}, err
		}
		meetingProvider = pgtype.Text{String: validated.Provider, Valid: true}
		meetingURL = pgtype.Text{String: validated.RawURL, Valid: true}
	}

	// Validate each time window upfront
	type parsedWindow struct{ start, end string }
	windows := make([]parsedWindow, 0, len(req.Windows))
	for _, w := range req.Windows {
		st := strings.TrimSpace(w.StartTime)
		et := strings.TrimSpace(w.EndTime)
		t1, err1 := time.Parse("15:04", st)
		t2, err2 := time.Parse("15:04", et)
		if err1 != nil || err2 != nil || !t2.After(t1) {
			return BulkCreateSlotsResult{}, ErrValidation
		}
		windows = append(windows, parsedWindow{start: st, end: et})
	}

	loc := time.FixedZone("admin_local", -req.TimezoneOffsetMin*60)
	nowUTC := time.Now().UTC()
	step := time.Duration(req.DurationMinutes) * time.Minute

	var res BulkCreateSlotsResult
	for d := startDate; !d.After(endDate); d = d.AddDate(0, 0, 1) {
		if req.WeekdaysOnly && (d.Weekday() == time.Saturday || d.Weekday() == time.Sunday) {
			continue
		}
		dateStr := d.Format("2006-01-02")
		dayLabel := d.Format("Mon, 02 Jan")

		day, err := s.queries.UpsertInterviewDay(ctx, db.UpsertInterviewDayParams{
			CohortID:      toPGUUID(req.CohortID),
			InterviewDate: pgtype.Date{Time: d, Valid: true},
			DayLabel:      dayLabel,
			IsActive:      true,
			CreatedBy:     toPGUUID(actor.UserID),
		})
		if err != nil {
			return res, mapPGConstraintErr(err)
		}
		res.DaysCreated++

		for _, w := range windows {
			wStart, _ := time.ParseInLocation("2006-01-02 15:04", dateStr+" "+w.start, loc)
			wEnd, _ := time.ParseInLocation("2006-01-02 15:04", dateStr+" "+w.end, loc)
			for cur := wStart.UTC(); !cur.Add(step).After(wEnd.UTC()); cur = cur.Add(step) {
				slotEnd := cur.Add(step)
				if !cur.After(nowUTC) {
					res.SlotsSkipped++
					continue
				}
				if s.pool != nil {
					var existingSlotID uuid.UUID
					var existingBooked int32
					var existingURL pgtype.Text
					err := s.pool.QueryRow(ctx, `
						SELECT id, booked_count, meeting_join_url FROM pmrg.interview_slots
						WHERE day_id = $1 AND starts_at < $3 AND ends_at > $2
						LIMIT 1
					`, day.ID, cur, slotEnd).Scan(&existingSlotID, &existingBooked, &existingURL)
					if err == nil {
						if meetingURL.Valid && existingBooked == 0 && strings.TrimSpace(existingURL.String) != meetingURL.String {
							if _, uerr := s.pool.Exec(ctx, `
								UPDATE pmrg.interview_slots
								SET meeting_provider = $2, meeting_join_url = $3, updated_at = now()
								WHERE id = $1
							`, existingSlotID, meetingProvider, meetingURL); uerr == nil {
								res.SlotsUpdated++
								continue
							}
						}
						res.SlotsSkipped++
						continue
					}
				}
				if req.InterviewerUserID != nil && *req.InterviewerUserID != uuid.Nil {
					overlaps, err := s.queries.CountOverlappingInterviewerSlots(ctx, db.CountOverlappingInterviewerSlotsParams{
						InterviewerUserID: toPGUUID(*req.InterviewerUserID),
						ExcludeSlotID:     pgtype.UUID{Valid: false},
						NewEndsAt:         pgtype.Timestamptz{Time: slotEnd, Valid: true},
						NewStartsAt:       pgtype.Timestamptz{Time: cur, Valid: true},
					})
					if err != nil {
						return res, err
					}
					if overlaps > 0 {
						res.SlotsSkipped++
						continue
					}
				}

				if _, err := s.queries.CreateInterviewSlot(ctx, db.CreateInterviewSlotParams{
					DayID:             day.ID,
					InterviewerUserID: toOptPGUUID(req.InterviewerUserID),
					StartsAt:          pgtype.Timestamptz{Time: cur, Valid: true},
					EndsAt:            pgtype.Timestamptz{Time: slotEnd, Valid: true},
					DurationMinutes:   req.DurationMinutes,
					Status:            "open",
					MeetingProvider:   meetingProvider,
					MeetingJoinUrl:    meetingURL,
					CreatedBy:         toPGUUID(actor.UserID),
				}); err != nil {
					res.SlotsSkipped++
					continue
				}
				res.SlotsCreated++
			}
		}
	}

	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "INTERVIEW_SLOTS_BULK_CREATED", "interview_slot", req.CohortID.String(), map[string]any{
		"start_date":    req.StartDate,
		"end_date":      req.EndDate,
		"days_created":  res.DaysCreated,
		"slots_created": res.SlotsCreated,
		"slots_skipped": res.SlotsSkipped,
	})
	return res, nil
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
	if req.MeetingJoinURL != nil && s.pool != nil {
		if _, uerr := s.pool.Exec(ctx, `
			UPDATE pmrg.interview_bookings
			SET meeting_provider = $2,
			    meeting_join_url = $3,
			    updated_at = now()
			WHERE slot_id = $1 AND status = 'confirmed'
		`, slot.ID, meetingProvider, meetingURL); uerr == nil && meetingURL.Valid && strings.TrimSpace(meetingURL.String) != "" {
			var bookingID, enrollmentID pgtype.UUID
			if berr := s.pool.QueryRow(ctx, `
				SELECT id, enrollment_id
				FROM pmrg.interview_bookings
				WHERE slot_id = $1 AND status = 'confirmed'
				LIMIT 1
			`, slot.ID).Scan(&bookingID, &enrollmentID); berr == nil {
				var candUID pgtype.UUID
				if cerr := s.pool.QueryRow(ctx, `
					SELECT sp.user_id
					FROM pmrg.enrollments e
					JOIN pmrg.student_profiles sp ON sp.id = e.student_id
					WHERE e.id = $1
				`, enrollmentID).Scan(&candUID); cerr == nil {
					bUUID := uuid.UUID(bookingID.Bytes)
					sum := sha256.Sum256([]byte(strings.TrimSpace(meetingURL.String)))
					dedupeKey := fmt.Sprintf("interview.slotlink.%s.%x", bUUID.String(), sum[:6])
					body := fmt.Sprintf("Your interview meeting link has been added.\n%s", formatInterviewWindowIST(updated.StartsAt.Time, updated.EndsAt.Time, updated.DurationMinutes, strings.TrimSpace(meetingURL.String)))
					_ = s.dispatchNotification(ctx, s.queries, uuid.UUID(candUID.Bytes), "interview_meeting_link", "Interview Meeting Link Updated", body, dedupeKey, "interview_booking", bUUID, map[string]any{
						"booking_id":       bUUID.String(),
						"meeting_join_url": strings.TrimSpace(meetingURL.String),
						"starts_at":        updated.StartsAt.Time.UTC().Format(time.RFC3339),
					})
				}
			}
		}
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "INTERVIEW_SLOT_UPDATED", "interview_slot", slotID.String(), map[string]any{"status": status})
	return updated, nil
}

func (s *Service) DeleteUnbookedInterviewSlot(ctx context.Context, actor identity.AuthenticatedUser, slotID uuid.UUID, clientIP, userAgent, reqID string) error {
	if s.pool == nil {
		return ErrValidation
	}
	s.reconcileOrphanedSlotState(ctx)
	slot, err := s.queries.GetInterviewSlotByID(ctx, toPGUUID(slotID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if slot.BookedCount > 0 {
		return ErrSlotOccupied
	}
	var blockingCount int
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*)
		FROM pmrg.interview_bookings b
		JOIN pmrg.enrollments e ON e.id = b.enrollment_id
		JOIN pmrg.student_profiles sp ON sp.id = e.student_id
		JOIN pmrg.app_users u ON u.id = sp.user_id
		WHERE b.slot_id = $1
		  AND (
		    b.status NOT IN ('cancelled', 'rescheduled', 'no_show')
		    OR u.deleted_at IS NULL
		    OR EXISTS (SELECT 1 FROM pmrg.payment_obligations po WHERE po.enrollment_id = b.enrollment_id)
		  )
	`, slot.ID).Scan(&blockingCount); err != nil {
		return err
	}
	if blockingCount > 0 {
		return ErrSlotHasHistory
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := s.purgeDeletedUserBookingsForSlots(ctx, tx, []pgtype.UUID{slot.ID}); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM pmrg.interview_slots WHERE id = $1`, slot.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM pmrg.interview_days d
		WHERE d.id = $1 AND NOT EXISTS (SELECT 1 FROM pmrg.interview_slots s WHERE s.day_id = d.id)
	`, slot.DayID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "INTERVIEW_SLOT_DELETED", "interview_slot", slotID.String(), map[string]any{"day_id": uuid.UUID(slot.DayID.Bytes).String()})
	return nil
}

// DeleteUnbookedInterviewDay removes all unbooked slots on the given interview day
// (and deletes the day itself when no booked slots remain).
func (s *Service) DeleteUnbookedInterviewDay(ctx context.Context, actor identity.AuthenticatedUser, dayID uuid.UUID, clientIP, userAgent, reqID string) (int64, bool, error) {
	if s.pool == nil || dayID == uuid.Nil {
		return 0, false, ErrValidation
	}
	if _, err := s.queries.GetInterviewDayByID(ctx, toPGUUID(dayID)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false, ErrNotFound
		}
		return 0, false, err
	}

	res, err := s.cleanupUnbookedSlots(ctx, &actor, nil, &dayID, false, clientIP, userAgent, reqID)
	if err != nil {
		return 0, false, err
	}
	return res.DeletedSlots, res.DeletedDays > 0, nil
}

type CleanupPastSlotsResult struct {
	DeletedSlots int64 `json:"deleted_slots"`
	DeletedDays  int64 `json:"deleted_days"`
}

// CleanupPastUnbookedSlots removes expired unbooked interview slots (and empty past interview days)
// while preserving any past slots that have interview_bookings referencing them.
func (s *Service) CleanupPastUnbookedSlots(ctx context.Context, actor *identity.AuthenticatedUser, cohortID *uuid.UUID, clientIP, userAgent, reqID string) (CleanupPastSlotsResult, error) {
	return s.cleanupUnbookedSlots(ctx, actor, cohortID, nil, true, clientIP, userAgent, reqID)
}

// DeleteAllUnbookedSlots removes all unbooked interview slots (past and upcoming) matching
// the optional cohort/day filters and removes any empty interview days left behind,
// while preserving booked slots and any slot referenced by interview_bookings.
func (s *Service) DeleteAllUnbookedSlots(ctx context.Context, actor identity.AuthenticatedUser, cohortID, dayID *uuid.UUID, clientIP, userAgent, reqID string) (CleanupPastSlotsResult, error) {
	if s.pool == nil {
		return CleanupPastSlotsResult{}, ErrValidation
	}
	return s.cleanupUnbookedSlots(ctx, &actor, cohortID, dayID, false, clientIP, userAgent, reqID)
}

// purgeDeletedUserBookingsForSlots removes non-active bookings (and any unpaid evaluation,
// selection decision, and released seat reservation rows referencing them) belonging to
// soft-deleted candidates on the given unbooked slots, so those slots can be deleted cleanly.
func (s *Service) purgeDeletedUserBookingsForSlots(ctx context.Context, tx pgx.Tx, slotIDs []pgtype.UUID) error {
	if len(slotIDs) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
		SELECT b.id
		FROM pmrg.interview_bookings b
		JOIN pmrg.interview_slots s ON s.id = b.slot_id
		JOIN pmrg.enrollments e ON e.id = b.enrollment_id
		JOIN pmrg.student_profiles sp ON sp.id = e.student_id
		JOIN pmrg.app_users u ON u.id = sp.user_id
		WHERE b.slot_id = ANY($1::uuid[])
		  AND s.booked_count = 0
		  AND b.status IN ('cancelled', 'rescheduled', 'no_show')
		  AND u.deleted_at IS NOT NULL
		  AND NOT EXISTS (SELECT 1 FROM pmrg.payment_obligations po WHERE po.enrollment_id = b.enrollment_id)
	`, slotIDs)
	if err != nil {
		return err
	}
	var bookingIDs []pgtype.UUID
	for rows.Next() {
		var bid pgtype.UUID
		if scanErr := rows.Scan(&bid); scanErr != nil {
			rows.Close()
			return scanErr
		}
		if bid.Valid {
			bookingIDs = append(bookingIDs, bid)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(bookingIDs) == 0 {
		return nil
	}

	if _, err := tx.Exec(ctx, `
		DELETE FROM pmrg.cohort_seat_reservations csr
		USING pmrg.selection_decisions sd
		WHERE csr.selection_decision_id = sd.id
		  AND (
		    sd.booking_id = ANY($1::uuid[])
		    OR sd.evaluation_id IN (SELECT id FROM pmrg.interview_evaluations WHERE booking_id = ANY($1::uuid[]))
		  )
	`, bookingIDs); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM pmrg.selection_decisions sd
		WHERE sd.booking_id = ANY($1::uuid[])
		   OR sd.evaluation_id IN (SELECT id FROM pmrg.interview_evaluations WHERE booking_id = ANY($1::uuid[]))
	`, bookingIDs); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM pmrg.interview_evaluations ev
		WHERE ev.booking_id = ANY($1::uuid[])
	`, bookingIDs); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM pmrg.interview_bookings b
		WHERE b.id = ANY($1::uuid[])
	`, bookingIDs); err != nil {
		return err
	}
	return nil
}

func (s *Service) cleanupUnbookedSlots(ctx context.Context, actor *identity.AuthenticatedUser, cohortID, dayID *uuid.UUID, pastOnly bool, clientIP, userAgent, reqID string) (CleanupPastSlotsResult, error) {
	if s.pool == nil {
		return CleanupPastSlotsResult{}, nil
	}
	if actor != nil || !pastOnly {
		s.reconcileOrphanedSlotState(ctx)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CleanupPastSlotsResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var cohortParam any
	if cohortID != nil && *cohortID != uuid.Nil {
		cohortParam = *cohortID
	}
	var dayParam any
	if dayID != nil && *dayID != uuid.Nil {
		dayParam = *dayID
	}

	slotRows, err := tx.Query(ctx, `
		SELECT s.id
		FROM pmrg.interview_slots s
		JOIN pmrg.interview_days d ON d.id = s.day_id
		WHERE ($1::uuid IS NULL OR d.cohort_id = $1)
		  AND ($2::uuid IS NULL OR s.day_id = $2)
		  AND (NOT $3::boolean OR s.ends_at < now())
		  AND s.booked_count = 0
	`, cohortParam, dayParam, pastOnly)
	if err != nil {
		return CleanupPastSlotsResult{}, err
	}
	var candidateSlotIDs []pgtype.UUID
	for slotRows.Next() {
		var sid pgtype.UUID
		if scanErr := slotRows.Scan(&sid); scanErr != nil {
			slotRows.Close()
			return CleanupPastSlotsResult{}, scanErr
		}
		if sid.Valid {
			candidateSlotIDs = append(candidateSlotIDs, sid)
		}
	}
	if err := slotRows.Err(); err != nil {
		slotRows.Close()
		return CleanupPastSlotsResult{}, err
	}
	slotRows.Close()

	if err := s.purgeDeletedUserBookingsForSlots(ctx, tx, candidateSlotIDs); err != nil {
		return CleanupPastSlotsResult{}, err
	}

	tagSlots, err := tx.Exec(ctx, `
		DELETE FROM pmrg.interview_slots s
		USING pmrg.interview_days d
		WHERE s.day_id = d.id
		  AND ($1::uuid IS NULL OR d.cohort_id = $1)
		  AND ($2::uuid IS NULL OR s.day_id = $2)
		  AND (NOT $3::boolean OR s.ends_at < now())
		  AND s.booked_count = 0
		  AND NOT EXISTS (SELECT 1 FROM pmrg.interview_bookings b WHERE b.slot_id = s.id)
	`, cohortParam, dayParam, pastOnly)
	if err != nil {
		return CleanupPastSlotsResult{}, err
	}

	tagDays, err := tx.Exec(ctx, `
		DELETE FROM pmrg.interview_days d
		WHERE ($1::uuid IS NULL OR d.cohort_id = $1)
		  AND ($2::uuid IS NULL OR d.id = $2)
		  AND (NOT $3::boolean OR d.interview_date < CURRENT_DATE)
		  AND NOT EXISTS (SELECT 1 FROM pmrg.interview_slots s WHERE s.day_id = d.id)
	`, cohortParam, dayParam, pastOnly)
	if err != nil {
		return CleanupPastSlotsResult{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return CleanupPastSlotsResult{}, err
	}

	res := CleanupPastSlotsResult{
		DeletedSlots: tagSlots.RowsAffected(),
		DeletedDays:  tagDays.RowsAffected(),
	}
	if actor != nil && (res.DeletedSlots > 0 || res.DeletedDays > 0) {
		action := "INTERVIEW_SLOTS_CLEANED"
		if !pastOnly {
			action = "INTERVIEW_ALL_UNBOOKED_SLOTS_DELETED"
		}
		s.idSvc.WriteAudit(ctx, *actor, reqID, clientIP, userAgent, action, "interview_slot", "cleanup", map[string]any{
			"deleted_slots": res.DeletedSlots,
			"deleted_days":  res.DeletedDays,
			"past_only":     pastOnly,
		})
	}
	return res, nil
}

type PagedSlotsResult struct {
	Slots    []db.ListAdminInterviewSlotsRow `json:"slots"`
	Page     int32                           `json:"page"`
	PageSize int32                           `json:"page_size"`
	Total    int64                           `json:"total"`
}

func (s *Service) reconcileOrphanedSlotState(ctx context.Context) {
	if s.pool == nil {
		return
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Cancel any lingering confirmed/completed bookings belonging to deleted candidate accounts.
	_, _ = tx.Exec(ctx, `
		UPDATE pmrg.interview_bookings b
		SET status = 'cancelled', cancelled_at = COALESCE(b.cancelled_at, now()), updated_at = now()
		FROM pmrg.enrollments e, pmrg.student_profiles sp, pmrg.app_users u
		WHERE b.enrollment_id = e.id
		  AND sp.id = e.student_id
		  AND u.id = sp.user_id
		  AND u.deleted_at IS NOT NULL
		  AND b.status IN ('confirmed', 'completed')
	`)

	// Sync booked_count on any slot whose counter drifted from active bookings (reopening orphaned 1/1 slots).
	_, _ = tx.Exec(ctx, `
		UPDATE pmrg.interview_slots s
		SET booked_count = sub.actual_count,
			status = CASE
				WHEN sub.actual_count = 0 AND s.status <> 'cancelled' THEN 'open'
				ELSE s.status
			END,
			updated_at = now()
		FROM (
			SELECT s2.id,
			       (
			           SELECT count(*)::int
			           FROM pmrg.interview_bookings b
			           WHERE b.slot_id = s2.id AND b.status IN ('confirmed', 'completed')
			       ) AS actual_count
			FROM pmrg.interview_slots s2
		) sub
		WHERE s.id = sub.id
		  AND s.booked_count <> sub.actual_count
	`)

	_ = tx.Commit(ctx)
}

func (s *Service) ListAdminInterviewSlots(ctx context.Context, cohortID *uuid.UUID) ([]db.ListAdminInterviewSlotsRow, error) {
	s.reconcileOrphanedSlotState(ctx)
	// Automatically prune expired unbooked slots & empty past days so stale dates don't accumulate in DB.
	_, _ = s.CleanupPastUnbookedSlots(ctx, nil, cohortID, "", "", "")
	return s.queries.ListAdminInterviewSlots(ctx, toOptPGUUID(cohortID))
}

func (s *Service) ListAdminInterviewSlotsPaged(ctx context.Context, cohortID, dayID *uuid.UUID, scope string, page, pageSize int32) (PagedSlotsResult, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 500 {
		pageSize = 20
	}
	scope = strings.TrimSpace(scope)
	switch scope {
	case "", "all", "open", "upcoming":
	default:
		return PagedSlotsResult{}, ErrValidation
	}
	if scope == "all" {
		scope = ""
	}
	if page == 1 {
		s.reconcileOrphanedSlotState(ctx)
		_, _ = s.CleanupPastUnbookedSlots(ctx, nil, cohortID, "", "", "")
	}

	cPG := toOptPGUUID(cohortID)
	dPG := toOptPGUUID(dayID)
	var total int64
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*)
		FROM pmrg.interview_slots s
		JOIN pmrg.interview_days d ON d.id = s.day_id
		WHERE ($1::uuid IS NULL OR d.cohort_id = $1)
		  AND ($2::uuid IS NULL OR s.day_id = $2)
		  AND (
		    $3::text = ''
		    OR ($3 = 'open' AND s.status = 'open' AND s.booked_count < s.capacity AND s.ends_at >= now())
		    OR ($3 = 'upcoming' AND s.ends_at >= now())
		  )`, cPG, dPG, scope).Scan(&total); err != nil {
		return PagedSlotsResult{}, err
	}

	offset := (page - 1) * pageSize
	rows, err := s.pool.Query(ctx, `
		SELECT s.id, s.day_id, d.cohort_id, c.code AS cohort_code, c.name AS cohort_name, c.programme_id,
		       d.interview_date, d.day_label, d.is_active AS day_is_active,
		       s.interviewer_user_id, iu.full_name AS interviewer_name,
		       s.starts_at, s.ends_at, s.duration_minutes, s.capacity, s.booked_count,
		       s.status, s.meeting_provider, s.meeting_join_url, s.created_at, s.updated_at,
		       b.id AS active_booking_id, b.enrollment_id AS active_enrollment_id, b.status AS active_booking_status,
		       cu.full_name AS candidate_name, sp.intern_code AS candidate_intern_code
		FROM pmrg.interview_slots s
		JOIN pmrg.interview_days d ON d.id = s.day_id
		JOIN pmrg.cohorts c ON c.id = d.cohort_id
		LEFT JOIN pmrg.app_users iu ON iu.id = s.interviewer_user_id
		LEFT JOIN pmrg.interview_bookings b ON b.slot_id = s.id AND b.status IN ('confirmed', 'completed')
		LEFT JOIN pmrg.enrollments e ON e.id = b.enrollment_id
		LEFT JOIN pmrg.student_profiles sp ON sp.id = e.student_id
		LEFT JOIN pmrg.app_users cu ON cu.id = sp.user_id
		WHERE ($1::uuid IS NULL OR d.cohort_id = $1)
		  AND ($2::uuid IS NULL OR s.day_id = $2)
		  AND (
		    $3::text = ''
		    OR ($3 = 'open' AND s.status = 'open' AND s.booked_count < s.capacity AND s.ends_at >= now())
		    OR ($3 = 'upcoming' AND s.ends_at >= now())
		  )
		ORDER BY s.starts_at ASC
		LIMIT $4 OFFSET $5`, cPG, dPG, scope, pageSize, offset)
	if err != nil {
		return PagedSlotsResult{}, err
	}
	defer rows.Close()

	items := make([]db.ListAdminInterviewSlotsRow, 0)
	for rows.Next() {
		var i db.ListAdminInterviewSlotsRow
		if err := rows.Scan(
			&i.ID,
			&i.DayID,
			&i.CohortID,
			&i.CohortCode,
			&i.CohortName,
			&i.ProgrammeID,
			&i.InterviewDate,
			&i.DayLabel,
			&i.DayIsActive,
			&i.InterviewerUserID,
			&i.InterviewerName,
			&i.StartsAt,
			&i.EndsAt,
			&i.DurationMinutes,
			&i.Capacity,
			&i.BookedCount,
			&i.Status,
			&i.MeetingProvider,
			&i.MeetingJoinUrl,
			&i.CreatedAt,
			&i.UpdatedAt,
			&i.ActiveBookingID,
			&i.ActiveEnrollmentID,
			&i.ActiveBookingStatus,
			&i.CandidateName,
			&i.CandidateInternCode,
		); err != nil {
			return PagedSlotsResult{}, err
		}
		items = append(items, i)
	}
	if err := rows.Err(); err != nil {
		return PagedSlotsResult{}, err
	}
	return PagedSlotsResult{
		Slots:    items,
		Page:     page,
		PageSize: pageSize,
		Total:    total,
	}, nil
}

func (s *Service) ListStaffForAssignment(ctx context.Context) ([]db.ListStaffUsersForAssignmentRow, error) {
	return s.queries.ListStaffUsersForAssignment(ctx)
}

func (s *Service) ListAvailableSlotsForCandidate(ctx context.Context, actor identity.AuthenticatedUser) ([]PublicSlotDTO, error) {
	s.reconcileOrphanedSlotState(ctx)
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

	incSlot, err := q.IncrementSlotBookedCount(ctx, slot.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return BookingDTO{}, ErrSlotUnavailable
		}
		return BookingDTO{}, mapPGConstraintErr(err)
	}

	interviewerID := slot.InterviewerUserID
	if overrideInterviewer != nil && *overrideInterviewer != uuid.Nil {
		interviewerID = toPGUUID(*overrideInterviewer)
	}

	meetingProv, meetingURL := mergeSlotMeetingURL(slot.MeetingProvider, slot.MeetingJoinUrl, incSlot.MeetingProvider, incSlot.MeetingJoinUrl)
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

	candCtx, err := s.lookupEnrollmentBookingContext(ctx, tx, enrollment.ID)
	if err != nil {
		return BookingDTO{}, err
	}
	candUser := candCtx.UserID
	bookingUUID := uuid.UUID(booking.ID.Bytes)
	dedupeKey := fmt.Sprintf("interview.%s.%s", source, bookingUUID.String())
	eventType := "interview_booked"
	title := "Interview Scheduled"
	if source == "admin_assigned" {
		eventType = "interview_assigned"
		title = "Interview Slot Assigned"
	}
	joinLink := strings.TrimSpace(meetingURL.String)
	body := fmt.Sprintf("Your PMRG internship interview has been confirmed.\n%s", formatInterviewWindowIST(slot.StartsAt.Time, slot.EndsAt.Time, slot.DurationMinutes, joinLink))
	if err := s.dispatchNotification(ctx, q, candUser, eventType, title, body, dedupeKey, "interview_booking", bookingUUID, map[string]any{
		"booking_id":       bookingUUID.String(),
		"enrollment_id":    enrollmentID.String(),
		"starts_at":        slot.StartsAt.Time.UTC().Format(time.RFC3339),
		"meeting_join_url": joinLink,
	}); err != nil {
		return BookingDTO{}, err
	}

	if source == "candidate_self_booked" {
		adminIDs, err := s.listActiveAdminUserIDsTx(ctx, tx)
		if err != nil {
			return BookingDTO{}, err
		}
		adminTitle := fmt.Sprintf("Interview Slot Booked: %s (%s)", candCtx.FullName, candCtx.InternCode)
		adminBody := fmt.Sprintf(
			"A candidate has booked an interview slot.\nCandidate: %s (%s)\nEmail: %s\nBatch: %s\n%s",
			candCtx.FullName,
			candCtx.InternCode,
			candCtx.PrimaryEmail,
			candCtx.CohortName,
			formatInterviewWindowIST(slot.StartsAt.Time, slot.EndsAt.Time, slot.DurationMinutes, joinLink),
		)
		if joinLink == "" {
			adminBody += "\nMeeting Link: Not set"
		}
		for _, adminID := range adminIDs {
			adminDedupe := fmt.Sprintf("interview.admin.%s.%s", bookingUUID.String(), adminID.String())
			if err := s.dispatchNotification(ctx, q, adminID, "interview_booked_admin", adminTitle, adminBody, adminDedupe, "interview_booking", bookingUUID, map[string]any{
				"booking_id":      bookingUUID.String(),
				"enrollment_id":   enrollmentID.String(),
				"candidate_email": candCtx.PrimaryEmail,
				"starts_at":       slot.StartsAt.Time.UTC().Format(time.RFC3339),
			}); err != nil {
				return BookingDTO{}, err
			}
		}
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
	meetingProv, meetingURL := mergeSlotMeetingURL(newSlot.MeetingProvider, newSlot.MeetingJoinUrl, lockedBooking.MeetingProvider, lockedBooking.MeetingJoinUrl)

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
	body := fmt.Sprintf("Your interview schedule has been updated.\n%s\nReason: %s", formatInterviewWindowIST(newSlot.StartsAt.Time, newSlot.EndsAt.Time, newSlot.DurationMinutes, strings.TrimSpace(meetingURL.String)), reason)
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
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return BookingDTO{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.queries.WithTx(tx)

	updated, err := q.UpdateBookingMeetingLink(ctx, db.UpdateBookingMeetingLinkParams{
		ID:              toPGUUID(bookingID),
		MeetingProvider: pgtype.Text{String: validated.Provider, Valid: true},
		MeetingJoinUrl:  pgtype.Text{String: validated.RawURL, Valid: true},
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			b, gerr := q.GetInterviewBookingByID(ctx, toPGUUID(bookingID))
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

	if slot, serr := q.GetInterviewSlotByID(ctx, updated.SlotID); serr == nil {
		if candUser, cerr := s.lookupEnrollmentCandidateUser(ctx, tx, updated.EnrollmentID); cerr == nil {
			sum := sha256.Sum256([]byte(validated.RawURL))
			dedupeKey := fmt.Sprintf("interview.link.%s.%x", bookingID.String(), sum[:6])
			body := fmt.Sprintf("Your interview meeting link has been added.\n%s", formatInterviewWindowIST(slot.StartsAt.Time, slot.EndsAt.Time, slot.DurationMinutes, validated.RawURL))
			if nerr := s.dispatchNotification(ctx, q, candUser, "interview_meeting_link", "Interview Meeting Link Updated", body, dedupeKey, "interview_booking", bookingID, map[string]any{
				"booking_id":       bookingID.String(),
				"meeting_join_url": validated.RawURL,
				"starts_at":        slot.StartsAt.Time.UTC().Format(time.RFC3339),
			}); nerr != nil {
				return BookingDTO{}, nerr
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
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
		return hasRole(actor, "admin")
	}
	return uuid.UUID(assignedInterviewer.Bytes) == actor.UserID
}

type PagedBookingsResult struct {
	Bookings []db.ListAdminInterviewBookingsRow `json:"bookings"`
	Page     int32                              `json:"page"`
	PageSize int32                              `json:"page_size"`
	Total    int64                              `json:"total"`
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

func (s *Service) ListInterviewBookingsPaged(ctx context.Context, actor identity.AuthenticatedUser, cohortID *uuid.UUID, statusFilter, scope string, page, pageSize int32) (PagedBookingsResult, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}
	statusFilter = strings.TrimSpace(statusFilter)
	scope = strings.TrimSpace(scope)
	switch scope {
	case "", "all", "pending":
	default:
		return PagedBookingsResult{}, ErrValidation
	}
	if scope == "all" {
		scope = ""
	}

	var interviewerFilter pgtype.UUID
	if !hasRole(actor, "admin") {
		interviewerFilter = toPGUUID(actor.UserID)
	}
	cPG := toOptPGUUID(cohortID)

	var total int64
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*)
		FROM pmrg.interview_bookings b
		JOIN pmrg.interview_slots s ON s.id = b.slot_id
		JOIN pmrg.interview_days d ON d.id = s.day_id
		JOIN pmrg.enrollments e ON e.id = b.enrollment_id
		JOIN pmrg.student_profiles sp ON sp.id = e.student_id
		JOIN pmrg.app_users cu ON cu.id = sp.user_id
		LEFT JOIN pmrg.selection_decisions sd ON sd.enrollment_id = b.enrollment_id
		WHERE cu.deleted_at IS NULL
		  AND ($1::uuid IS NULL OR d.cohort_id = $1)
		  AND ($2::text = '' OR b.status = $2)
		  AND ($3::uuid IS NULL OR b.interviewer_user_id = $3)
		  AND ($4::text = '' OR ($4 = 'pending' AND sd.id IS NULL))`,
		cPG, statusFilter, interviewerFilter, scope,
	).Scan(&total); err != nil {
		return PagedBookingsResult{}, err
	}

	offset := (page - 1) * pageSize
	rows, err := s.pool.Query(ctx, `
		SELECT b.id, b.enrollment_id, b.slot_id, b.interviewer_user_id, b.status, b.assignment_source,
		       b.meeting_provider, b.meeting_join_url, b.rescheduled_from_booking_id, b.reschedule_reason,
		       b.booked_at, b.completed_at, b.updated_at,
		       s.starts_at, s.ends_at, s.duration_minutes, d.cohort_id, c.code AS cohort_code, c.name AS cohort_name,
		       d.interview_date, d.day_label,
		       e.application_status, e.onboarding_stage, e.interaction_status,
		       sp.user_id AS candidate_user_id, sp.intern_code, cu.full_name AS candidate_name,
		       iu.full_name AS interviewer_name,
		       ev.id AS evaluation_id, ev.score AS evaluation_score, ev.recommendation AS evaluation_recommendation, ev.evaluated_at,
		       sd.id AS selection_decision_id, sd.decision AS selection_decision, sd.decided_at
		FROM pmrg.interview_bookings b
		JOIN pmrg.interview_slots s ON s.id = b.slot_id
		JOIN pmrg.interview_days d ON d.id = s.day_id
		JOIN pmrg.cohorts c ON c.id = d.cohort_id
		JOIN pmrg.enrollments e ON e.id = b.enrollment_id
		JOIN pmrg.student_profiles sp ON sp.id = e.student_id
		JOIN pmrg.app_users cu ON cu.id = sp.user_id
		LEFT JOIN pmrg.app_users iu ON iu.id = b.interviewer_user_id
		LEFT JOIN pmrg.interview_evaluations ev ON ev.booking_id = b.id
		LEFT JOIN pmrg.selection_decisions sd ON sd.enrollment_id = b.enrollment_id
		WHERE cu.deleted_at IS NULL
		  AND ($1::uuid IS NULL OR d.cohort_id = $1)
		  AND ($2::text = '' OR b.status = $2)
		  AND ($3::uuid IS NULL OR b.interviewer_user_id = $3)
		  AND ($4::text = '' OR ($4 = 'pending' AND sd.id IS NULL))
		ORDER BY s.starts_at ASC, b.booked_at DESC
		LIMIT $5 OFFSET $6`,
		cPG, statusFilter, interviewerFilter, scope, pageSize, offset,
	)
	if err != nil {
		return PagedBookingsResult{}, err
	}
	defer rows.Close()

	items := make([]db.ListAdminInterviewBookingsRow, 0)
	for rows.Next() {
		var i db.ListAdminInterviewBookingsRow
		if err := rows.Scan(
			&i.ID,
			&i.EnrollmentID,
			&i.SlotID,
			&i.InterviewerUserID,
			&i.Status,
			&i.AssignmentSource,
			&i.MeetingProvider,
			&i.MeetingJoinUrl,
			&i.RescheduledFromBookingID,
			&i.RescheduleReason,
			&i.BookedAt,
			&i.CompletedAt,
			&i.UpdatedAt,
			&i.StartsAt,
			&i.EndsAt,
			&i.DurationMinutes,
			&i.CohortID,
			&i.CohortCode,
			&i.CohortName,
			&i.InterviewDate,
			&i.DayLabel,
			&i.ApplicationStatus,
			&i.OnboardingStage,
			&i.InteractionStatus,
			&i.CandidateUserID,
			&i.InternCode,
			&i.CandidateName,
			&i.InterviewerName,
			&i.EvaluationID,
			&i.EvaluationScore,
			&i.EvaluationRecommendation,
			&i.EvaluatedAt,
			&i.SelectionDecisionID,
			&i.SelectionDecision,
			&i.DecidedAt,
		); err != nil {
			return PagedBookingsResult{}, err
		}
		items = append(items, i)
	}
	if err := rows.Err(); err != nil {
		return PagedBookingsResult{}, err
	}
	return PagedBookingsResult{
		Bookings: items,
		Page:     page,
		PageSize: pageSize,
		Total:    total,
	}, nil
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
	body := "Your application was not selected for this batch."
	if decision == "selected" {
		title = "Congratulations — Seat Reserved for PMRG Internship"
		body = "You have been selected for the PMRG Internship batch and a seat has been reserved for you. Visit your internship Payments page for payment availability."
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
		for _, n := range notifs {
			if n.EventType == "admin_mfa_otp" || n.EventType == "password_reset_otp" {
				continue
			}
			resp.Notifications = append(resp.Notifications, n)
		}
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
	var stats db.GetSprintA3AdminStatsRow
	if s.pool != nil {
		err := s.pool.QueryRow(ctx, `
			SELECT
				(SELECT COUNT(DISTINCT e.id) FROM pmrg.enrollments e JOIN pmrg.student_profiles sp ON sp.id = e.student_id JOIN pmrg.app_users u ON u.id = sp.user_id WHERE u.deleted_at IS NULL AND e.application_status IN ('submitted', 'under_review')) AS submitted_eligible_for_scheduling,
				(SELECT COUNT(DISTINCT b.id) FROM pmrg.interview_bookings b JOIN pmrg.enrollments e ON e.id = b.enrollment_id JOIN pmrg.student_profiles sp ON sp.id = e.student_id JOIN pmrg.app_users u ON u.id = sp.user_id WHERE u.deleted_at IS NULL AND b.status = 'confirmed') AS scheduled_interviews,
				(SELECT COUNT(DISTINCT b.id) FROM pmrg.interview_bookings b JOIN pmrg.enrollments e ON e.id = b.enrollment_id JOIN pmrg.student_profiles sp ON sp.id = e.student_id JOIN pmrg.app_users u ON u.id = sp.user_id WHERE u.deleted_at IS NULL AND b.status = 'completed') AS completed_interviews,
				(SELECT COUNT(DISTINCT ev.id) FROM pmrg.interview_evaluations ev JOIN pmrg.enrollments e ON e.id = ev.enrollment_id JOIN pmrg.student_profiles sp ON sp.id = e.student_id JOIN pmrg.app_users u ON u.id = sp.user_id WHERE u.deleted_at IS NULL) AS evaluated_interviews,
				(SELECT COUNT(DISTINCT sd.id) FROM pmrg.selection_decisions sd JOIN pmrg.enrollments e ON e.id = sd.enrollment_id JOIN pmrg.student_profiles sp ON sp.id = e.student_id JOIN pmrg.app_users u ON u.id = sp.user_id WHERE u.deleted_at IS NULL AND sd.decision = 'selected') AS selected_candidates,
				(SELECT COUNT(DISTINCT sd.id) FROM pmrg.selection_decisions sd JOIN pmrg.enrollments e ON e.id = sd.enrollment_id JOIN pmrg.student_profiles sp ON sp.id = e.student_id JOIN pmrg.app_users u ON u.id = sp.user_id WHERE u.deleted_at IS NULL AND sd.decision = 'rejected') AS not_selected_candidates,
				(SELECT COALESCE(SUM(c.reserved_seats), 0)::bigint FROM pmrg.cohorts c) AS reserved_seats,
				(SELECT COALESCE(SUM(c.confirmed_seats), 0)::bigint FROM pmrg.cohorts c) AS confirmed_seats
		`).Scan(
			&stats.SubmittedEligibleForScheduling,
			&stats.ScheduledInterviews,
			&stats.CompletedInterviews,
			&stats.EvaluatedInterviews,
			&stats.SelectedCandidates,
			&stats.NotSelectedCandidates,
			&stats.ReservedSeats,
			&stats.ConfirmedSeats,
		)
		if err != nil {
			return nil, err
		}
	} else {
		var err error
		stats, err = s.queries.GetSprintA3AdminStats(ctx)
		if err != nil {
			return nil, err
		}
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

type enrollmentBookingContext struct {
	UserID       uuid.UUID
	FullName     string
	PrimaryEmail string
	InternCode   string
	CohortName   string
}

func (s *Service) lookupEnrollmentBookingContext(ctx context.Context, tx pgx.Tx, enrollmentID pgtype.UUID) (enrollmentBookingContext, error) {
	var out enrollmentBookingContext
	var uid pgtype.UUID
	err := tx.QueryRow(ctx, `
		SELECT sp.user_id, u.full_name, u.primary_email, sp.intern_code, c.name
		FROM pmrg.enrollments e
		JOIN pmrg.student_profiles sp ON sp.id = e.student_id
		JOIN pmrg.app_users u ON u.id = sp.user_id
		JOIN pmrg.cohorts c ON c.id = e.cohort_id
		WHERE e.id = $1
	`, enrollmentID).Scan(&uid, &out.FullName, &out.PrimaryEmail, &out.InternCode, &out.CohortName)
	out.UserID = uuid.UUID(uid.Bytes)
	return out, err
}

func (s *Service) listActiveAdminUserIDsTx(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT u.id
		FROM pmrg.app_users u
		JOIN pmrg.user_roles ur ON ur.user_id = u.id AND ur.revoked_at IS NULL
		WHERE u.deleted_at IS NULL
		  AND u.status = 'active'
		  AND ur.role = 'admin'
		ORDER BY u.id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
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
