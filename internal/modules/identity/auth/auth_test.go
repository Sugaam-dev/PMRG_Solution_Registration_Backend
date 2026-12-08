package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func TestJWTVerifier_ValidAndInvalidTokens(t *testing.T) {
	issuer := "https://proj.supabase.co/auth/v1"
	audience := "authenticated"
	sub := uuid.NewString()

	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherECKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	keyFunc := func(tok *jwt.Token) (any, error) {
		switch tok.Header["kid"] {
		case "ec1":
			return &ecKey.PublicKey, nil
		case "rsa1":
			return &rsaKey.PublicKey, nil
		default:
			return nil, errors.New("unknown kid")
		}
	}

	verifier := NewJWTVerifier(issuer, audience, keyFunc)
	now := time.Now().UTC().Truncate(time.Second)

	sign := func(method jwt.SigningMethod, key any, kid string, claims rawClaims) string {
		tok := jwt.NewWithClaims(method, claims)
		if kid != "" {
			tok.Header["kid"] = kid
		}
		s, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	validClaims := func() rawClaims {
		return rawClaims{
			RegisteredClaims: jwt.RegisteredClaims{
				Issuer:    issuer,
				Subject:   sub,
				Audience:  jwt.ClaimStrings{audience},
				IssuedAt:  jwt.NewNumericDate(now),
				ExpiresAt: jwt.NewNumericDate(now.Add(10 * time.Minute)),
			},
			AAL: "aal1",
		}
	}

	t.Run("valid_es256", func(t *testing.T) {
		got, err := verifier.Verify(sign(jwt.SigningMethodES256, ecKey, "ec1", validClaims()))
		if err != nil || got.Subject != sub || got.AAL != "aal1" {
			t.Fatalf("expected valid ES256 token, got err=%v claims=%+v", err, got)
		}
	})

	t.Run("valid_rs256_aal2", func(t *testing.T) {
		c := validClaims()
		c.AAL = "aal2"
		got, err := verifier.Verify(sign(jwt.SigningMethodRS256, rsaKey, "rsa1", c))
		if err != nil || got.AAL != "aal2" {
			t.Fatalf("expected valid RS256 token, got err=%v claims=%+v", err, got)
		}
	})

	t.Run("reject_hs256_alg_confusion", func(t *testing.T) {
		tok := sign(jwt.SigningMethodHS256, []byte("hmac-secret"), "ec1", validClaims())
		if _, err := verifier.Verify(tok); err == nil {
			t.Fatal("expected HS256 token to be rejected")
		}
	})

	t.Run("reject_none_alg", func(t *testing.T) {
		tok := sign(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, "", validClaims())
		if _, err := verifier.Verify(tok); err == nil {
			t.Fatal("expected alg=none token to be rejected")
		}
	})

	t.Run("reject_invalid_signature", func(t *testing.T) {
		tok := sign(jwt.SigningMethodES256, otherECKey, "ec1", validClaims())
		if _, err := verifier.Verify(tok); err == nil {
			t.Fatal("expected invalid signature to be rejected")
		}
	})

	t.Run("reject_wrong_issuer", func(t *testing.T) {
		c := validClaims()
		c.Issuer = "https://evil.example.com/auth/v1"
		if _, err := verifier.Verify(sign(jwt.SigningMethodES256, ecKey, "ec1", c)); err == nil {
			t.Fatal("expected wrong issuer to be rejected")
		}
	})

	t.Run("reject_wrong_audience", func(t *testing.T) {
		c := validClaims()
		c.Audience = jwt.ClaimStrings{"anon"}
		if _, err := verifier.Verify(sign(jwt.SigningMethodES256, ecKey, "ec1", c)); err == nil {
			t.Fatal("expected wrong audience to be rejected")
		}
	})

	t.Run("reject_expired", func(t *testing.T) {
		c := validClaims()
		c.IssuedAt = jwt.NewNumericDate(now.Add(-20 * time.Minute))
		c.ExpiresAt = jwt.NewNumericDate(now.Add(-5 * time.Minute))
		if _, err := verifier.Verify(sign(jwt.SigningMethodES256, ecKey, "ec1", c)); err == nil {
			t.Fatal("expected expired token to be rejected")
		}
	})

	t.Run("reject_non_uuid_subject", func(t *testing.T) {
		c := validClaims()
		c.Subject = "not-a-uuid"
		if _, err := verifier.Verify(sign(jwt.SigningMethodES256, ecKey, "ec1", c)); err == nil {
			t.Fatal("expected non-UUID subject to be rejected")
		}
	})

	t.Run("reject_malformed_aal", func(t *testing.T) {
		c := validClaims()
		c.AAL = "aal99"
		if _, err := verifier.Verify(sign(jwt.SigningMethodES256, ecKey, "ec1", c)); err == nil {
			t.Fatal("expected invalid AAL to be rejected")
		}
	})
}

func TestRemoteJWKS_CachingAndBoundedRefresh(t *testing.T) {
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var fetchCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchCount.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{
				{
					"kty": "EC",
					"crv": "P-256",
					"kid": "k1",
					"x":   base64.RawURLEncoding.EncodeToString(ecKey.PublicKey.X.FillBytes(make([]byte, 32))),
					"y":   base64.RawURLEncoding.EncodeToString(ecKey.PublicKey.Y.FillBytes(make([]byte, 32))),
				},
			},
		})
	}))
	defer srv.Close()

	jwks := NewRemoteJWKS(srv.URL, 2*time.Second)
	verifier := NewJWTVerifier("iss", "authenticated", jwks.KeyFunc())
	now := time.Now().UTC().Truncate(time.Second)
	sub := uuid.NewString()

	tok := jwt.NewWithClaims(jwt.SigningMethodES256, rawClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    "iss",
			Subject:   sub,
			Audience:  jwt.ClaimStrings{"authenticated"},
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(5 * time.Minute)),
		},
	})
	tok.Header["kid"] = "k1"
	signed, _ := tok.SignedString(ecKey)

	// Multiple verifications should hit cache (1 fetch total).
	for i := 0; i < 5; i++ {
		if _, err := verifier.Verify(signed); err != nil {
			t.Fatalf("verify %d failed: %v", i, err)
		}
	}
	if got := fetchCount.Load(); got != 1 {
		t.Fatalf("expected 1 JWKS fetch, got %d", got)
	}

	// Unknown kid spam must be rate-limited by refreshCooldown (still 1 fetch).
	for i := 0; i < 5; i++ {
		badTok := jwt.NewWithClaims(jwt.SigningMethodES256, rawClaims{
			RegisteredClaims: jwt.RegisteredClaims{
				Issuer: "iss", Subject: sub, Audience: jwt.ClaimStrings{"authenticated"},
				IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(5 * time.Minute)),
			},
		})
		badTok.Header["kid"] = "unknown-kid"
		badSigned, _ := badTok.SignedString(ecKey)
		if _, err := verifier.Verify(badSigned); err == nil {
			t.Fatal("expected unknown kid to fail")
		}
	}
	if got := fetchCount.Load(); got != 1 {
		t.Fatalf("expected cooldown to prevent extra JWKS fetches, got %d", got)
	}
}

func TestSupabaseProvider_Contract(t *testing.T) {
	var lastAuthz, lastAPIKey, lastPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastAuthz = r.Header.Get("Authorization")
		lastAPIKey = r.Header.Get("apikey")
		lastPath = r.URL.RequestURI()

		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/auth/v1/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "at_123", "refresh_token": "rt_123", "expires_in": 900, "token_type": "bearer",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/auth/v1/admin/users":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": uuid.NewString(), "email": "u@example.com", "email_confirmed_at": "2026-01-01T00:00:00Z",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/auth/v1/factors":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "fac_1", "totp": map[string]string{"qr_code": "<svg/>", "secret": "SEC", "uri": "otpauth://totp/x"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/auth/v1/factors/fac_1/challenge":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "ch_1"})
		case r.Method == http.MethodPost && r.URL.Path == "/auth/v1/factors/fac_1/verify":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "at_aal2", "refresh_token": "rt_aal2", "expires_in": 900, "token_type": "bearer",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/auth/v1/user":
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method == http.MethodPost && r.URL.Path == "/auth/v1/logout":
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == http.MethodPost && r.URL.Path == "/auth/v1/recover":
			time.Sleep(200 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sp := NewSupabaseProvider(srv.URL, "anon-k", "srv-role-k", srv.URL+"/auth/v1/.well-known/jwks.json", 100*time.Millisecond)
	ctx := context.Background()

	toks, err := sp.Login(ctx, "User@Example.com", "pw")
	if err != nil || toks.AccessToken != "at_123" || lastAPIKey != "anon-k" || lastPath != "/auth/v1/token?grant_type=password" {
		t.Fatalf("unexpected login contract result: err=%v toks=%+v path=%s", err, toks, lastPath)
	}

	pu, err := sp.CreateUser(ctx, CreateProviderUserRequest{Email: "u@example.com", Password: "pw123456", EmailConfirm: true})
	if err != nil || pu.AuthSubject == "" || lastAPIKey != "srv-role-k" || lastAuthz != "Bearer srv-role-k" {
		t.Fatalf("unexpected admin create contract result: err=%v apiKey=%s", err, lastAPIKey)
	}

	mfa, err := sp.EnrollMFA(ctx, "at_123", "admin-totp")
	if err != nil || mfa.FactorID != "fac_1" || lastAuthz != "Bearer at_123" {
		t.Fatalf("unexpected enroll MFA result: err=%v mfa=%+v", err, mfa)
	}

	mfaToks, err := sp.VerifyMFA(ctx, "at_123", "fac_1", "123456")
	if err != nil || mfaToks.AccessToken != "at_aal2" || mfaToks.AAL != "aal2" {
		t.Fatalf("unexpected verify MFA result: err=%v toks=%+v", err, mfaToks)
	}

	if _, err := sp.GetUser(ctx, "bad"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on 401, got %v", err)
	}

	if err := sp.Logout(ctx, "at_123"); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("expected ErrProviderUnavailable on 500, got %v", err)
	}

	if err := sp.ForgotPassword(ctx, "u@example.com"); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("expected ErrProviderUnavailable on timeout, got %v", err)
	}
}

func TestLocalTestProviderUpdatePendingPassword(t *testing.T) {
	ctx := context.Background()
	lp, err := NewLocalTestProvider("local-test", "authenticated", 15*time.Minute)
	if err != nil {
		t.Fatalf("new local test provider: %v", err)
	}

	pending, err := lp.CreateUser(ctx, CreateProviderUserRequest{
		Email:        "pending@example.com",
		Password:     "OldPass!123",
		EmailConfirm: false,
		FullName:     "Pending User",
	})
	if err != nil {
		t.Fatalf("create pending user: %v", err)
	}

	if err := lp.UpdatePendingPassword(ctx, pending.AuthSubject, "NewPass!456"); err != nil {
		t.Fatalf("expected pending password update to succeed, got %v", err)
	}
	if _, err := lp.ConfirmRegistration(ctx, "pending@example.com", pending.AuthSubject); err != nil {
		t.Fatalf("confirm registration: %v", err)
	}
	if _, err := lp.Login(ctx, "pending@example.com", "NewPass!456"); err != nil {
		t.Fatalf("expected login with updated password to succeed, got %v", err)
	}
	if err := lp.UpdatePendingPassword(ctx, pending.AuthSubject, "Tamper!789"); !errors.Is(err, ErrUserAlreadyExists) {
		t.Fatalf("expected verified user pending update to return ErrUserAlreadyExists, got %v", err)
	}
}

func TestLocalTestProviderVerifyCurrentAndSetPassword(t *testing.T) {
	ctx := context.Background()
	lp, err := NewLocalTestProvider("local-test", "authenticated", 15*time.Minute)
	if err != nil {
		t.Fatalf("new local test provider: %v", err)
	}

	user, err := lp.CreateUser(ctx, CreateProviderUserRequest{
		Email:        "user@example.com",
		Password:     "OldPass!123",
		EmailConfirm: true,
		FullName:     "Verified User",
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	toks, err := lp.Login(ctx, "user@example.com", "OldPass!123")
	if err != nil {
		t.Fatalf("login: %v", err)
	}

	if err := lp.VerifyCurrentPassword(ctx, toks.AccessToken, "WrongPass!1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials on wrong current password, got %v", err)
	}
	if err := lp.VerifyCurrentPassword(ctx, toks.AccessToken, "OldPass!123"); err != nil {
		t.Fatalf("expected valid current password verification to pass, got %v", err)
	}
	if err := lp.SetPasswordBySubject(ctx, user.AuthSubject, "ResetPass!456"); err != nil {
		t.Fatalf("set password by subject: %v", err)
	}
	if _, err := lp.Login(ctx, "user@example.com", "OldPass!123"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("expected old password login to fail after password reset")
	}
	if _, err := lp.Login(ctx, "user@example.com", "ResetPass!456"); err != nil {
		t.Fatalf("expected login with reset password to succeed, got %v", err)
	}
}

// Keep math/big referenced cleanly across Go versions.
var _ = big.NewInt
