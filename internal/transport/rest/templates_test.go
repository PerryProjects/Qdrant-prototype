package rest_test

import (
	"bytes"
	"context"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/service"
	"github.com/perryprojects/qdrant-prototype/internal/transport/rest"
)

type fakeTemplates struct {
	visual  bool
	limit   int
	tpl     domain.EmailTemplate
	filter  domain.TemplateFilter
	picture []byte
}

func (f *fakeTemplates) Search(
	_ context.Context,
	q string,
	limit int,
	visual bool,
	filter domain.TemplateFilter,
) (service.TemplateResult, error) {
	f.visual, f.limit, f.filter = visual, limit, filter
	return service.TemplateResult{Query: q, Visual: visual, Hits: []service.TemplateHit{
		{Template: f.tpl, ScreenshotURL: "https://s3/x.png", Score: 0.5, Variants: 2},
	}}, nil
}

func (f *fakeTemplates) SearchByImage(
	_ context.Context,
	picture []byte,
	limit int,
	filter domain.TemplateFilter,
) (service.TemplateResult, error) {
	f.picture, f.limit, f.filter = picture, limit, filter
	return service.TemplateResult{Visual: true, Hits: []service.TemplateHit{{Template: f.tpl}}}, nil
}

func (f *fakeTemplates) Facets(context.Context) (domain.TemplateFacets, error) {
	return domain.TemplateFacets{Categories: []domain.FacetValue{{Value: "Mode", Count: 12}}}, nil
}

func (f *fakeTemplates) Get(_ context.Context, id uuid.UUID) (service.TemplateHit, error) {
	if id != f.tpl.ID {
		return service.TemplateHit{}, domain.NewError(domain.KindNotFound, "not_found", "template not found")
	}
	return service.TemplateHit{Template: f.tpl}, nil
}

func (f *fakeTemplates) Similar(_ context.Context, id uuid.UUID, limit int) (service.TemplateResult, error) {
	if id != f.tpl.ID {
		return service.TemplateResult{}, domain.NewError(domain.KindNotFound, "not_found", "template not found")
	}
	f.limit = limit
	m := domain.TemplateMatch{Text: 0.8, Image: 0.6, HasImage: true}
	return service.TemplateResult{Query: id.String(), Visual: true, Hits: []service.TemplateHit{
		{Template: f.tpl, Score: m.Score(), Similarity: &m},
	}}, nil
}

func (f *fakeTemplates) Compare(_ context.Context, _, b uuid.UUID) (domain.TemplateMatch, error) {
	return domain.TemplateMatch{ID: b.String(), Text: 0.5}, nil
}

func (f *fakeTemplates) Groups(context.Context) ([]service.TemplateGroupOverview, error) {
	return []service.TemplateGroupOverview{{
		Group:    domain.TemplateGroup{ID: 1, Label: "Sale", Size: 7},
		Examples: []service.TemplateHit{{Template: f.tpl}},
	}}, nil
}

func (f *fakeTemplates) GroupMembers(
	_ context.Context,
	group, limit, offset int,
) ([]service.TemplateHit, int64, error) {
	f.limit = limit + offset + group*1000
	return []service.TemplateHit{{Template: f.tpl, Score: 0.9}}, 7, nil
}

func (f *fakeTemplates) Duplicates(_ context.Context, limit, offset int) ([][]service.TemplateHit, int64, error) {
	f.limit = limit + offset
	return [][]service.TemplateHit{{{Template: f.tpl, Score: 0.97}, {Template: f.tpl, Score: 0.97}}}, 3, nil
}

func templateServer(t *testing.T, templates rest.TemplateService) *harness {
	t.Helper()
	h := newHarness(t)
	d := h.deps()
	d.Templates = templates
	srv, err := newServer(d)
	if err != nil {
		t.Fatal(err)
	}
	h.srv = srv
	return h
}

func TestTemplateSearchReturnsExcerptsAndPassesTheVisualFlag(t *testing.T) {
	t.Parallel()
	f := &fakeTemplates{tpl: domain.EmailTemplate{ID: uuid.New(), Subject: "40% off", Body: strings.Repeat("ä", 700)}}
	h := templateServer(t, f)
	tok := bearer(h.token(domain.RoleUser))

	rec := h.do(http.MethodGet, "/api/v1/templates/search?q=Black+Friday&limit=3&visual=true", nil, tok)
	if rec.Code != http.StatusOK || !f.visual || f.limit != 3 {
		t.Fatalf("%d %s visual=%v limit=%d", rec.Code, rec.Body, f.visual, f.limit)
	}
	res := decode[rest.TemplateSearchResponse](t, rec)
	hit := res.Results[0]
	if res.Query != "Black Friday" || !res.Visual || hit.Subject != "40% off" || hit.ScreenshotURL == "" ||
		len([]rune(hit.Excerpt)) != 601 || hit.Categories == nil {
		t.Fatalf("%+v", res)
	}
	if h.do(http.MethodGet, "/api/v1/templates/search?q=x&visual=false", nil, tok); f.visual {
		t.Fatal("visual=false must search by text only")
	}
	if h.do(http.MethodGet, "/api/v1/templates/search?q=x", nil, tok); !f.visual {
		t.Fatal("the screenshots are searched by default")
	}
	wantError(t, h.do(http.MethodGet, "/api/v1/templates/search?q=x&visual=maybe", nil, tok), 400, "invalid_input")
	wantError(t, h.do(http.MethodGet, "/api/v1/templates/search?q=x&limit=0", nil, tok), 400, "invalid_input")
	wantError(t, h.do(http.MethodGet, "/api/v1/templates/search?q=x", nil, nil), 401, "unauthorized")
}

func TestGetTemplateReturnsTheFullText(t *testing.T) {
	t.Parallel()
	f := &fakeTemplates{tpl: domain.EmailTemplate{ID: uuid.New(), Body: "the whole text", TargetAudience: "runners"}}
	h := templateServer(t, f)
	tok := bearer(h.token(domain.RoleUser))
	d := decode[rest.TemplateDetail](t, h.do(http.MethodGet, "/api/v1/templates/"+f.tpl.ID.String(), nil, tok))
	if d.Body != "the whole text" || d.TargetAudience != "runners" || d.ID != f.tpl.ID.String() {
		t.Fatalf("%+v", d)
	}
	wantError(t, h.do(http.MethodGet, "/api/v1/templates/"+uuid.NewString(), nil, tok), 404, "not_found")
	wantError(t, h.do(http.MethodGet, "/api/v1/templates/nope", nil, tok), 400, "invalid_input")
}

func TestTemplateRoutesAnswer503WithoutATextModel(t *testing.T) {
	t.Parallel()
	h := newHarness(t) // no template service
	tok := bearer(h.token(domain.RoleUser))
	wantError(t, h.do(http.MethodGet, "/api/v1/templates/search?q=x", nil, tok), 503, "templates_unavailable")
	wantError(t, h.do(http.MethodGet, "/api/v1/templates/"+uuid.NewString(), nil, tok), 503, "templates_unavailable")
	wantError(t, h.do(http.MethodGet, "/api/v1/templates/groups", nil, tok), 503, "templates_unavailable")
	wantError(t, h.do(http.MethodGet, "/api/v1/templates/duplicates", nil, tok), 503, "templates_unavailable")
}

func TestSimilarAndCompareTemplates(t *testing.T) {
	t.Parallel()
	f := &fakeTemplates{tpl: domain.EmailTemplate{ID: uuid.New(), Subject: "40% off"}}
	h := templateServer(t, f)
	tok := bearer(h.token(domain.RoleUser))
	base := "/api/v1/templates/" + f.tpl.ID.String()

	res := decode[rest.TemplateSearchResponse](t, h.do(http.MethodGet, base+"/similar?limit=5", nil, tok))
	sim := res.Results[0].Similarity
	if f.limit != 5 || sim == nil || sim.Text != 0.8 || sim.Image == nil || *sim.Image != 0.6 ||
		math.Abs(float64(sim.Score)-0.7) > 1e-6 {
		t.Fatalf("%+v", res)
	}
	wantError(t, h.do(http.MethodGet, "/api/v1/templates/"+uuid.NewString()+"/similar", nil, tok), 404, "not_found")
	wantError(t, h.do(http.MethodGet, base+"/similar?limit=x", nil, tok), 400, "invalid_input")

	other := uuid.NewString()
	cmp := decode[rest.TemplateSimilarity](t, h.do(http.MethodGet, base+"/compare/"+other, nil, tok))
	if cmp.Text != 0.5 || cmp.Score != 0.5 || cmp.Image != nil {
		t.Fatalf("without screenshots the image score is absent: %+v", cmp)
	}
	wantError(t, h.do(http.MethodGet, base+"/compare/nope", nil, tok), 400, "invalid_input")
}

func TestTemplateGroupsAndDuplicates(t *testing.T) {
	t.Parallel()
	f := &fakeTemplates{tpl: domain.EmailTemplate{ID: uuid.New(), Subject: "40% off"}}
	h := templateServer(t, f)
	tok := bearer(h.token(domain.RoleUser))

	groups := decode[rest.TemplateGroupsResponse](t, h.do(http.MethodGet, "/api/v1/templates/groups", nil, tok))
	if len(groups.Groups) != 1 || groups.Groups[0].Label != "Sale" || len(groups.Groups[0].Examples) != 1 {
		t.Fatalf("%+v", groups)
	}
	pg := decode[rest.TemplatePage](t, h.do(http.MethodGet, "/api/v1/templates/groups/2?limit=10&offset=20", nil, tok))
	if pg.Total != 7 || len(pg.Results) != 1 || f.limit != 2030 {
		t.Fatalf("%+v limit=%d", pg, f.limit)
	}
	wantError(t, h.do(http.MethodGet, "/api/v1/templates/groups/0", nil, tok), 400, "invalid_input")
	wantError(t, h.do(http.MethodGet, "/api/v1/templates/groups/1?offset=x", nil, tok), 400, "invalid_input")

	dups := decode[rest.DuplicatesResponse](t, h.do(http.MethodGet, "/api/v1/templates/duplicates?offset=4", nil, tok))
	if dups.Total != 3 || len(dups.Groups) != 1 || len(dups.Groups[0].Templates) != 2 || f.limit != 28 {
		t.Fatalf("%+v limit=%d", dups, f.limit)
	}
	wantError(t, h.do(http.MethodGet, "/api/v1/templates/duplicates", nil, nil), 401, "unauthorized")
}

func TestTemplateSearchReadsTheFiltersAndReportsVariants(t *testing.T) {
	t.Parallel()
	f := &fakeTemplates{tpl: domain.EmailTemplate{ID: uuid.New()}}
	h := templateServer(t, f)
	tok := bearer(h.token(domain.RoleUser))

	rec := h.do(
		http.MethodGet,
		"/api/v1/templates/search?q=x&category=Mode&category=Sale&company=Zalando&year_from=2023&year_to=2025",
		nil,
		tok,
	)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if want := (domain.TemplateFilter{Categories: []string{"Mode", "Sale"}, Company: "Zalando", YearFrom: 2023,
		YearTo: 2025}); !slices.Equal(f.filter.Categories, want.Categories) || f.filter.Company != want.Company ||
		f.filter.YearFrom != want.YearFrom || f.filter.YearTo != want.YearTo {
		t.Fatalf("%+v", f.filter)
	}
	if res := decode[rest.TemplateSearchResponse](t, rec); res.Results[0].Variants != 2 {
		t.Fatalf("%+v", res.Results[0])
	}
	wantError(t, h.do(http.MethodGet, "/api/v1/templates/search?q=x&year_from=abc", nil, tok), 400, "invalid_input")

	facets := decode[rest.TemplateFacets](t, h.do(http.MethodGet, "/api/v1/templates/facets", nil, tok))
	if len(facets.Categories) != 1 || facets.Categories[0].Count != 12 || facets.Years == nil {
		t.Fatalf("%+v", facets)
	}
}

func TestTemplateSearchByImageTakesAnUpload(t *testing.T) {
	t.Parallel()
	f := &fakeTemplates{tpl: domain.EmailTemplate{ID: uuid.New()}}
	h := templateServer(t, f)
	tok := bearer(h.token(domain.RoleUser))

	body, ct := multipartBody("file", "shot.png", pngBytes())
	hdr := bearer(h.token(domain.RoleUser))
	hdr["Content-Type"] = ct
	rec := h.do(http.MethodPost, "/api/v1/templates/search/image?limit=5&company=Shop", body, hdr)
	if rec.Code != http.StatusOK || !bytes.Equal(f.picture, pngBytes()) || f.limit != 5 || f.filter.Company != "Shop" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantError(t, h.do(http.MethodPost, "/api/v1/templates/search/image", strings.NewReader("x"), tok), 400,
		"invalid_input")
}
