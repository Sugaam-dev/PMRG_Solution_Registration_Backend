package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

var allowedJWTAlgs = []string{"ES256", "RS256"}

// JWTVerifier validates asymmetric JWTs (ES256/RS256) against a Keyfunc,
// enforcing issuer, audience, expiration, subject UUID, and iat leeway.
type JWTVerifier struct {
	issuer   string
	audience string
	keyFunc  jwt.Keyfunc
}

// NewJWTVerifier creates a JWTVerifier for the expected issuer and audience.
func NewJWTVerifier(issuer, audience string, keyFunc jwt.Keyfunc) *JWTVerifier {
	return &JWTVerifier{
		issuer:   issuer,
		audience: audience,
		keyFunc:  keyFunc,
	}
}

type rawClaims struct {
	jwt.RegisteredClaims
	Email     string `json:"email"`
	AAL       string `json:"aal"`
	SessionID string `json:"session_id"`
}

// Verify parses and validates tokenString, returning VerifiedClaims on success.
func (v *JWTVerifier) Verify(tokenString string) (VerifiedClaims, error) {
	if tokenString == "" || v.keyFunc == nil {
		return VerifiedClaims{}, ErrUnauthorized
	}

	var claims rawClaims
	token, err := jwt.ParseWithClaims(
		tokenString,
		&claims,
		v.keyFunc,
		jwt.WithValidMethods(allowedJWTAlgs),
		jwt.WithIssuer(v.issuer),
		jwt.WithAudience(v.audience),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(30*time.Second),
	)
	if err != nil || !token.Valid {
		return VerifiedClaims{}, ErrUnauthorized
	}

	if claims.Subject == "" {
		return VerifiedClaims{}, ErrUnauthorized
	}
	if _, err := uuid.Parse(claims.Subject); err != nil {
		return VerifiedClaims{}, ErrUnauthorized
	}
	if claims.IssuedAt == nil || claims.ExpiresAt == nil {
		return VerifiedClaims{}, ErrUnauthorized
	}
	// Reject tokens whose iat is more than 30s in the future.
	if claims.IssuedAt.Time.After(time.Now().Add(30 * time.Second)) {
		return VerifiedClaims{}, ErrUnauthorized
	}

	aal := claims.AAL
	if aal == "" {
		aal = "aal1"
	}
	if aal != "aal1" && aal != "aal2" {
		return VerifiedClaims{}, ErrUnauthorized
	}

	return VerifiedClaims{
		Subject:   claims.Subject,
		Email:     claims.Email,
		SessionID: claims.SessionID,
		AAL:       aal,
		IssuedAt:  claims.IssuedAt.Time.UTC(),
		ExpiresAt: claims.ExpiresAt.Time.UTC(),
	}, nil
}

// RemoteJWKS fetches and caches asymmetric public keys from a JWKS endpoint
// with bounded TTL and refresh cooldowns to prevent unbounded outbound requests.
type RemoteJWKS struct {
	jwksURL         string
	client          *http.Client
	cacheTTL        time.Duration
	refreshCooldown time.Duration

	mu          sync.RWMutex
	keys        map[string]crypto.PublicKey
	lastFetch   time.Time
	lastAttempt time.Time
}

// NewRemoteJWKS constructs a bounded-cache JWKS key provider.
func NewRemoteJWKS(jwksURL string, timeout time.Duration) *RemoteJWKS {
	return &RemoteJWKS{
		jwksURL:         jwksURL,
		client:          &http.Client{Timeout: timeout},
		cacheTTL:        5 * time.Minute,
		refreshCooldown: 30 * time.Second,
		keys:            make(map[string]crypto.PublicKey),
	}
}

// KeyFunc returns a jwt.Keyfunc backed by the bounded JWKS cache.
func (r *RemoteJWKS) KeyFunc() jwt.Keyfunc {
	return func(token *jwt.Token) (any, error) {
		kid, _ := token.Header["kid"].(string)

		r.mu.RLock()
		key, ok := r.keys[kid]
		fresh := time.Since(r.lastFetch) < r.cacheTTL
		r.mu.RUnlock()

		if ok && fresh {
			return key, nil
		}

		if err := r.refresh(context.Background(), !ok); err != nil && !ok {
			return nil, err
		}

		r.mu.RLock()
		defer r.mu.RUnlock()
		key, ok = r.keys[kid]
		if !ok {
			return nil, fmt.Errorf("unknown jwk kid %q", kid)
		}
		return key, nil
	}
}

func (r *RemoteJWKS) refresh(ctx context.Context, forceOnUnknown bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := time.Now()
	if now.Sub(r.lastFetch) < r.cacheTTL && !forceOnUnknown {
		return nil
	}
	if !r.lastAttempt.IsZero() && now.Sub(r.lastAttempt) < r.refreshCooldown {
		return errors.New("jwks refresh cooldown active")
	}
	r.lastAttempt = now

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.jwksURL, nil)
	if err != nil {
		return err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("jwks endpoint returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}

	var doc struct {
		Keys []jwkKey `json:"keys"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return err
	}

	parsed := make(map[string]crypto.PublicKey, len(doc.Keys))
	for _, k := range doc.Keys {
		pub, err := k.toPublicKey()
		if err != nil {
			continue
		}
		parsed[k.Kid] = pub
	}
	if len(parsed) == 0 {
		return errors.New("jwks contained no supported keys")
	}

	r.keys = parsed
	r.lastFetch = now
	return nil
}

type jwkKey struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	Kid string `json:"kid"`
	X   string `json:"x"`
	Y   string `json:"y"`
	N   string `json:"n"`
	E   string `json:"e"`
}

func (k jwkKey) toPublicKey() (crypto.PublicKey, error) {
	switch k.Kty {
	case "EC":
		if k.Crv != "P-256" {
			return nil, fmt.Errorf("unsupported curve %q", k.Crv)
		}
		xb, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil {
			return nil, err
		}
		yb, err := base64.RawURLEncoding.DecodeString(k.Y)
		if err != nil {
			return nil, err
		}
		return &ecdsa.PublicKey{
			Curve: elliptic.P256(),
			X:     new(big.Int).SetBytes(xb),
			Y:     new(big.Int).SetBytes(yb),
		}, nil
	case "RSA":
		nb, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil {
			return nil, err
		}
		eb, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil {
			return nil, err
		}
		eVal := 0
		for _, b := range eb {
			eVal = (eVal << 8) | int(b)
		}
		if eVal == 0 {
			return nil, errors.New("invalid rsa exponent")
		}
		return &rsa.PublicKey{
			N: new(big.Int).SetBytes(nb),
			E: eVal,
		}, nil
	default:
		return nil, fmt.Errorf("unsupported kty %q", k.Kty)
	}
}
