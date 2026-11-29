// Package service holds the application's use cases. It talks to infrastructure only through the
// small interfaces declared here.
package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

const (
	mebibyte       = 1 << 20
	sniffLen       = 512 // bytes http.DetectContentType looks at
	discardTimeout = 10 * time.Second
)

type (
	// ImageRepo is the image metadata store.
	ImageRepo interface {
		Insert(ctx context.Context, im domain.Image) error
		Get(ctx context.Context, id uuid.UUID) (domain.Image, error)
		// List returns the images of owner, newest first.
		List(ctx context.Context, owner uuid.UUID, limit int, after string) ([]domain.Image, string, error)
		IDs(ctx context.Context, onlyUnindexed bool) iter.Seq2[uuid.UUID, error]
		Stats(ctx context.Context) (map[domain.ImageStatus]int, error)
		ClaimStuck(ctx context.Context, createdBefore, claimedBefore time.Time, limit int) ([]uuid.UUID, error)
		ReleaseClaim(ctx context.Context, ids []uuid.UUID) error
	}
	// BlobStore holds the image bytes.
	BlobStore interface {
		// Delete removes an object; deleting a missing one is not an error.
		Delete(ctx context.Context, key string) error
		Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
		PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
	}
	// JobQueue hands indexing jobs to the worker.
	JobQueue interface {
		EnqueueImage(ctx context.Context, id uuid.UUID, force bool) error
	}
)

// ImageDeps are the dependencies of Images.
type ImageDeps struct {
	Repo  ImageRepo
	Blobs BlobStore
	Queue JobQueue
	Log   *zap.SugaredLogger
}

// Images implements upload, listing and lookup of images.
type Images struct {
	ImageDeps

	presignTTL time.Duration
	maxUpload  int64
}

// NewImages creates the service. Download URLs stay valid for presignTTL; uploads may have maxUpload bytes.
func NewImages(deps ImageDeps, presignTTL time.Duration, maxUpload int64) *Images {
	return &Images{ImageDeps: deps, presignTTL: presignTTL, maxUpload: maxUpload}
}

// ImageView is an image together with a short-lived download URL.
type ImageView struct {
	domain.Image

	URL string
}

func allowedType(contentType string) bool {
	switch contentType {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
		return true
	default:
		return false
	}
}

// UploadInput describes an upload. Content must be seekable so the type can be sniffed without
// buffering the whole file.
type UploadInput struct {
	OwnerID  uuid.UUID
	Filename string
	Size     int64
	Content  io.ReadSeeker
}

// UploadResult reports the stored image; Queued is false when the job could not be enqueued (the
// image stays pending until Admin.RequeueStuck queues it).
type UploadResult struct {
	ID     uuid.UUID
	Queued bool
}

// Upload stores the image, records it and queues it for indexing.
func (s *Images) Upload(ctx context.Context, in UploadInput) (UploadResult, error) {
	switch {
	case in.Size <= 0:
		return UploadResult{}, domain.NewError(domain.KindInvalid, "empty_file", "the file is empty")
	case in.Size > s.maxUpload:
		return UploadResult{}, domain.NewError(
			domain.KindTooLarge,
			"too_large",
			fmt.Sprintf("the file exceeds %d MiB", s.maxUpload/mebibyte),
		)
	}
	head := make([]byte, sniffLen)
	n, err := io.ReadFull(in.Content, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return UploadResult{}, fmt.Errorf("reading upload: %w", err)
	}
	ctype := http.DetectContentType(head[:n]) // sniffed; the client-provided type is not trusted
	if !allowedType(ctype) {
		return UploadResult{}, domain.NewError(
			domain.KindUnsupported,
			"unsupported_media_type",
			"only JPEG, PNG, WebP and GIF images are supported",
		)
	}
	if _, err = in.Content.Seek(0, io.SeekStart); err != nil {
		return UploadResult{}, fmt.Errorf("rewinding upload: %w", err)
	}

	id := uuid.New()
	key := "images/" + id.String()
	if err = s.Blobs.Put(ctx, key, in.Content, in.Size, ctype); err != nil {
		return UploadResult{}, domain.NewError(domain.KindUnavailable, "storage_unavailable", "the image could not be stored").
			Wrap(err)
	}
	img := domain.Image{
		ID:          id,
		OwnerID:     &in.OwnerID,
		S3Key:       key,
		Filename:    in.Filename,
		ContentType: ctype,
		SizeBytes:   in.Size,
	}
	if err = s.Repo.Insert(ctx, img); err != nil {
		s.discardBlob(ctx, key) // without a record nothing could ever find or remove the object
		return UploadResult{}, err
	}
	queued := true
	if err = s.Queue.EnqueueImage(ctx, id, false); err != nil {
		// Stored and recorded as pending; the API's housekeeping (Admin.RequeueStuck) queues it later.
		s.Log.Errorw("enqueue failed, image stays pending", "image_id", id, "err", err)
		queued = false
	}
	return UploadResult{ID: id, Queued: queued}, nil
}

// discardBlob removes an object that was stored for an upload that then failed. It is best effort and
// must work even when the request's context is already cancelled.
func (s *Images) discardBlob(ctx context.Context, key string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), discardTimeout)
	defer cancel()
	if err := s.Blobs.Delete(ctx, key); err != nil {
		s.Log.Warnw("could not remove the object of a failed upload", "key", key, "err", err)
	}
}

// Get returns one image of owner with a download URL. Another user's image is "not found", like a missing one.
func (s *Images) Get(ctx context.Context, owner, id uuid.UUID) (ImageView, error) {
	img, err := s.Repo.Get(ctx, id)
	if err != nil {
		return ImageView{}, err
	}
	if !ownedBy(img, owner) {
		return ImageView{}, errImageNotFound
	}
	return s.view(ctx, img)
}

// List returns a page of owner's images, newest first, and the cursor of the next page ("" at the end).
func (s *Images) List(ctx context.Context, owner uuid.UUID, limit int, after string) ([]ImageView, string, error) {
	imgs, next, err := s.Repo.List(ctx, owner, limit, after)
	if err != nil {
		return nil, "", err
	}
	out := make([]ImageView, 0, len(imgs))
	for _, im := range imgs {
		var v ImageView
		if v, err = s.view(ctx, im); err != nil {
			return nil, "", err
		}
		out = append(out, v)
	}
	return out, next, nil
}

var errImageNotFound = domain.NewError(domain.KindNotFound, "not_found", "image not found")

// ownedBy reports whether img belongs to owner. Every user sees only their own images; an image without an owner
// belongs to nobody.
func ownedBy(img domain.Image, owner uuid.UUID) bool {
	return img.OwnerID != nil && *img.OwnerID == owner
}

func (s *Images) view(ctx context.Context, img domain.Image) (ImageView, error) {
	u, err := s.Blobs.PresignGet(ctx, img.S3Key, s.presignTTL)
	if err != nil {
		return ImageView{}, domain.NewError(domain.KindUnavailable, "storage_unavailable", "could not create a download URL").
			Wrap(err)
	}
	return ImageView{Image: img, URL: u}, nil
}
