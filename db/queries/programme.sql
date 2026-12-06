-- name: CreateProgramme :one
INSERT INTO pmrg.programmes (code, name, description, is_active, max_tracks_selectable)
VALUES ($1, $2, $3, $4, $5)
RETURNING id, code, name, description, is_active, max_tracks_selectable, created_at, updated_at;

-- name: GetProgrammeByID :one
SELECT id, code, name, description, is_active, max_tracks_selectable, created_at, updated_at
FROM pmrg.programmes
WHERE id = $1;

-- name: ListProgrammes :many
SELECT id, code, name, description, is_active, max_tracks_selectable, created_at, updated_at
FROM pmrg.programmes
ORDER BY created_at DESC;

-- name: ListActiveProgrammes :many
SELECT id, code, name, description, is_active, max_tracks_selectable, created_at, updated_at
FROM pmrg.programmes
WHERE is_active = true
ORDER BY created_at ASC;

-- name: UpdateProgramme :one
UPDATE pmrg.programmes
SET name = COALESCE($2, name),
    description = COALESCE($3, description),
    is_active = COALESCE($4, is_active),
    max_tracks_selectable = $5,
    updated_at = now()
WHERE id = $1
RETURNING id, code, name, description, is_active, max_tracks_selectable, created_at, updated_at;

-- name: CreateCohort :one
INSERT INTO pmrg.cohorts (
    programme_id, code, name, status, registration_open, max_seats, duration_months, slot_duration_minutes, reservation_duration_hours, starts_on, ends_on
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11
)
RETURNING id, programme_id, code, name, status, registration_open, max_seats, reserved_seats, confirmed_seats, duration_months, slot_duration_minutes, reservation_duration_hours, starts_on, ends_on, created_at, updated_at;

-- name: GetCohortByID :one
SELECT id, programme_id, code, name, status, registration_open, max_seats, reserved_seats, confirmed_seats, duration_months, slot_duration_minutes, reservation_duration_hours, starts_on, ends_on, created_at, updated_at
FROM pmrg.cohorts
WHERE id = $1;

-- name: ListCohorts :many
SELECT id, programme_id, code, name, status, registration_open, max_seats, reserved_seats, confirmed_seats, duration_months, slot_duration_minutes, reservation_duration_hours, starts_on, ends_on, created_at, updated_at
FROM pmrg.cohorts
ORDER BY (status = 'open' AND registration_open) DESC, created_at ASC;

-- name: ListOpenCohortsByProgramme :many
SELECT id, programme_id, code, name, status, registration_open, max_seats, reserved_seats, confirmed_seats, duration_months, slot_duration_minutes, reservation_duration_hours, starts_on, ends_on, created_at, updated_at
FROM pmrg.cohorts
WHERE programme_id = $1
  AND status = 'open'
  AND registration_open = true
ORDER BY created_at ASC;

-- name: UpdateCohort :one
UPDATE pmrg.cohorts
SET name = COALESCE($2, name),
    status = COALESCE($3, status),
    registration_open = COALESCE($4, registration_open),
    max_seats = COALESCE($5, max_seats),
    duration_months = COALESCE($6, duration_months),
    slot_duration_minutes = COALESCE($7, slot_duration_minutes),
    reservation_duration_hours = COALESCE($8, reservation_duration_hours),
    starts_on = COALESCE($9, starts_on),
    ends_on = COALESCE($10, ends_on),
    updated_at = now()
WHERE id = $1
RETURNING id, programme_id, code, name, status, registration_open, max_seats, reserved_seats, confirmed_seats, duration_months, slot_duration_minutes, reservation_duration_hours, starts_on, ends_on, created_at, updated_at;

-- name: CreateTrack :one
INSERT INTO pmrg.tracks (
    programme_id, slug, badge, title, short_title, tagline, description, tools, capstone_example, display_order, is_active
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11
)
RETURNING id, programme_id, slug, badge, title, short_title, tagline, description, tools, capstone_example, display_order, is_active, created_at, updated_at;

-- name: GetTrackByID :one
SELECT id, programme_id, slug, badge, title, short_title, tagline, description, tools, capstone_example, display_order, is_active, created_at, updated_at
FROM pmrg.tracks
WHERE id = $1;

-- name: ListTracksByProgramme :many
SELECT id, programme_id, slug, badge, title, short_title, tagline, description, tools, capstone_example, display_order, is_active, created_at, updated_at
FROM pmrg.tracks
WHERE programme_id = $1
ORDER BY display_order ASC, created_at ASC;

-- name: ListActiveTracksByProgramme :many
SELECT id, programme_id, slug, badge, title, short_title, tagline, description, tools, capstone_example, display_order, is_active, created_at, updated_at
FROM pmrg.tracks
WHERE programme_id = $1
  AND is_active = true
ORDER BY display_order ASC, created_at ASC;

-- name: UpdateTrack :one
UPDATE pmrg.tracks
SET title = COALESCE($2, title),
    short_title = COALESCE($3, short_title),
    tagline = COALESCE($4, tagline),
    description = COALESCE($5, description),
    tools = COALESCE($6, tools),
    capstone_example = COALESCE($7, capstone_example),
    display_order = COALESCE($8, display_order),
    is_active = COALESCE($9, is_active),
    updated_at = now()
WHERE id = $1
RETURNING id, programme_id, slug, badge, title, short_title, tagline, description, tools, capstone_example, display_order, is_active, created_at, updated_at;

-- name: ListPublishedFAQsByCohort :many
SELECT id, cohort_id, question, answer, display_order
FROM pmrg.programme_faqs
WHERE cohort_id = $1
  AND is_published = true
ORDER BY display_order ASC;
