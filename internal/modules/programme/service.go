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
	queries *db.Queries
	idSvc   *identity.Service
}

func NewService(pool *pgxpool.Pool, idSvc *identity.Service) *Service {
	return &Service{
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
	DisplayOrder    int32     `json:"display_order"`
}

type PublicCohortDTO struct {
	ID               uuid.UUID `json:"id"`
	Code             string    `json:"code"`
	Name             string    `json:"name"`
	Status           string    `json:"status"`
	RegistrationOpen bool      `json:"registration_open"`
	DurationMonths   int16     `json:"duration_months"`
}

type PublicFAQDTO struct {
	ID           uuid.UUID `json:"id"`
	Question     string    `json:"question"`
	Answer       string    `json:"answer"`
	DisplayOrder int32     `json:"display_order"`
}

type PublicProgrammeDTO struct {
	ID                  uuid.UUID         `json:"id"`
	Code                string            `json:"code"`
	Name                string            `json:"name"`
	Description         string            `json:"description"`
	MaxTracksSelectable *int32            `json:"max_tracks_selectable"`
	Cohorts             []PublicCohortDTO `json:"cohorts"`
	Tracks              []PublicTrackDTO  `json:"tracks"`
	FAQs                []PublicFAQDTO    `json:"faqs"`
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
			cDTOs = append(cDTOs, PublicCohortDTO{
				ID:               uuid.UUID(c.ID.Bytes),
				Code:             c.Code,
				Name:             c.Name,
				Status:           c.Status,
				RegistrationOpen: c.RegistrationOpen,
				DurationMonths:   c.DurationMonths,
			})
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
				DisplayOrder:    t.DisplayOrder,
			})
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
			ID:                  uuid.UUID(p.ID.Bytes),
			Code:                p.Code,
			Name:                p.Name,
			Description:         p.Description,
			MaxTracksSelectable: maxTracks,
			Cohorts:             cDTOs,
			Tracks:              tDTOs,
			FAQs:                faqDTOs,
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

type CreateCohortRequest struct {
	ProgrammeID              uuid.UUID `json:"programme_id"`
	Code                     string    `json:"code"`
	Name                     string    `json:"name"`
	Status                   string    `json:"status"`
	RegistrationOpen         bool      `json:"registration_open"`
	MaxSeats                 int32     `json:"max_seats"`
	DurationMonths           int16     `json:"duration_months"`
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

func (s *Service) CreateCohort(ctx context.Context, actor identity.AuthenticatedUser, req CreateCohortRequest, clientIP, userAgent, reqID string) (db.CreateCohortRow, error) {
	code := strings.ToLower(strings.TrimSpace(req.Code))
	name := strings.TrimSpace(req.Name)
	status := strings.TrimSpace(req.Status)
	if status == "" {
		status = "draft"
	}
	if !slugRegex.MatchString(code) || len(name) < 2 || req.MaxSeats <= 0 || req.ProgrammeID == uuid.Nil {
		return db.CreateCohortRow{}, ErrValidation
	}
	switch status {
	case "draft", "open", "closed", "active", "completed":
	default:
		return db.CreateCohortRow{}, ErrValidation
	}
	dur := req.DurationMonths
	if dur == 0 {
		dur = 6
	}
	if dur < 1 || dur > 24 {
		return db.CreateCohortRow{}, ErrValidation
	}
	slotDur := int16(30)
	if req.SlotDurationMinutes != nil {
		if !isAllowedSlotDuration(*req.SlotDurationMinutes) {
			return db.CreateCohortRow{}, ErrValidation
		}
		slotDur = *req.SlotDurationMinutes
	}
	var resDur pgtype.Int4
	if req.ReservationDurationHours != nil {
		if *req.ReservationDurationHours <= 0 {
			return db.CreateCohortRow{}, ErrValidation
		}
		resDur = pgtype.Int4{Int32: *req.ReservationDurationHours, Valid: true}
	}
	if _, err := s.queries.GetProgrammeByID(ctx, pgtype.UUID{Bytes: req.ProgrammeID, Valid: true}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.CreateCohortRow{}, ErrNotFound
		}
		return db.CreateCohortRow{}, err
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
		return db.CreateCohortRow{}, mapPGError(err)
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "COHORT_CREATED", "cohort", uuid.UUID(row.ID.Bytes).String(), map[string]any{"code": row.Code, "max_seats": row.MaxSeats, "registration_open": row.RegistrationOpen, "slot_duration_minutes": row.SlotDurationMinutes})
	return row, nil
}

type UpdateCohortRequest struct {
	Name                     *string `json:"name"`
	Status                   *string `json:"status"`
	RegistrationOpen         *bool   `json:"registration_open"`
	MaxSeats                 *int32  `json:"max_seats"`
	DurationMonths           *int16  `json:"duration_months"`
	SlotDurationMinutes      *int16  `json:"slot_duration_minutes"`
	ReservationDurationHours *int32  `json:"reservation_duration_hours"`
}

func (s *Service) UpdateCohort(ctx context.Context, actor identity.AuthenticatedUser, id uuid.UUID, req UpdateCohortRequest, clientIP, userAgent, reqID string) (db.UpdateCohortRow, error) {
	existing, err := s.queries.GetCohortByID(ctx, pgtype.UUID{Bytes: id, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.UpdateCohortRow{}, ErrNotFound
		}
		return db.UpdateCohortRow{}, err
	}
	name := existing.Name
	if req.Name != nil {
		name = strings.TrimSpace(*req.Name)
		if len(name) < 2 {
			return db.UpdateCohortRow{}, ErrValidation
		}
	}
	status := existing.Status
	if req.Status != nil {
		status = strings.TrimSpace(*req.Status)
		switch status {
		case "draft", "open", "closed", "active", "completed":
		default:
			return db.UpdateCohortRow{}, ErrValidation
		}
	}
	regOpen := existing.RegistrationOpen
	if req.RegistrationOpen != nil {
		regOpen = *req.RegistrationOpen
	}
	maxSeats := existing.MaxSeats
	if req.MaxSeats != nil {
		if *req.MaxSeats <= 0 || *req.MaxSeats < existing.ReservedSeats+existing.ConfirmedSeats {
			return db.UpdateCohortRow{}, ErrValidation
		}
		maxSeats = *req.MaxSeats
	}
	dur := existing.DurationMonths
	if req.DurationMonths != nil {
		if *req.DurationMonths < 1 || *req.DurationMonths > 24 {
			return db.UpdateCohortRow{}, ErrValidation
		}
		dur = *req.DurationMonths
	}

	slotDur := existing.SlotDurationMinutes
	if req.SlotDurationMinutes != nil {
		if !isAllowedSlotDuration(*req.SlotDurationMinutes) {
			return db.UpdateCohortRow{}, ErrValidation
		}
		slotDur = *req.SlotDurationMinutes
	}
	resDur := existing.ReservationDurationHours
	if req.ReservationDurationHours != nil {
		if *req.ReservationDurationHours <= 0 {
			return db.UpdateCohortRow{}, ErrValidation
		}
		resDur = pgtype.Int4{Int32: *req.ReservationDurationHours, Valid: true}
	}

	row, err := s.queries.UpdateCohort(ctx, db.UpdateCohortParams{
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
		return db.UpdateCohortRow{}, mapPGError(err)
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "COHORT_UPDATED", "cohort", id.String(), map[string]any{"status": status, "registration_open": regOpen, "max_seats": maxSeats, "slot_duration_minutes": slotDur, "reservation_duration_hours": req.ReservationDurationHours})
	return row, nil
}

func (s *Service) ListCohorts(ctx context.Context) ([]db.ListCohortsRow, error) {
	return s.queries.ListCohorts(ctx)
}

func (s *Service) GetCohort(ctx context.Context, id uuid.UUID) (db.GetCohortByIDRow, error) {
	row, err := s.queries.GetCohortByID(ctx, pgtype.UUID{Bytes: id, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.GetCohortByIDRow{}, ErrNotFound
		}
		return db.GetCohortByIDRow{}, err
	}
	return row, nil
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
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "TRACK_CREATED", "track", uuid.UUID(row.ID.Bytes).String(), map[string]any{"slug": row.Slug})
	return row, nil
}

type UpdateTrackRequest struct {
	Title        *string `json:"title"`
	ShortTitle   *string `json:"short_title"`
	DisplayOrder *int32  `json:"display_order"`
	IsActive     *bool   `json:"is_active"`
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
		Tagline:         existing.Tagline,
		Description:     existing.Description,
		Tools:           existing.Tools,
		CapstoneExample: existing.CapstoneExample,
		DisplayOrder:    order,
		IsActive:        active,
	})
	if err != nil {
		return db.UpdateTrackRow{}, mapPGError(err)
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
