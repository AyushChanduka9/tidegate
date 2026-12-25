// Package blob stores published content by digest. Blobs are immutable, so
// writing the same digest twice is harmless.
package blob

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"tidegate/internal/signing"
)

type Store interface {
	Put(ctx context.Context, digest string, data []byte) error
	Get(ctx context.Context, digest string) ([]byte, error)
}

// Open accepts a directory path or s3://bucket/prefix.
func Open(ctx context.Context, url string) (Store, error) {
	rest, ok := strings.CutPrefix(url, "s3://")
	if !ok {
		return Dir(url), os.MkdirAll(url, 0o750)
	}
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("load AWS config: %w", err)
	}
	bucket, prefix, _ := strings.Cut(rest, "/")
	return &S3{client: s3.NewFromConfig(cfg), bucket: bucket, prefix: prefix}, nil
}

type Dir string

func (d Dir) path(digest string) (string, error) {
	if !signing.ValidDigest(digest) {
		return "", fmt.Errorf("bad digest %q", digest)
	}
	return filepath.Join(string(d), digest[:2], digest), nil
}

func (d Dir) Put(_ context.Context, digest string, data []byte) error {
	p, err := d.path(digest)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), "put-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // no-op after the rename
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), p)
}

func (d Dir) Get(_ context.Context, digest string) ([]byte, error) {
	p, err := d.path(digest)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}

type S3 struct {
	client         *s3.Client
	bucket, prefix string
}

func (s *S3) key(digest string) *string {
	return aws.String(strings.TrimPrefix(s.prefix+"/"+digest, "/"))
}

func (s *S3) Put(ctx context.Context, digest string, data []byte) error {
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{Bucket: &s.bucket, Key: s.key(digest), Body: bytes.NewReader(data)})
	return err
}

func (s *S3) Get(ctx context.Context, digest string) ([]byte, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: s.key(digest)})
	if err != nil {
		return nil, err
	}
	defer out.Body.Close()
	return io.ReadAll(out.Body)
}
