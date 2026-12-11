package rest_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/service"
	"github.com/perryprojects/qdrant-prototype/internal/transport/rest"
)

type fakeBoards struct {
	mu      sync.Mutex
	board   domain.Board
	added   []domain.BoardItem
	calls   int
	changed chan struct{}
	// afterSuggestions runs after every Suggestions call with the number of calls so far.
	afterSuggestions func(n int)
}

func (f *fakeBoards) List(context.Context, uuid.UUID) ([]domain.Board, error) {
	return []domain.Board{f.board}, nil
}

func (f *fakeBoards) Create(_ context.Context, owner uuid.UUID, name string) (domain.Board, error) {
	return domain.Board{ID: uuid.New(), OwnerID: owner, Name: name}, nil
}

func (f *fakeBoards) Get(_ context.Context, viewer, id uuid.UUID) (service.BoardView, error) {
	if id != f.board.ID {
		return service.BoardView{}, domain.NewError(domain.KindNotFound, "not_found", "board not found")
	}
	return service.BoardView{Board: f.board, Mine: viewer == f.board.OwnerID}, nil
}

func (f *fakeBoards) Update(_ context.Context, _, _ uuid.UUID, name *string, shared *bool) (domain.Board, error) {
	b := f.board
	if name != nil {
		b.Name = *name
	}
	if shared != nil {
		b.Shared = *shared
	}
	return b, nil
}

func (f *fakeBoards) Delete(context.Context, uuid.UUID, uuid.UUID) error {
	return domain.NewError(domain.KindForbidden, "forbidden", "only the owner changes a board")
}

func (f *fakeBoards) AddItem(_ context.Context, _, _ uuid.UUID, kind domain.ItemKind, item uuid.UUID) error {
	f.added = append(f.added, domain.BoardItem{Kind: kind, ID: item})
	return nil
}

func (f *fakeBoards) RemoveItem(context.Context, uuid.UUID, uuid.UUID, domain.ItemKind, uuid.UUID) error {
	return nil
}

func (f *fakeBoards) Suggestions(context.Context, uuid.UUID, uuid.UUID) (service.Suggestions, error) {
	f.mu.Lock()
	f.calls++
	n := f.calls
	f.mu.Unlock()
	defer func() {
		if f.afterSuggestions != nil {
			f.afterSuggestions(n)
		}
	}()
	return service.Suggestions{Templates: []service.TemplateHit{{Template: domain.EmailTemplate{ID: uuid.New()}}}}, nil
}

func (f *fakeBoards) Watch(context.Context, uuid.UUID, uuid.UUID) (<-chan struct{}, func(), error) {
	return f.changed, func() {}, nil
}

func boardServer(t *testing.T, f *fakeBoards) *harness {
	t.Helper()
	h := newHarness(t)
	d := h.deps()
	d.Boards = f
	srv, err := newServer(d)
	if err != nil {
		t.Fatal(err)
	}
	h.srv = srv
	f.board.OwnerID = h.auth.user.ID
	return h
}

func TestBoardRoutes(t *testing.T) {
	t.Parallel()
	f := &fakeBoards{board: domain.Board{ID: uuid.New(), Name: "Favoriten", Favorites: true,
		Items: []domain.BoardItem{{Kind: domain.ItemImage, ID: uuid.New()}}}}
	h := boardServer(t, f)
	tok := bearer(h.token(domain.RoleUser))
	base := "/api/v1/boards/" + f.board.ID.String()

	list := decode[rest.BoardsResponse](t, h.do(http.MethodGet, "/api/v1/boards", nil, tok))
	if len(list.Boards) != 1 || !list.Boards[0].Favorites || list.Boards[0].Items[0].Kind != "image" {
		t.Fatalf("%+v", list)
	}
	if b := decode[rest.Board](t, h.do(http.MethodGet, base, nil, tok)); !b.Mine || b.Templates == nil {
		t.Fatalf("%+v", b)
	}
	rec := h.do(http.MethodPost, "/api/v1/boards", jsonBody(map[string]string{"name": "Sommer"}), withJSON(tok))
	if rec.Code != http.StatusCreated || decode[rest.BoardSummary](t, rec).Name != "Sommer" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	upd := decode[rest.BoardSummary](t, h.do(http.MethodPatch, base, jsonBody(map[string]bool{"shared": true}),
		withJSON(tok)))
	if !upd.Shared || upd.Name != "Favoriten" {
		t.Fatalf("%+v", upd)
	}
	item := uuid.New()
	if rec = h.do(http.MethodPut, base+"/items/template/"+item.String(), nil, tok); rec.Code != http.StatusNoContent ||
		len(f.added) != 1 || f.added[0].ID != item || f.added[0].Kind != domain.ItemTemplate {
		t.Fatalf("%d %+v", rec.Code, f.added)
	}
	wantError(t, h.do(http.MethodPut, base+"/items/video/"+item.String(), nil, tok), 400, "invalid_input")
	wantError(t, h.do(http.MethodDelete, base, nil, tok), 403, "forbidden")
	wantError(t, h.do(http.MethodGet, "/api/v1/boards/"+uuid.NewString(), nil, tok), 404, "not_found")
	wantError(t, h.do(http.MethodGet, "/api/v1/boards", nil, nil), 401, "unauthorized")
}

func withJSON(hdr map[string]string) map[string]string {
	out := map[string]string{"Content-Type": "application/json"}
	maps.Copy(out, hdr)
	return out
}

func TestBoardSuggestionStreamSendsAnEventPerChange(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &fakeBoards{board: domain.Board{ID: uuid.New()}, changed: make(chan struct{}, 1)}
	f.afterSuggestions = func(n int) {
		if n == 1 {
			f.changed <- struct{}{} // the board changes after the first event
		} else {
			cancel() // the client leaves after the second
		}
	}
	h := boardServer(t, f)

	req := httptest.NewRequestWithContext(ctx, http.MethodGet,
		"/api/v1/boards/"+f.board.ID.String()+"/suggestions/stream", nil)
	req.Header.Set("Authorization", "Bearer "+h.token(domain.RoleUser))
	rec := httptest.NewRecorder()
	h.srv.Handler().ServeHTTP(rec, req)

	body := rec.Body.String()
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/event-stream" ||
		strings.Count(body, "event: suggestions\ndata: {") != 2 {
		t.Fatalf("%d %q", rec.Code, body)
	}
}
