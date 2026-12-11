package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/datatypes"
	"gorm.io/gen/field"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres/model"
	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres/query"
)

// TemplateRepo stores the e-mail template library and its indexing state.
type TemplateRepo struct{ q *query.Query }

// Upsert inserts the templates or updates their content (idempotent on the ID).
func (r *TemplateRepo) Upsert(ctx context.Context, ts []domain.EmailTemplate) error {
	if len(ts) == 0 {
		return nil
	}
	ms := make([]*model.EmailTemplate, len(ts))
	for i, t := range ts {
		ms[i] = templateToModel(t)
	}
	err := r.q.EmailTemplate.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "id"}},
		// The content only: the screenshot copy and the indexing state stay.
		DoUpdates: clause.AssignmentColumns([]string{
			"slug", "subject", "preheader", "company", "body", "first_cta", "summary", "primary_category", "categories",
			"tags", "tonality", "target_audience", "published_at", "source_screenshot",
		}),
	}).Create(ms...)
	if err != nil {
		return wrap("upsert templates", err)
	}
	return nil
}

// ForIndexing returns up to limit templates with an ID above after, in ID order: those not indexed yet or without a
// copy of their screenshot (whose download failed), or all with all = true.
func (r *TemplateRepo) ForIndexing(
	ctx context.Context,
	after uuid.UUID,
	limit int,
	all bool,
) ([]domain.EmailTemplate, error) {
	t := r.q.EmailTemplate
	q := t.WithContext(ctx).Where(t.ID.Gt(after))
	if !all {
		q = q.Where(field.Or(
			t.Status.Neq(string(domain.StatusIndexed)),
			field.And(t.ScreenshotKey.Eq(""), t.SourceScreenshot.Neq("")),
		))
	}
	ms, err := q.Order(t.ID).Limit(limit).Find()
	if err != nil {
		return nil, wrap("templates for indexing", err)
	}
	out := make([]domain.EmailTemplate, len(ms))
	for i, m := range ms {
		out[i] = templateToDomain(m)
	}
	return out, nil
}

// SetScreenshotKey records where the copy of the template's screenshot is stored.
func (r *TemplateRepo) SetScreenshotKey(ctx context.Context, id uuid.UUID, key string) error {
	t := r.q.EmailTemplate
	_, err := t.WithContext(ctx).Where(t.ID.Eq(id)).Update(t.ScreenshotKey, key)
	if err != nil {
		return wrap("set screenshot key", err)
	}
	return nil
}

// MarkIndexed marks the templates as indexed with the two models.
func (r *TemplateRepo) MarkIndexed(ctx context.Context, ids []uuid.UUID, textModel, imageModel string) error {
	if len(ids) == 0 {
		return nil
	}
	t := r.q.EmailTemplate
	_, err := t.WithContext(ctx).Where(t.ID.In(valuers(ids)...)).UpdateSimple(
		t.Status.Value(string(domain.StatusIndexed)), t.TextModel.Value(textModel), t.ImageModel.Value(imageModel),
		t.Error.Value(""), t.IndexedAt.Value(time.Now()),
	)
	if err != nil {
		return wrap("mark templates indexed", err)
	}
	return nil
}

// MarkFailed records why a template could not be indexed.
func (r *TemplateRepo) MarkFailed(ctx context.Context, id uuid.UUID, msg string) error {
	t := r.q.EmailTemplate
	_, err := t.WithContext(ctx).Where(t.ID.Eq(id)).
		UpdateSimple(t.Status.Value(string(domain.StatusFailed)), t.Error.Value(failureText(msg)))
	if err != nil {
		return wrap("mark template failed", err)
	}
	return nil
}

// GetMany returns the templates with the given IDs, keyed by ID; unknown IDs are absent.
func (r *TemplateRepo) GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]domain.EmailTemplate, error) {
	out := make(map[uuid.UUID]domain.EmailTemplate, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	t := r.q.EmailTemplate
	ms, err := t.WithContext(ctx).Where(t.ID.In(valuers(ids)...)).Find()
	if err != nil {
		return nil, wrap("get templates", err)
	}
	for _, m := range ms {
		out[m.ID] = templateToDomain(m)
	}
	return out, nil
}

// Get returns one template.
func (r *TemplateRepo) Get(ctx context.Context, id uuid.UUID) (domain.EmailTemplate, error) {
	t := r.q.EmailTemplate
	m, err := t.WithContext(ctx).Where(t.ID.Eq(id)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.EmailTemplate{}, notFound("template")
	}
	if err != nil {
		return domain.EmailTemplate{}, wrap("get template", err)
	}
	return templateToDomain(m), nil
}

// ForAnalysis returns the ID, sender, categories, publication date and models of every indexed template.
func (r *TemplateRepo) ForAnalysis(ctx context.Context) ([]domain.EmailTemplate, error) {
	t := r.q.EmailTemplate
	ms, err := t.WithContext(ctx).Select(t.ID, t.Company, t.Categories, t.PublishedAt, t.TextModel, t.ImageModel).
		Where(t.Status.Eq(string(domain.StatusIndexed))).Find()
	if err != nil {
		return nil, wrap("templates for analysis", err)
	}
	return templatesToDomain(ms), nil
}

// SaveAnalysis replaces the groups and the analysis results of all templates in one transaction.
func (r *TemplateRepo) SaveAnalysis(
	ctx context.Context,
	groups []domain.TemplateGroup,
	rows []domain.TemplateAnalysis,
) error {
	type row struct {
		ID             uuid.UUID  `json:"id"`
		GroupID        *int       `json:"group_id"`
		GroupScore     float32    `json:"group_score"`
		DuplicateGroup *uuid.UUID `json:"duplicate_group"`
		DuplicateScore *float32   `json:"duplicate_score"`
	}
	data := make([]row, len(rows))
	for i, a := range rows {
		data[i] = row{ID: a.ID, GroupScore: a.GroupScore}
		if a.GroupID > 0 {
			data[i].GroupID = &a.GroupID
		}
		if a.DuplicateGroup != uuid.Nil {
			data[i].DuplicateGroup, data[i].DuplicateScore = &a.DuplicateGroup, &a.DuplicateScore
		}
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	ms := make([]*model.TemplateGroup, len(groups))
	for i, g := range groups {
		ms[i] = &model.TemplateGroup{ID: int32(g.ID), Label: g.Label, Size: int32(g.Size)} //nolint:gosec // small
	}
	err = r.q.Transaction(func(tx *query.Query) error {
		db := tx.EmailTemplate.WithContext(ctx).UnderlyingDB()
		if qerr := db.Exec("UPDATE email_templates SET group_id = NULL, group_score = NULL, duplicate_group = NULL, " +
			"duplicate_score = NULL WHERE group_id IS NOT NULL OR duplicate_group IS NOT NULL").Error; qerr != nil {
			return qerr
		}
		if qerr := db.Exec("DELETE FROM template_groups").Error; qerr != nil {
			return qerr
		}
		if len(ms) > 0 {
			if qerr := tx.TemplateGroup.WithContext(ctx).Create(ms...); qerr != nil {
				return qerr
			}
		}
		// One statement for all rows instead of one UPDATE per template.
		return db.Exec(`UPDATE email_templates t
SET group_id = x.group_id, group_score = x.group_score, duplicate_group = x.duplicate_group,
    duplicate_score = x.duplicate_score
FROM jsonb_to_recordset(?::jsonb)
    AS x(id uuid, group_id integer, group_score real, duplicate_group uuid, duplicate_score real)
WHERE t.id = x.id`, string(payload)).Error
	})
	if err != nil {
		return wrap("save template analysis", err)
	}
	return nil
}

// Groups returns the template groups, largest first.
func (r *TemplateRepo) Groups(ctx context.Context) ([]domain.TemplateGroup, error) {
	g := r.q.TemplateGroup
	ms, err := g.WithContext(ctx).Order(g.ID).Find()
	if err != nil {
		return nil, wrap("template groups", err)
	}
	out := make([]domain.TemplateGroup, len(ms))
	for i, m := range ms {
		out[i] = domain.TemplateGroup{ID: int(m.ID), Label: m.Label, Size: int(m.Size)}
	}
	return out, nil
}

// GroupMembers returns a page of a group's templates, the most typical first, and the group's size.
func (r *TemplateRepo) GroupMembers(
	ctx context.Context,
	group, limit, offset int,
) ([]domain.EmailTemplate, int64, error) {
	t := r.q.EmailTemplate
	ms, total, err := t.WithContext(ctx).Where(t.GroupID.Eq(int32(group))). //nolint:gosec // a group ID
										Order(t.GroupScore.Desc(), t.ID).FindByPage(offset, limit)
	if err != nil {
		return nil, 0, wrap("group members", err)
	}
	return templatesToDomain(ms), total, nil
}

// Duplicates returns a page of the near-duplicate groups (largest first, each oldest first) and how many there are.
func (r *TemplateRepo) Duplicates(ctx context.Context, limit, offset int) ([][]domain.EmailTemplate, int64, error) {
	db := r.q.EmailTemplate.WithContext(ctx).UnderlyingDB()
	var total int64
	err := db.Raw("SELECT count(DISTINCT duplicate_group) FROM email_templates WHERE duplicate_group IS NOT NULL").
		Scan(&total).Error
	if err != nil {
		return nil, 0, wrap("count duplicates", err)
	}
	var keys []uuid.UUID
	err = db.Raw(`SELECT duplicate_group FROM email_templates WHERE duplicate_group IS NOT NULL
GROUP BY duplicate_group ORDER BY count(*) DESC, max(duplicate_score) DESC, duplicate_group LIMIT ? OFFSET ?`,
		limit, offset).Scan(&keys).Error
	if err != nil {
		return nil, 0, wrap("duplicate groups", err)
	}
	if len(keys) == 0 {
		return nil, total, nil
	}
	t := r.q.EmailTemplate
	ms, err := t.WithContext(ctx).Where(t.DuplicateGroup.In(valuers(keys)...)).
		Order(t.PublishedAt, t.ID).Find()
	if err != nil {
		return nil, 0, wrap("duplicates", err)
	}
	at := make(map[uuid.UUID]int, len(keys))
	for i, k := range keys {
		at[k] = i
	}
	out := make([][]domain.EmailTemplate, len(keys))
	for _, m := range ms {
		i := at[*m.DuplicateGroup]
		out[i] = append(out[i], templateToDomain(m))
	}
	return out, total, nil
}

func templatesToDomain(ms []*model.EmailTemplate) []domain.EmailTemplate {
	out := make([]domain.EmailTemplate, len(ms))
	for i, m := range ms {
		out[i] = templateToDomain(m)
	}
	return out
}

func templateToModel(t domain.EmailTemplate) *model.EmailTemplate {
	status := string(t.Status)
	if status == "" {
		status = string(domain.StatusPending)
	}
	return &model.EmailTemplate{
		ID:              t.ID,
		Slug:            t.Slug,
		Subject:         t.Subject,
		Preheader:       t.Preheader,
		Company:         t.Company,
		Body:            t.Body,
		FirstCta:        t.FirstCTA,
		Summary:         t.Summary,
		PrimaryCategory: t.PrimaryCategory,
		Categories: datatypes.JSONSlice[string](
			nonNil(t.Categories),
		),
		Tags:             datatypes.JSONSlice[string](nonNil(t.Tags)),
		Tonality:         datatypes.JSONSlice[string](nonNil(t.Tonality)),
		TargetAudience:   t.TargetAudience,
		PublishedAt:      t.PublishedAt,
		SourceScreenshot: t.SourceScreenshot,
		ScreenshotKey:    t.ScreenshotKey,
		Status:           status,
		TextModel:        t.TextModel,
		ImageModel:       t.ImageModel,
		Error:            t.Error,
	}
}

func templateToDomain(m *model.EmailTemplate) domain.EmailTemplate {
	return domain.EmailTemplate{
		ID:               m.ID,
		Slug:             m.Slug,
		Subject:          m.Subject,
		Preheader:        m.Preheader,
		Company:          m.Company,
		Body:             m.Body,
		FirstCTA:         m.FirstCta,
		Summary:          m.Summary,
		PrimaryCategory:  m.PrimaryCategory,
		Categories:       m.Categories,
		Tags:             m.Tags,
		Tonality:         m.Tonality,
		TargetAudience:   m.TargetAudience,
		PublishedAt:      m.PublishedAt,
		SourceScreenshot: m.SourceScreenshot,
		ScreenshotKey:    m.ScreenshotKey,
		Status:           domain.ImageStatus(m.Status),
		TextModel:        m.TextModel,
		ImageModel:       m.ImageModel,
		Error:            m.Error,
		GroupID:          int(deref(m.GroupID)),
		GroupScore: deref(
			m.GroupScore,
		),
		DuplicateGroup: deref(m.DuplicateGroup),
		DuplicateScore: deref(m.DuplicateScore),
	}
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// nonNil keeps NOT NULL jsonb columns at [] instead of null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
