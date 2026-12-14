package pwa

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func testApp(worker bool) *App {
	return New(Config{
		Lang:       "ru",
		Text:       Text{Name: "Drawr", Description: "Рисуй и угадывай", OfflineText: "Drawr работает только онлайн."},
		Locales:    map[string]Text{"en": {Description: "Draw & guess", OfflineText: "Drawr needs <the> network."}},
		ThemeColor: "#ffffff",
		Icons: []Icon{{Src: "/static/pwa/icon-192.png", Sizes: "192x192"},
			{Src: "/static/pwa/icon-maskable-512.png", Sizes: "512x512", Purpose: "maskable"}},
		AppleTouchIcon: "/static/pwa/apple-touch-icon.png",
		Worker:         worker, Version: "abc", Immutable: []string{"/static/"}, Bypass: []string{"/login/"},
	})
}

func get(t *testing.T, a *App, target string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	a.Register(mux)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", target, nil))
	return w
}

func TestManifest(t *testing.T) {
	a := testApp(true)
	var m map[string]any
	w := get(t, a, "/manifest.webmanifest?lang=en")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/manifest+json" || w.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("manifest: %d %v", w.Code, w.Header())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m["name"] != "Drawr" || m["short_name"] != "Drawr" || m["description"] != "Draw & guess" || m["start_url"] != "/en" ||
		m["lang"] != "en" || m["id"] != "/" || m["background_color"] != "#ffffff" {
		t.Errorf("en manifest: %v", m)
	}
	icons := m["icons"].([]any)
	if ic := icons[0].(map[string]any); ic["type"] != "image/png" || ic["purpose"] != "any" {
		t.Errorf("icon defaults: %v", ic)
	}
	_ = json.Unmarshal(get(t, a, "/manifest.webmanifest?lang=xx").Body.Bytes(), &m)
	if m["lang"] != "ru" || m["start_url"] != "/" || m["description"] != "Рисуй и угадывай" {
		t.Errorf("default manifest: %v", m)
	}
}

func TestTags(t *testing.T) {
	a := testApp(true)
	ru, en := string(a.Tags("ru")), string(a.Tags("en"))
	for _, want := range []string{`<link rel="manifest" href="/manifest.webmanifest">`, `<meta name="theme-color" content="#ffffff">`,
		`<meta name="apple-mobile-web-app-title" content="Drawr">`, `<link rel="apple-touch-icon" href="/static/pwa/apple-touch-icon.png">`,
		`<script src="/pwa.js" defer></script>`} {
		if !strings.Contains(ru, want) {
			t.Errorf("ru tags without %s:\n%s", want, ru)
		}
	}
	if !strings.Contains(en, `href="/manifest.webmanifest?lang=en"`) || strings.Contains(string(a.Tags("de")), "?lang") {
		t.Errorf("en tags:\n%s", en)
	}
	if strings.Contains(string(testApp(false).Tags("ru")), "<script") {
		t.Error("no worker, no script")
	}
}

func TestWorker(t *testing.T) {
	if w := get(t, testApp(false), "/sw.js"); w.Code != 404 {
		t.Errorf("no worker: %d", w.Code)
	}
	a := testApp(true)
	w := get(t, a, "/sw.js")
	body := w.Body.String()
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-cache" || !strings.Contains(body, `"cache":"pwa-abc"`) ||
		!strings.Contains(body, "the\\u0026gt; network.") {
		t.Fatalf("worker: %d %s", w.Code, body)
	}
	if strings.Contains(body, "<the>") {
		t.Error("offline text not escaped")
	}
	if s := get(t, a, "/pwa.js").Body.String(); !strings.Contains(s, `register("/sw.js"`) {
		t.Errorf("script: %s", s)
	}
	// The generated worker is valid JavaScript (when node is around).
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	f := filepath.Join(t.TempDir(), "sw.js")
	if err := os.WriteFile(f, w.Body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, "--check", f).CombinedOutput(); err != nil {
		t.Errorf("sw.js: %v\n%s", err, out)
	}
}

func TestNewPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("no panic without a name")
		}
	}()
	New(Config{ThemeColor: "#fff", Icons: []Icon{{Src: "/i.png"}}})
}
