package fakex

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// OAuth is a fake OAuth 2.0 authorization server (RFC 6749 authorization code with PKCE, RFC 7636;
// refresh; revocation, RFC 7009) mounted on a fake's Server: the sign-in or the connection of an
// account at Google, Yandex, Strava, GitHub … Its fields are the behaviour; a test changes them
// with the server's Do.
type OAuth struct {
	// ClientID, ClientSecret: checked when set (HTTP Basic or the form's client_id/client_secret).
	ClientID, ClientSecret string
	// Scope returned with the tokens (space-separated).
	Scope string
	// StaticCode is accepted by the token endpoint without an authorize before it: a test that
	// builds the callback itself ("…/callback?code=good-code"). With a static code the PKCE
	// verifier is only required to be present.
	StaticCode string
	// ExpiresIn of the access tokens, seconds (default 3600; 1 makes every use refresh them).
	ExpiresIn int
	// Revoked: the refresh grant answers invalid_grant and the issued tokens are no longer Valid:
	// the user revoked the application.
	Revoked bool
	// Decline: authorize redirects back with error=access_denied (the user refused).
	Decline bool
	// TokenFields: more fields of the token answer (Strava's "athlete", an "id_token" …).
	TokenFields map[string]any
	// Dynamic: POST <prefix>/register registers clients (RFC 7591); a registered client's id (and
	// its secret, if it got one) is accepted besides ClientID.
	Dynamic bool
	// Resource: when set, authorize and token require the resource parameter (RFC 8707) to be it.
	Resource string

	issued   int
	codes    map[string]oauthCode
	access   map[string]bool
	refresh  map[string]bool
	revokedT map[string]bool
	clients  map[string]string // registered: id → secret ("" a public client)
}

type oauthCode struct{ redirectURI, challenge, method string }

// Mount registers the endpoints under prefix: GET <prefix>/authorize (redirects to redirect_uri
// with a code and the state at once: the user approves), POST <prefix>/token (authorization_code,
// refresh_token), POST <prefix>/revoke, POST <prefix>/register (with Dynamic), and the metadata
// (RFC 8414) at GET /.well-known/oauth-authorization-server<prefix>: the issuer is the fake's URL
// and prefix.
func (o *OAuth) Mount(s *Server, prefix string) {
	o.codes, o.access, o.refresh, o.revokedT, o.clients = map[string]oauthCode{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]string{}
	s.HandleFunc("GET "+prefix+"/authorize", o.authorize)
	s.HandleFunc("POST "+prefix+"/token", o.token)
	s.HandleFunc("POST "+prefix+"/revoke", o.revoke)
	s.HandleFunc("POST "+prefix+"/register", o.register)
	s.HandleFunc("GET /.well-known/oauth-authorization-server"+prefix, func(w http.ResponseWriter, r *http.Request) {
		JSON(w, http.StatusOK, o.Metadata(s.URL+prefix))
	})
}

// Metadata: the authorization server's metadata (RFC 8414) of the issuer (the fake's URL and the
// prefix of Mount).
func (o *OAuth) Metadata(issuer string) map[string]any {
	m := map[string]any{
		"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token",
		"revocation_endpoint": issuer + "/revoke", "response_types_supported": []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256", "plain"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post", "none"},
	}
	if o.Dynamic {
		m["registration_endpoint"] = issuer + "/register"
	}
	if o.Scope != "" {
		m["scopes_supported"] = strings.Fields(o.Scope)
	}
	return m
}

// Registered: the clients registered dynamically, id → secret (call under Do).
func (o *OAuth) Registered() map[string]string { return o.clients }

// register: RFC 7591 — a client with a secret unless it asks for token_endpoint_auth_method none.
func (o *OAuth) register(w http.ResponseWriter, r *http.Request) {
	if !o.Dynamic {
		Error(w, http.StatusNotFound, map[string]string{"error": "fake oauth: no dynamic registration"})
		return
	}
	var in struct {
		RedirectURIs []string `json:"redirect_uris"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
		Name         string   `json:"client_name"`
	}
	if err := ReadJSON(r, &in); err != nil || len(in.RedirectURIs) == 0 {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "redirect_uris are required")
		return
	}
	o.issued++
	id := "fake-client-" + strconv.Itoa(o.issued)
	out := map[string]any{"client_id": id, "redirect_uris": in.RedirectURIs, "client_name": in.Name}
	secret := ""
	if in.AuthMethod != "none" {
		secret = "fake-secret-" + strconv.Itoa(o.issued)
		out["client_secret"] = secret
		if in.AuthMethod == "" {
			in.AuthMethod = "client_secret_basic"
		}
	}
	out["token_endpoint_auth_method"] = in.AuthMethod
	o.clients[id] = secret
	JSON(w, http.StatusCreated, out)
}

// knownClient: ClientID or a registered client (any id when neither is set).
func (o *OAuth) knownClient(id string) bool {
	if _, ok := o.clients[id]; ok {
		return true
	}
	if o.ClientID == "" {
		return !o.Dynamic
	}
	return id == o.ClientID
}

// Valid reports whether the request carries a token this server issued and nobody revoked
// ("Bearer <token>", or Yandex's "OAuth <token>"). Call it from the fake's handlers.
func (o *OAuth) Valid(r *http.Request) bool {
	auth := r.Header.Get("Authorization")
	for _, scheme := range []string{"Bearer ", "OAuth "} {
		if t, ok := strings.CutPrefix(auth, scheme); ok {
			return o.access[t] && !o.Revoked && !o.revokedT[t]
		}
	}
	return false
}

// Authorize opens the authorize URL the client under test built (as a browser would, without
// following the redirect) and returns where the fake sends the browser back: the client's
// callback with the code and the state.
func (o *OAuth) Authorize(t testing.TB, authorizeURL string) string {
	t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(authorizeURL)
	if err != nil {
		t.Fatalf("fakex: authorize: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("fakex: authorize answered %d", resp.StatusCode)
	}
	return resp.Header.Get("Location")
}

func (o *OAuth) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	back, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || !back.IsAbs() {
		http.Error(w, "fakex oauth: redirect_uri is not an absolute URL", http.StatusBadRequest)
		return
	}
	if !o.knownClient(q.Get("client_id")) {
		http.Error(w, "fakex oauth: unknown client_id", http.StatusBadRequest)
		return
	}
	if o.Resource != "" && q.Get("resource") != o.Resource {
		http.Error(w, "fakex oauth: resource must be "+o.Resource, http.StatusBadRequest)
		return
	}
	if q.Get("response_type") != "code" {
		http.Error(w, "fakex oauth: response_type must be code", http.StatusBadRequest)
		return
	}
	v := back.Query()
	if o.Decline {
		v.Set("error", "access_denied")
	} else {
		o.issued++
		code := "fake-code-" + strconv.Itoa(o.issued)
		method := q.Get("code_challenge_method")
		if method == "" && q.Get("code_challenge") != "" {
			method = "plain"
		}
		o.codes[code] = oauthCode{redirectURI: q.Get("redirect_uri"), challenge: q.Get("code_challenge"), method: method}
		v.Set("code", code)
	}
	if st := q.Get("state"); st != "" {
		v.Set("state", st)
	}
	back.RawQuery = v.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func oauthError(w http.ResponseWriter, status int, code, description string) {
	body := map[string]string{"error": code}
	if description != "" {
		body["error_description"] = description
	}
	JSON(w, status, body)
}

func (o *OAuth) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "")
		return
	}
	if !o.clientOK(r) {
		oauthError(w, http.StatusUnauthorized, "invalid_client", "")
		return
	}
	f := r.PostForm
	if o.Resource != "" && f.Get("resource") != o.Resource {
		oauthError(w, http.StatusBadRequest, "invalid_target", "resource must be "+o.Resource)
		return
	}
	var refresh string
	switch f.Get("grant_type") {
	case "authorization_code":
		code := f.Get("code")
		verifier := f.Get("code_verifier")
		if code != "" && code == o.StaticCode {
			if verifier == "" {
				oauthError(w, http.StatusBadRequest, "invalid_grant", "code_verifier is missing")
				return
			}
		} else {
			c, ok := o.codes[code]
			if !ok {
				oauthError(w, http.StatusBadRequest, "invalid_grant", "unknown or used code")
				return
			}
			delete(o.codes, code) // once
			if f.Get("redirect_uri") != "" && f.Get("redirect_uri") != c.redirectURI {
				oauthError(w, http.StatusBadRequest, "invalid_grant", "redirect_uri differs from the authorize request's")
				return
			}
			if !pkceOK(c, verifier) {
				oauthError(w, http.StatusBadRequest, "invalid_grant", "code_verifier does not match the challenge")
				return
			}
		}
		o.issued++
		refresh = "fake-rt-" + strconv.Itoa(o.issued)
		o.refresh[refresh] = true
	case "refresh_token":
		refresh = f.Get("refresh_token")
		if o.Revoked || !o.refresh[refresh] {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "Token has been expired or revoked.")
			return
		}
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "")
		return
	}
	o.issued++
	access := "fake-at-" + strconv.Itoa(o.issued)
	o.access[access] = true
	expires := o.ExpiresIn
	if expires == 0 {
		expires = 3600
	}
	body := map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": expires, "refresh_token": refresh}
	if o.Scope != "" {
		body["scope"] = o.Scope
	}
	for k, v := range o.TokenFields {
		body[k] = v
	}
	JSON(w, http.StatusOK, body)
}

func (o *OAuth) revoke(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	t := r.PostForm.Get("token")
	if t == "" {
		t = r.URL.Query().Get("token") // Google takes it in the query too
	}
	o.revokedT[t] = true
	if o.refresh[t] {
		delete(o.refresh, t)
	}
	w.WriteHeader(http.StatusOK)
}

// RevokedToken: whether the token was revoked through the revoke endpoint (call under Do).
func (o *OAuth) RevokedToken(token string) bool { return o.revokedT[token] }

func (o *OAuth) clientOK(r *http.Request) bool {
	id, secret, ok := r.BasicAuth()
	if ok {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if want, registered := o.clients[id]; registered {
		return want == "" || secret == want
	}
	if o.ClientSecret == "" && o.ClientID == "" {
		return !o.Dynamic || id == ""
	}
	return (o.ClientID == "" || id == o.ClientID) && (o.ClientSecret == "" || secret == o.ClientSecret)
}

func pkceOK(c oauthCode, verifier string) bool {
	switch c.method {
	case "":
		return true // the client did not use PKCE
	case "plain":
		return verifier == c.challenge
	case "S256":
		sum := sha256.Sum256([]byte(verifier))
		return base64.RawURLEncoding.EncodeToString(sum[:]) == c.challenge
	}
	return false
}
