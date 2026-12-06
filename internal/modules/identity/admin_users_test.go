package identity

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestDeleteAdminStaffUserGuards(t *testing.T) {
	svc := &Service{}
	actorID := uuid.New()
	actor := AuthenticatedUser{
		UserID: actorID,
		Roles:  []string{"admin"},
	}

	t.Run("rejects_nil_target_user_id", func(t *testing.T) {
		err := svc.DeleteAdminStaffUser(context.Background(), actor, uuid.Nil, "127.0.0.1", "test-agent", "req-1")
		if !errors.Is(err, ErrValidation) {
			t.Fatalf("expected ErrValidation, got %v", err)
		}
	})

	t.Run("blocks_self_deletion", func(t *testing.T) {
		err := svc.DeleteAdminStaffUser(context.Background(), actor, actorID, "127.0.0.1", "test-agent", "req-2")
		if !errors.Is(err, ErrSelfActionBlocked) {
			t.Fatalf("expected ErrSelfActionBlocked, got %v", err)
		}
	})

	t.Run("requires_database_pool_for_other_targets", func(t *testing.T) {
		err := svc.DeleteAdminStaffUser(context.Background(), actor, uuid.New(), "127.0.0.1", "test-agent", "req-3")
		if !errors.Is(err, ErrValidation) {
			t.Fatalf("expected ErrValidation without pool, got %v", err)
		}
	})
}

func TestHandleDeleteAdminUserInvalidUUID(t *testing.T) {
	svc := &Service{}
	r := chi.NewRouter()
	r.Delete("/admin/users/{userId}", handleDeleteAdminUser(svc))

	req := httptest.NewRequest(http.MethodDelete, "/admin/users/not-a-uuid", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for invalid UUID, got %d (%s)", rec.Code, rec.Body.String())
	}
}
