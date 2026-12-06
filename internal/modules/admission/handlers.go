package admission

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/httpserver"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/middleware"
)

func RegisterRoutes(v1 chi.Router, svc *Service, idSvc *identity.Service, allowedOrigins []string) {
	csrf := identity.RequireCSRF(allowedOrigins)
	authMW := identity.RequireAuth(idSvc)

	v1.Route("/student", func(r chi.Router) {
		r.Use(authMW, csrf, identity.RequireRoles("student"))
		r.Get("/profile", handleGetProfile(svc))
		r.Put("/profile", handleUpsertProfile(svc))
		r.Patch("/profile", handleUpsertProfile(svc))
		r.Get("/registration", handleGetRegistration(svc))
		r.Get("/applications", handleListApplications(svc))
		r.Post("/applications", handleCreateApplication(svc))
		r.Get("/applications/{applicationId}", handleGetApplication(svc))
		r.Patch("/applications/{applicationId}", handleUpdateApplication(svc))
		r.Post("/applications/{applicationId}/submit", handleSubmitApplication(svc))
	})

	v1.Route("/admin/students", func(r chi.Router) {
		r.Use(authMW, csrf, identity.RequireRoles("admin", "hr"), identity.RequireMFA_AAL2)
		r.Get("/", handleAdminListStudents(svc))
		r.Get("/stats", handleAdminStudentStats(svc))
		r.Get("/{enrollmentId}", handleAdminGetStudentDetail(svc))
	})

	v1.Route("/admin/candidates", func(r chi.Router) {
		r.Use(authMW, csrf, identity.RequireRoles("admin", "hr"), identity.RequireMFA_AAL2)
		r.Get("/{userId}", handleAdminGetCandidateDetail(svc))
		r.With(identity.RequireRoles("admin")).Delete("/{userId}", handleAdminDeleteCandidate(svc))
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
	case errors.Is(err, ErrForbidden):
		httpserver.WriteError(w, r, http.StatusForbidden, "FORBIDDEN", "Access denied", nil)
	case errors.Is(err, ErrConflict):
		httpserver.WriteError(w, r, http.StatusConflict, "CONFLICT", "Duplicate application for this batch", nil)
	case errors.Is(err, ErrApplicationImmutable):
		httpserver.WriteError(w, r, http.StatusConflict, "APPLICATION_NOT_EDITABLE", "Submitted application cannot be modified", nil)
	case errors.Is(err, ErrProgrammeNotOpen):
		httpserver.WriteError(w, r, http.StatusConflict, "PROGRAMME_NOT_OPEN", "Programme or batch is not open for registration", nil)
	case errors.Is(err, ErrConfigIncomplete):
		httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "PROGRAMME_CONFIG_INCOMPLETE", "Programme track-selection limit is not configured", nil)
	case errors.Is(err, ErrTrackLimitExceeded):
		httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "TRACK_LIMIT_EXCEEDED", "Selected tracks exceed configured maximum", nil)
	case errors.Is(err, ErrDuplicateTracks):
		httpserver.WriteError(w, r, http.StatusBadRequest, "DUPLICATE_TRACKS", "Duplicate track selections are not allowed", nil)
	case errors.Is(err, ErrInvalidTrack):
		httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_TRACK", "Selected track is inactive or does not belong to programme", nil)
	case errors.Is(err, ErrProfileRequired):
		httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "PROFILE_REQUIRED", "Complete candidate profile before creating or submitting an application", nil)
	case errors.Is(err, ErrDocumentRequiredClean):
		httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "DOCUMENT_REQUIRED", "A scanned-clean resume document is required before submission", nil)
	case errors.Is(err, identity.ErrUnderageCandidate):
		httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "AGE_ELIGIBILITY_FAILED", "Candidates must be at least 18 years old", nil)
	case errors.Is(err, identity.ErrInvalidBirthDate), errors.Is(err, ErrValidation):
		httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid request payload", nil)
	default:
		if sLogger := slog.Default(); sLogger != nil {
			sLogger.Error("admission_internal_error", slog.String("request_id", middleware.GetRequestID(r.Context())), slog.String("error", err.Error()))
		}
		httpserver.WriteError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Operation failed", nil)
	}
}

func handleGetProfile(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		row, err := svc.GetProfile(r.Context(), actor)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, row)
	}
}

func handleUpsertProfile(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var req UpsertProfileRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		row, err := svc.UpsertProfile(r.Context(), actor, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, row)
	}
}

func handleGetRegistration(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		res, err := svc.GetCandidateRegistration(r.Context(), actor)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleListApplications(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		items, err := svc.ListApplications(r.Context(), actor)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"applications": items})
	}
}

func handleCreateApplication(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var req CreateApplicationRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		res, err := svc.CreateApplication(r.Context(), actor, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, res)
	}
}

func handleGetApplication(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		appID, err := uuid.Parse(chi.URLParam(r, "applicationId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid applicationId", nil)
			return
		}
		res, err := svc.GetApplication(r.Context(), actor, appID)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleUpdateApplication(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		appID, err := uuid.Parse(chi.URLParam(r, "applicationId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid applicationId", nil)
			return
		}
		var req UpdateApplicationRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		res, err := svc.UpdateApplication(r.Context(), actor, appID, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleSubmitApplication(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		appID, err := uuid.Parse(chi.URLParam(r, "applicationId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid applicationId", nil)
			return
		}
		res, err := svc.SubmitApplication(r.Context(), actor, appID, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func parseDateQueryParam(raw string, isUpperBound bool) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if len(raw) == 10 {
		t, err := time.Parse("2006-01-02", raw)
		if err != nil {
			return nil, ErrValidation
		}
		utc := t.UTC()
		if isUpperBound {
			utc = utc.Add(24 * time.Hour)
		}
		return &utc, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, ErrValidation
	}
	utc := t.UTC()
	if isUpperBound {
		utc = utc.Add(time.Microsecond)
	}
	return &utc, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func handleAdminListStudents(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid query parameters", nil)
			return
		}
		var page, pageSize int32
		if rawPage := strings.TrimSpace(q.Get("page")); rawPage != "" {
			v, err := strconv.Atoi(rawPage)
			if err != nil || v < 1 {
				httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid page parameter", nil)
				return
			}
			page = int32(v)
		}
		if rawSize := strings.TrimSpace(q.Get("page_size")); rawSize != "" {
			v, err := strconv.Atoi(rawSize)
			if err != nil || v < 1 || v > 100 {
				httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid page_size parameter (must be 1..100)", nil)
				return
			}
			pageSize = int32(v)
		}
		regFrom, err := parseDateQueryParam(q.Get("registered_from"), false)
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid registered_from date", nil)
			return
		}
		regTo, err := parseDateQueryParam(q.Get("registered_to"), true)
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid registered_to date", nil)
			return
		}

		filter := AdminListStudentsFilter{
			Search:            q.Get("search"),
			Programme:         firstNonEmpty(q.Get("programme_id"), q.Get("programme")),
			Cohort:            firstNonEmpty(q.Get("cohort_id"), q.Get("cohort")),
			Track:             firstNonEmpty(q.Get("track_id"), q.Get("track")),
			ApplicationStatus: q.Get("application_status"),
			OnboardingStage:   firstNonEmpty(q.Get("stage"), q.Get("onboarding_stage")),
			DocumentStatus:    q.Get("document_status"),
			RegisteredFrom:    regFrom,
			RegisteredTo:      regTo,
			SortBy:            q.Get("sort_by"),
			SortOrder:         q.Get("sort_order"),
			Page:              page,
			PageSize:          pageSize,
		}
		res, err := svc.AdminListStudents(r.Context(), filter)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleAdminStudentStats(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid query parameters", nil)
			return
		}
		regFrom, err := parseDateQueryParam(q.Get("registered_from"), false)
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid registered_from date", nil)
			return
		}
		regTo, err := parseDateQueryParam(q.Get("registered_to"), true)
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid registered_to date", nil)
			return
		}
		res, err := svc.AdminGetRegistrationStats(r.Context(), AdminStatsFilter{
			Programme:      firstNonEmpty(q.Get("programme_id"), q.Get("programme")),
			Cohort:         firstNonEmpty(q.Get("cohort_id"), q.Get("cohort")),
			RegisteredFrom: regFrom,
			RegisteredTo:   regTo,
		})
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleAdminGetStudentDetail(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		enrID, err := uuid.Parse(chi.URLParam(r, "enrollmentId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid enrollmentId", nil)
			return
		}
		res, err := svc.AdminGetStudentDetail(r.Context(), actor, enrID, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleAdminGetCandidateDetail(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		userID, err := uuid.Parse(chi.URLParam(r, "userId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid userId", nil)
			return
		}
		res, err := svc.AdminGetCandidateDetail(r.Context(), actor, userID, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleAdminDeleteCandidate(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		userID, err := uuid.Parse(chi.URLParam(r, "userId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid userId", nil)
			return
		}
		if err := svc.AdminDeleteCandidate(r.Context(), actor, userID, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context())); err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "user_id": userID})
	}
}
