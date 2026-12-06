package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// SupabaseProvider implements Provider against the Supabase GoTrue Auth REST API.
// Sensitive credentials (service_role key, tokens, passwords) are never logged.
type SupabaseProvider struct {
	baseURL        string
	anonKey        string
	serviceRoleKey string
	client         *http.Client
	jwks           *RemoteJWKS
}

// NewSupabaseProvider constructs a Supabase Auth HTTP adapter with bounded timeouts.
func NewSupabaseProvider(baseURL, anonKey, serviceRoleKey, jwksURL string, timeout time.Duration) *SupabaseProvider {
	return &SupabaseProvider{
		baseURL:        strings.TrimRight(baseURL, "/"),
		anonKey:        anonKey,
		serviceRoleKey: serviceRoleKey,
		client:         &http.Client{Timeout: timeout},
		jwks:           NewRemoteJWKS(jwksURL, timeout),
	}
}

func (s *SupabaseProvider) Name() string {
	return "supabase"
}

func (s *SupabaseProvider) KeyFunc() jwt.Keyfunc {
	return s.jwks.KeyFunc()
}

type supabaseTokenResp struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	TokenType    string `json:"token_type"`
}

func (s *SupabaseProvider) Login(ctx context.Context, email, password string) (SessionTokens, error) {
	payload := map[string]string{
		"email":    strings.ToLower(strings.TrimSpace(email)),
		"password": password,
	}
	var out supabaseTokenResp
	status, err := s.doJSON(ctx, http.MethodPost, "/auth/v1/token?grant_type=password", s.anonKey, "", payload, &out)
	if err != nil {
		return SessionTokens{}, ErrProviderUnavailable
	}
	if status == http.StatusBadRequest || status == http.StatusUnauthorized {
		return SessionTokens{}, ErrInvalidCredentials
	}
	if status < 200 || status >= 300 || out.AccessToken == "" {
		return SessionTokens{}, ErrProviderUnavailable
	}
	return SessionTokens{
		AccessToken:  out.AccessToken,
		RefreshToken: out.RefreshToken,
		ExpiresIn:    out.ExpiresIn,
		TokenType:    out.TokenType,
	}, nil
}

func (s *SupabaseProvider) Refresh(ctx context.Context, refreshToken string) (SessionTokens, error) {
	payload := map[string]string{"refresh_token": refreshToken}
	var out supabaseTokenResp
	status, err := s.doJSON(ctx, http.MethodPost, "/auth/v1/token?grant_type=refresh_token", s.anonKey, "", payload, &out)
	if err != nil {
		return SessionTokens{}, ErrProviderUnavailable
	}
	if status == http.StatusBadRequest || status == http.StatusUnauthorized {
		return SessionTokens{}, ErrInvalidCredentials
	}
	if status < 200 || status >= 300 || out.AccessToken == "" {
		return SessionTokens{}, ErrProviderUnavailable
	}
	return SessionTokens{
		AccessToken:  out.AccessToken,
		RefreshToken: out.RefreshToken,
		ExpiresIn:    out.ExpiresIn,
		TokenType:    out.TokenType,
	}, nil
}

func (s *SupabaseProvider) Logout(ctx context.Context, accessToken string) error {
	status, err := s.doJSON(ctx, http.MethodPost, "/auth/v1/logout", s.anonKey, accessToken, nil, nil)
	if err != nil {
		return ErrProviderUnavailable
	}
	if status == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if status < 200 || status >= 300 {
		return ErrProviderUnavailable
	}
	return nil
}

func (s *SupabaseProvider) VerifyEmail(ctx context.Context, email, token, verifyType string) (SessionTokens, error) {
	payload := map[string]string{
		"email": strings.ToLower(strings.TrimSpace(email)),
		"token": token,
		"type":  verifyType,
	}
	var out supabaseTokenResp
	status, err := s.doJSON(ctx, http.MethodPost, "/auth/v1/verify", s.anonKey, "", payload, &out)
	if err != nil {
		return SessionTokens{}, ErrProviderUnavailable
	}
	if status == http.StatusBadRequest || status == http.StatusUnauthorized || status == http.StatusForbidden {
		return SessionTokens{}, ErrInvalidOTP
	}
	if status < 200 || status >= 300 || out.AccessToken == "" {
		return SessionTokens{}, ErrProviderUnavailable
	}
	return SessionTokens{
		AccessToken:  out.AccessToken,
		RefreshToken: out.RefreshToken,
		ExpiresIn:    out.ExpiresIn,
		TokenType:    out.TokenType,
	}, nil
}

func (s *SupabaseProvider) ResendVerification(ctx context.Context, email string) error {
	payload := map[string]string{
		"type":  "signup",
		"email": strings.ToLower(strings.TrimSpace(email)),
	}
	status, err := s.doJSON(ctx, http.MethodPost, "/auth/v1/resend", s.anonKey, "", payload, nil)
	if err != nil {
		return ErrProviderUnavailable
	}
	if status < 200 || status >= 300 {
		return ErrProviderUnavailable
	}
	return nil
}

func (s *SupabaseProvider) ForgotPassword(ctx context.Context, email string) error {
	payload := map[string]string{
		"email": strings.ToLower(strings.TrimSpace(email)),
	}
	status, err := s.doJSON(ctx, http.MethodPost, "/auth/v1/recover", s.anonKey, "", payload, nil)
	if err != nil {
		return ErrProviderUnavailable
	}
	if status < 200 || status >= 300 {
		return ErrProviderUnavailable
	}
	return nil
}

func (s *SupabaseProvider) ResetPassword(ctx context.Context, accessToken, newPassword string) error {
	payload := map[string]string{"password": newPassword}
	status, err := s.doJSON(ctx, http.MethodPut, "/auth/v1/user", s.anonKey, accessToken, payload, nil)
	if err != nil {
		return ErrProviderUnavailable
	}
	if status == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if status < 200 || status >= 300 {
		return ErrProviderUnavailable
	}
	return nil
}

func (s *SupabaseProvider) CreateUser(ctx context.Context, req CreateProviderUserRequest) (ProviderUser, error) {
	payload := map[string]any{
		"email":         strings.ToLower(strings.TrimSpace(req.Email)),
		"password":      req.Password,
		"email_confirm": req.EmailConfirm,
		"user_metadata": map[string]string{"full_name": req.FullName},
	}
	var out struct {
		ID               string `json:"id"`
		Email            string `json:"email"`
		EmailConfirmedAt string `json:"email_confirmed_at"`
	}
	status, err := s.doJSON(ctx, http.MethodPost, "/auth/v1/admin/users", s.serviceRoleKey, s.serviceRoleKey, payload, &out)
	if err != nil {
		return ProviderUser{}, ErrProviderUnavailable
	}
	if status == http.StatusUnprocessableEntity || status == http.StatusConflict {
		return ProviderUser{}, ErrUserAlreadyExists
	}
	if status < 200 || status >= 300 || out.ID == "" {
		return ProviderUser{}, ErrProviderUnavailable
	}
	return ProviderUser{
		AuthSubject:   out.ID,
		Email:         out.Email,
		EmailVerified: out.EmailConfirmedAt != "",
		AAL:           "aal1",
	}, nil
}

func (s *SupabaseProvider) DeleteUser(ctx context.Context, authSubject string) error {
	path := fmt.Sprintf("/auth/v1/admin/users/%s", url.PathEscape(authSubject))
	status, err := s.doJSON(ctx, http.MethodDelete, path, s.serviceRoleKey, s.serviceRoleKey, nil, nil)
	if err != nil {
		return ErrProviderUnavailable
	}
	if status == http.StatusNotFound {
		return nil
	}
	if status < 200 || status >= 300 {
		return ErrProviderUnavailable
	}
	return nil
}

func (s *SupabaseProvider) GetUser(ctx context.Context, accessToken string) (ProviderUser, error) {
	var out struct {
		ID               string `json:"id"`
		Email            string `json:"email"`
		EmailConfirmedAt string `json:"email_confirmed_at"`
	}
	status, err := s.doJSON(ctx, http.MethodGet, "/auth/v1/user", s.anonKey, accessToken, nil, &out)
	if err != nil {
		return ProviderUser{}, ErrProviderUnavailable
	}
	if status == http.StatusUnauthorized {
		return ProviderUser{}, ErrUnauthorized
	}
	if status < 200 || status >= 300 || out.ID == "" {
		return ProviderUser{}, ErrProviderUnavailable
	}
	return ProviderUser{
		AuthSubject:   out.ID,
		Email:         out.Email,
		EmailVerified: out.EmailConfirmedAt != "",
	}, nil
}

func (s *SupabaseProvider) EnrollMFA(ctx context.Context, accessToken, friendlyName string) (MFAEnrollment, error) {
	payload := map[string]string{
		"factor_type":   "totp",
		"friendly_name": friendlyName,
	}
	var out struct {
		ID   string `json:"id"`
		TOTP struct {
			QRCode string `json:"qr_code"`
			Secret string `json:"secret"`
			URI    string `json:"uri"`
		} `json:"totp"`
	}
	status, err := s.doJSON(ctx, http.MethodPost, "/auth/v1/factors", s.anonKey, accessToken, payload, &out)
	if err != nil {
		return MFAEnrollment{}, ErrProviderUnavailable
	}
	if status == http.StatusUnauthorized {
		return MFAEnrollment{}, ErrUnauthorized
	}
	if status < 200 || status >= 300 || out.ID == "" {
		return MFAEnrollment{}, ErrProviderUnavailable
	}
	return MFAEnrollment{
		FactorID: out.ID,
		QRCode:   out.TOTP.QRCode,
		Secret:   out.TOTP.Secret,
		URI:      out.TOTP.URI,
	}, nil
}

func (s *SupabaseProvider) VerifyMFA(ctx context.Context, accessToken, factorID, code string) (SessionTokens, error) {
	challengePath := fmt.Sprintf("/auth/v1/factors/%s/challenge", url.PathEscape(factorID))
	var chOut struct {
		ID string `json:"id"`
	}
	status, err := s.doJSON(ctx, http.MethodPost, challengePath, s.anonKey, accessToken, nil, &chOut)
	if err != nil {
		return SessionTokens{}, ErrProviderUnavailable
	}
	if status == http.StatusUnauthorized {
		return SessionTokens{}, ErrUnauthorized
	}
	if status < 200 || status >= 300 || chOut.ID == "" {
		return SessionTokens{}, ErrProviderUnavailable
	}

	verifyPath := fmt.Sprintf("/auth/v1/factors/%s/verify", url.PathEscape(factorID))
	verifyPayload := map[string]string{
		"challenge_id": chOut.ID,
		"code":         code,
	}
	var tokOut supabaseTokenResp
	status, err = s.doJSON(ctx, http.MethodPost, verifyPath, s.anonKey, accessToken, verifyPayload, &tokOut)
	if err != nil {
		return SessionTokens{}, ErrProviderUnavailable
	}
	if status == http.StatusBadRequest || status == http.StatusUnauthorized || status == http.StatusUnprocessableEntity {
		return SessionTokens{}, ErrInvalidMFACode
	}
	if status < 200 || status >= 300 || tokOut.AccessToken == "" {
		return SessionTokens{}, ErrProviderUnavailable
	}
	return SessionTokens{
		AccessToken:  tokOut.AccessToken,
		RefreshToken: tokOut.RefreshToken,
		ExpiresIn:    tokOut.ExpiresIn,
		TokenType:    tokOut.TokenType,
		AAL:          "aal2",
	}, nil
}

func (s *SupabaseProvider) doJSON(ctx context.Context, method, path, apiKey, bearer string, reqBody any, respOut any) (int, error) {
	var bodyReader io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return 0, err
		}
		bodyReader = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, s.baseURL+path, bodyReader)
	if err != nil {
		return 0, err
	}
	req.Header.Set("apikey", apiKey)
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if respOut != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			return resp.StatusCode, err
		}
		if len(data) > 0 {
			if err := json.Unmarshal(data, respOut); err != nil {
				return resp.StatusCode, err
			}
		}
	}
	return resp.StatusCode, nil
}
