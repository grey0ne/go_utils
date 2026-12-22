package mcpclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/grey0ne/go_utils/fakex"
	"github.com/grey0ne/go_utils/mcpx/mcpclient"
	"github.com/grey0ne/go_utils/mcpx/mcpclient/mcpclienttest"
)

// local: the guard of the tests — plain http and the loopback addresses of httptest.
var local = mcpclient.Guard{AllowHTTP: true, Allow: func(netip.Addr) bool { return true }}

func newClient(o mcpclient.Options) *mcpclient.Client {
	if !o.Guard.AllowHTTP && o.Guard.Allow == nil {
		o.Guard = local
	}
	o.Name, o.Version = "test", "1"
	return mcpclient.New(o)
}

var ctx = context.Background()

func TestNoAuth(t *testing.T) {
	f := mcpclienttest.New().Start(t)
	c := newClient(mcpclient.Options{})
	tools, err := c.ListTools(ctx, mcpclient.Server{URL: f.Endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "echo" || !tools[0].ReadOnly || !strings.Contains(string(tools[0].InputSchema), `"text"`) {
		t.Fatalf("tools: %+v", tools)
	}
	res, err := c.CallTool(ctx, mcpclient.Server{URL: f.Endpoint()}, "echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil || res.Text != "hi" || res.IsError {
		t.Fatalf("call: %+v %v", res, err)
	}
	f.Do(func() {
		f.Tools = append(f.Tools, mcpclienttest.Tool{Name: "fail", Result: func(map[string]any) (string, bool) { return "broken", true }})
	})
	res, err = c.CallTool(ctx, mcpclient.Server{URL: f.Endpoint()}, "fail", nil)
	if err != nil || !res.IsError || res.Text != "broken" {
		t.Fatalf("a tool's error: %+v %v", res, err)
	}
	if _, err := c.Discover(ctx, f.Endpoint()); !errors.Is(err, mcpclient.ErrNoAuth) {
		t.Fatalf("discover without authorization: %v", err)
	}
}

func TestBearer(t *testing.T) {
	f := mcpclienttest.NewBearer("secret").Start(t)
	c := newClient(mcpclient.Options{})
	_, err := c.ListTools(ctx, mcpclient.Server{URL: f.Endpoint()})
	var ua *mcpclient.UnauthorizedError
	if !errors.As(err, &ua) || ua.Status != http.StatusUnauthorized {
		t.Fatalf("without a token: %v", err)
	}
	if _, err := c.CallTool(ctx, mcpclient.Server{URL: f.Endpoint(), Token: "wrong"}, "echo", json.RawMessage(`{"text":"x"}`)); !errors.As(err, &ua) {
		t.Fatalf("a wrong token: %v", err)
	}
	res, err := c.CallTool(ctx, mcpclient.Server{URL: f.Endpoint(), Token: "secret"}, "echo", json.RawMessage(`{"text":"x"}`))
	if err != nil || res.Text != "x" {
		t.Fatalf("call: %+v %v", res, err)
	}
	f.Do(func() {
		if len(f.ToolCalls) != 1 || f.ToolCalls[0].Token != "secret" || f.ToolCalls[0].Args["text"] != "x" {
			t.Errorf("the journal: %+v", f.ToolCalls)
		}
	})
}

func TestLimits(t *testing.T) {
	f := mcpclienttest.New().Start(t)
	f.Do(func() {
		f.Tools = append(f.Tools,
			mcpclienttest.Tool{Name: "big", Result: func(map[string]any) (string, bool) { return strings.Repeat("a", 10000), false }},
			mcpclienttest.Tool{Name: "slow", Result: func(map[string]any) (string, bool) { time.Sleep(500 * time.Millisecond); return "late", false }})
	})
	c := newClient(mcpclient.Options{MaxResponse: 4096, Timeout: 200 * time.Millisecond})
	if _, err := c.CallTool(ctx, mcpclient.Server{URL: f.Endpoint()}, "big", nil); !errors.Is(err, mcpclient.ErrTooLarge) {
		t.Fatalf("a large answer: %v", err)
	}
	if _, err := c.CallTool(ctx, mcpclient.Server{URL: f.Endpoint()}, "slow", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a slow answer: %v", err)
	}
}

func TestGuard(t *testing.T) {
	f := mcpclienttest.New().Start(t)
	strict := mcpclient.New(mcpclient.Options{})
	if _, err := strict.ListTools(ctx, mcpclient.Server{URL: f.Endpoint()}); !errors.Is(err, mcpclient.ErrRefused) {
		t.Fatalf("http without AllowHTTP: %v", err)
	}
	devOnly := mcpclient.New(mcpclient.Options{Guard: mcpclient.Guard{AllowHTTP: true}})
	if _, err := devOnly.ListTools(ctx, mcpclient.Server{URL: f.Endpoint()}); !errors.Is(err, mcpclient.ErrRefused) {
		t.Fatalf("a loopback address: %v", err)
	}
	u, _ := url.Parse(f.URL)
	if _, err := devOnly.ListTools(ctx, mcpclient.Server{URL: "http://localhost:" + u.Port() + "/mcp"}); !errors.Is(err, mcpclient.ErrRefused) {
		t.Fatalf("a name of a loopback address: %v", err)
	}
	for _, bad := range []string{"ftp://example.com/", "https://user:pw@example.com/", "/mcp", "https://10.1.2.3/mcp", "https://[::1]/mcp"} {
		if err := (mcpclient.Guard{}).CheckURL(bad); !errors.Is(err, mcpclient.ErrRefused) {
			t.Errorf("CheckURL(%q): %v", bad, err)
		}
	}
	if err := (mcpclient.Guard{}).CheckURL("https://mcp.example.com/mcp"); err != nil {
		t.Errorf("a public URL: %v", err)
	}

	// A redirect to an internal address is refused; the token never follows a redirect elsewhere.
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://10.0.0.1/mcp", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	onlyLoopback := mcpclient.New(mcpclient.Options{Guard: mcpclient.Guard{AllowHTTP: true, Allow: func(a netip.Addr) bool { return a.IsLoopback() }}})
	if _, err := onlyLoopback.ListTools(ctx, mcpclient.Server{URL: redirect.URL}); !errors.Is(err, mcpclient.ErrRefused) {
		t.Fatalf("a redirect to an internal address: %v", err)
	}
	var leaked string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(other.Close)
	hop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/mcp", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(hop.Close)
	_, _ = newClient(mcpclient.Options{}).ListTools(ctx, mcpclient.Server{URL: hop.URL, Token: "secret"})
	if leaked != "" {
		t.Fatalf("the token went to another origin: %q", leaked)
	}
}

func TestPublic(t *testing.T) {
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "2a00:1450:4001::1": true, "10.0.0.1": false, "172.16.5.4": false, "192.168.1.1": false,
		"127.0.0.1": false, "::1": false, "169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false,
		"fd00::1": false, "fe80::1": false, "::ffff:10.0.0.1": false, "224.0.0.1": false,
	} {
		if got := mcpclient.Public(netip.MustParseAddr(addr)); got != want {
			t.Errorf("Public(%s) = %v", addr, got)
		}
	}
}

func TestParseChallenge(t *testing.T) {
	ua := mcpclient.ParseChallenge([]string{`Basic realm="x", Bearer realm="y", resource_metadata="https://a.example/.well-known/oauth-protected-resource", scope="read write", error="insufficient_scope"`})
	if ua.ResourceMetadata != "https://a.example/.well-known/oauth-protected-resource" || ua.Scope != "read write" || ua.Code != "insufficient_scope" {
		t.Fatalf("%+v", ua)
	}
	if ua := mcpclient.ParseChallenge([]string{`Basic realm="x"`}); ua.ResourceMetadata != "" {
		t.Fatalf("%+v", ua)
	}
}

const redirectURI = "https://app.example/connections/oauth/callback"

func TestOAuth(t *testing.T) {
	f := mcpclienttest.NewOAuth().Start(t)
	f.Do(func() { f.Scope = "tools" })
	c := newClient(mcpclient.Options{})
	m, err := c.Discover(ctx, f.Endpoint())
	if err != nil {
		t.Fatal(err)
	}
	if m.Resource != f.Endpoint() || m.Scope != "tools" || m.Server.Issuer != f.URL+"/oauth" || m.Server.RegistrationEndpoint == "" {
		t.Fatalf("metadata: %+v", m)
	}
	cl, err := c.Register(ctx, m, "Test", redirectURI)
	if err != nil || cl.ID == "" || cl.AuthMethod != "none" || cl.Secret != "" {
		t.Fatalf("register: %+v %v", cl, err)
	}
	auth, err := mcpclient.Authorize(m, cl, redirectURI)
	if err != nil {
		t.Fatal(err)
	}
	q, _ := url.Parse(auth.URL)
	if q.Query().Get("code_challenge_method") != "S256" || q.Query().Get("resource") != f.Endpoint() || q.Query().Get("scope") != "tools" ||
		q.Query().Get("code_challenge") != mcpclient.Challenge(auth.Verifier) {
		t.Fatalf("authorize URL: %s", auth.URL)
	}
	back, _ := url.Parse(f.OAuth.Authorize(t, auth.URL))
	if _, err := mcpclient.CallbackCode(back.Query(), "forged"); !errors.Is(err, mcpclient.ErrState) {
		t.Fatalf("a forged state: %v", err)
	}
	code, err := mcpclient.CallbackCode(back.Query(), auth.State)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exchange(ctx, m, cl, redirectURI, code, "wrong-verifier"); !errors.Is(err, mcpclient.ErrInvalidGrant) {
		t.Fatalf("a wrong verifier: %v", err)
	}
	// The code was used by the failed exchange: authorize again.
	auth, _ = mcpclient.Authorize(m, cl, redirectURI)
	back, _ = url.Parse(f.OAuth.Authorize(t, auth.URL))
	code, _ = mcpclient.CallbackCode(back.Query(), auth.State)
	tok, err := c.Exchange(ctx, m, cl, redirectURI, code, auth.Verifier)
	if err != nil || tok.AccessToken == "" || tok.RefreshToken == "" || tok.Expiry.IsZero() || tok.Expired(time.Now(), time.Minute) {
		t.Fatalf("exchange: %+v %v", tok, err)
	}
	if res, err := c.CallTool(ctx, mcpclient.Server{URL: f.Endpoint(), Token: tok.AccessToken}, "echo", json.RawMessage(`{"text":"ok"}`)); err != nil || res.Text != "ok" {
		t.Fatalf("call with the access token: %+v %v", res, err)
	}
	fresh, err := c.Refresh(ctx, m, cl, tok.RefreshToken)
	if err != nil || fresh.AccessToken == tok.AccessToken || fresh.RefreshToken != tok.RefreshToken {
		t.Fatalf("refresh: %+v %v", fresh, err)
	}
	f.Do(func() { f.OAuth.Revoked = true })
	if _, err := c.Refresh(ctx, m, cl, tok.RefreshToken); !errors.Is(err, mcpclient.ErrInvalidGrant) {
		t.Fatalf("a revoked refresh: %v", err)
	}
	var ua *mcpclient.UnauthorizedError
	if _, err := c.ListTools(ctx, mcpclient.Server{URL: f.Endpoint(), Token: fresh.AccessToken}); !errors.As(err, &ua) || ua.ResourceMetadata == "" {
		t.Fatalf("a revoked access token: %v", err)
	}
	// Declined by the user.
	f.Do(func() { f.OAuth.Revoked, f.OAuth.Decline = false, true })
	auth, _ = mcpclient.Authorize(m, cl, redirectURI)
	back, _ = url.Parse(f.OAuth.Authorize(t, auth.URL))
	var oe *mcpclient.OAuthError
	if _, err := mcpclient.CallbackCode(back.Query(), auth.State); !errors.As(err, &oe) || oe.Code != "access_denied" {
		t.Fatalf("declined: %v", err)
	}
}

func TestOAuthPreregistered(t *testing.T) {
	f := mcpclienttest.New()
	f.OAuth = &fakex.OAuth{ClientID: "admin-id", ClientSecret: "admin-secret"}
	f.OAuth.Mount(f.Server, "")
	f.NoResourceMetadata = true // the older revision: the server's origin is the authorization server
	f.Start(t)
	c := newClient(mcpclient.Options{})
	m, err := c.Discover(ctx, f.Endpoint())
	if err != nil || m.Server.Issuer != f.URL || m.Server.RegistrationEndpoint != "" {
		t.Fatalf("discover: %+v %v", m, err)
	}
	if _, err := c.Register(ctx, m, "Test", redirectURI); err == nil {
		t.Fatal("registered without a registration endpoint")
	}
	cl := mcpclient.ClientInfo{ID: "admin-id", Secret: "admin-secret"}
	auth, _ := mcpclient.Authorize(m, cl, redirectURI)
	back, _ := url.Parse(f.OAuth.Authorize(t, auth.URL))
	code, _ := mcpclient.CallbackCode(back.Query(), auth.State)
	if _, err := c.Exchange(ctx, m, mcpclient.ClientInfo{ID: "admin-id", Secret: "wrong"}, redirectURI, code, auth.Verifier); err == nil {
		t.Fatal("a wrong client secret was taken")
	}
	auth, _ = mcpclient.Authorize(m, cl, redirectURI)
	back, _ = url.Parse(f.OAuth.Authorize(t, auth.URL))
	code, _ = mcpclient.CallbackCode(back.Query(), auth.State)
	if tok, err := c.Exchange(ctx, m, cl, redirectURI, code, auth.Verifier); err != nil || tok.AccessToken == "" {
		t.Fatalf("exchange: %+v %v", tok, err)
	}
}

// metadataSite: a server answering 401 and the metadata documents given (a site, not a fake: the
// documents are the test's).
func metadataSite(t *testing.T, docs func(base string) map[string]any) string {
	var base string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+base+`/.well-known/oauth-protected-resource/mcp"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		d, ok := docs(base)[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fakex.JSON(w, http.StatusOK, d)
	}))
	t.Cleanup(srv.Close)
	base = srv.URL
	return base
}

func TestDiscoverRefusals(t *testing.T) {
	c := newClient(mcpclient.Options{})
	prm := func(as string) map[string]any { return map[string]any{"authorization_servers": []string{as}} }
	asm := func(issuer string, s256 bool, token string) map[string]any {
		m := map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": token}
		if s256 {
			m["code_challenge_methods_supported"] = []string{"S256"}
		}
		return m
	}
	cases := map[string]func(base string) map[string]any{
		"no PKCE": func(b string) map[string]any {
			p := prm(b)
			p["resource"] = b + "/mcp"
			return map[string]any{"/.well-known/oauth-protected-resource/mcp": p, "/.well-known/oauth-authorization-server": asm(b, false, b+"/token")}
		},
		"another resource": func(b string) map[string]any {
			p := prm(b)
			p["resource"] = "https://other.example/mcp"
			return map[string]any{"/.well-known/oauth-protected-resource/mcp": p, "/.well-known/oauth-authorization-server": asm(b, true, b+"/token")}
		},
		"an internal authorization server": func(b string) map[string]any {
			p := prm("http://10.0.0.1")
			p["resource"] = b + "/mcp"
			return map[string]any{"/.well-known/oauth-protected-resource/mcp": p}
		},
		"an internal token endpoint": func(b string) map[string]any {
			p := prm(b)
			p["resource"] = b + "/mcp"
			return map[string]any{"/.well-known/oauth-protected-resource/mcp": p, "/.well-known/oauth-authorization-server": asm(b, true, "http://169.254.169.254/token")}
		},
		"another issuer": func(b string) map[string]any {
			p := prm(b)
			p["resource"] = b + "/mcp"
			return map[string]any{"/.well-known/oauth-protected-resource/mcp": p, "/.well-known/oauth-authorization-server": asm("https://evil.example", true, b+"/token")}
		},
	}
	strictIPs := newClient(mcpclient.Options{Guard: mcpclient.Guard{AllowHTTP: true, Allow: func(a netip.Addr) bool { return a.IsLoopback() }}})
	for name, docs := range cases {
		base := metadataSite(t, docs)
		cl := c
		if strings.HasPrefix(name, "an internal") {
			cl = strictIPs
		}
		if m, err := cl.Discover(ctx, base+"/mcp"); err == nil {
			t.Errorf("%s: discovered %+v", name, m)
		} else if name == "no PKCE" && !errors.Is(err, mcpclient.ErrNoPKCE) {
			t.Errorf("%s: %v", name, err)
		} else if strings.HasPrefix(name, "an internal") && !errors.Is(err, mcpclient.ErrRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
