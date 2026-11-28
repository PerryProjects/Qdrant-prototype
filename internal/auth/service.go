package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/mail"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

// refreshTokenBytes is the entropy of a refresh token (256 bit).
const refreshTokenBytes = 32

type (
	// UserStore persists users (consumer-defined; implemented by infra/postgres).
	UserStore interface {
		Create(ctx context.Context, u domain.User) (domain.User, error)
		GetByEmail(ctx context.Context, email string) (domain.User, error)
		GetByID(ctx context.Context, id uuid.UUID) (domain.User, error)
		Count(ctx context.Context) (int64, error)
	}
	// TokenStore persists refresh tokens (consumer-defined; implemented by infra/postgres).
	TokenStore interface {
		Create(ctx context.Context, t domain.RefreshToken) error
		GetByHash(ctx context.Context, hash string) (domain.RefreshToken, error)
		Rotate(ctx context.Context, oldID uuid.UUID, next domain.RefreshToken) error
		Revoke(ctx context.Context, id uuid.UUID) error
		RevokeAllForUser(ctx context.Context, userID uuid.UUID) error
	}
)

// Deps are the Service's dependencies.
type Deps struct {
	Users  UserStore
	Tokens TokenStore
	Hasher Hasher
	Issuer *Issuer
	Log    *zap.SugaredLogger
}

// Service implements sign-in, refresh-token rotation and user creation.
type Service struct {
	Deps

	refreshTTL time.Duration
	now        func() time.Time
	dummyHash  string // verified for unknown users so response time does not reveal which e-mails exist
}

// ServiceOption configures NewService.
type ServiceOption func(*Service)

// WithRefreshTTL sets the lifetime of refresh tokens (default 7 days).
func WithRefreshTTL(d time.Duration) ServiceOption { return func(s *Service) { s.refreshTTL = d } }

// WithServiceClock replaces the time source (for tests).
func WithServiceClock(now func() time.Time) ServiceOption { return func(s *Service) { s.now = now } }

const (
	minPasswordLen = 10
	maxPasswordLen = 128
	maxLoginLen    = 256 // longer inputs are rejected before hashing (cheap DoS protection)
	// reuseGrace is how long after a rotation the old refresh token still yields an access token (but no
	// new refresh token) instead of being treated as stolen. It absorbs races between browser tabs and
	// between replicas.
	reuseGrace = 10 * time.Second
)

var (
	errInvalidCredentials = domain.NewError(
		domain.KindUnauthorized,
		"invalid_credentials",
		"e-mail or password is wrong",
	)
	errInvalidRefresh = domain.NewError(
		domain.KindUnauthorized,
		"invalid_refresh_token",
		"the session has expired, please sign in again",
	)
)

// NewService creates the service.
func NewService(deps Deps, opts ...ServiceOption) (*Service, error) {
	s := &Service{Deps: deps, refreshTTL: 7 * 24 * time.Hour, now: time.Now}
	for _, o := range opts {
		o(s)
	}
	h, err := deps.Hasher.Hash("not-a-real-password")
	if err != nil {
		return nil, err
	}
	s.dummyHash = h
	return s, nil
}

// Session is the result of a successful authentication.
type Session struct {
	User        domain.User
	AccessToken string
	ExpiresIn   time.Duration
	// RefreshToken is the new opaque refresh token; empty when none must be (re)issued.
	RefreshToken   string
	RefreshExpires time.Time
}

// Login verifies the credentials.
func (s *Service) Login(ctx context.Context, email, password string) (Session, error) {
	email = domain.NormalizeEmail(email)
	if email == "" || password == "" || len(email) > maxLoginLen || len(password) > maxLoginLen {
		return Session{}, errInvalidCredentials
	}
	u, err := s.Users.GetByEmail(ctx, email)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		_, _ = s.Hasher.Verify(password, s.dummyHash) // equalize timing
		return Session{}, errInvalidCredentials
	case err != nil:
		return Session{}, err
	}
	ok, err := s.Hasher.Verify(password, u.PasswordHash)
	if err != nil {
		s.Log.Errorw("stored password hash is unusable", "user_id", u.ID, "err", err)
		return Session{}, errInvalidCredentials
	}
	if !ok || u.Disabled() {
		return Session{}, errInvalidCredentials
	}
	return s.newSession(ctx, u, true)
}

// Refresh exchanges a refresh token for a new access token and rotates the refresh token.
func (s *Service) Refresh(ctx context.Context, token string) (Session, error) {
	if token == "" || len(token) > maxLoginLen {
		return Session{}, errInvalidRefresh
	}
	rec, err := s.Tokens.GetByHash(ctx, hashToken(token))
	if errors.Is(err, domain.ErrNotFound) {
		return Session{}, errInvalidRefresh
	}
	if err != nil {
		return Session{}, err
	}
	now := s.now()
	if rec.RevokedAt != nil {
		return s.handleRevoked(ctx, rec, now)
	}
	if !now.Before(rec.ExpiresAt) {
		return Session{}, errInvalidRefresh
	}
	u, err := s.Users.GetByID(ctx, rec.UserID)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return Session{}, err
	}
	if err != nil || u.Disabled() {
		_ = s.Tokens.Revoke(ctx, rec.ID)
		return Session{}, errInvalidRefresh
	}

	next, raw, err := s.newRefreshToken(u.ID, now)
	if err != nil {
		return Session{}, err
	}
	if err = s.Tokens.Rotate(ctx, rec.ID, next); err != nil {
		if errors.Is(err, domain.ErrConflict) {
			return s.lostRotationRace(ctx, rec, u)
		}
		return Session{}, err
	}
	access, exp, err := s.Issuer.Issue(u)
	if err != nil {
		return Session{}, err
	}
	return Session{
		User:           u,
		AccessToken:    access,
		ExpiresIn:      exp.Sub(s.now()).Round(time.Second),
		RefreshToken:   raw,
		RefreshExpires: next.ExpiresAt,
	}, nil
}

// lostRotationRace handles a refresh whose rotation conflicted: the token was revoked after it was read. If a
// concurrent refresh with the same token replaced it (two tabs), this caller gets an access token but no new
// cookie. If it was revoked for another reason (a logout, a disabled account) the session is over and must not
// receive a new access token.
func (s *Service) lostRotationRace(ctx context.Context, rec domain.RefreshToken, u domain.User) (Session, error) {
	now, err := s.Tokens.GetByHash(ctx, rec.Hash)
	if err != nil || now.ReplacedBy == nil {
		return Session{}, errInvalidRefresh
	}
	return s.accessOnly(u)
}

// handleRevoked deals with a presented token that was already used. Within the grace window after a
// normal rotation it is a harmless race (two tabs): the caller gets an access token but no new refresh
// token. Later it indicates a leaked token, so every session of that user is ended.
func (s *Service) handleRevoked(ctx context.Context, rec domain.RefreshToken, now time.Time) (Session, error) {
	if rec.ReplacedBy != nil && now.Sub(*rec.RevokedAt) <= reuseGrace {
		if u, err := s.Users.GetByID(ctx, rec.UserID); err == nil && !u.Disabled() {
			return s.accessOnly(u)
		}
		return Session{}, errInvalidRefresh
	}
	s.Log.Warnw("refresh token reuse detected, revoking all sessions of the user", "user_id", rec.UserID)
	if err := s.Tokens.RevokeAllForUser(ctx, rec.UserID); err != nil {
		s.Log.Errorw("revoking user sessions failed", "user_id", rec.UserID, "err", err)
	}
	return Session{}, errInvalidRefresh
}

// Logout revokes the refresh token. It is idempotent and never reveals whether the token existed.
func (s *Service) Logout(ctx context.Context, token string) error {
	if token == "" || len(token) > maxLoginLen {
		return nil
	}
	rec, err := s.Tokens.GetByHash(ctx, hashToken(token))
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.Tokens.Revoke(ctx, rec.ID)
}

// Me returns the current account of a token subject. A disabled or deleted account is treated as
// unauthenticated, so a still-valid access token stops working for it once the account is gone.
func (s *Service) Me(ctx context.Context, id uuid.UUID) (domain.User, error) {
	u, err := s.Users.GetByID(ctx, id)
	if errors.Is(err, domain.ErrNotFound) || (err == nil && u.Disabled()) {
		return domain.User{}, domain.NewError(
			domain.KindUnauthorized,
			"unauthorized",
			"invalid or missing access token",
		)
	}
	return u, err
}

// CreateUser validates and stores a new account.
func (s *Service) CreateUser(ctx context.Context, email, password string, role domain.Role) (domain.User, error) {
	email = domain.NormalizeEmail(email)
	if _, err := mail.ParseAddress(email); err != nil || len(email) > 254 {
		return domain.User{}, domain.NewError(domain.KindInvalid, "invalid_email", "the e-mail address is not valid")
	}
	if len(password) < minPasswordLen || len(password) > maxPasswordLen {
		return domain.User{}, domain.NewError(domain.KindInvalid, "invalid_password",
			fmt.Sprintf("the password must be %d to %d characters long", minPasswordLen, maxPasswordLen))
	}
	if !role.Valid() {
		return domain.User{}, domain.NewError(
			domain.KindInvalid,
			"invalid_role",
			"the role must be \"user\" or \"admin\"",
		)
	}
	hash, err := s.Hasher.Hash(password)
	if err != nil {
		return domain.User{}, err
	}
	return s.Users.Create(ctx, domain.User{ID: uuid.New(), Email: email, PasswordHash: hash, Role: role})
}

// Bootstrap creates the first administrator when no user exists yet. It reports whether it did.
func (s *Service) Bootstrap(ctx context.Context, email, password string) (bool, error) {
	n, err := s.Users.Count(ctx)
	if err != nil || n > 0 {
		return false, err
	}
	if _, err = s.CreateUser(ctx, email, password, domain.RoleAdmin); err != nil {
		if errors.Is(err, domain.ErrConflict) { // another replica was faster
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *Service) newSession(ctx context.Context, u domain.User, withRefresh bool) (Session, error) {
	access, exp, err := s.Issuer.Issue(u)
	if err != nil {
		return Session{}, err
	}
	sess := Session{User: u, AccessToken: access, ExpiresIn: exp.Sub(s.now()).Round(time.Second)}
	if withRefresh {
		rec, raw, tokErr := s.newRefreshToken(u.ID, s.now())
		if tokErr != nil {
			return Session{}, tokErr
		}
		if err = s.Tokens.Create(ctx, rec); err != nil {
			return Session{}, err
		}
		sess.RefreshToken, sess.RefreshExpires = raw, rec.ExpiresAt
	}
	return sess, nil
}

func (s *Service) accessOnly(u domain.User) (Session, error) {
	access, exp, err := s.Issuer.Issue(u)
	if err != nil {
		return Session{}, err
	}
	return Session{User: u, AccessToken: access, ExpiresIn: exp.Sub(s.now()).Round(time.Second)}, nil
}

func (s *Service) newRefreshToken(userID uuid.UUID, now time.Time) (domain.RefreshToken, string, error) {
	buf := make([]byte, refreshTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return domain.RefreshToken{}, "", fmt.Errorf("auth: refresh token: %w", err)
	}
	raw := base64.RawURLEncoding.EncodeToString(buf)
	return domain.RefreshToken{
		ID:        uuid.New(),
		UserID:    userID,
		Hash:      hashToken(raw),
		ExpiresAt: now.Add(s.refreshTTL),
	}, raw, nil
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
