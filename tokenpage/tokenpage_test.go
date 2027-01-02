package tokenpage_test

import (
	"context"
	"fmt"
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
	"github.com/grey0ne/go_utils/apix"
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
);
CREATE TABLE limited_tokens (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id text NOT NULL,
    name text NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    permissions text[] NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);`)}}

func TestPage(t *testing.T) {
	ctx := context.Background()
	store := apitoken.New(dbtest.Pool(t, migrations), apitoken.Options{Prefix: "test_", Table: "limited_tokens", PermissionsColumn: "permissions"})
	page := &tokenpage.Page{
		Ops:  &apix.Set{Ops: apix.Group("Notes", apix.NewOp("list_notes", apix.Read, "Lists.", func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil }))},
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
		!strings.Contains(body, "Токенов нет.") || !strings.Contains(body, `href="https://test.example/api/openapi.json"`) ||
		!strings.Contains(body, `href="/tokens/new"`) || strings.Contains(body, "<form") {
		t.Fatalf("empty page: %d %s", code, body)
	}
	// The form is a page of its own.
	if code, body, _ := do("GET", "/tokens/new", "ann", "", nil); code != 200 || !strings.Contains(body, "<title>Новый токен</title>") ||
		!strings.Contains(body, `<form method="post" action="/tokens"`) || !strings.Contains(body, `href="/tokens">Отмена`) {
		t.Fatalf("new: %d %s", code, body)
	}
	code, body, h := do("POST", "/tokens", "ann", "", url.Values{"name": {"laptop"}, "op": {"list_notes"}})
	secret := regexp.MustCompile(`test_[A-Za-z0-9_-]{20,}`).FindString(body)
	if code != 200 || secret == "" || !strings.Contains(body, "Токен «laptop» создан") || !strings.Contains(body, "claude mcp add --scope user --transport http test https://test.example/mcp") ||
		!strings.Contains(body, "<title>laptop</title>") || !strings.Contains(body, "<dt>Доступ</dt><dd>1 операция</dd>") ||
		h.Get("Cache-Control") != "no-store" {
		t.Fatalf("created: %d %s", code, body)
	}
	if owner, err := store.Owner(ctx, secret); err != nil || owner != "ann" {
		t.Fatalf("the token: %q %v", owner, err)
	}
	for _, c := range []struct{ name, want string }{{"", "Укажите название"}, {strings.Repeat("x", 101), "не длиннее 100"}} {
		if code, body, _ := do("POST", "/tokens", "ann", "", url.Values{"name": {c.name}, "op": {"list_notes"}}); code != 422 || !strings.Contains(body, c.want) {
			t.Errorf("%q: %d %s", c.name, code, body)
		}
	}
	// English, under a language prefix: the forms post to that path.
	_, body, _ = do("GET", "/en/tokens", "ann", "en", nil)
	id := regexp.MustCompile(`href="/en/tokens/([0-9a-f-]{36})"`).FindStringSubmatch(body)
	if id == nil || !strings.Contains(body, "laptop") || !strings.Contains(body, "· used ") || !strings.Contains(body, `href="/en/tokens/new"`) {
		t.Fatalf("en: %s", body)
	}
	// Its page: the secret no more, the revoke form.
	_, body, _ = do("GET", "/en/tokens/"+id[1], "ann", "en", nil)
	if !strings.Contains(body, `action="/en/tokens/`+id[1]+`/delete"`) || strings.Contains(body, secret) || !strings.Contains(body, "<code>list_notes</code>") ||
		!strings.Contains(body, `href="/en/tokens">`) {
		t.Fatalf("en token: %s", body)
	}
	if code, _, _ := do("GET", "/en/tokens/new", "ann", "en", nil); code != 200 {
		t.Errorf("en new: %d", code)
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
	if code, _, _ := do("GET", "/tokens/"+id[1], "bob", "", nil); code != 404 {
		t.Errorf("bob's view of it: %d", code)
	}
	if code, _, _ := do("GET", "/tokens/not-an-id", "ann", "", nil); code != 404 {
		t.Errorf("an unknown id: %d", code)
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

// TestAccess: with Ops and a store with permissions the form limits a token.
func TestAccess(t *testing.T) {
	ctx := context.Background()
	store := apitoken.New(dbtest.Pool(t, migrations), apitoken.Options{Prefix: "test_", Table: "limited_tokens", PermissionsColumn: "permissions"})
	noop := func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil }
	page := &tokenpage.Page{
		Name: "test", MCPURL: "https://test.example/mcp",
		Caller: func(r *http.Request) (*apitoken.Store, string) { return store, "ann" },
		Render: func(w http.ResponseWriter, r *http.Request, status int, title string, body template.HTML) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, string(body))
		},
		Ops: &apix.Set{Ops: append(apix.Group("Notes.group", apix.NewOp("list_notes", apix.Read, "Lists.", noop), apix.NewOp("add_note", apix.Add, "Adds.", noop)),
			apix.Op[struct{}, struct{}]{Name: "purge", Kind: apix.Destructive, Group: "Danger", Do: noop})},
		More: []tokenpage.Permission{{Name: "chat_completions", Title: "the API /v1", Group: "Notes.group"}},
		T:    func(r *http.Request, s string) string { return strings.TrimSuffix(s, ".group") + " (translated)" },
	}
	mux := http.NewServeMux()
	page.Routes(mux, "/tokens", nil)
	post := func(form url.Values) (int, string) {
		req := httptest.NewRequest("POST", "/tokens", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	get := func(path string) (int, string) {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w.Code, w.Body.String()
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/tokens/new", nil))
	// Only the operations, one by one: no choice of a kind of access, no "read" of them all; the
	// reading ones marked for "every reading operation", a box per section, the script that ticks them.
	if body := w.Body.String(); strings.Contains(body, `name="access"`) || strings.Contains(body, `value="read"`) ||
		!strings.Contains(body, `value="add_note">`) || !strings.Contains(body, `value="list_notes" data-token-read>`) ||
		!strings.Contains(body, `value="chat_completions">`) || strings.Contains(body, `value="full"`) ||
		strings.Count(body, "data-token-group") != 2 || !strings.Contains(body, `data-token-pick="read"`) ||
		!strings.Contains(body, `<script src="/tokens/form.js" defer>`) {
		t.Fatalf("form: %s", body)
	}
	if code, js := get("/tokens/form.js"); code != 200 || !strings.Contains(js, "data-token-group") {
		t.Fatalf("form.js: %d", code)
	}
	// The sections in the order declared, More in its own; each listed once.
	if body := w.Body.String(); strings.Count(body, "<span>Notes (translated)</span></label></legend>") != 1 || strings.Count(body, "<span>Danger (translated)</span></label></legend>") != 1 ||
		!(strings.Index(body, `value="add_note"`) < strings.Index(body, `value="chat_completions"`) && strings.Index(body, `value="chat_completions"`) < strings.Index(body, `aria-label="Danger`)) {
		t.Fatalf("form: %s", body)
	}
	secret := regexp.MustCompile(`test_[A-Za-z0-9_-]{20,}`)
	pages := map[string]string{} // the created token's page
	for _, c := range []struct {
		form url.Values
		want string
	}{
		// The ticked operations alone: "read" (every reading one) and unknown names are dropped.
		{url.Values{"name": {"reader"}, "op": {"list_notes", "chat_completions"}}, "chat_completions,list_notes"},
		{url.Values{"name": {"adder"}, "op": {"add_note", "unknown", "read"}}, "add_note"},
		{url.Values{"name": {"v1"}, "access": {"read"}, "op": {"chat_completions"}}, "chat_completions"},
	} {
		code, body := post(c.form)
		s := secret.FindString(body)
		if code != 200 || s == "" {
			t.Fatalf("%v: %d %s", c.form, code, body)
		}
		id, err := store.Identify(ctx, s)
		if err != nil || strings.Join(id.Permissions, ",") != c.want {
			t.Errorf("%v: %v %v", c.form, id.Permissions, err)
		}
		pages[c.form.Get("name")] = body
	}
	for _, form := range []url.Values{{"name": {"none"}}, {"name": {"none"}, "access": {"read"}}, {"name": {"none"}, "op": {"read"}}} {
		if code, body := post(form); code != 422 || !strings.Contains(body, "Отметьте операции") || !strings.Contains(body, `value="none"`) {
			t.Errorf("no operations %v: %d %s", form, code, body)
		}
	}
	// A refused form keeps the ticks.
	if _, body := post(url.Values{"op": {"add_note"}}); !strings.Contains(body, `value="add_note" checked>`) {
		t.Errorf("the ticks kept: %s", body)
	}
	// The list: only how much; the operations on the token's page, by section.
	if _, body := get("/tokens"); !strings.Contains(body, "2 операции ·") || !strings.Contains(body, "1 операция ·") ||
		strings.Contains(body, "только чтение") || strings.Contains(body, "add_note") {
		t.Errorf("list: %s", body)
	}
	adder := pages["adder"]
	if !strings.Contains(adder, "<dd>1 операция</dd>") || strings.Contains(adder, "все операции чтения") ||
		!strings.Contains(adder, "<h3>Notes (translated)</h3>") || !strings.Contains(adder, "<code>add_note</code>") ||
		strings.Contains(adder, "<code>list_notes</code>") || strings.Contains(adder, "Danger") {
		t.Errorf("adder's page: %s", adder)
	}
	// A token made before the operations were given one by one keeps "every reading operation".
	if _, _, err := store.CreateWith(ctx, "ann", "legacy", apitoken.Permissions{apitoken.Read, "add_note"}); err != nil {
		t.Fatal(err)
	}
	if _, body := get("/tokens"); !strings.Contains(body, "чтение и 1 операция ·") {
		t.Errorf("legacy in the list: %s", body)
	}
	// A permission of no operation any more is listed apart.
	if _, _, err := store.CreateWith(ctx, "ann", "old", apitoken.Permissions{"gone_op"}); err != nil {
		t.Fatal(err)
	}
	_, list := get("/tokens")
	m := regexp.MustCompile(`href="/tokens/([0-9a-f-]{36})"><strong>old<`).FindStringSubmatch(list)
	if m == nil {
		t.Fatalf("list: %s", list)
	}
	if code, body := get("/tokens/" + m[1]); code != 200 || !strings.Contains(body, "Операции, которых больше нет") || !strings.Contains(body, "<code>gone_op</code>") {
		t.Errorf("old: %d %s", code, body)
	}
}

// TestGroupRequired: an operation without a group stops the page at its start.
func TestGroupRequired(t *testing.T) {
	noop := func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil }
	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "no_group") {
			t.Fatalf("recovered: %v", r)
		}
	}()
	(&tokenpage.Page{Caller: func(*http.Request) (*apitoken.Store, string) { return nil, "" },
		Render: func(http.ResponseWriter, *http.Request, int, string, template.HTML) {},
		Ops:    &apix.Set{Ops: []apix.Operation{apix.NewOp("no_group", apix.Read, "x", noop)}}}).Routes(http.NewServeMux(), "/tokens", nil)
}

// TestRoles: the form offers only what the session's user may do (the operations and the
// permissions of More of their roles), and Create drops any other a form sends.
func TestRoles(t *testing.T) {
	ctx := context.Background()
	store := apitoken.New(dbtest.Pool(t, migrations), apitoken.Options{Prefix: "test_", Table: "limited_tokens", PermissionsColumn: "permissions"})
	noop := func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil }
	type user struct{ admin bool }
	page := &tokenpage.Page{
		Name: "test",
		// The user is the X-User header; "root" is an administrator.
		Caller: func(r *http.Request) (*apitoken.Store, string) { return store, r.Header.Get("X-User") },
		Render: func(w http.ResponseWriter, r *http.Request, status int, title string, body template.HTML) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, string(body))
		},
		Ops: &apix.Set{
			Ops: append(apix.Group("Notes", apix.NewOp("list_notes", apix.Read, "Lists.", noop), apix.NewOp("add_note", apix.Add, "Adds.", noop)),
				apix.Role("admin", apix.Group("Admin", apix.NewOp("list_users", apix.Read, "Users.", noop), apix.NewOp("set_admin", apix.Change, "Grants.", noop))...)...),
			Authorize: func(ctx context.Context) (context.Context, error) {
				return apix.WithValue(ctx, user{admin: apix.Owner(ctx) == "root"}), nil
			},
			HasRole: func(ctx context.Context, role string) bool {
				u, _ := apix.Value[user](ctx)
				return role == "admin" && u.admin
			},
		},
		More: []tokenpage.Permission{{Name: "upload_build", Group: "Admin", Role: "admin"}, {Name: "chat", Group: "Notes"}},
	}
	mux := http.NewServeMux()
	page.Routes(mux, "/tokens", nil)
	serve := func(method, path, who string, form url.Values) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-User", who)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	_, ann := serve("GET", "/tokens/new", "ann", nil)
	if !strings.Contains(ann, `value="add_note"`) || !strings.Contains(ann, `value="chat"`) ||
		strings.Contains(ann, `value="list_users"`) || strings.Contains(ann, `value="set_admin"`) || strings.Contains(ann, `value="upload_build"`) || strings.Contains(ann, "<legend>Admin") {
		t.Errorf("a user's form: %s", ann)
	}
	_, root := serve("GET", "/tokens/new", "root", nil)
	if !strings.Contains(root, `value="set_admin"`) || !strings.Contains(root, `value="upload_build"`) || !strings.Contains(root, `value="add_note"`) {
		t.Errorf("an administrator's form: %s", root)
	}
	secret := regexp.MustCompile(`test_[A-Za-z0-9_-]{20,}`)
	for _, c := range []struct{ who, want string }{{"ann", "add_note"}, {"root", "add_note,set_admin,upload_build"}} {
		code, body := serve("POST", "/tokens", c.who, url.Values{"name": {"agent"}, "op": {"add_note", "set_admin", "upload_build"}})
		id, err := store.Identify(ctx, secret.FindString(body))
		if code != 200 || err != nil || strings.Join(id.Permissions, ",") != c.want {
			t.Errorf("%s: %d %v %v", c.who, code, id.Permissions, err)
		}
	}
	// Only operations the user may not give: none ticked.
	if code, _ := serve("POST", "/tokens", "ann", url.Values{"name": {"x"}, "op": {"set_admin"}}); code != 422 {
		t.Errorf("a user's admin-only token: %d", code)
	}
}
