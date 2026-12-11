package i18n

import (
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/grey0ne/go_utils/httpx"
)

// Cookie is where the chosen language is kept.
type Cookie struct {
	Name   string // default "lang"
	Domain string // e.g. "grey.one" to share the choice between the projects; empty: this host only
	Secure bool   // true in production (https)
}

func (c Cookie) name() string {
	if c.Name == "" {
		return "lang"
	}
	return c.Name
}

// Match picks the language for an Accept-Language header ("ru-RU,ru;q=0.9,en;q=0.8"): the first
// one the bundle has by quality, "" if none.
func (b *Bundle) Match(acceptLanguage string) string {
	type tag struct {
		lang string
		q    float64
	}
	var tags []tag
	for _, part := range strings.Split(acceptLanguage, ",") {
		fields := strings.Split(part, ";")
		t := tag{lang: strings.TrimSpace(fields[0]), q: 1}
		for _, p := range fields[1:] {
			if v, ok := strings.CutPrefix(strings.TrimSpace(p), "q="); ok {
				if q, err := strconv.ParseFloat(v, 64); err == nil {
					t.q = q
				}
			}
		}
		if t.lang != "" && t.lang != "*" && t.q > 0 {
			tags = append(tags, t)
		}
	}
	sort.SliceStable(tags, func(i, j int) bool { return tags[i].q > tags[j].q })
	for _, t := range tags {
		if l := b.Find(t.lang); l != "" {
			return l
		}
	}
	return ""
}

// Resolve returns the language of a request: the cookie, else Accept-Language, else the default.
func (b *Bundle) Resolve(r *http.Request, c Cookie) string {
	if ck, err := r.Cookie(c.name()); err == nil {
		if l := b.Find(ck.Value); l != "" {
			return l
		}
	}
	if l := b.Match(r.Header.Get("Accept-Language")); l != "" {
		return l
	}
	return b.def
}

// Middleware puts the localizer of the request's language into its context (FromContext, T) and
// sets Content-Language and Vary (the page depends on the cookie and Accept-Language).
func (b *Bundle) Middleware(c Cookie) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			l := b.Localizer(b.Resolve(r, c))
			h := w.Header()
			h.Set("Content-Language", l.lang)
			h.Add("Vary", "Accept-Language")
			h.Add("Vary", "Cookie")
			next.ServeHTTP(w, r.WithContext(WithLocalizer(r.Context(), l)))
		})
	}
}

// SwitchHandler handles the language switch: POST with the form fields lang (a code of the bundle,
// or "" to follow the browser again) and next (a local path, default "/"). It sets the cookie and
// redirects to next; an htmx request gets HX-Redirect (a full reload: the whole page changes
// language). Mount it behind http.CrossOriginProtection like the other forms:
//
//	r.Post("/lang", bundle.SwitchHandler(cookie))
//
//	<form method="post" action="/lang"><input type="hidden" name="next" value="…">
//	  <select name="lang" hx-post="/lang" hx-trigger="change" hx-include="closest form">…</select></form>
func (b *Bundle) SwitchHandler(c Cookie) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		lang := r.PostFormValue("lang")
		ck := &http.Cookie{Name: c.name(), Path: "/", Domain: c.Domain, HttpOnly: true, Secure: c.Secure, SameSite: http.SameSiteLaxMode}
		if lang == "" {
			ck.MaxAge = -1
		} else {
			if lang = b.Find(lang); lang == "" {
				http.Error(w, "unknown language", http.StatusBadRequest)
				return
			}
			ck.Value = lang
			ck.MaxAge = 365 * 24 * 3600
		}
		http.SetCookie(w, ck)
		next := httpx.LocalPath(r.PostFormValue("next"), "/")
		if httpx.IsHTMX(r) {
			w.Header().Set("HX-Redirect", next)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Redirect(w, r, next, http.StatusSeeOther)
	})
}
