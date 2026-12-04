package identity

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestAuthRateLimiter(t *testing.T) {
	rl := NewAuthRateLimiter(2)
	if !rl.Allow("127.0.0.1") || !rl.Allow("127.0.0.1") {
		t.Fatal("expected first 2 requests to pass")
	}
	if rl.Allow("127.0.0.1") {
		t.Fatal("expected 3rd immediate request to be rate-limited")
	}
	if !rl.Allow("198.51.100.2") {
		t.Fatal("expected different IP bucket to be allowed")
	}
}

func TestRequireRolesAndMFA(t *testing.T) {
	nextOK := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	reqWithActor := func(roles []string, aal string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/admin/test", nil)
		actor := AuthenticatedUser{
			UserID: uuid.New(),
			Roles:  roles,
			AAL:    aal,
		}
		return r.WithContext(withActorForTest(r.Context(), actor))
	}

	h := RequireRoles("admin")(RequireMFA_AAL2(nextOK))

	recStudent := httptest.NewRecorder()
	h.ServeHTTP(recStudent, reqWithActor([]string{"student"}, "aal2"))
	if recStudent.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for student, got %d", recStudent.Code)
	}

	recAAL1 := httptest.NewRecorder()
	h.ServeHTTP(recAAL1, reqWithActor([]string{"admin"}, "aal1"))
	if recAAL1.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for aal1 admin, got %d", recAAL1.Code)
	}

	recAAL2 := httptest.NewRecorder()
	h.ServeHTTP(recAAL2, reqWithActor([]string{"admin"}, "aal2"))
	if recAAL2.Code != http.StatusOK {
		t.Fatalf("expected 200 for aal2 admin, got %d", recAAL2.Code)
	}
}
