package domain

import (
	"time"

	"github.com/google/uuid"
)

// EmailTemplate is a marketing e-mail from the template library, shared by all users. Its indexing state uses the
// image statuses.
type EmailTemplate struct {
	ID               uuid.UUID
	Slug             string
	Subject          string
	Preheader        string
	Company          string
	Body             string // plain text; e-mail addresses are masked on import
	FirstCTA         string
	Summary          string
	PrimaryCategory  string
	Categories       []string
	Tags             []string
	Tonality         []string
	TargetAudience   string
	PublishedAt      *time.Time
	SourceScreenshot string // URL of the desktop screenshot in the crawl
	ScreenshotKey    string // the screenshot's copy in the object store; "" until copied
	Status           ImageStatus
	TextModel        string
	ImageModel       string
	Error            string
	// Written by the analysis (zero until it ran): the template's group and its closeness to the group's centre, and
	// for a near-duplicate the ID shared by its group (the oldest member) and the similarity to its closest twin.
	GroupID        int
	GroupScore     float32
	DuplicateGroup uuid.UUID
	DuplicateScore float32
}

// TemplateGroup is a group of similar templates found by the analysis; IDs start at 1 with the largest group.
type TemplateGroup struct {
	ID    int
	Label string
	Size  int
}

// TemplateAnalysis is the analysis result of one template.
type TemplateAnalysis struct {
	ID             uuid.UUID
	GroupID        int
	GroupScore     float32
	DuplicateGroup uuid.UUID // uuid.Nil: no near-duplicate
	DuplicateScore float32
}

// TemplateMatch is the similarity of a template to another one: the cosine of their text vectors and, when both have
// a screenshot vector, of those.
type TemplateMatch struct {
	ID       string
	Text     float32
	Image    float32
	HasImage bool
}

// Score is the overall similarity: the mean of the text and the screenshot cosine, the text cosine alone without
// screenshots.
func (m TemplateMatch) Score() float32 {
	if !m.HasImage {
		return m.Text
	}
	return (m.Text + m.Image) / 2 //nolint:mnd // the mean of two
}

// TemplatePoint holds the two vectors of a template (its text and its screenshot) and the fields searches filter on.
type TemplatePoint struct {
	ID         string
	Text       []float32
	Image      []float32
	TextModel  string
	ImageModel string
	Company    string
	Categories []string
	Year       int // 0 = unknown
}

// TemplatePayload returns the point of a template without vectors, for updating its filter fields.
func (t EmailTemplate) TemplatePayload() TemplatePoint {
	p := TemplatePoint{
		ID:         t.ID.String(),
		TextModel:  t.TextModel,
		ImageModel: t.ImageModel,
		Company:    t.Company,
		Categories: t.Categories,
	}
	if t.PublishedAt != nil {
		p.Year = t.PublishedAt.Year()
	}
	return p
}

// TemplateFilter narrows a template search: all categories, the sender and a range of years (0 = open).
type TemplateFilter struct {
	Categories []string
	Company    string
	YearFrom   int
	YearTo     int
}

// FacetValue is a value of a filter field and how many templates have it.
type FacetValue struct {
	Value string
	Count int
}

// TemplateFacets are the values the template filters offer, most frequent first (years newest first).
type TemplateFacets struct {
	Categories []FacetValue
	Companies  []FacetValue
	Years      []FacetValue
}
