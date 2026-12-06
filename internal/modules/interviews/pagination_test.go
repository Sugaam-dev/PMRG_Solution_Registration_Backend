package interviews

import (
	"net/http/httptest"
	"testing"
)

func TestParsePagination(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/admin/interviews/slots", nil)
		page, size, err := parsePagination(req, 20)
		if err != nil || page != 1 || size != 20 {
			t.Fatalf("expected page=1 size=20, got page=%d size=%d err=%v", page, size, err)
		}
	})

	t.Run("custom_valid", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/admin/interviews/slots?page=3&page_size=50", nil)
		page, size, err := parsePagination(req, 20)
		if err != nil || page != 3 || size != 50 {
			t.Fatalf("expected page=3 size=50, got page=%d size=%d err=%v", page, size, err)
		}
	})

	for _, qs := range []string{
		"page=0",
		"page=-2",
		"page=abc",
		"page_size=0",
		"page_size=101",
		"page_size=bad",
	} {
		t.Run("invalid_"+qs, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/admin/interviews/slots?"+qs, nil)
			if _, _, err := parsePagination(req, 20); err == nil {
				t.Fatalf("expected error for %s", qs)
			}
		})
	}

	t.Run("custom_max_500", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/admin/interviews/slots?page=1&page_size=500", nil)
		page, size, err := parsePagination(req, 20, 500)
		if err != nil || page != 1 || size != 500 {
			t.Fatalf("expected page=1 size=500, got page=%d size=%d err=%v", page, size, err)
		}
		reqTooHigh := httptest.NewRequest("GET", "/admin/interviews/slots?page=1&page_size=501", nil)
		if _, _, err := parsePagination(reqTooHigh, 20, 500); err == nil {
			t.Fatal("expected error for page_size=501")
		}
	})
}
