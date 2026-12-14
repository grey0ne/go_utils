package i18n

import (
	"net/http"
	"strings"

	"github.com/grey0ne/go_utils/httpx"
)

// Prefixes is the language in the first segment of the path, like next-intl's
// localePrefix "as-needed": the default language has no prefix ("/topics/x"), the others have
// theirs ("/ru/topics/x"), so every language has its own URLs (search engines, hreflang). Used
// instead of Middleware when a site moves from such a frontend and keeps its URLs:
//
//	mux := http.NewServeMux()               // routes without the prefix: "GET /topics/{slug}"
//	handler := bundle.PrefixMiddleware(i18n.Prefixes{
//		Cookie: i18n.Cookie{Name: "NEXT_LOCALE", Secure: true},
//		Detect: true,
//		Skip:   i18n.SkipPrefixes("/static/", "/health", "/login"),
//	})(mux)
//
//	<a href="{{lpath "/topics/x"}}">           → "/topics/x" in English, "/ru/topics/x" in Russian
//	{{range alternates .Path}}<link rel="alternate" hreflang="{{.Lang}}" href="{{$.Origin}}{{.Path}}">{{end}}
//
// A request:
//   - "/ru/x" (a language of the bundle, not the default): Russian; the prefix is stripped before
//     the routes, so r.URL.Path is "/x" — the path of the page in every language;
//   - "/en/x" (the default language with a prefix): a permanent redirect to "/x" (301, the query
//     kept; not cached by the browser, so the switch's "/en/x" always reaches the server and
//     remembers the choice);
//   - "/x": the default language; with Detect, a redirect to the language chosen explicitly — the
//     cookie, set by a visit of a prefixed page or the switch — when it is another one (307, GET
//     and HEAD only: another method is served in that language). The browser's Accept-Language
//     never redirects: "/x" is the default language's page for search engines (their crawlers send
//     Accept-Language too) and for every first visit; Suggest offers the browser's language instead;
//   - a path of Skip: no prefix, no redirect; the language is the cookie's or the browser's
//     (Resolve), for pages outside the localized site (sign-in, API, files).
//
// The language of every localized page is remembered in the cookie (only when it changes), so a
// visit of "/" after choosing English through "/en" or a link of the switch stays in English.
type Prefixes struct {
	Cookie Cookie
	// Detect redirects a path without a prefix to the language chosen in the cookie (never by
	// Accept-Language). Without it such a path is always the default language.
	Detect bool
	// Skip reports the paths outside the localization (nil: none).
	Skip func(path string) bool
}

// SkipPrefixes is a Skip of the paths starting with one of the prefixes ("/static/", "/api/"), or
// equal to one without its trailing slash ("/health").
func SkipPrefixes(prefixes ...string) func(string) bool {
	return func(p string) bool {
		for _, pre := range prefixes {
			if strings.HasPrefix(p, pre) || p == strings.TrimSuffix(pre, "/") {
				return true
			}
		}
		return false
	}
}

// Split returns the language of a path's prefix and the path without it: "/ru/x" → ("ru", "/x"),
// "/ru" → ("ru", "/"); ("", path) when the first segment is not a language of the bundle. Only the
// exact lower-case code is a prefix ("/RU/x" and "/pt-br/x" for a bundle of "pt" are not).
func (b *Bundle) Split(p string) (lang, rest string) {
	seg, rest, slash := strings.Cut(strings.TrimPrefix(p, "/"), "/")
	if _, ok := b.catalogs[seg]; !ok || seg == "" || !strings.HasPrefix(p, "/") {
		return "", p
	}
	if !slash {
		return seg, "/"
	}
	return seg, "/" + rest
}

// Path is the URL path of a page in a language: "/x" for the default one, "/ru/x" (and "/ru" for
// "/") for the others. p is the path without a prefix; its query, if any, is kept.
func (b *Bundle) Path(lang, p string) string {
	lang = b.Find(lang)
	if lang == "" || lang == b.def {
		return p
	}
	if p == "/" || p == "" {
		return "/" + lang
	}
	if strings.HasPrefix(p, "/?") {
		return "/" + lang + p[1:]
	}
	return "/" + lang + p
}

// SwitchPath is the link of the language switch to a page in a language (PrefixMiddleware): always
// with the language's prefix, the default one's too ("/ru/x"). The prefix remembers the choice in the
// cookie, then a default language's prefix redirects to the canonical path ("/x"). Path("ru", "/x")
// would not do for a switch: with Detect, a path without a prefix follows the remembered language,
// so a visitor who chose another language once could never come back to the default one.
func (b *Bundle) SwitchPath(lang, p string) string {
	lang = b.Find(lang)
	if lang == "" {
		return p
	}
	if p == "/" || p == "" {
		return "/" + lang
	}
	if strings.HasPrefix(p, "/?") {
		return "/" + lang + p[1:]
	}
	return "/" + lang + p
}

// Switch is a language of the switch: its link to the page, whether it is the page's language.
type Switch struct {
	Code, Name, URL string
	Current         bool
}

// Switches lists the languages of the switch for a page (p: its path without a prefix), the
// localizer's language marked Current:
//
//	{{range switches .Path}}<a href="{{.URL}}" hreflang="{{.Code}}" lang="{{.Code}}"{{if .Current}} aria-current="true"{{end}}>{{.Code}}</a>{{end}}
func (l *Localizer) Switches(p string) []Switch {
	if l == nil {
		return nil
	}
	out := make([]Switch, len(l.b.langs))
	for i, code := range l.b.langs {
		out[i] = Switch{Code: code, Name: langName(code), URL: l.b.SwitchPath(code, p), Current: code == l.lang}
	}
	return out
}

// Alternate is a page in one of the languages (for <link rel="alternate" hreflang>).
type Alternate struct {
	Lang string
	Path string
}

// Alternates lists the page in every language, the default first (hreflang "x-default" is the
// default language's path).
func (b *Bundle) Alternates(p string) []Alternate {
	out := make([]Alternate, len(b.langs))
	for i, l := range b.langs {
		out[i] = Alternate{Lang: l, Path: b.Path(l, p)}
	}
	return out
}

// Path is the path of a page in the localizer's language (Bundle.Path).
func (l *Localizer) Path(p string) string {
	if l == nil {
		return p
	}
	return l.b.Path(l.lang, p)
}

// PrefixMiddleware is the Middleware of a site with the language in the path (see Prefixes).
func (b *Bundle) PrefixMiddleware(pre Prefixes) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if pre.Skip != nil && pre.Skip(r.URL.Path) {
				b.serve(w, r, next, b.Resolve(r, pre.Cookie), true)
				return
			}
			lang, rest := b.Split(r.URL.Path)
			switch {
			case lang == b.def:
				// The default language chosen explicitly (the switch's "/en/x"): remembered even
				// without a cookie, so Suggest stops offering another.
				b.choose(w, r, pre.Cookie, lang)
				redirect(w, r, rest, http.StatusMovedPermanently)
				return
			case lang != "":
				b.remember(w, r, pre.Cookie, lang)
				b.serve(w, stripPrefix(r, lang, rest), next, lang, false)
				return
			}
			lang = b.def
			if pre.Detect {
				w.Header().Add("Vary", "Cookie")
				chosen := b.chosen(r, pre.Cookie)
				if chosen != "" && chosen != b.def && r.Method != http.MethodGet && r.Method != http.MethodHead {
					// A form posted to a path without a prefix: answered, never redirected.
					b.serve(w, r, next, chosen, false)
					return
				}
				if chosen != "" && chosen != b.def {
					redirect(w, r, b.Path(chosen, r.URL.Path), http.StatusTemporaryRedirect)
					return
				}
			}
			b.remember(w, r, pre.Cookie, lang)
			b.serve(w, r, next, lang, false)
		})
	}
}

// chosen is the language of the cookie ("" without one of the bundle).
func (b *Bundle) chosen(r *http.Request, c Cookie) string {
	if ck, err := r.Cookie(c.name()); err == nil {
		return b.Find(ck.Value)
	}
	return ""
}

// Suggest is the browser's language (Accept-Language) for a page of PrefixMiddleware in lang, when
// the visitor has not chosen one (no cookie) and the browser prefers another language of the bundle:
// a hint like "Эта страница есть на русском" linking SwitchPath(suggested, path). "" otherwise. The
// page then depends on Accept-Language: its handler adds "Vary: Accept-Language".
func (b *Bundle) Suggest(r *http.Request, c Cookie, lang string) string {
	if b.chosen(r, c) != "" {
		return ""
	}
	if pref := b.Match(r.Header.Get("Accept-Language")); pref != "" && pref != b.Find(lang) {
		return pref
	}
	return ""
}

func (b *Bundle) serve(w http.ResponseWriter, r *http.Request, next http.Handler, lang string, negotiated bool) {
	l := b.Localizer(lang)
	h := w.Header()
	h.Set("Content-Language", l.lang)
	if negotiated {
		h.Add("Vary", "Accept-Language")
		h.Add("Vary", "Cookie")
	}
	next.ServeHTTP(w, r.WithContext(WithLocalizer(r.Context(), l)))
}

// choose sets the cookie to lang unless it holds it already.
func (b *Bundle) choose(w http.ResponseWriter, r *http.Request, c Cookie, lang string) {
	if b.chosen(r, c) != lang {
		b.setCookie(w, c, lang)
	}
}

// remember sets the cookie to the language of the page when it holds another one; a request with
// no cookie and the default language gets none (no Set-Cookie on most anonymous pages).
func (b *Bundle) remember(w http.ResponseWriter, r *http.Request, c Cookie, lang string) {
	cur := ""
	if ck, err := r.Cookie(c.name()); err == nil {
		cur = b.Find(ck.Value)
	}
	if cur == lang || (cur == "" && lang == b.def) {
		return
	}
	b.setCookie(w, c, lang)
}

func (b *Bundle) setCookie(w http.ResponseWriter, c Cookie, lang string) {
	http.SetCookie(w, &http.Cookie{Name: c.name(), Value: lang, Path: "/", Domain: c.Domain, MaxAge: 365 * 24 * 3600,
		HttpOnly: true, Secure: c.Secure, SameSite: http.SameSiteLaxMode})
}

// redirect answers with a redirect to p (the query kept), never stored by the browser: the redirects
// depend on the cookie, or set it (a cached "/en/x" → "/x" would skip remembering the choice).
func redirect(w http.ResponseWriter, r *http.Request, p string, code int) {
	if r.URL.RawQuery != "" {
		p += "?" + r.URL.RawQuery
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, httpx.LocalPath(p, "/"), code)
}

// stripPrefix is r with "/<lang>" taken off its path (like http.StripPrefix, RawPath included).
func stripPrefix(r *http.Request, lang, rest string) *http.Request {
	r2 := new(http.Request)
	*r2 = *r
	u := *r.URL
	r2.URL = &u
	r2.URL.Path = rest
	if r.URL.RawPath != "" {
		raw := strings.TrimPrefix(r.URL.RawPath, "/"+lang)
		if raw == "" {
			raw = "/"
		}
		r2.URL.RawPath = raw
	}
	return r2
}
