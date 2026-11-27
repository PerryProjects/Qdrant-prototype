// Package rest is the HTTP transport: an Echo v5 server exposing the JSON API under /api/v1 and
// serving the single-page frontend.
package rest

import (
	"context"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"github.com/perryprojects/qdrant-prototype/internal/auth"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
	"github.com/perryprojects/qdrant-prototype/internal/service"
	"go.uber.org/zap"
)

// The use cases the handlers need, as consumer-defined interfaces (implemented by internal/auth and
// internal/service; faked in tests).
type (
	Authenticator interface {
		Login(ctx context.Context, email, password string) (auth.Session, error)
		Refresh(ctx context.Context, token string) (auth.Session, error)
		Logout(ctx context.Context, token string) error
		Me(ctx context.Context, id uuid.UUID) (domain.User, error)
	}
	TokenVerifier interface {
		Parse(token string) (*auth.Claims, error)
	}
	ImageService interface {
		Upload(ctx context.Context, in service.UploadInput) (service.UploadResult, error)
		Get(ctx context.Context, id uuid.UUID) (service.ImageView, error)
		List(ctx context.Context, limit int, after string) ([]service.ImageView, string, error)
	}
	SearchService interface {
		Search(ctx context.Context, query string, limit int) (service.SearchResult, error)
	}
	AdminService interface {
		Stats(ctx context.Context) (map[domain.ImageStatus]int, error)
		Reindex(ctx context.Context, scope service.ReindexScope) (int, error)
	}
)

// Deps are the Server's dependencies.
type Deps struct {
	Log    *zap.SugaredLogger
	Auth   Authenticator
	Tokens TokenVerifier
	Images ImageService
	Search SearchService
	Admin  AdminService
	// Ready reports whether the service can serve traffic (e.g. database reachable).
	Ready func(ctx context.Context) error
	// Frontend is the built single-page app (index.html at its root). May be nil.
	Frontend fs.FS
}

type settings struct {
	maxUpload         int64
	cookieSecure      bool
	corsOrigins       []string
	loginRatePerMin   int
	imageOrigins      []string
	trustedProxies    []string
	readHeaderTimeout time.Duration
	readTimeout       time.Duration
	writeTimeout      time.Duration
	idleTimeout       time.Duration
	shutdownTimeout   time.Duration
}

// Option configures New.
type Option func(*settings)

// WithMaxUpload sets the maximum upload size in bytes (default 25 MiB).
func WithMaxUpload(n int64) Option { return func(s *settings) { s.maxUpload = n } }

// WithSecureCookies marks the refresh cookie Secure and enables HSTS. Use it whenever the service is
// reached over HTTPS (default true).
func WithSecureCookies(on bool) Option { return func(s *settings) { s.cookieSecure = on } }

// WithCORSOrigins allows cross-origin browser requests from the given origins (default: none).
func WithCORSOrigins(origins ...string) Option { return func(s *settings) { s.corsOrigins = origins } }

// WithLoginRateLimit limits sign-in and refresh attempts per client IP and minute (0 disables; default 10).
func WithLoginRateLimit(perMinute int) Option {
	return func(s *settings) { s.loginRatePerMin = perMinute }
}

// WithImageOrigins lists the origins that serve the presigned image URLs; they are added to the
// img-src of the Content-Security-Policy (e.g. "http://localhost:9000").
func WithImageOrigins(origins ...string) Option {
	return func(s *settings) { s.imageOrigins = origins }
}

// WithTrustedProxies sets the CIDR ranges of reverse proxies whose X-Forwarded-For header is trusted
// for the client IP (default: none, the direct peer address is used).
func WithTrustedProxies(cidrs ...string) Option {
	return func(s *settings) { s.trustedProxies = cidrs }
}

// WithTimeouts sets the http.Server timeouts.
func WithTimeouts(readHeader, read, write, idle time.Duration) Option {
	return func(s *settings) {
		s.readHeaderTimeout, s.readTimeout, s.writeTimeout, s.idleTimeout = readHeader, read, write, idle
	}
}

// WithShutdownTimeout bounds the graceful shutdown (default 20 seconds).
func WithShutdownTimeout(d time.Duration) Option { return func(s *settings) { s.shutdownTimeout = d } }

// Server is the HTTP API.
type Server struct {
	deps Deps
	cfg  settings
	echo *echo.Echo
}

const (
	refreshCookie  = "refresh_token"
	authPath       = "/api/v1/auth"
	multipartSlack = 1 << 20 // multipart framing overhead on top of the file size
)

// New builds the server and registers all routes.
func New(deps Deps, opts ...Option) (*Server, error) {
	if deps.Log == nil {
		deps.Log = logging.Nop()
	}
	s := &Server{deps: deps, cfg: settings{
		maxUpload: 25 << 20, cookieSecure: true, loginRatePerMin: 10,
		readHeaderTimeout: 10 * time.Second, readTimeout: 2 * time.Minute, writeTimeout: 2 * time.Minute,
		idleTimeout: 2 * time.Minute, shutdownTimeout: 20 * time.Second,
	}}
	for _, o := range opts {
		o(&s.cfg)
	}
	ipx, err := ipExtractor(s.cfg.trustedProxies)
	if err != nil {
		return nil, err
	}
	s.echo = echo.NewWithConfig(echo.Config{
		Logger:             logging.Slog(deps.Log),
		HTTPErrorHandler:   newErrorHandler(deps.Log),
		JSONSerializer:     jsonV2{},
		IPExtractor:        ipx,
		FormParseMaxMemory: 8 << 20, // larger uploads spill to temporary files instead of RAM
	})
	if err := s.routes(); err != nil {
		return nil, err
	}
	return s, nil
}

func ipExtractor(cidrs []string) (echo.IPExtractor, error) {
	if len(cidrs) == 0 {
		return echo.ExtractIPDirect(), nil
	}
	var opts []echo.TrustOption
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			return nil, fmt.Errorf("rest: trusted proxy %q: %w", c, err)
		}
		opts = append(opts, echo.TrustIPRange(n))
	}
	return echo.ExtractIPFromXFFHeader(opts...), nil
}

// Handler returns the http.Handler (for tests and custom servers).
func (s *Server) Handler() http.Handler { return s.echo }

// Serve listens on addr and shuts down gracefully when ctx is cancelled. onListen (optional) is
// called with the bound address, which is useful with ":0".
func (s *Server) Serve(ctx context.Context, addr string, onListen func(net.Addr)) error {
	sc := echo.StartConfig{
		Address: addr, HideBanner: true, HidePort: true,
		GracefulTimeout:  s.cfg.shutdownTimeout,
		ListenerAddrFunc: onListen,
		OnShutdownError:  func(err error) { s.deps.Log.Errorw("graceful shutdown failed", "err", err) },
		BeforeServeFunc: func(srv *http.Server) error {
			srv.ReadHeaderTimeout, srv.ReadTimeout = s.cfg.readHeaderTimeout, s.cfg.readTimeout
			srv.WriteTimeout, srv.IdleTimeout = s.cfg.writeTimeout, s.cfg.idleTimeout
			return nil
		},
	}
	return sc.Start(ctx, s.echo)
}

func (s *Server) routes() error {
	e := s.echo
	h := &handlers{Server: s}

	csp := "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; img-src 'self' data:"
	if len(s.cfg.imageOrigins) > 0 {
		csp += " " + strings.Join(s.cfg.imageOrigins, " ")
	}
	secure := middleware.SecureConfig{
		XSSProtection:      "0", // legacy auditor off, as recommended today; CSP does the work
		ContentTypeNosniff: "nosniff", XFrameOptions: "DENY", ContentSecurityPolicy: csp,
	}
	if s.cfg.cookieSecure {
		secure.HSTSMaxAge = 31536000
	}
	secureMW, err := secure.ToMiddleware()
	if err != nil {
		return err
	}
	e.Use(
		middleware.RequestID(),
		accessLog(s.deps.Log),
		middleware.Recover(),
		secureMW,
		extraSecurityHeaders(),
	)
	if len(s.cfg.corsOrigins) > 0 {
		e.Use(middleware.CORS(s.cfg.corsOrigins...))
	}
	gz, err := middleware.GzipConfig{Skipper: func(c *echo.Context) bool {
		return strings.HasPrefix(c.Request().URL.Path, authPath) // never compress responses carrying tokens (BREACH hygiene)
	}}.ToMiddleware()
	if err != nil {
		return err
	}
	e.Use(gz)

	e.GET("/healthz", h.healthz)
	e.GET("/readyz", h.readyz)

	api := e.Group("/api/v1")
	authG := api.Group("/auth", middleware.BodyLimit(16*middleware.KB))
	var limiter []echo.MiddlewareFunc
	if s.cfg.loginRatePerMin > 0 {
		store := middleware.NewRateLimiterMemoryStoreWithConfig(middleware.RateLimiterMemoryStoreConfig{
			Rate: float64(s.cfg.loginRatePerMin) / 60, Burst: s.cfg.loginRatePerMin, ExpiresIn: 10 * time.Minute,
		})
		rl, err := middleware.RateLimiterConfig{
			Store: store,
			DenyHandler: func(*echo.Context, string, error) error {
				return domain.NewError(domain.KindRateLimited, "rate_limited", "too many attempts, please try again in a minute")
			},
		}.ToMiddleware()
		if err != nil {
			return err
		}
		limiter = append(limiter, rl)
	}
	authG.POST("/login", h.login, limiter...)
	authG.POST("/refresh", h.refresh, limiter...)
	authG.POST("/logout", h.logout)

	authed := api.Group("", requireAuth(s.deps.Tokens))
	authed.GET("/auth/me", h.me)
	authed.POST("/images", h.upload)
	authed.GET("/images", h.listImages)
	authed.GET("/images/:id", h.getImage)
	authed.GET("/search", h.search)

	admin := authed.Group("/admin", requireRole(domain.RoleAdmin))
	admin.GET("/stats", h.stats)
	admin.POST("/reindex", h.reindex)

	e.GET("/*", s.spaHandler()) // everything else: the single-page app
	return nil
}
