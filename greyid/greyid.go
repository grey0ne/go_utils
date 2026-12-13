// Package greyid signs users in with Grey ID (https://id.grey.one), the OpenID Connect provider
// of the Grey projects: the authorization code flow of a confidential client with PKCE, state
// and nonce. The ID token's signature is checked with the provider's keys (JWKS, RS256), then
// its issuer, audience, expiry and nonce.
//
// Usage: Start on the sign-in route, Finish on the callback route (the redirect URI registered
// at https://id.grey.one/admin/), then the project creates its own session for Account.Sub:
//
//	gid := greyid.New(greyid.ConfigFromEnv(publicURL + "/complete/greyid/"))
//	mux.HandleFunc("GET /login/greyid/", func(w, r) { gid.Start(w, r, greyid.LoginState{Next: next}) })
//	mux.HandleFunc("GET /complete/greyid/", func(w, r) {
//		acc, login, err := gid.Finish(w, r)
//		...
//	})
//
// Users are identified by the stable Account.Sub, never by the email.
package greyid

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/grey0ne/go_utils/env"
)

const (
	DefaultIssuer = "https://id.grey.one"
	DefaultScope  = "openid email profile"
	// loginTTL: how long a started sign-in may take.
	loginTTL = 10 * time.Minute
	// leeway: clock skew allowed for exp.
	leeway = time.Minute
)

type Config struct {
	// Issuer is the public URL: the browser is redirected there and the ID token's iss must
	// equal it.
	Issuer string
	// InternalURL replaces the issuer for server-to-server requests (token endpoint, keys),
	// e.g. http://greyid-go:8080 in dev; empty: the issuer.
	InternalURL  string
	ClientID     string
	ClientSecret string
	// RedirectURI is the full callback URL registered for the client.
	RedirectURI string
	// Scope: DefaultScope when empty.
	Scope string
	// CookieName of the short-lived sign-in state cookie ("greyid_login" when empty; with the
	// __Host- prefix over HTTPS).
	CookieName string
	// HTTP client for the provider; a 15 s timeout client when nil.
	HTTP *http.Client
}

// ConfigFromEnv reads GREYID_ISSUER (default https://id.grey.one), GREYID_INTERNAL_URL,
// GREYID_CLIENT_ID and GREYID_CLIENT_SECRET.
func ConfigFromEnv(redirectURI string) Config {
	return Config{
		Issuer:       strings.TrimRight(env.String("GREYID_ISSUER", DefaultIssuer), "/"),
		InternalURL:  strings.TrimRight(env.String("GREYID_INTERNAL_URL", ""), "/"),
		ClientID:     env.String("GREYID_CLIENT_ID", ""),
		ClientSecret: env.String("GREYID_CLIENT_SECRET", ""),
		RedirectURI:  redirectURI,
	}
}

// Enabled: the client is configured (sign-in is off otherwise, also when only one of the id
// and the secret is set: dev environments often have the id without the secret).
func (c Config) Enabled() bool { return c.ClientID != "" && c.ClientSecret != "" }

// Partial: only one of the client id and secret is set. Validate accepts it (sign-in is just
// disabled); projects that want to refuse to start check it themselves.
func (c Config) Partial() bool { return (c.ClientID == "") != (c.ClientSecret == "") }

// Validate reports configuration mistakes: malformed URLs. An unconfigured or partially
// configured client is not a mistake (see Enabled, Partial).
func (c Config) Validate() error {
	var errs []error
	if !env.ValidURL(c.Issuer) {
		errs = append(errs, errors.New("GREYID_ISSUER must be a URL, e.g. https://id.grey.one"))
	}
	if c.InternalURL != "" && !env.ValidURL(c.InternalURL) {
		errs = append(errs, errors.New("GREYID_INTERNAL_URL must be a URL, e.g. http://greyid-go:8080"))
	}
	if c.Enabled() && !env.ValidURL(c.RedirectURI) {
		errs = append(errs, fmt.Errorf("greyid: redirect URI %q is not a URL", c.RedirectURI))
	}
	return errors.Join(errs...)
}

// Account is the signed-in Grey ID user (claims of the ID token).
type Account struct {
	Sub string
	// Email is not necessarily verified: trust it only with EmailVerified.
	Email         string
	EmailVerified bool
	Name          string
	// Username is the user's public handle in the Grey projects (the preferred_username claim of
	// the profile scope, which DefaultScope includes). Optional: "" when the user has not set one.
	// Lowercase ([a-z0-9][a-z0-9_-]{2,31}) and unique at Grey ID, but the user may change or remove
	// it, so key users by Sub and use it only to show and find them.
	Username string
	Picture  string
}

// LoginState is what the project carries through the sign-in.
type LoginState struct {
	// Next: the local path to return to (the project checks it, e.g. httpx.LocalPath).
	Next string `json:"r,omitempty"`
	// Data: anything else the project needs at the callback (e.g. "link the account to X").
	Data string `json:"d,omitempty"`
}

// flow is the content of the state cookie.
type flow struct {
	LoginState
	State    string `json:"s"`
	Verifier string `json:"v"`
	Nonce    string `json:"n"`
}

var (
	// ErrNoLogin: no sign-in was started in this browser, it expired, or the state does not match.
	ErrNoLogin = errors.New("greyid: sign-in not started or expired")
	// ErrDeclined: Grey ID returned an error (the user cancelled, the client is not allowed…).
	ErrDeclined = errors.New("greyid: sign-in declined")
	// ErrFailed: the code exchange or the ID token check failed.
	ErrFailed = errors.New("greyid: sign-in failed")
)

type Client struct {
	cfg  Config
	http *http.Client
	keys keyCache
	// Now is the clock for token expiry (tests).
	Now func() time.Time
}

func New(cfg Config) *Client {
	cfg.Issuer = strings.TrimRight(cfg.Issuer, "/")
	cfg.InternalURL = strings.TrimRight(cfg.InternalURL, "/")
	if cfg.Scope == "" {
		cfg.Scope = DefaultScope
	}
	if cfg.CookieName == "" {
		cfg.CookieName = "greyid_login"
	}
	c := &Client{cfg: cfg, http: cfg.HTTP, Now: time.Now}
	if c.http == nil {
		c.http = &http.Client{Timeout: 15 * time.Second}
	}
	return c
}

func (c *Client) Enabled() bool { return c.cfg.Enabled() }

func (c *Client) Config() Config { return c.cfg }

func (c *Client) secure() bool { return strings.HasPrefix(c.cfg.RedirectURI, "https://") }

func (c *Client) cookieName() string {
	if c.secure() {
		return "__Host-" + c.cfg.CookieName
	}
	return c.cfg.CookieName
}

func (c *Client) setCookie(w http.ResponseWriter, value string, maxAge int) {
	// Lax: the callback is a top-level navigation from Grey ID. Host-only: other *.grey.one
	// sites can neither read nor plant it (the state check binds the callback to this browser).
	http.SetCookie(w, &http.Cookie{
		Name: c.cookieName(), Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: c.secure(), SameSite: http.SameSiteLaxMode,
	})
}

// Start remembers login in a cookie and redirects the browser to Grey ID.
func (c *Client) Start(w http.ResponseWriter, r *http.Request, login LoginState) {
	f := flow{LoginState: login, State: RandomToken(24), Verifier: RandomToken(48), Nonce: RandomToken(24)}
	data, _ := json.Marshal(f)
	c.setCookie(w, base64.RawURLEncoding.EncodeToString(data), int(loginTTL.Seconds()))
	http.Redirect(w, r, c.AuthorizeURL(f.State, f.Nonce, f.Verifier), http.StatusFound)
}

// AuthorizeURL is the Grey ID URL that starts a sign-in.
func (c *Client) AuthorizeURL(state, nonce, verifier string) string {
	q := url.Values{
		"client_id":             {c.cfg.ClientID},
		"redirect_uri":          {c.cfg.RedirectURI},
		"response_type":         {"code"},
		"scope":                 {c.cfg.Scope},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {CodeChallenge(verifier)},
		"code_challenge_method": {"S256"},
	}
	return c.cfg.Issuer + "/oauth/authorize?" + q.Encode()
}

// Finish handles the callback: checks the state against the cookie (and clears it: one attempt
// per sign-in), exchanges the code and checks the ID token. The LoginState of the sign-in this
// browser started comes back with every error but a missing cookie (to return to the right
// page); it is the browser's own cookie, so Next must still be checked (httpx.LocalPath).
func (c *Client) Finish(w http.ResponseWriter, r *http.Request) (Account, LoginState, error) {
	f, ok := c.readCookie(r)
	c.setCookie(w, "", -1)
	q := r.URL.Query()
	if !ok {
		return Account{}, LoginState{}, ErrNoLogin
	}
	if subtle.ConstantTimeCompare([]byte(f.State), []byte(q.Get("state"))) != 1 {
		// The sign-in this browser started comes back, to return to where it began.
		return Account{}, f.LoginState, ErrNoLogin
	}
	if e := q.Get("error"); e != "" {
		return Account{}, f.LoginState, fmt.Errorf("%w: %s", ErrDeclined, e)
	}
	code := q.Get("code")
	if code == "" {
		return Account{}, f.LoginState, fmt.Errorf("%w: no code", ErrFailed)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	acc, err := c.Exchange(ctx, code, f.Verifier, f.Nonce)
	return acc, f.LoginState, err
}

func (c *Client) readCookie(r *http.Request) (flow, bool) {
	var f flow
	ck, err := r.Cookie(c.cookieName())
	if err != nil {
		return f, false
	}
	data, err := base64.RawURLEncoding.DecodeString(ck.Value)
	if err != nil || json.Unmarshal(data, &f) != nil || f.State == "" || f.Verifier == "" || f.Nonce == "" {
		return flow{}, false
	}
	return f, true
}

func (c *Client) internal() string {
	if c.cfg.InternalURL != "" {
		return c.cfg.InternalURL
	}
	return c.cfg.Issuer
}

// Exchange trades the code for tokens (client_secret_basic) and returns the account of the
// checked ID token.
func (c *Client) Exchange(ctx context.Context, code, verifier, nonce string) (Account, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {c.cfg.RedirectURI},
		"code_verifier": {verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.internal()+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return Account{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(url.QueryEscape(c.cfg.ClientID), url.QueryEscape(c.cfg.ClientSecret))
	resp, err := c.http.Do(req)
	if err != nil {
		return Account{}, fmt.Errorf("%w: token endpoint unreachable: %v", ErrFailed, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Account{}, fmt.Errorf("%w: read token response: %v", ErrFailed, err)
	}
	var tok struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(body, &tok)
	if resp.StatusCode != http.StatusOK {
		return Account{}, fmt.Errorf("%w: token endpoint answered %d %s", ErrFailed, resp.StatusCode, tok.Error)
	}
	if tok.IDToken == "" {
		return Account{}, fmt.Errorf("%w: token response without ID token", ErrFailed)
	}
	return c.VerifyIDToken(ctx, tok.IDToken, nonce)
}

// VerifyIDToken checks the signature and the claims of an ID token.
func (c *Client) VerifyIDToken(ctx context.Context, idToken, nonce string) (Account, error) {
	payload, err := c.verifySignature(ctx, idToken)
	if err != nil {
		return Account{}, fmt.Errorf("%w: %v", ErrFailed, err)
	}
	var claims struct {
		Iss           string   `json:"iss"`
		Aud           audience `json:"aud"`
		Exp           float64  `json:"exp"`
		Nonce         string   `json:"nonce"`
		Sub           string   `json:"sub"`
		Email         string   `json:"email"`
		EmailVerified bool     `json:"email_verified"`
		Name          string   `json:"name"`
		Username      string   `json:"preferred_username"`
		Picture       string   `json:"picture"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return Account{}, fmt.Errorf("%w: malformed ID token claims", ErrFailed)
	}
	switch {
	case claims.Iss != c.cfg.Issuer:
		return Account{}, fmt.Errorf("%w: ID token from another issuer %q", ErrFailed, claims.Iss)
	case !claims.Aud.contains(c.cfg.ClientID):
		return Account{}, fmt.Errorf("%w: ID token for another client", ErrFailed)
	case claims.Exp == 0 || time.Unix(int64(claims.Exp), 0).Add(leeway).Before(c.Now()):
		return Account{}, fmt.Errorf("%w: ID token expired", ErrFailed)
	case nonce == "" || subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(nonce)) != 1:
		return Account{}, fmt.Errorf("%w: ID token nonce mismatch", ErrFailed)
	case claims.Sub == "":
		return Account{}, fmt.Errorf("%w: ID token without subject", ErrFailed)
	}
	return Account{Sub: claims.Sub, Email: claims.Email, EmailVerified: claims.EmailVerified,
		Name: claims.Name, Username: claims.Username, Picture: claims.Picture}, nil
}

type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*a = audience{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*a = many
	return nil
}

func (a audience) contains(v string) bool {
	for _, x := range a {
		if x == v {
			return true
		}
	}
	return false
}

// CodeChallenge is the PKCE S256 challenge of a verifier.
func CodeChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// RandomToken returns n random bytes, base64url encoded.
func RandomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails (crypto/rand panics on failure since Go 1.24)
	return base64.RawURLEncoding.EncodeToString(b)
}

// keyCache holds the provider's signing keys; refreshed when a token names an unknown key
// (rotation), at most once a minute.
type keyCache struct {
	mu      sync.Mutex
	keys    map[string]any
	fetched time.Time
}
