-- name: CreateStoredFile :one
INSERT INTO pmrg.stored_files (
    owner_user_id, bucket, object_key, purpose, original_filename, declared_mime_type, size_bytes, upload_expires_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8
)
RETURNING id, owner_user_id, bucket, object_key, purpose, original_filename, declared_mime_type, detected_mime_type, size_bytes, sha256_hex, upload_status, scan_status, scan_detail, upload_expires_at, uploaded_at, scanned_at, created_at;

-- name: GetStoredFileByID :one
SELECT id, owner_user_id, bucket, object_key, purpose, original_filename, declared_mime_type, detected_mime_type, size_bytes, sha256_hex, upload_status, scan_status, scan_detail, upload_expires_at, uploaded_at, scanned_at, deleted_at, created_at
FROM pmrg.stored_files
WHERE id = $1
  AND deleted_at IS NULL;

-- name: MarkStoredFileUploaded :one
UPDATE pmrg.stored_files
SET upload_status = 'uploaded',
    detected_mime_type = $2,
    sha256_hex = $3,
    uploaded_at = now()
WHERE id = $1
  AND owner_user_id = $4
  AND upload_status = 'initiated'
  AND deleted_at IS NULL
RETURNING id, owner_user_id, bucket, object_key, purpose, original_filename, declared_mime_type, detected_mime_type, size_bytes, sha256_hex, upload_status, scan_status, scan_detail, upload_expires_at, uploaded_at, scanned_at, created_at;

-- name: UpdateStoredFileScanResult :one
UPDATE pmrg.stored_files
SET scan_status = $2,
    scan_detail = $3,
    scanned_at = now()
WHERE id = $1
  AND deleted_at IS NULL
RETURNING id, owner_user_id, bucket, object_key, purpose, original_filename, declared_mime_type, detected_mime_type, size_bytes, sha256_hex, upload_status, scan_status, scan_detail, upload_expires_at, uploaded_at, scanned_at, created_at;

-- name: ListStoredFilesByOwner :many
SELECT id, owner_user_id, bucket, object_key, purpose, original_filename, declared_mime_type, detected_mime_type, size_bytes, sha256_hex, upload_status, scan_status, scan_detail, upload_expires_at, uploaded_at, scanned_at, created_at
FROM pmrg.stored_files
WHERE owner_user_id = $1
  AND deleted_at IS NULL
ORDER BY created_at DESC;
