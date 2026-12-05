package documents

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

var (
	ErrNotFound            = errors.New("file not found")
	ErrForbidden           = errors.New("forbidden")
	ErrValidation          = errors.New("validation error")
	ErrFileTooLarge        = errors.New("file exceeds maximum allowed size")
	ErrInvalidFileType     = errors.New("unsupported or mismatched file type")
	ErrFileNotUploaded     = errors.New("file upload has not completed")
	ErrFileNotScannedClean = errors.New("file has not passed malware scanning")
	ErrFileInfected        = errors.New("file flagged as infected")
	ErrUploadExpired       = errors.New("upload window expired")
)

const eicarTestSignature = `X5O!P%@AP[4\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*`

type Scanner interface {
	ScanBytes(ctx context.Context, data []byte) (status string, detail string, err error)
}

// LocalTestScanner simulates malware scanning strictly for local/test environments.
type LocalTestScanner struct{}

func (LocalTestScanner) ScanBytes(_ context.Context, data []byte) (string, string, error) {
	if bytes.Contains(data, []byte(eicarTestSignature)) {
		return "infected", "EICAR test signature detected", nil
	}
	return "clean", "local_test scan passed", nil
}

type Service struct {
	queries       *db.Queries
	storage       StorageProvider
	scanner       Scanner
	idSvc         *identity.Service
	resumesBucket string
	appealsBucket string
}

func (s *Service) WithBuckets(resumesBucket, appealsBucket string) *Service {
	s.resumesBucket = strings.TrimSpace(resumesBucket)
	s.appealsBucket = strings.TrimSpace(appealsBucket)
	return s
}

func NewService(pool *pgxpool.Pool, storage StorageProvider, scanner Scanner, idSvc *identity.Service) *Service {
	return &Service{
		queries: db.New(pool),
		storage: storage,
		scanner: scanner,
		idSvc:   idSvc,
	}
}

type UploadInitRequest struct {
	Purpose   string `json:"purpose"`
	Filename  string `json:"filename"`
	MimeType  string `json:"mime_type"`
	SizeBytes int64  `json:"size_bytes"`
}

type UploadInitResponse struct {
	FileID          uuid.UUID `json:"file_id"`
	SignedUploadURL string    `json:"signed_upload_url"`
	Bucket          string    `json:"bucket"`
	ObjectKey       string    `json:"object_key"`
	ExpiresAt       time.Time `json:"expires_at"`
}

func validatePurposeAndLimits(purpose, filename, mimeType string, sizeBytes int64) (bucket, ext string, maxBytes int64, err error) {
	switch purpose {
	case "resume":
		bucket = "pmrg-resumes-private"
		maxBytes = 5 * 1024 * 1024 // 5 MB
	case "appeal_evidence":
		bucket = "pmrg-appeals-private"
		maxBytes = 10 * 1024 * 1024 // 10 MB
	default:
		return "", "", 0, ErrValidation
	}
	if sizeBytes <= 0 || sizeBytes > maxBytes {
		return "", "", 0, ErrFileTooLarge
	}
	base := filepath.Base(strings.TrimSpace(filename))
	if base == "" || base == "." || base == ".." || strings.ContainsAny(filename, `/\`) && strings.Contains(filename, "..") {
		return "", "", 0, ErrPathTraversal
	}
	ext = strings.ToLower(filepath.Ext(base))
	switch ext {
	case ".pdf":
		if mimeType != "application/pdf" {
			return "", "", 0, ErrInvalidFileType
		}
	case ".doc":
		if mimeType != "application/msword" {
			return "", "", 0, ErrInvalidFileType
		}
	case ".docx":
		if mimeType != "application/vnd.openxmlformats-officedocument.wordprocessingml.document" {
			return "", "", 0, ErrInvalidFileType
		}
	case ".png":
		if purpose == "resume" || mimeType != "image/png" {
			return "", "", 0, ErrInvalidFileType
		}
	case ".jpg", ".jpeg":
		if purpose == "resume" || mimeType != "image/jpeg" {
			return "", "", 0, ErrInvalidFileType
		}
	default:
		return "", "", 0, ErrInvalidFileType
	}
	return bucket, ext, maxBytes, nil
}

func detectAllowedMagicType(ext string, data []byte) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	switch ext {
	case ".pdf":
		if bytes.HasPrefix(data, []byte("%PDF-")) {
			return "application/pdf", true
		}
		return "", false
	case ".docx":
		if bytes.HasPrefix(data, []byte("PK\x03\x04")) {
			return "application/vnd.openxmlformats-officedocument.wordprocessingml.document", true
		}
		return "", false
	case ".doc":
		if bytes.HasPrefix(data, []byte{0xD0, 0xCF, 0x11, 0xE0}) {
			return "application/msword", true
		}
		return "", false
	case ".png":
		if http.DetectContentType(data) == "image/png" {
			return "image/png", true
		}
		return "", false
	case ".jpg", ".jpeg":
		if http.DetectContentType(data) == "image/jpeg" {
			return "image/jpeg", true
		}
		return "", false
	default:
		return "", false
	}
}

func (s *Service) InitiateUpload(ctx context.Context, actor identity.AuthenticatedUser, req UploadInitRequest, clientIP, userAgent, reqID string) (UploadInitResponse, error) {
	bucket, ext, _, err := validatePurposeAndLimits(req.Purpose, req.Filename, strings.TrimSpace(req.MimeType), req.SizeBytes)
	if err != nil {
		return UploadInitResponse{}, err
	}
	if req.Purpose == "resume" && s.resumesBucket != "" {
		bucket = s.resumesBucket
	} else if req.Purpose == "appeal_evidence" && s.appealsBucket != "" {
		bucket = s.appealsBucket
	}

	safeName := filepath.Base(strings.TrimSpace(req.Filename))
	objectKey := fmt.Sprintf("%s/%s%s", actor.UserID.String(), uuid.NewString(), ext)
	expiresAt := time.Now().UTC().Add(10 * time.Minute)

	row, err := s.queries.CreateStoredFile(ctx, db.CreateStoredFileParams{
		OwnerUserID:      pgtype.UUID{Bytes: actor.UserID, Valid: true},
		Bucket:           bucket,
		ObjectKey:        objectKey,
		Purpose:          req.Purpose,
		OriginalFilename: safeName,
		DeclaredMimeType: strings.TrimSpace(req.MimeType),
		SizeBytes:        req.SizeBytes,
		UploadExpiresAt:  pgtype.Timestamptz{Time: expiresAt, Valid: true},
	})
	if err != nil {
		return UploadInitResponse{}, err
	}

	fileID := uuid.UUID(row.ID.Bytes)
	signedURL, err := s.storage.CreateSignedUploadURL(ctx, bucket, objectKey, fileID.String(), 10*time.Minute)
	if err != nil {
		return UploadInitResponse{}, err
	}

	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "FILE_UPLOAD_INITIATED", "stored_file", fileID.String(), map[string]any{"purpose": req.Purpose, "size_bytes": req.SizeBytes})
	return UploadInitResponse{
		FileID:          fileID,
		SignedUploadURL: signedURL,
		Bucket:          bucket,
		ObjectKey:       objectKey,
		ExpiresAt:       expiresAt,
	}, nil
}

func (s *Service) CompleteUpload(ctx context.Context, actor identity.AuthenticatedUser, fileID uuid.UUID, clientIP, userAgent, reqID string) (db.MarkStoredFileUploadedRow, error) {
	fileRow, err := s.queries.GetStoredFileByID(ctx, pgtype.UUID{Bytes: fileID, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.MarkStoredFileUploadedRow{}, ErrNotFound
		}
		return db.MarkStoredFileUploadedRow{}, err
	}
	if uuid.UUID(fileRow.OwnerUserID.Bytes) != actor.UserID {
		return db.MarkStoredFileUploadedRow{}, ErrForbidden
	}
	if fileRow.UploadStatus != "initiated" {
		return db.MarkStoredFileUploadedRow{}, ErrValidation
	}
	if time.Now().UTC().After(fileRow.UploadExpiresAt.Time.UTC()) {
		return db.MarkStoredFileUploadedRow{}, ErrUploadExpired
	}

	data, err := s.storage.ReadObject(ctx, fileRow.Bucket, fileRow.ObjectKey, fileRow.SizeBytes)
	if err != nil {
		return db.MarkStoredFileUploadedRow{}, err
	}
	if int64(len(data)) == 0 || int64(len(data)) > fileRow.SizeBytes {
		return db.MarkStoredFileUploadedRow{}, ErrFileTooLarge
	}

	ext := strings.ToLower(filepath.Ext(fileRow.ObjectKey))
	detectedMIME, ok := detectAllowedMagicType(ext, data)
	if !ok {
		return db.MarkStoredFileUploadedRow{}, ErrInvalidFileType
	}

	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])

	updated, err := s.queries.MarkStoredFileUploaded(ctx, db.MarkStoredFileUploadedParams{
		ID:               fileRow.ID,
		DetectedMimeType: pgtype.Text{String: detectedMIME, Valid: true},
		Sha256Hex:        pgtype.Text{String: shaHex, Valid: true},
		OwnerUserID:      pgtype.UUID{Bytes: actor.UserID, Valid: true},
	})
	if err != nil {
		return db.MarkStoredFileUploadedRow{}, err
	}

	if s.scanner != nil {
		scanStatus, scanDetail, scanErr := s.scanner.ScanBytes(ctx, data)
		if scanErr != nil {
			scanStatus = "scan_failed"
			scanDetail = "scanner error"
		}
		scannedRow, err := s.queries.UpdateStoredFileScanResult(ctx, db.UpdateStoredFileScanResultParams{
			ID:         fileRow.ID,
			ScanStatus: scanStatus,
			ScanDetail: pgtype.Text{String: scanDetail, Valid: scanDetail != ""},
		})
		if err == nil {
			updated.ScanStatus = scannedRow.ScanStatus
			updated.ScanDetail = scannedRow.ScanDetail
			updated.ScannedAt = scannedRow.ScannedAt
		}
	}

	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "FILE_UPLOAD_COMPLETED", "stored_file", fileID.String(), map[string]any{"scan_status": updated.ScanStatus})
	return updated, nil
}

type FileMetadataDTO struct {
	FileID           uuid.UUID  `json:"file_id"`
	OwnerUserID      uuid.UUID  `json:"owner_user_id"`
	Purpose          string     `json:"purpose"`
	OriginalFilename string     `json:"original_filename"`
	DeclaredMimeType string     `json:"declared_mime_type"`
	DetectedMimeType *string    `json:"detected_mime_type,omitempty"`
	SizeBytes        int64      `json:"size_bytes"`
	SHA256Hex        *string    `json:"sha256_hex,omitempty"`
	UploadStatus     string     `json:"upload_status"`
	ScanStatus       string     `json:"scan_status"`
	ScanDetail       *string    `json:"scan_detail,omitempty"`
	UploadedAt       *time.Time `json:"uploaded_at,omitempty"`
	ScannedAt        *time.Time `json:"scanned_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
}

func (s *Service) GetMetadata(ctx context.Context, actor identity.AuthenticatedUser, fileID uuid.UUID, clientIP, userAgent, reqID string) (FileMetadataDTO, error) {
	fileRow, err := s.queries.GetStoredFileByID(ctx, pgtype.UUID{Bytes: fileID, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return FileMetadataDTO{}, ErrNotFound
		}
		return FileMetadataDTO{}, err
	}
	isOwner := uuid.UUID(fileRow.OwnerUserID.Bytes) == actor.UserID
	isPrivileged := (actor.HasRole("admin") || actor.HasRole("hr")) && actor.AAL == "aal2"
	if !isOwner && !isPrivileged {
		return FileMetadataDTO{}, ErrForbidden
	}

	dto := FileMetadataDTO{
		FileID:           uuid.UUID(fileRow.ID.Bytes),
		OwnerUserID:      uuid.UUID(fileRow.OwnerUserID.Bytes),
		Purpose:          fileRow.Purpose,
		OriginalFilename: fileRow.OriginalFilename,
		DeclaredMimeType: fileRow.DeclaredMimeType,
		SizeBytes:        fileRow.SizeBytes,
		UploadStatus:     fileRow.UploadStatus,
		ScanStatus:       fileRow.ScanStatus,
		CreatedAt:        fileRow.CreatedAt.Time.UTC(),
	}
	if fileRow.DetectedMimeType.Valid {
		v := fileRow.DetectedMimeType.String
		dto.DetectedMimeType = &v
	}
	if fileRow.Sha256Hex.Valid {
		v := fileRow.Sha256Hex.String
		dto.SHA256Hex = &v
	}
	if fileRow.ScanDetail.Valid {
		v := fileRow.ScanDetail.String
		dto.ScanDetail = &v
	}
	if fileRow.UploadedAt.Valid {
		t := fileRow.UploadedAt.Time.UTC()
		dto.UploadedAt = &t
	}
	if fileRow.ScannedAt.Valid {
		t := fileRow.ScannedAt.Time.UTC()
		dto.ScannedAt = &t
	}
	if isPrivileged && !isOwner {
		s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "FILE_METADATA_VIEWED", "stored_file", fileID.String(), nil)
	}
	return dto, nil
}

type DownloadURLResponse struct {
	DownloadURL string    `json:"download_url"`
	Filename    string    `json:"filename"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func (s *Service) GetDownloadURL(ctx context.Context, actor identity.AuthenticatedUser, fileID uuid.UUID, clientIP, userAgent, reqID string) (DownloadURLResponse, error) {
	fileRow, err := s.queries.GetStoredFileByID(ctx, pgtype.UUID{Bytes: fileID, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return DownloadURLResponse{}, ErrNotFound
		}
		return DownloadURLResponse{}, err
	}
	isOwner := uuid.UUID(fileRow.OwnerUserID.Bytes) == actor.UserID
	isPrivileged := (actor.HasRole("admin") || actor.HasRole("hr")) && actor.AAL == "aal2"
	if !isOwner && !isPrivileged {
		return DownloadURLResponse{}, ErrForbidden
	}
	if fileRow.UploadStatus != "uploaded" {
		return DownloadURLResponse{}, ErrFileNotUploaded
	}
	switch fileRow.ScanStatus {
	case "clean":
	case "infected":
		return DownloadURLResponse{}, ErrFileInfected
	default:
		return DownloadURLResponse{}, ErrFileNotScannedClean
	}

	ttl := 60 * time.Second
	signedURL, err := s.storage.CreateSignedDownloadURL(ctx, fileRow.Bucket, fileRow.ObjectKey, fileID.String(), ttl)
	if err != nil {
		return DownloadURLResponse{}, err
	}
	s.idSvc.WriteAudit(ctx, actor, reqID, clientIP, userAgent, "FILE_DOWNLOAD_SIGNED", "stored_file", fileID.String(), nil)
	return DownloadURLResponse{
		DownloadURL: signedURL,
		Filename:    fileRow.OriginalFilename,
		ExpiresAt:   time.Now().UTC().Add(ttl),
	}, nil
}

func (s *Service) HandleLocalUpload(ctx context.Context, local *LocalStorageProvider, fileID uuid.UUID, exp, sig string, data []byte) error {
	if err := local.VerifyToken("upload", fileID.String(), exp, sig); err != nil {
		return err
	}
	fileRow, err := s.queries.GetStoredFileByID(ctx, pgtype.UUID{Bytes: fileID, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if fileRow.UploadStatus != "initiated" || int64(len(data)) == 0 || int64(len(data)) > fileRow.SizeBytes {
		return ErrValidation
	}
	return local.WriteObject(fileRow.Bucket, fileRow.ObjectKey, data)
}

func (s *Service) HandleLocalDownload(ctx context.Context, local *LocalStorageProvider, fileID uuid.UUID, exp, sig string) (db.GetStoredFileByIDRow, []byte, error) {
	if err := local.VerifyToken("download", fileID.String(), exp, sig); err != nil {
		return db.GetStoredFileByIDRow{}, nil, err
	}
	fileRow, err := s.queries.GetStoredFileByID(ctx, pgtype.UUID{Bytes: fileID, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.GetStoredFileByIDRow{}, nil, ErrNotFound
		}
		return db.GetStoredFileByIDRow{}, nil, err
	}
	if fileRow.UploadStatus != "uploaded" || fileRow.ScanStatus != "clean" {
		return db.GetStoredFileByIDRow{}, nil, ErrFileNotScannedClean
	}
	data, err := local.ReadObject(ctx, fileRow.Bucket, fileRow.ObjectKey, fileRow.SizeBytes)
	return fileRow, data, err
}
