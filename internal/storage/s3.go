// Package storage wraps the S3 access (MinIO client; works with AWS S3 and MinIO).
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// ErrNotFound is returned when an object does not exist.
var ErrNotFound = errors.New("storage: object not found")

type Options struct {
	Endpoint       string
	PublicEndpoint string
	AccessKey      string
	SecretKey      string
	Bucket         string
	Region         string
	UseSSL         bool
	PublicUseSSL   bool
}

type Store struct {
	internal *minio.Client // used for data transfer
	public   *minio.Client // used only to sign URLs for the client's network view
	bucket   string
}

func New(o Options) (*Store, error) {
	mk := func(endpoint string, ssl bool) (*minio.Client, error) {
		return minio.New(endpoint, &minio.Options{
			Creds:  credentials.NewStaticV4(o.AccessKey, o.SecretKey, ""),
			Secure: ssl,
			// A fixed region avoids a network lookup when presigning.
			Region: o.Region,
		})
	}
	in, err := mk(o.Endpoint, o.UseSSL)
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	pub := in
	if o.PublicEndpoint != o.Endpoint || o.PublicUseSSL != o.UseSSL {
		if pub, err = mk(o.PublicEndpoint, o.PublicUseSSL); err != nil {
			return nil, fmt.Errorf("storage: %w", err)
		}
	}
	return &Store{internal: in, public: pub, bucket: o.Bucket}, nil
}

// EnsureBucket creates the bucket if it does not exist yet.
func (s *Store) EnsureBucket(ctx context.Context) error {
	ok, err := s.internal.BucketExists(ctx, s.bucket)
	if err != nil {
		return fmt.Errorf("storage: checking bucket %q: %w", s.bucket, err)
	}
	if ok {
		return nil
	}
	if err := s.internal.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{}); err != nil {
		return fmt.Errorf("storage: creating bucket %q: %w", s.bucket, err)
	}
	return nil
}

func (s *Store) Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error {
	_, err := s.internal.PutObject(ctx, s.bucket, key, r, size, minio.PutObjectOptions{ContentType: contentType})
	if err != nil {
		return fmt.Errorf("storage: put %q: %w", key, err)
	}
	return nil
}

// Get reads up to maxBytes of an object. ErrNotFound if it does not exist; an error if it is larger.
func (s *Store) Get(ctx context.Context, key string, maxBytes int64) ([]byte, error) {
	obj, err := s.internal.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("storage: get %q: %w", key, err)
	}
	defer obj.Close()
	data, err := io.ReadAll(io.LimitReader(obj, maxBytes+1))
	if err != nil {
		if minio.ToErrorResponse(err).StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
		}
		return nil, fmt.Errorf("storage: reading %q: %w", key, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("storage: object %q exceeds %d bytes", key, maxBytes)
	}
	return data, nil
}

// PresignGet returns a time-limited download URL based on the public endpoint.
func (s *Store) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	u, err := s.public.PresignedGetObject(ctx, s.bucket, key, ttl, url.Values{})
	if err != nil {
		return "", fmt.Errorf("storage: presign %q: %w", key, err)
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
			return fmt.Errorf("storage: listing %q: %w", prefix, o.Err)
		}
		if err := fn(Object{Key: o.Key, Size: o.Size, ContentType: o.ContentType}); err != nil {
			return err
		}
	}
	return nil
}
