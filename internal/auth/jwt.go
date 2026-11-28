package auth

import (
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

// Claims are the access-token claims: the registered ones (sub = user ID) plus the role.
type Claims struct {
	jwt.RegisteredClaims

	Role domain.Role `json:"role"`
}

// UserID returns the subject as UUID.
func (c *Claims) UserID() (uuid.UUID, error) { return uuid.Parse(c.Subject) }

// Issuer signs and verifies access tokens (JWT, HS256).
type Issuer struct {
	secret   []byte
	issuer   string
	audience string
	ttl      time.Duration
	now      func() time.Time
	parser   *jwt.Parser
}

const (
	minSecretLen = 32
	leeway       = 5 * time.Second // tolerated clock difference between replicas
)

// NewIssuer creates an Issuer that signs with cfg.JWTSecret (at least 32 bytes), writes and requires the claims
// iss = cfg.Issuer and aud = cfg.Audience, and issues tokens valid for cfg.AccessTTL. now is the time source; nil
// means [time.Now] (tests pass their own clock).
func NewIssuer(cfg config.Auth, now func() time.Time) (*Issuer, error) {
	if len(cfg.JWTSecret) < minSecretLen {
		return nil, fmt.Errorf("auth: JWT secret must be at least %d bytes", minSecretLen)
	}
	if now == nil {
		now = time.Now
	}
	i := &Issuer{
		secret:   []byte(cfg.JWTSecret),
		issuer:   cfg.Issuer,
		audience: cfg.Audience,
		ttl:      cfg.AccessTTL,
		now:      now,
	}
	i.parser = jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), // refuses `none` and algorithm confusion
		jwt.WithIssuer(i.issuer),
		jwt.WithAudience(i.audience),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(leeway),
		jwt.WithTimeFunc(i.now),
	)
	return i, nil
}

// Issue creates a signed access token for the user.
func (i *Issuer) Issue(u domain.User) (string, time.Time, error) {
	now := i.now()
	expiresAt := now.Add(i.ttl)
	claims := Claims{
		Issuer:    i.issuer,
		Subject:   u.ID.String(),
		Audience:  jwt.ClaimStrings{i.audience},
		IssuedAt:  jwt.NewNumericDate(now),
		NotBefore: jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(expiresAt),
		ID:        uuid.NewString(),
		Role:      u.Role,
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(i.secret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("auth: signing token: %w", err)
	}
	return token, expiresAt, nil
}

var (
	errExpired = domain.NewError(domain.KindUnauthorized, "token_expired", "the access token has expired")
	errInvalid = domain.NewError(domain.KindUnauthorized, "unauthorized", "invalid or missing access token")
)

// Parse verifies signature, algorithm, issuer, audience and times and returns the claims. All
// failures are domain errors of kind unauthorized.
func (i *Issuer) Parse(token string) (*Claims, error) {
	var claims Claims
	t, err := i.parser.ParseWithClaims(token, &claims, func(*jwt.Token) (any, error) { return i.secret, nil })
	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return nil, errExpired.Wrap(err)
		}
		return nil, errInvalid.Wrap(err)
	}
	if !t.Valid || !claims.Role.Valid() {
		return nil, errInvalid
	}
	if _, err = claims.UserID(); err != nil {
		return nil, errInvalid.Wrap(err)
	}
	return &claims, nil
}
