package designsystem

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

const contractCSS = `:root { --bg: #fff; --surface: #fff; --text: #000; --muted: #666; --border: #ddd;
  --accent: var(--brand, #00f); --accent-text: #fff; --danger: #c00; --success: #0a0; }`

func testSystem(t *testing.T, files fstest.MapFS) *System {
	t.Helper()
	s, err := New("test", files, "tokens.css", "components.css")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func fixture() fstest.MapFS {
	return fstest.MapFS{
		"tokens.css":     {Data: []byte(contractCSS)},
		"components.css": {Data: []byte(".x { color: var(--text); --_y: 1px; margin: var(--_y); }")},
		"gallery.html":   {Data: []byte("<!doctype html><p>gallery</p>")},
		"fonts/a.woff2":  {Data: []byte("font")},
	}
}

func TestNew(t *testing.T) {
	for _, name := range []string{"", "Service", "a b", "1x", "a_b"} {
		if _, err := New(name, fixture(), "tokens.css"); err == nil {
			t.Errorf("name %q accepted", name)
		}
	}
	if _, err := New("test", fixture()); err == nil {
		t.Error("no stylesheets accepted")
	}
	if _, err := New("test", fixture(), "missing.css"); err == nil {
		t.Error("a missing stylesheet accepted")
	}
	clash := fixture()
	clash["test.css"] = &fstest.MapFile{Data: []byte("")}
	if _, err := New("test", clash, "tokens.css"); err == nil {
		t.Error("a file named like the bundle accepted")
	}
	s := testSystem(t, fixture())
	css := string(s.CSS())
	if strings.Index(css, "--bg") > strings.Index(css, ".x {") {
		t.Error("the bundle is not in the given order")
	}
	if s.Prefix() != "/static/ds/test/" || s.URL() != "/static/ds/test/test.css?v="+s.Version() {
		t.Errorf("paths: %s %s", s.Prefix(), s.URL())
	}
	if got := string(s.Tags()); got != `<link rel="stylesheet" href="/static/ds/test/test.css?v=`+s.Version()+`">` {
		t.Errorf("tags: %s", got)
	}
	other := fixture()
	other["components.css"] = &fstest.MapFile{Data: []byte(".x { color: var(--muted); }")}
	if testSystem(t, other).Version() == s.Version() {
		t.Error("the version did not change with the bundle")
	}
}

func TestServe(t *testing.T) {
	s := testSystem(t, fixture())
	mux := http.NewServeMux()
	mux.Handle("GET "+s.Prefix(), s)
	get := func(target string, header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	w := get(s.URL())
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/css") ||
		w.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" || !strings.Contains(w.Body.String(), ".x {") {
		t.Fatalf("bundle: %d %v", w.Code, w.Header())
	}
	if w := get("/static/ds/test/test.css?v=old"); w.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("an old version is cached: %v", w.Header())
	}
	if w := get(s.URL(), "If-None-Match", w.Header().Get("ETag")); w.Code != http.StatusNotModified {
		t.Errorf("revalidation: %d", w.Code)
	}
	if w := get("/static/ds/test/gallery.html"); w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || w.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("gallery: %d %v", w.Code, w.Header())
	}
	if w := get("/static/ds/test/fonts/a.woff2"); w.Code != 200 || w.Body.String() != "font" {
		t.Errorf("a nested file: %d", w.Code)
	}
	// Straight to the handler: the mux would redirect unclean paths before it.
	for _, p := range []string{"/static/ds/test/", "/static/ds/test/missing.css", "/static/ds/test/fonts/../tokens.css",
		"/static/ds/test/fonts//a.woff2", "/static/ds/other/test.css", "/static/ds/test/../../x"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.URL.Path = p
		s.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	r := httptest.NewRequest(http.MethodPost, s.URL(), nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("post: %d", w.Code)
	}
}

func TestCheck(t *testing.T) {
	if err := Check(testSystem(t, fixture())); err != nil {
		t.Fatal(err)
	}
	broken := fixture()
	broken["tokens.css"] = &fstest.MapFile{Data: []byte(strings.Replace(contractCSS, "--success: #0a0;", "", 1) +
		"\n/* var(--commented) */")}
	broken["components.css"] = &fstest.MapFile{Data: []byte(".x { color: var(--undefined); background: var(--brand-x, red); }")}
	err := Check(testSystem(t, broken))
	if err == nil {
		t.Fatal("a broken system passed")
	}
	for _, want := range []string{"--success is not defined", "var(--undefined)"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
	for _, unwanted := range []string{"brand-x", "commented", "--_y"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Errorf("%q reported: %v", unwanted, err)
		}
	}
}
