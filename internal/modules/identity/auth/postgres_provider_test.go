package auth

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func TestDeriveP256KeyDeterministicAndVerifiable(t *testing.T) {
	secret := strings.Repeat("a", 32)
	k1 := deriveP256Key(secret)
	k2 := deriveP256Key(secret)
	if k1.D.Cmp(k2.D) != 0 || k1.X.Cmp(k2.X) != 0 || k1.Y.Cmp(k2.Y) != 0 {
		t.Fatal("deriveP256Key must be deterministic for the same secret")
	}

	sub := uuid.NewString()
	now := time.Now().UTC()
	tok := jwt.NewWithClaims(jwt.SigningMethodES256, rawClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    "pmrg-postgres-auth",
			Subject:   sub,
			Audience:  jwt.ClaimStrings{"authenticated"},
			ExpiresAt: jwt.NewNumericDate(now.Add(15 * time.Minute)),
			IssuedAt:  jwt.NewNumericDate(now),
		},
		Email:     "user@example.com",
		AAL:       "aal1",
		SessionID: uuid.NewString(),
	})
	tok.Header["kid"] = "pmrg-pg-es256-1"
	signed, err := tok.SignedString(k1)
	if err != nil {
		t.Fatalf("sign ES256 token: %v", err)
	}

	verifier := NewJWTVerifier("pmrg-postgres-auth", "authenticated", func(token *jwt.Token) (any, error) {
		if token.Header["kid"] != "pmrg-pg-es256-1" {
			return nil, fmt.Errorf("unexpected kid")
		}
		return &k2.PublicKey, nil
	})
	claims, err := verifier.Verify(signed)
	if err != nil {
		t.Fatalf("verify derived ES256 token: %v", err)
	}
	if claims.Subject != sub || claims.Email != "user@example.com" || claims.AAL != "aal1" {
		t.Fatalf("unexpected verified claims: %+v", claims)
	}
}

func TestVerifyTOTPCode(t *testing.T) {
	raw := []byte("12345678901234567890")
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)
	now := time.Unix(1700000000, 0).UTC()

	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(now.Unix()/30))
	mac := hmac.New(sha1.New, raw)
	mac.Write(buf[:])
	sum := mac.Sum(nil)
	idx := sum[len(sum)-1] & 0x0f
	bin := (int(sum[idx]&0x7f) << 24) | (int(sum[idx+1]) << 16) | (int(sum[idx+2]) << 8) | int(sum[idx+3])
	code := fmt.Sprintf("%06d", bin%1_000_000)

	if !verifyTOTPCode(secret, code, now) {
		t.Fatal("expected valid TOTP code to verify")
	}
	if verifyTOTPCode(secret, "000000", now) && code != "000000" {
		t.Fatal("expected invalid TOTP code to be rejected")
	}
}
