// Package pwa makes a project's site an installable app ("Add to Home Screen"): the web app
// manifest, the service worker and the tags of <head>, the same way in every project.
//
//	app := pwa.New(pwa.Config{
//		Lang: "ru", Text: pwa.Text{Name: "Drawr", Description: "…", OfflineText: "…"},
//		Locales:    map[string]pwa.Text{"en": {Description: "…", OfflineText: "…"}},
//		ThemeColor: "#ffffff", Icons: []pwa.Icon{{Src: "/static/pwa/icon-192.png", Sizes: "192x192"}, …},
//		AppleTouchIcon: "/static/pwa/apple-touch-icon.png",
//		Worker: true, Version: assetVersion, Immutable: []string{"/static/"},
//	})
//	app.Register(mux)                   // GET /manifest.webmanifest, /sw.js, /pwa.js
//	i18n.SkipPrefixes(pwa.Paths...)     // served without a language prefix
//	{{.PWA}} = app.Tags(lang)           // in <head>
//
// The worker never caches pages: they come from the network (a deploy is seen at once), and
// offline a navigation gets a "no connection" page in the language of its path. The Immutable
// prefixes (content-hashed or versioned URLs) are served cache first; a new Version replaces the
// worker and drops its cache. Everything else (the API, sign-in, the bus) is not touched. The
// manifest, the worker and its script are served with no-cache: an installed app picks up a deploy
// at once. No inline scripts: the CSP needs nothing beyond 'self'.
package pwa

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"time"
)

// The paths the app is served at (the worker at the root: its scope is the whole site).
const (
	ManifestPath = "/manifest.webmanifest"
	WorkerPath   = "/sw.js"
	ScriptPath   = "/pwa.js"
)

// Paths are the app's paths, for i18n.SkipPrefixes and the like.
var Paths = []string{ManifestPath, WorkerPath, ScriptPath}

// Icon is an icon of the manifest. Type defaults to image/png, Purpose to "any" ("maskable": a
// full-bleed icon whose content keeps inside the central 80% circle).
type Icon struct {
	Src, Sizes, Type, Purpose string
}

// Text is what an app says in one language. In Locales an empty field is the default language's.
type Text struct {
	Name        string // the installed app's name
	ShortName   string // under the icon (default Name)
	Description string
	StartURL    string // default "/" for the default language, "/<lang>" for the others (i18n's prefixes)
	// The page a navigation gets offline (default a short message of the default language).
	OfflineTitle, OfflineText string
}

// Config describes the app.
type Config struct {
	Lang    string          // the default language (default "en")
	Text    Text            // its texts; Name is required
	Locales map[string]Text // the other languages (the manifest's ?lang=, the offline page of /<lang>/…)

	Scope           string // default "/"
	Display         string // default "standalone"
	ThemeColor      string // the browser's bars (required)
	BackgroundColor string // the splash screen (default ThemeColor)
	TextColor       string // of the offline page (default #222222)
	Icons           []Icon // at least 192x192 and 512x512 for Android
	AppleTouchIcon  string // iOS: 180x180, opaque
	StatusBar       string // iOS: default, black or black-translucent (default "default")

	Worker    bool     // serve and register the service worker (offline page, the Immutable cache)
	Version   string   // a new value per deploy replaces the worker and drops its cache (e.g. the static files' hash)
	Immutable []string // path prefixes served cache first: their URLs change when their content does
	Bypass    []string // path prefixes the worker never touches, not even navigations (sign-in redirects)
}

// App serves an app's manifest, worker and script.
type App struct {
	cfg       Config
	manifests map[string][]byte // by language
	worker    []byte
	script    []byte
	etags     map[string]string
}

//go:embed sw.js
var workerBody string

// New prepares the app; it panics on a config without a name, a theme color or icons (a
// programming error, found at start).
func New(cfg Config) *App {
	if cfg.Text.Name == "" || cfg.ThemeColor == "" || len(cfg.Icons) == 0 {
		panic("pwa: Config needs Text.Name, ThemeColor and Icons")
	}
	if cfg.Lang == "" {
		cfg.Lang = "en"
	}
	if cfg.Scope == "" {
		cfg.Scope = "/"
	}
	if cfg.Display == "" {
		cfg.Display = "standalone"
	}
	if cfg.BackgroundColor == "" {
		cfg.BackgroundColor = cfg.ThemeColor
	}
	if cfg.TextColor == "" {
		cfg.TextColor = "#222222"
	}
	if cfg.StatusBar == "" {
		cfg.StatusBar = "default"
	}
	a := &App{cfg: cfg, manifests: map[string][]byte{}, etags: map[string]string{}}
	a.manifests[cfg.Lang] = a.manifest(cfg.Lang)
	for lang := range cfg.Locales {
		a.manifests[lang] = a.manifest(lang)
	}
	if cfg.Worker {
		a.worker = a.workerScript()
		a.script = []byte("if (\"serviceWorker\" in navigator) navigator.serviceWorker.register(" +
			jsString(WorkerPath) + ", {scope: " + jsString(cfg.Scope) + "}).catch(function (err) { console.warn(\"service worker:\", err) })\n")
	}
	return a
}

// text is the language's text, the default language's for its empty fields.
func (a *App) text(lang string) Text {
	t := a.cfg.Text
	if lang == a.cfg.Lang {
		if t.StartURL == "" {
			t.StartURL = a.cfg.Scope
		}
		return t
	}
	l := a.cfg.Locales[lang]
	if l.Name != "" {
		t.Name = l.Name
	}
	if l.ShortName != "" || l.Name != "" {
		t.ShortName = l.ShortName
	}
	if l.Description != "" {
		t.Description = l.Description
	}
	t.StartURL = l.StartURL
	if t.StartURL == "" {
		t.StartURL = "/" + lang
	}
	if l.OfflineTitle != "" {
		t.OfflineTitle = l.OfflineTitle
	}
	if l.OfflineText != "" {
		t.OfflineText = l.OfflineText
	}
	return t
}

func (a *App) manifest(lang string) []byte {
	t := a.text(lang)
	if t.ShortName == "" {
		t.ShortName = t.Name
	}
	type icon struct {
		Src     string `json:"src"`
		Sizes   string `json:"sizes,omitempty"`
		Type    string `json:"type"`
		Purpose string `json:"purpose"`
	}
	icons := make([]icon, len(a.cfg.Icons))
	for i, ic := range a.cfg.Icons {
		icons[i] = icon{ic.Src, ic.Sizes, ic.Type, ic.Purpose}
		if icons[i].Type == "" {
			icons[i].Type = "image/png"
		}
		if icons[i].Purpose == "" {
			icons[i].Purpose = "any"
		}
	}
	b, err := json.MarshalIndent(map[string]any{
		"id":               a.cfg.Scope, // one app whatever the language it was installed in
		"name":             t.Name,
		"short_name":       t.ShortName,
		"description":      t.Description,
		"lang":             lang,
		"start_url":        t.StartURL,
		"scope":            a.cfg.Scope,
		"display":          a.cfg.Display,
		"background_color": a.cfg.BackgroundColor,
		"theme_color":      a.cfg.ThemeColor,
		"icons":            icons,
	}, "", "  ")
	if err != nil {
		panic(err)
	}
	return b
}

// offlineDefaults are the offline page's words when the project gives none.
var offlineDefaults = map[string][2]string{
	"en": {"No connection", "Check the network and open the app again."},
	"ru": {"Нет соединения", "Проверьте сеть и откройте приложение снова."},
}

func (a *App) offlinePage(lang string) string {
	t := a.text(lang)
	def, ok := offlineDefaults[lang]
	if !ok {
		def = offlineDefaults["en"]
	}
	if t.OfflineTitle == "" {
		t.OfflineTitle = def[0]
	}
	if t.OfflineText == "" {
		t.OfflineText = def[1]
	}
	e := template.HTMLEscapeString
	// A response made by the worker has no CSP header: the inline style is allowed.
	return `<!doctype html><html lang="` + e(lang) + `"><head><meta charset="utf-8">` +
		`<meta name="viewport" content="width=device-width, initial-scale=1">` +
		`<meta name="theme-color" content="` + e(a.cfg.ThemeColor) + `"><title>` + e(t.OfflineTitle) + `</title>` +
		`<style>body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;text-align:center;` +
		`font:16px/1.5 system-ui,-apple-system,"Segoe UI",sans-serif;background:` + e(a.cfg.BackgroundColor) + `;color:` + e(a.cfg.TextColor) + `}` +
		`main{padding:24px;max-width:420px}h1{font-size:22px;margin:0 0 8px}</style></head>` +
		`<body><main><h1>` + e(t.OfflineTitle) + `</h1><p>` + e(t.OfflineText) + `</p></main></body></html>`
}

func (a *App) workerScript() []byte {
	langs := []string{a.cfg.Lang}
	for l := range a.cfg.Locales {
		langs = append(langs, l)
	}
	offline := map[string]string{}
	for _, l := range langs {
		offline[l] = a.offlinePage(l)
	}
	version := a.cfg.Version
	if version == "" {
		version = "1"
	}
	conf, err := json.Marshal(map[string]any{
		"cache":     "pwa-" + version,
		"scope":     a.cfg.Scope,
		"immutable": nonNil(a.cfg.Immutable),
		"bypass":    nonNil(a.cfg.Bypass),
		"lang":      a.cfg.Lang,
		"offline":   offline,
	})
	if err != nil {
		panic(err)
	}
	return []byte("// The service worker of go_utils pwa (generated).\nconst CONFIG = " + string(conf) + ";\n" + workerBody)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// Register mounts the manifest, and with Worker the worker and its registration script.
func (a *App) Register(mux *http.ServeMux) {
	mux.Handle("GET "+ManifestPath, a.ManifestHandler())
	if a.cfg.Worker {
		mux.Handle("GET "+WorkerPath, serve("sw.js", "text/javascript; charset=utf-8", a.worker))
		mux.Handle("GET "+ScriptPath, serve("pwa.js", "text/javascript; charset=utf-8", a.script))
	}
}

// ManifestHandler serves the manifest of ?lang= (the default language's for another value).
func (a *App) ManifestHandler() http.Handler {
	handlers := map[string]http.Handler{}
	for lang, b := range a.manifests {
		handlers[lang] = serve("manifest.webmanifest", "application/manifest+json", b)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, ok := handlers[r.URL.Query().Get("lang")]
		if !ok {
			h = handlers[a.cfg.Lang]
		}
		h.ServeHTTP(w, r)
	})
}

func serve(name, contentType string, body []byte) http.Handler {
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", contentType)
		h.Set("Cache-Control", "no-cache")
		h.Set("ETag", etag)
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
	})
}

// Tags are the tags of <head> for a page in the language: the manifest, the theme color, iOS's
// apple-* tags and, with Worker, the script registering the worker.
func (a *App) Tags(lang string) template.HTML {
	manifest := ManifestPath
	if _, ok := a.cfg.Locales[lang]; ok && lang != a.cfg.Lang {
		manifest += "?lang=" + lang
	} else {
		lang = a.cfg.Lang
	}
	t := a.text(lang)
	if t.ShortName == "" {
		t.ShortName = t.Name
	}
	e := template.HTMLEscapeString
	var b strings.Builder
	fmt.Fprintf(&b, `<link rel="manifest" href="%s">`+"\n", e(manifest))
	fmt.Fprintf(&b, `<meta name="theme-color" content="%s">`+"\n", e(a.cfg.ThemeColor))
	b.WriteString(`<meta name="mobile-web-app-capable" content="yes">` + "\n")
	b.WriteString(`<meta name="apple-mobile-web-app-capable" content="yes">` + "\n")
	fmt.Fprintf(&b, `<meta name="apple-mobile-web-app-title" content="%s">`+"\n", e(t.ShortName))
	fmt.Fprintf(&b, `<meta name="apple-mobile-web-app-status-bar-style" content="%s">`+"\n", e(a.cfg.StatusBar))
	if a.cfg.AppleTouchIcon != "" {
		fmt.Fprintf(&b, `<link rel="apple-touch-icon" href="%s">`+"\n", e(a.cfg.AppleTouchIcon))
	}
	if a.cfg.Worker {
		fmt.Fprintf(&b, `<script src="%s" defer></script>`+"\n", ScriptPath)
	}
	return template.HTML(b.String())
}
