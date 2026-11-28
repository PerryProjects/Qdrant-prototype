package rest

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"go.uber.org/zap"

	"github.com/perryprojects/qdrant-prototype/internal/auth"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
	"github.com/perryprojects/qdrant-prototype/internal/service"
)

type (
	// Authenticator is the sign-in use case (implemented by internal/auth).
	Authenticator interface {
		Login(ctx context.Context, email, password string) (auth.Session, error)
		Refresh(ctx context.Context, token string) (auth.Session, error)
		Logout(ctx context.Context, token string) error
		Me(ctx context.Context, id uuid.UUID) (domain.User, error)
	}
	// TokenVerifier validates access tokens.
	TokenVerifier interface {
		Parse(token string) (*auth.Claims, error)
	}
	// ImageService is the image use case (implemented by internal/service).
	ImageService interface {
		Upload(ctx context.Context, in service.UploadInput) (service.UploadResult, error)
		Get(ctx context.Context, id uuid.UUID) (service.ImageView, error)
		List(ctx context.Context, limit int, after string) ([]service.ImageView, string, error)
	}
	// SearchService is the search use case: text search (optionally refined by feedback) and image-to-image.
	SearchService interface {
		Refine(ctx context.Context, query string, limit int, ref service.Refinement) (service.SearchResult, error)
		Similar(ctx context.Context, id uuid.UUID, limit int) (service.SearchResult, error)
	}
	// AdminService is the admin use case.
	AdminService interface {
		Stats(ctx context.Context) (map[domain.ImageStatus]int, error)
		Reindex(ctx context.Context, scope service.ReindexScope) (int, error)
	}
	// RateLimiter counts requests per key and minute. Its state must be shared by all replicas (the
	// Postgres implementation is), otherwise the effective limit is multiplied by the number of pods.
	RateLimiter interface {
		Hit(ctx context.Context, key string) (hits int, err error)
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
	// Limiter backs the login/refresh rate limit (required unless the limit is switched off).
	Limiter RateLimiter
	// Ready reports whether the service can serve traffic (e.g. database reachable).
	Ready func(ctx context.Context) error
	// Frontend is the built single-page app (index.html at its root). May be nil.
	Frontend fs.FS
}

type settings struct {
	maxUpload         int64
	cookieSecure      bool
	loginRatePerMin   int
	imageOrigins      []string
	trustedProxies    []string
	readHeaderTimeout time.Duration
	readTimeout       time.Duration
	writeTimeout      time.Duration
	idleTimeout       time.Duration
	shutdownDelay     time.Duration
	shutdownTimeout   time.Duration
}

// Option configures New.
type Option func(*settings)

// WithMaxUpload sets the maximum upload size in bytes (default 25 MiB).
func WithMaxUpload(n int64) Option { return func(s *settings) { s.maxUpload = n } }

// WithSecureCookies marks the refresh cookie Secure and enables HSTS. Use it whenever the service is
// reached over HTTPS (default true).
func WithSecureCookies(on bool) Option { return func(s *settings) { s.cookieSecure = on } }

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

// WithTimeouts sets the [http.Server] timeouts.
func WithTimeouts(readHeader, read, write, idle time.Duration) Option {
	return func(s *settings) {
		s.readHeaderTimeout, s.readTimeout, s.writeTimeout, s.idleTimeout = readHeader, read, write, idle
	}
}

// WithShutdownDelay keeps the server running, but reporting "not ready" on /readyz, for d after the
// shutdown signal before the graceful shutdown starts. This gives the load balancer time to take the pod
// out of rotation so no request is routed to a pod that is about to close (default 0).
func WithShutdownDelay(d time.Duration) Option { return func(s *settings) { s.shutdownDelay = d } }

// WithShutdownTimeout bounds the draining of in-flight requests (default 20 seconds).
func WithShutdownTimeout(d time.Duration) Option { return func(s *settings) { s.shutdownTimeout = d } }

// Server is the HTTP API.
type Server struct {
	deps     Deps
	cfg      settings
	echo     *echo.Echo
	draining atomic.Bool
}

// openAPISpec is generated by go-swagger from the annotations in openapi.go (`task docs`).
//
//go:embed openapi/swagger.json
var openAPISpec []byte

const (
	defaultMaxUpload         = 25 << 20
	defaultLoginRatePerMin   = 10
	defaultReadHeaderTimeout = 10 * time.Second
	defaultBodyTimeout       = 2 * time.Minute // read, write and idle
	defaultShutdownTimeout   = 20 * time.Second
	formParseMaxMemory       = 8 << 20 // larger uploads spill to temporary files instead of RAM
	authBodyLimit            = 16 * middleware.KB
	refreshRateFactor        = 10 // refresh budget = this many times the login budget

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
		maxUpload: defaultMaxUpload, cookieSecure: true, loginRatePerMin: defaultLoginRatePerMin,
		readHeaderTimeout: defaultReadHeaderTimeout, readTimeout: defaultBodyTimeout,
		writeTimeout: defaultBodyTimeout, idleTimeout: defaultBodyTimeout, shutdownTimeout: defaultShutdownTimeout,
	}}
	for _, o := range opts {
		o(&s.cfg)
	}
	if s.cfg.loginRatePerMin > 0 && deps.Limiter == nil {
		return nil, errors.New("rest: a RateLimiter is required when the login rate limit is enabled")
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
		FormParseMaxMemory: formParseMaxMemory,
	})
	if err = s.routes(); err != nil {
		return nil, err
	}
	return s, nil
}

func ipExtractor(cidrs []string) (echo.IPExtractor, error) {
	if len(cidrs) == 0 {
		return echo.ExtractIPDirect(), nil
	}
	// Only the configured proxies are trusted. Echo also trusts loopback, link-local and private addresses by
	// default, which would let any other container on the network forge X-Forwarded-For.
	opts := []echo.TrustOption{echo.TrustLoopback(false), echo.TrustLinkLocal(false), echo.TrustPrivateNet(false)}
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			return nil, fmt.Errorf("rest: trusted proxy %q: %w", c, err)
		}
		opts = append(opts, echo.TrustIPRange(n))
	}
	return echo.ExtractIPFromXFFHeader(opts...), nil
}

// Handler returns the [http.Handler] (for tests and custom servers).
func (s *Server) Handler() http.Handler { return s.echo }

// Serve listens on addr until ctx is cancelled. It then reports "not ready" for the configured shutdown
// delay, shuts down gracefully and returns nil. onListen (optional) receives the bound address, which
// is useful with ":0".
func (s *Server) Serve(ctx context.Context, addr string, onListen func(net.Addr)) error {
	// Echo starts its graceful shutdown when its context ends; ours ends only after the drain delay.
	run, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	go func() {
		select {
		case <-ctx.Done():
			s.draining.Store(true)
			select {
			case <-time.After(s.cfg.shutdownDelay):
			case <-run.Done():
			}
			stop()
		case <-run.Done():
		}
	}()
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
	return sc.Start(run, s.echo)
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

	e.GET("/healthz", h.healthz)
	e.GET("/readyz", h.readyz)

	api := e.Group("/api/v1")
	api.GET("/openapi.json", h.openapi)
	authG := api.Group("/auth", middleware.BodyLimit(authBodyLimit))
	var limiter []echo.MiddlewareFunc
	if s.cfg.loginRatePerMin > 0 {
		limiter = append(limiter, rateLimit(s.deps.Limiter, s.cfg.loginRatePerMin, "auth"))
	}
	authG.POST("/login", h.login, limiter...)
	// Refresh runs on every page load and its token has 256 bits of entropy, so it gets its own, much larger
	// budget: sharing the login budget would lock out users behind one NAT.
	var refreshLimiter []echo.MiddlewareFunc
	if s.cfg.loginRatePerMin > 0 {
		refreshLimiter = append(
			refreshLimiter,
			rateLimit(s.deps.Limiter, refreshRateFactor*s.cfg.loginRatePerMin, "refresh"),
		)
	}
	authG.POST("/refresh", h.refresh, refreshLimiter...)
	authG.POST("/logout", h.logout)

	authed := api.Group("", requireAuth(s.deps.Tokens))
	authed.GET("/auth/me", h.me)
	authed.POST("/images", h.upload)
	authed.GET("/images", h.listImages)
	authed.GET("/images/:id", h.getImage)
	authed.GET("/images/:id/similar", h.similar)
	authed.GET("/search", h.search)

	admin := authed.Group("/admin", requireRole(domain.RoleAdmin))
	admin.GET("/stats", h.stats)
	admin.POST("/reindex", h.reindex)

	e.GET("/*", s.spaHandler()) // everything else: the single-page app
	return nil
}
