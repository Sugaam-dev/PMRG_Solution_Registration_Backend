package documents

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var (
	ErrObjectNotFound     = errors.New("storage object not found")
	ErrStorageUnavailable = errors.New("storage provider unavailable")
	ErrPathTraversal      = errors.New("invalid storage object path")
	ErrInvalidSignedToken = errors.New("invalid or expired signed storage token")
)

type StorageProvider interface {
	Name() string
	CreateSignedUploadURL(ctx context.Context, bucket, objectKey, fileID string, ttl time.Duration) (string, error)
	ReadObject(ctx context.Context, bucket, objectKey string, maxBytes int64) ([]byte, error)
	CreateSignedDownloadURL(ctx context.Context, bucket, objectKey, fileID string, ttl time.Duration) (string, error)
}

type LocalStorageProvider struct {
	baseDir    string
	signSecret []byte
}

func NewLocalStorageProvider(baseDir, signSecret string) (*LocalStorageProvider, error) {
	abs, err := filepath.Abs(filepath.Clean(baseDir))
	if err != nil {
		return nil, fmt.Errorf("resolve local storage dir: %w", err)
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, fmt.Errorf("create local storage dir: %w", err)
	}
	return &LocalStorageProvider{
		baseDir:    abs,
		signSecret: []byte(signSecret),
	}, nil
}

func (p *LocalStorageProvider) Name() string { return "local" }

func (p *LocalStorageProvider) resolveSafePath(bucket, objectKey string) (string, error) {
	if bucket == "" || objectKey == "" || strings.Contains(bucket, "..") || strings.Contains(objectKey, "..") || strings.ContainsRune(objectKey, 0) {
		return "", ErrPathTraversal
	}
	joined := filepath.Join(p.baseDir, filepath.Clean(bucket), filepath.Clean(objectKey))
	abs, err := filepath.Abs(joined)
	if err != nil {
		return "", ErrPathTraversal
	}
	prefix := p.baseDir + string(filepath.Separator)
	if !strings.HasPrefix(abs, prefix) {
		return "", ErrPathTraversal
	}
	return abs, nil
}

func (p *LocalStorageProvider) signToken(op, fileID string, expUnix int64) string {
	mac := hmac.New(sha256.New, p.signSecret)
	fmt.Fprintf(mac, "%s:%s:%d", op, fileID, expUnix)
	return hex.EncodeToString(mac.Sum(nil))
}

func (p *LocalStorageProvider) VerifyToken(op, fileID, expStr, sig string) error {
	expUnix, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || time.Now().UTC().Unix() > expUnix {
		return ErrInvalidSignedToken
	}
	expected := p.signToken(op, fileID, expUnix)
	if !hmac.Equal([]byte(expected), []byte(sig)) {
		return ErrInvalidSignedToken
	}
	return nil
}

func (p *LocalStorageProvider) CreateSignedUploadURL(_ context.Context, bucket, objectKey, fileID string, ttl time.Duration) (string, error) {
	if _, err := p.resolveSafePath(bucket, objectKey); err != nil {
		return "", err
	}
	exp := time.Now().UTC().Add(ttl).Unix()
	sig := p.signToken("upload", fileID, exp)
	return fmt.Sprintf("/api/v1/files/local-upload/%s?expires=%d&sig=%s", url.PathEscape(fileID), exp, sig), nil
}

func (p *LocalStorageProvider) WriteObject(bucket, objectKey string, data []byte) error {
	target, err := p.resolveSafePath(bucket, objectKey)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		return err
	}
	return os.WriteFile(target, data, 0o640)
}

func (p *LocalStorageProvider) ReadObject(_ context.Context, bucket, objectKey string, maxBytes int64) ([]byte, error) {
	target, err := p.resolveSafePath(bucket, objectKey)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrObjectNotFound
		}
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (p *LocalStorageProvider) CreateSignedDownloadURL(_ context.Context, bucket, objectKey, fileID string, ttl time.Duration) (string, error) {
	if _, err := p.resolveSafePath(bucket, objectKey); err != nil {
		return "", err
	}
	exp := time.Now().UTC().Add(ttl).Unix()
	sig := p.signToken("download", fileID, exp)
	return fmt.Sprintf("/api/v1/files/local-download/%s?expires=%d&sig=%s", url.PathEscape(fileID), exp, sig), nil
}

// SupabaseStorageProvider implements StorageProvider against Supabase Private Storage REST APIs.
type SupabaseStorageProvider struct {
	baseURL        string
	serviceRoleKey string
	client         *http.Client
}

func NewSupabaseStorageProvider(supabaseURL, serviceRoleKey string, timeout time.Duration) *SupabaseStorageProvider {
	return &SupabaseStorageProvider{
		baseURL:        strings.TrimRight(supabaseURL, "/"),
		serviceRoleKey: serviceRoleKey,
		client:         &http.Client{Timeout: timeout},
	}
}

func (p *SupabaseStorageProvider) Name() string { return "supabase" }

func (p *SupabaseStorageProvider) CreateSignedUploadURL(ctx context.Context, bucket, objectKey, _ string, _ time.Duration) (string, error) {
	endpoint := fmt.Sprintf("%s/storage/v1/object/upload/sign/%s/%s", p.baseURL, bucket, objectKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader([]byte(`{}`)))
	if err != nil {
		return "", err
	}
	req.Header.Set("apikey", p.serviceRoleKey)
	req.Header.Set("Authorization", "Bearer "+p.serviceRoleKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return "", ErrStorageUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", ErrStorageUnavailable
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.URL == "" {
		return "", ErrStorageUnavailable
	}
	if strings.HasPrefix(out.URL, "/") {
		return p.baseURL + "/storage/v1" + out.URL, nil
	}
	return out.URL, nil
}

func (p *SupabaseStorageProvider) ReadObject(ctx context.Context, bucket, objectKey string, maxBytes int64) ([]byte, error) {
	endpoint := fmt.Sprintf("%s/storage/v1/object/%s/%s", p.baseURL, bucket, objectKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("apikey", p.serviceRoleKey)
	req.Header.Set("Authorization", "Bearer "+p.serviceRoleKey)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, ErrStorageUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrObjectNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, ErrStorageUnavailable
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
}

func (p *SupabaseStorageProvider) CreateSignedDownloadURL(ctx context.Context, bucket, objectKey, _ string, ttl time.Duration) (string, error) {
	endpoint := fmt.Sprintf("%s/storage/v1/object/sign/%s/%s", p.baseURL, bucket, objectKey)
	body, _ := json.Marshal(map[string]int64{"expiresIn": int64(ttl.Seconds())})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("apikey", p.serviceRoleKey)
	req.Header.Set("Authorization", "Bearer "+p.serviceRoleKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return "", ErrStorageUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", ErrStorageUnavailable
	}
	var out struct {
		SignedURL string `json:"signedURL"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.SignedURL == "" {
		return "", ErrStorageUnavailable
	}
	if strings.HasPrefix(out.SignedURL, "/") {
		return p.baseURL + "/storage/v1" + out.SignedURL, nil
	}
	return out.SignedURL, nil
}
