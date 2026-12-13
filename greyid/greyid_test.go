package greyid_test

import (
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/grey0ne/go_utils/greyid"
	"github.com/grey0ne/go_utils/greyid/greyidtest"
)

// app is a minimal project: /login starts, /callback finishes and reports the result.
type app struct {
	gid    *greyid.Client
	srv    *httptest.Server
	client *http.Client
	acc    greyid.Account
	login  greyid.LoginState
	err    error
}

func newApp(t *testing.T, p *greyidtest.Provider) *app {
	a := &app{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		a.gid.Start(w, r, greyid.LoginState{Next: "/after", Data: "link:42"})
	})
	mux.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) {
		a.acc, a.login, a.err = a.gid.Finish(w, r)
	})
	a.srv = httptest.NewServer(mux)
	t.Cleanup(a.srv.Close)
	a.gid = greyid.New(p.Config(a.srv.URL + "/callback"))
	jar, _ := cookiejar.New(nil)
	a.client = &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return a
}

func (a *app) get(t *testing.T, u string) *http.Response {
	t.Helper()
	resp, err := a.client.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

// start returns the authorize URL of a new sign-in.
func (a *app) start(t *testing.T) string {
	t.Helper()
	resp := a.get(t, a.srv.URL+"/login")
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(loc, greyidtest.Issuer+"/oauth/authorize?") {
		t.Fatalf("start: %d %s", resp.StatusCode, loc)
	}
	return loc
}

func TestSignIn(t *testing.T) {
	p := greyidtest.New(t, "money")
	a := newApp(t, p)
	p.Account = greyid.Account{Sub: "sub-1", Email: "ann@example.com", EmailVerified: true, Name: "Ann", Username: "ann"}
	a.get(t, p.Authorize(t, a.start(t)))
	if a.err != nil || a.acc != p.Account || a.login.Next != "/after" || a.login.Data != "link:42" {
		t.Fatalf("finish: %+v %+v %v", a.acc, a.login, a.err)
	}
	// The cookie is spent: the same callback again is no sign-in.
	callback := p.Authorize(t, a.start(t))
	a.get(t, callback)
	a.get(t, callback)
	if !errors.Is(a.err, greyid.ErrNoLogin) {
		t.Fatalf("replay: %v", a.err)
	}
}

// The username comes from preferred_username, which the profile scope of the default request
// brings; a user without one has none.
func TestUsername(t *testing.T) {
	p := greyidtest.New(t, "terra")
	a := newApp(t, p)
	authorize := a.start(t)
	u, _ := url.Parse(authorize)
	if scope := strings.Fields(u.Query().Get("scope")); !slices.Contains(scope, "profile") {
		t.Fatalf("scope without profile: %v", scope)
	}
	p.Account = greyid.Account{Sub: "sub-2", Name: "Bob", Username: "bob_42"}
	a.get(t, p.Authorize(t, authorize))
	if a.err != nil || a.acc.Username != "bob_42" {
		t.Fatalf("with a username: %+v %v", a.acc, a.err)
	}
	p.Account.Username = ""
	a.get(t, p.Authorize(t, a.start(t)))
	if a.err != nil || a.acc.Username != "" || a.acc.Sub != "sub-2" {
		t.Fatalf("without a username: %+v %v", a.acc, a.err)
	}
}

func TestRejected(t *testing.T) {
	p := greyidtest.New(t, "money")
	a := newApp(t, p)

	// No sign-in started in this browser.
	a.get(t, a.srv.URL+"/callback?code=x&state=y")
	if !errors.Is(a.err, greyid.ErrNoLogin) {
		t.Fatalf("not started: %v", a.err)
	}
	// A forged state.
	loc := a.start(t)
	a.get(t, strings.Replace(p.Authorize(t, loc), "state=", "state=forged", 1))
	if !errors.Is(a.err, greyid.ErrNoLogin) || a.login.Data != "link:42" {
		t.Fatalf("forged state: %v", a.err)
	}
	// Declined at Grey ID: the login state still comes back.
	a.get(t, p.Decline(t, a.start(t)))
	if !errors.Is(a.err, greyid.ErrDeclined) || a.login.Next != "/after" {
		t.Fatalf("declined: %v %+v", a.err, a.login)
	}
	for name, set := range map[string]func(bool){
		"expired":       func(v bool) { p.Expired = v },
		"wrong issuer":  func(v bool) { p.WrongIssuer = v },
		"wrong nonce":   func(v bool) { p.WrongNonce = v },
		"bad signature": func(v bool) { p.BadSignature = v },
	} {
		set(true)
		a.get(t, p.Authorize(t, a.start(t)))
		set(false)
		if !errors.Is(a.err, greyid.ErrFailed) {
			t.Fatalf("%s: %v", name, a.err)
		}
	}
	// Another client's secret.
	other := greyid.New(greyid.Config{Issuer: greyidtest.Issuer, InternalURL: p.URL, ClientID: "money", ClientSecret: "wrong", RedirectURI: a.srv.URL + "/callback"})
	a.gid, a.acc = other, greyid.Account{}
	a.get(t, p.Authorize(t, a.start(t)))
	if !errors.Is(a.err, greyid.ErrFailed) {
		t.Fatalf("wrong secret: %v", a.err)
	}
}

func TestConfig(t *testing.T) {
	t.Setenv("GREYID_ISSUER", "")
	t.Setenv("GREYID_CLIENT_ID", "money")
	t.Setenv("GREYID_CLIENT_SECRET", "")
	cfg := greyid.ConfigFromEnv("https://money.grey.one/complete/greyid/")
	if cfg.Issuer != greyid.DefaultIssuer || cfg.Enabled() || !cfg.Partial() || cfg.Validate() != nil {
		t.Fatalf("half configured: %+v %v", cfg, cfg.Validate())
	}
	t.Setenv("GREYID_CLIENT_SECRET", "s")
	t.Setenv("GREYID_ISSUER", "not a url")
	if greyid.ConfigFromEnv("https://money.grey.one/complete/greyid/").Validate() == nil {
		t.Fatal("bad issuer accepted")
	}
	t.Setenv("GREYID_ISSUER", "")
	if cfg := greyid.ConfigFromEnv("https://money.grey.one/complete/greyid/"); !cfg.Enabled() || cfg.Partial() || cfg.Validate() != nil {
		t.Fatalf("configured: %v", cfg.Validate())
	}
}
