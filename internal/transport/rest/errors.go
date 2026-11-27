package rest

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v5"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"go.uber.org/zap"
)

// ErrorResponse is the JSON shape of every error response.
//
// swagger:model ErrorResponse
type ErrorResponse struct {
	Error ErrorDetail `json:"error"`
}

type ErrorDetail struct {
	// Stable machine-readable identifier, e.g. invalid_credentials, rate_limited, too_large.
	Code string `json:"code"`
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

// newErrorHandler maps every error to the JSON error shape. Domain errors carry their own safe
// message; everything unexpected becomes a generic 500 and is logged with its cause.
//
// Echo v5's predefined errors (ErrNotFound, ...) are not *echo.HTTPError any more, so the status is
// read with echo.StatusCode instead of a type assertion.
func newErrorHandler(log *zap.SugaredLogger) echo.HTTPErrorHandler {
	return func(c *echo.Context, err error) {
		if r, uerr := echo.UnwrapResponse(c.Response()); uerr == nil && r.Committed {
			return // the handler already started writing; nothing sensible left to send
		}
		var (
			status = http.StatusInternalServerError
			detail = ErrorDetail{Code: "internal", Message: "internal error"}
		)
		if de, ok := errors.AsType[*domain.Error](err); ok {
			status = statusOf(de.Kind)
			detail = ErrorDetail{Code: de.Code, Message: de.Message}
			if de.Kind == domain.KindInternal {
				detail = ErrorDetail{Code: "internal", Message: "internal error"}
			}
		} else if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			status = http.StatusRequestEntityTooLarge
			detail = ErrorDetail{Code: "too_large", Message: "the request body is too large"}
		} else if s := echo.StatusCode(err); s != 0 {
			status = s
			detail = ErrorDetail{Code: codeOfStatus(s), Message: http.StatusText(s)}
			if he, ok := errors.AsType[*echo.HTTPError](err); ok && he.Message != "" && s < 500 {
				detail.Message = he.Message
			}
		}

		if status >= 500 {
			log.Errorw("request failed", "method", c.Request().Method, "path", c.Path(), "status", status,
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
