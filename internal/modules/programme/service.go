package programme

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

var (
	ErrNotFound   = errors.New("not found")
	ErrConflict   = errors.New("conflict")
	ErrValidation = errors.New("validation error")
)

var slugRegex = regexp.MustCompile(`^[a-z0-9-]+$`)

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

type PublicTrackDTO struct {
	ID              uuid.UUID `json:"id"`
	Slug            string    `json:"slug"`
	Badge           string    `json:"badge"`
	Title           string    `json:"title"`
	ShortTitle      string    `json:"short_title"`
	Tagline         string    `json:"tagline"`
	Description     string    `json:"description"`
	Tools           []string  `json:"tools"`
	CapstoneExample string    `json:"capstone_example"`
	AccentGradient  string    `json:"accent_gradient"`
	GlowColor       string    `json:"glow_color"`
	DisplayOrder    int32     `json:"display_order"`
}

type PublicCohortDTO struct {
	ID                   uuid.UUID `json:"id"`
	Code                 string    `json:"code"`
	Name                 string    `json:"name"`
	Status               string    `json:"status"`
	RegistrationOpen     bool      `json:"registration_open"`
	DurationMonths       int16     `json:"duration_months"`
	MaxSeats             int32     `json:"max_seats"`
	ReservedSeats        int32     `json:"reserved_seats"`
	ConfirmedSeats       int32     `json:"confirmed_seats"`
	AvailableSeats       int32     `json:"available_seats"`
	MonthlyFeePaise      int64     `json:"monthly_fee_paise"`
	PPOStipendPaise      int64     `json:"ppo_stipend_paise"`
	IndicativeCTCLabel   string    `json:"indicative_ctc_label"`
	Installment2DueMonth int16     `json:"installment2_due_month"`
	CutoffScore          int16     `json:"cutoff_score"`
	MinAttendanceBPS     int32     `json:"min_attendance_bps"`
	WeeklyTargetHoursMin int16     `json:"weekly_target_hours_min"`
	WeeklyTargetHoursMax int16     `json:"weekly_target_hours_max"`
}

type PublicFAQDTO struct {
	ID           uuid.UUID `json:"id"`
	Question     string    `json:"question"`
	Answer       string    `json:"answer"`
	DisplayOrder int32     `json:"display_order"`
}

type PublicProgrammeDTO struct {
	ID                   uuid.UUID         `json:"id"`
	Code                 string            `json:"code"`
	Name                 string            `json:"name"`
	Description          string            `json:"description"`
	MaxTracksSelectable  *int32            `json:"max_tracks_selectable"`
	AdmissionFeePaise    *int64            `json:"admission_fee_paise"`
	AdmissionFeeCurrency string            `json:"admission_fee_currency"`
	Cohorts              []PublicCohortDTO `json:"cohorts"`
	Tracks               []PublicTrackDTO  `json:"tracks"`
	FAQs                 []PublicFAQDTO    `json:"faqs"`
}

type PublicProgrammeResponse struct {
	Programmes               []PublicProgrammeDTO `json:"programmes"`
	RegistrationRequirements map[string]any       `json:"registration_requirements"`
}

func (s *Service) GetPublicProgramme(ctx context.Context) (PublicProgrammeResponse, error) {
	progs, err := s.queries.ListActiveProgrammes(ctx)
	if err != nil {
		return PublicProgrammeResponse{}, err
	}
	out := make([]PublicProgrammeDTO, 0, len(progs))
	for _, p := range progs {
		cohorts, err := s.queries.ListOpenCohortsByProgramme(ctx, p.ID)
		if err != nil {
			return PublicProgrammeResponse{}, err
		}
		tracks, err := s.queries.ListActiveTracksByProgramme(ctx, p.ID)
		if err != nil {
			return PublicProgrammeResponse{}, err
		}

		cDTOs := make([]PublicCohortDTO, 0, len(cohorts))
		var faqDTOs []PublicFAQDTO
		for i, c := range cohorts {
			dto := PublicCohortDTO{
				ID:                   uuid.UUID(c.ID.Bytes),
				Code:                 c.Code,
				Name:                 c.Name,
				Status:               c.Status,
				RegistrationOpen:     c.RegistrationOpen,
				DurationMonths:       c.DurationMonths,
				MaxSeats:             c.MaxSeats,
				ReservedSeats:        c.ReservedSeats,
				ConfirmedSeats:       c.ConfirmedSeats,
				AvailableSeats:       max(int32(0), c.MaxSeats-c.ReservedSeats-c.ConfirmedSeats),
				CutoffScore:          70,
				MinAttendanceBPS:     8500,
				WeeklyTargetHoursMin: 35,
				WeeklyTargetHoursMax: 40,
				Installment2DueMonth: 2,
			}
			_ = s.pool.QueryRow(ctx, `
				SELECT monthly_fee_paise, ppo_stipend_paise, indicative_ctc_label,
				       installment2_due_month, cutoff_score, min_attendance_bps,
				       weekly_target_hours_min, weekly_target_hours_max
				FROM pmrg.cohorts
				WHERE id = $1`, dto.ID,
			).Scan(
				&dto.MonthlyFeePaise,
				&dto.PPOStipendPaise,
				&dto.IndicativeCTCLabel,
				&dto.Installment2DueMonth,
				&dto.CutoffScore,
				&dto.MinAttendanceBPS,
				&dto.WeeklyTargetHoursMin,
				&dto.WeeklyTargetHoursMax,
			)
			cDTOs = append(cDTOs, dto)
			if i == 0 {
				faqs, err := s.queries.ListPublishedFAQsByCohort(ctx, c.ID)
				if err == nil {
					for _, f := range faqs {
						faqDTOs = append(faqDTOs, PublicFAQDTO{
							ID:           uuid.UUID(f.ID.Bytes),
							Question:     f.Question,
							Answer:       f.Answer,
							DisplayOrder: f.DisplayOrder,
						})
					}
				}
			}
		}

		tDTOs := make([]PublicTrackDTO, 0, len(tracks))
		for _, t := range tracks {
			var tools []string
			_ = json.Unmarshal(t.Tools, &tools)
			if tools == nil {
				tools = []string{}
			}
			var accentGrad, glowColor pgtype.Text
			_ = s.pool.QueryRow(ctx, `SELECT accent_gradient, glow_color FROM pmrg.tracks WHERE id = $1`, uuid.UUID(t.ID.Bytes)).Scan(&accentGrad, &glowColor)
			tDTOs = append(tDTOs, PublicTrackDTO{
				ID:              uuid.UUID(t.ID.Bytes),
				Slug:            t.Slug,
				Badge:           t.Badge,
				Title:           t.Title,
				ShortTitle:      t.ShortTitle,
				Tagline:         t.Tagline,
				Description:     t.Description,
				Tools:           tools,
				CapstoneExample: t.CapstoneExample,
				AccentGradient:  accentGrad.String,
				GlowColor:       glowColor.String,
				DisplayOrder:    t.DisplayOrder,
			})
		}

		var admissionFeePaise *int64
		var admissionFeeCurrency string
		var feeAmt int64
		var feeCurr string
		if err := s.pool.QueryRow(ctx, `
			SELECT amount_paise, currency
			FROM pmrg.programme_payment_fees
			WHERE programme_id = $1 AND active = true
			ORDER BY version DESC, configured_at DESC
			LIMIT 1`, uuid.UUID(p.ID.Bytes),
		).Scan(&feeAmt, &feeCurr); err == nil {
			admissionFeePaise = &feeAmt
			admissionFeeCurrency = feeCurr
		}

		var maxTracks *int32
		if p.MaxTracksSelectable.Valid {
			v := p.MaxTracksSelectable.Int32
			maxTracks = &v
		}

		if faqDTOs == nil {
			faqDTOs = []PublicFAQDTO{}
		}

		out = append(out, PublicProgrammeDTO{
			ID:                   uuid.UUID(p.ID.Bytes),
			Code:                 p.Code,
			Name:                 p.Name,
			Description:          p.Description,
			MaxTracksSelectable:  maxTracks,
			AdmissionFeePaise:    admissionFeePaise,
			AdmissionFeeCurrency: admissionFeeCurrency,
			Cohorts:              cDTOs,
			Tracks:               tDTOs,
			FAQs:                 faqDTOs,
		})
	}

	return PublicProgrammeResponse{
		Programmes: out,
		RegistrationRequirements: map[string]any{
			"min_age_years":      18,
			"required_documents": []string{"resume"},
			"payment_required":   false,
		},
	}, nil
}

type CreateProgrammeRequest struct {
	Code                string `json:"code"`
	Name                string `json:"name"`
	Description         string `json:"description"`
	IsActive            *bool  `json:"is_active"`
	MaxTracksSelectable *int32 `json:"max_tracks_selectable"`
}

func (s *Service) CreateProgramme(ctx context.Context, actor identity.AuthenticatedUser, req CreateProgrammeRequest, clientIP, userAgent, reqID string) (db.PmrgProgramme, error) {
	code := strings.ToLower(strings.TrimSpace(req.Code))
	name := strings.TrimSpace(req.Name)
	if !slugRegex.MatchString(code) || len(name) < 2 {
		return db.PmrgProgramme{}, ErrValidation
	}
	var maxTracks pgtype.Int4
	if req.MaxTracksSelectable != nil {
		if *req.MaxTracksSelectable <= 0 {
			return db.PmrgProgramme{}, ErrValidation
		}
		maxTracks = pgtype.Int4{Int32: *req.MaxTracksSelectable, Valid: true}
	}
	active := true
	if req.IsActive != nil {
		active = *req.IsActive
	}
	row, err := s.queries.CreateProgramme(ctx, db.CreateProgrammeParams{
		Code:                code,
		Name:                name,
		Description:         strings.TrimSpace(req.Description),
		IsActive:            active,
		MaxTracksSelectable: maxTracks,
	})
	if err != nil {
		return db.PmrgProgramme{}, mapPGError(err)
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "PROGRAMME_CREATED", "programme", uuid.UUID(row.ID.Bytes).String(), map[string]any{"code": row.Code, "max_tracks_selectable": req.MaxTracksSelectable})
	return row, nil
}

type UpdateProgrammeRequest struct {
	Name                *string `json:"name"`
	Description         *string `json:"description"`
	IsActive            *bool   `json:"is_active"`
	MaxTracksSelectable *int32  `json:"max_tracks_selectable"`
}

func (s *Service) UpdateProgramme(ctx context.Context, actor identity.AuthenticatedUser, id uuid.UUID, req UpdateProgrammeRequest, clientIP, userAgent, reqID string) (db.PmrgProgramme, error) {
	existing, err := s.queries.GetProgrammeByID(ctx, pgtype.UUID{Bytes: id, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.PmrgProgramme{}, ErrNotFound
		}
		return db.PmrgProgramme{}, err
	}
	name := existing.Name
	if req.Name != nil {
		name = strings.TrimSpace(*req.Name)
		if len(name) < 2 {
			return db.PmrgProgramme{}, ErrValidation
		}
	}
	desc := existing.Description
	if req.Description != nil {
		desc = strings.TrimSpace(*req.Description)
	}
	active := existing.IsActive
	if req.IsActive != nil {
		active = *req.IsActive
	}
	maxTracks := existing.MaxTracksSelectable
	if req.MaxTracksSelectable != nil {
		if *req.MaxTracksSelectable <= 0 {
			return db.PmrgProgramme{}, ErrValidation
		}
		maxTracks = pgtype.Int4{Int32: *req.MaxTracksSelectable, Valid: true}
	}

	row, err := s.queries.UpdateProgramme(ctx, db.UpdateProgrammeParams{
		ID:                  existing.ID,
		Name:                name,
		Description:         desc,
		IsActive:            active,
		MaxTracksSelectable: maxTracks,
	})
	if err != nil {
		return db.PmrgProgramme{}, mapPGError(err)
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "PROGRAMME_UPDATED", "programme", id.String(), map[string]any{"max_tracks_selectable": req.MaxTracksSelectable, "is_active": active})
	return row, nil
}

func (s *Service) ListProgrammes(ctx context.Context) ([]db.PmrgProgramme, error) {
	return s.queries.ListProgrammes(ctx)
}

type AdminCohortDTO struct {
	ID                       uuid.UUID          `json:"id"`
	ProgrammeID              uuid.UUID          `json:"programme_id"`
	Code                     string             `json:"code"`
	Name                     string             `json:"name"`
	Status                   string             `json:"status"`
	RegistrationOpen         bool               `json:"registration_open"`
	MaxSeats                 int32              `json:"max_seats"`
	ReservedSeats            int32              `json:"reserved_seats"`
	ConfirmedSeats           int32              `json:"confirmed_seats"`
	DurationMonths           int16              `json:"duration_months"`
	MonthlyFeePaise          int64              `json:"monthly_fee_paise"`
	PPOStipendPaise          int64              `json:"ppo_stipend_paise"`
	IndicativeCTCLabel       string             `json:"indicative_ctc_label"`
	Installment2DueMonth     int16              `json:"installment2_due_month"`
	CutoffScore              int16              `json:"cutoff_score"`
	MinAttendanceBPS         int32              `json:"min_attendance_bps"`
	WeeklyTargetHoursMin     int16              `json:"weekly_target_hours_min"`
	WeeklyTargetHoursMax     int16              `json:"weekly_target_hours_max"`
	SlotDurationMinutes      int16              `json:"slot_duration_minutes"`
	ReservationDurationHours pgtype.Int4        `json:"reservation_duration_hours"`
	StartsOn                 pgtype.Date        `json:"starts_on"`
	EndsOn                   pgtype.Date        `json:"ends_on"`
	CreatedAt                pgtype.Timestamptz `json:"created_at"`
	UpdatedAt                pgtype.Timestamptz `json:"updated_at"`
}

func (s *Service) scanAdminCohort(ctx context.Context, id uuid.UUID) (AdminCohortDTO, error) {
	var c AdminCohortDTO
	err := s.pool.QueryRow(ctx, `
		SELECT id, programme_id, code, name, status, registration_open,
		       max_seats, reserved_seats, confirmed_seats, duration_months,
		       monthly_fee_paise, ppo_stipend_paise, indicative_ctc_label,
		       installment2_due_month, cutoff_score, min_attendance_bps,
		       weekly_target_hours_min, weekly_target_hours_max,
		       slot_duration_minutes, reservation_duration_hours,
		       starts_on, ends_on, created_at, updated_at
		FROM pmrg.cohorts
		WHERE id = $1`, id,
	).Scan(
		&c.ID, &c.ProgrammeID, &c.Code, &c.Name, &c.Status, &c.RegistrationOpen,
		&c.MaxSeats, &c.ReservedSeats, &c.ConfirmedSeats, &c.DurationMonths,
		&c.MonthlyFeePaise, &c.PPOStipendPaise, &c.IndicativeCTCLabel,
		&c.Installment2DueMonth, &c.CutoffScore, &c.MinAttendanceBPS,
		&c.WeeklyTargetHoursMin, &c.WeeklyTargetHoursMax,
		&c.SlotDurationMinutes, &c.ReservationDurationHours,
		&c.StartsOn, &c.EndsOn, &c.CreatedAt, &c.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AdminCohortDTO{}, ErrNotFound
		}
		return AdminCohortDTO{}, err
	}
	return c, nil
}

type CreateCohortRequest struct {
	ProgrammeID              uuid.UUID `json:"programme_id"`
	Code                     string    `json:"code"`
	Name                     string    `json:"name"`
	Status                   string    `json:"status"`
	RegistrationOpen         bool      `json:"registration_open"`
	MaxSeats                 int32     `json:"max_seats"`
	DurationMonths           int16     `json:"duration_months"`
	MonthlyFeePaise          *int64    `json:"monthly_fee_paise"`
	PPOStipendPaise          *int64    `json:"ppo_stipend_paise"`
	IndicativeCTCLabel       *string   `json:"indicative_ctc_label"`
	SlotDurationMinutes      *int16    `json:"slot_duration_minutes"`
	ReservationDurationHours *int32    `json:"reservation_duration_hours"`
}

func isAllowedSlotDuration(d int16) bool {
	switch d {
	case 15, 30, 45, 60, 90:
		return true
	default:
		return false
	}
}

func (s *Service) CreateCohort(ctx context.Context, actor identity.AuthenticatedUser, req CreateCohortRequest, clientIP, userAgent, reqID string) (AdminCohortDTO, error) {
	code := strings.ToLower(strings.TrimSpace(req.Code))
	name := strings.TrimSpace(req.Name)
	status := strings.TrimSpace(req.Status)
	if status == "" {
		status = "draft"
	}
	if !slugRegex.MatchString(code) || len(name) < 2 || req.MaxSeats <= 0 || req.ProgrammeID == uuid.Nil {
		return AdminCohortDTO{}, ErrValidation
	}
	switch status {
	case "draft", "open", "closed", "active", "completed":
	default:
		return AdminCohortDTO{}, ErrValidation
	}
	dur := req.DurationMonths
	if dur == 0 {
		dur = 6
	}
	if dur < 1 || dur > 24 {
		return AdminCohortDTO{}, ErrValidation
	}
	slotDur := int16(30)
	if req.SlotDurationMinutes != nil {
		if !isAllowedSlotDuration(*req.SlotDurationMinutes) {
			return AdminCohortDTO{}, ErrValidation
		}
		slotDur = *req.SlotDurationMinutes
	}
	var resDur pgtype.Int4
	if req.ReservationDurationHours != nil {
		if *req.ReservationDurationHours <= 0 {
			return AdminCohortDTO{}, ErrValidation
		}
		resDur = pgtype.Int4{Int32: *req.ReservationDurationHours, Valid: true}
	}
	if _, err := s.queries.GetProgrammeByID(ctx, pgtype.UUID{Bytes: req.ProgrammeID, Valid: true}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AdminCohortDTO{}, ErrNotFound
		}
		return AdminCohortDTO{}, err
	}

	row, err := s.queries.CreateCohort(ctx, db.CreateCohortParams{
		ProgrammeID:              pgtype.UUID{Bytes: req.ProgrammeID, Valid: true},
		Code:                     code,
		Name:                     name,
		Status:                   status,
		RegistrationOpen:         req.RegistrationOpen,
		MaxSeats:                 req.MaxSeats,
		DurationMonths:           dur,
		SlotDurationMinutes:      slotDur,
		ReservationDurationHours: resDur,
	})
	if err != nil {
		return AdminCohortDTO{}, mapPGError(err)
	}
	cohortID := uuid.UUID(row.ID.Bytes)
	if req.MonthlyFeePaise != nil || req.PPOStipendPaise != nil || req.IndicativeCTCLabel != nil {
		if req.MonthlyFeePaise != nil && *req.MonthlyFeePaise < 0 {
			return AdminCohortDTO{}, ErrValidation
		}
		if req.PPOStipendPaise != nil && *req.PPOStipendPaise < 0 {
			return AdminCohortDTO{}, ErrValidation
		}
		monthly := int64(0)
		if req.MonthlyFeePaise != nil {
			monthly = *req.MonthlyFeePaise
		}
		stipend := int64(0)
		if req.PPOStipendPaise != nil {
			stipend = *req.PPOStipendPaise
		}
		ctc := ""
		if req.IndicativeCTCLabel != nil {
			ctc = strings.TrimSpace(*req.IndicativeCTCLabel)
		}
		if _, err := s.pool.Exec(ctx, `
			UPDATE pmrg.cohorts
			SET monthly_fee_paise = $2, ppo_stipend_paise = $3, indicative_ctc_label = $4
			WHERE id = $1`, cohortID, monthly, stipend, ctc,
		); err != nil {
			return AdminCohortDTO{}, mapPGError(err)
		}
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "COHORT_CREATED", "cohort", cohortID.String(), map[string]any{"code": row.Code, "max_seats": row.MaxSeats, "registration_open": row.RegistrationOpen, "slot_duration_minutes": row.SlotDurationMinutes})
	return s.scanAdminCohort(ctx, cohortID)
}

type UpdateCohortRequest struct {
	Name                     *string `json:"name"`
	Status                   *string `json:"status"`
	RegistrationOpen         *bool   `json:"registration_open"`
	MaxSeats                 *int32  `json:"max_seats"`
	DurationMonths           *int16  `json:"duration_months"`
	MonthlyFeePaise          *int64  `json:"monthly_fee_paise"`
	PPOStipendPaise          *int64  `json:"ppo_stipend_paise"`
	IndicativeCTCLabel       *string `json:"indicative_ctc_label"`
	SlotDurationMinutes      *int16  `json:"slot_duration_minutes"`
	ReservationDurationHours *int32  `json:"reservation_duration_hours"`
}

func (s *Service) UpdateCohort(ctx context.Context, actor identity.AuthenticatedUser, id uuid.UUID, req UpdateCohortRequest, clientIP, userAgent, reqID string) (AdminCohortDTO, error) {
	existing, err := s.queries.GetCohortByID(ctx, pgtype.UUID{Bytes: id, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AdminCohortDTO{}, ErrNotFound
		}
		return AdminCohortDTO{}, err
	}
	name := existing.Name
	if req.Name != nil {
		name = strings.TrimSpace(*req.Name)
		if len(name) < 2 {
			return AdminCohortDTO{}, ErrValidation
		}
	}
	status := existing.Status
	if req.Status != nil {
		status = strings.TrimSpace(*req.Status)
		switch status {
		case "draft", "open", "closed", "active", "completed":
		default:
			return AdminCohortDTO{}, ErrValidation
		}
	}
	regOpen := existing.RegistrationOpen
	if req.RegistrationOpen != nil {
		regOpen = *req.RegistrationOpen
	}
	maxSeats := existing.MaxSeats
	if req.MaxSeats != nil {
		if *req.MaxSeats <= 0 || *req.MaxSeats < existing.ReservedSeats+existing.ConfirmedSeats {
			return AdminCohortDTO{}, ErrValidation
		}
		maxSeats = *req.MaxSeats
	}
	dur := existing.DurationMonths
	if req.DurationMonths != nil {
		if *req.DurationMonths < 1 || *req.DurationMonths > 24 {
			return AdminCohortDTO{}, ErrValidation
		}
		dur = *req.DurationMonths
	}

	slotDur := existing.SlotDurationMinutes
	if req.SlotDurationMinutes != nil {
		if !isAllowedSlotDuration(*req.SlotDurationMinutes) {
			return AdminCohortDTO{}, ErrValidation
		}
		slotDur = *req.SlotDurationMinutes
	}
	resDur := existing.ReservationDurationHours
	if req.ReservationDurationHours != nil {
		if *req.ReservationDurationHours <= 0 {
			return AdminCohortDTO{}, ErrValidation
		}
		resDur = pgtype.Int4{Int32: *req.ReservationDurationHours, Valid: true}
	}

	_, err = s.queries.UpdateCohort(ctx, db.UpdateCohortParams{
		ID:                       existing.ID,
		Name:                     name,
		Status:                   status,
		RegistrationOpen:         regOpen,
		MaxSeats:                 maxSeats,
		DurationMonths:           dur,
		SlotDurationMinutes:      slotDur,
		ReservationDurationHours: resDur,
		StartsOn:                 existing.StartsOn,
		EndsOn:                   existing.EndsOn,
	})
	if err != nil {
		return AdminCohortDTO{}, mapPGError(err)
	}
	if req.MonthlyFeePaise != nil || req.PPOStipendPaise != nil || req.IndicativeCTCLabel != nil {
		cur, err := s.scanAdminCohort(ctx, id)
		if err != nil {
			return AdminCohortDTO{}, err
		}
		monthly := cur.MonthlyFeePaise
		if req.MonthlyFeePaise != nil {
			if *req.MonthlyFeePaise < 0 {
				return AdminCohortDTO{}, ErrValidation
			}
			monthly = *req.MonthlyFeePaise
		}
		stipend := cur.PPOStipendPaise
		if req.PPOStipendPaise != nil {
			if *req.PPOStipendPaise < 0 {
				return AdminCohortDTO{}, ErrValidation
			}
			stipend = *req.PPOStipendPaise
		}
		ctc := cur.IndicativeCTCLabel
		if req.IndicativeCTCLabel != nil {
			ctc = strings.TrimSpace(*req.IndicativeCTCLabel)
		}
		if _, err := s.pool.Exec(ctx, `
			UPDATE pmrg.cohorts
			SET monthly_fee_paise = $2, ppo_stipend_paise = $3, indicative_ctc_label = $4, updated_at = now()
			WHERE id = $1`, id, monthly, stipend, ctc,
		); err != nil {
			return AdminCohortDTO{}, mapPGError(err)
		}
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "COHORT_UPDATED", "cohort", id.String(), map[string]any{"status": status, "registration_open": regOpen, "max_seats": maxSeats, "slot_duration_minutes": slotDur, "reservation_duration_hours": req.ReservationDurationHours})
	return s.scanAdminCohort(ctx, id)
}

func (s *Service) ListCohorts(ctx context.Context) ([]AdminCohortDTO, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, programme_id, code, name, status, registration_open,
		       max_seats, reserved_seats, confirmed_seats, duration_months,
		       monthly_fee_paise, ppo_stipend_paise, indicative_ctc_label,
		       installment2_due_month, cutoff_score, min_attendance_bps,
		       weekly_target_hours_min, weekly_target_hours_max,
		       slot_duration_minutes, reservation_duration_hours,
		       starts_on, ends_on, created_at, updated_at
		FROM pmrg.cohorts
		ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AdminCohortDTO, 0)
	for rows.Next() {
		var c AdminCohortDTO
		if err := rows.Scan(
			&c.ID, &c.ProgrammeID, &c.Code, &c.Name, &c.Status, &c.RegistrationOpen,
			&c.MaxSeats, &c.ReservedSeats, &c.ConfirmedSeats, &c.DurationMonths,
			&c.MonthlyFeePaise, &c.PPOStipendPaise, &c.IndicativeCTCLabel,
			&c.Installment2DueMonth, &c.CutoffScore, &c.MinAttendanceBPS,
			&c.WeeklyTargetHoursMin, &c.WeeklyTargetHoursMax,
			&c.SlotDurationMinutes, &c.ReservationDurationHours,
			&c.StartsOn, &c.EndsOn, &c.CreatedAt, &c.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Service) GetCohort(ctx context.Context, id uuid.UUID) (AdminCohortDTO, error) {
	return s.scanAdminCohort(ctx, id)
}

type CreateTrackRequest struct {
	ProgrammeID     uuid.UUID `json:"programme_id"`
	Slug            string    `json:"slug"`
	Badge           string    `json:"badge"`
	Title           string    `json:"title"`
	ShortTitle      string    `json:"short_title"`
	Tagline         string    `json:"tagline"`
	Description     string    `json:"description"`
	Tools           []string  `json:"tools"`
	CapstoneExample string    `json:"capstone_example"`
	AccentGradient  string    `json:"accent_gradient"`
	GlowColor       string    `json:"glow_color"`
	DisplayOrder    int32     `json:"display_order"`
	IsActive        *bool     `json:"is_active"`
}

func (s *Service) CreateTrack(ctx context.Context, actor identity.AuthenticatedUser, req CreateTrackRequest, clientIP, userAgent, reqID string) (db.CreateTrackRow, error) {
	slug := strings.ToLower(strings.TrimSpace(req.Slug))
	title := strings.TrimSpace(req.Title)
	shortTitle := strings.TrimSpace(req.ShortTitle)
	if req.ProgrammeID == uuid.Nil || !slugRegex.MatchString(slug) || len(title) < 2 || len(shortTitle) < 1 {
		return db.CreateTrackRow{}, ErrValidation
	}
	if _, err := s.queries.GetProgrammeByID(ctx, pgtype.UUID{Bytes: req.ProgrammeID, Valid: true}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.CreateTrackRow{}, ErrNotFound
		}
		return db.CreateTrackRow{}, err
	}
	tools := req.Tools
	if tools == nil {
		tools = []string{}
	}
	toolsJSON, _ := json.Marshal(tools)
	active := true
	if req.IsActive != nil {
		active = *req.IsActive
	}
	row, err := s.queries.CreateTrack(ctx, db.CreateTrackParams{
		ProgrammeID:     pgtype.UUID{Bytes: req.ProgrammeID, Valid: true},
		Slug:            slug,
		Badge:           strings.TrimSpace(req.Badge),
		Title:           title,
		ShortTitle:      shortTitle,
		Tagline:         strings.TrimSpace(req.Tagline),
		Description:     strings.TrimSpace(req.Description),
		Tools:           toolsJSON,
		CapstoneExample: strings.TrimSpace(req.CapstoneExample),
		DisplayOrder:    req.DisplayOrder,
		IsActive:        active,
	})
	if err != nil {
		return db.CreateTrackRow{}, mapPGError(err)
	}
	if strings.TrimSpace(req.AccentGradient) != "" || strings.TrimSpace(req.GlowColor) != "" {
		_, _ = s.pool.Exec(ctx, `UPDATE pmrg.tracks SET accent_gradient = $2, glow_color = $3 WHERE id = $1`,
			uuid.UUID(row.ID.Bytes), strings.TrimSpace(req.AccentGradient), strings.TrimSpace(req.GlowColor))
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "TRACK_CREATED", "track", uuid.UUID(row.ID.Bytes).String(), map[string]any{"slug": row.Slug})
	return row, nil
}

type UpdateTrackRequest struct {
	Badge           *string   `json:"badge"`
	Title           *string   `json:"title"`
	ShortTitle      *string   `json:"short_title"`
	Tagline         *string   `json:"tagline"`
	Description     *string   `json:"description"`
	Tools           *[]string `json:"tools"`
	CapstoneExample *string   `json:"capstone_example"`
	AccentGradient  *string   `json:"accent_gradient"`
	GlowColor       *string   `json:"glow_color"`
	DisplayOrder    *int32    `json:"display_order"`
	IsActive        *bool     `json:"is_active"`
}

func (s *Service) UpdateTrack(ctx context.Context, actor identity.AuthenticatedUser, id uuid.UUID, req UpdateTrackRequest, clientIP, userAgent, reqID string) (db.UpdateTrackRow, error) {
	existing, err := s.queries.GetTrackByID(ctx, pgtype.UUID{Bytes: id, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.UpdateTrackRow{}, ErrNotFound
		}
		return db.UpdateTrackRow{}, err
	}
	title := existing.Title
	if req.Title != nil {
		title = strings.TrimSpace(*req.Title)
		if len(title) < 2 {
			return db.UpdateTrackRow{}, ErrValidation
		}
	}
	shortTitle := existing.ShortTitle
	if req.ShortTitle != nil {
		shortTitle = strings.TrimSpace(*req.ShortTitle)
		if len(shortTitle) < 1 {
			return db.UpdateTrackRow{}, ErrValidation
		}
	}
	tagline := existing.Tagline
	if req.Tagline != nil {
		tagline = strings.TrimSpace(*req.Tagline)
	}
	desc := existing.Description
	if req.Description != nil {
		desc = strings.TrimSpace(*req.Description)
	}
	toolsJSON := existing.Tools
	if req.Tools != nil {
		t := *req.Tools
		if t == nil {
			t = []string{}
		}
		toolsJSON, _ = json.Marshal(t)
	}
	capstone := existing.CapstoneExample
	if req.CapstoneExample != nil {
		capstone = strings.TrimSpace(*req.CapstoneExample)
	}
	order := existing.DisplayOrder
	if req.DisplayOrder != nil {
		order = *req.DisplayOrder
	}
	active := existing.IsActive
	if req.IsActive != nil {
		active = *req.IsActive
	}
	row, err := s.queries.UpdateTrack(ctx, db.UpdateTrackParams{
		ID:              existing.ID,
		Title:           title,
		ShortTitle:      shortTitle,
		Tagline:         tagline,
		Description:     desc,
		Tools:           toolsJSON,
		CapstoneExample: capstone,
		DisplayOrder:    order,
		IsActive:        active,
	})
	if err != nil {
		return db.UpdateTrackRow{}, mapPGError(err)
	}
	if req.Badge != nil {
		_, _ = s.pool.Exec(ctx, `UPDATE pmrg.tracks SET badge = $2, updated_at = now() WHERE id = $1`, id, strings.TrimSpace(*req.Badge))
	}
	if req.AccentGradient != nil || req.GlowColor != nil {
		_, _ = s.pool.Exec(ctx, `
			UPDATE pmrg.tracks
			SET accent_gradient = COALESCE($2, accent_gradient),
			    glow_color = COALESCE($3, glow_color),
			    updated_at = now()
			WHERE id = $1`, id, req.AccentGradient, req.GlowColor)
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "TRACK_UPDATED", "track", id.String(), map[string]any{"is_active": active})
	return row, nil
}

func (s *Service) ListTracksByProgramme(ctx context.Context, programmeID uuid.UUID) ([]db.ListTracksByProgrammeRow, error) {
	return s.queries.ListTracksByProgramme(ctx, pgtype.UUID{Bytes: programmeID, Valid: true})
}

func mapPGError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			return ErrConflict
		case "23503", "23514":
			return ErrValidation
		}
	}
	return err
}
