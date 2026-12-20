package blobx_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/grey0ne/go_utils/blobx"
)

// The same contract for every Store: Memory always, S3 with TEST_S3_ENDPOINT_URL (MinIO:
// docker run -d --rm --name blobx-test-minio -p 59000:9000 minio/minio server /data;
// TEST_S3_ENDPOINT_URL=http://localhost:59000, keys minioadmin/minioadmin by default).
func stores(t *testing.T) map[string]blobx.Store {
	out := map[string]blobx.Store{"memory": blobx.NewMemory()}
	endpoint := os.Getenv("TEST_S3_ENDPOINT_URL")
	if endpoint == "" {
		return out
	}
	key := cmp(os.Getenv("TEST_S3_ACCESS_KEY_ID"), "minioadmin")
	secret := cmp(os.Getenv("TEST_S3_SECRET_KEY"), "minioadmin")
	bucket := fmt.Sprintf("blobx-test-%d", time.Now().UnixNano())
	s, err := blobx.Open(context.Background(), blobx.Config{Endpoint: endpoint, AccessKey: key, SecretKey: secret,
		Region: "us-east-1", Bucket: bucket, CreateBucket: true})
	if err != nil {
		t.Fatal(err)
	}
	out["s3"] = s
	return out
}

func cmp(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func TestStores(t *testing.T) {
	for name, s := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			if _, err := s.Get(ctx, "nope"); !errors.Is(err, blobx.ErrNotFound) {
				t.Fatalf("get missing: %v", err)
			}
			if _, err := s.Stat(ctx, "nope"); !errors.Is(err, blobx.ErrNotFound) {
				t.Fatalf("stat missing: %v", err)
			}
			if ok, err := blobx.Exists(ctx, s, "nope"); ok || err != nil {
				t.Fatalf("exists missing: %v %v", ok, err)
			}
			if err := s.Delete(ctx, "nope"); err != nil {
				t.Fatalf("delete missing: %v", err)
			}
			data := []byte("hello, объект")
			if err := s.Put(ctx, "a/one.txt", bytes.NewReader(data), int64(len(data)),
				blobx.PutOptions{ContentType: "text/plain; charset=utf-8", CacheControl: "private, max-age=60"}); err != nil {
				t.Fatal(err)
			}
			obj, err := s.Get(ctx, "a/one.txt")
			if err != nil {
				t.Fatal(err)
			}
			info := obj.Info()
			if info.Size != int64(len(data)) || info.ContentType != "text/plain; charset=utf-8" || info.CacheControl != "private, max-age=60" || info.ETag == "" {
				t.Fatalf("info %+v", info)
			}
			if _, err := obj.Seek(7, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			rest, _ := io.ReadAll(obj)
			obj.Close()
			if string(rest) != "объект" {
				t.Fatalf("after seek: %q", rest)
			}
			// a stream of unknown size, the default content type
			big := make([]byte, 3<<20)
			rand.Read(big)
			if err := s.Put(ctx, "a/b/big", io.MultiReader(bytes.NewReader(big)), -1, blobx.PutOptions{}); err != nil {
				t.Fatal(err)
			}
			st, err := s.Stat(ctx, "a/b/big")
			if err != nil || st.Size != int64(len(big)) || st.ContentType != "application/octet-stream" {
				t.Fatalf("stat big: %+v %v", st, err)
			}
			obj, _ = s.Get(ctx, "a/b/big")
			got, _ := io.ReadAll(obj)
			obj.Close()
			if !bytes.Equal(got, big) {
				t.Fatal("big object differs")
			}
			s.Put(ctx, "b/other", strings.NewReader("x"), 1, blobx.PutOptions{})
			list, err := s.List(ctx, "a/")
			if err != nil || len(list) != 2 || list[0].Key != "a/b/big" || list[1].Key != "a/one.txt" || list[1].Size != int64(len(data)) {
				t.Fatalf("list %+v %v", list, err)
			}
			if all, _ := s.List(ctx, ""); len(all) != 3 {
				t.Fatalf("list all: %+v", all)
			}
			// replace, then delete
			s.Put(ctx, "a/one.txt", strings.NewReader("v2"), 2, blobx.PutOptions{})
			obj, _ = s.Get(ctx, "a/one.txt")
			got, _ = io.ReadAll(obj)
			obj.Close()
			if string(got) != "v2" {
				t.Fatalf("replaced: %q", got)
			}
			for _, k := range []string{"a/one.txt", "a/b/big", "b/other"} {
				if err := s.Delete(ctx, k); err != nil {
					t.Fatal(err)
				}
			}
			if all, _ := s.List(ctx, ""); len(all) != 0 {
				t.Fatalf("left: %+v", all)
			}
			// presigned URLs read without credentials (S3) and carry the answer's headers
			p := s.(blobx.Presigner)
			s.Put(ctx, "p/file.pdf", strings.NewReader("%PDF"), 4, blobx.PutOptions{ContentType: "application/pdf"})
			u, err := p.PresignGet(ctx, "p/file.pdf", time.Minute, blobx.PresignOptions{ContentDisposition: blobx.Attachment("отчёт.pdf")})
			if err != nil {
				t.Fatal(err)
			}
			pu, _ := url.Parse(u)
			if !strings.Contains(pu.Query().Get("response-content-disposition"), "filename*=UTF-8''") {
				t.Fatalf("presigned %s", u)
			}
			if name == "s3" {
				resp, err := http.Get(u)
				if err != nil {
					t.Fatal(err)
				}
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != 200 || string(body) != "%PDF" || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
					t.Fatalf("presigned get: %d %q %v", resp.StatusCode, body, resp.Header)
				}
			}
			s.Delete(ctx, "p/file.pdf")
		})
	}
}

func TestAttachment(t *testing.T) {
	for in, want := range map[string]string{
		"report.pdf":  `attachment; filename="report.pdf"`,
		`a"b\c/d.txt`: `attachment; filename="a_b_c_d.txt"; filename*=UTF-8''a%22b%5Cc%2Fd.txt`,
		"отчёт 1.pdf": `attachment; filename="_____ 1.pdf"; filename*=UTF-8''%D0%BE%D1%82%D1%87%D1%91%D1%82%201.pdf`,
	} {
		if got := blobx.Attachment(in); got != want {
			t.Errorf("Attachment(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestConfig(t *testing.T) {
	// production: the bucket from the deploy module, the keys from env.prod, the default endpoint
	t.Setenv("S3_ENDPOINT_URL", "")
	t.Setenv("S3_ACCESS_KEY_ID", "k")
	t.Setenv("S3_SECRET_KEY", "s")
	t.Setenv("S3_FILES_BUCKET", "proj-files")
	t.Setenv("S3_MEDIA_BUCKET", "proj-media")
	t.Setenv("S3_ACL", "private")
	c, err := blobx.ConfigFromEnv("S3_FILES_BUCKET")
	if err != nil || !c.Enabled() || c.Endpoint != blobx.DefaultEndpoint || c.Bucket != "proj-files" || c.Region != "us-east-1" ||
		c.CreateBucket || c.ACL != "" || c.Validate() != nil {
		t.Fatalf("%+v %v", c, err)
	}
	// the code says which bucket is public, never an env file
	if p, _ := blobx.PublicConfigFromEnv("S3_MEDIA_BUCKET"); p.ACL != blobx.PublicACL || p.Bucket != "proj-media" {
		t.Fatalf("public: %+v", p)
	}
	// dev: the deploy module's MinIO
	t.Setenv("S3_ENDPOINT_URL", "http://dev-minio:9000")
	t.Setenv("S3_CREATE_BUCKET", "true")
	if c, _ := blobx.ConfigFromEnv("S3_FILES_BUCKET"); c.Endpoint != "http://dev-minio:9000" || !c.CreateBucket || c.Validate() != nil {
		t.Fatalf("dev: %+v", c)
	}
	// no bucket (deploy.json names none) or no keys: disabled
	if c, _ := blobx.ConfigFromEnv("S3_OTHER_BUCKET"); c.Enabled() || c.Validate() == nil {
		t.Fatalf("without a bucket: %+v", c)
	}
	c.Endpoint = "dev-minio:9000"
	if c.Validate() == nil {
		t.Fatal("an endpoint without a scheme passed")
	}
	if (blobx.Config{}).Enabled() {
		t.Fatal("empty config enabled")
	}
}

func TestMemoryClock(t *testing.T) {
	m := blobx.NewMemory()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	m.Now = func() time.Time { return at }
	m.Put(context.Background(), "k", strings.NewReader("x"), 1, blobx.PutOptions{})
	if st, _ := m.Stat(context.Background(), "k"); !st.Modified.Equal(at) {
		t.Fatal(st.Modified)
	}
}
