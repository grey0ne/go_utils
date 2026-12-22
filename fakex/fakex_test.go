package fakex_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/grey0ne/go_utils/fakex"
)

type item struct {
	ID int `json:"id"`
}

// fake is a service as a project writes one: the server, its OAuth, its state.
type fake struct {
	*fakex.Server
	OAuth *fakex.OAuth
	Items []item
}

func newFake() *fake {
	f := &fake{Server: fakex.New("svc"), OAuth: &fakex.OAuth{ClientID: "cid", ClientSecret: "secret", Scope: "read",
		TokenFields: map[string]any{"athlete": map[string]int{"id": 42}}}}
	for i := 1; i <= 5; i++ {
		f.Items = append(f.Items, item{i})
	}
	f.OAuth.Mount(f.Server, "/oauth")
	f.HandleFunc("GET /api/items", func(w http.ResponseWriter, r *http.Request) {
		if !f.OAuth.Valid(r) {
			fakex.Error(w, http.StatusUnauthorized, map[string]string{"message": "Authorization Error"})
			return
		}
		fakex.JSON(w, http.StatusOK, fakex.Page(f.Items, r, "page", "per_page", 2))
	})
	f.HandleFunc("POST /api/items", func(w http.ResponseWriter, r *http.Request) {
		var it item
		if err := fakex.ReadJSON(r, &it); err != nil {
			fakex.Error(w, http.StatusBadRequest, map[string]string{"message": "bad json"})
			return
		}
		f.Items = append(f.Items, it)
		fakex.JSON(w, http.StatusCreated, it)
	})
	return f
}

func get(t *testing.T, u, token string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(b))
}

func postForm(t *testing.T, u string, form url.Values, user, pass string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, u, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestOAuthFlow(t *testing.T) {
	f := newFake()
	f.Start(t)
	verifier := "verifier-verifier-verifier-verifier-verifier-1"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	authURL := f.URL + "/oauth/authorize?" + url.Values{"response_type": {"code"}, "client_id": {"cid"}, "state": {"st"},
		"redirect_uri": {"https://app.test/callback?x=1"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}}.Encode()
	back, _ := url.Parse(f.OAuth.Authorize(t, authURL))
	code := back.Query().Get("code")
	if back.Host != "app.test" || back.Query().Get("state") != "st" || back.Query().Get("x") != "1" || code == "" {
		t.Fatalf("callback %s", back)
	}
	exchange := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {"https://app.test/callback?x=1"}}
	// A wrong client secret is refused before the code is spent.
	if st, body := postForm(t, f.URL+"/oauth/token", withVerifier(exchange, verifier), "cid", "nope"); st != 401 || body["error"] != "invalid_client" {
		t.Fatalf("wrong secret: %d %v", st, body)
	}
	st, tok := postForm(t, f.URL+"/oauth/token", withVerifier(exchange, verifier), "cid", "secret")
	if st != 200 || tok["scope"] != "read" || tok["athlete"] == nil || tok["refresh_token"] == "" {
		t.Fatalf("token: %d %v", st, tok)
	}
	if st, body := postForm(t, f.URL+"/oauth/token", withVerifier(exchange, verifier), "cid", "secret"); st != 400 || body["error"] != "invalid_grant" {
		t.Fatalf("a code twice: %d %v", st, body)
	}
	access := tok["access_token"].(string)
	if st, body := get(t, f.URL+"/api/items?page=2", "Bearer "+access); st != 200 || body != `[{"id":3},{"id":4}]` {
		t.Fatalf("items: %d %s", st, body)
	}
	if st, body := get(t, f.URL+"/api/items?page=9", "OAuth "+access); st != 200 || body != `[]` {
		t.Fatalf("past the end: %d %s", st, body)
	}
	if st, _ := get(t, f.URL+"/api/items", "Bearer forged"); st != 401 {
		t.Fatalf("forged token: %d", st)
	}
	// Refresh, then the user revokes the application.
	st, again := postForm(t, f.URL+"/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok["refresh_token"].(string)},
		"client_id": {"cid"}, "client_secret": {"secret"}}, "", "")
	if st != 200 || again["access_token"] == access {
		t.Fatalf("refresh: %d %v", st, again)
	}
	f.Do(func() { f.OAuth.Revoked = true })
	if st, body := postForm(t, f.URL+"/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok["refresh_token"].(string)}}, "cid", "secret"); st != 400 || body["error"] != "invalid_grant" {
		t.Fatalf("revoked refresh: %d %v", st, body)
	}
	if st, _ := get(t, f.URL+"/api/items", "Bearer "+access); st != 401 {
		t.Fatalf("revoked access: %d", st)
	}
}

func withVerifier(v url.Values, verifier string) url.Values {
	out := url.Values{}
	for k, x := range v {
		out[k] = x
	}
	out.Set("code_verifier", verifier)
	return out
}

func TestOAuthWrongVerifierStaticCodeDecline(t *testing.T) {
	f := newFake()
	f.OAuth.StaticCode = "good-code"
	f.Start(t)
	sum := sha256.Sum256([]byte("right"))
	back, _ := url.Parse(f.OAuth.Authorize(t, f.URL+"/oauth/authorize?"+url.Values{"response_type": {"code"}, "client_id": {"cid"},
		"redirect_uri": {"https://app.test/cb"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}.Encode()))
	form := url.Values{"grant_type": {"authorization_code"}, "code": {back.Query().Get("code")}, "code_verifier": {"wrong"}}
	if st, body := postForm(t, f.URL+"/oauth/token", form, "cid", "secret"); st != 400 || !strings.Contains(body["error_description"].(string), "code_verifier") {
		t.Fatalf("wrong verifier: %d %v", st, body)
	}
	static := url.Values{"grant_type": {"authorization_code"}, "code": {"good-code"}}
	if st, _ := postForm(t, f.URL+"/oauth/token", static, "cid", "secret"); st != 400 {
		t.Fatalf("static code without a verifier: %d", st)
	}
	if st, _ := postForm(t, f.URL+"/oauth/token", withVerifier(static, "v"), "cid", "secret"); st != 200 {
		t.Fatalf("static code: %d", st)
	}
	f.Do(func() { f.OAuth.Decline = true })
	back, _ = url.Parse(f.OAuth.Authorize(t, f.URL+"/oauth/authorize?response_type=code&client_id=cid&state=s&redirect_uri=https%3A%2F%2Fapp.test%2Fcb"))
	if back.Query().Get("error") != "access_denied" || back.Query().Get("code") != "" || back.Query().Get("state") != "s" {
		t.Fatalf("declined: %s", back)
	}
}

func TestJournalFailuresAndUnknown(t *testing.T) {
	f := newFake()
	f.Start(t)
	f.Fail("POST /api/items", 1, http.StatusTooManyRequests, map[string]string{"message": "Rate Limit Exceeded"})
	post := func() int {
		resp, err := http.Post(f.URL+"/api/items", "application/json", strings.NewReader(`{"id": 9}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if st := post(); st != 429 {
		t.Fatalf("injected: %d", st)
	}
	if st := post(); st != 201 {
		t.Fatalf("after the failure: %d", st)
	}
	var n int
	f.Do(func() { n = len(f.Items) })
	if n != 6 {
		t.Fatalf("%d items", n)
	}
	if st, body := get(t, f.URL+"/api/nope", ""); st != 404 || !strings.Contains(body, "fake svc: no endpoint GET /api/nope") {
		t.Fatalf("unknown: %d %s", st, body)
	}
	calls := f.Calls()
	if len(calls) != 3 || calls[0].Status != 429 || calls[1].Pattern != "POST /api/items" || string(calls[1].Body) != `{"id": 9}` || calls[2].Pattern != "" {
		t.Fatalf("calls %+v", calls)
	}
	if f.Count("POST /api/items") != 2 || f.Count("") != 3 {
		t.Fatal("count")
	}
	// Every call until Reset.
	f.Fail("", -1, http.StatusServiceUnavailable, nil)
	if st, body := get(t, f.URL+"/api/items", ""); st != 503 || body != `{"error":"Service Unavailable"}` {
		t.Fatalf("always: %d %s", st, body)
	}
	if st, _ := get(t, f.URL+"/api/items", ""); st != 503 {
		t.Fatal("always, again")
	}
	f.Reset()
	if st, _ := get(t, f.URL+"/api/items", ""); st != 401 || f.Count("") != 1 {
		t.Fatal("reset")
	}
}

func TestMux(t *testing.T) {
	a, b := newFake(), fakex.New("other")
	b.HandleFunc("GET /hello", func(w http.ResponseWriter, r *http.Request) { fakex.JSON(w, 200, "hi") })
	srv := httptest.NewServer(fakex.Mux("http://fakes.test:8080/", a.Server, b))
	defer srv.Close()
	if a.URL != "http://fakes.test:8080/svc" || b.URL != "http://fakes.test:8080/other" {
		t.Fatalf("urls %s %s", a.URL, b.URL)
	}
	if st, body := get(t, srv.URL+"/other/hello", ""); st != 200 || body != `"hi"` {
		t.Fatalf("hello: %d %s", st, body)
	}
	if st, body := get(t, srv.URL+"/other/_fake/calls", ""); st != 200 || !strings.Contains(body, `"pattern":"GET /hello"`) {
		t.Fatalf("journal: %d %s", st, body)
	}
	resp, _ := http.Post(srv.URL+"/other/_fake/reset", "", nil)
	resp.Body.Close()
	if resp.StatusCode != 204 || b.Count("") != 0 {
		t.Fatalf("reset: %d", resp.StatusCode)
	}
}

func TestOAuthRegistrationMetadataResource(t *testing.T) {
	s := fakex.New("as")
	o := &fakex.OAuth{Dynamic: true, Resource: "https://api.example/mcp"}
	o.Mount(s, "/oauth")
	s.Start(t)
	resp, err := http.Get(s.URL + "/.well-known/oauth-authorization-server/oauth")
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&meta)
	resp.Body.Close()
	if meta["issuer"] != s.URL+"/oauth" || meta["registration_endpoint"] != s.URL+"/oauth/register" {
		t.Fatalf("metadata: %v", meta)
	}
	resp, err = http.Post(s.URL+"/oauth/register", "application/json", strings.NewReader(`{"redirect_uris":["https://app.example/cb"],"token_endpoint_auth_method":"none"}`))
	if err != nil {
		t.Fatal(err)
	}
	var reg map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&reg)
	resp.Body.Close()
	id, _ := reg["client_id"].(string)
	if resp.StatusCode != http.StatusCreated || id == "" || reg["client_secret"] != nil {
		t.Fatalf("register: %d %v", resp.StatusCode, reg)
	}
	authorize := func(resource string) int {
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		r, err := c.Get(s.URL + "/oauth/authorize?" + url.Values{"response_type": {"code"}, "client_id": {id},
			"redirect_uri": {"https://app.example/cb"}, "resource": {resource}}.Encode())
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	if st := authorize("https://other.example/"); st != http.StatusBadRequest {
		t.Fatalf("another resource: %d", st)
	}
	if st := authorize("https://api.example/mcp"); st != http.StatusFound {
		t.Fatalf("the resource: %d", st)
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, _ := c.Get(s.URL + "/oauth/authorize?" + url.Values{"response_type": {"code"}, "client_id": {"unknown"},
		"redirect_uri": {"https://app.example/cb"}, "resource": {"https://api.example/mcp"}}.Encode())
	r.Body.Close()
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("an unregistered client: %d", r.StatusCode)
	}
}
