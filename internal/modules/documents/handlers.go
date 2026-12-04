package documents

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/httpserver"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/middleware"
)

func RegisterRoutes(v1 chi.Router, svc *Service, idSvc *identity.Service, allowedOrigins []string) {
	csrf := identity.RequireCSRF(allowedOrigins)
	authMW := identity.RequireAuth(idSvc)

	v1.Route("/files", func(r chi.Router) {
		r.Group(func(authed chi.Router) {
			authed.Use(authMW, csrf)
			authed.Post("/upload-init", handleUploadInit(svc))
			authed.Post("/{fileId}/complete", handleCompleteUpload(svc))
			authed.Get("/{fileId}/metadata", handleGetMetadata(svc))
			authed.Get("/{fileId}/download-url", handleDownloadURL(svc))
		})

		if local, ok := svc.storage.(*LocalStorageProvider); ok {
			r.Put("/local-upload/{fileId}", handleLocalUpload(svc, local))
			r.Get("/local-download/{fileId}", handleLocalDownload(svc, local))
		}
	})
}

func writeErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrObjectNotFound):
		httpserver.WriteError(w, r, http.StatusNotFound, "NOT_FOUND", "File not found", nil)
	case errors.Is(err, ErrForbidden), errors.Is(err, ErrInvalidSignedToken):
		httpserver.WriteError(w, r, http.StatusForbidden, "FORBIDDEN", "Access denied", nil)
	case errors.Is(err, ErrFileInfected):
		httpserver.WriteError(w, r, http.StatusForbidden, "FILE_INFECTED", "File failed malware scan", nil)
	case errors.Is(err, ErrFileNotUploaded):
		httpserver.WriteError(w, r, http.StatusConflict, "FILE_NOT_UPLOADED", "File upload is incomplete", nil)
	case errors.Is(err, ErrFileNotScannedClean):
		httpserver.WriteError(w, r, http.StatusConflict, "FILE_NOT_SCANNED_CLEAN", "File is quarantined pending clean malware scan", nil)
	case errors.Is(err, ErrFileTooLarge):
		httpserver.WriteError(w, r, http.StatusBadRequest, "FILE_TOO_LARGE", "File size exceeds allowed limit", nil)
	case errors.Is(err, ErrInvalidFileType):
		httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_FILE_TYPE", "Unsupported or mismatched file type", nil)
	case errors.Is(err, ErrPathTraversal), errors.Is(err, ErrValidation), errors.Is(err, ErrUploadExpired):
		httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid file upload request", nil)
	default:
		httpserver.WriteError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Document operation failed", nil)
	}
}

func handleUploadInit(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		var req UploadInitRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON payload", nil)
			return
		}
		res, err := svc.InitiateUpload(r.Context(), actor, req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, res)
	}
}

func handleCompleteUpload(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		fileID, err := uuid.Parse(chi.URLParam(r, "fileId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid fileId", nil)
			return
		}
		res, err := svc.CompleteUpload(r.Context(), actor, fileID, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusAccepted, res)
	}
}

func handleGetMetadata(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		fileID, err := uuid.Parse(chi.URLParam(r, "fileId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid fileId", nil)
			return
		}
		res, err := svc.GetMetadata(r.Context(), actor, fileID, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleDownloadURL(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := identity.GetAuthenticatedUser(r.Context())
		fileID, err := uuid.Parse(chi.URLParam(r, "fileId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid fileId", nil)
			return
		}
		res, err := svc.GetDownloadURL(r.Context(), actor, fileID, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, res)
	}
}

func handleLocalUpload(svc *Service, local *LocalStorageProvider) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		fileID, err := uuid.Parse(chi.URLParam(r, "fileId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid fileId", nil)
			return
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 10*1024*1024+1))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_BODY", "Failed to read upload body", nil)
			return
		}
		if err := svc.HandleLocalUpload(r.Context(), local, fileID, r.URL.Query().Get("expires"), r.URL.Query().Get("sig"), data); err != nil {
			writeErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"uploaded": true})
	}
}

func handleLocalDownload(svc *Service, local *LocalStorageProvider) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		fileID, err := uuid.Parse(chi.URLParam(r, "fileId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_ID", "Invalid fileId", nil)
			return
		}
		row, data, err := svc.HandleLocalDownload(r.Context(), local, fileID, r.URL.Query().Get("expires"), r.URL.Query().Get("sig"))
		if err != nil {
			writeErr(w, r, err)
			return
		}
		ct := row.DeclaredMimeType
		if row.DetectedMimeType.Valid && row.DetectedMimeType.String != "" {
			ct = row.DetectedMimeType.String
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Disposition", "attachment; filename=\""+row.OriginalFilename+"\"")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}
}
