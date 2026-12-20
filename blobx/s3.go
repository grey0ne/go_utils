package blobx

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// PartSize of the multipart uploads of streams of unknown size: the memory one such upload holds;
// with S3's 10 000 parts the largest stream is ~160 GiB.
const PartSize = 16 << 20

// S3 is a bucket of S3 (Spaces, MinIO). It connects lazily: errors of the storage come with the
// first request (unless CreateBucket).
type S3 struct {
	client *minio.Client
	bucket string
	acl    string
}

var (
	_ Store     = (*S3)(nil)
	_ Presigner = (*S3)(nil)
)

// Open connects to the bucket of the configuration.
func Open(ctx context.Context, cfg Config) (*S3, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	u, _ := url.Parse(cfg.Endpoint)
	client, err := minio.New(u.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure:       u.Scheme == "https",
		Region:       cfg.Region,
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		return nil, fmt.Errorf("blobx: %w", err)
	}
	s := &S3{client: client, bucket: cfg.Bucket, acl: cfg.ACL}
	if cfg.CreateBucket {
		ok, err := client.BucketExists(ctx, cfg.Bucket)
		if err == nil && !ok {
			err = client.MakeBucket(ctx, cfg.Bucket, minio.MakeBucketOptions{Region: cfg.Region})
		}
		if err != nil {
			return nil, fmt.Errorf("blobx: create bucket %s: %w", cfg.Bucket, err)
		}
	}
	return s, nil
}

// Bucket is the bucket's name.
func (s *S3) Bucket() string { return s.bucket }

func (s *S3) Put(ctx context.Context, key string, r io.Reader, size int64, opts PutOptions) error {
	o := minio.PutObjectOptions{
		ContentType:        opts.ContentType,
		CacheControl:       opts.CacheControl,
		ContentDisposition: opts.ContentDisposition,
	}
	if o.ContentType == "" {
		o.ContentType = "application/octet-stream"
	}
	if s.acl != "" {
		o.UserMetadata = map[string]string{"x-amz-acl": s.acl}
	}
	if size < 0 {
		o.PartSize = PartSize
	}
	_, err := s.client.PutObject(ctx, s.bucket, key, r, size, o)
	return mapErr(err)
}

func (s *S3) Get(ctx context.Context, key string) (Object, error) {
	obj, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, mapErr(err)
	}
	st, err := obj.Stat() // GetObject is lazy: a missing object shows here
	if err != nil {
		obj.Close()
		return nil, mapErr(err)
	}
	return s3Object{obj, info(st)}, nil
}

func (s *S3) Stat(ctx context.Context, key string) (Info, error) {
	st, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return Info{}, mapErr(err)
	}
	return info(st), nil
}

func (s *S3) Delete(ctx context.Context, key string) error {
	return mapErr(s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}))
}

func (s *S3) List(ctx context.Context, prefix string) ([]Info, error) {
	var out []Info
	for o := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if o.Err != nil {
			return nil, mapErr(o.Err)
		}
		out = append(out, info(o))
	}
	return out, nil
}

func (s *S3) PresignGet(ctx context.Context, key string, ttl time.Duration, opts PresignOptions) (string, error) {
	params := url.Values{}
	if opts.ContentDisposition != "" {
		params.Set("response-content-disposition", opts.ContentDisposition)
	}
	if opts.ContentType != "" {
		params.Set("response-content-type", opts.ContentType)
	}
	u, err := s.client.PresignedGetObject(ctx, s.bucket, key, ttl, params)
	if err != nil {
		return "", mapErr(err)
	}
	return u.String(), nil
}

type s3Object struct {
	*minio.Object
	info Info
}

func (o s3Object) Info() Info { return o.info }

func info(o minio.ObjectInfo) Info {
	return Info{Key: o.Key, Size: o.Size, ContentType: o.ContentType, CacheControl: o.Metadata.Get("Cache-Control"),
		ETag: o.ETag, Modified: o.LastModified}
}

func mapErr(err error) error {
	if err == nil {
		return nil
	}
	if code := minio.ToErrorResponse(err).Code; code == "NoSuchKey" || code == "NotFound" {
		return fmt.Errorf("%w: %v", ErrNotFound, err)
	}
	return fmt.Errorf("blobx: %w", err)
}
