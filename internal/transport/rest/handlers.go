package rest

import (
	"context"
	"errors"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/service"
)

type handlers struct{ *Server }

func invalid(msg string) error { return domain.NewError(domain.KindInvalid, "invalid_input", msg) }

// ---- health ----

func (h *handlers) healthz(c *echo.Context) error {
	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

func (h *handlers) readyz(c *echo.Context) error {
	if h.draining.Load() {
		return domain.NewError(domain.KindUnavailable, "shutting_down", "the service is shutting down")
	}
	if h.deps.Ready != nil {
		ctx, cancel := context.WithTimeout(c.Request().Context(), 2*time.Second)
		defer cancel()
		if err := h.deps.Ready(ctx); err != nil {
			h.deps.Log.Warnw("not ready", "err", err)
			return domain.NewError(domain.KindUnavailable, "not_ready", "the service is not ready")
		}
	}
	return c.JSON(http.StatusOK, map[string]string{"status": "ready"})
}

func (h *handlers) openapi(c *echo.Context) error {
	return c.Blob(http.StatusOK, echo.MIMEApplicationJSON, openAPISpec)
}

// ---- auth ----

func (h *handlers) setRefreshCookie(c *echo.Context, token string, expires time.Time) {
	c.SetCookie(&http.Cookie{
		Name: refreshCookie, Value: token, Path: authPath, Expires: expires,
		HttpOnly: true, Secure: h.cfg.cookieSecure, SameSite: http.SameSiteStrictMode,
	})
}

func (h *handlers) clearRefreshCookie(c *echo.Context) {
	c.SetCookie(&http.Cookie{
		Name: refreshCookie, Value: "", Path: authPath, MaxAge: -1,
		HttpOnly: true, Secure: h.cfg.cookieSecure, SameSite: http.SameSiteStrictMode,
	})
}

func (h *handlers) login(c *echo.Context) error {
	var req LoginRequest
	if err := c.Bind(&req); err != nil {
		return err
	}
	if strings.TrimSpace(req.Email) == "" || req.Password == "" {
		return invalid("e-mail and password are required")
	}
	sess, err := h.deps.Auth.Login(c.Request().Context(), req.Email, req.Password)
	if err != nil {
		return err
	}
	h.setRefreshCookie(c, sess.RefreshToken, sess.RefreshExpires)
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(http.StatusOK, toSessionResponse(sess))
}

func (h *handlers) refresh(c *echo.Context) error {
	ck, err := c.Cookie(refreshCookie)
	if err != nil || ck.Value == "" {
		return domain.NewError(domain.KindUnauthorized, "invalid_refresh_token", "no active session")
	}
	sess, err := h.deps.Auth.Refresh(c.Request().Context(), ck.Value)
	if err != nil {
		if domain.KindOf(err) == domain.KindUnauthorized {
			h.clearRefreshCookie(c) // do not keep sending a dead token
		}
		return err
	}
	if sess.RefreshToken != "" { // empty when the reuse-grace path issued an access token only
		h.setRefreshCookie(c, sess.RefreshToken, sess.RefreshExpires)
	}
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(http.StatusOK, toSessionResponse(sess))
}

func (h *handlers) logout(c *echo.Context) error {
	if ck, err := c.Cookie(refreshCookie); err == nil {
		if err := h.deps.Auth.Logout(c.Request().Context(), ck.Value); err != nil {
			return err
		}
	}
	h.clearRefreshCookie(c)
	return c.NoContent(http.StatusNoContent)
}

func (h *handlers) me(c *echo.Context) error {
	claims := currentClaims(c)
	id, err := claims.UserID()
	if err != nil {
		return err
	}
	u, err := h.deps.Auth.Me(c.Request().Context(), id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toUserInfo(u))
}

// ---- images ----

func (h *handlers) upload(c *echo.Context) error {
	c.Request().Body = http.MaxBytesReader(c.Response(), c.Request().Body, h.cfg.maxUpload+multipartSlack)
	fh, err := c.FormFile("file")
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return err
		}
		return invalid(`expected multipart/form-data with a "file" field`)
	}
	f, err := fh.Open()
	if err != nil {
		return err
	}
	defer f.Close()
	uid, err := currentClaims(c).UserID()
	if err != nil {
		return err
	}
	res, err := h.deps.Images.Upload(c.Request().Context(), service.UploadInput{
		OwnerID: uid, Filename: cleanFilename(fh.Filename), Size: fh.Size, Content: f,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusAccepted, UploadResponse{ID: res.ID.String(), Status: string(domain.StatusPending), Queued: res.Queued})
}

// cleanFilename keeps only the base name, valid UTF-8, no control characters, at most 255 bytes.
func cleanFilename(name string) string {
	name = path.Base(strings.ReplaceAll(name, `\`, "/"))
	name = strings.ToValidUTF8(name, "")
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	if len(name) > 255 {
		name = name[:255]
		name = strings.ToValidUTF8(name, "")
	}
	if name == "." || name == "/" {
		return ""
	}
	return name
}

func (h *handlers) listImages(c *echo.Context) error {
	limit, err := echo.QueryParamOr[int](c, "limit", 24)
	if err != nil || limit < 1 || limit > 100 {
		return invalid("limit must be between 1 and 100")
	}
	items, next, err := h.deps.Images.List(c.Request().Context(), limit, c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	out := ImageList{Items: make([]Image, len(items)), NextCursor: next}
	for i, it := range items {
		out.Items[i] = toImage(it)
	}
	return c.JSON(http.StatusOK, out)
}

func (h *handlers) getImage(c *echo.Context) error {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return invalid("invalid image id")
	}
	v, err := h.deps.Images.Get(c.Request().Context(), id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toImage(v))
}

// ---- search ----

func (h *handlers) search(c *echo.Context) error {
	limit, err := echo.QueryParamOr[int](c, "limit", 24)
	if err != nil || limit < 1 || limit > service.MaxHits {
		return invalid("limit must be between 1 and 50")
	}
	res, err := h.deps.Search.Search(c.Request().Context(), c.QueryParam("q"), limit)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toSearchResponse(res))
}

// ---- admin ----

func (h *handlers) stats(c *echo.Context) error {
	st, err := h.deps.Admin.Stats(c.Request().Context())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, StatsResponse{Pending: st[domain.StatusPending], Indexed: st[domain.StatusIndexed], Failed: st[domain.StatusFailed]})
}

func (h *handlers) reindex(c *echo.Context) error {
	scope := service.ReindexScope(c.QueryParamOr("scope", string(service.ScopeUnindexed)))
	n, err := h.deps.Admin.Reindex(c.Request().Context(), scope)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusAccepted, ReindexResponse{Enqueued: n, Scope: string(scope)})
}
