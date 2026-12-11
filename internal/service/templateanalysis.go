package service

import (
	"cmp"
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"go.uber.org/zap"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

type (
	// AnalysisVectors loads the vectors of all templates.
	AnalysisVectors interface {
		AllTemplatePoints(ctx context.Context, textModel string) ([]domain.TemplatePoint, error)
	}
	// AnalysisStore reads what the analysis needs and keeps its results.
	AnalysisStore interface {
		ForAnalysis(ctx context.Context) ([]domain.EmailTemplate, error)
		SaveAnalysis(ctx context.Context, groups []domain.TemplateGroup, rows []domain.TemplateAnalysis) error
	}
)

// TemplateAnalyser finds near-duplicate templates and groups of similar ones. Similar means the mean of the text and
// the screenshot cosine (the text cosine alone for a template without a screenshot), as in Templates.Similar.
type TemplateAnalyser struct {
	Vectors   AnalysisVectors
	Store     AnalysisStore
	Log       *zap.SugaredLogger
	TextModel string
}

// AnalysisSummary reports what an analysis found.
type AnalysisSummary struct {
	Templates       int
	Groups          int
	DuplicateGroups int
	Duplicates      int // templates in a duplicate group
}

// Analyse replaces the groups (k-means with `groups` clusters) and the near-duplicates (similarity >= duplicateMin).
func (a *TemplateAnalyser) Analyse(ctx context.Context, groups int, duplicateMin float32) (AnalysisSummary, error) {
	if groups < 1 || duplicateMin <= 0 || duplicateMin > 1 {
		return AnalysisSummary{}, errors.New("groups must be >= 1 and the duplicate threshold in (0, 1]")
	}
	rows, err := a.Store.ForAnalysis(ctx)
	if err != nil {
		return AnalysisSummary{}, err
	}
	meta := make(map[string]domain.EmailTemplate, len(rows))
	for _, r := range rows {
		meta[r.ID.String()] = r
	}
	pts, err := a.Vectors.AllTemplatePoints(ctx, a.TextModel)
	if err != nil {
		return AnalysisSummary{}, err
	}
	pts = slices.DeleteFunc(pts, func(p domain.TemplatePoint) bool { _, ok := meta[p.ID]; return !ok })
	if len(pts) == 0 {
		return AnalysisSummary{}, errors.New("no indexed templates: run `templates index` first")
	}
	a.Log.Infow("analysing templates", "templates", len(pts))
	vs := newAnalysisVectors(pts)

	out := make([]domain.TemplateAnalysis, len(pts))
	for i, p := range pts {
		out[i].ID = meta[p.ID].ID
	}
	sum := AnalysisSummary{Templates: len(pts)}
	sum.DuplicateGroups, sum.Duplicates = vs.duplicates(out, pts, meta, duplicateMin)
	a.Log.Infow("near-duplicates found", "groups", sum.DuplicateGroups, "templates", sum.Duplicates)
	found := vs.cluster(out, min(groups, len(pts)))
	labelled := labelGroups(found, out, pts, meta)
	sum.Groups = len(labelled)
	if err = a.Store.SaveAnalysis(ctx, labelled, out); err != nil {
		return AnalysisSummary{}, err
	}
	return sum, nil
}

// analysisVectors holds the normalised vectors of all templates.
type analysisVectors struct {
	text  [][]float32
	image [][]float32 // nil where there is no screenshot
}

func newAnalysisVectors(pts []domain.TemplatePoint) analysisVectors {
	v := analysisVectors{text: make([][]float32, len(pts)), image: make([][]float32, len(pts))}
	for i, p := range pts {
		v.text[i] = normalised(p.Text)
		if p.Image != nil {
			v.image[i] = normalised(p.Image)
		}
	}
	return v
}

// similarity is the mean of the text and the screenshot cosine. It skips the screenshot cosine (and returns -1) when
// the text cosine alone shows that the pair cannot reach the threshold.
func (v analysisVectors) similarity(i, j int, threshold float32) float32 {
	t := dot(v.text[i], v.text[j])
	if v.image[i] == nil || v.image[j] == nil {
		return t
	}
	if (t+1)/2 < threshold { // even an identical screenshot (cosine 1) could not lift the mean to the threshold
		return -1
	}
	return (t + dot(v.image[i], v.image[j])) / 2 //nolint:mnd // the mean of two
}

// duplicates links every pair at or above min, records the linked groups in out and returns how many groups and
// templates it found. The group key is the oldest member.
func (v analysisVectors) duplicates(
	out []domain.TemplateAnalysis,
	pts []domain.TemplatePoint,
	meta map[string]domain.EmailTemplate,
	threshold float32,
) (int, int) {
	type edge struct {
		i, j  int
		score float32
	}
	n := len(v.text)
	var mu sync.Mutex
	var edges []edge
	// ponytail: all pairs (n²/2 dot products, seconds for 20k templates); an ANN search if the library grows tenfold.
	parallelRows(n, func(i int) {
		var mine []edge
		for j := i + 1; j < n; j++ {
			if s := v.similarity(i, j, threshold); s >= threshold {
				mine = append(mine, edge{i, j, s})
			}
		}
		if len(mine) > 0 {
			mu.Lock()
			edges = append(edges, mine...)
			mu.Unlock()
		}
	})

	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	var root func(int) int
	root = func(i int) int {
		if parent[i] != i {
			parent[i] = root(parent[i])
		}
		return parent[i]
	}
	best := make([]float32, n)
	for _, e := range edges {
		parent[root(e.i)] = root(e.j)
		best[e.i], best[e.j] = max(best[e.i], e.score), max(best[e.j], e.score)
	}
	members := map[int][]int{}
	for i := range n {
		if best[i] > 0 {
			members[root(i)] = append(members[root(i)], i)
		}
	}
	templates := 0
	for _, m := range members {
		oldest := slices.MinFunc(m, func(a, b int) int { return olderFirst(meta[pts[a].ID], meta[pts[b].ID]) })
		for _, i := range m {
			out[i].DuplicateGroup, out[i].DuplicateScore = out[oldest].ID, best[i]
		}
		templates += len(m)
	}
	return len(members), templates
}

func olderFirst(a, b domain.EmailTemplate) int {
	switch {
	case a.PublishedAt == nil && b.PublishedAt == nil:
		return strings.Compare(a.ID.String(), b.ID.String())
	case a.PublishedAt == nil:
		return 1
	case b.PublishedAt == nil:
		return -1
	}
	if c := a.PublishedAt.Compare(*b.PublishedAt); c != 0 {
		return c
	}
	return strings.Compare(a.ID.String(), b.ID.String())
}

const kmeansRounds = 50

// cluster groups the templates by spherical k-means (k-means++ start, fixed seed, so a rerun gives the same groups),
// writes each template's group index and closeness to the centre into out and returns the members of each group.
func (v analysisVectors) cluster(out []domain.TemplateAnalysis, k int) [][]int {
	xs := v.joined()
	centres := kmeansPlusPlus(xs, k)
	assign := make([]int, len(xs))
	for round := range kmeansRounds {
		var changed atomic.Bool
		parallelRows(len(xs), func(i int) {
			c, _ := nearest(xs[i], centres)
			if round == 0 || c != assign[i] {
				assign[i] = c
				changed.Store(true)
			}
		})
		if !changed.Load() {
			break
		}
		centres = means(xs, assign, centres)
	}
	groups := make([][]int, k)
	for i, c := range assign {
		groups[c] = append(groups[c], i)
		out[i].GroupScore = dot(xs[i], centres[c])
	}
	return groups
}

// joined is one vector per template: text and screenshot side by side, so their dot product is the mean of the two
// cosines; a template without a screenshot has zeros there (and is then grouped by its text).
func (v analysisVectors) joined() [][]float32 {
	imageDim := 0
	for _, im := range v.image {
		if im != nil {
			imageDim = len(im)
			break
		}
	}
	xs := make([][]float32, len(v.text))
	for i, t := range v.text {
		x := make([]float32, len(t)+imageDim)
		copy(x, t)
		if v.image[i] != nil {
			copy(x[len(t):], v.image[i])
		}
		xs[i] = normalised(x)
	}
	return xs
}

func kmeansPlusPlus(xs [][]float32, k int) [][]float32 {
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec,mnd // reproducible groups, not security
	centres := [][]float32{slices.Clone(xs[rng.IntN(len(xs))])}
	dist := make([]float64, len(xs))
	for len(centres) < k {
		var total float64
		for i, x := range xs {
			_, sim := nearest(x, centres)
			dist[i] = float64(max(0, 1-sim)) * float64(max(0, 1-sim))
			total += dist[i]
		}
		if total == 0 {
			break // fewer distinct templates than groups
		}
		r := rng.Float64() * total
		pick := len(xs) - 1
		for i, d := range dist {
			if r -= d; r <= 0 {
				pick = i
				break
			}
		}
		centres = append(centres, slices.Clone(xs[pick]))
	}
	return centres
}

func nearest(x []float32, centres [][]float32) (int, float32) {
	best, bestSim := 0, float32(math.Inf(-1))
	for c, centre := range centres {
		if s := dot(x, centre); s > bestSim {
			best, bestSim = c, s
		}
	}
	return best, bestSim
}

// means returns the normalised mean of each group; a group that lost all members keeps its old centre.
func means(xs [][]float32, assign []int, old [][]float32) [][]float32 {
	sums := make([][]float32, len(old))
	for i, c := range assign {
		if sums[c] == nil {
			sums[c] = make([]float32, len(xs[i]))
		}
		for d, x := range xs[i] {
			sums[c][d] += x
		}
	}
	for c := range sums {
		if sums[c] == nil {
			sums[c] = old[c]
			continue
		}
		sums[c] = normalised(sums[c])
	}
	return sums
}

const (
	labelCategories = 3
	labelMinShare   = 0.2 // a label category is in at least this share of the group
)

// labelGroups drops empty groups, numbers the rest by size (1 = largest), writes the numbers into out and names
// each group by its most telling categories: frequent in the group and rarer outside it.
func labelGroups(
	groups [][]int,
	out []domain.TemplateAnalysis,
	pts []domain.TemplatePoint,
	meta map[string]domain.EmailTemplate,
) []domain.TemplateGroup {
	groups = slices.DeleteFunc(groups, func(g []int) bool { return len(g) == 0 })
	slices.SortStableFunc(groups, func(a, b []int) int { return cmp.Compare(len(b), len(a)) })
	overall := map[string]int{}
	for _, p := range pts {
		for _, c := range meta[p.ID].Categories {
			overall[c]++
		}
	}
	labelled := make([]domain.TemplateGroup, len(groups))
	for gi, g := range groups {
		id := gi + 1
		inGroup := map[string]int{}
		for _, i := range g {
			out[i].GroupID = id
			for _, c := range meta[pts[i].ID].Categories {
				inGroup[c]++
			}
		}
		labelled[gi] = domain.TemplateGroup{ID: id, Label: groupLabel(inGroup, overall, len(g), len(pts)), Size: len(g)}
	}
	return labelled
}

func groupLabel(inGroup, overall map[string]int, size, total int) string {
	type scored struct {
		name  string
		score float64
	}
	var cands []scored
	for name, n := range inGroup {
		share := float64(n) / float64(size)
		if share < labelMinShare {
			continue
		}
		lift := share / (float64(overall[name]) / float64(total))
		if lift <= 1 {
			continue // not more frequent here than anywhere else
		}
		cands = append(cands, scored{name, share * math.Log(lift)})
	}
	slices.SortFunc(cands, func(a, b scored) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		return strings.Compare(a.name, b.name)
	})
	names := make([]string, 0, labelCategories)
	for _, c := range cands[:min(labelCategories, len(cands))] {
		names = append(names, c.name)
	}
	if len(names) == 0 {
		return "Gemischt"
	}
	return strings.Join(names, " · ")
}

// parallelRows calls fn for 0..n-1 on all CPUs.
func parallelRows(n int, fn func(i int)) {
	var next atomic.Int64
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < n; i = int(next.Add(1) - 1) {
				fn(i)
			}
		})
	}
	wg.Wait()
}

func dot(a, b []float32) float32 {
	var s float32
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

func normalised(v []float32) []float32 {
	var n float64
	for _, x := range v {
		n += float64(x) * float64(x)
	}
	out := make([]float32, len(v))
	if n == 0 {
		return out
	}
	inv := float32(1 / math.Sqrt(n))
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}
