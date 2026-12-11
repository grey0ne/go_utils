package i18n

import (
	"html/template"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
)

func mapFS(files map[string]string) fs.FS {
	m := fstest.MapFS{}
	for k, v := range files {
		m[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return m
}

var catalogs = map[string]string{
	"en.json": `{
		"Login": {"title": "Sign in", "signInTo": "Sign in to {name}", "consent": "Agree to the <a href=\"/terms\">terms</a>, {name}"},
		"Files": {"count": "{count, plural, =0 {No files} one {# file} other {# files}}"},
		"Role": "{role, select, admin {Administrator} other {User}}",
		"Quote": "It's '{literal}' and ''{name}''",
		"OnlyEn": "Only English"
	}`,
	"ru.json": `{
		"Login": {"title": "Вход", "signInTo": "Вход в {name}", "consent": "Примите <a href=\"/terms\">условия</a>, {name}"},
		"Files": {"count": "{count, plural, =0 {Нет файлов} one {# файл} few {# файла} many {# файлов} other {# файла}}"},
		"Role": "{role, select, admin {Администратор} other {Пользователь}}",
		"Quote": "Это '{literal}' и ''{name}''"
	}`,
}

func load(t *testing.T, sources ...map[string]string) *Bundle {
	t.Helper()
	var fss []fs.FS
	for _, s := range sources {
		fss = append(fss, mapFS(s))
	}
	b, err := Load(Options{Default: "en"}, fss...)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestTranslate(t *testing.T) {
	b := load(t, catalogs)
	en, ru := b.Localizer("en"), b.Localizer("ru-RU")
	for _, c := range []struct{ got, want string }{
		{en.T("Login.title"), "Sign in"},
		{ru.T("Login.title"), "Вход"},
		{ru.T("Login.signInTo", "name", "Money"), "Вход в Money"},
		{ru.T("Login.signInTo", map[string]any{"name": "Money"}), "Вход в Money"},
		{ru.T("Login.signInTo"), "Вход в {name}"},
		{ru.T("OnlyEn"), "Only English"},
		{ru.T("No.such"), "No.such"},
		{en.T("Files.count", "count", 0), "No files"},
		{en.T("Files.count", "count", 1), "1 file"},
		{en.T("Files.count", "count", 2), "2 files"},
		{ru.T("Files.count", "count", 1), "1 файл"},
		{ru.T("Files.count", "count", 3), "3 файла"},
		{ru.T("Files.count", "count", 5), "5 файлов"},
		{ru.T("Files.count", "count", 11), "11 файлов"},
		{ru.T("Files.count", "count", 21), "21 файл"},
		{ru.T("Files.count", "count", 112), "112 файлов"},
		{ru.T("Files.count", "count", int64(1.5e3)), "1500 файлов"},
		{ru.T("Files.count", "count", 1.5), "1.5 файла"},
		{ru.T("Role", "role", "admin"), "Администратор"},
		{ru.T("Role", "role", "guest"), "Пользователь"},
		{en.T("Quote", "name", "x"), "It's {literal} and 'x'"},
		{b.Localizer("de").T("Login.title"), "Sign in"},
		{(*Localizer)(nil).T("Login.title"), "Login.title"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
	if got := ru.HTML("Login.consent", "name", "<b>"); got != `Примите <a href="/terms">условия</a>, &lt;b&gt;` {
		t.Errorf("HTML: %q", got)
	}
}

func TestOverrideAndLangs(t *testing.T) {
	b := load(t, catalogs, map[string]string{"ru.json": `{"Login": {"title": "Войти"}}`, "uk.json": `{}`})
	if got := b.Localizer("ru").T("Login.title"); got != "Войти" {
		t.Errorf("override: %q", got)
	}
	if got := b.Localizer("ru").T("Login.signInTo", "name", "X"); got != "Вход в X" {
		t.Errorf("kept: %q", got)
	}
	langs := b.Langs()
	if len(langs) != 3 || langs[0] != (Lang{"en", "English"}) || langs[1] != (Lang{"ru", "Русский"}) || langs[2].Code != "uk" {
		t.Errorf("langs: %v", langs)
	}
}

func TestLoadErrors(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"no default":   {"ru.json": `{}`},
		"bad json":     {"en.json": `{`},
		"number value": {"en.json": `{"a": 1}`},
		"unclosed":     {"en.json": `{"a": "Hi {name"}`},
		"no other":     {"en.json": `{"a": "{n, plural, one {x}}"}`},
		"bad category": {"en.json": `{"a": "{n, plural, single {x} other {y}}"}`},
		"bad type":     {"en.json": `{"a": "{n, number}"}`},
		"stray brace":  {"en.json": `{"a": "a } b"}`},
		"unterminated": {"en.json": `{"a": "'{ b"}`},
	} {
		if _, err := Load(Options{Default: "en"}, mapFS(files)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestCheck(t *testing.T) {
	if err := load(t, map[string]string{"en.json": catalogs["en.json"], "ru.json": strings.Replace(catalogs["ru.json"], `"Quote"`, `"OnlyEn": "Только", "Quote"`, 1)}).Check(); err != nil {
		t.Errorf("complete: %v", err)
	}
	err := load(t, catalogs, map[string]string{"ru.json": `{
		"Extra": "x",
		"Login": {"signInTo": "Вход в {app}"},
		"Files": {"count": "{count, plural, one {# файл} other {# файлов}}"}
	}`}).Check()
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"ru: Extra: not in en", "ru: Login.signInTo: arguments [app]", `ru: Files.count: plural {count} has no "few" case`, "ru: OnlyEn: not translated"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("no %q in\n%v", want, err)
		}
	}
}

func TestOnMissing(t *testing.T) {
	var missing []string
	b, err := Load(Options{Default: "en", OnMissing: func(lang, key string) { missing = append(missing, lang+":"+key) }}, mapFS(catalogs))
	if err != nil {
		t.Fatal(err)
	}
	b.Localizer("ru").T("Typo")
	if len(missing) != 1 || missing[0] != "ru:Typo" {
		t.Errorf("missing: %v", missing)
	}
}

func TestTemplates(t *testing.T) {
	b := load(t, catalogs)
	pages, err := PerLang(b, func(l *Localizer) (*template.Template, error) {
		return template.New("p").Funcs(l.Funcs()).Parse(`<html lang="{{lang}}">{{t "Login.signInTo" "name" .}}|{{thtml "Login.consent" "name" .}}|{{range langs}}{{.Name}};{{end}}`)
	})
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	if err := pages["ru"].Execute(&sb, "<x>"); err != nil {
		t.Fatal(err)
	}
	want := `<html lang="ru">Вход в &lt;x&gt;|Примите <a href="/terms">условия</a>, &lt;x&gt;|English;Русский;`
	if sb.String() != want {
		t.Errorf("got  %s\nwant %s", sb.String(), want)
	}
}

func TestMatch(t *testing.T) {
	b := load(t, catalogs)
	for in, want := range map[string]string{
		"": "", "ru-RU,ru;q=0.9,en;q=0.8": "ru", "de-DE,de;q=0.9,en;q=0.5,ru;q=0.7": "ru",
		"de, *": "", "en-GB": "en", "ru;q=0, en;q=0.1": "en", "RU": "ru", "fr;q=x, ru": "ru",
	} {
		if got := b.Match(in); got != want {
			t.Errorf("Match(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMiddleware(t *testing.T) {
	b := load(t, catalogs)
	c := Cookie{Name: "lang"}
	h := b.Middleware(c)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(T(r.Context(), "Login.title")))
	}))
	for _, tc := range []struct {
		cookie, accept, want string
	}{
		{"", "", "Sign in"},
		{"", "ru-RU,ru;q=0.9", "Вход"},
		{"en", "ru", "Sign in"},
		{"ru", "en", "Вход"},
		{"xx", "ru", "Вход"},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		if tc.cookie != "" {
			req.AddCookie(&http.Cookie{Name: "lang", Value: tc.cookie})
		}
		req.Header.Set("Accept-Language", tc.accept)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Body.String() != tc.want {
			t.Errorf("cookie %q accept %q: %q", tc.cookie, tc.accept, rec.Body.String())
		}
		if v := rec.Header().Values("Vary"); len(v) != 2 {
			t.Errorf("Vary: %v", v)
		}
	}
}

func TestSwitch(t *testing.T) {
	b := load(t, catalogs)
	h := b.SwitchHandler(Cookie{Secure: true, Domain: "grey.one"})
	post := func(form url.Values, htmx bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/lang", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if htmx {
			req.Header.Set("HX-Request", "true")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	rec := post(url.Values{"lang": {"ru"}, "next": {"/account?x=1"}}, false)
	ck := rec.Result().Cookies()
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/account?x=1" || len(ck) != 1 ||
		ck[0].Name != "lang" || ck[0].Value != "ru" || !ck[0].Secure || !ck[0].HttpOnly || ck[0].Domain != "grey.one" || ck[0].MaxAge <= 0 {
		t.Fatalf("switch: %d %v %v", rec.Code, rec.Header(), ck)
	}
	rec = post(url.Values{"lang": {"ru"}, "next": {"https://evil.example"}}, true)
	if rec.Code != http.StatusNoContent || rec.Header().Get("HX-Redirect") != "/" {
		t.Fatalf("htmx: %d %v", rec.Code, rec.Header())
	}
	rec = post(url.Values{"lang": {""}}, false)
	if ck := rec.Result().Cookies(); len(ck) != 1 || ck[0].MaxAge >= 0 {
		t.Fatalf("reset: %v", ck)
	}
	if rec = post(url.Values{"lang": {"xx"}}, false); rec.Code != http.StatusBadRequest || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("unknown: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/lang?lang=ru", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", rec.Code)
	}
}
