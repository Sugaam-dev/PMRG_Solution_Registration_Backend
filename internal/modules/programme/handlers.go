package programme

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/httpserver"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/middleware"
)

func RegisterRoutes(v1 chi.Router, svc *Service, idSvc *identity.Service, allowedOrigins []string) {
	v1.Get("/public/programme", handleGetPublicProgramme(svc))

	csrf := identity.RequireCSRF(allowedOrigins)
	authMW := identity.RequireAuth(idSvc)

	v1.Route("/admin/programmes", func(r chi.Router) {
		r.Use(authMW, csrf, identity.RequireRoles("admin"), identity.RequireMFA_AAL2)
		r.Get("/", handleListProgrammes(svc))
		r.Post("/", handleCreateProgramme(svc))
		r.Patch("/{programmeId}", handleUpdateProgramme(svc))
	})

	v1.Route("/admin/cohorts", func(r chi.Router) {
		r.Use(authMW, csrf, identity.RequireRoles("admin"), identity.RequireMFA_AAL2)
		r.Get("/", handleListCohorts(svc))
		r.Post("/", handleCreateCohort(svc))
		r.Get("/{cohortId}", handleGetCohort(svc))
		r.Patch("/{cohortId}", handleUpdateCohort(svc))
	})

	v1.Route("/admin/tracks", func(r chi.Router) {
		r.Use(authMW, csrf, identity.RequireRoles("admin"), identity.RequireMFA_AAL2)
		r.Get("/", handleListTracks(svc))
		r.Post("/", handleCreateTrack(svc))
		r.Patch("/{trackId}", handleUpdateTrack(svc))
	})

	v1.Route("/admin/faqs", func(r chi.Router) {
		r.Use(authMW, csrf, identity.RequireRoles("admin"), identity.RequireMFA_AAL2)
		r.Get("/", handleListFAQs(svc))
		r.Post("/", handleCreateFAQ(svc))
		r.Patch("/{faqId}", handleUpdateFAQ(svc))
		r.Delete("/{faqId}", handleDeleteFAQ(svc))
	})
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func writeErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		httpserver.WriteError(w, r, http.StatusNotFound, "NOT_FOUND", "Resource not found", nil)
	case errors.Is(err, ErrConflict):
		httpserver.WriteError(w, r, http.StatusConflict, "CONFLICT", "Resource already exists", nil)
	case errors.Is(err, ErrValidation):
		httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid programme, cohort, or track payload", nil)
	default:
		httpserver.WriteError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Operation failed", nil)
	}
}

func handleGetPublicProgramme(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		res, err := svc.GetPublicProgramme(r.Context())
		if err != nil {
			httpserver.WriteError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Failed to load programme", nil)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleListProgrammes(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		items, err := svc.ListProgrammes(r.Context())
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"programmes": items})
	}
}

func handleCreateProgramme(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var req CreateProgrammeRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		row, err := svc.CreateProgramme(r.Context(), actor, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, row)
	}
}

func handleUpdateProgramme(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		id, err := uuid.Parse(chi.URLParam(r, "programmeId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid programmeId", nil)
			return
		}
		var req UpdateProgrammeRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		row, err := svc.UpdateProgramme(r.Context(), actor, id, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, row)
	}
}

func handleListCohorts(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		items, err := svc.ListCohorts(r.Context())
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"cohorts": items})
	}
}

func handleCreateCohort(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var req CreateCohortRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		row, err := svc.CreateCohort(r.Context(), actor, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, row)
	}
}

func handleGetCohort(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "cohortId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid cohortId", nil)
			return
		}
		row, err := svc.GetCohort(r.Context(), id)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, row)
	}
}

func handleUpdateCohort(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		id, err := uuid.Parse(chi.URLParam(r, "cohortId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid cohortId", nil)
			return
		}
		var req UpdateCohortRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		row, err := svc.UpdateCohort(r.Context(), actor, id, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, row)
	}
}

func handleListTracks(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pid, err := uuid.Parse(r.URL.Query().Get("programme_id"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Valid programme_id query parameter is required", nil)
			return
		}
		items, err := svc.ListTracksByProgramme(r.Context(), pid)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"tracks": items})
	}
}

func handleCreateTrack(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var req CreateTrackRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		row, err := svc.CreateTrack(r.Context(), actor, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, row)
	}
}

func handleUpdateTrack(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		id, err := uuid.Parse(chi.URLParam(r, "trackId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid trackId", nil)
			return
		}
		var req UpdateTrackRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		row, err := svc.UpdateTrack(r.Context(), actor, id, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, row)
	}
}
