// Package mcp offers the e-mail template library to AI assistants (Claude and others) as a Model Context Protocol
// server over stdio. Only the shared template library is offered: the users' images are private.
package mcp

import (
	"context"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/service"
)

// BlobReader reads a stored screenshot.
type BlobReader interface {
	Get(ctx context.Context, key string, maxBytes int64) ([]byte, error)
}

const (
	defaultLimit  = 10
	excerptRunes  = 400
	maxScreenshot = 20 << 20
)

// Template is a template as the tools return it.
type Template struct {
	ID          string   `json:"id"`
	Subject     string   `json:"subject"`
	Preheader   string   `json:"preheader,omitempty"`
	Company     string   `json:"company"`
	Categories  []string `json:"categories"`
	PublishedAt string   `json:"published_at,omitempty" jsonschema:"publication date, YYYY-MM-DD"`
	// Excerpt is the start of the e-mail's text (the whole text with get_template).
	Excerpt string `json:"excerpt,omitempty"`
	// Percent is how well it matches the search, or how similar it is to the template asked about (0-100).
	Percent int `json:"percent,omitempty"`
	// Variants is how many near-duplicates of it the list left out.
	Variants int `json:"variants,omitempty"`
}

// Templates is a list of templates.
type Templates struct {
	Templates []Template `json:"templates"`
}

func toTemplate(h service.TemplateHit, withBody bool) Template {
	t := h.Template
	out := Template{
		ID: t.ID.String(), Subject: t.Subject, Preheader: t.Preheader, Company: t.Company, Categories: t.Categories,
		Variants: h.Variants,
	}
	if t.PublishedAt != nil {
		out.PublishedAt = t.PublishedAt.Format(time.DateOnly)
	}
	switch {
	case withBody:
		out.Excerpt = t.Body
	case utf8.RuneCountInString(t.Body) > excerptRunes:
		out.Excerpt = string([]rune(t.Body)[:excerptRunes]) + " …"
	default:
		out.Excerpt = t.Body
	}
	if h.Similarity != nil {
		out.Percent = percent(h.Similarity.Score())
	}
	return out
}

func toTemplates(hits []service.TemplateHit) Templates {
	out := Templates{Templates: make([]Template, len(hits))}
	for i, h := range hits {
		out.Templates[i] = toTemplate(h, false)
	}
	return out
}

func percent(score float32) int { return int(score*100 + 0.5) } //nolint:mnd // a percentage

// SearchInput is a template search.
type SearchInput struct {
	Query      string   `json:"query"                jsonschema:"what to look for, in German or English, e.g. 'Black Friday Rabatt Mode'"`
	Limit      int      `json:"limit,omitempty"      jsonschema:"number of results, 1-50 (default 10)"`
	TextOnly   bool     `json:"text_only,omitempty"  jsonschema:"search the text only, not the screenshots"`
	Categories []string `json:"categories,omitempty" jsonschema:"only templates with all of these categories (see template_filters)"`
	Company    string   `json:"company,omitempty"    jsonschema:"only templates of this sender, exact (see template_filters)"`
	YearFrom   int      `json:"year_from,omitempty"  jsonschema:"only templates published in or after this year"`
	YearTo     int      `json:"year_to,omitempty"    jsonschema:"only templates published in or before this year"`
}

// IDInput names a template.
type IDInput struct {
	ID    string `json:"id"              jsonschema:"template ID (UUID)"`
	Limit int    `json:"limit,omitempty" jsonschema:"number of results, 1-50 (default 10); similar_templates only"`
}

// GetInput asks for a template.
type GetInput struct {
	ID         string `json:"id"                   jsonschema:"template ID (UUID)"`
	Screenshot *bool  `json:"screenshot,omitempty" jsonschema:"also return the top of the screenshot as an image (default true)"`
}

// CompareInput names two templates.
type CompareInput struct {
	A string `json:"a" jsonschema:"template ID (UUID)"`
	B string `json:"b" jsonschema:"the other template's ID (UUID)"`
}

// Comparison is how similar two templates are.
type Comparison struct {
	Percent     int    `json:"percent"                 jsonschema:"combined similarity: mean of text and screenshot"`
	TextPercent int    `json:"text_percent"`
	ImagePct    *int   `json:"image_percent,omitempty" jsonschema:"absent when a template has no screenshot"`
	Verdict     string `json:"verdict"`
}

// Group is a topic group of the library.
type Group struct {
	ID       int        `json:"id"`
	Label    string     `json:"label"`
	Size     int        `json:"size"`
	Examples []Template `json:"examples"`
}

// Groups are the topic groups.
type Groups struct {
	Groups []Group `json:"groups"`
}

// Filters are the values the search filters accept, with their counts.
type Filters struct {
	Categories []Facet `json:"categories"`
	Companies  []Facet `json:"companies"  jsonschema:"the 100 senders with the most templates"`
	Years      []Facet `json:"years"`
}

// Facet is a filter value and how many templates have it.
type Facet struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

func toFacets(vs []domain.FacetValue) []Facet {
	out := make([]Facet, len(vs))
	for i, v := range vs {
		out[i] = Facet{Value: v.Value, Count: v.Count}
	}
	return out
}

const facetCompanies = 100

// verdict names a similarity like the web app does (web/src/similarity.ts).
func verdict(score float32) string {
	switch {
	case score >= 0.95: //nolint:mnd // the bands of the README
		return "almost identical (same e-mail or a variant)"
	case score >= 0.85: //nolint:mnd // the bands of the README
		return "very similar"
	case score >= 0.7: //nolint:mnd // the bands of the README
		return "similar"
	case score >= 0.6: //nolint:mnd // the bands of the README
		return "loosely similar"
	default:
		return "hardly similar (random pairs score about 46 %)"
	}
}

func parseID(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, fmt.Errorf("invalid template id %q", s)
	}
	return id, nil
}

func orDefault(limit int) int {
	if limit == 0 {
		return defaultLimit
	}
	return limit
}

// NewServer builds the MCP server with the template tools.
func NewServer(templates *service.Templates, blobs BlobReader, version string) *mcp.Server {
	s := mcp.NewServer(
		&mcp.Implementation{Name: "imgsearch-templates", Title: "E-mail template library", Version: version},
		&mcp.ServerOptions{Instructions: "A library of about 19,000 marketing e-mails (newsletters) of many brands, " +
			"searchable by meaning in German or English, by text and by screenshot. Use template_filters to see the " +
			"categories and senders, search_templates to find e-mails, get_template to read one and see its " +
			"screenshot, similar_templates and compare_templates for similarity (in percent; random pairs score " +
			"about 46 %, from 95 % on it is the same e-mail or a variant)."},
	)
	t := tools{templates: templates, blobs: blobs}
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}
	mcp.AddTool(s, &mcp.Tool{Name: "search_templates", Annotations: readOnly, Description: "Find marketing e-mails " +
		"by meaning (German or English), by text and screenshot, with optional filters."}, t.search)
	mcp.AddTool(s, &mcp.Tool{Name: "get_template", Annotations: readOnly, Description: "Read a marketing e-mail: " +
		"subject, sender, categories, its whole text and the top of its screenshot."}, t.get)
	mcp.AddTool(s, &mcp.Tool{Name: "similar_templates", Annotations: readOnly, Description: "Marketing e-mails most " +
		"similar to one (by text and screenshot), with the similarity in percent."}, t.similar)
	mcp.AddTool(s, &mcp.Tool{Name: "compare_templates", Annotations: readOnly, Description: "How similar two " +
		"marketing e-mails are, in percent, by text and by screenshot."}, t.compare)
	mcp.AddTool(s, &mcp.Tool{Name: "list_template_groups", Annotations: readOnly, Description: "The topic groups " +
		"of the library (computed from the e-mails' content), with their size and examples."}, t.groups)
	mcp.AddTool(s, &mcp.Tool{Name: "template_filters", Annotations: readOnly, Description: "The categories, " +
		"senders and years search_templates can filter on, with how many e-mails have each."}, t.filters)
	return s
}

type tools struct {
	templates *service.Templates
	blobs     BlobReader
}

func (t tools) search(
	ctx context.Context,
	_ *mcp.CallToolRequest,
	in SearchInput,
) (*mcp.CallToolResult, Templates, error) {
	res, err := t.templates.Search(ctx, in.Query, orDefault(in.Limit), !in.TextOnly, domain.TemplateFilter{
		Categories: in.Categories, Company: in.Company, YearFrom: in.YearFrom, YearTo: in.YearTo,
	})
	if err != nil {
		return nil, Templates{}, err
	}
	return nil, toTemplates(res.Hits), nil
}

func (t tools) get(ctx context.Context, _ *mcp.CallToolRequest, in GetInput) (*mcp.CallToolResult, Template, error) {
	id, err := parseID(in.ID)
	if err != nil {
		return nil, Template{}, err
	}
	h, err := t.templates.Get(ctx, id)
	if err != nil {
		return nil, Template{}, err
	}
	out := toTemplate(h, true)
	if (in.Screenshot != nil && !*in.Screenshot) || h.Template.ScreenshotKey == "" {
		return nil, out, nil
	}
	shot, err := t.blobs.Get(ctx, h.Template.ScreenshotKey, maxScreenshot)
	if err == nil {
		shot, err = service.TopOfScreenshot(shot)
	}
	if err != nil {
		return nil, Template{}, fmt.Errorf("reading the screenshot: %w", err)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: describe(out)},
		&mcp.ImageContent{Data: shot, MIMEType: "image/jpeg"},
	}}, out, nil
}

func (t tools) similar(
	ctx context.Context,
	_ *mcp.CallToolRequest,
	in IDInput,
) (*mcp.CallToolResult, Templates, error) {
	id, err := parseID(in.ID)
	if err != nil {
		return nil, Templates{}, err
	}
	res, err := t.templates.Similar(ctx, id, orDefault(in.Limit))
	if err != nil {
		return nil, Templates{}, err
	}
	return nil, toTemplates(res.Hits), nil
}

func (t tools) compare(
	ctx context.Context,
	_ *mcp.CallToolRequest,
	in CompareInput,
) (*mcp.CallToolResult, Comparison, error) {
	a, err := parseID(in.A)
	if err != nil {
		return nil, Comparison{}, err
	}
	b, err := parseID(in.B)
	if err != nil {
		return nil, Comparison{}, err
	}
	m, err := t.templates.Compare(ctx, a, b)
	if err != nil {
		return nil, Comparison{}, err
	}
	out := Comparison{Percent: percent(m.Score()), TextPercent: percent(m.Text), Verdict: verdict(m.Score())}
	if m.HasImage {
		p := percent(m.Image)
		out.ImagePct = &p
	}
	return nil, out, nil
}

func (t tools) groups(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, Groups, error) {
	gs, err := t.templates.Groups(ctx)
	if err != nil {
		return nil, Groups{}, err
	}
	out := Groups{Groups: make([]Group, len(gs))}
	for i, g := range gs {
		out.Groups[i] = Group{
			ID: g.Group.ID, Label: g.Group.Label, Size: g.Group.Size, Examples: toTemplates(g.Examples).Templates,
		}
	}
	return nil, out, nil
}

func (t tools) filters(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, Filters, error) {
	f, err := t.templates.Facets(ctx)
	if err != nil {
		return nil, Filters{}, err
	}
	return nil, Filters{
		Categories: toFacets(f.Categories),
		Companies:  toFacets(f.Companies[:min(len(f.Companies), facetCompanies)]),
		Years:      toFacets(f.Years),
	}, nil
}

func describe(t Template) string {
	return fmt.Sprintf("Subject: %s\nPreheader: %s\nSender: %s\nCategories: %v\nPublished: %s\nID: %s\n\n%s",
		t.Subject, t.Preheader, t.Company, t.Categories, t.PublishedAt, t.ID, t.Excerpt)
}
