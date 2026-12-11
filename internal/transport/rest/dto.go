package rest

import (
	"time"

	"github.com/perryprojects/qdrant-prototype/internal/auth"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/service"
)

// UserInfo describes the signed-in account.
type UserInfo struct {
	ID    string `json:"id"    example:"9681fef1-65c8-4617-b987-e45b062ca3dc"`
	Email string `json:"email" example:"admin@example.com"`
	Role  string `json:"role"                                                 enums:"user,admin"`
}

func toUserInfo(u domain.User) UserInfo {
	return UserInfo{ID: u.ID.String(), Email: u.Email, Role: string(u.Role)}
}

// LoginRequest are the credentials of a sign-in.
type LoginRequest struct {
	Email    string `json:"email"    example:"admin@example.com" binding:"required"`
	Password string `json:"password"                             binding:"required"`
}

// SessionResponse carries the short-lived access token. The refresh token is never part of the body;
// it is set as an HttpOnly cookie named refresh_token.
type SessionResponse struct {
	// JWT to send as "Authorization: Bearer <token>".
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"   example:"Bearer"`
	// Lifetime of the access token in seconds.
	ExpiresIn int      `json:"expires_in" example:"900"`
	User      UserInfo `json:"user"`
}

func toSessionResponse(s auth.Session) SessionResponse {
	return SessionResponse{
		AccessToken: s.AccessToken,
		TokenType:   "Bearer",
		ExpiresIn:   int(s.ExpiresIn.Seconds()),
		User:        toUserInfo(s.User),
	}
}

// Image is a stored image with its indexing state and a short-lived download URL.
type Image struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	// Pending until the worker has embedded the image.
	Status string `json:"status" enums:"pending,indexed,failed"`
	// Failure reason when the status is "failed".
	Error     string    `json:"error"`
	CreatedAt time.Time `json:"created_at"`
	// Presigned URL on the object store, valid for a few minutes. Do not send the bearer token to it.
	URL string `json:"url"`
}

func toImage(v service.ImageView) Image {
	return Image{
		ID:          v.ID.String(),
		Filename:    v.Filename,
		ContentType: v.ContentType,
		SizeBytes:   v.SizeBytes,
		Status:      string(v.Status),
		Error:       v.Error,
		CreatedAt:   v.CreatedAt,
		URL:         v.URL,
	}
}

// ImageList is one page of images, newest first.
type ImageList struct {
	Items []Image `json:"items"`
	// Opaque cursor of the next page; omitted on the last page.
	NextCursor string `json:"next_cursor,omitempty"`
}

// UploadResponse acknowledges an upload. Indexing happens asynchronously.
type UploadResponse struct {
	ID     string `json:"id"`
	Status string `json:"status" example:"pending"`
	// False when the image is stored but the job could not be queued; the API queues it again within about 20 minutes.
	Queued bool `json:"queued"`
}

// SearchHit is one search result.
type SearchHit struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	// Cosine similarity between the query and the image; higher is better.
	Score float32 `json:"score"`
	URL   string  `json:"url"`
}

// SearchResponse lists the best matches, best first.
type SearchResponse struct {
	Query string `json:"query"`
	// Embedding model that produced the indexed vectors.
	// TranslatedQuery is the English text that was searched when the query was translated; absent otherwise.
	TranslatedQuery string      `json:"translated_query,omitempty" example:"dog on the beach"`
	Model           string      `json:"model"`
	Results         []SearchHit `json:"results"`
}

func toSearchResponse(r service.SearchResult) SearchResponse {
	out := SearchResponse{
		Query:           r.Query,
		TranslatedQuery: r.Translated,
		Model:           r.Model,
		Results:         make([]SearchHit, len(r.Hits)),
	}
	for i, h := range r.Hits {
		out.Results[i] = SearchHit{
			ID:          h.ID.String(),
			Filename:    h.Filename,
			ContentType: h.ContentType,
			Score:       h.Score,
			URL:         h.URL,
		}
	}

	return out
}

// StatsResponse counts images per indexing state.
type StatsResponse struct {
	Pending int `json:"pending"`
	Indexed int `json:"indexed"`
	Failed  int `json:"failed"`
}

// ReindexResponse reports how many indexing jobs were queued.
type ReindexResponse struct {
	Enqueued int    `json:"enqueued"`
	Scope    string `json:"scope"    enums:"unindexed,all"`
}

// Template is an e-mail template of the shared library.
type Template struct {
	ID              string     `json:"id"`
	Subject         string     `json:"subject"`
	Preheader       string     `json:"preheader"`
	Company         string     `json:"company"`
	Summary         string     `json:"summary"`
	PrimaryCategory string     `json:"primary_category"`
	Categories      []string   `json:"categories"`
	Tags            []string   `json:"tags"`
	Tonality        []string   `json:"tonality"`
	FirstCTA        string     `json:"first_cta"`
	PublishedAt     *time.Time `json:"published_at,omitempty"`
	// ScreenshotURL is a time-limited URL of the desktop screenshot; absent when there is none.
	ScreenshotURL string `json:"screenshot_url,omitempty"`
}

// TemplateHit is one result of a template search.
type TemplateHit struct {
	Template

	// Excerpt is the beginning of the e-mail's text.
	Excerpt string `json:"excerpt"`
	// Score: cosine similarity for a text search; a fused rank score (reciprocal rank fusion) with visual=true; the
	// similarity for similar templates and duplicates; the closeness to the group's centre for a group's members.
	// Higher is better either way.
	Score float32 `json:"score"`
	// Similarity to the template the list is about (similar templates only).
	Similarity *TemplateSimilarity `json:"similarity,omitempty"`
	// Variants is how many near-duplicates of this template the list left out.
	Variants int `json:"variants"`
}

// FacetValue is a filter value and how many templates have it.
type FacetValue struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

// TemplateFacets are the values of the template filters, most frequent first (years newest first; the 1,000 most
// frequent senders).
type TemplateFacets struct {
	Categories []FacetValue `json:"categories"`
	Companies  []FacetValue `json:"companies"`
	Years      []FacetValue `json:"years"`
}

func toFacetValues(vs []domain.FacetValue) []FacetValue {
	out := make([]FacetValue, len(vs))
	for i, v := range vs {
		out[i] = FacetValue{Value: v.Value, Count: v.Count}
	}
	return out
}

// TemplateSimilarity is how similar two templates are.
type TemplateSimilarity struct {
	// Score is the mean of Text and Image, or Text when one of the two has no screenshot.
	Score float32 `json:"score"`
	// Text is the cosine similarity of the texts (multilingual text model).
	Text float32 `json:"text"`
	// Image is the cosine similarity of the screenshots (image model); absent when one has none.
	Image *float32 `json:"image,omitempty"`
}

// TemplateGroup is a group of similar templates found by the analysis.
type TemplateGroup struct {
	ID int `json:"id"`
	// Label names the most telling categories of its members.
	Label string `json:"label"`
	Size  int    `json:"size"`
	// Examples are its most typical members.
	Examples []TemplateHit `json:"examples"`
}

// TemplateGroupsResponse lists the groups, largest first; empty before the first analysis.
type TemplateGroupsResponse struct {
	Groups []TemplateGroup `json:"groups"`
}

// TemplatePage is a page of templates and how many there are in all.
type TemplatePage struct {
	Total   int64         `json:"total"`
	Results []TemplateHit `json:"results"`
}

// DuplicateGroup is a set of near-duplicate templates, oldest first.
type DuplicateGroup struct {
	Templates []TemplateHit `json:"templates"`
}

// DuplicatesResponse is a page of the near-duplicate groups (largest first) and how many there are.
type DuplicatesResponse struct {
	Total  int64            `json:"total"`
	Groups []DuplicateGroup `json:"groups"`
}

// TemplateSearchResponse lists the best matching templates, best first.
type TemplateSearchResponse struct {
	Query string `json:"query"`
	// Visual reports whether the screenshots were searched too.
	Visual  bool          `json:"visual"`
	Results []TemplateHit `json:"results"`
}

// TemplateDetail is one template with its full text.
type TemplateDetail struct {
	Template

	Body           string `json:"body"`
	TargetAudience string `json:"target_audience"`
}

const excerptRunes = 600

func toTemplate(h service.TemplateHit) Template {
	t := h.Template
	return Template{
		ID: t.ID.String(), Subject: t.Subject, Preheader: t.Preheader, Company: t.Company, Summary: t.Summary,
		PrimaryCategory: t.PrimaryCategory, Categories: nonNil(t.Categories), Tags: nonNil(t.Tags),
		Tonality: nonNil(t.Tonality), FirstCTA: t.FirstCTA, PublishedAt: t.PublishedAt, ScreenshotURL: h.ScreenshotURL,
	}
}

func toTemplateSearchResponse(r service.TemplateResult) TemplateSearchResponse {
	return TemplateSearchResponse{Query: r.Query, Visual: r.Visual, Results: toTemplateHits(r.Hits)}
}

func toTemplateHits(hs []service.TemplateHit) []TemplateHit {
	out := make([]TemplateHit, len(hs))
	for i, h := range hs {
		excerpt := []rune(h.Template.Body)
		if len(excerpt) > excerptRunes {
			excerpt = append(excerpt[:excerptRunes], '…')
		}
		out[i] = TemplateHit{Template: toTemplate(h), Excerpt: string(excerpt), Score: h.Score, Variants: h.Variants}
		if h.Similarity != nil {
			sim := toTemplateSimilarity(*h.Similarity)
			out[i].Similarity = &sim
		}
	}
	return out
}

func toTemplateSimilarity(m domain.TemplateMatch) TemplateSimilarity {
	out := TemplateSimilarity{Score: m.Score(), Text: m.Text}
	if m.HasImage {
		out.Image = &m.Image
	}
	return out
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
