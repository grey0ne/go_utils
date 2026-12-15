package i18n

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMenu(t *testing.T) {
	b := threeLangs(t)
	m := string(b.Localizer("ru").Menu("/x", "Язык"))
	for _, want := range []string{
		`<details class="lang-menu" data-lang-menu>`,
		`<summary title="Язык: Русский"><img class="lang-flag" src="/static/i18n/flags/ru.svg"`,
		// The accessible name holds the visible code (axe: label-content-name-mismatch).
		`<span class="lang-hidden">Язык: </span><span class="lang-code">RU</span>`,
		`<a href="/en/x" hreflang="en" lang="en"><img class="lang-flag" src="/static/i18n/flags/gb.svg" alt="" width="20" height="15"><span class="lang-name">English</span>`,
		`<a href="/ru/x" hreflang="ru" lang="ru" aria-current="true">`,
		`flags/es.svg`,
	} {
		if !strings.Contains(m, want) {
			t.Errorf("menu without %q:\n%s", want, m)
		}
	}
	if up := string(b.Localizer("en").Menu("/", "Language", "up")); !strings.Contains(up, `class="lang-menu up"`) || !strings.Contains(up, `href="/ru"`) {
		t.Errorf("menu up: %s", up)
	}
	// In a page's template, with the label escaped.
	tpl := template.Must(template.New("p").Funcs(b.Localizer("en").Funcs()).Parse(`{{langMenu "/x" "<Lang>"}}`))
	var out strings.Builder
	if err := tpl.Execute(&out, nil); err != nil || !strings.Contains(out.String(), `<span class="lang-hidden">&lt;Lang&gt;: </span>`) {
		t.Errorf("template: %v %s", err, out.String())
	}
	// One language: no menu. A language without a flag: a globe.
	one, err := Load(Options{Default: "en"}, mapFS(map[string]string{"en.json": `{}`}))
	if err != nil {
		t.Fatal(err)
	}
	if m := one.Localizer("en").Menu("/", "Language"); m != "" {
		t.Errorf("one language: %s", m)
	}
	if FlagURL("de") != "" || FlagURL("kk") != "/static/i18n/flags/kz.svg" || FlagURL("pt-BR") != "/static/i18n/flags/pt.svg" {
		t.Error("FlagURL")
	}
}

func TestMenuAssets(t *testing.T) {
	for path, ct := range map[string]string{"lang-menu.css": "text/css", "lang-menu.js": "text/javascript", "flags/gb.svg": "image/svg+xml",
		"flags/ru.svg": "image/svg+xml", "flags/es.svg": "image/svg+xml", "flags/pt.svg": "image/svg+xml", "flags/kz.svg": "image/svg+xml"} {
		w := httptest.NewRecorder()
		MenuAssets.ServeHTTP(w, httptest.NewRequest("GET", MenuAssetsPrefix+path, nil))
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), ct) || w.Header().Get("ETag") == "" {
			t.Errorf("%s: %d %q", path, w.Code, w.Header().Get("Content-Type"))
		}
	}
	for _, path := range []string{"flags/xx.svg", "../switch.go", "switch.go", "flags/"} {
		w := httptest.NewRecorder()
		MenuAssets.ServeHTTP(w, httptest.NewRequest("GET", MenuAssetsPrefix+path, nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}
