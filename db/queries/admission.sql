-- name: UpsertStudentProfile :one
INSERT INTO pmrg.student_profiles (
    user_id, intern_code, date_of_birth, college, degree, graduation_year, city, github_url, linkedin_url, resume_file_id
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
)
ON CONFLICT (user_id) DO UPDATE
SET date_of_birth = EXCLUDED.date_of_birth,
    college = EXCLUDED.college,
    degree = EXCLUDED.degree,
    graduation_year = EXCLUDED.graduation_year,
    city = EXCLUDED.city,
    github_url = EXCLUDED.github_url,
    linkedin_url = EXCLUDED.linkedin_url,
    resume_file_id = COALESCE(EXCLUDED.resume_file_id, pmrg.student_profiles.resume_file_id),
    updated_at = now()
RETURNING id, user_id, intern_code, date_of_birth, college, degree, graduation_year, city, github_url, linkedin_url, resume_file_id, created_at, updated_at;

-- name: GetStudentProfileByUserID :one
SELECT id, user_id, intern_code, date_of_birth, college, degree, graduation_year, city, github_url, linkedin_url, resume_file_id, created_at, updated_at
FROM pmrg.student_profiles
WHERE user_id = $1;

-- name: CreateEnrollment :one
INSERT INTO pmrg.enrollments (
    student_id, cohort_id, application_status, onboarding_stage
) VALUES (
    $1, $2, 'draft', 'registered_unverified'
)
RETURNING id, student_id, cohort_id, application_status, onboarding_stage, interaction_status, submitted_at, created_at, updated_at;

-- name: GetEnrollmentByIDForUpdate :one
SELECT id, student_id, cohort_id, application_status, onboarding_stage, interaction_status, submitted_at, created_at, updated_at
FROM pmrg.enrollments
WHERE id = $1
FOR UPDATE;

-- name: GetEnrollmentByID :one
SELECT id, student_id, cohort_id, application_status, onboarding_stage, interaction_status, submitted_at, created_at, updated_at
FROM pmrg.enrollments
WHERE id = $1;

-- name: ListEnrollmentsByStudent :many
SELECT
    e.id, e.student_id, e.cohort_id, e.application_status, e.onboarding_stage, e.interaction_status, e.submitted_at, e.created_at, e.updated_at,
    c.code AS cohort_code, c.name AS cohort_name, c.programme_id,
    p.code AS programme_code, p.name AS programme_name
FROM pmrg.enrollments e
JOIN pmrg.cohorts c ON c.id = e.cohort_id
JOIN pmrg.programmes p ON p.id = c.programme_id
WHERE e.student_id = $1
ORDER BY e.created_at DESC;

-- name: DeleteEnrollmentTracks :exec
DELETE FROM pmrg.enrollment_tracks
WHERE enrollment_id = $1;

-- name: AddEnrollmentTrack :exec
INSERT INTO pmrg.enrollment_tracks (enrollment_id, track_id, is_primary)
VALUES ($1, $2, $3);

-- name: ListEnrollmentTracks :many
SELECT t.id, t.slug, t.title, t.short_title, et.is_primary
FROM pmrg.enrollment_tracks et
JOIN pmrg.tracks t ON t.id = et.track_id
WHERE et.enrollment_id = $1
ORDER BY et.is_primary DESC, t.display_order ASC;

-- name: SubmitEnrollment :one
UPDATE pmrg.enrollments
SET application_status = 'submitted',
    submitted_at = now(),
    updated_at = now()
WHERE id = $1
  AND application_status = 'draft'
RETURNING id, student_id, cohort_id, application_status, onboarding_stage, interaction_status, submitted_at, created_at, updated_at;

-- name: TouchEnrollmentUpdatedAt :one
UPDATE pmrg.enrollments
SET updated_at = now()
WHERE id = $1
RETURNING id, student_id, cohort_id, application_status, onboarding_stage, interaction_status, submitted_at, created_at, updated_at;

-- name: ListAdminRegisteredStudents :many
SELECT
    e.id AS enrollment_id,
    e.application_status,
    e.onboarding_stage,
    e.submitted_at,
    e.created_at AS application_created_at,
    sp.id AS student_profile_id,
    sp.intern_code,
    sp.date_of_birth,
    sp.college,
    sp.degree,
    sp.graduation_year,
    sp.city,
    sp.resume_file_id,
    au.id AS user_id,
    au.full_name,
    au.primary_email,
    au.phone,
    au.status AS user_status,
    c.id AS cohort_id,
    c.code AS cohort_code,
    c.name AS cohort_name,
    p.id AS programme_id,
    p.code AS programme_code,
    p.name AS programme_name
FROM pmrg.enrollments e
JOIN pmrg.student_profiles sp ON sp.id = e.student_id
JOIN pmrg.app_users au ON au.id = sp.user_id
JOIN pmrg.cohorts c ON c.id = e.cohort_id
JOIN pmrg.programmes p ON p.id = c.programme_id
WHERE au.deleted_at IS NULL
ORDER BY e.created_at DESC
LIMIT $1 OFFSET $2;

-- name: CountAdminRegisteredStudents :one
SELECT count(*)
FROM pmrg.enrollments e
JOIN pmrg.student_profiles sp ON sp.id = e.student_id
JOIN pmrg.app_users au ON au.id = sp.user_id
WHERE au.deleted_at IS NULL;

-- name: GetAdminRegisteredStudentDetail :one
SELECT
    e.id AS enrollment_id,
    e.application_status,
    e.onboarding_stage,
    e.interaction_status,
    e.submitted_at,
    e.created_at AS application_created_at,
    e.updated_at AS application_updated_at,
    sp.id AS student_profile_id,
    sp.intern_code,
    sp.date_of_birth,
    sp.college,
    sp.degree,
    sp.graduation_year,
    sp.city,
    sp.github_url,
    sp.linkedin_url,
    sp.resume_file_id,
    au.id AS user_id,
    au.full_name,
    au.primary_email,
    au.phone,
    au.status AS user_status,
    au.created_at AS registered_at,
    c.id AS cohort_id,
    c.code AS cohort_code,
    c.name AS cohort_name,
    p.id AS programme_id,
    p.code AS programme_code,
    p.name AS programme_name
FROM pmrg.enrollments e
JOIN pmrg.student_profiles sp ON sp.id = e.student_id
JOIN pmrg.app_users au ON au.id = sp.user_id
JOIN pmrg.cohorts c ON c.id = e.cohort_id
JOIN pmrg.programmes p ON p.id = c.programme_id
WHERE e.id = $1
  AND au.deleted_at IS NULL;

-- name: ListEnrollmentTracksByEnrollmentIDs :many
SELECT et.enrollment_id, t.id, t.slug, t.title, t.short_title, et.is_primary
FROM pmrg.enrollment_tracks et
JOIN pmrg.tracks t ON t.id = et.track_id
WHERE et.enrollment_id = ANY($1::uuid[])
ORDER BY et.enrollment_id, et.is_primary DESC, t.display_order ASC;

-- name: ListAdminRegisteredStudentsFiltered :many
SELECT
    au.id AS user_id,
    au.full_name,
    au.primary_email,
    au.phone,
    au.status AS user_status,
    au.created_at AS registered_at,
    ue.verified_at AS email_verified_at,
    sp.id AS student_profile_id,
    sp.intern_code,
    sp.date_of_birth,
    sp.college,
    sp.degree,
    sp.graduation_year,
    sp.city,
    sp.resume_file_id,
    sf.original_filename AS resume_filename,
    sf.upload_status AS resume_upload_status,
    sf.scan_status AS resume_scan_status,
    e.id AS enrollment_id,
    e.application_status,
    e.onboarding_stage,
    e.interaction_status,
    e.submitted_at,
    e.created_at AS application_created_at,
    e.updated_at AS application_updated_at,
    c.id AS cohort_id,
    c.code AS cohort_code,
    c.name AS cohort_name,
    p.id AS programme_id,
    p.code AS programme_code,
    p.name AS programme_name
FROM pmrg.app_users au
JOIN pmrg.user_roles ur ON ur.user_id = au.id AND ur.role = 'student' AND ur.revoked_at IS NULL
LEFT JOIN pmrg.user_emails ue ON ue.user_id = au.id AND ue.email_type = 'personal'
LEFT JOIN pmrg.student_profiles sp ON sp.user_id = au.id
LEFT JOIN pmrg.stored_files sf ON sf.id = sp.resume_file_id AND sf.deleted_at IS NULL
LEFT JOIN pmrg.enrollments e ON e.student_id = sp.id
LEFT JOIN pmrg.cohorts c ON c.id = e.cohort_id
LEFT JOIN pmrg.programmes p ON p.id = c.programme_id
WHERE au.deleted_at IS NULL
  AND (
      sqlc.arg(search)::text = ''
      OR au.full_name ILIKE '%' || sqlc.arg(search_like)::text || '%' ESCAPE '\'
      OR au.primary_email ILIKE '%' || sqlc.arg(search_like)::text || '%' ESCAPE '\'
      OR COALESCE(sp.intern_code, '') ILIKE '%' || sqlc.arg(search_like)::text || '%' ESCAPE '\'
      OR au.id::text = sqlc.arg(search)::text
      OR COALESCE(e.id::text, '') = sqlc.arg(search)::text
  )
  AND (sqlc.arg(programme_filter)::text = '' OR p.id::text = sqlc.arg(programme_filter)::text OR p.code = sqlc.arg(programme_filter)::text)
  AND (sqlc.arg(cohort_filter)::text = '' OR c.id::text = sqlc.arg(cohort_filter)::text OR c.code = sqlc.arg(cohort_filter)::text)
  AND (
      sqlc.arg(track_filter)::text = ''
      OR EXISTS (
          SELECT 1
          FROM pmrg.enrollment_tracks et
          JOIN pmrg.tracks t ON t.id = et.track_id
          WHERE et.enrollment_id = e.id
            AND (t.id::text = sqlc.arg(track_filter)::text OR t.slug = sqlc.arg(track_filter)::text)
      )
  )
  AND (
      sqlc.arg(application_status)::text = ''
      OR (sqlc.arg(application_status)::text = 'none' AND e.id IS NULL)
      OR (sqlc.arg(application_status)::text <> 'none' AND e.application_status = sqlc.arg(application_status)::text)
  )
  AND (sqlc.arg(onboarding_stage)::text = '' OR e.onboarding_stage = sqlc.arg(onboarding_stage)::text)
  AND (
      sqlc.arg(document_status)::text = ''
      OR (sqlc.arg(document_status)::text = 'missing' AND (sp.resume_file_id IS NULL OR sf.id IS NULL))
      OR (sqlc.arg(document_status)::text = 'initiated' AND sf.upload_status = 'initiated')
      OR (sqlc.arg(document_status)::text = 'pending' AND sf.upload_status = 'uploaded' AND sf.scan_status IN ('pending', 'scanning'))
      OR (sqlc.arg(document_status)::text = 'clean' AND sf.upload_status = 'uploaded' AND sf.scan_status = 'clean')
      OR (sqlc.arg(document_status)::text = 'infected' AND sf.scan_status = 'infected')
      OR (sqlc.arg(document_status)::text = 'scan_failed' AND sf.scan_status = 'scan_failed')
  )
  AND (sqlc.narg(registered_from)::timestamptz IS NULL OR au.created_at >= sqlc.narg(registered_from)::timestamptz)
  AND (sqlc.narg(registered_to)::timestamptz IS NULL OR au.created_at < sqlc.narg(registered_to)::timestamptz)
ORDER BY
    CASE WHEN sqlc.arg(sort_key)::text = 'registered_at_asc' THEN au.created_at END ASC,
    CASE WHEN sqlc.arg(sort_key)::text = 'registered_at_desc' THEN au.created_at END DESC,
    CASE WHEN sqlc.arg(sort_key)::text = 'submitted_at_asc' THEN e.submitted_at END ASC NULLS LAST,
    CASE WHEN sqlc.arg(sort_key)::text = 'submitted_at_desc' THEN e.submitted_at END DESC NULLS LAST,
    CASE WHEN sqlc.arg(sort_key)::text = 'full_name_asc' THEN lower(au.full_name) END ASC,
    CASE WHEN sqlc.arg(sort_key)::text = 'full_name_desc' THEN lower(au.full_name) END DESC,
    CASE WHEN sqlc.arg(sort_key)::text = 'application_status_asc' THEN COALESCE(e.application_status, 'zzz') END ASC,
    CASE WHEN sqlc.arg(sort_key)::text = 'application_status_desc' THEN COALESCE(e.application_status, '') END DESC,
    CASE WHEN sqlc.arg(sort_key)::text = 'intern_code_asc' THEN COALESCE(sp.intern_code, 'zzz') END ASC,
    CASE WHEN sqlc.arg(sort_key)::text = 'intern_code_desc' THEN COALESCE(sp.intern_code, '') END DESC,
    au.created_at DESC,
    au.id ASC,
    e.id ASC NULLS LAST
LIMIT sqlc.arg(limit_val)::int OFFSET sqlc.arg(offset_val)::int;

-- name: CountAdminRegisteredStudentsFiltered :one
SELECT count(*)
FROM pmrg.app_users au
JOIN pmrg.user_roles ur ON ur.user_id = au.id AND ur.role = 'student' AND ur.revoked_at IS NULL
LEFT JOIN pmrg.student_profiles sp ON sp.user_id = au.id
LEFT JOIN pmrg.stored_files sf ON sf.id = sp.resume_file_id AND sf.deleted_at IS NULL
LEFT JOIN pmrg.enrollments e ON e.student_id = sp.id
LEFT JOIN pmrg.cohorts c ON c.id = e.cohort_id
LEFT JOIN pmrg.programmes p ON p.id = c.programme_id
WHERE au.deleted_at IS NULL
  AND (
      sqlc.arg(search)::text = ''
      OR au.full_name ILIKE '%' || sqlc.arg(search_like)::text || '%' ESCAPE '\'
      OR au.primary_email ILIKE '%' || sqlc.arg(search_like)::text || '%' ESCAPE '\'
      OR COALESCE(sp.intern_code, '') ILIKE '%' || sqlc.arg(search_like)::text || '%' ESCAPE '\'
      OR au.id::text = sqlc.arg(search)::text
      OR COALESCE(e.id::text, '') = sqlc.arg(search)::text
  )
  AND (sqlc.arg(programme_filter)::text = '' OR p.id::text = sqlc.arg(programme_filter)::text OR p.code = sqlc.arg(programme_filter)::text)
  AND (sqlc.arg(cohort_filter)::text = '' OR c.id::text = sqlc.arg(cohort_filter)::text OR c.code = sqlc.arg(cohort_filter)::text)
  AND (
      sqlc.arg(track_filter)::text = ''
      OR EXISTS (
          SELECT 1
          FROM pmrg.enrollment_tracks et
          JOIN pmrg.tracks t ON t.id = et.track_id
          WHERE et.enrollment_id = e.id
            AND (t.id::text = sqlc.arg(track_filter)::text OR t.slug = sqlc.arg(track_filter)::text)
      )
  )
  AND (
      sqlc.arg(application_status)::text = ''
      OR (sqlc.arg(application_status)::text = 'none' AND e.id IS NULL)
      OR (sqlc.arg(application_status)::text <> 'none' AND e.application_status = sqlc.arg(application_status)::text)
  )
  AND (sqlc.arg(onboarding_stage)::text = '' OR e.onboarding_stage = sqlc.arg(onboarding_stage)::text)
  AND (
      sqlc.arg(document_status)::text = ''
      OR (sqlc.arg(document_status)::text = 'missing' AND (sp.resume_file_id IS NULL OR sf.id IS NULL))
      OR (sqlc.arg(document_status)::text = 'initiated' AND sf.upload_status = 'initiated')
      OR (sqlc.arg(document_status)::text = 'pending' AND sf.upload_status = 'uploaded' AND sf.scan_status IN ('pending', 'scanning'))
      OR (sqlc.arg(document_status)::text = 'clean' AND sf.upload_status = 'uploaded' AND sf.scan_status = 'clean')
      OR (sqlc.arg(document_status)::text = 'infected' AND sf.scan_status = 'infected')
      OR (sqlc.arg(document_status)::text = 'scan_failed' AND sf.scan_status = 'scan_failed')
  )
  AND (sqlc.narg(registered_from)::timestamptz IS NULL OR au.created_at >= sqlc.narg(registered_from)::timestamptz)
  AND (sqlc.narg(registered_to)::timestamptz IS NULL OR au.created_at < sqlc.narg(registered_to)::timestamptz);

-- name: GetAdminCandidateByUserID :one
SELECT
    au.id AS user_id,
    au.full_name,
    au.primary_email,
    au.phone,
    au.status AS user_status,
    au.created_at AS registered_at,
    ue.verified_at AS email_verified_at,
    sp.id AS student_profile_id,
    sp.intern_code,
    sp.date_of_birth,
    sp.college,
    sp.degree,
    sp.graduation_year,
    sp.city,
    sp.github_url,
    sp.linkedin_url,
    sp.resume_file_id,
    sp.created_at AS profile_created_at,
    sp.updated_at AS profile_updated_at
FROM pmrg.app_users au
JOIN pmrg.user_roles ur ON ur.user_id = au.id AND ur.role = 'student' AND ur.revoked_at IS NULL
LEFT JOIN pmrg.user_emails ue ON ue.user_id = au.id AND ue.email_type = 'personal'
LEFT JOIN pmrg.student_profiles sp ON sp.user_id = au.id
WHERE au.id = $1
  AND au.deleted_at IS NULL;

-- name: GetAdminRegistrationSummaryStats :one
WITH scoped AS (
    SELECT
        au.id AS user_id,
        au.status AS user_status,
        ue.verified_at AS email_verified_at,
        sp.id AS profile_id,
        sp.resume_file_id,
        sf.upload_status AS resume_upload_status,
        sf.scan_status AS resume_scan_status,
        e.id AS enrollment_id,
        e.application_status
    FROM pmrg.app_users au
    JOIN pmrg.user_roles ur ON ur.user_id = au.id AND ur.role = 'student' AND ur.revoked_at IS NULL
    LEFT JOIN pmrg.user_emails ue ON ue.user_id = au.id AND ue.email_type = 'personal'
    LEFT JOIN pmrg.student_profiles sp ON sp.user_id = au.id
    LEFT JOIN pmrg.stored_files sf ON sf.id = sp.resume_file_id AND sf.deleted_at IS NULL
    LEFT JOIN pmrg.enrollments e ON e.student_id = sp.id
    LEFT JOIN pmrg.cohorts c ON c.id = e.cohort_id
    LEFT JOIN pmrg.programmes p ON p.id = c.programme_id
    WHERE au.deleted_at IS NULL
      AND (sqlc.narg(registered_from)::timestamptz IS NULL OR au.created_at >= sqlc.narg(registered_from)::timestamptz)
      AND (sqlc.narg(registered_to)::timestamptz IS NULL OR au.created_at < sqlc.narg(registered_to)::timestamptz)
      AND (sqlc.arg(programme_filter)::text = '' OR p.id::text = sqlc.arg(programme_filter)::text OR p.code = sqlc.arg(programme_filter)::text)
      AND (sqlc.arg(cohort_filter)::text = '' OR c.id::text = sqlc.arg(cohort_filter)::text OR c.code = sqlc.arg(cohort_filter)::text)
)
SELECT
    COUNT(DISTINCT user_id)::bigint AS total_registered_candidates,
    COUNT(DISTINCT user_id) FILTER (WHERE user_status = 'active' AND email_verified_at IS NOT NULL)::bigint AS verified_identity_candidates,
    COUNT(DISTINCT user_id) FILTER (WHERE profile_id IS NULL)::bigint AS candidates_without_profile,
    COUNT(DISTINCT user_id) FILTER (WHERE enrollment_id IS NULL)::bigint AS candidates_without_application,
    COUNT(DISTINCT user_id) FILTER (WHERE application_status = 'draft')::bigint AS candidates_with_draft_application,
    COUNT(DISTINCT user_id) FILTER (WHERE application_status = 'submitted')::bigint AS candidates_with_submitted_application,
    COUNT(DISTINCT enrollment_id)::bigint AS applications_total,
    COUNT(DISTINCT enrollment_id) FILTER (WHERE application_status = 'draft')::bigint AS applications_draft,
    COUNT(DISTINCT enrollment_id) FILTER (WHERE application_status = 'submitted')::bigint AS applications_submitted,
    COUNT(DISTINCT enrollment_id) FILTER (WHERE enrollment_id IS NOT NULL AND (resume_file_id IS NULL OR resume_upload_status IS NULL OR resume_upload_status <> 'uploaded'))::bigint AS applications_with_incomplete_documents,
    COUNT(DISTINCT enrollment_id) FILTER (WHERE enrollment_id IS NOT NULL AND resume_upload_status = 'uploaded' AND resume_scan_status IN ('pending', 'scanning'))::bigint AS applications_with_pending_document_scans,
    COUNT(DISTINCT enrollment_id) FILTER (WHERE enrollment_id IS NOT NULL AND resume_scan_status IN ('infected', 'scan_failed'))::bigint AS applications_with_quarantined_documents,
    COUNT(DISTINCT enrollment_id) FILTER (WHERE enrollment_id IS NOT NULL AND resume_upload_status = 'uploaded' AND resume_scan_status = 'clean')::bigint AS applications_with_clean_documents
FROM scoped;

-- name: GetAdminRegistrationCountsByProgramme :many
SELECT
    p.id AS programme_id,
    p.code AS programme_code,
    p.name AS programme_name,
    COUNT(DISTINCT CASE WHEN au.id IS NOT NULL THEN e.id END)::bigint AS application_count,
    COUNT(DISTINCT au.id)::bigint AS unique_candidate_count
FROM pmrg.programmes p
LEFT JOIN pmrg.cohorts c ON c.programme_id = p.id
LEFT JOIN pmrg.enrollments e ON e.cohort_id = c.id
LEFT JOIN pmrg.student_profiles sp ON sp.id = e.student_id
LEFT JOIN pmrg.app_users au ON au.id = sp.user_id
    AND au.deleted_at IS NULL
    AND (sqlc.narg(registered_from)::timestamptz IS NULL OR au.created_at >= sqlc.narg(registered_from)::timestamptz)
    AND (sqlc.narg(registered_to)::timestamptz IS NULL OR au.created_at < sqlc.narg(registered_to)::timestamptz)
WHERE (sqlc.arg(programme_filter)::text = '' OR p.id::text = sqlc.arg(programme_filter)::text OR p.code = sqlc.arg(programme_filter)::text)
  AND (sqlc.arg(cohort_filter)::text = '' OR c.id::text = sqlc.arg(cohort_filter)::text OR c.code = sqlc.arg(cohort_filter)::text)
GROUP BY p.id, p.code, p.name
ORDER BY p.name ASC;

-- name: GetAdminRegistrationCountsByCohort :many
SELECT
    c.id AS cohort_id,
    c.code AS cohort_code,
    c.name AS cohort_name,
    p.code AS programme_code,
    c.max_seats,
    c.reserved_seats,
    c.confirmed_seats,
    COUNT(DISTINCT CASE WHEN au.id IS NOT NULL THEN e.id END)::bigint AS application_count,
    COUNT(DISTINCT au.id)::bigint AS unique_candidate_count
FROM pmrg.cohorts c
JOIN pmrg.programmes p ON p.id = c.programme_id
LEFT JOIN pmrg.enrollments e ON e.cohort_id = c.id
LEFT JOIN pmrg.student_profiles sp ON sp.id = e.student_id
LEFT JOIN pmrg.app_users au ON au.id = sp.user_id
    AND au.deleted_at IS NULL
    AND (sqlc.narg(registered_from)::timestamptz IS NULL OR au.created_at >= sqlc.narg(registered_from)::timestamptz)
    AND (sqlc.narg(registered_to)::timestamptz IS NULL OR au.created_at < sqlc.narg(registered_to)::timestamptz)
WHERE (sqlc.arg(programme_filter)::text = '' OR p.id::text = sqlc.arg(programme_filter)::text OR p.code = sqlc.arg(programme_filter)::text)
  AND (sqlc.arg(cohort_filter)::text = '' OR c.id::text = sqlc.arg(cohort_filter)::text OR c.code = sqlc.arg(cohort_filter)::text)
GROUP BY c.id, c.code, c.name, p.code, c.max_seats, c.reserved_seats, c.confirmed_seats
ORDER BY c.created_at DESC, c.code ASC;

-- name: GetAdminApplicationCountsByTrack :many
SELECT
    t.id AS track_id,
    t.slug AS track_slug,
    t.title AS track_title,
    COUNT(DISTINCT CASE WHEN au.id IS NOT NULL THEN et.enrollment_id END)::bigint AS application_count,
    COUNT(DISTINCT CASE WHEN au.id IS NOT NULL AND et.is_primary THEN et.enrollment_id END)::bigint AS primary_selection_count
FROM pmrg.tracks t
JOIN pmrg.programmes p ON p.id = t.programme_id
LEFT JOIN pmrg.enrollment_tracks et ON et.track_id = t.id
LEFT JOIN pmrg.enrollments e ON e.id = et.enrollment_id
LEFT JOIN pmrg.cohorts c ON c.id = e.cohort_id
LEFT JOIN pmrg.student_profiles sp ON sp.id = e.student_id
LEFT JOIN pmrg.app_users au ON au.id = sp.user_id
    AND au.deleted_at IS NULL
    AND (sqlc.narg(registered_from)::timestamptz IS NULL OR au.created_at >= sqlc.narg(registered_from)::timestamptz)
    AND (sqlc.narg(registered_to)::timestamptz IS NULL OR au.created_at < sqlc.narg(registered_to)::timestamptz)
WHERE (sqlc.arg(programme_filter)::text = '' OR p.id::text = sqlc.arg(programme_filter)::text OR p.code = sqlc.arg(programme_filter)::text)
  AND (sqlc.arg(cohort_filter)::text = '' OR c.id::text = sqlc.arg(cohort_filter)::text OR c.code = sqlc.arg(cohort_filter)::text)
GROUP BY t.id, t.slug, t.title, t.display_order
ORDER BY t.display_order ASC, t.title ASC;
