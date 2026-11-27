package auth

import (
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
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
	leeway   time.Duration
	now      func() time.Time
	parser   *jwt.Parser
}

// IssuerOption configures NewIssuer.
type IssuerOption func(*Issuer)

// WithIssuer sets the `iss` claim that is written and required (default "imgsearch").
func WithIssuer(iss string) IssuerOption { return func(i *Issuer) { i.issuer = iss } }

// WithAudience sets the `aud` claim that is written and required (default "imgsearch-web").
func WithAudience(aud string) IssuerOption { return func(i *Issuer) { i.audience = aud } }

// WithAccessTTL sets the token lifetime (default 15 minutes).
func WithAccessTTL(d time.Duration) IssuerOption { return func(i *Issuer) { i.ttl = d } }

// WithLeeway tolerates small clock differences when validating times (default 5 seconds).
func WithLeeway(d time.Duration) IssuerOption { return func(i *Issuer) { i.leeway = d } }

// WithClock replaces the time source (for tests).
func WithClock(now func() time.Time) IssuerOption { return func(i *Issuer) { i.now = now } }

const minSecretLen = 32

// NewIssuer creates an Issuer. The secret must be at least 32 bytes.
func NewIssuer(secret []byte, opts ...IssuerOption) (*Issuer, error) {
	if len(secret) < minSecretLen {
		return nil, fmt.Errorf("auth: JWT secret must be at least %d bytes", minSecretLen)
	}
	i := &Issuer{secret: secret, issuer: "imgsearch", audience: "imgsearch-web", ttl: 15 * time.Minute, leeway: 5 * time.Second, now: time.Now}
	for _, o := range opts {
		o(i)
	}
	i.parser = jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), // refuses `none` and algorithm confusion
		jwt.WithIssuer(i.issuer),
		jwt.WithAudience(i.audience),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(i.leeway),
		jwt.WithTimeFunc(i.now),
	)
	return i, nil
}

// AccessTTL returns the lifetime of issued tokens.
func (i *Issuer) AccessTTL() time.Duration { return i.ttl }

// Issue creates a signed access token for the user.
func (i *Issuer) Issue(u domain.User) (token string, expiresAt time.Time, err error) {
	now := i.now()
	expiresAt = now.Add(i.ttl)
	claims := Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    i.issuer,
			Subject:   u.ID.String(),
			Audience:  jwt.ClaimStrings{i.audience},
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			ID:        uuid.NewString(),
		},
		Role: u.Role,
	}
	token, err = jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(i.secret)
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
	if _, err := claims.UserID(); err != nil {
		return nil, errInvalid.Wrap(err)
	}
	return &claims, nil
}
