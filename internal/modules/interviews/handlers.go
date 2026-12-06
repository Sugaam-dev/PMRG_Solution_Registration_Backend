package interviews

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/httpserver"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/middleware"
)

func RegisterRoutes(v1 chi.Router, svc *Service, idSvc *identity.Service, allowedOrigins []string) {
	csrf := identity.RequireCSRF(allowedOrigins)
	authMW := identity.RequireAuth(idSvc)

	// Candidate interview routes
	v1.Group(func(r chi.Router) {
		r.Use(authMW, csrf, identity.RequireRoles("student"))
		r.Get("/student/interviews/slots", handleListCandidateSlots(svc))
		r.Get("/student/interviews", handleGetCandidateInterviewStatus(svc))
		r.Post("/student/slots/book", handleCandidateBookSlot(svc))
	})

	// Authorized interviewer routes (mentor, hr, admin with aal2)
	v1.Group(func(r chi.Router) {
		r.Use(authMW, csrf, identity.RequireRoles("mentor", "hr", "admin"), identity.RequireMFA_AAL2)
		r.Get("/staff/interviews", handleListInterviewerBookings(svc))
		r.Post("/staff/interviews/{bookingId}/complete", handleCompleteInterview(svc))
		r.Post("/staff/interviews/{bookingId}/evaluation", handleSubmitEvaluation(svc))
	})

	// Admin & HR read routes (aal2)
	v1.Group(func(r chi.Router) {
		r.Use(authMW, identity.RequireRoles("admin", "hr"), identity.RequireMFA_AAL2)
		r.Get("/admin/interviews/days", handleListInterviewDays(svc))
		r.Get("/admin/interviews/slots", handleListAdminSlots(svc))
		r.Get("/admin/interviews/bookings", handleListAdminBookings(svc))
		r.Get("/admin/interviews/stats", handleGetSprintA3Stats(svc))
		r.Get("/admin/interviews/staff", handleListStaffForAssignment(svc))
		r.Get("/admin/enrollments/{enrollmentId}/interview", handleGetAdminEnrollmentInterview(svc))
	})

	// Admin-only mutation routes (aal2 + CSRF)
	v1.Group(func(r chi.Router) {
		r.Use(authMW, csrf, identity.RequireRoles("admin"), identity.RequireMFA_AAL2)
		r.Post("/admin/interviews/days", handleUpsertInterviewDay(svc))
		r.Delete("/admin/interviews/days/{dayId}", handleDeleteInterviewDay(svc))
		r.Post("/admin/interviews/slots", handleCreateInterviewSlot(svc))
		r.Post("/admin/interviews/slots/bulk", handleBulkCreateSlots(svc))
		r.Post("/admin/interviews/slots/cleanup", handleCleanupPastSlots(svc))
		r.Patch("/admin/interviews/slots/{slotId}", handleUpdateInterviewSlot(svc))
		r.Delete("/admin/interviews/slots/unbooked", handleDeleteAllUnbookedSlots(svc))
		r.Delete("/admin/interviews/slots/{slotId}", handleDeleteInterviewSlot(svc))
		r.Post("/admin/bookings/assign", handleAdminAssignSlot(svc))
		r.Post("/admin/bookings/{bookingId}/reschedule", handleAdminReschedule(svc))
		r.Post("/admin/bookings/{bookingId}/meeting-link", handleUpdateBookingMeetingLink(svc))
		r.Post("/admin/enrollments/{enrollmentId}/decision", handleMakeFinalSelection(svc))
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
		httpserver.WriteError(w, r, http.StatusForbidden, "FORBIDDEN", "Insufficient permissions", nil)
	case errors.Is(err, ErrInvalidMeetingURL):
		httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "INVALID_MEETING_URL", "Meeting URL must be HTTPS from an approved provider without credentials or private hosts", nil)
	case errors.Is(err, ErrValidation):
		httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid interview or selection payload", nil)
	case errors.Is(err, ErrApplicationNotSubmitted):
		httpserver.WriteError(w, r, http.StatusConflict, "APPLICATION_NOT_SUBMITTED", "A submitted application is required before scheduling an interview", nil)
	case errors.Is(err, ErrCohortMismatch):
		httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "COHORT_MISMATCH", "Interview slot does not belong to the candidate's batch", nil)
	case errors.Is(err, ErrSlotUnavailable):
		httpserver.WriteError(w, r, http.StatusConflict, "SLOT_CAPACITY_EXHAUSTED", "Interview slot is unavailable or already booked", nil)
	case errors.Is(err, ErrSlotOccupied):
		httpserver.WriteError(w, r, http.StatusConflict, "SLOT_OCCUPIED", "Occupied slot cannot be modified; use rescheduling instead", nil)
	case errors.Is(err, ErrSlotHasHistory):
		httpserver.WriteError(w, r, http.StatusConflict, "SLOT_HAS_HISTORY", "Slot cannot be deleted because it has an active booking or payment-linked candidate record", nil)
	case errors.Is(err, ErrBookingExists):
		httpserver.WriteError(w, r, http.StatusConflict, "BOOKING_ALREADY_EXISTS", "An active interview booking already exists for this application", nil)
	case errors.Is(err, ErrInterviewerConflict):
		httpserver.WriteError(w, r, http.StatusConflict, "INTERVIEWER_CONFLICT", "Selected interviewer already has an overlapping slot", nil)
	case errors.Is(err, ErrInvalidTransition):
		httpserver.WriteError(w, r, http.StatusConflict, "INVALID_STATE_TRANSITION", "Operation is not valid for the current interview lifecycle state", nil)
	case errors.Is(err, ErrEvaluationRequired):
		httpserver.WriteError(w, r, http.StatusConflict, "EVALUATION_REQUIRED", "A completed interview evaluation is required before final selection", nil)
	case errors.Is(err, ErrAlreadyEvaluated):
		httpserver.WriteError(w, r, http.StatusConflict, "ALREADY_EVALUATED", "Interview evaluation has already been recorded", nil)
	case errors.Is(err, ErrAlreadyDecided):
		httpserver.WriteError(w, r, http.StatusConflict, "SELECTION_ALREADY_DECIDED", "A different final selection decision has already been recorded", nil)
	case errors.Is(err, ErrCohortCapacityFull):
		httpserver.WriteError(w, r, http.StatusConflict, "COHORT_CAPACITY_EXHAUSTED", "Batch seat capacity is exhausted", nil)
	case errors.Is(err, ErrConflict):
		httpserver.WriteError(w, r, http.StatusConflict, "CONFLICT", "Conflicting interview resource", nil)
	default:
		if sLogger := slog.Default(); sLogger != nil {
			sLogger.Error("interview_internal_error", slog.String("request_id", middleware.GetRequestID(r.Context())), slog.String("error", err.Error()))
		}
		httpserver.WriteError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Interview operation failed", nil)
	}
}

func handleListCandidateSlots(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		slots, err := svc.ListAvailableSlotsForCandidate(r.Context(), actor)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"slots": slots})
	}
}

func handleGetCandidateInterviewStatus(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		res, err := svc.GetCandidateInterviewStatus(r.Context(), actor)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleCandidateBookSlot(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var req BookSlotRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		booking, err := svc.CandidateBookSlot(r.Context(), actor, req.SlotID, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, map[string]any{"booking": booking})
	}
}

func parsePagination(r *http.Request, defaultSize int32, maxSize ...int32) (int32, int32, error) {
	limit := int32(100)
	if len(maxSize) > 0 && maxSize[0] > 0 {
		limit = maxSize[0]
	}
	q := r.URL.Query()
	page := int32(1)
	if raw := strings.TrimSpace(q.Get("page")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 {
			return 0, 0, ErrValidation
		}
		page = int32(v)
	}
	pageSize := defaultSize
	if raw := strings.TrimSpace(q.Get("page_size")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || int32(v) > limit {
			return 0, 0, ErrValidation
		}
		pageSize = int32(v)
	}
	return page, pageSize, nil
}

func handleListInterviewerBookings(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var cohortID *uuid.UUID
		if raw := r.URL.Query().Get("cohort_id"); raw != "" {
			parsed, err := uuid.Parse(raw)
			if err != nil {
				httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid cohort_id", nil)
				return
			}
			cohortID = &parsed
		}
		page, pageSize, err := parsePagination(r, 20, 500)
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid page or page_size parameter (page >= 1, page_size 1..500)", nil)
			return
		}
		res, err := svc.ListInterviewBookingsPaged(r.Context(), actor, cohortID, r.URL.Query().Get("status"), r.URL.Query().Get("scope"), page, pageSize)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{
			"interviews": res.Bookings,
			"page":       res.Page,
			"page_size":  res.PageSize,
			"total":      res.Total,
		})
	}
}

func handleCompleteInterview(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		bookingID, err := uuid.Parse(chi.URLParam(r, "bookingId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid bookingId", nil)
			return
		}
		booking, err := svc.CompleteInterview(r.Context(), actor, bookingID, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"booking": booking})
	}
}

func handleSubmitEvaluation(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		bookingID, err := uuid.Parse(chi.URLParam(r, "bookingId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid bookingId", nil)
			return
		}
		var req SubmitEvaluationRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		ev, err := svc.SubmitEvaluation(r.Context(), actor, bookingID, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, map[string]any{"evaluation": ev})
	}
}

func handleListInterviewDays(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cohortID, err := uuid.Parse(r.URL.Query().Get("cohort_id"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Valid cohort_id query parameter required", nil)
			return
		}
		days, err := svc.ListInterviewDays(r.Context(), cohortID)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"days": days})
	}
}

func handleUpsertInterviewDay(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var req UpsertInterviewDayRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		day, err := svc.UpsertInterviewDay(r.Context(), actor, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, map[string]any{"day": day})
	}
}

func handleListAdminSlots(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var cohortID *uuid.UUID
		if raw := r.URL.Query().Get("cohort_id"); raw != "" {
			parsed, err := uuid.Parse(raw)
			if err != nil {
				httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid cohort_id", nil)
				return
			}
			cohortID = &parsed
		}
		var dayID *uuid.UUID
		if raw := r.URL.Query().Get("day_id"); raw != "" {
			parsed, err := uuid.Parse(raw)
			if err != nil {
				httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid day_id", nil)
				return
			}
			dayID = &parsed
		}
		page, pageSize, err := parsePagination(r, 20, 500)
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid page or page_size parameter (page >= 1, page_size 1..500)", nil)
			return
		}
		res, err := svc.ListAdminInterviewSlotsPaged(r.Context(), cohortID, dayID, r.URL.Query().Get("scope"), page, pageSize)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleCreateInterviewSlot(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var req CreateInterviewSlotRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		slot, err := svc.CreateInterviewSlot(r.Context(), actor, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, map[string]any{"slot": slot})
	}
}

func handleBulkCreateSlots(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var req BulkCreateSlotsRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		res, err := svc.BulkCreateInterviewSlots(r.Context(), actor, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, res)
	}
}

func handleUpdateInterviewSlot(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		slotID, err := uuid.Parse(chi.URLParam(r, "slotId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid slotId", nil)
			return
		}
		var req UpdateInterviewSlotRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		slot, err := svc.UpdateInterviewSlot(r.Context(), actor, slotID, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"slot": slot})
	}
}

func handleDeleteInterviewSlot(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		slotID, err := uuid.Parse(chi.URLParam(r, "slotId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid slotId", nil)
			return
		}
		if err := svc.DeleteUnbookedInterviewSlot(r.Context(), actor, slotID, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context())); err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true})
	}
}

func handleDeleteInterviewDay(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		dayID, err := uuid.Parse(chi.URLParam(r, "dayId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid dayId", nil)
			return
		}
		deletedSlots, dayDeleted, err := svc.DeleteUnbookedInterviewDay(r.Context(), actor, dayID, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{
			"deleted_slots": deletedSlots,
			"day_deleted":   dayDeleted,
		})
	}
}

func handleCleanupPastSlots(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var cohortID *uuid.UUID
		if raw := r.URL.Query().Get("cohort_id"); raw != "" {
			parsed, err := uuid.Parse(raw)
			if err != nil {
				httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid cohort_id", nil)
				return
			}
			cohortID = &parsed
		}
		res, err := svc.CleanupPastUnbookedSlots(r.Context(), &actor, cohortID, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleDeleteAllUnbookedSlots(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var cohortID, dayID *uuid.UUID
		if raw := r.URL.Query().Get("cohort_id"); raw != "" {
			parsed, err := uuid.Parse(raw)
			if err != nil {
				httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid cohort_id", nil)
				return
			}
			cohortID = &parsed
		}
		if raw := r.URL.Query().Get("day_id"); raw != "" {
			parsed, err := uuid.Parse(raw)
			if err != nil {
				httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid day_id", nil)
				return
			}
			dayID = &parsed
		}
		res, err := svc.DeleteAllUnbookedSlots(r.Context(), actor, cohortID, dayID, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleListAdminBookings(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var cohortID *uuid.UUID
		if raw := r.URL.Query().Get("cohort_id"); raw != "" {
			parsed, err := uuid.Parse(raw)
			if err != nil {
				httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid cohort_id", nil)
				return
			}
			cohortID = &parsed
		}
		page, pageSize, err := parsePagination(r, 20, 500)
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid page or page_size parameter (page >= 1, page_size 1..500)", nil)
			return
		}
		res, err := svc.ListInterviewBookingsPaged(r.Context(), actor, cohortID, r.URL.Query().Get("status"), r.URL.Query().Get("scope"), page, pageSize)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleAdminAssignSlot(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var req AdminAssignSlotRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		booking, err := svc.AdminAssignSlot(r.Context(), actor, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, map[string]any{"booking": booking})
	}
}

func handleAdminReschedule(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		bookingID, err := uuid.Parse(chi.URLParam(r, "bookingId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid bookingId", nil)
			return
		}
		var req AdminRescheduleRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		booking, err := svc.AdminRescheduleBooking(r.Context(), actor, bookingID, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"booking": booking})
	}
}

func handleUpdateBookingMeetingLink(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		bookingID, err := uuid.Parse(chi.URLParam(r, "bookingId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid bookingId", nil)
			return
		}
		var req UpdateMeetingLinkRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		booking, err := svc.UpdateBookingMeetingLink(r.Context(), actor, bookingID, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"booking": booking})
	}
}

func handleMakeFinalSelection(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		enrollmentID, err := uuid.Parse(chi.URLParam(r, "enrollmentId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid enrollmentId", nil)
			return
		}
		var req FinalSelectionRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		res, err := svc.MakeFinalSelectionDecision(r.Context(), actor, enrollmentID, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleGetAdminEnrollmentInterview(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		enrollmentID, err := uuid.Parse(chi.URLParam(r, "enrollmentId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid enrollmentId", nil)
			return
		}
		res, err := svc.GetAdminEnrollmentInterviewDetail(r.Context(), enrollmentID)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleGetSprintA3Stats(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		res, err := svc.GetAdminSprintA3Stats(r.Context())
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleListStaffForAssignment(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		staff, err := svc.ListStaffForAssignment(r.Context())
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"staff": staff})
	}
}
