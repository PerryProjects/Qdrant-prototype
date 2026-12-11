// Package crawl reads the e-mail templates of a crawl database (reallygoodemails.com: tables emails, categories,
// category_email, tags, email_tags) for `imgsearch templates import`.
//
// Only what search and the chat need leaves the crawl. Not read: submitter names and IDs (os_user_*), admin notes,
// Gmail message IDs and the raw HTML, which holds recipient addresses and personal unsubscribe links. In the text
// fields that are read, e-mail addresses become [email], the name in a greeting ("Hi Anna,") and the names passed to
// Open become [name].
package crawl

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

// Source is an open crawl database.
type Source struct {
	db    *gorm.DB
	names *regexp.Regexp // nil = no names to mask
}

// Open connects to the crawl database (read only is enough). names are masked case-insensitively, e.g. the recipients
// of the crawled e-mails: a single word only as a whole word, a full name ("Jane Roe") also inside other text, because
// the plain text of receipts often runs words together ("Billing AddressJane Roe").
func Open(dsn string, names []string) (*Source, error) {
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		return nil, fmt.Errorf("crawl: %w", err)
	}
	return &Source{db: db, names: namePattern(names)}, nil
}

func namePattern(names []string) *regexp.Regexp {
	var quoted []string
	for _, n := range names {
		n = strings.TrimSpace(n)
		switch {
		case n == "":
		case strings.Contains(n, " "):
			quoted = append(quoted, regexp.QuoteMeta(n))
		default:
			quoted = append(quoted, `\b`+regexp.QuoteMeta(n)+`\b`)
		}
	}
	if len(quoted) == 0 {
		return nil
	}
	// Longest first, so that a full name wins over its first name.
	slices.SortFunc(quoted, func(a, b string) int { return len(b) - len(a) })
	return regexp.MustCompile(`(?i)(?:` + strings.Join(quoted, "|") + `)`)
}

// Close closes the connection.
func (s *Source) Close() error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

var (
	emailAddress = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	// A greeting with a first name; the greeting word is kept.
	greeting = regexp.MustCompile(`\b(Hi|Hey|Hello|Dear|Hallo|Liebe|Lieber|Moin|Servus) [A-Z][a-z]+\b`)
)

// mask removes e-mail addresses, greeted names, the configured names and NUL bytes (which Postgres text columns
// reject).
func (s *Source) mask(v string) string {
	v = emailAddress.ReplaceAllString(v, "[email]")
	v = greeting.ReplaceAllString(v, "$1 [name]")
	if s.names != nil {
		v = s.names.ReplaceAllString(v, "[name]")
	}
	return strings.ReplaceAll(v, "\x00", "")
}

type row struct {
	ID         uuid.UUID
	Slug       string
	Title      string
	Preheader  string
	Company    string
	Body       string
	FirstCTA   string
	Summary    string
	Primary    string
	Audience   string
	Published  *time.Time
	Screenshot string
	Categories string // JSON arrays
	Tags       string
	Tonality   string
}

// The text columns are coalesced, so a missing value reads as "".
const selectBatch = `
SELECT e.id, coalesce(e.slug, '') AS slug, coalesce(e.title, '') AS title,
       coalesce(e.analysis_preheader, '') AS preheader, coalesce(e.company->>'name', '') AS company,
       coalesce(e.analysis_cleaned_html, '') AS body, coalesce(e.analysis_first_cta_text, '') AS first_cta,
       coalesce(e.ai_analysis_summary, '') AS summary, coalesce(e.ai_analysis_primary_category, '') AS "primary",
       coalesce(e.ai_analysis_target_audience, '') AS audience, e.published_at AS published,
       coalesce(e.desktop_screenshot->>'url', '') AS screenshot,
       coalesce((SELECT json_agg(c.title ORDER BY c.title) FROM category_email ce
                 JOIN categories c ON c.id = ce.category_id WHERE ce.email_id = e.id), '[]') AS categories,
       coalesce((SELECT json_agg(DISTINCT t) FROM (
                   SELECT tg.name AS t FROM email_tags et JOIN tags tg ON tg.id = et.tag_id WHERE et.email_id = e.id
                   UNION SELECT unnest(e.ai_analysis_tags)) x WHERE t <> ''), '[]') AS tags,
       coalesce(to_json(e.ai_analysis_tonality), '[]') AS tonality
FROM emails e
WHERE e.deleted_at IS NULL AND e.id > ?
ORDER BY e.id
LIMIT ?`

// Each calls fn with the templates in batches of size, in ID order. Deleted e-mails are skipped.
func (s *Source) Each(ctx context.Context, size int, fn func([]domain.EmailTemplate) error) error {
	var after uuid.UUID
	for {
		var rows []row
		if err := s.db.WithContext(ctx).Raw(selectBatch, after, size).Scan(&rows).Error; err != nil {
			return fmt.Errorf("crawl: reading e-mails: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}
		batch := make([]domain.EmailTemplate, 0, len(rows))
		for _, r := range rows {
			t, err := s.template(r)
			if err != nil {
				return err
			}
			batch = append(batch, t)
		}
		if err := fn(batch); err != nil {
			return err
		}
		after = rows[len(rows)-1].ID
	}
}

func (s *Source) template(r row) (domain.EmailTemplate, error) {
	mask := s.mask
	var lists [3][]string
	for i, raw := range []string{r.Categories, r.Tags, r.Tonality} {
		if err := json.Unmarshal([]byte(raw), &lists[i]); err != nil {
			return domain.EmailTemplate{}, fmt.Errorf("crawl: e-mail %s: %w", r.ID, err)
		}
		for j, v := range lists[i] {
			lists[i][j] = mask(v)
		}
	}
	return domain.EmailTemplate{
		ID: r.ID, Slug: r.Slug, Subject: mask(r.Title), Preheader: mask(r.Preheader), Company: mask(r.Company),
		Body: mask(r.Body), FirstCTA: mask(r.FirstCTA), Summary: mask(r.Summary), PrimaryCategory: r.Primary,
		Categories: lists[0], Tags: lists[1], Tonality: lists[2], TargetAudience: mask(r.Audience),
		PublishedAt: r.Published, SourceScreenshot: r.Screenshot,
	}, nil
}
