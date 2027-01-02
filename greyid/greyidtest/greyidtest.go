// Package greyidtest is a fake Grey ID for tests of the projects' sign-in: it signs ID tokens
// with its own RSA key and serves them from the token endpoint, and its keys from the JWKS
// endpoint, like the real provider.
//
//	p := greyidtest.New(t, "money")
//	gid := greyid.New(p.Config(srv.URL + "/complete/greyid/"))
//	resp := get("/login/greyid/")                            // → Location: the authorize URL
//	p.Account = greyid.Account{Sub: "sub-1", Email: "ann@example.com", EmailVerified: true, Username: "ann"}
//	resp = get(p.Authorize(t, resp.Header.Get("Location")))  // the callback with a code
package greyidtest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/grey0ne/go_utils/greyid"
)

// Issuer is the public URL of the fake provider (never contacted: server calls go to URL).
const Issuer = "https://id.grey.test"

type Provider struct {
	// URL of the fake server (the client's InternalURL).
	URL      string
	ClientID string
	Secret   string
	// Account is who signs in at the next Authorize; its Username is sent as preferred_username
	// (left out when empty, as Grey ID does).
	Account greyid.Account
	// Expired, WrongIssuer, WrongNonce, BadSignature make the next token invalid that way.
	Expired, WrongIssuer, WrongNonce, BadSignature bool
	// The fake social API (social.go): Unknown are subs of no user (their follows skipped),
	// SocialDown answers 503.
	Unknown    []string
	SocialDown bool

	key    *rsa.PrivateKey
	other  *rsa.PrivateKey
	mu     sync.Mutex
	codes  map[string]code
	server *httptest.Server
	// reported follows, in order, and the graph of the social API.
	reported []greyid.Follow
	social   socialState
}

type code struct {
	account     greyid.Account
	nonce       string
	challenge   string
	redirectURI string
}

func New(t testing.TB, clientID string) *Provider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	p := &Provider{ClientID: clientID, Secret: "test-secret", key: key, other: other, codes: map[string]code{},
		social:  socialState{follows: map[string]map[string]map[string]bool{}, names: map[string]string{}, users: map[string]map[string]bool{}},
		Account: greyid.Account{Sub: "sub-test", Email: "user@example.com", EmailVerified: true, Name: "Test User"}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth/token", p.token)
	mux.HandleFunc("GET /.well-known/jwks.json", p.jwks)
	mux.HandleFunc("POST /api/social/follows", p.reportFollows)
	mux.HandleFunc("GET /api/social/users/{sub}/suggestions", p.suggestions)
	p.server = httptest.NewServer(mux)
	t.Cleanup(p.server.Close)
	p.URL = p.server.URL
	return p
}

// Config is the client configuration for this provider.
func (p *Provider) Config(redirectURI string) greyid.Config {
	return greyid.Config{Issuer: Issuer, InternalURL: p.URL, ClientID: p.ClientID, ClientSecret: p.Secret, RedirectURI: redirectURI}
}

// Authorize plays the user approving the sign-in at the authorize URL (the Location of the
// project's Start): it returns the callback URL with a code for p.Account and the state.
func (p *Provider) Authorize(t testing.TB, authorizeURL string) string {
	t.Helper()
	u, err := url.Parse(authorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("client_id") != p.ClientID || q.Get("code_challenge_method") != "S256" || q.Get("state") == "" {
		t.Fatalf("greyidtest: bad authorize request %s", authorizeURL)
	}
	c := RandomCode()
	p.mu.Lock()
	p.codes[c] = code{account: p.Account, nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), redirectURI: q.Get("redirect_uri")}
	p.mu.Unlock()
	return q.Get("redirect_uri") + "?" + url.Values{"code": {c}, "state": {q.Get("state")}}.Encode()
}

// Decline plays the user cancelling: the callback URL with error=access_denied.
func (p *Provider) Decline(t testing.TB, authorizeURL string) string {
	t.Helper()
	u, _ := url.Parse(authorizeURL)
	q := u.Query()
	return q.Get("redirect_uri") + "?" + url.Values{"error": {"access_denied"}, "state": {q.Get("state")}}.Encode()
}

func RandomCode() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	id, secret, _ := r.BasicAuth()
	id, _ = url.QueryUnescape(id)
	secret, _ = url.QueryUnescape(secret)
	p.mu.Lock()
	c, ok := p.codes[r.PostFormValue("code")]
	delete(p.codes, r.PostFormValue("code"))
	p.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
	switch {
	case id != p.ClientID || secret != p.Secret:
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
		return
	case !ok || r.PostFormValue("redirect_uri") != c.redirectURI ||
		base64.RawURLEncoding.EncodeToString(sum[:]) != c.challenge:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	}
	claims := map[string]any{
		"iss": Issuer, "aud": p.ClientID, "sub": c.account.Sub, "nonce": c.nonce,
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
		"email": c.account.Email, "email_verified": c.account.EmailVerified,
		"name": c.account.Name, "picture": c.account.Picture,
	}
	if c.account.Username != "" {
		claims["preferred_username"] = c.account.Username
	}
	key := p.key
	if p.Expired {
		claims["exp"] = time.Now().Add(-time.Hour).Unix()
	}
	if p.WrongIssuer {
		claims["iss"] = "https://evil.example"
	}
	if p.WrongNonce {
		claims["nonce"] = "other"
	}
	if p.BadSignature {
		key = p.other
	}
	writeJSON(w, http.StatusOK, map[string]string{"id_token": Sign(key, claims), "token_type": "Bearer"})
}

// Sign makes an RS256 JWT with the kid "test".
func Sign(key *rsa.PrivateKey, claims map[string]any) string {
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": "test"})
	payload, _ := json.Marshal(claims)
	signing := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	sum := sha256.Sum256([]byte(signing))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (p *Provider) jwks(w http.ResponseWriter, r *http.Request) {
	pub := p.key.PublicKey
	writeJSON(w, http.StatusOK, map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "use": "sig", "alg": "RS256", "kid": "test",
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
