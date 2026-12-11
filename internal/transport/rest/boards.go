package rest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/service"
)

// BoardService is the users' collections of templates and images, with live suggestions.
type BoardService interface {
	List(ctx context.Context, owner uuid.UUID) ([]domain.Board, error)
	Create(ctx context.Context, owner uuid.UUID, name string) (domain.Board, error)
	Get(ctx context.Context, viewer, id uuid.UUID) (service.BoardView, error)
	Update(ctx context.Context, owner, id uuid.UUID, name *string, shared *bool) (domain.Board, error)
	Delete(ctx context.Context, owner, id uuid.UUID) error
	AddItem(ctx context.Context, owner, id uuid.UUID, kind domain.ItemKind, item uuid.UUID) error
	RemoveItem(ctx context.Context, owner, id uuid.UUID, kind domain.ItemKind, item uuid.UUID) error
	Suggestions(ctx context.Context, viewer, id uuid.UUID) (service.Suggestions, error)
	Watch(ctx context.Context, viewer, id uuid.UUID) (<-chan struct{}, func(), error)
}

// BoardSummary is a board without its content: what the board list and the "add to board" menu need.
type BoardSummary struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Favorites bool      `json:"favorites"`
	Shared    bool      `json:"shared"`
	UpdatedAt time.Time `json:"updated_at"`
	// Items are the kinds and IDs on the board, newest first (to show a star on what is in the favourites).
	Items []BoardItem `json:"items"`
}

// BoardItem is a template or image on a board.
type BoardItem struct {
	Kind string `json:"kind" enums:"template,image"`
	ID   string `json:"id"`
}

// BoardsResponse lists the user's boards, the favourites first.
type BoardsResponse struct {
	Boards []BoardSummary `json:"boards"`
}

// Board is a board with its templates and images, newest first.
type Board struct {
	BoardSummary

	// Mine reports whether the viewer owns the board; only the owner changes it.
	Mine      bool          `json:"mine"`
	Templates []TemplateHit `json:"templates"`
	Images    []Image       `json:"images"`
}

// BoardSuggestions are templates and images like the ones on a board (images from the viewer's own library).
type BoardSuggestions struct {
	Templates []TemplateHit `json:"templates"`
	Images    []SearchHit   `json:"images"`
}

// CreateBoardRequest names a new board.
type CreateBoardRequest struct {
	Name string `json:"name" maxLength:"80"`
}

// UpdateBoardRequest renames a board and/or shares it; omitted fields stay.
type UpdateBoardRequest struct {
	Name *string `json:"name,omitempty" maxLength:"80"`
	// Shared makes the board readable by every signed-in user who has its link.
	Shared *bool `json:"shared,omitempty"`
}

func toBoardSummary(b domain.Board) BoardSummary {
	items := make([]BoardItem, len(b.Items))
	for i, it := range b.Items {
		items[i] = BoardItem{Kind: string(it.Kind), ID: it.ID.String()}
	}
	return BoardSummary{
		ID: b.ID.String(), Name: b.Name, Favorites: b.Favorites, Shared: b.Shared, UpdatedAt: b.UpdatedAt, Items: items,
	}
}

func toBoardSuggestions(s service.Suggestions) BoardSuggestions {
	return BoardSuggestions{
		Templates: toTemplateHits(s.Templates),
		Images:    toSearchResponse(service.SearchResult{Hits: s.Images}).Results,
	}
}

func (h *handlers) boardRoutes(g *echo.Group) {
	g.GET("/boards", h.listBoards)
	g.POST("/boards", h.createBoard)
	g.GET("/boards/:id", h.getBoard)
	g.PATCH("/boards/:id", h.updateBoard)
	g.DELETE("/boards/:id", h.deleteBoard)
	g.PUT("/boards/:id/items/:kind/:item", h.addBoardItem)
	g.DELETE("/boards/:id/items/:kind/:item", h.removeBoardItem)
	g.GET("/boards/:id/suggestions", h.boardSuggestions)
	g.GET("/boards/:id/suggestions/stream", h.streamBoardSuggestions)
}

// viewerAndBoard returns the signed-in user and the board of the path.
func viewerAndBoard(c *echo.Context) (uuid.UUID, uuid.UUID, error) {
	viewer, err := currentClaims(c).UserID()
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return uuid.Nil, uuid.Nil, invalid("invalid board id")
	}
	return viewer, id, nil
}

// listBoards godoc
//
//	@ID			listBoards
//	@Summary	The user's boards, the favourites (created on first use) first
//	@Tags		boards
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	BoardsResponse
//	@Failure	401	{object}	ErrorResponse
//	@Router		/boards [get]
func (h *handlers) listBoards(c *echo.Context) error {
	owner, err := currentClaims(c).UserID()
	if err != nil {
		return err
	}
	bs, err := h.deps.Boards.List(c.Request().Context(), owner)
	if err != nil {
		return err
	}
	out := BoardsResponse{Boards: make([]BoardSummary, len(bs))}
	for i, b := range bs {
		out.Boards[i] = toBoardSummary(b)
	}
	return c.JSON(http.StatusOK, out)
}

// createBoard godoc
//
//	@ID			createBoard
//	@Summary	Create a board
//	@Tags		boards
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		body	body		CreateBoardRequest	true	"Name"
//	@Success	201		{object}	BoardSummary
//	@Failure	400		{object}	ErrorResponse
//	@Failure	401		{object}	ErrorResponse
//	@Failure	409		{object}	ErrorResponse	"At most 100 boards"
//	@Router		/boards [post]
func (h *handlers) createBoard(c *echo.Context) error {
	owner, err := currentClaims(c).UserID()
	if err != nil {
		return err
	}
	var req CreateBoardRequest
	if err = c.Bind(&req); err != nil {
		return invalid("invalid body")
	}
	b, err := h.deps.Boards.Create(c.Request().Context(), owner, req.Name)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, toBoardSummary(b))
}

// getBoard godoc
//
//	@ID			getBoard
//	@Summary	A board with its templates and images; someone else's board only when it is shared
//	@Tags		boards
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id	path		string	true	"Board ID (UUID)"
//	@Success	200	{object}	Board
//	@Failure	400	{object}	ErrorResponse
//	@Failure	401	{object}	ErrorResponse
//	@Failure	404	{object}	ErrorResponse
//	@Router		/boards/{id} [get]
func (h *handlers) getBoard(c *echo.Context) error {
	viewer, id, err := viewerAndBoard(c)
	if err != nil {
		return err
	}
	v, err := h.deps.Boards.Get(c.Request().Context(), viewer, id)
	if err != nil {
		return err
	}
	out := Board{
		BoardSummary: toBoardSummary(v.Board), Mine: v.Mine, Templates: toTemplateHits(v.Templates),
		Images: make([]Image, len(v.Images)),
	}
	for i, img := range v.Images {
		out.Images[i] = toImage(img)
	}
	return c.JSON(http.StatusOK, out)
}

// updateBoard godoc
//
//	@ID			updateBoard
//	@Summary	Rename a board and/or share it (owner only; the favourites keep their name)
//	@Tags		boards
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id		path		string				true	"Board ID (UUID)"
//	@Param		body	body		UpdateBoardRequest	true	"Changes"
//	@Success	200		{object}	BoardSummary
//	@Failure	400		{object}	ErrorResponse
//	@Failure	401		{object}	ErrorResponse
//	@Failure	403		{object}	ErrorResponse
//	@Failure	404		{object}	ErrorResponse
//	@Router		/boards/{id} [patch]
func (h *handlers) updateBoard(c *echo.Context) error {
	owner, id, err := viewerAndBoard(c)
	if err != nil {
		return err
	}
	var req UpdateBoardRequest
	if err = c.Bind(&req); err != nil {
		return invalid("invalid body")
	}
	b, err := h.deps.Boards.Update(c.Request().Context(), owner, id, req.Name, req.Shared)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toBoardSummary(b))
}

// deleteBoard godoc
//
//	@ID			deleteBoard
//	@Summary	Delete a board (owner only; not the favourites)
//	@Tags		boards
//	@Security	BearerAuth
//	@Param		id	path	string	true	"Board ID (UUID)"
//	@Success	204
//	@Failure	400	{object}	ErrorResponse
//	@Failure	401	{object}	ErrorResponse
//	@Failure	403	{object}	ErrorResponse
//	@Failure	404	{object}	ErrorResponse
//	@Router		/boards/{id} [delete]
func (h *handlers) deleteBoard(c *echo.Context) error {
	owner, id, err := viewerAndBoard(c)
	if err != nil {
		return err
	}
	if err = h.deps.Boards.Delete(c.Request().Context(), owner, id); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

// boardItem reads the kind and ID of the item in the path.
func boardItem(c *echo.Context) (domain.ItemKind, uuid.UUID, error) {
	kind := domain.ItemKind(c.Param("kind"))
	if kind != domain.ItemTemplate && kind != domain.ItemImage {
		return "", uuid.Nil, invalid("kind must be template or image")
	}
	item, err := uuid.Parse(c.Param("item"))
	if err != nil {
		return "", uuid.Nil, invalid("invalid item id")
	}
	return kind, item, nil
}

// addBoardItem godoc
//
//	@ID			addBoardItem
//	@Summary	Put a template or one of your images on your board (nothing happens if it is there)
//	@Tags		boards
//	@Security	BearerAuth
//	@Param		id		path	string	true	"Board ID (UUID)"
//	@Param		kind	path	string	true	"What the item is"	Enums(template, image)
//	@Param		item	path	string	true	"Template or image ID (UUID)"
//	@Success	204
//	@Failure	400	{object}	ErrorResponse
//	@Failure	401	{object}	ErrorResponse
//	@Failure	403	{object}	ErrorResponse
//	@Failure	404	{object}	ErrorResponse
//	@Failure	409	{object}	ErrorResponse	"At most 500 items"
//	@Router		/boards/{id}/items/{kind}/{item} [put]
func (h *handlers) addBoardItem(c *echo.Context) error {
	owner, id, err := viewerAndBoard(c)
	if err != nil {
		return err
	}
	kind, item, err := boardItem(c)
	if err != nil {
		return err
	}
	if err = h.deps.Boards.AddItem(c.Request().Context(), owner, id, kind, item); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

// removeBoardItem godoc
//
//	@ID			removeBoardItem
//	@Summary	Take a template or image off your board
//	@Tags		boards
//	@Security	BearerAuth
//	@Param		id		path	string	true	"Board ID (UUID)"
//	@Param		kind	path	string	true	"What the item is"	Enums(template, image)
//	@Param		item	path	string	true	"Template or image ID (UUID)"
//	@Success	204
//	@Failure	400	{object}	ErrorResponse
//	@Failure	401	{object}	ErrorResponse
//	@Failure	403	{object}	ErrorResponse
//	@Failure	404	{object}	ErrorResponse
//	@Router		/boards/{id}/items/{kind}/{item} [delete]
func (h *handlers) removeBoardItem(c *echo.Context) error {
	owner, id, err := viewerAndBoard(c)
	if err != nil {
		return err
	}
	kind, item, err := boardItem(c)
	if err != nil {
		return err
	}
	if err = h.deps.Boards.RemoveItem(c.Request().Context(), owner, id, kind, item); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

// boardSuggestions godoc
//
//	@ID			boardSuggestions
//	@Summary	Templates and images like the ones on a board (images from your own library)
//	@Tags		boards
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id	path		string	true	"Board ID (UUID)"
//	@Success	200	{object}	BoardSuggestions
//	@Failure	400	{object}	ErrorResponse
//	@Failure	401	{object}	ErrorResponse
//	@Failure	404	{object}	ErrorResponse
//	@Failure	503	{object}	ErrorResponse
//	@Router		/boards/{id}/suggestions [get]
func (h *handlers) boardSuggestions(c *echo.Context) error {
	viewer, id, err := viewerAndBoard(c)
	if err != nil {
		return err
	}
	s, err := h.deps.Boards.Suggestions(c.Request().Context(), viewer, id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toBoardSuggestions(s))
}

// SSE timing: a comment line keeps proxies from closing an idle stream; the stream ends when the access token
// expires (the client reconnects with a fresh one) and on shutdown.
const sseKeepAlive = 25 * time.Second

// streamBoardSuggestions godoc
//
//	@ID				streamBoardSuggestions
//	@Summary		Server-sent events with the board's suggestions: now and after every change of the board
//	@Description	Each event is `event: suggestions` with a BoardSuggestions JSON object as data; `event: deleted`
//	@Description	means the board is gone. The stream ends when the access token expires; reconnect with a new one.
//	@Tags			boards
//	@Produce		text/event-stream
//	@Security		BearerAuth
//	@Param			id	path		string	true	"Board ID (UUID)"
//	@Success		200	{object}	BoardSuggestions
//	@Failure		400	{object}	ErrorResponse
//	@Failure		401	{object}	ErrorResponse
//	@Failure		404	{object}	ErrorResponse
//	@Router			/boards/{id}/suggestions/stream [get]
func (h *handlers) streamBoardSuggestions(c *echo.Context) error {
	viewer, id, err := viewerAndBoard(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	changed, stop, err := h.deps.Boards.Watch(ctx, viewer, id)
	if err != nil {
		return err
	}
	defer stop()
	// The server's write timeout is for ordinary requests; this one lasts until the token expires.
	rc := http.NewResponseController(c.Response())
	if err = rc.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	w := c.Response()
	w.Header().Set(echo.HeaderContentType, "text/event-stream")
	w.Header().Set(echo.HeaderCacheControl, "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	es := eventStream{w: w, rc: rc}

	expired := time.NewTimer(max(time.Until(currentClaims(c).ExpiresAt.Time), 0))
	defer expired.Stop()
	keepAlive := time.NewTicker(sseKeepAlive)
	defer keepAlive.Stop()
	// Errors end the stream: the response has started, so the client only sees it end (and reconnects).
	for err = h.pushSuggestions(ctx, es, viewer, id); err == nil; {
		select {
		case <-ctx.Done():
			return nil
		case <-h.streamsDone:
			return nil
		case <-expired.C:
			return nil
		case <-keepAlive.C:
			err = es.comment("keep-alive")
		case <-changed:
			err = h.pushSuggestions(ctx, es, viewer, id)
		}
	}
	return nil
}

// pushSuggestions sends the board's suggestions, "deleted" (and an error, to end the stream) when the board is gone,
// or "failed" when they could not be computed.
func (h *handlers) pushSuggestions(ctx context.Context, es eventStream, viewer, id uuid.UUID) error {
	s, err := h.deps.Boards.Suggestions(ctx, viewer, id)
	switch {
	case domain.KindOf(err) == domain.KindNotFound:
		_ = es.send("deleted", struct{}{})
		return err
	case err != nil:
		h.deps.Log.Warnw("board suggestions failed", "board", id, "err", err)
		detail := ErrorDetail{Code: "internal", Message: "the suggestions failed"}
		if de, ok := errors.AsType[*domain.Error](err); ok {
			detail = ErrorDetail{Code: de.Code, Message: de.Message}
		}
		return es.send("failed", ErrorResponse{Error: detail})
	}
	return es.send("suggestions", toBoardSuggestions(s))
}

// eventStream writes server-sent events.
type eventStream struct {
	w  io.Writer
	rc *http.ResponseController
}

func (e eventStream) send(event string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(e.w, "event: %s\ndata: %s\n\n", event, b); err != nil {
		return err
	}
	return e.rc.Flush()
}

func (e eventStream) comment(text string) error {
	if _, err := fmt.Fprintf(e.w, ": %s\n\n", text); err != nil {
		return err
	}
	return e.rc.Flush()
}
