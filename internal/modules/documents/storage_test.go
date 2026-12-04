package documents

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLocalStorageProvider_PathTraversalAndTokens(t *testing.T) {
	prov, err := NewLocalStorageProvider(t.TempDir(), "test-signing-secret-32-bytes-minimum")
	if err != nil {
		t.Fatalf("NewLocalStorageProvider: %v", err)
	}

	if err := prov.WriteObject("pmrg-resumes-private", "../escape.pdf", []byte("%PDF-1.4")); !errors.Is(err, ErrPathTraversal) {
		t.Fatalf("expected ErrPathTraversal, got: %v", err)
	}
	if err := prov.WriteObject("pmrg-resumes-private", "user1/file1.pdf", []byte("%PDF-1.4")); err != nil {
		t.Fatalf("WriteObject failed: %v", err)
	}
	data, err := prov.ReadObject(context.Background(), "pmrg-resumes-private", "user1/file1.pdf", 1024)
	if err != nil || string(data) != "%PDF-1.4" {
		t.Fatalf("ReadObject failed: %v, data=%q", err, string(data))
	}

	if err := prov.VerifyToken("download", "file1", "1000", "badsig"); !errors.Is(err, ErrInvalidSignedToken) {
		t.Fatalf("expected ErrInvalidSignedToken, got: %v", err)
	}
}

func TestValidateAndScan_SecurityRules(t *testing.T) {
	if _, _, _, err := validatePurposeAndLimits("resume", "cv.pdf", "application/pdf", 6*1024*1024); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("expected ErrFileTooLarge for >5MB resume, got: %v", err)
	}
	if _, _, _, err := validatePurposeAndLimits("resume", "payload.exe", "application/octet-stream", 100); !errors.Is(err, ErrInvalidFileType) {
		t.Fatalf("expected ErrInvalidFileType for .exe, got: %v", err)
	}
	if _, _, _, err := validatePurposeAndLimits("resume", "../../etc/passwd.pdf", "application/pdf", 100); !errors.Is(err, ErrPathTraversal) {
		t.Fatalf("expected ErrPathTraversal, got: %v", err)
	}
	if _, ok := detectAllowedMagicType(".pdf", []byte("<html>not a pdf</html>")); ok {
		t.Fatal("expected mismatched magic bytes to be rejected")
	}
	if mime, ok := detectAllowedMagicType(".pdf", []byte("%PDF-1.7 test")); !ok || mime != "application/pdf" {
		t.Fatalf("expected valid PDF magic bytes to pass, got ok=%v mime=%q", ok, mime)
	}

	scanner := LocalTestScanner{}
	st, _, _ := scanner.ScanBytes(context.Background(), []byte("%PDF-1.4 "+eicarTestSignature))
	if st != "infected" {
		t.Fatalf("expected EICAR payload to be infected, got %q", st)
	}
	st, _, _ = scanner.ScanBytes(context.Background(), []byte("%PDF-1.4 clean content"))
	if st != "clean" {
		t.Fatalf("expected clean PDF to pass, got %q", st)
	}
}

func TestSupabaseStorageProvider_Contract(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/storage/v1/object/upload/sign/pmrg-resumes-private/u/f.pdf":
			_ = json.NewEncoder(w).Encode(map[string]string{"url": "/object/upload/sign/pmrg-resumes-private/u/f.pdf?token=abc"})
		case "/storage/v1/object/sign/pmrg-resumes-private/u/f.pdf":
			_ = json.NewEncoder(w).Encode(map[string]string{"signedURL": "/object/sign/pmrg-resumes-private/u/f.pdf?token=xyz"})
		case "/storage/v1/object/pmrg-resumes-private/u/f.pdf":
			_, _ = w.Write([]byte("%PDF-1.4"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	prov := NewSupabaseStorageProvider(srv.URL, "service-role-key", 5*time.Second)
	upURL, err := prov.CreateSignedUploadURL(context.Background(), "pmrg-resumes-private", "u/f.pdf", "f", time.Minute)
	if err != nil || upURL == "" {
		t.Fatalf("CreateSignedUploadURL failed: %v", err)
	}
	b, err := prov.ReadObject(context.Background(), "pmrg-resumes-private", "u/f.pdf", 1024)
	if err != nil || string(b) != "%PDF-1.4" {
		t.Fatalf("ReadObject failed: %v", err)
	}
	dlURL, err := prov.CreateSignedDownloadURL(context.Background(), "pmrg-resumes-private", "u/f.pdf", "f", time.Minute)
	if err != nil || dlURL == "" {
		t.Fatalf("CreateSignedDownloadURL failed: %v", err)
	}
}
