package i18n

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"html/template"
	"net/http"
	"path"
	"strings"
	"time"
)

//go:embed assets
var assets embed.FS

// MenuAssetsPrefix is where MenuAssets is mounted: the stylesheet, the script and the flags of the
// language menu (Localizer.Menu).
const MenuAssetsPrefix = "/static/i18n/"

// MenuAssets serves the files of the language menu (revalidated by ETag):
//
//	mux.Handle("GET "+i18n.MenuAssetsPrefix, i18n.MenuAssets)
//	<link rel="stylesheet" href="/static/i18n/lang-menu.css">  (before the page's own stylesheet)
//	<script src="/static/i18n/lang-menu.js" defer></script>
//	{{langMenu .Path (t "Layout.language")}}  ({{langMenu .Path (t "Layout.language") "up"}} at the bottom of a sidebar)
var MenuAssets http.Handler = http.HandlerFunc(serveMenuAsset)

var menuTypes = map[string]string{".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".svg": "image/svg+xml"}

func serveMenuAsset(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, MenuAssetsPrefix)
	ct, ok := menuTypes[path.Ext(name)]
	if !ok || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	data, err := assets.ReadFile("assets/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	sum := sha256.Sum256(data)
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", `"`+hex.EncodeToString(sum[:8])+`"`)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

// langFlags: the flag of a language (assets/flags/<file>.svg); a language without one shows a globe.
var langFlags = map[string]string{"en": "gb", "ru": "ru", "es": "es", "pt": "pt", "kk": "kz"}

// FlagURL is the URL of a language's flag under MenuAssetsPrefix ("" when there is none).
func FlagURL(code string) string {
	if f, ok := langFlags[baseLang(normLang(code))]; ok {
		return MenuAssetsPrefix + "flags/" + f + ".svg"
	}
	return ""
}

const (
	menuGlobe   = `<svg class="lang-globe" width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><path d="M2 12h20M12 2a15.3 15.3 0 0 1 4 10 15.3 15.3 0 0 1-4 10 15.3 15.3 0 0 1-4-10 15.3 15.3 0 0 1 4-10z"/></svg>`
	menuChevron = `<svg class="lang-chevron" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m6 9 6 6 6-6"/></svg>`
	menuCheck   = `<svg class="lang-check" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M20 6 9 17l-5-5"/></svg>`
)

var menuTemplate = template.Must(template.New("menu").Funcs(template.FuncMap{"flag": menuFlag}).Parse(`<details class="lang-menu{{if .Up}} up{{end}}" data-lang-menu>` +
	`<summary title="{{.Label}}: {{.Current.Name}}">{{flag .Current}}<span class="lang-hidden">{{.Label}}: </span><span class="lang-code">{{.Short}}</span>{{.Chevron}}</summary>` +
	`<ul class="lang-list" aria-label="{{.Label}}">{{range .Items}}<li><a href="{{.URL}}" hreflang="{{.Code}}" lang="{{.Code}}"{{if .Current}} aria-current="true"{{end}}>` +
	`{{flag .}}<span class="lang-name">{{.Name}}</span>{{$.Check}}</a></li>{{end}}</ul></details>`))

// menuFlag is the flag of a language of the menu (a globe without one).
func menuFlag(s Switch) template.HTML {
	if u := FlagURL(s.Code); u != "" {
		return template.HTML(`<img class="lang-flag" src="` + template.HTMLEscapeString(u) + `" alt="" width="20" height="15">`)
	}
	return menuGlobe
}

// Menu is the language menu of a page (p: its path without a prefix, as Switches): a button with the
// flag and the code of the page's language opening the list of the languages, each with its flag
// and name, the current one checked. label names it for screen readers ("Language"); "up" opens
// the list upwards (a menu at the bottom of a sidebar). Empty with fewer than two languages. The
// page loads MenuAssets' stylesheet and script.
func (l *Localizer) Menu(p, label string, options ...string) template.HTML {
	items := l.Switches(p)
	if len(items) < 2 {
		return ""
	}
	data := struct {
		Label, Short   string
		Up             bool
		Current        Switch
		Items          []Switch
		Chevron, Check template.HTML
	}{Label: label, Items: items, Chevron: menuChevron, Check: menuCheck}
	for _, s := range items {
		if s.Current {
			data.Current = s
		}
	}
	data.Short = strings.ToUpper(data.Current.Code)
	for _, o := range options {
		data.Up = data.Up || o == "up"
	}
	var b strings.Builder
	if err := menuTemplate.Execute(&b, data); err != nil {
		return ""
	}
	return template.HTML(b.String())
}
