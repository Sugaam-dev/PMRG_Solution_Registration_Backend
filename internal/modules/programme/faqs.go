package programme

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/httpserver"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/middleware"
)

type AdminFAQDTO struct {
	ID           uuid.UUID `json:"id"`
	CohortID     uuid.UUID `json:"cohort_id"`
	Question     string    `json:"question"`
	Answer       string    `json:"answer"`
	DisplayOrder int32     `json:"display_order"`
	IsPublished  bool      `json:"is_published"`
}

type CreateFAQRequest struct {
	CohortID     uuid.UUID `json:"cohort_id"`
	Question     string    `json:"question"`
	Answer       string    `json:"answer"`
	DisplayOrder int32     `json:"display_order"`
	IsPublished  *bool     `json:"is_published"`
}

type UpdateFAQRequest struct {
	Question     *string `json:"question"`
	Answer       *string `json:"answer"`
	DisplayOrder *int32  `json:"display_order"`
	IsPublished  *bool   `json:"is_published"`
}

func (s *Service) ListFAQs(ctx context.Context, cohortID *uuid.UUID) ([]AdminFAQDTO, error) {
	var rows pgx.Rows
	var err error
	if cohortID != nil && *cohortID != uuid.Nil {
		rows, err = s.pool.Query(ctx, `
			SELECT id, cohort_id, question, answer, display_order, is_published
			FROM pmrg.programme_faqs
			WHERE cohort_id = $1
			ORDER BY display_order ASC, created_at ASC`, *cohortID)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT id, cohort_id, question, answer, display_order, is_published
			FROM pmrg.programme_faqs
			ORDER BY display_order ASC, created_at ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]AdminFAQDTO, 0)
	for rows.Next() {
		var item AdminFAQDTO
		if err := rows.Scan(&item.ID, &item.CohortID, &item.Question, &item.Answer, &item.DisplayOrder, &item.IsPublished); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Service) CreateFAQ(ctx context.Context, actor identity.AuthenticatedUser, req CreateFAQRequest, clientIP, userAgent, reqID string) (AdminFAQDTO, error) {
	q := strings.TrimSpace(req.Question)
	a := strings.TrimSpace(req.Answer)
	if req.CohortID == uuid.Nil || len(q) < 3 || len(a) < 3 {
		return AdminFAQDTO{}, ErrValidation
	}
	if _, err := s.queries.GetCohortByID(ctx, pgtype.UUID{Bytes: req.CohortID, Valid: true}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AdminFAQDTO{}, ErrNotFound
		}
		return AdminFAQDTO{}, err
	}
	pub := true
	if req.IsPublished != nil {
		pub = *req.IsPublished
	}
	var item AdminFAQDTO
	err := s.pool.QueryRow(ctx, `
		INSERT INTO pmrg.programme_faqs (cohort_id, question, answer, display_order, is_published)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, cohort_id, question, answer, display_order, is_published`,
		req.CohortID, q, a, req.DisplayOrder, pub,
	).Scan(&item.ID, &item.CohortID, &item.Question, &item.Answer, &item.DisplayOrder, &item.IsPublished)
	if err != nil {
		return AdminFAQDTO{}, mapPGError(err)
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "FAQ_CREATED", "programme_faq", item.ID.String(), map[string]any{"cohort_id": item.CohortID.String()})
	return item, nil
}

func (s *Service) UpdateFAQ(ctx context.Context, actor identity.AuthenticatedUser, id uuid.UUID, req UpdateFAQRequest, clientIP, userAgent, reqID string) (AdminFAQDTO, error) {
	var existing AdminFAQDTO
	err := s.pool.QueryRow(ctx, `
		SELECT id, cohort_id, question, answer, display_order, is_published
		FROM pmrg.programme_faqs
		WHERE id = $1`, id,
	).Scan(&existing.ID, &existing.CohortID, &existing.Question, &existing.Answer, &existing.DisplayOrder, &existing.IsPublished)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AdminFAQDTO{}, ErrNotFound
		}
		return AdminFAQDTO{}, err
	}

	q := existing.Question
	if req.Question != nil {
		q = strings.TrimSpace(*req.Question)
		if len(q) < 3 {
			return AdminFAQDTO{}, ErrValidation
		}
	}
	a := existing.Answer
	if req.Answer != nil {
		a = strings.TrimSpace(*req.Answer)
		if len(a) < 3 {
			return AdminFAQDTO{}, ErrValidation
		}
	}
	order := existing.DisplayOrder
	if req.DisplayOrder != nil {
		order = *req.DisplayOrder
	}
	pub := existing.IsPublished
	if req.IsPublished != nil {
		pub = *req.IsPublished
	}

	var updated AdminFAQDTO
	err = s.pool.QueryRow(ctx, `
		UPDATE pmrg.programme_faqs
		SET question = $2, answer = $3, display_order = $4, is_published = $5, updated_at = now()
		WHERE id = $1
		RETURNING id, cohort_id, question, answer, display_order, is_published`,
		id, q, a, order, pub,
	).Scan(&updated.ID, &updated.CohortID, &updated.Question, &updated.Answer, &updated.DisplayOrder, &updated.IsPublished)
	if err != nil {
		return AdminFAQDTO{}, mapPGError(err)
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "FAQ_UPDATED", "programme_faq", id.String(), map[string]any{"is_published": pub})
	return updated, nil
}

func (s *Service) DeleteFAQ(ctx context.Context, actor identity.AuthenticatedUser, id uuid.UUID, clientIP, userAgent, reqID string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM pmrg.programme_faqs WHERE id = $1`, id)
	if err != nil {
		return mapPGError(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "FAQ_DELETED", "programme_faq", id.String(), nil)
	return nil
}

func handleListFAQs(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var cohortID *uuid.UUID
		if raw := strings.TrimSpace(r.URL.Query().Get("cohort_id")); raw != "" {
			parsed, err := uuid.Parse(raw)
			if err != nil {
				httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid cohort_id", nil)
				return
			}
			cohortID = &parsed
		}
		items, err := svc.ListFAQs(r.Context(), cohortID)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"faqs": items})
	}
}

func handleCreateFAQ(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var req CreateFAQRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		row, err := svc.CreateFAQ(r.Context(), actor, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, row)
	}
}

func handleUpdateFAQ(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		id, err := uuid.Parse(chi.URLParam(r, "faqId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid faqId", nil)
			return
		}
		var req UpdateFAQRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		row, err := svc.UpdateFAQ(r.Context(), actor, id, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, row)
	}
}

func handleDeleteFAQ(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		id, err := uuid.Parse(chi.URLParam(r, "faqId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid faqId", nil)
			return
		}
		if err := svc.DeleteFAQ(r.Context(), actor, id, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context())); err != nil {
			writeErr(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
