package tokenpage_test

import (
	"context"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/grey0ne/go_utils/apitoken"
	"github.com/grey0ne/go_utils/dbtest"
	"github.com/grey0ne/go_utils/tokenpage"
)

var migrations = fstest.MapFS{"0001_init.sql": {Data: []byte(`
CREATE TABLE api_tokens (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id text NOT NULL,
    name text NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);`)}}

func TestPage(t *testing.T) {
	ctx := context.Background()
	store := apitoken.New(dbtest.Pool(t, migrations), apitoken.Options{Prefix: "test_"})
	page := &tokenpage.Page{
		Name: "test", MCPURL: "https://test.example/mcp", APIURL: "https://test.example/api",
		Intro: "intro text",
		// The user is the X-User header (the project's session in real life).
		Caller: func(r *http.Request) (*apitoken.Store, string) { return store, r.Header.Get("X-User") },
		Render: func(w http.ResponseWriter, r *http.Request, status int, title string, body template.HTML) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "<title>"+title+"</title>"+string(body))
		},
		Lang: func(r *http.Request) string { return r.Header.Get("X-Lang") },
		T:    func(r *http.Request, s string) string { return strings.ToUpper(s) },
	}
	mux := http.NewServeMux()
	page.Routes(mux, "/tokens", nil)
	// The same page under a language prefix (the path in the request's language).
	en := *page
	en.Base, en.Path = "", func(r *http.Request, p string) string { return "/en" + p }
	en.Routes(mux, "/en/tokens", nil)
	en.Base = "/tokens"
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	do := func(method, path, user, lang string, form url.Values) (int, string, http.Header) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-User", user)
		req.Header.Set("X-Lang", lang)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}

	code, body, _ := do("GET", "/tokens", "ann", "", nil)
	if code != 200 || !strings.Contains(body, "<title>Доступ для агентов</title>") || !strings.Contains(body, "INTRO TEXT") ||
		!strings.Contains(body, "Токенов нет.") || !strings.Contains(body, `href="https://test.example/api/openapi.json"`) {
		t.Fatalf("empty page: %d %s", code, body)
	}
	code, body, h := do("POST", "/tokens", "ann", "", url.Values{"name": {"laptop"}})
	secret := regexp.MustCompile(`test_[A-Za-z0-9_-]{20,}`).FindString(body)
	if code != 200 || secret == "" || !strings.Contains(body, "Токен «laptop» создан") || !strings.Contains(body, "claude mcp add --scope user --transport http test https://test.example/mcp") ||
		h.Get("Cache-Control") != "no-store" {
		t.Fatalf("created: %d %s", code, body)
	}
	if owner, err := store.Owner(ctx, secret); err != nil || owner != "ann" {
		t.Fatalf("the token: %q %v", owner, err)
	}
	for _, c := range []struct{ name, want string }{{"", "Укажите название"}, {strings.Repeat("x", 101), "не длиннее 100"}} {
		if code, body, _ := do("POST", "/tokens", "ann", "", url.Values{"name": {c.name}}); code != 422 || !strings.Contains(body, c.want) {
			t.Errorf("%q: %d %s", c.name, code, body)
		}
	}
	// English, under a language prefix: the forms post to that path.
	_, body, _ = do("GET", "/en/tokens", "ann", "en", nil)
	id := regexp.MustCompile(`action="/en/tokens/([0-9a-f-]{36})/delete"`).FindStringSubmatch(body)
	if id == nil || !strings.Contains(body, "laptop") || !strings.Contains(body, "· used ") || !strings.Contains(body, `action="/en/tokens"`) {
		t.Fatalf("en: %s", body)
	}
	if _, body, _ := do("GET", "/tokens", "ann", "es", nil); !strings.Contains(body, "Acceso para agentes") {
		t.Errorf("es: %s", body)
	}
	if _, body, _ := do("GET", "/tokens", "ann", "fr", nil); !strings.Contains(body, "Access for agents") {
		t.Errorf("another language: %s", body)
	}
	// Another user neither sees nor revokes it.
	if _, body, _ := do("GET", "/tokens", "bob", "", nil); strings.Contains(body, "laptop") {
		t.Error("bob sees ann's token")
	}
	if code, _, _ := do("POST", "/tokens/"+id[1]+"/delete", "bob", "", nil); code != 404 {
		t.Errorf("bob revokes: %d", code)
	}
	code, _, h = do("POST", "/en/tokens/"+id[1]+"/delete", "ann", "en", nil)
	if code != 303 || h.Get("Location") != "/en/tokens" {
		t.Errorf("revoke: %d %v", code, h)
	}
	if _, err := store.Owner(ctx, secret); err == nil {
		t.Error("the revoked token still works")
	}
}
