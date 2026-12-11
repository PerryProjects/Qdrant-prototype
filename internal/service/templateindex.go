package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // a few of the crawl's screenshots are GIF
	"image/jpeg"
	_ "image/png" // most are PNG
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

type (
	// TemplateStore is what the indexer needs from the template table.
	TemplateStore interface {
		ForIndexing(ctx context.Context, after uuid.UUID, limit int, all bool) ([]domain.EmailTemplate, error)
		SetScreenshotKey(ctx context.Context, id uuid.UUID, key string) error
		MarkIndexed(ctx context.Context, ids []uuid.UUID, textModel, imageModel string) error
		MarkFailed(ctx context.Context, id uuid.UUID, msg string) error
		ForAnalysis(ctx context.Context) ([]domain.EmailTemplate, error)
	}
	// ObjectStore keeps the screenshot copies.
	ObjectStore interface {
		Get(ctx context.Context, key string, maxBytes int64) ([]byte, error)
		Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
	}
	// ImageEmbedder embeds the screenshots with the image model.
	ImageEmbedder interface {
		EmbedImages(ctx context.Context, images [][]byte) (domain.EmbeddingBatch, error)
	}
	// TemplateWriter stores template vectors.
	TemplateWriter interface {
		UpsertTemplates(ctx context.Context, points []domain.TemplatePoint) error
		SetTemplatePayloads(ctx context.Context, points []domain.TemplatePoint) error
	}
)

// TemplateIndexerDeps are the dependencies of TemplateIndexer.
type TemplateIndexerDeps struct {
	Store      TemplateStore
	Blobs      ObjectStore
	Docs       DocumentEmbedder
	Images     ImageEmbedder
	Vectors    TemplateWriter
	HTTP       *http.Client // downloads the screenshots from the crawl's URLs
	Log        *zap.SugaredLogger
	TextModel  string
	ImageModel string
}

// TemplateIndexer computes the vectors of the e-mail templates.
type TemplateIndexer struct{ TemplateIndexerDeps }

// NewTemplateIndexer creates the indexer.
func NewTemplateIndexer(deps TemplateIndexerDeps) *TemplateIndexer {
	return &TemplateIndexer{TemplateIndexerDeps: deps}
}

const (
	templateBatch      = 64
	screenshotParallel = 16
	maxScreenshotBytes = 50 << 20
	screenshotPrefix   = "templates/"
	jpegQuality        = 90
)

// Index computes the vectors of the templates that are not indexed yet (all of them with all) and returns how many
// were indexed and how many failed. A template whose screenshot cannot be read is indexed by its text only; the next
// run tries the screenshot again. At the end it writes the filter fields of all indexed templates to Qdrant. It stops at the first error of a backend; running it again continues where it
// stopped.
func (ix *TemplateIndexer) Index(ctx context.Context, all bool) (int, int, error) {
	var indexed, failed int
	after := uuid.Nil
	for {
		batch, err := ix.Store.ForIndexing(ctx, after, templateBatch, all)
		if err != nil {
			return indexed, failed, err
		}
		if len(batch) == 0 {
			return indexed, failed, ix.syncPayloads(ctx)
		}
		after = batch[len(batch)-1].ID
		ok, bad, err := ix.indexBatch(ctx, batch)
		indexed, failed = indexed+ok, failed+bad
		if err != nil {
			return indexed, failed, err
		}
		ix.Log.Infow("templates indexed", "indexed", indexed, "failed", failed)
	}
}

func (ix *TemplateIndexer) indexBatch(ctx context.Context, batch []domain.EmailTemplate) (int, int, error) {
	shots := ix.screenshots(ctx, batch)
	texts := make([]string, len(batch))
	for i, t := range batch {
		texts[i] = TemplateText(t)
	}
	docs, err := ix.Docs.EmbedDocuments(ctx, texts)
	if err != nil {
		return 0, 0, fmt.Errorf("embedding the texts: %w", err)
	}
	if docs.Model != ix.TextModel {
		return 0, 0, fmt.Errorf("the sidecar's text model is now %q, not %q", docs.Model, ix.TextModel)
	}
	imageVecs, err := ix.embedScreenshots(ctx, shots)
	if err != nil {
		return 0, 0, err
	}

	var points []domain.TemplatePoint
	var ids []uuid.UUID
	failed := 0
	for i, t := range batch {
		if e := docs.Items[i].Err; e != nil {
			failed++
			if err = ix.Store.MarkFailed(ctx, t.ID, e.Error()); err != nil {
				return 0, failed, err
			}
			continue
		}
		t.TextModel, t.ImageModel = ix.TextModel, ix.ImageModel
		p := t.TemplatePayload()
		p.Text, p.Image = docs.Items[i].Vector, imageVecs[i]
		points = append(points, p)
		ids = append(ids, t.ID)
	}
	if err = ix.Vectors.UpsertTemplates(ctx, points); err != nil {
		return 0, failed, fmt.Errorf("storing the vectors: %w", err)
	}
	return len(ids), failed, ix.Store.MarkIndexed(ctx, ids, ix.TextModel, ix.ImageModel)
}

// syncPayloads writes the filter fields of all indexed templates to their points, so that a re-import (or points
// indexed before the filters existed) needs no new vectors.
func (ix *TemplateIndexer) syncPayloads(ctx context.Context) error {
	rows, err := ix.Store.ForAnalysis(ctx)
	if err != nil {
		return err
	}
	points := make([]domain.TemplatePoint, len(rows))
	for i, r := range rows {
		points[i] = r.TemplatePayload()
	}
	if err = ix.Vectors.SetTemplatePayloads(ctx, points); err != nil {
		return err
	}
	ix.Log.Infow("template filter fields updated", "templates", len(points))
	return nil
}

// embedScreenshots returns one vector per screenshot, nil where there is none or it could not be embedded.
func (ix *TemplateIndexer) embedScreenshots(ctx context.Context, shots [][]byte) ([][]float32, error) {
	out := make([][]float32, len(shots))
	var images [][]byte
	var at []int
	for i, s := range shots {
		if s != nil {
			images, at = append(images, s), append(at, i)
		}
	}
	if len(images) == 0 {
		return out, nil
	}
	emb, err := ix.Images.EmbedImages(ctx, images)
	if err != nil {
		return nil, fmt.Errorf("embedding the screenshots: %w", err)
	}
	if emb.Model != ix.ImageModel {
		return nil, fmt.Errorf("the sidecar's image model is now %q, not %q", emb.Model, ix.ImageModel)
	}
	for k, it := range emb.Items {
		if it.Err == nil {
			out[at[k]] = it.Vector
		}
	}
	return out, nil
}

// screenshots returns the top of each template's screenshot (nil where there is none), copying screenshots that are
// not in the object store yet.
func (ix *TemplateIndexer) screenshots(ctx context.Context, batch []domain.EmailTemplate) [][]byte {
	out := make([][]byte, len(batch))
	sem := make(chan struct{}, screenshotParallel)
	var wg sync.WaitGroup
	for i, t := range batch {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			shot, err := ix.screenshot(ctx, t)
			if err != nil {
				ix.Log.Warnw("screenshot unavailable, indexing the text only", "template", t.ID, "err", err)
				return
			}
			out[i] = shot
		})
	}
	wg.Wait()
	return out
}

func (ix *TemplateIndexer) screenshot(ctx context.Context, t domain.EmailTemplate) ([]byte, error) {
	var data []byte
	var err error
	switch {
	case t.ScreenshotKey != "":
		data, err = ix.Blobs.Get(ctx, t.ScreenshotKey, maxScreenshotBytes)
	case t.SourceScreenshot != "":
		data, err = ix.copyScreenshot(ctx, t)
	default:
		return nil, errors.New("the template has no screenshot")
	}
	if err != nil {
		return nil, err
	}
	return TopOfScreenshot(data)
}

// copyScreenshot downloads the screenshot from the crawl's URL and keeps it in the object store.
func (ix *TemplateIndexer) copyScreenshot(ctx context.Context, t domain.EmailTemplate) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.SourceScreenshot, http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := ix.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("downloading the screenshot: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxScreenshotBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxScreenshotBytes {
		return nil, errors.New("the screenshot is larger than 50 MB")
	}
	ctype := http.DetectContentType(data)
	ext, ok := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif"}[ctype]
	if !ok {
		return nil, fmt.Errorf("the screenshot is %s, not PNG, JPEG or GIF", ctype)
	}
	key := screenshotPrefix + t.ID.String() + ext
	if err = ix.Blobs.Put(ctx, key, bytes.NewReader(data), int64(len(data)), ctype); err != nil {
		return nil, err
	}
	return data, ix.Store.SetScreenshotKey(ctx, t.ID, key)
}

// TopOfScreenshot cuts the top square out of a screenshot (header and hero of the e-mail) and encodes it as JPEG.
// The screenshots are about four times as tall as wide; squeezed whole into the square input of the image model, the
// content would be unrecognisable.
func TopOfScreenshot(data []byte) ([]byte, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decoding the screenshot: %w", err)
	}
	b := img.Bounds()
	side := min(b.Dx(), b.Dy())
	crop := image.Rect(b.Min.X, b.Min.Y, b.Min.X+side, b.Min.Y+side)
	sub, ok := img.(interface {
		SubImage(r image.Rectangle) image.Image
	})
	if !ok {
		return nil, errors.New("the screenshot cannot be cropped")
	}
	var buf bytes.Buffer
	if err = jpeg.Encode(&buf, sub.SubImage(crop), &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// TemplateText is what the text vector of a template is computed from. The model reads the first 512 tokens, so the
// short, telling fields come before the body.
func TemplateText(t domain.EmailTemplate) string {
	var b strings.Builder
	line := func(label, v string) {
		if v = strings.TrimSpace(v); v != "" {
			if label != "" {
				b.WriteString(label + ": ")
			}
			b.WriteString(v + "\n")
		}
	}
	line("Subject", t.Subject)
	line("Preheader", t.Preheader)
	line("From", t.Company)
	line("Categories", strings.Join(t.Categories, ", "))
	line("Tags", strings.Join(t.Tags, ", "))
	line("Summary", t.Summary)
	line("", t.Body)
	return b.String()
}

// screenshotTimeout bounds one screenshot download.
const screenshotTimeout = time.Minute

// NewScreenshotClient is the HTTP client for the screenshot downloads.
func NewScreenshotClient() *http.Client { return &http.Client{Timeout: screenshotTimeout} }
