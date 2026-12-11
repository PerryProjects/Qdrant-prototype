package rest_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"

	"github.com/perryprojects/qdrant-prototype/internal/auth"
	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
	"github.com/perryprojects/qdrant-prototype/internal/service"
	"github.com/perryprojects/qdrant-prototype/internal/transport/rest"
)

func secret() []byte { return []byte(strings.Repeat("rest-test-secret-", 4)) }

const imgID = "11111111-1111-1111-1111-111111111111"

// fakes ------------------------------------------------------------------------------------

type fakeAuth struct {
	user       domain.User
	loggedOut  []string
	accessOnly bool
}

func (f *fakeAuth) session(refresh string) auth.Session {
	return auth.Session{
		User:           f.user,
		AccessToken:    "access-token",
		ExpiresIn:      15 * time.Minute,
		RefreshToken:   refresh,
		RefreshExpires: time.Now().Add(time.Hour),
	}
}
func (f *fakeAuth) Login(_ context.Context, email, pw string) (auth.Session, error) {
	if email != "user@example.com" || pw != "correct-password" {
		return auth.Session{}, domain.NewError(
			domain.KindUnauthorized,
			"invalid_credentials",
			"e-mail or password is wrong",
		)
	}
	return f.session("rt-1"), nil
}
func (f *fakeAuth) Refresh(_ context.Context, tok string) (auth.Session, error) {
	switch {
	case tok == "rt-1" && f.accessOnly:
		return f.session(""), nil
	case tok == "rt-1":
		return f.session("rt-2"), nil
	}
	return auth.Session{}, domain.NewError(domain.KindUnauthorized, "invalid_refresh_token", "expired")
}
func (f *fakeAuth) Logout(_ context.Context, tok string) error {
	f.loggedOut = append(f.loggedOut, tok)
	return nil
}
func (f *fakeAuth) Me(context.Context, uuid.UUID) (domain.User, error) { return f.user, nil }

type fakeImages struct {
	uploaded []service.UploadInput
	err      error
	owners   []uuid.UUID // the owner of every Get and List call
}

func (f *fakeImages) Upload(_ context.Context, in service.UploadInput) (service.UploadResult, error) {
	if f.err != nil {
		return service.UploadResult{}, f.err
	}
	b, _ := io.ReadAll(in.Content)
	in.Size = int64(len(b))
	f.uploaded = append(f.uploaded, in)
	return service.UploadResult{ID: uuid.MustParse(imgID), Queued: true}, nil
}
func (f *fakeImages) Get(_ context.Context, owner, id uuid.UUID) (service.ImageView, error) {
	f.owners = append(f.owners, owner)
	if id.String() != imgID {
		return service.ImageView{}, domain.NewError(domain.KindNotFound, "not_found", "image not found")
	}
	return service.ImageView{
		ID:          id,
		Filename:    "a.png",
		ContentType: "image/png",
		SizeBytes:   5,
		Status:      domain.StatusIndexed,
		CreatedAt:   time.Unix(1_700_000_000, 0).UTC(), URL: "https://s3.example/a?sig"}, nil
}

func (f *fakeImages) List(
	_ context.Context,
	owner uuid.UUID,
	_ int,
	after string,
) ([]service.ImageView, string, error) {
	v, _ := f.Get(context.Background(), owner, uuid.MustParse(imgID))
	if after == "" {
		return []service.ImageView{v}, "cursor-2", nil
	}
	return nil, "", nil
}

type fakeSearch struct {
	hits       []service.Hit
	translated string
	ref        service.Refinement // the feedback of the last search
	similar    uuid.UUID          // the image of the last similar request
	owners     []uuid.UUID        // the owner of every call
}

func (f *fakeSearch) Refine(
	_ context.Context,
	owner uuid.UUID,
	q string,
	_ int,
	ref service.Refinement,
) (service.SearchResult, error) {
	f.owners = append(f.owners, owner)
	if strings.TrimSpace(q) == "" {
		return service.SearchResult{}, domain.NewError(
			domain.KindInvalid,
			"invalid_input",
			"the query must not be empty",
		)
	}
	f.ref = ref
	return service.SearchResult{Query: q, Translated: f.translated, Model: "m1", Hits: f.hits}, nil
}

func (f *fakeSearch) Similar(_ context.Context, owner, id uuid.UUID, _ int) (service.SearchResult, error) {
	f.owners = append(f.owners, owner)
	if id.String() != imgID {
		return service.SearchResult{}, domain.NewError(domain.KindNotFound, "not_found", "image not found")
	}
	f.similar = id
	return service.SearchResult{Query: id.String(), Model: "m1", Hits: f.hits}, nil
}

type fakeAdmin struct{ scope service.ReindexScope }

func (f *fakeAdmin) Stats(context.Context) (map[domain.ImageStatus]int, error) {
	return map[domain.ImageStatus]int{domain.StatusPending: 1, domain.StatusIndexed: 5, domain.StatusFailed: 2}, nil
}
func (f *fakeAdmin) Reindex(_ context.Context, scope service.ReindexScope) (int, error) {
	f.scope = scope
	if scope != service.ScopeAll && scope != service.ScopeUnindexed {
		return 0, domain.NewError(domain.KindInvalid, "invalid_scope", "bad scope")
	}
	return 3, nil
}

// fakeLimiter is an in-memory stand-in for the shared Postgres counter.
type fakeLimiter struct {
	mu   sync.Mutex
	hits map[string]int
	err  error
}

func (f *fakeLimiter) Hit(_ context.Context, key string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	if f.hits == nil {
		f.hits = map[string]int{}
	}
	f.hits[key]++
	return f.hits[key], nil
}

type panicSearch struct{}

func (panicSearch) Refine(
	context.Context,
	uuid.UUID,
	string,
	int,
	service.Refinement,
) (service.SearchResult, error) {
	panic("boom")
}

func (panicSearch) Similar(context.Context, uuid.UUID, uuid.UUID, int) (service.SearchResult, error) {
	panic("boom")
}

// harness ----------------------------------------------------------------------------------

type harness struct {
	t      *testing.T
	srv    *rest.Server
	iss    *auth.Issuer
	auth   *fakeAuth
	images *fakeImages
	search *fakeSearch
	admin  *fakeAdmin
	limit  *fakeLimiter
}

func frontend() fstest.MapFS {
	return fstest.MapFS{
		"index.html":        {Data: []byte("<!doctype html><title>app</title>")},
		"assets/app-abc.js": {Data: []byte("console.log(1)")},
		"favicon.svg":       {Data: []byte("<svg/>")},
	}
}

func (h *harness) deps() rest.Deps {
	return rest.Deps{
		Log:      logging.Nop(),
		Auth:     h.auth,
		Tokens:   h.iss,
		Images:   h.images,
		Search:   h.search,
		Admin:    h.admin,
		Limiter:  h.limit,
		Frontend: frontend(),
	}
}

// testConfig is the default configuration with the test secret.
func testConfig() *config.Config {
	cfg := config.Default()
	cfg.Auth.JWTSecret = string(secret())
	return cfg
}

// newServer builds a server from deps and the default configuration.
func newServer(d rest.Deps) (*rest.Server, error) {
	cfg := testConfig()
	return rest.New(d, cfg.HTTP, cfg.Auth, "")
}

// newHarness builds a server with secure cookies, a 1 MiB upload limit and no rate limit; change adjusts that.
func newHarness(t *testing.T, change ...func(*config.Config)) *harness {
	t.Helper()
	cfg := testConfig()
	cfg.Auth.CookieSecure, cfg.Auth.LoginRatePerMin, cfg.HTTP.MaxUploadBytes = true, 0, 1<<20
	for _, f := range change {
		f(cfg)
	}
	iss, err := auth.NewIssuer(cfg.Auth, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, iss: iss,
		auth:   &fakeAuth{user: domain.User{ID: uuid.New(), Email: "user@example.com", Role: domain.RoleUser}},
		images: &fakeImages{}, search: &fakeSearch{}, admin: &fakeAdmin{}, limit: &fakeLimiter{}}
	h.srv, err = rest.New(h.deps(), cfg.HTTP, cfg.Auth, "http://localhost:9000")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *harness) token(role domain.Role) string {
	tok, _, err := h.iss.Issue(domain.User{ID: h.auth.user.ID, Email: "user@example.com", Role: role})
	if err != nil {
		h.t.Fatal(err)
	}
	return tok
}

func (h *harness) do(method, path string, body io.Reader, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, body)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func bearer(tok string) map[string]string { return map[string]string{"Authorization": "Bearer " + tok} }

func jsonBody(v any) io.Reader { b, _ := json.Marshal(v); return bytes.NewReader(b) }

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("response is not the expected JSON (%v): %s", err, rec.Body)
	}
	return v
}

type errResp struct {
	Error struct{ Code, Message string }
}

func wantError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status %d, want %d: %s", rec.Code, status, rec.Body)
	}
	if got := decode[errResp](t, rec).Error.Code; got != code {
		t.Fatalf("error code %q, want %q: %s", got, code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("error content type %q", ct)
	}
}

func jsonHdr() map[string]string { return map[string]string{"Content-Type": "application/json"} }

// tests -----------------------------------------------------------------------------------

func TestProtectedRoutesNeedAValidToken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, route := range [][2]string{{"GET", "/api/v1/images"}, {"GET", "/api/v1/images/" + imgID},
		{"GET", "/api/v1/search?q=x"}, {"GET", "/api/v1/images/" + imgID + "/similar"}, {"POST", "/api/v1/images"}, {"GET", "/api/v1/auth/me"},
		{"GET", "/api/v1/admin/stats"}, {"POST", "/api/v1/admin/reindex"}} {
		rec := h.do(route[0], route[1], nil, nil)
		wantError(t, rec, 401, "unauthorized")
		if rec.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("%v: 401 must carry WWW-Authenticate", route)
		}
	}
	for name, hdr := range map[string]map[string]string{
		"garbage token": bearer("not.a.jwt"),
		"wrong scheme":  {"Authorization": "Basic dXNlcjpwdw=="},
		"empty bearer":  {"Authorization": "Bearer "},
	} {
		if rec := h.do("GET", "/api/v1/images", nil, hdr); rec.Code != 401 {
			t.Errorf("%s: status %d", name, rec.Code)
		}
	}
	// a token passed in the URL is never accepted
	wantError(t, h.do("GET", "/api/v1/images?access_token="+h.token(domain.RoleUser), nil, nil), 401, "unauthorized")
	if rec := h.do("GET", "/api/v1/images", nil, bearer(h.token(domain.RoleUser))); rec.Code != 200 {
		t.Fatalf("valid token: %d %s", rec.Code, rec.Body)
	}
	if rec := h.do(
		"GET",
		"/api/v1/images",
		nil,
		map[string]string{"Authorization": "bearer " + h.token(domain.RoleUser)},
	); rec.Code != 200 {
		t.Fatalf("scheme matching is case-insensitive: %d", rec.Code)
	}
}

func TestExpiredTokenIsRejected(t *testing.T) {
	t.Parallel()
	past := func() time.Time { return time.Now().Add(-time.Hour) }
	iss, _ := auth.NewIssuer(testConfig().Auth, past)
	tok, _, _ := iss.Issue(domain.User{ID: uuid.New(), Role: domain.RoleUser})
	wantError(t, newHarness(t).do("GET", "/api/v1/images", nil, bearer(tok)), 401, "token_expired")
}

func TestRolesGateAdminRoutes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	wantError(t, h.do("GET", "/api/v1/admin/stats", nil, bearer(h.token(domain.RoleUser))), 403, "forbidden")
	wantError(t, h.do("POST", "/api/v1/admin/reindex", nil, bearer(h.token(domain.RoleUser))), 403, "forbidden")

	rec := h.do("GET", "/api/v1/admin/stats", nil, bearer(h.token(domain.RoleAdmin)))
	if got := decode[map[string]int](
		t,
		rec,
	); rec.Code != 200 || got["pending"] != 1 || got["indexed"] != 5 ||
		got["failed"] != 2 {
		t.Fatalf("%d %v", rec.Code, got)
	}
	rec = h.do("POST", "/api/v1/admin/reindex?scope=all", nil, bearer(h.token(domain.RoleAdmin)))
	if rec.Code != 202 || h.admin.scope != service.ScopeAll || !strings.Contains(rec.Body.String(), `"enqueued":3`) {
		t.Fatalf("%d %s scope=%s", rec.Code, rec.Body, h.admin.scope)
	}
	h.do("POST", "/api/v1/admin/reindex", nil, bearer(h.token(domain.RoleAdmin)))
	if h.admin.scope != service.ScopeUnindexed {
		t.Fatalf("default scope = %s", h.admin.scope)
	}
	wantError(
		t,
		h.do("POST", "/api/v1/admin/reindex?scope=nope", nil, bearer(h.token(domain.RoleAdmin))),
		400,
		"invalid_scope",
	)
}

func TestLoginSetsAnHttpOnlyStrictCookie(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := h.do(
		"POST",
		"/api/v1/auth/login",
		jsonBody(map[string]string{"email": "user@example.com", "password": "correct-password"}),
		jsonHdr(),
	)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	body := decode[struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int    `json:"expires_in"`
		User        struct{ ID, Email, Role string }
	}](t, rec)
	if body.AccessToken != "access-token" || body.TokenType != "Bearer" || body.ExpiresIn != 900 ||
		body.User.Email != "user@example.com" ||
		body.User.Role != "user" {
		t.Fatalf("body = %+v", body)
	}
	if strings.Contains(rec.Body.String(), "rt-1") {
		t.Fatal("the refresh token must only travel in the cookie, never in the body")
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies: %v", cookies)
	}
	c := cookies[0]
	if c.Name != "refresh_token" || c.Value != "rt-1" || !c.HttpOnly || !c.Secure ||
		c.SameSite != http.SameSiteStrictMode ||
		c.Path != "/api/v1/auth" ||
		c.Expires.IsZero() {
		t.Fatalf("cookie attributes wrong: %+v", c)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("token responses must not be cached")
	}
}

func TestLoginValidationAndFailures(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	wantError(
		t,
		h.do(
			"POST",
			"/api/v1/auth/login",
			jsonBody(map[string]string{"email": "user@example.com", "password": "nope"}),
			jsonHdr(),
		),
		401,
		"invalid_credentials",
	)
	wantError(
		t,
		h.do("POST", "/api/v1/auth/login", jsonBody(map[string]string{"email": "", "password": ""}), jsonHdr()),
		400,
		"invalid_input",
	)
	// the strict decoder rejects unknown members (typos and mass-assignment attempts)
	wantError(
		t,
		h.do(
			"POST",
			"/api/v1/auth/login",
			strings.NewReader(`{"email":"a@b.c","password":"x","role":"admin"}`),
			jsonHdr(),
		),
		400,
		"invalid_input",
	)
	wantError(t, h.do("POST", "/api/v1/auth/login", strings.NewReader(`{broken`), jsonHdr()), 400, "invalid_input")
	if rec := h.do("POST", "/api/v1/auth/login", strings.NewReader(`{}`), nil); rec.Code != 415 {
		t.Fatalf("missing content type: %d", rec.Code)
	}
	big := strings.NewReader(`{"email":"` + strings.Repeat("a", 64<<10) + `"}`)
	wantError(t, h.do("POST", "/api/v1/auth/login", big, jsonHdr()), 413, "too_large")
}

func TestLoginIsRateLimitedPerIP(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(c *config.Config) { c.Auth.LoginRatePerMin = 3 })
	attempt := func(ip string) int {
		req := httptest.NewRequest(
			http.MethodPost,
			"/api/v1/auth/login",
			jsonBody(map[string]string{"email": "user@example.com", "password": "wrong-password"}),
		)
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = ip + ":1234"
		rec := httptest.NewRecorder()
		h.srv.Handler().ServeHTTP(rec, req)
		if rec.Code == 429 {
			wantError(t, rec, 429, "rate_limited")
			if rec.Header().Get("Retry-After") == "" {
				t.Error("429 must carry Retry-After")
			}
		}
		return rec.Code
	}
	for i := range 3 {
		if c := attempt("203.0.113.5"); c != 401 {
			t.Fatalf("attempt %d: %d", i, c)
		}
	}
	if c := attempt("203.0.113.5"); c != 429 {
		t.Fatalf("4th attempt must be limited, got %d", c)
	}
	if c := attempt("203.0.113.6"); c != 401 {
		t.Fatalf("another client must not be affected, got %d", c)
	}
	// refresh has its own, larger budget: an exhausted login budget does not lock it, but it is limited too
	refresh := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", nil)
		req.RemoteAddr = "203.0.113.5:99"
		rec := httptest.NewRecorder()
		h.srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	if rec := refresh(); rec.Code == 429 {
		t.Fatalf("refresh must not share the login budget: %s", rec.Body)
	}
	for range 29 { // 10 x 3 = 30 refreshes per minute
		refresh()
	}
	wantError(t, refresh(), 429, "rate_limited")

	// a broken limiter fails the request instead of silently disabling the protection
	h.limit.err = errors.New("db down")
	wantError(
		t,
		h.do("POST", "/api/v1/auth/login", jsonBody(map[string]string{"email": "a@b.c", "password": "x"}), jsonHdr()),
		500,
		"internal",
	)
}

func TestRateLimitNeedsALimiter(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	d := h.deps()
	d.Limiter = nil
	cfg := testConfig()
	cfg.Auth.LoginRatePerMin = 5
	if _, err := rest.New(d, cfg.HTTP, cfg.Auth, ""); err == nil {
		t.Fatal("an enabled rate limit without a limiter must be a construction error")
	}
	cfg.Auth.LoginRatePerMin = 0
	if _, err := rest.New(d, cfg.HTTP, cfg.Auth, ""); err != nil {
		t.Fatalf("limit disabled: %v", err)
	}
}

func TestRefreshRotatesAndClearsDeadCookies(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	cookie := func(v string) map[string]string { return map[string]string{"Cookie": "refresh_token=" + v} }

	rec := h.do("POST", "/api/v1/auth/refresh", nil, cookie("rt-1"))
	if rec.Code != 200 || len(rec.Result().Cookies()) != 1 || rec.Result().Cookies()[0].Value != "rt-2" {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, rec.Result().Cookies())
	}
	// no cookie / bad cookie -> 401, and the bad cookie is cleared
	wantError(t, h.do("POST", "/api/v1/auth/refresh", nil, nil), 401, "invalid_refresh_token")
	rec = h.do("POST", "/api/v1/auth/refresh", nil, cookie("dead"))
	wantError(t, rec, 401, "invalid_refresh_token")
	if cs := rec.Result().Cookies(); len(cs) != 1 || cs[0].MaxAge >= 0 {
		t.Fatalf("a rejected cookie must be expired: %v", cs)
	}
	// grace path: access token only, the cookie set by the winning request stays untouched
	h.auth.accessOnly = true
	rec = h.do("POST", "/api/v1/auth/refresh", nil, cookie("rt-1"))
	if rec.Code != 200 || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("access-only refresh must not touch the cookie: %d %v", rec.Code, rec.Result().Cookies())
	}
}

func TestLogoutRevokesAndExpiresCookie(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := h.do("POST", "/api/v1/auth/logout", nil, map[string]string{"Cookie": "refresh_token=rt-1"})
	if rec.Code != 204 || len(h.auth.loggedOut) != 1 || h.auth.loggedOut[0] != "rt-1" {
		t.Fatalf("%d %v", rec.Code, h.auth.loggedOut)
	}
	if cs := rec.Result().Cookies(); len(cs) != 1 || cs[0].MaxAge >= 0 || cs[0].Value != "" {
		t.Fatalf("cookie must be expired: %v", cs)
	}
	if got := h.do("POST", "/api/v1/auth/logout", nil, nil); got.Code != 204 {
		t.Fatalf("logout without a cookie is still fine: %d", got.Code)
	}
}

func TestMe(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := h.do("GET", "/api/v1/auth/me", nil, bearer(h.token(domain.RoleUser)))
	if got := decode[map[string]string](
		t,
		rec,
	); rec.Code != 200 || got["email"] != "user@example.com" ||
		got["role"] != "user" {
		t.Fatalf("%d %v", rec.Code, got)
	}
}

func pngBytes() []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 4, 4)))
	return b.Bytes()
}

func multipartBody(field, filename string, data []byte) (io.Reader, string) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	hdr := textproto.MIMEHeader{}
	hdr.Set("Content-Disposition", `form-data; name="`+field+`"; filename="`+filename+`"`)
	part, _ := w.CreatePart(hdr)
	_, _ = part.Write(data)
	_ = w.Close()
	return &buf, w.FormDataContentType()
}

func TestUpload(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	post := func(field, name string, data []byte) *httptest.ResponseRecorder {
		body, ct := multipartBody(field, name, data)
		return h.do(
			"POST",
			"/api/v1/images",
			body,
			map[string]string{"Content-Type": ct, "Authorization": "Bearer " + h.token(domain.RoleUser)},
		)
	}
	rec := post("file", "..\\evil/../cat.png", pngBytes())
	if rec.Code != 202 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := decode[map[string]any](
		t,
		rec,
	); got["status"] != "pending" || got["queued"] != true ||
		got["id"] != imgID {
		t.Fatalf("body %v", got)
	}
	if len(h.images.uploaded) != 1 || h.images.uploaded[0].Filename != "cat.png" ||
		h.images.uploaded[0].OwnerID != h.auth.user.ID {
		t.Fatalf("service input: %+v", h.images.uploaded)
	}
	wantError(t, post("wrongfield", "a.png", pngBytes()), 400, "invalid_input")
	wantError(t, post("file", "big.png", append(pngBytes(), make([]byte, 2<<20)...)), 413, "too_large")
	h.images.err = domain.NewError(domain.KindUnsupported, "unsupported_media_type", "only images")
	wantError(t, post("file", "a.txt", []byte("hello")), 415, "unsupported_media_type")
}

func TestImagesListAndGet(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tok := bearer(h.token(domain.RoleUser))
	rec := h.do("GET", "/api/v1/images?limit=10", nil, tok)
	list := decode[struct {
		Items      []map[string]any `json:"items"`
		NextCursor string           `json:"next_cursor"`
	}](t, rec)
	if rec.Code != 200 || len(list.Items) != 1 || list.NextCursor != "cursor-2" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, k := range []string{"id", "filename", "content_type", "size_bytes", "status", "error", "created_at", "url"} {
		if _, ok := list.Items[0][k]; !ok {
			t.Errorf("item lacks %q: %v", k, list.Items[0])
		}
	}
	// last page: items is an empty array (not null) and next_cursor is omitted
	rec = h.do("GET", "/api/v1/images?cursor=cursor-2", nil, tok)
	if !strings.Contains(rec.Body.String(), `"items":[]`) || strings.Contains(rec.Body.String(), "next_cursor") {
		t.Fatalf("last page body: %s", rec.Body)
	}
	for _, q := range []string{"limit=0", "limit=101", "limit=abc"} {
		wantError(t, h.do("GET", "/api/v1/images?"+q, nil, tok), 400, "invalid_input")
	}
	if got := h.do("GET", "/api/v1/images/"+imgID, nil, tok); got.Code != 200 {
		t.Fatalf("get: %d", got.Code)
	}
	wantError(t, h.do("GET", "/api/v1/images/"+uuid.NewString(), nil, tok), 404, "not_found")
	wantError(t, h.do("GET", "/api/v1/images/not-a-uuid", nil, tok), 400, "invalid_input")
	for _, o := range h.images.owners {
		if o != h.auth.user.ID {
			t.Fatalf("the library must be the signed-in user's: owners %v, user %v", h.images.owners, h.auth.user.ID)
		}
	}
}

func TestSearch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tok := bearer(h.token(domain.RoleUser))
	id := uuid.New()
	h.search.hits = []service.Hit{
		{
			ID: id, Filename: "a.png", ContentType: "image/png",
			URL:   "https://s3/a",
			Score: 0.31,
		},
	}
	rec := h.do("GET", "/api/v1/search?q=hund+am+strand", nil, tok)
	got := decode[struct {
		Query, Model string
		Results      []struct {
			ID, Filename, URL string
			Score             float64
		}
	}](t, rec)
	if rec.Code != 200 || got.Query != "hund am strand" || got.Model != "m1" || len(got.Results) != 1 ||
		got.Results[0].ID != id.String() ||
		got.Results[0].Score < 0.309 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	h.search.hits = nil
	if got := h.do("GET", "/api/v1/search?q=nothing", nil, tok); !strings.Contains(got.Body.String(), `"results":[]`) {
		t.Fatalf("no hits must serialize as an empty array: %s", got.Body)
	}
	wantError(t, h.do("GET", "/api/v1/search", nil, tok), 400, "invalid_input")
	wantError(t, h.do("GET", "/api/v1/search?q=x&limit=51", nil, tok), 400, "invalid_input")
	h.do("GET", "/api/v1/images/"+imgID+"/similar", nil, tok)
	for _, o := range h.search.owners {
		if o != h.auth.user.ID {
			t.Fatalf(
				"searches must be scoped to the signed-in user: owners %v, user %v",
				h.search.owners,
				h.auth.user.ID,
			)
		}
	}
	if len(h.search.owners) < 3 {
		t.Fatalf("calls = %d", len(h.search.owners))
	}
}

func TestSearchPassesFeedbackToTheService(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tok := bearer(h.token(domain.RoleUser))
	a, b, c := uuid.New(), uuid.New(), uuid.New()

	rec := h.do("GET", "/api/v1/search?q=hund&like="+a.String()+","+b.String()+"&unlike="+c.String(), nil, tok)
	if rec.Code != 200 || len(h.search.ref.Like) != 2 || h.search.ref.Like[1] != b || h.search.ref.Unlike[0] != c {
		t.Fatalf("%d %s, feedback %+v", rec.Code, rec.Body, h.search.ref)
	}
	if h.do("GET", "/api/v1/search?q=hund", nil, tok); len(h.search.ref.Like) != 0 || len(h.search.ref.Unlike) != 0 {
		t.Fatalf("no feedback expected, got %+v", h.search.ref)
	}
	wantError(t, h.do("GET", "/api/v1/search?q=x&like=not-a-uuid", nil, tok), 400, "invalid_input")
	wantError(t, h.do("GET", "/api/v1/search?q=x&unlike="+a.String()+",nope", nil, tok), 400, "invalid_input")
}

func TestSearchReportsTheTranslatedQuery(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tok := bearer(h.token(domain.RoleUser))
	h.search.translated = "dog on the beach"
	if got := h.do(
		"GET",
		"/api/v1/search?q=hund",
		nil,
		tok,
	); !strings.Contains(
		got.Body.String(),
		`"translated_query":"dog on the beach"`,
	) {
		t.Fatalf("%s", got.Body)
	}
	h.search.translated = ""
	if got := h.do("GET", "/api/v1/search?q=hund", nil, tok); strings.Contains(got.Body.String(), "translated_query") {
		t.Fatalf("the field must be absent without a translation: %s", got.Body)
	}
}

func TestSimilar(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tok := bearer(h.token(domain.RoleUser))
	other := uuid.New()
	h.search.hits = []service.Hit{
		{ID: other, Filename: "b.png", ContentType: "image/png", URL: "https://s3/b", Score: 0.8},
	}

	rec := h.do("GET", "/api/v1/images/"+imgID+"/similar?limit=5", nil, tok)
	got := decode[struct {
		Query   string
		Results []struct{ ID string }
	}](t, rec)
	if rec.Code != 200 || got.Query != imgID || len(got.Results) != 1 || got.Results[0].ID != other.String() ||
		h.search.similar.String() != imgID {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantError(t, h.do("GET", "/api/v1/images/not-a-uuid/similar", nil, tok), 400, "invalid_input")
	wantError(t, h.do("GET", "/api/v1/images/"+imgID+"/similar?limit=0", nil, tok), 400, "invalid_input")
	wantError(t, h.do("GET", "/api/v1/images/"+other.String()+"/similar", nil, tok), 404, "not_found")
}

func TestErrorShapesForUnknownRoutesAndInternalErrors(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// Unknown paths below /api/v1 pass through the auth middleware first (Echo applies group middleware to
	// the whole prefix): anonymous callers learn nothing about which routes exist.
	wantError(t, h.do("GET", "/api/v1/nope", nil, nil), 401, "unauthorized")
	wantError(t, h.do("GET", "/api/v1/nope", nil, bearer(h.token(domain.RoleUser))), 404, "not_found")
	wantError(t, h.do("GET", "/api/nope", nil, nil), 404, "not_found") // never falls back to index.html
	wantError(t, h.do("POST", "/healthz", nil, nil), 405, "method_not_allowed")

	// an unexpected error never leaks its message
	h.images.err = errors.New("pq: password authentication failed for user secretdb")
	body, ct := multipartBody("file", "a.png", pngBytes())
	rec := h.do(
		"POST",
		"/api/v1/images",
		body,
		map[string]string{"Content-Type": ct, "Authorization": "Bearer " + h.token(domain.RoleUser)},
	)
	wantError(t, rec, 500, "internal")
	if strings.Contains(rec.Body.String(), "secretdb") {
		t.Fatalf("internal details leaked: %s", rec.Body)
	}
}

func TestSecurityHeaders(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hd := h.do("GET", "/healthz", nil, nil).Header()
	csp := hd.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "script-src 'self'", "frame-ancestors 'none'", "img-src 'self' data: blob: http://localhost:9000"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP lacks %q: %s", want, csp)
		}
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP must not allow unsafe inline/eval: %s", csp)
	}
	for k, v := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "same-origin"} {
		if hd.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, hd.Get(k), v)
		}
	}
	if hd.Get("Strict-Transport-Security") != "" {
		t.Error("HSTS is only sent on TLS requests (Echo's Secure middleware)")
	}
	tlsReq := httptest.NewRequest(http.MethodGet, "https://example.com/healthz", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	tlsRec := httptest.NewRecorder()
	h.srv.Handler().ServeHTTP(tlsRec, tlsReq)
	if tlsRec.Header().Get("Strict-Transport-Security") == "" {
		t.Error("HSTS expected on TLS requests when secure cookies are on")
	}
	if hd.Get("X-Request-ID") == "" {
		t.Error("every response carries a request id")
	}
	h2 := newHarness(t, func(c *config.Config) { c.Auth.CookieSecure = false })
	rec2 := httptest.NewRecorder()
	h2.srv.Handler().ServeHTTP(rec2, tlsReq)
	if rec2.Header().Get("Strict-Transport-Security") != "" {
		t.Error("secure cookies off (plain-HTTP deployment): no HSTS")
	}
}

func TestSPAServing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	idx := h.do("GET", "/", nil, nil)
	if idx.Code != 200 || !strings.Contains(idx.Body.String(), "<title>app</title>") ||
		idx.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("index: %d %q cc=%q", idx.Code, idx.Body, idx.Header().Get("Cache-Control"))
	}
	// client-side routes fall back to index.html
	if rec := h.do(
		"GET",
		"/library",
		nil,
		nil,
	); rec.Code != 200 ||
		!strings.Contains(rec.Body.String(), "<title>app</title>") {
		t.Fatalf("spa fallback: %d", rec.Code)
	}
	asset := h.do("GET", "/assets/app-abc.js", nil, nil)
	if asset.Code != 200 || !strings.Contains(asset.Header().Get("Cache-Control"), "immutable") ||
		!strings.Contains(asset.Header().Get("Content-Type"), "javascript") {
		t.Fatalf(
			"asset: %d cc=%q ct=%q",
			asset.Code,
			asset.Header().Get("Cache-Control"),
			asset.Header().Get("Content-Type"),
		)
	}
	// a missing hashed asset is a 404, not index.html (which would break the browser's module loading)
	if rec := h.do("GET", "/assets/missing-1.js", nil, nil); rec.Code != 404 {
		t.Fatalf("missing asset: %d", rec.Code)
	}
	// path traversal attempts stay inside the frontend
	if rec := h.do("GET", "/../../etc/passwd", nil, nil); strings.Contains(rec.Body.String(), "root:") {
		t.Fatal("path traversal")
	}
	// without a built frontend the API still works
	d := h.deps()
	d.Frontend = nil
	srv, err := newServer(d)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "frontend not built") {
		t.Fatalf("no frontend: %d %s", rec.Code, rec.Body)
	}
}

func TestReadyz(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if rec := h.do("GET", "/readyz", nil, nil); rec.Code != 200 {
		t.Fatalf("no readiness check configured: %d", rec.Code)
	}
	d := h.deps()
	d.Ready = func(context.Context) error { return errors.New("db down") }
	srv, _ := newServer(d)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	wantError(t, rec, 503, "not_ready")
}

func TestPanicBecomesJSON500(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	d := h.deps()
	d.Search = panicSearch{}
	srv, _ := newServer(d)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/search?q=x", nil)
	req.Header.Set("Authorization", "Bearer "+h.token(domain.RoleUser))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	wantError(t, rec, 500, "internal")
}

func TestServeStartsAndStopsGracefully(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- h.srv.Serve(ctx, "127.0.0.1:0", func(a net.Addr) { addr <- a.String() }) }()
	select {
	case a := <-addr:
		resp, err := http.Get("http://" + a + "/healthz")
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%v %v", resp, err)
		}
		resp.Body.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("server did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("graceful shutdown returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("server did not stop")
	}
}

func TestReadinessFlipsBeforeTheServerStops(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(c *config.Config) { c.HTTP.ShutdownDelay = 600 * time.Millisecond })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- h.srv.Serve(ctx, "127.0.0.1:0", func(a net.Addr) { addr <- a.String() }) }()
	base := "http://" + <-addr

	// No keep-alive: the server's graceful shutdown waits (up to 5 s) for connections that are still
	// in the "new" state, e.g. one the pooled default client dialed speculatively.
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	status := func(path string) int {
		resp, err := client.Get(base + path)
		if err != nil {
			return -1
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if status("/readyz") != 200 {
		t.Fatal("must be ready before the shutdown signal")
	}
	cancel() // SIGTERM
	deadline := time.Now().Add(400 * time.Millisecond)
	for status("/readyz") != 503 {
		if time.Now().After(deadline) {
			t.Fatal("/readyz must report 503 right after the shutdown signal")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := status("/healthz"); got != 200 {
		t.Fatalf("during the drain delay the pod still serves requests, /healthz = %d", got)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop after the drain delay")
	}
	if status("/healthz") != -1 {
		t.Fatal("the listener must be closed after shutdown")
	}
}

func TestOpenAPIIsServedPublicly(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := h.do("GET", "/api/v1/openapi.json", nil, nil) // no token needed
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	spec := decode[map[string]any](t, rec)
	if spec["swagger"] != "2.0" || spec["paths"] == nil || spec["securityDefinitions"] == nil {
		t.Fatalf("not an API description: %v", spec)
	}
}

func TestOnlyConfiguredProxiesAreTrusted(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(c *config.Config) {
		c.Auth.LoginRatePerMin, c.HTTP.TrustedProxies = 2, []string{"10.0.0.0/8"}
	})
	login := func(remote, forwarded string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login",
			jsonBody(map[string]string{"email": "user@example.com", "password": "wrong-password"}))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", forwarded)
		req.RemoteAddr = remote + ":1234"
		rec := httptest.NewRecorder()
		h.srv.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	// A private address that is NOT a configured proxy cannot choose the client IP: rotating the header
	// does not escape the limit.
	for i, fake := range []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"} {
		want := http.StatusUnauthorized
		if i >= 2 {
			want = http.StatusTooManyRequests
		}
		if got := login("192.168.1.9", fake); got != want {
			t.Fatalf("untrusted peer, attempt %d: got %d, want %d", i+1, got, want)
		}
	}
	// The configured proxy is believed: different client IPs get separate budgets.
	for _, client := range []string{"198.51.100.11", "198.51.100.12", "198.51.100.13"} {
		if got := login("10.1.2.3", client); got != http.StatusUnauthorized {
			t.Fatalf("client %s behind the trusted proxy: got %d", client, got)
		}
	}
}
