package service_test

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
	"github.com/perryprojects/qdrant-prototype/internal/service"
)

func TestSimilarTemplatesRankByTheMeanOfTextAndScreenshot(t *testing.T) {
	t.Parallel()
	f := newTpl()
	src, a, b, noShot := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{src, a, b, noShot} {
		f.rows[id] = domain.EmailTemplate{ID: id}
	}
	f.stored = map[string]domain.TemplatePoint{
		src.String(): {ID: src.String(), Text: []float32{1}, Image: []float32{1}},
	}
	f.near = []domain.TemplateMatch{
		{ID: a.String(), Text: 0.9, Image: 0.5, HasImage: true}, // mean 0.7
		{ID: b.String(), Text: 0.7, Image: 0.9, HasImage: true}, // mean 0.8
		{ID: noShot.String(), Text: 0.75},                       // text only
	}
	res, err := templateService(f).Similar(context.Background(), src, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 2 || res.Hits[0].Template.ID != b || res.Hits[1].Template.ID != noShot ||
		res.Hits[0].Similarity == nil || res.Hits[0].Similarity.Image != 0.9 || !res.Visual {
		t.Fatalf("%+v", res)
	}
	if f.nearSrc.TextModel != "bge" || f.nearSrc.ImageModel != "m1" {
		t.Fatalf("the neighbours must be restricted to the current models: %+v", f.nearSrc)
	}
	if _, err = templateService(
		f,
	).Similar(context.Background(), uuid.New(), 2); domain.KindOf(
		err,
	) != domain.KindNotFound {
		t.Fatalf("unknown template: %v", err)
	}
}

func TestCompareTemplates(t *testing.T) {
	t.Parallel()
	f := newTpl()
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	f.stored = map[string]domain.TemplatePoint{
		a.String(): {Text: []float32{1, 0}, Image: []float32{1, 0}},
		b.String(): {Text: []float32{1, 1}, Image: []float32{0, 1}},
		c.String(): {Text: []float32{0, 2}},
	}
	m, err := templateService(f).Compare(context.Background(), a, b)
	if err != nil || math.Abs(float64(m.Text)-1/math.Sqrt2) > 1e-6 || !m.HasImage || m.Image != 0 {
		t.Fatalf("%+v %v", m, err)
	}
	if m, err = templateService(f).Compare(context.Background(), a, c); err != nil || m.HasImage || m.Score() != 0 {
		t.Fatalf("without a screenshot only the texts count: %+v %v", m, err)
	}
}

func TestAnalyseFindsNearDuplicatesAndGroups(t *testing.T) {
	t.Parallel()
	f := newTpl()
	f.stored = map[string]domain.TemplatePoint{}
	day := func(d int) *time.Time { v := time.Date(2024, 1, d, 0, 0, 0, 0, time.UTC); return &v }
	add := func(text, image []float32, cats []string, published *time.Time) uuid.UUID {
		id := uuid.New()
		f.rows[id] = domain.EmailTemplate{ID: id, Categories: cats, PublishedAt: published}
		f.stored[id.String()] = domain.TemplatePoint{ID: id.String(), Text: text, Image: image}
		return id
	}
	// Two clearly separate topics; in the first one an e-mail and its near copy, sent twice.
	var sale, news []uuid.UUID
	for i := range 5 {
		// points on an arc, 0.3 rad apart: cosine 0.96 between neighbours, so no near-duplicates
		c, sn := float32(math.Cos(float64(i)*0.3)), float32(math.Sin(float64(i)*0.3))
		sale = append(sale, add([]float32{c, sn, 0, 0}, []float32{c, 0, sn}, []string{"Sale", "E-commerce"}, day(10+i)))
		news = append(news, add([]float32{0, 0, c, sn}, []float32{0, c, sn}, []string{"Newsletter", "E-commerce"}, nil))
	}
	original := add([]float32{0.82, 0.56, 0.1, 0}, []float32{0.2, 0.3, 1}, []string{"Sale", "E-commerce"}, day(1))
	again := add([]float32{0.82, 0.56, 0.11, 0}, []float32{0.2, 0.3, 1}, []string{"Sale", "E-commerce"}, day(2))

	a := &service.TemplateAnalyser{Vectors: f, Store: f, Log: logging.Nop(), TextModel: "bge"}
	sum, err := a.Analyse(context.Background(), 2, 0.99)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Templates != 12 || sum.Groups != 2 || sum.DuplicateGroups != 1 || sum.Duplicates != 2 {
		t.Fatalf("%+v", sum)
	}
	got := map[uuid.UUID]domain.TemplateAnalysis{}
	for _, r := range f.saved {
		got[r.ID] = r
	}
	if got[again].DuplicateGroup != original || got[original].DuplicateGroup != original ||
		got[original].DuplicateScore < 0.99 || got[sale[0]].DuplicateGroup != uuid.Nil {
		t.Fatalf("duplicates: %+v %+v", got[original], got[again])
	}
	for _, ids := range [][]uuid.UUID{sale, news} {
		for _, id := range ids {
			if got[id].GroupID != got[ids[0]].GroupID || got[id].GroupScore <= 0 {
				t.Fatalf("a topic was split: %+v", got)
			}
		}
	}
	if got[sale[0]].GroupID == got[news[0]].GroupID || f.groups[0].ID != 1 || f.groups[0].Size < f.groups[1].Size {
		t.Fatalf("groups: %+v", f.groups)
	}
	labels := map[int]string{}
	for _, g := range f.groups {
		labels[g.ID] = g.Label
	}
	// E-commerce is everywhere, so it does not tell the groups apart.
	if labels[got[sale[0]].GroupID] != "Sale" || labels[got[news[0]].GroupID] != "Newsletter" {
		t.Fatalf("labels: %+v", f.groups)
	}
}

func TestAnalyseRejectsBadSettings(t *testing.T) {
	t.Parallel()
	a := &service.TemplateAnalyser{Vectors: newTpl(), Store: newTpl(), Log: logging.Nop()}
	for _, c := range []struct {
		groups int
		min    float32
	}{{0, 0.9}, {3, 0}, {3, 1.5}} {
		if _, err := a.Analyse(context.Background(), c.groups, c.min); err == nil {
			t.Fatalf("%+v must be rejected", c)
		}
	}
	if _, err := a.Analyse(context.Background(), 3, 0.9); err == nil {
		t.Fatal("no templates must be an error")
	}
}
