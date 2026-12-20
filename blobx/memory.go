package blobx

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// Memory keeps the objects in memory: the tests' store (and a dev site without S3).
type Memory struct {
	// Now stamps Info.Modified of the objects put (default time.Now): a test's clock.
	Now func() time.Time

	mu      sync.Mutex
	objects map[string]memObject
}

type memObject struct {
	data []byte
	info Info
}

var (
	_ Store     = (*Memory)(nil)
	_ Presigner = (*Memory)(nil)
)

func NewMemory() *Memory { return &Memory{objects: map[string]memObject{}} }

func (m *Memory) Put(ctx context.Context, key string, r io.Reader, size int64, opts PutOptions) error {
	if key == "" {
		return fmt.Errorf("blobx: empty key")
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if size >= 0 && int64(len(b)) != size {
		return fmt.Errorf("blobx: %d bytes read, %d expected", len(b), size)
	}
	ct := opts.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	sum := md5.Sum(b)
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[key] = memObject{b, Info{Key: key, Size: int64(len(b)), ContentType: ct, CacheControl: opts.CacheControl,
		ETag: hex.EncodeToString(sum[:]), Modified: now().UTC().Truncate(time.Second)}}
	return nil
}

func (m *Memory) Get(ctx context.Context, key string) (Object, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objects[key]
	if !ok {
		return nil, ErrNotFound
	}
	return memReader{bytes.NewReader(o.data), o.info}, nil
}

func (m *Memory) Stat(ctx context.Context, key string) (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objects[key]
	if !ok {
		return Info{}, ErrNotFound
	}
	return o.info, nil
}

func (m *Memory) Delete(ctx context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
	return nil
}

func (m *Memory) List(ctx context.Context, prefix string) ([]Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Info
	for k, o := range m.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, o.info)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// PresignGet returns a fake URL (https://blobx.memory/<key>?expires=…): tests check what was signed.
func (m *Memory) PresignGet(ctx context.Context, key string, ttl time.Duration, opts PresignOptions) (string, error) {
	q := url.Values{"expires": {fmt.Sprint(time.Now().Add(ttl).Unix())}}
	if opts.ContentDisposition != "" {
		q.Set("response-content-disposition", opts.ContentDisposition)
	}
	if opts.ContentType != "" {
		q.Set("response-content-type", opts.ContentType)
	}
	return "https://blobx.memory/" + url.PathEscape(key) + "?" + q.Encode(), nil
}

// Keys are the stored keys with a prefix, sorted (tests check that nothing is left behind).
func (m *Memory) Keys(prefix string) []string {
	infos, _ := m.List(context.Background(), prefix)
	keys := make([]string, len(infos))
	for i, o := range infos {
		keys[i] = o.Key
	}
	return keys
}

// Data is a copy of an object's bytes (tests).
func (m *Memory) Data(key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objects[key]
	return bytes.Clone(o.data), ok
}

type memReader struct {
	*bytes.Reader
	info Info
}

func (memReader) Close() error { return nil }
func (r memReader) Info() Info { return r.info }
