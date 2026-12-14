package i18n

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func threeLangs(t *testing.T) *Bundle {
	t.Helper()
	b, err := Load(Options{Default: "en"}, mapFS(map[string]string{
		"en.json": `{"Hi": "Hello"}`, "ru.json": `{"Hi": "Привет"}`, "es.json": `{"Hi": "Hola"}`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSplitAndPath(t *testing.T) {
	b := threeLangs(t)
	for _, c := range []struct{ in, lang, rest string }{
		{"/ru/topics/x", "ru", "/topics/x"},
		{"/ru", "ru", "/"},
		{"/ru/", "ru", "/"},
		{"/en/x", "en", "/x"},
		{"/x", "", "/x"},
		{"/", "", "/"},
		{"/RU/x", "", "/RU/x"},
		{"/rus/x", "", "/rus/x"},
		{"/de/x", "", "/de/x"},
		{"", "", ""},
	} {
		if lang, rest := b.Split(c.in); lang != c.lang || rest != c.rest {
			t.Errorf("Split(%q) = %q, %q; want %q, %q", c.in, lang, rest, c.lang, c.rest)
		}
	}
	for _, c := range []struct{ lang, in, want string }{
		{"en", "/topics/x", "/topics/x"},
		{"ru", "/topics/x", "/ru/topics/x"},
		{"ru", "/", "/ru"},
		{"ru", "/?page=2", "/ru?page=2"},
		{"es", "/x?a=1", "/es/x?a=1"},
		{"de", "/x", "/x"}, // not in the bundle: the default
	} {
		if got := b.Path(c.lang, c.in); got != c.want {
			t.Errorf("Path(%q, %q) = %q, want %q", c.lang, c.in, got, c.want)
		}
	}
	alts := b.Alternates("/topics/x")
	got := []string{}
	for _, a := range alts {
		got = append(got, a.Lang+"="+a.Path)
	}
	if strings.Join(got, " ") != "en=/topics/x es=/es/topics/x ru=/ru/topics/x" {
		t.Errorf("Alternates = %v", got)
	}
}

type seen struct {
	path, lang string
}

func prefixServer(t *testing.T, pre Prefixes) (http.Handler, *seen) {
	t.Helper()
	b := threeLangs(t)
	s := &seen{}
	h := b.PrefixMiddleware(pre)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.path, s.lang = r.URL.Path, FromContext(r.Context()).Lang()
		w.Write([]byte(T(r.Context(), "Hi")))
	}))
	return h, s
}

func do(h http.Handler, method, target string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Add(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func setCookie(w *httptest.ResponseRecorder) string {
	for _, c := range w.Result().Cookies() {
		if c.Name == "NEXT_LOCALE" {
			if c.MaxAge < 0 {
				return "deleted"
			}
			return c.Value
		}
	}
	return ""
}

func TestPrefixMiddleware(t *testing.T) {
	cookie := Cookie{Name: "NEXT_LOCALE"}
	h, s := prefixServer(t, Prefixes{Cookie: cookie, Detect: true, Skip: SkipPrefixes("/static/", "/health")})

	// A prefixed page: the prefix stripped before the routes, the language remembered.
	w := do(h, "GET", "/ru/topics/x?a=1")
	if w.Code != 200 || s.path != "/topics/x" || s.lang != "ru" || w.Body.String() != "Привет" {
		t.Fatalf("/ru/topics/x: %d %q %q %q", w.Code, s.path, s.lang, w.Body)
	}
	if setCookie(w) != "ru" || w.Header().Get("Content-Language") != "ru" {
		t.Errorf("/ru: cookie %q, Content-Language %q", setCookie(w), w.Header().Get("Content-Language"))
	}
	// …and not set again when the cookie already says so.
	if w := do(h, "GET", "/ru", "Cookie", "NEXT_LOCALE=ru"); setCookie(w) != "" || s.path != "/" {
		t.Errorf("/ru with the cookie: Set-Cookie %q, path %q", setCookie(w), s.path)
	}

	// The default language with a prefix: a redirect without it, the query kept, English remembered.
	w = do(h, "GET", "/en/topics/x?a=1", "Cookie", "NEXT_LOCALE=ru")
	if w.Code != http.StatusTemporaryRedirect || w.Header().Get("Location") != "/topics/x?a=1" || setCookie(w) != "en" {
		t.Errorf("/en/topics/x: %d %q cookie %q", w.Code, w.Header().Get("Location"), setCookie(w))
	}
	if w := do(h, "GET", "/en"); w.Code != http.StatusTemporaryRedirect || w.Header().Get("Location") != "/" {
		t.Errorf("/en: %d %q", w.Code, w.Header().Get("Location"))
	}

	// No prefix: the browser's language decides (Detect)…
	w = do(h, "GET", "/topics/x?a=1", "Accept-Language", "ru-RU,ru;q=0.9,en;q=0.8")
	if w.Code != http.StatusTemporaryRedirect || w.Header().Get("Location") != "/ru/topics/x?a=1" {
		t.Errorf("Russian browser on /topics/x: %d %q", w.Code, w.Header().Get("Location"))
	}
	if w := do(h, "GET", "/", "Accept-Language", "es"); w.Header().Get("Location") != "/es" {
		t.Errorf("Spanish browser on /: %q", w.Header().Get("Location"))
	}
	// …unless the cookie chose English (a visit of /en or the switch).
	w = do(h, "GET", "/topics/x", "Accept-Language", "ru", "Cookie", "NEXT_LOCALE=en")
	if w.Code != 200 || s.lang != "en" || setCookie(w) != "" {
		t.Errorf("English cookie, Russian browser: %d %q cookie %q", w.Code, s.lang, setCookie(w))
	}
	// The cookie wins over the browser.
	if w := do(h, "GET", "/x", "Accept-Language", "en", "Cookie", "NEXT_LOCALE=es"); w.Header().Get("Location") != "/es/x" {
		t.Errorf("Spanish cookie: %q", w.Header().Get("Location"))
	}
	// A browser of another language: the default, no cookie set.
	w = do(h, "GET", "/x", "Accept-Language", "de")
	if w.Code != 200 || s.lang != "en" || setCookie(w) != "" || !strings.Contains(strings.Join(w.Header().Values("Vary"), ","), "Accept-Language") {
		t.Errorf("German browser: %d %q cookie %q vary %v", w.Code, s.lang, setCookie(w), w.Header().Values("Vary"))
	}
	// A form posted without a prefix is answered in the preferred language, never redirected.
	if w := do(h, "POST", "/vote", "Accept-Language", "ru"); w.Code != 200 || s.lang != "ru" || s.path != "/vote" {
		t.Errorf("POST /vote: %d %q %q", w.Code, s.lang, s.path)
	}

	// Skipped paths: untouched, the language negotiated, no cookie.
	w = do(h, "GET", "/static/app.css", "Accept-Language", "ru")
	if w.Code != 200 || s.path != "/static/app.css" || s.lang != "ru" || setCookie(w) != "" {
		t.Errorf("/static: %d %q %q cookie %q", w.Code, s.path, s.lang, setCookie(w))
	}
	if w := do(h, "GET", "/health", "Accept-Language", "ru"); w.Code != 200 || s.path != "/health" {
		t.Errorf("/health: %d %q", w.Code, s.path)
	}

	// Not a language: an ordinary path.
	if w := do(h, "GET", "/rus/x"); w.Code != 200 || s.path != "/rus/x" || s.lang != "en" {
		t.Errorf("/rus/x: %d %q %q", w.Code, s.path, s.lang)
	}
	// Never an open redirect.
	if w := do(h, "GET", "/en//evil.example/x"); w.Header().Get("Location") != "/" {
		t.Errorf("/en//evil.example: %q", w.Header().Get("Location"))
	}
}

func TestPrefixWithoutDetect(t *testing.T) {
	h, s := prefixServer(t, Prefixes{Cookie: Cookie{Name: "NEXT_LOCALE"}})
	if w := do(h, "GET", "/x", "Accept-Language", "ru", "Cookie", "NEXT_LOCALE=ru"); w.Code != 200 || s.lang != "en" || setCookie(w) != "en" {
		t.Errorf("no Detect: %d %q cookie %q", w.Code, s.lang, setCookie(w))
	}
	if w := do(h, "GET", "/ru/x"); w.Code != 200 || s.lang != "ru" {
		t.Errorf("no Detect, /ru/x: %d %q", w.Code, s.lang)
	}
}

func TestPrefixEscapedPath(t *testing.T) {
	b := threeLangs(t)
	mux := http.NewServeMux()
	var slug string
	mux.HandleFunc("GET /topics/{slug}", func(w http.ResponseWriter, r *http.Request) { slug = r.PathValue("slug") })
	h := b.PrefixMiddleware(Prefixes{})(mux)
	if w := do(h, "GET", "/ru/topics/a%2Fb"); w.Code != 200 || slug != "a/b" {
		t.Errorf("escaped: %d %q", w.Code, slug)
	}
}

func TestPathFuncs(t *testing.T) {
	b := threeLangs(t)
	f := b.Localizer("ru").Funcs()
	if got := f["lpath"].(func(string) string)("/x"); got != "/ru/x" {
		t.Errorf("lpath = %q", got)
	}
	var nilL *Localizer
	if nilL.Path("/x") != "/x" {
		t.Error("nil localizer path")
	}
}

func TestSwitchPath(t *testing.T) {
	b := threeLangs(t)
	for _, c := range []struct{ lang, p, want string }{
		{"en", "/x", "/en/x"}, {"en", "/", "/en"}, {"ru", "/x?a=1", "/ru/x?a=1"}, {"ru", "/?a=1", "/ru?a=1"}, {"xx", "/x", "/x"},
	} {
		if got := b.SwitchPath(c.lang, c.p); got != c.want {
			t.Errorf("SwitchPath(%q, %q) = %q, want %q", c.lang, c.p, got, c.want)
		}
	}
	sw := b.Localizer("ru").Switches("/x")
	if len(sw) != 3 || sw[0].Code != "en" || sw[0].URL != "/en/x" || sw[0].Current || !sw[2].Current || sw[2].Name != "Русский" {
		t.Errorf("Switches = %+v", sw)
	}

	// The whole round: a visitor who chose Russian follows the switch back to the default language.
	cookie := Cookie{Name: "NEXT_LOCALE"}
	h, _ := prefixServer(t, Prefixes{Cookie: cookie, Detect: true})
	w := do(h, "GET", sw[0].URL, "Cookie", "NEXT_LOCALE=ru", "Accept-Language", "ru")
	if w.Code != http.StatusTemporaryRedirect || w.Header().Get("Location") != "/x" || setCookie(w) != "en" {
		t.Fatalf("switch to en: %d %q cookie %q", w.Code, w.Header().Get("Location"), setCookie(w))
	}
	if w := do(h, "GET", "/x", "Cookie", "NEXT_LOCALE=en", "Accept-Language", "ru"); w.Code != 200 {
		t.Errorf("/x after the switch: %d %q", w.Code, w.Header().Get("Location"))
	}
}
