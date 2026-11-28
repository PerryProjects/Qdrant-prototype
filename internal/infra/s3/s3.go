// Package s3 wraps the S3 access (MinIO client; works with AWS S3 and MinIO).
package s3

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/outage"
)

// ErrNotFound is returned when an object does not exist.
var ErrNotFound = domain.ClassError("s3: object not found", domain.ErrPermanent)

// ErrUnavailable marks a store that cannot take the request right now (unreachable, overloaded, 5xx).
var ErrUnavailable = domain.ClassError("s3: unavailable", domain.ErrBackendDown)

// Credentials are static access keys.
type Credentials struct {
	AccessKey string
	SecretKey string
}

type config struct {
	region         string
	useSSL         bool
	publicEndpoint string
	publicSSL      bool
}

// Option configures New.
type Option func(*config)

// WithRegion sets the signing region (default us-east-1). A fixed region avoids a network lookup
// when presigning.
func WithRegion(r string) Option { return func(c *config) { c.region = r } }

// WithSSL makes the data connection use TLS.
func WithSSL(on bool) Option { return func(c *config) { c.useSSL = on } }

// WithPublicEndpoint sets the host that appears in presigned URLs: the one browsers can reach, which
// differs from the internal endpoint when the store sits behind a proxy or inside a container network.
func WithPublicEndpoint(endpoint string, useSSL bool) Option {
	return func(c *config) { c.publicEndpoint, c.publicSSL = endpoint, useSSL }
}

type Store struct {
	internal *minio.Client // used for data transfer
	public   *minio.Client // used only to sign URLs for the client's network view
	bucket   string
}

// New connects to the S3-compatible store at endpoint (host:port).
func New(endpoint, bucket string, creds Credentials, opts ...Option) (*Store, error) {
	cfg := config{region: "us-east-1"}
	for _, o := range opts {
		o(&cfg)
	}
	mk := func(endpoint string, ssl bool) (*minio.Client, error) {
		return minio.New(endpoint, &minio.Options{
			Creds:  credentials.NewStaticV4(creds.AccessKey, creds.SecretKey, ""),
			Secure: ssl,
			Region: cfg.region,
		})
	}
	in, err := mk(endpoint, cfg.useSSL)
	if err != nil {
		return nil, fmt.Errorf("s3: %w", err)
	}
	pub := in
	if cfg.publicEndpoint != "" && (cfg.publicEndpoint != endpoint || cfg.publicSSL != cfg.useSSL) {
		if pub, err = mk(cfg.publicEndpoint, cfg.publicSSL); err != nil {
			return nil, fmt.Errorf("s3: %w", err)
		}
	}
	return &Store{internal: in, public: pub, bucket: bucket}, nil
}

// EnsureBucket creates the bucket if it does not exist yet.
func (s *Store) EnsureBucket(ctx context.Context) error {
	ok, err := s.internal.BucketExists(ctx, s.bucket)
	if err != nil {
		return fmt.Errorf("s3: checking bucket %q: %w", s.bucket, err)
	}
	if ok {
		return nil
	}
	if err = s.internal.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{}); err != nil {
		return fmt.Errorf("s3: creating bucket %q: %w", s.bucket, err)
	}
	return nil
}

// wrap adds ErrUnavailable to errors that mean the store cannot be reached or is overloaded right now
// (network failures, HTTP 429 and 5xx), so callers can wait instead of treating the object as the problem.
func wrap(format string, key string, err error) error {
	status := minio.ToErrorResponse(err).StatusCode
	if outage.Connectivity(err) || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError {
		return fmt.Errorf(format+": %w: %w", key, ErrUnavailable, err)
	}
	return fmt.Errorf(format+": %w", key, err)
}

func (s *Store) Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error {
	_, err := s.internal.PutObject(ctx, s.bucket, key, r, size, minio.PutObjectOptions{ContentType: contentType})
	if err != nil {
		return wrap("s3: put %q", key, err)
	}
	return nil
}

// Delete removes an object. A missing object is not an error.
func (s *Store) Delete(ctx context.Context, key string) error {
	if err := s.internal.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return wrap("s3: delete %q", key, err)
	}
	return nil
}

// Get reads up to maxBytes of an object. ErrNotFound if it does not exist; an error if it is larger.
func (s *Store) Get(ctx context.Context, key string, maxBytes int64) ([]byte, error) {
	obj, err := s.internal.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, wrap("s3: get %q", key, err)
	}
	defer obj.Close()
	data, err := io.ReadAll(io.LimitReader(obj, maxBytes+1))
	if err != nil {
		if minio.ToErrorResponse(err).StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
		}
		return nil, wrap("s3: reading %q", key, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("s3: object %q exceeds %d bytes", key, maxBytes)
	}
	return data, nil
}

// PresignGet returns a time-limited download URL based on the public endpoint.
func (s *Store) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	u, err := s.public.PresignedGetObject(ctx, s.bucket, key, ttl, url.Values{})
	if err != nil {
		return "", fmt.Errorf("s3: presign %q: %w", key, err)
	}
	return u.String(), nil
}

type Object struct {
	Key         string
	Size        int64
	ContentType string
}

// List returns all objects under prefix, sending them on the channel until the context ends.
func (s *Store) List(ctx context.Context, prefix string, fn func(Object) error) error {
	for o := range s.internal.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if o.Err != nil {
			return fmt.Errorf("s3: listing %q: %w", prefix, o.Err)
		}
		if err := fn(Object{Key: o.Key, Size: o.Size, ContentType: o.ContentType}); err != nil {
			return err
		}
	}
	return nil
}
