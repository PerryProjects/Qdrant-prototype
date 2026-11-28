package auth_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/perryprojects/qdrant-prototype/internal/auth"
	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
)

func secret() []byte { return []byte(strings.Repeat("s3cr3t-", 6)) } // 42 bytes

// issuer builds an Issuer from the default settings with the test secret and clock; change adjusts the settings.
func issuer(t *testing.T, now func() time.Time, change func(*config.Auth)) *auth.Issuer {
	t.Helper()
	cfg := config.Default().Auth
	cfg.JWTSecret = string(secret())
	if change != nil {
		change(&cfg)
	}
	iss, err := auth.NewIssuer(cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	return iss
}

// ---- Hasher -------------------------------------------------------------------------------

func fastHasher() *auth.Argon2id {
	return &auth.Argon2id{MemoryKiB: 64, Iterations: 1, Parallelism: 1}
}

func TestArgon2idRoundTrip(t *testing.T) {
	t.Parallel()
	h := fastHasher()
	enc, err := h.Hash("correct horse battery")
	if err != nil || !strings.HasPrefix(enc, "$argon2id$v=19$m=64,t=1,p=1$") {
		t.Fatalf("encoded = %q, %v", enc, err)
	}
	if ok, verr := h.Verify("correct horse battery", enc); verr != nil || !ok {
		t.Fatalf("verify own hash: %v %v", ok, verr)
	}
	if ok, _ := h.Verify("wrong", enc); ok {
		t.Fatal("wrong password accepted")
	}
	enc2, _ := h.Hash("correct horse battery")
	if enc == enc2 {
		t.Fatal("hashes must be salted")
	}
	// The parameters are read from the hash, so a stronger hasher still verifies old hashes.
	if ok, verr := auth.NewArgon2id().Verify("correct horse battery", enc); verr != nil || !ok {
		t.Fatalf("hash created with other parameters must verify: %v %v", ok, verr)
	}
}

func TestArgon2idRejectsMalformedHashes(t *testing.T) {
	t.Parallel()
	h := fastHasher()
	for _, bad := range []string{
		"", "plaintext", "$bcrypt$x", "$argon2id$v=19$m=64,t=1,p=1$onlysalt",
		"$argon2id$v=18$m=64,t=1,p=1$c2FsdA$aGFzaA",
		"$argon2id$v=19$m=999999999,t=1,p=1$c2FsdA$aGFzaA", // absurd memory cost
		"$argon2id$v=19$m=64,t=0,p=1$c2FsdA$aGFzaA",
		"$argon2id$v=19$m=64,t=1,p=1$!!!$aGFzaA",
	} {
		if ok, err := h.Verify("x", bad); ok || err == nil {
			t.Errorf("Verify(%q) = %v, %v; want an error", bad, ok, err)
		}
	}
}

// ---- JWT ----------------------------------------------------------------------------------

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)} }
func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *clock) Advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func testUser() domain.User {
	return domain.User{ID: uuid.New(), Email: "a@example.com", Role: domain.RoleAdmin}
}

func TestIssuerRoundTrip(t *testing.T) {
	t.Parallel()
	clk := newClock()
	iss := issuer(t, clk.Now, func(c *config.Auth) { c.AccessTTL = time.Minute })
	u := testUser()
	tok, exp, err := iss.Issue(u)
	if err != nil || !exp.Equal(clk.Now().Add(time.Minute)) {
		t.Fatalf("%v %v", exp, err)
	}
	claims, err := iss.Parse(tok)
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := claims.UserID(); id != u.ID || claims.Role != domain.RoleAdmin || claims.ID == "" ||
		claims.Issuer != "imgsearch" {
		t.Fatalf("claims = %+v", claims)
	}
}

func TestIssuerRejectsBadTokens(t *testing.T) {
	t.Parallel()
	clk := newClock()
	iss := issuer(t, clk.Now, func(c *config.Auth) { c.AccessTTL = time.Minute })
	good, _, _ := iss.Issue(testUser())

	other := issuer(t, clk.Now, func(c *config.Auth) { c.JWTSecret = strings.Repeat("x", 40) })
	otherSig, _, _ := other.Issue(testUser())
	wrongIss := issuer(t, clk.Now, func(c *config.Auth) { c.Issuer = "evil" })
	wrongIssTok, _, _ := wrongIss.Issue(testUser())
	wrongAud := issuer(t, clk.Now, func(c *config.Auth) { c.Audience = "other-app" })
	wrongAudTok, _, _ := wrongAud.Issue(testUser())

	mk := func(method jwt.SigningMethod, key any, c jwt.Claims) string {
		s, err := jwt.NewWithClaims(method, c).SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	base := func() jwt.MapClaims {
		return jwt.MapClaims{"iss": "imgsearch", "aud": "imgsearch-web", "sub": uuid.NewString(), "role": "admin",
			"iat": clk.Now().Unix(), "nbf": clk.Now().Unix(), "exp": clk.Now().Add(time.Minute).Unix()}
	}
	noExp := base()
	delete(noExp, "exp")
	badRole := base()
	badRole["role"] = "root"
	badSub := base()
	badSub["sub"] = "not-a-uuid"

	// A token with alg=none must never be accepted.
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	body, _ := json.Marshal(base())
	none := hdr + "." + base64.RawURLEncoding.EncodeToString(body) + "."

	// Tamper with the payload of a valid token (elevate role) without re-signing.
	parts := strings.Split(good, ".")
	forged, _ := json.Marshal(
		map[string]any{
			"iss":  "imgsearch",
			"aud":  "imgsearch-web",
			"sub":  uuid.NewString(),
			"role": "admin",
			"exp":  clk.Now().Add(time.Hour).Unix(),
		},
	)
	tampered := parts[0] + "." + base64.RawURLEncoding.EncodeToString(forged) + "." + parts[2]

	for name, tok := range map[string]string{
		"empty":            "",
		"garbage":          "not.a.jwt",
		"alg none":         none,
		"HS512 not HS256":  mk(jwt.SigningMethodHS512, secret(), base()),
		"foreign secret":   otherSig,
		"wrong issuer":     wrongIssTok,
		"wrong audience":   wrongAudTok,
		"no expiry":        mk(jwt.SigningMethodHS256, secret(), noExp),
		"unknown role":     mk(jwt.SigningMethodHS256, secret(), badRole),
		"subject not uuid": mk(jwt.SigningMethodHS256, secret(), badSub),
		"tampered payload": tampered,
	} {
		if _, err := iss.Parse(tok); !errors.Is(err, domain.ErrUnauthorized) {
			t.Errorf("%s: want unauthorized error, got %v", name, err)
		}
	}

	// Expiry honours the leeway: still valid just inside it, expired after.
	clk.Advance(time.Minute + 3*time.Second)
	if _, err := iss.Parse(good); err != nil {
		t.Errorf("within the 5s leeway the token is still valid: %v", err)
	}
	clk.Advance(10 * time.Second)
	_, err := iss.Parse(good)
	if e, ok := errors.AsType[*domain.Error](err); !ok || e.Code != "token_expired" {
		t.Errorf("expired token must report token_expired, got %v", err)
	}
}

func TestIssuerRequiresStrongSecret(t *testing.T) {
	t.Parallel()
	if _, err := auth.NewIssuer(config.Auth{JWTSecret: "short"}, nil); err == nil {
		t.Fatal("short secrets must be rejected")
	}
}

// ---- Service ------------------------------------------------------------------------------

type memUsers struct {
	mu   sync.Mutex
	byID map[uuid.UUID]domain.User
}

func newMemUsers() *memUsers { return &memUsers{byID: map[uuid.UUID]domain.User{}} }
func (m *memUsers) Create(_ context.Context, u domain.User) (domain.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.byID {
		if e.Email == u.Email {
			return domain.User{}, domain.NewError(domain.KindConflict, "email_taken", "taken")
		}
	}
	u.CreatedAt = time.Now()
	m.byID[u.ID] = u
	return u, nil
}
func (m *memUsers) GetByEmail(_ context.Context, email string) (domain.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, u := range m.byID {
		if u.Email == domain.NormalizeEmail(email) {
			return u, nil
		}
	}
	return domain.User{}, domain.NewError(domain.KindNotFound, "not_found", "user not found")
}
func (m *memUsers) GetByID(_ context.Context, id uuid.UUID) (domain.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if u, ok := m.byID[id]; ok {
		return u, nil
	}
	return domain.User{}, domain.NewError(domain.KindNotFound, "not_found", "user not found")
}
func (m *memUsers) Count(context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return int64(len(m.byID)), nil
}

type memTokens struct {
	mu   sync.Mutex
	byID map[uuid.UUID]*domain.RefreshToken
	clk  *clock
	// beforeRotate runs once, without the lock, right before the next Rotate: it lets a test put another request
	// between a refresh's token lookup and its rotation.
	beforeRotate func()
}

func (m *memTokens) Create(_ context.Context, t domain.RefreshToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.byID[t.ID] = &t
	return nil
}
func (m *memTokens) GetByHash(_ context.Context, h string) (domain.RefreshToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.byID {
		if t.Hash == h {
			return *t, nil
		}
	}
	return domain.RefreshToken{}, domain.NewError(domain.KindNotFound, "not_found", "nf")
}
func (m *memTokens) Rotate(_ context.Context, oldID uuid.UUID, next domain.RefreshToken) error {
	if hook := m.beforeRotate; hook != nil {
		m.beforeRotate = nil
		hook()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.byID[oldID]
	if old == nil || old.RevokedAt != nil {
		return domain.NewError(domain.KindConflict, "token_used", "used")
	}
	now := m.clk.Now()
	old.RevokedAt, old.ReplacedBy = &now, &next.ID
	m.byID[next.ID] = &next
	return nil
}
func (m *memTokens) Revoke(_ context.Context, id uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t := m.byID[id]; t != nil && t.RevokedAt == nil {
		now := m.clk.Now()
		t.RevokedAt = &now
	}
	return nil
}
func (m *memTokens) RevokeAllForUser(_ context.Context, uid uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clk.Now()
	for _, t := range m.byID {
		if t.UserID == uid && t.RevokedAt == nil {
			t.RevokedAt = &now
		}
	}
	return nil
}
func (m *memTokens) live(uid uuid.UUID) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, t := range m.byID {
		if t.UserID == uid && t.RevokedAt == nil {
			n++
		}
	}
	return n
}

// countingHasher wraps the real hasher and counts Verify calls.
type countingHasher struct {
	auth.Hasher

	mu       sync.Mutex
	verifies int
}

func (c *countingHasher) Verify(p, e string) (bool, error) {
	c.mu.Lock()
	c.verifies++
	c.mu.Unlock()
	return c.Hasher.Verify(p, e)
}

type fixture struct {
	svc    *auth.Service
	users  *memUsers
	tokens *memTokens
	clk    *clock
	hasher *countingHasher
	user   domain.User
}

const password = "a-long-enough-password"

func newFixture(t *testing.T) *fixture {
	t.Helper()
	clk := newClock()
	f := &fixture{
		clk:    clk,
		users:  newMemUsers(),
		tokens: &memTokens{byID: map[uuid.UUID]*domain.RefreshToken{}, clk: clk},
	}
	f.hasher = &countingHasher{Hasher: fastHasher()}
	iss := issuer(t, clk.Now, func(c *config.Auth) { c.AccessTTL = 15 * time.Minute })
	var err error
	f.svc, err = auth.NewService(
		auth.Deps{Users: f.users, Tokens: f.tokens, Hasher: f.hasher, Issuer: iss, Log: logging.Nop(), Now: clk.Now},
		24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	f.user, err = f.svc.CreateUser(context.Background(), "Alice@Example.com", password, domain.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	f.hasher.verifies = 0
	return f
}

func TestLogin(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	s, err := f.svc.Login(ctx, "  alice@example.com ", password)
	if err != nil || s.AccessToken == "" || s.RefreshToken == "" || s.ExpiresIn != 15*time.Minute ||
		s.User.ID != f.user.ID {
		t.Fatalf("login: %+v, %v", s, err)
	}
	if f.tokens.live(f.user.ID) != 1 {
		t.Fatal("exactly one refresh token must be stored")
	}
	for name, tc := range map[string][2]string{
		"wrong password": {"alice@example.com", "wrong-password-xx"},
		"unknown user":   {"nobody@example.com", password},
		"empty password": {"alice@example.com", ""},
		"huge password":  {"alice@example.com", strings.Repeat("x", 100_000)},
	} {
		if _, err = f.svc.Login(ctx, tc[0], tc[1]); !errors.Is(err, domain.ErrUnauthorized) {
			t.Errorf("%s: want unauthorized, got %v", name, err)
		} else if e, _ := errors.AsType[*domain.Error](err); e.Code != "invalid_credentials" {
			t.Errorf("%s: all failures must look the same, got code %q", name, e.Code)
		}
	}
}

func TestLoginDoesNotRevealWhichEmailsExist(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	before := f.hasher.verifies
	_, _ = f.svc.Login(context.Background(), "nobody@example.com", password)
	if f.hasher.verifies != before+1 {
		t.Fatalf(
			"an unknown user must still cost one hash verification (got %d), otherwise timing reveals it",
			f.hasher.verifies-before,
		)
	}
}

func TestDisabledUserCannotLoginOrRefresh(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	s, _ := f.svc.Login(ctx, "alice@example.com", password)
	now := f.clk.Now()
	u := f.users.byID[f.user.ID]
	u.DisabledAt = &now
	f.users.byID[f.user.ID] = u
	if _, err := f.svc.Login(ctx, "alice@example.com", password); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("disabled login: %v", err)
	}
	if _, err := f.svc.Refresh(ctx, s.RefreshToken); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("disabled refresh: %v", err)
	}
	if f.tokens.live(f.user.ID) != 0 {
		t.Fatal("the token of a disabled user must be revoked")
	}
}

func TestRefreshRotates(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	s1, _ := f.svc.Login(ctx, "alice@example.com", password)
	f.clk.Advance(time.Minute)
	s2, err := f.svc.Refresh(ctx, s1.RefreshToken)
	if err != nil || s2.RefreshToken == "" || s2.RefreshToken == s1.RefreshToken || s2.AccessToken == "" {
		t.Fatalf("refresh: %+v, %v", s2, err)
	}
	if f.tokens.live(f.user.ID) != 1 {
		t.Fatal("after rotation exactly the successor must be live")
	}
	if _, err = f.svc.Refresh(ctx, s2.RefreshToken); err != nil {
		t.Fatalf("the new token must work: %v", err)
	}
}

func TestReuseOfOldTokenAfterGraceRevokesEverything(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	s1, _ := f.svc.Login(ctx, "alice@example.com", password)
	other, _ := f.svc.Login(ctx, "alice@example.com", password) // a second device
	s2, _ := f.svc.Refresh(ctx, s1.RefreshToken)
	f.clk.Advance(time.Minute) // well beyond the 10s grace window

	if _, err := f.svc.Refresh(ctx, s1.RefreshToken); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("a replayed token must be rejected: %v", err)
	}
	if f.tokens.live(f.user.ID) != 0 {
		t.Fatal("token theft response: every session of the user must be revoked")
	}
	for name, tok := range map[string]string{"successor": s2.RefreshToken, "other device": other.RefreshToken} {
		if _, err := f.svc.Refresh(ctx, tok); !errors.Is(err, domain.ErrUnauthorized) {
			t.Errorf("%s must be revoked too: %v", name, err)
		}
	}
}

func TestReuseWithinGraceGivesAccessTokenOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	s1, _ := f.svc.Login(ctx, "alice@example.com", password)
	s2, _ := f.svc.Refresh(ctx, s1.RefreshToken)
	f.clk.Advance(3 * time.Second) // second browser tab raced with the first

	s, err := f.svc.Refresh(ctx, s1.RefreshToken)
	if err != nil || s.AccessToken == "" || s.RefreshToken != "" {
		t.Fatalf("within the grace window: want access token without a new refresh token, got %+v, %v", s, err)
	}
	if f.tokens.live(f.user.ID) != 1 {
		t.Fatal("the legitimate successor must stay live")
	}
	if _, err = f.svc.Refresh(ctx, s2.RefreshToken); err != nil {
		t.Fatalf("successor still works: %v", err)
	}
}

func TestRefreshRejectsExpiredAndUnknownTokens(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	s, _ := f.svc.Login(ctx, "alice@example.com", password)
	for name, tok := range map[string]string{"unknown": "nope", "empty": "", "huge": strings.Repeat("a", 10_000)} {
		if _, err := f.svc.Refresh(ctx, tok); !errors.Is(err, domain.ErrUnauthorized) {
			t.Errorf("%s: %v", name, err)
		}
	}
	f.clk.Advance(25 * time.Hour)
	if _, err := f.svc.Refresh(ctx, s.RefreshToken); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("expired refresh token: %v", err)
	}
}

func TestLogoutIsIdempotent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	s, _ := f.svc.Login(ctx, "alice@example.com", password)
	for range 2 {
		if err := f.svc.Logout(ctx, s.RefreshToken); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.svc.Logout(ctx, "unknown"); err != nil {
		t.Fatalf("unknown tokens must not error (no oracle): %v", err)
	}
	if _, err := f.svc.Refresh(ctx, s.RefreshToken); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("a logged-out token must not refresh: %v", err)
	}
}

func TestCreateUserValidationAndBootstrap(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	for name, tc := range map[string]struct {
		email, pw string
		role      domain.Role
		code      string
	}{
		"bad email":      {"not-an-email", password, domain.RoleUser, "invalid_email"},
		"short password": {"b@example.com", "short", domain.RoleUser, "invalid_password"},
		"bad role":       {"b@example.com", password, "root", "invalid_role"},
		"duplicate":      {"ALICE@example.com", password, domain.RoleUser, "email_taken"},
	} {
		_, err := f.svc.CreateUser(ctx, tc.email, tc.pw, tc.role)
		if e, ok := errors.AsType[*domain.Error](err); !ok || e.Code != tc.code {
			t.Errorf("%s: want code %s, got %v", name, tc.code, err)
		}
	}
	if created, err := f.svc.Bootstrap(ctx, "root@example.com", password); err != nil || created {
		t.Fatalf("bootstrap must do nothing when users exist: %v %v", created, err)
	}
	fresh := newFixture(t)
	fresh.users.byID = map[uuid.UUID]domain.User{}
	created, err := fresh.svc.Bootstrap(ctx, "root@example.com", password)
	if err != nil || !created {
		t.Fatalf("bootstrap on an empty system: %v %v", created, err)
	}
	u, _ := fresh.users.GetByEmail(ctx, "root@example.com")
	if u.Role != domain.RoleAdmin {
		t.Fatalf("bootstrap user must be admin, got %s", u.Role)
	}
	if again, _ := fresh.svc.Bootstrap(ctx, "root2@example.com", password); again {
		t.Fatal("bootstrap must be idempotent")
	}
}

func TestRefreshThatLosesTheRaceToALogoutIsRejected(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	s, err := f.svc.Login(ctx, "alice@example.com", password)
	if err != nil {
		t.Fatal(err)
	}
	// the user logs out between the refresh's token lookup and its rotation
	f.tokens.beforeRotate = func() {
		if lerr := f.svc.Logout(ctx, s.RefreshToken); lerr != nil {
			t.Error(lerr)
		}
	}
	if got, rerr := f.svc.Refresh(ctx, s.RefreshToken); !errors.Is(rerr, domain.ErrUnauthorized) {
		t.Fatalf(
			"a session that was just ended must not get a new access token, got one: %v, %v",
			got.AccessToken != "",
			rerr,
		)
	}
}

func TestRefreshThatLosesTheRaceToAnotherRefreshStillGetsAnAccessToken(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	s, err := f.svc.Login(ctx, "alice@example.com", password)
	if err != nil {
		t.Fatal(err)
	}
	// a second tab refreshes with the same cookie between the lookup and the rotation
	f.tokens.beforeRotate = func() {
		if _, rerr := f.svc.Refresh(ctx, s.RefreshToken); rerr != nil {
			t.Error(rerr)
		}
	}
	got, err := f.svc.Refresh(ctx, s.RefreshToken)
	if err != nil || got.AccessToken == "" || got.RefreshToken != "" {
		t.Fatalf("the loser of a harmless race gets an access token but no new cookie: %+v, %v", got, err)
	}
}
