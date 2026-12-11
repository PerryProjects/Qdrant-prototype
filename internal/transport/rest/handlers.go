package rest

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/service"
)

const (
	readyTimeout    = 2 * time.Second
	maxFilenameLen  = 255
	defaultPageSize = 24
)

type handlers struct{ *Server }

func invalid(msg string) error { return domain.NewError(domain.KindInvalid, "invalid_input", msg) }

// ---- health ----

func (h *handlers) healthz(c *echo.Context) error {
	return c.JSON(http.StatusOK, map[string]string{keyStatus: "ok"})
}

func (h *handlers) readyz(c *echo.Context) error {
	if h.draining.Load() {
		return domain.NewError(domain.KindUnavailable, "shutting_down", "the service is shutting down")
	}
	if h.deps.Ready != nil {
		ctx, cancel := context.WithTimeout(c.Request().Context(), readyTimeout)
		defer cancel()
		if err := h.deps.Ready(ctx); err != nil {
			h.deps.Log.Warnw("not ready", "err", err)
			return domain.NewError(domain.KindUnavailable, "not_ready", "the service is not ready")
		}
	}
	return c.JSON(http.StatusOK, map[string]string{keyStatus: "ready"})
}

// openapi godoc
//
//	@ID			openapi
//	@Summary	This API description (OpenAPI 2.0)
//	@Tags		docs
//	@Produce	json
//	@Success	200	{object}	map[string]any
//	@Router		/openapi.json [get]
func (h *handlers) openapi(c *echo.Context) error {
	return c.Blob(http.StatusOK, echo.MIMEApplicationJSON, openAPISpec)
}

// ---- auth ----

func (h *handlers) setRefreshCookie(c *echo.Context, token string, expires time.Time) {
	//nolint:gosec // G124: Secure is configurable on purpose (plain-HTTP local dev); production default is true.
	c.SetCookie(&http.Cookie{
		Name: refreshCookie, Value: token, Path: authPath, Expires: expires,
		HttpOnly: true, Secure: h.auth.CookieSecure, SameSite: http.SameSiteStrictMode,
	})
}

func (h *handlers) clearRefreshCookie(c *echo.Context) {
	//nolint:gosec // G124: Secure is configurable on purpose (plain-HTTP local dev); production default is true.
	c.SetCookie(&http.Cookie{
		Name: refreshCookie, Value: "", Path: authPath, MaxAge: -1,
		HttpOnly: true, Secure: h.auth.CookieSecure, SameSite: http.SameSiteStrictMode,
	})
}

// login godoc
//
//	@ID				login
//	@Summary		Sign in with e-mail and password
//	@Description	Returns a short-lived access token and sets the refresh token as an HttpOnly, SameSite=Strict
//	@Description	cookie (refresh_token, path /api/v1/auth). Rate limited per client IP, shared by all replicas.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			credentials	body		LoginRequest	true	"E-mail and password"
//	@Success		200			{object}	SessionResponse
//	@Failure		400			{object}	ErrorResponse
//	@Failure		401			{object}	ErrorResponse
//	@Failure		429			{object}	ErrorResponse
//	@Router			/auth/login [post]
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

// refresh godoc
//
//	@ID				refresh
//	@Summary		Exchange the refresh cookie for a new access token
//	@Description	The refresh token rotates: the response sets a new cookie. Presenting an already rotated token
//	@Description	after a short grace period ends all sessions of the user. Rate limited like login.
//	@Tags			auth
//	@Produce		json
//	@Success		200	{object}	SessionResponse
//	@Failure		401	{object}	ErrorResponse
//	@Failure		429	{object}	ErrorResponse
//	@Router			/auth/refresh [post]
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

// logout godoc
//
//	@ID				logout
//	@Summary		End the session
//	@Description	Revokes the refresh token and clears the cookie. Always succeeds.
//	@Tags			auth
//	@Success		204
//	@Router			/auth/logout [post]
func (h *handlers) logout(c *echo.Context) error {
	if ck, err := c.Cookie(refreshCookie); err == nil {
		if err = h.deps.Auth.Logout(c.Request().Context(), ck.Value); err != nil {
			return err
		}
	}
	h.clearRefreshCookie(c)
	return c.NoContent(http.StatusNoContent)
}

// me godoc
//
//	@ID			me
//	@Summary	The signed-in account
//	@Tags		auth
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	UserInfo
//	@Failure	401	{object}	ErrorResponse
//	@Router		/auth/me [get]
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

// upload godoc
//
//	@ID				uploadImage
//	@Summary		Upload an image
//	@Description	Accepts JPEG, PNG, WebP and GIF up to the configured size; the type is detected from the content.
//	@Description	The image is indexed asynchronously: poll GET /images/{id} until the status is indexed or failed.
//	@Tags			images
//	@Accept			mpfd
//	@Produce		json
//	@Security		BearerAuth
//	@Param			file	formData	file	true	"The image file"
//	@Success		202		{object}	UploadResponse
//	@Failure		400		{object}	ErrorResponse
//	@Failure		401		{object}	ErrorResponse
//	@Failure		413		{object}	ErrorResponse
//	@Failure		415		{object}	ErrorResponse
//	@Router			/images [post]
func (h *handlers) upload(c *echo.Context) error {
	c.Request().Body = http.MaxBytesReader(c.Response(), c.Request().Body, h.http.MaxUploadBytes+multipartSlack)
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
	return c.JSON(
		http.StatusAccepted,
		UploadResponse{ID: res.ID.String(), Status: string(domain.StatusPending), Queued: res.Queued},
	)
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
	if len(name) > maxFilenameLen {
		name = name[:255]
		name = strings.ToValidUTF8(name, "")
	}
	if name == "." || name == "/" {
		return ""
	}
	return name
}

// listImages godoc
//
//	@ID			listImages
//	@Summary	List your images, newest first
//	@Tags		images
//	@Produce	json
//	@Security	BearerAuth
//	@Param		limit	query		int		false	"Page size"	minimum(1)	maximum(100)	default(24)
//	@Param		cursor	query		string	false	"Cursor of the next page from the previous response"
//	@Success	200		{object}	ImageList
//	@Failure	400		{object}	ErrorResponse
//	@Failure	401		{object}	ErrorResponse
//	@Router		/images [get]
func (h *handlers) listImages(c *echo.Context) error {
	limit, err := echo.QueryParamOr[int](c, "limit", defaultPageSize)
	if err != nil || limit < 1 || limit > 100 {
		return invalid("limit must be between 1 and 100")
	}
	uid, err := currentClaims(c).UserID()
	if err != nil {
		return err
	}
	items, next, err := h.deps.Images.List(c.Request().Context(), uid, limit, c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	out := ImageList{Items: make([]Image, len(items)), NextCursor: next}
	for i, it := range items {
		out.Items[i] = toImage(it)
	}
	return c.JSON(http.StatusOK, out)
}

// getImage godoc
//
//	@ID			getImage
//	@Summary	Get one image with its indexing state and a download URL
//	@Tags		images
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id	path		string	true	"Image ID (UUID)"
//	@Success	200	{object}	Image
//	@Failure	400	{object}	ErrorResponse
//	@Failure	401	{object}	ErrorResponse
//	@Failure	404	{object}	ErrorResponse
//	@Router		/images/{id} [get]
func (h *handlers) getImage(c *echo.Context) error {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return invalid("invalid image id")
	}
	uid, err := currentClaims(c).UserID()
	if err != nil {
		return err
	}
	v, err := h.deps.Images.Get(c.Request().Context(), uid, id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toImage(v))
}

// ---- search ----

// search godoc
//
//	@ID			search
//	@Summary	Find your images that match a text (German or English), optionally refined by feedback
//	@Tags		search
//	@Produce	json
//	@Security	BearerAuth
//	@Param		q		query		string	true	"The search text, e.g. ein Hund am Strand"	maxlength(500)
//	@Param		limit	query		int		false	"Maximum number of results"					minimum(1)	maximum(50)	default(24)
//	@Param		like	query		string	false	"Comma-separated IDs of images that are more like this (at most 5)"
//	@Param		unlike	query		string	false	"Comma-separated IDs of images that are less like this (at most 5)"
//	@Success	200		{object}	SearchResponse
//	@Failure	400		{object}	ErrorResponse
//	@Failure	401		{object}	ErrorResponse
//	@Failure	503		{object}	ErrorResponse
//	@Router		/search [get]
func (h *handlers) search(c *echo.Context) error {
	limit, err := echo.QueryParamOr[int](c, "limit", defaultPageSize)
	if err != nil || limit < 1 || limit > service.MaxHits {
		return invalid("limit must be between 1 and 50")
	}
	var ref service.Refinement
	if ref.Like, err = queryIDs(c, "like"); err != nil {
		return err
	}
	if ref.Unlike, err = queryIDs(c, "unlike"); err != nil {
		return err
	}
	uid, err := currentClaims(c).UserID()
	if err != nil {
		return err
	}
	res, err := h.deps.Search.Refine(c.Request().Context(), uid, c.QueryParam("q"), limit, ref)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toSearchResponse(res))
}

// queryIDs parses a comma-separated list of image IDs from the query string (empty = none).
func queryIDs(c *echo.Context, name string) ([]uuid.UUID, error) {
	raw := strings.TrimSpace(c.QueryParam(name))
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	ids := make([]uuid.UUID, 0, len(parts))
	for _, part := range parts {
		id, err := uuid.Parse(strings.TrimSpace(part))
		if err != nil {
			return nil, invalid(name + " must be a comma-separated list of image ids")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// similar godoc
//
//	@ID			similarImages
//	@Summary	Find your images that look most like one of them
//	@Tags		search
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id		path		string	true	"Image ID (UUID)"
//	@Param		limit	query		int		false	"Maximum number of results"	minimum(1)	maximum(50)	default(24)
//	@Success	200		{object}	SearchResponse
//	@Failure	400		{object}	ErrorResponse
//	@Failure	401		{object}	ErrorResponse
//	@Failure	404		{object}	ErrorResponse
//	@Failure	503		{object}	ErrorResponse
//	@Router		/images/{id}/similar [get]
func (h *handlers) similar(c *echo.Context) error {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return invalid("invalid image id")
	}
	limit, err := echo.QueryParamOr[int](c, "limit", defaultPageSize)
	if err != nil || limit < 1 || limit > service.MaxHits {
		return invalid("limit must be between 1 and 50")
	}
	uid, err := currentClaims(c).UserID()
	if err != nil {
		return err
	}
	res, err := h.deps.Search.Similar(c.Request().Context(), uid, id, limit)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toSearchResponse(res))
}

// ---- e-mail templates ----

// searchTemplates godoc
//
//	@ID			searchTemplates
//	@Summary	Find e-mail templates of the shared library by a text (German or English)
//	@Tags		templates
//	@Produce	json
//	@Security	BearerAuth
//	@Param		q			query		string		true	"What the e-mail is about, e.g. Black-Friday-Angebot"						maxlength(500)
//	@Param		limit		query		int			false	"Maximum number of results"													minimum(1)	maximum(50)	default(24)
//	@Param		visual		query		bool		false	"Also search the screenshots and fuse both rankings; false = by text only"	default(true)
//	@Param		category	query		[]string	false	"Only templates with all of these categories (repeatable)"					collectionFormat(multi)
//	@Param		company		query		string		false	"Only templates of this sender (exact)"
//	@Param		year_from	query		int			false	"Only templates published in or after this year"
//	@Param		year_to		query		int			false	"Only templates published in or before this year"
//	@Success	200			{object}	TemplateSearchResponse
//	@Failure	400			{object}	ErrorResponse
//	@Failure	401			{object}	ErrorResponse
//	@Failure	503			{object}	ErrorResponse
//	@Router		/templates/search [get]
func (h *handlers) searchTemplates(c *echo.Context) error {
	if h.deps.Templates == nil {
		return errNoTemplates
	}
	limit, err := echo.QueryParamOr[int](c, "limit", defaultPageSize)
	if err != nil || limit < 1 || limit > service.MaxHits {
		return invalid("limit must be between 1 and 50")
	}
	// On by default: the fusion ranked better than the text alone (README, "E-mail templates").
	visual, err := echo.QueryParamOr[bool](c, "visual", true)
	if err != nil {
		return invalid("visual must be true or false")
	}
	filter, err := templateFilter(c)
	if err != nil {
		return err
	}
	res, err := h.deps.Templates.Search(c.Request().Context(), c.QueryParam("q"), limit, visual, filter)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toTemplateSearchResponse(res))
}

// templateFilter reads the filter parameters of a template search.
func templateFilter(c *echo.Context) (domain.TemplateFilter, error) {
	f := domain.TemplateFilter{Company: strings.TrimSpace(c.QueryParam("company"))}
	for _, v := range c.QueryParams()["category"] {
		if v = strings.TrimSpace(v); v != "" {
			f.Categories = append(f.Categories, v)
		}
	}
	var err error
	if f.YearFrom, err = echo.QueryParamOr[int](c, "year_from", 0); err != nil || f.YearFrom < 0 {
		return f, invalid("year_from must be a year")
	}
	if f.YearTo, err = echo.QueryParamOr[int](c, "year_to", 0); err != nil || f.YearTo < 0 {
		return f, invalid("year_to must be a year")
	}
	if len(f.Categories) > maxFilterCategories {
		return f, invalid("at most 10 categories")
	}
	return f, nil
}

const maxFilterCategories = 10

// searchTemplatesByImage godoc
//
//	@ID			searchTemplatesByImage
//	@Summary	Find e-mail templates whose screenshot looks like a picture (a screenshot of an e-mail or any image)
//	@Tags		templates
//	@Accept		multipart/form-data
//	@Produce	json
//	@Security	BearerAuth
//	@Param		file		formData	file		true	"PNG, JPEG or GIF; a picture taller than wide is cut to its top square"
//	@Param		limit		query		int			false	"Maximum number of results"									minimum(1)	maximum(50)	default(24)
//	@Param		category	query		[]string	false	"Only templates with all of these categories (repeatable)"	collectionFormat(multi)
//	@Param		company		query		string		false	"Only templates of this sender (exact)"
//	@Param		year_from	query		int			false	"Only templates published in or after this year"
//	@Param		year_to		query		int			false	"Only templates published in or before this year"
//	@Success	200			{object}	TemplateSearchResponse
//	@Failure	400			{object}	ErrorResponse
//	@Failure	401			{object}	ErrorResponse
//	@Failure	413			{object}	ErrorResponse
//	@Failure	503			{object}	ErrorResponse
//	@Router		/templates/search/image [post]
func (h *handlers) searchTemplatesByImage(c *echo.Context) error {
	if h.deps.Templates == nil {
		return errNoTemplates
	}
	limit, err := echo.QueryParamOr[int](c, "limit", defaultPageSize)
	if err != nil {
		return invalid("limit must be between 1 and 50")
	}
	filter, err := templateFilter(c)
	if err != nil {
		return err
	}
	c.Request().Body = http.MaxBytesReader(c.Response(), c.Request().Body, h.http.MaxUploadBytes+multipartSlack)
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
	picture, err := io.ReadAll(io.LimitReader(f, h.http.MaxUploadBytes+1))
	if err != nil {
		return err
	}
	if int64(len(picture)) > h.http.MaxUploadBytes {
		return &http.MaxBytesError{Limit: h.http.MaxUploadBytes}
	}
	res, err := h.deps.Templates.SearchByImage(c.Request().Context(), picture, limit, filter)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toTemplateSearchResponse(res))
}

// templateFacets godoc
//
//	@ID			templateFacets
//	@Summary	The values of the template filters (categories, senders, years) with their counts
//	@Tags		templates
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	TemplateFacets
//	@Failure	401	{object}	ErrorResponse
//	@Failure	503	{object}	ErrorResponse
//	@Router		/templates/facets [get]
func (h *handlers) templateFacets(c *echo.Context) error {
	if h.deps.Templates == nil {
		return errNoTemplates
	}
	f, err := h.deps.Templates.Facets(c.Request().Context())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, TemplateFacets{
		Categories: toFacetValues(f.Categories), Companies: toFacetValues(f.Companies), Years: toFacetValues(f.Years),
	})
}

// getTemplate godoc
//
//	@ID			getTemplate
//	@Summary	Get one e-mail template with its full text
//	@Tags		templates
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id	path		string	true	"Template ID (UUID)"
//	@Success	200	{object}	TemplateDetail
//	@Failure	400	{object}	ErrorResponse
//	@Failure	401	{object}	ErrorResponse
//	@Failure	404	{object}	ErrorResponse
//	@Failure	503	{object}	ErrorResponse
//	@Router		/templates/{id} [get]
func (h *handlers) getTemplate(c *echo.Context) error {
	if h.deps.Templates == nil {
		return errNoTemplates
	}
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return invalid("invalid template id")
	}
	t, err := h.deps.Templates.Get(c.Request().Context(), id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, TemplateDetail{
		Template: toTemplate(t), Body: t.Template.Body, TargetAudience: t.Template.TargetAudience,
	})
}

// similarTemplates godoc
//
//	@ID			similarTemplates
//	@Summary	Find the templates most like a template, by text and screenshot
//	@Tags		templates
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id		path		string	true	"Template ID (UUID)"
//	@Param		limit	query		int		false	"Maximum number of results"	minimum(1)	maximum(50)	default(24)
//	@Success	200		{object}	TemplateSearchResponse
//	@Failure	400		{object}	ErrorResponse
//	@Failure	401		{object}	ErrorResponse
//	@Failure	404		{object}	ErrorResponse
//	@Failure	503		{object}	ErrorResponse
//	@Router		/templates/{id}/similar [get]
func (h *handlers) similarTemplates(c *echo.Context) error {
	if h.deps.Templates == nil {
		return errNoTemplates
	}
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return invalid("invalid template id")
	}
	limit, err := echo.QueryParamOr[int](c, "limit", defaultPageSize)
	if err != nil {
		return invalid("limit must be between 1 and 50")
	}
	res, err := h.deps.Templates.Similar(c.Request().Context(), id, limit)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toTemplateSearchResponse(res))
}

// compareTemplates godoc
//
//	@ID			compareTemplates
//	@Summary	How similar two templates are, by text and screenshot
//	@Tags		templates
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id		path		string	true	"Template ID (UUID)"
//	@Param		other	path		string	true	"The other template's ID (UUID)"
//	@Success	200		{object}	TemplateSimilarity
//	@Failure	400		{object}	ErrorResponse
//	@Failure	401		{object}	ErrorResponse
//	@Failure	404		{object}	ErrorResponse
//	@Failure	503		{object}	ErrorResponse
//	@Router		/templates/{id}/compare/{other} [get]
func (h *handlers) compareTemplates(c *echo.Context) error {
	if h.deps.Templates == nil {
		return errNoTemplates
	}
	a, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return invalid("invalid template id")
	}
	b, err := uuid.Parse(c.Param("other"))
	if err != nil {
		return invalid("invalid template id")
	}
	m, err := h.deps.Templates.Compare(c.Request().Context(), a, b)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toTemplateSimilarity(m))
}

// templateGroups godoc
//
//	@ID			templateGroups
//	@Summary	The groups of similar templates (from `imgsearch templates analyse`), largest first
//	@Tags		templates
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	TemplateGroupsResponse
//	@Failure	401	{object}	ErrorResponse
//	@Failure	503	{object}	ErrorResponse
//	@Router		/templates/groups [get]
func (h *handlers) templateGroups(c *echo.Context) error {
	if h.deps.Templates == nil {
		return errNoTemplates
	}
	groups, err := h.deps.Templates.Groups(c.Request().Context())
	if err != nil {
		return err
	}
	out := TemplateGroupsResponse{Groups: make([]TemplateGroup, len(groups))}
	for i, g := range groups {
		out.Groups[i] = TemplateGroup{
			ID: g.Group.ID, Label: g.Group.Label, Size: g.Group.Size, Examples: toTemplateHits(g.Examples),
		}
	}
	return c.JSON(http.StatusOK, out)
}

// templateGroup godoc
//
//	@ID			templateGroup
//	@Summary	A page of a group's templates, the most typical first
//	@Tags		templates
//	@Produce	json
//	@Security	BearerAuth
//	@Param		group	path		int	true	"Group ID"
//	@Param		limit	query		int	false	"Page size"			minimum(1)	maximum(50)	default(24)
//	@Param		offset	query		int	false	"Templates to skip"	minimum(0)	default(0)
//	@Success	200		{object}	TemplatePage
//	@Failure	400		{object}	ErrorResponse
//	@Failure	401		{object}	ErrorResponse
//	@Failure	503		{object}	ErrorResponse
//	@Router		/templates/groups/{group} [get]
func (h *handlers) templateGroup(c *echo.Context) error {
	if h.deps.Templates == nil {
		return errNoTemplates
	}
	group, err := strconv.Atoi(c.Param("group"))
	if err != nil || group < 1 {
		return invalid("invalid group id")
	}
	limit, offset, err := page(c)
	if err != nil {
		return err
	}
	hits, total, err := h.deps.Templates.GroupMembers(c.Request().Context(), group, limit, offset)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, TemplatePage{Total: total, Results: toTemplateHits(hits)})
}

// templateDuplicates godoc
//
//	@ID			templateDuplicates
//	@Summary	A page of the near-duplicate templates (from `imgsearch templates analyse`), largest group first
//	@Tags		templates
//	@Produce	json
//	@Security	BearerAuth
//	@Param		limit	query		int	false	"Groups per page"	minimum(1)	maximum(50)	default(24)
//	@Param		offset	query		int	false	"Groups to skip"	minimum(0)	default(0)
//	@Success	200		{object}	DuplicatesResponse
//	@Failure	400		{object}	ErrorResponse
//	@Failure	401		{object}	ErrorResponse
//	@Failure	503		{object}	ErrorResponse
//	@Router		/templates/duplicates [get]
func (h *handlers) templateDuplicates(c *echo.Context) error {
	if h.deps.Templates == nil {
		return errNoTemplates
	}
	limit, offset, err := page(c)
	if err != nil {
		return err
	}
	groups, total, err := h.deps.Templates.Duplicates(c.Request().Context(), limit, offset)
	if err != nil {
		return err
	}
	out := DuplicatesResponse{Total: total, Groups: make([]DuplicateGroup, len(groups))}
	for i, g := range groups {
		out.Groups[i] = DuplicateGroup{Templates: toTemplateHits(g)}
	}
	return c.JSON(http.StatusOK, out)
}

func page(c *echo.Context) (int, int, error) {
	limit, err := echo.QueryParamOr[int](c, "limit", defaultPageSize)
	if err != nil {
		return 0, 0, invalid("limit must be between 1 and 50")
	}
	offset, err := echo.QueryParamOr[int](c, "offset", 0)
	if err != nil {
		return 0, 0, invalid("offset must be a number >= 0")
	}
	return limit, offset, nil
}

var errNoTemplates = domain.NewError(domain.KindUnavailable, "templates_unavailable",
	"the template search is not set up (the embedding sidecar has no text model)")

// ---- admin ----

// stats godoc
//
//	@ID			adminStats
//	@Summary	Number of images per indexing state (admin only)
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	StatsResponse
//	@Failure	401	{object}	ErrorResponse
//	@Failure	403	{object}	ErrorResponse
//	@Router		/admin/stats [get]
func (h *handlers) stats(c *echo.Context) error {
	st, err := h.deps.Admin.Stats(c.Request().Context())
	if err != nil {
		return err
	}
	return c.JSON(
		http.StatusOK,
		StatsResponse{
			Pending: st[domain.StatusPending],
			Indexed: st[domain.StatusIndexed],
			Failed:  st[domain.StatusFailed],
		},
	)
}

// reindex godoc
//
//	@ID				reindex
//	@Summary		Queue indexing jobs (admin only)
//	@Description	Scope "unindexed" queues pending and failed images; "all" queues every image and forces a
//	@Description	re-embedding (use after changing the embedding model).
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Param			scope	query		string	false	"Which images to queue"	Enums(unindexed, all)	default(unindexed)
//	@Success		202		{object}	ReindexResponse
//	@Failure		400		{object}	ErrorResponse
//	@Failure		401		{object}	ErrorResponse
//	@Failure		403		{object}	ErrorResponse
//	@Failure		503		{object}	ErrorResponse
//	@Router			/admin/reindex [post]
func (h *handlers) reindex(c *echo.Context) error {
	scope := service.ReindexScope(c.QueryParamOr("scope", string(service.ScopeUnindexed)))
	n, err := h.deps.Admin.Reindex(c.Request().Context(), scope)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusAccepted, ReindexResponse{Enqueued: n, Scope: string(scope)})
}
