package rest

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v5"
	"go.uber.org/zap"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

// ErrorResponse is the JSON shape of every error response.
type ErrorResponse struct {
	Error ErrorDetail `json:"error"`
}

type ErrorDetail struct {
	// Stable machine-readable identifier, e.g. invalid_credentials, rate_limited, too_large.
	Code string `json:"code" example:"invalid_credentials"`
	// Human-readable explanation (English).
	Message string `json:"message"`
}

func statusOf(k domain.Kind) int {
	switch k {
	case domain.KindInvalid:
		return http.StatusBadRequest
	case domain.KindNotFound:
		return http.StatusNotFound
	case domain.KindUnauthorized:
		return http.StatusUnauthorized
	case domain.KindForbidden:
		return http.StatusForbidden
	case domain.KindConflict:
		return http.StatusConflict
	case domain.KindTooLarge:
		return http.StatusRequestEntityTooLarge
	case domain.KindUnsupported:
		return http.StatusUnsupportedMediaType
	case domain.KindUnavailable:
		return http.StatusServiceUnavailable
	case domain.KindRateLimited:
		return http.StatusTooManyRequests
	case domain.KindInternal:
		fallthrough
	default:
		return http.StatusInternalServerError
	}
}

func codeOfStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_input"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusRequestEntityTooLarge:
		return "too_large"
	case http.StatusUnsupportedMediaType:
		return "unsupported_media_type"
	case http.StatusTooManyRequests:
		return "rate_limited"
	default:
		return "error"
	}
}

// classify maps an error to the HTTP status and the client-facing error detail.
//
// Echo v5's predefined errors (ErrNotFound, ...) are not *echo.HTTPError any more, so the status is
// read with echo.StatusCode instead of a type assertion.
func classify(err error) (int, ErrorDetail) {
	internal := ErrorDetail{Code: "internal", Message: "internal error"}
	if de, ok := errors.AsType[*domain.Error](err); ok {
		if de.Kind == domain.KindInternal {
			return statusOf(de.Kind), internal
		}
		return statusOf(de.Kind), ErrorDetail{Code: de.Code, Message: de.Message}
	}
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return http.StatusRequestEntityTooLarge,
			ErrorDetail{Code: "too_large", Message: "the request body is too large"}
	}
	if s := echo.StatusCode(err); s != 0 {
		detail := ErrorDetail{Code: codeOfStatus(s), Message: http.StatusText(s)}
		if he, ok := errors.AsType[*echo.HTTPError](err); ok && he.Message != "" && s < http.StatusInternalServerError {
			detail.Message = he.Message
		}
		return s, detail
	}
	return http.StatusInternalServerError, internal
}

// newErrorHandler maps every error to the JSON error shape. Domain errors carry their own safe
// message; everything unexpected becomes a generic 500 and is logged with its cause.
func newErrorHandler(log *zap.SugaredLogger) echo.HTTPErrorHandler {
	return func(c *echo.Context, err error) {
		if r, uerr := echo.UnwrapResponse(c.Response()); uerr == nil && r.Committed {
			return // the handler already started writing; nothing sensible left to send
		}
		status, detail := classify(err)

		if status >= http.StatusInternalServerError {
			log.Errorw("request failed", "method", c.Request().Method, "path", c.Path(), keyStatus, status,
				"request_id", c.Response().Header().Get(echo.HeaderXRequestID), "err", err)
		}
		switch status {
		case http.StatusUnauthorized:
			c.Response().Header().Set("WWW-Authenticate", `Bearer realm="imgsearch"`)
		case http.StatusTooManyRequests:
			c.Response().Header().Set("Retry-After", "60")
		}
		if c.Request().Method == http.MethodHead {
			_ = c.NoContent(status)
			return
		}
		if jerr := c.JSON(status, ErrorResponse{Error: detail}); jerr != nil {
			log.Errorw("writing error response failed", "err", jerr)
		}
	}
}
