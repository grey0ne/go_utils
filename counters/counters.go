// Package counters adds the visit counters of production (Yandex Metrica, Google Analytics) to the
// htmx pages: the script that loads them (no inline scripts: the CSP; asynchronous, after the page's
// load event, so a counter that does not answer delays nothing), its tag, and the sources
// the counters need in the page's Content-Security-Policy. One list for every project, so a host
// a counter starts to use is added once.
//
//	c := counters.FromEnv()                        // YANDEX_METRICA_ID, GOOGLE_ANALYTICS_ID (production only)
//	mux.Handle("GET /static/counters.js", counters.JS)
//	csp := httpx.CSP{…}.With(c.CSP()).String()
//	{{.Counters.Tag "/static/counters.js"}}       // in <head>; nothing without counters
package counters

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/grey0ne/go_utils/env"
	"github.com/grey0ne/go_utils/httpx"
)

//go:embed counters.js
var script []byte

// Config holds the counters' ids; an empty id is no counter.
type Config struct {
	YandexMetrica   string // the counter's number
	GoogleAnalytics string // the measurement id, G-…
}

// FromEnv reads YANDEX_METRICA_ID and GOOGLE_ANALYTICS_ID. Call it for production only: dev pages
// must not count their visits.
func FromEnv() Config {
	return Config{YandexMetrica: env.String("YANDEX_METRICA_ID", ""), GoogleAnalytics: env.String("GOOGLE_ANALYTICS_ID", "")}
}

// Enabled reports whether any counter is configured.
func (c Config) Enabled() bool { return c.YandexMetrica != "" || c.GoogleAnalytics != "" }

// The counters' hosts by CSP directive. Yandex Metrica: the tag (mc.yandex.ru, its parts on
// yastatic.net), the hits (mc.yandex.ru / .com), its pixels (yandex.ru; its cookie matching with
// Google, yandex.ru/an/mapuid/googledctssp/, redirects to cm.g.doubleclick.net), the frames of the
// webvisor and the click map. Google Analytics 4 (Google's CSP guide, with Google signals): the
// tag on googletagmanager.com, the hits on google-analytics.com, analytics.google.com (also without
// a subdomain: "*." does not match it) and www.google.com; Google signals' hits on
// stats.g.doubleclick.net and the ga-audiences pixel on the visitor's country's www.google.<tld>.
// A TLD takes no wildcard: googleTLDs are the countries seen in the CSP reports, add new ones.
var (
	yandex = map[string]string{
		"script":  "https://mc.yandex.ru https://yastatic.net",
		"connect": "https://mc.yandex.ru https://mc.yandex.com",
		"img":     "https://mc.yandex.ru https://mc.yandex.com https://yandex.ru https://cm.g.doubleclick.net",
		"frame":   "blob: https://mc.yandex.ru https://mc.yandex.com",
	}
	google = map[string]string{
		"script":  "https://*.googletagmanager.com",
		"connect": "https://*.google-analytics.com https://analytics.google.com https://*.analytics.google.com https://*.googletagmanager.com https://*.g.doubleclick.net https://www.google.com" + googleTLDs,
		"img":     "https://*.google-analytics.com https://*.googletagmanager.com https://*.g.doubleclick.net https://www.google.com" + googleTLDs,
	}
	googleTLDs = " https://www.google.ru https://www.google.com.ua https://www.google.de"
)

func (c Config) sources(directive string) string {
	var b strings.Builder
	if c.YandexMetrica != "" && yandex[directive] != "" {
		b.WriteString(" " + yandex[directive])
	}
	if c.GoogleAnalytics != "" && google[directive] != "" {
		b.WriteString(" " + google[directive])
	}
	return b.String()
}

// ScriptSrc, ConnectSrc, ImgSrc and FrameSrc are the sources to append to those directives, each
// with a leading space ("" without counters).
func (c Config) ScriptSrc() string  { return c.sources("script") }
func (c Config) ConnectSrc() string { return c.sources("connect") }
func (c Config) ImgSrc() string     { return c.sources("img") }
func (c Config) FrameSrc() string   { return c.sources("frame") }

// CSP is what the counters need in a page's policy (httpx.CSP.With): nothing without counters.
func (c Config) CSP() httpx.CSP {
	f := func(s string) []string { return strings.Fields(s) }
	return httpx.CSP{Script: f(c.ScriptSrc()), Connect: f(c.ConnectSrc()), Img: f(c.ImgSrc()), Frame: f(c.FrameSrc())}
}

// FrameSrcDirective is the whole frame-src directive ("; frame-src …") when the counters need
// frames, "" otherwise (a page without frame-src falls back to its default-src).
func (c Config) FrameSrcDirective() string {
	if f := c.FrameSrc(); f != "" {
		return "; frame-src" + f
	}
	return ""
}

// Tag is the script's tag for <head> (src: where JS is mounted, with a version query if the page
// busts caches); empty without counters.
func (c Config) Tag(src string) template.HTML {
	if !c.Enabled() {
		return ""
	}
	t := `<script src="` + template.HTMLEscapeString(src) + `"`
	if c.YandexMetrica != "" {
		t += ` data-ym="` + template.HTMLEscapeString(c.YandexMetrica) + `"`
	}
	if c.GoogleAnalytics != "" {
		t += ` data-ga="` + template.HTMLEscapeString(c.GoogleAnalytics) + `"`
	}
	return template.HTML(t + ` async></script>`)
}

// JS serves the script that starts the counters of its tag's data-ym / data-ga. It revalidates by
// ETag.
var JS http.Handler = func() http.Handler {
	sum := sha256.Sum256(script)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "text/javascript; charset=utf-8")
		h.Set("Cache-Control", "no-cache")
		h.Set("ETag", etag)
		http.ServeContent(w, r, "counters.js", time.Time{}, bytes.NewReader(script))
	})
}()
