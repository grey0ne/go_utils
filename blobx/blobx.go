// Package blobx keeps the files of a service: the objects of a bucket of S3 (DigitalOcean Spaces in
// production, the deploy module's shared MinIO in dev) behind Store, with Memory for the tests.
//
//	cfg, err := blobx.ConfigFromEnv("S3_MEDIA_BUCKET", project+"-media")
//	store, err := blobx.Open(ctx, cfg)        // *blobx.S3
//	err = store.Put(ctx, "files/x", r, size, blobx.PutOptions{ContentType: "image/jpeg"})
//	obj, err := store.Get(ctx, "files/x")      // io.ReadSeekCloser + Info: http.ServeContent
//
// Keys are the project's (opaque ones, like "files/<random>", keep names and owners in the
// database). Objects are private unless the bucket is public or Config.ACL says otherwise.
package blobx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/grey0ne/go_utils/env"
)

// ErrNotFound: no object under the key.
var ErrNotFound = errors.New("blobx: no such object")

// Store is where the objects are: S3 or Memory.
type Store interface {
	// Put stores the whole of r under key, replacing an object there. size is -1 when unknown
	// (a stream: S3 uploads it in parts of PartSize).
	Put(ctx context.Context, key string, r io.Reader, size int64, opts PutOptions) error
	// Get opens an object (ErrNotFound when missing); the caller closes it.
	Get(ctx context.Context, key string) (Object, error)
	// Stat describes an object without reading it (ErrNotFound when missing).
	Stat(ctx context.Context, key string) (Info, error)
	// Delete removes an object; a missing one is not an error.
	Delete(ctx context.Context, key string) error
	// List describes every object whose key starts with prefix, in key order.
	List(ctx context.Context, prefix string) ([]Info, error)
}

// Presigner gives URLs that read an object without credentials until they expire.
type Presigner interface {
	PresignGet(ctx context.Context, key string, ttl time.Duration, opts PresignOptions) (string, error)
}

// PutOptions of an object: its headers when it is read.
type PutOptions struct {
	ContentType        string // default application/octet-stream
	CacheControl       string // e.g. "public, max-age=31536000, immutable" for public immutable media
	ContentDisposition string // e.g. `attachment; filename="report.pdf"` (blobx.Attachment)
}

// PresignOptions of a presigned URL: headers of the answer that override the object's.
type PresignOptions struct {
	ContentDisposition string
	ContentType        string
}

// Info describes an object.
type Info struct {
	Key          string
	Size         int64
	ContentType  string
	CacheControl string
	ETag         string
	Modified     time.Time
}

// Object is an opened object: seekable (http.ServeContent answers ranges with it).
type Object interface {
	io.ReadSeekCloser
	Info() Info
}

// Exists reports whether an object is stored under key.
func Exists(ctx context.Context, s Store, key string) (bool, error) {
	_, err := s.Stat(ctx, key)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Attachment is the Content-Disposition of a download named name (RFC 6266: an ASCII fallback
// and the UTF-8 name).
func Attachment(name string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' || r == '/' {
			return '_'
		}
		return r
	}, name)
	if ascii == name {
		return `attachment; filename="` + name + `"`
	}
	return `attachment; filename="` + ascii + `"; filename*=UTF-8''` + url.PathEscape(name)
}

// Config of a bucket.
type Config struct {
	// Endpoint: S3_ENDPOINT_URL, e.g. https://ams3.digitaloceanspaces.com or http://dev-minio:9000.
	Endpoint  string
	AccessKey string // S3_ACCESS_KEY_ID
	SecretKey string // S3_SECRET_KEY
	Region    string // S3_REGION, default us-east-1 (Spaces and MinIO accept it)
	Bucket    string // the project's variable: S3_MEDIA_BUCKET, S3_PRIVATE_BUCKET…
	// ACL of the objects put (S3_ACL of PublicConfigFromEnv, e.g. public-read: Spaces makes objects
	// private by default; MinIO ignores it, its bucket's policy decides). Empty: private.
	ACL string
	// CreateBucket: create a missing bucket at Open (S3_CREATE_BUCKET; dev MinIO, where `pc up`
	// normally creates the buckets of env.dev).
	CreateBucket bool
}

// ConfigFromEnv reads the S3_* variables of the deploy module for a private bucket, its name from
// bucketVar (default defaultBucket). S3_ACL is never read here: a project with a public bucket next
// to a private one keeps S3_ACL for the public one (PublicConfigFromEnv), and the private bucket
// must not inherit it.
func ConfigFromEnv(bucketVar, defaultBucket string) (Config, error) {
	c := Config{
		Endpoint:  env.String("S3_ENDPOINT_URL", ""),
		AccessKey: env.String("S3_ACCESS_KEY_ID", ""),
		SecretKey: env.String("S3_SECRET_KEY", ""),
		Region:    env.String("S3_REGION", "us-east-1"),
		Bucket:    env.String(bucketVar, defaultBucket),
	}
	var err error
	if c.CreateBucket, err = env.Bool("S3_CREATE_BUCKET", false); err != nil {
		return c, err
	}
	return c, nil
}

// PublicConfigFromEnv is ConfigFromEnv for a bucket whose objects browsers read at its public URL:
// with S3_ACL (e.g. public-read) sent on every Put.
func PublicConfigFromEnv(bucketVar, defaultBucket string) (Config, error) {
	c, err := ConfigFromEnv(bucketVar, defaultBucket)
	c.ACL = env.String("S3_ACL", "")
	return c, err
}

// Enabled: the endpoint, the bucket and the keys are set.
func (c Config) Enabled() bool {
	return c.Endpoint != "" && c.Bucket != "" && c.AccessKey != "" && c.SecretKey != ""
}

// Validate explains what is missing or wrong.
func (c Config) Validate() error {
	if !c.Enabled() {
		return errors.New("blobx: S3_ENDPOINT_URL, S3_ACCESS_KEY_ID, S3_SECRET_KEY and the bucket must be set")
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || (u.Path != "" && u.Path != "/") {
		return fmt.Errorf("blobx: S3_ENDPOINT_URL %q is not an http(s) URL of a host", c.Endpoint)
	}
	return nil
}
