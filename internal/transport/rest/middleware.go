package rest

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/labstack/echo/v5"
	"go.uber.org/zap"

	"github.com/perryprojects/qdrant-prototype/internal/auth"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

const (
	claimsKey = "claims"
	keyStatus = "status" // JSON/log field name
)

// accessLog logs one structured line per request. It runs the error handler itself so the logged
// status is the one the client actually receives. The route pattern (not the raw path) is logged to
// keep cardinality low.
func accessLog(log *zap.SugaredLogger) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			start := time.Now()
			err := next(c)
			if err != nil {
				c.Echo().HTTPErrorHandler(c, err)
			}
			status, size := 0, int64(0)
			if r, uerr := echo.UnwrapResponse(c.Response()); uerr == nil {
				status, size = r.Status, r.Size
			}
			fields := []any{
				"method", c.Request().Method, "route", c.Path(), keyStatus, status, "bytes", size,
				"ms", float64(time.Since(start).Microseconds()) / 1000, "ip", c.RealIP(),
				"request_id", c.Response().Header().Get(echo.HeaderXRequestID),
			}
			if claims, ok := c.Get(claimsKey).(*auth.Claims); ok {
				fields = append(fields, "user_id", claims.Subject)
			}
			switch {
			case status >= http.StatusInternalServerError:
				log.Errorw("request", fields...)
			case status >= http.StatusBadRequest:
				log.Warnw("request", fields...)
			default:
				log.Infow("request", fields...)
			}
			return nil // already handled above
		}
	}
}

// requireAuth validates the bearer token and stores the claims in the request context.
func requireAuth(v TokenVerifier) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			h := c.Request().Header.Get(echo.HeaderAuthorization)
			scheme, token, ok := strings.Cut(h, " ")
			if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
				return domain.NewError(domain.KindUnauthorized, "unauthorized", "authentication required")
			}
			claims, err := v.Parse(strings.TrimSpace(token))
			if err != nil {
				return err
			}
			c.Set(claimsKey, claims)
			return next(c)
		}
	}
}

// requireRole allows only the given roles.
func requireRole(roles ...domain.Role) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			claims, ok := c.Get(claimsKey).(*auth.Claims)
			if !ok {
				return domain.NewError(domain.KindUnauthorized, "unauthorized", "authentication required")
			}
			if slices.Contains(roles, claims.Role) {
				return next(c)
			}
			return domain.NewError(domain.KindForbidden, "forbidden", "you are not allowed to do this")
		}
	}
}

func currentClaims(c *echo.Context) *auth.Claims {
	claims, _ := c.Get(claimsKey).(*auth.Claims)
	return claims
}

// extraSecurityHeaders adds headers the Secure middleware does not cover.
func extraSecurityHeaders() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			h := c.Response().Header()
			h.Set("Referrer-Policy", "same-origin")
			h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
			h.Set("Cross-Origin-Opener-Policy", "same-origin")
			return next(c)
		}
	}
}

// rateLimit allows at most perMinute requests per client IP and minute for the scope, counted in the
// shared limiter. A failing limiter fails the request (login cannot work without the database anyway).
func rateLimit(l RateLimiter, perMinute int, scope string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			hits, err := l.Hit(c.Request().Context(), scope+":"+c.RealIP())
			if err != nil {
				return err
			}
			if hits > perMinute {
				return domain.NewError(
					domain.KindRateLimited,
					"rate_limited",
					"too many attempts, please try again in a minute",
				)
			}
			return next(c)
		}
	}
}
