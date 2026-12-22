package mcpclient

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
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// The OAuth side of a connection, as the MCP authorization specification has it, split in steps a
// web server runs across requests (the user's browser goes to the authorization server between
// them, and the callback may reach another instance): nothing is kept in memory, the project
// stores what a step returns (Metadata, ClientInfo, the Authorization's state and verifier, the
// Token) and gives it to the next.
//
//	meta, err := c.Discover(ctx, serverURL)                  // 401 → RFC 9728 → RFC 8414
//	client, err := c.Register(ctx, meta, "Money", redirectURI) // RFC 7591, or the administrator's
//	auth, err := mcpclient.Authorize(meta, client, redirectURI) // PKCE S256, state, resource
//	… redirect the browser to auth.URL; the callback:
//	code, err := mcpclient.CallbackCode(r.URL.Query(), auth.State)
//	tok, err := c.Exchange(ctx, meta, client, redirectURI, code, auth.Verifier)
//	tok, err = c.Refresh(ctx, meta, client, tok.RefreshToken) // ErrInvalidGrant: authorize again
//
// Every request goes through the client's Guard; every URL of the metadata is checked by it too.

// Metadata: what Discover found.
type Metadata struct {
	// Resource: the protected resource's identifier, sent as RFC 8707's resource.
	Resource string `json:"resource"`
	// Scope to request ("" for none): the challenge's, else the resource's scopes_supported.
	Scope  string     `json:"scope,omitempty"`
	Server AuthServer `json:"server"`
}

// AuthServer: the authorization server's metadata (RFC 8414), the fields the flow uses.
type AuthServer struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	RegistrationEndpoint              string   `json:"registration_endpoint,omitempty"`
	ScopesSupported                   []string `json:"scopes_supported,omitempty"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported,omitempty"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported,omitempty"`
}

// ClientInfo: the client at the authorization server — registered dynamically or given by an
// administrator. Secret "" for a public client.
type ClientInfo struct {
	ID     string `json:"client_id"`
	Secret string `json:"client_secret,omitempty"`
	// AuthMethod at the token endpoint: client_secret_basic, client_secret_post or none
	// (default: basic with a secret, none without).
	AuthMethod string `json:"auth_method,omitempty"`
}

// Token: the tokens of one user.
type Token struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Expiry       time.Time `json:"expiry,omitzero"`
	Scope        string    `json:"scope,omitempty"`
}

// Expired: the access token's expiry is within leeway (a token without one never expires).
func (t Token) Expired(now time.Time, leeway time.Duration) bool {
	return !t.Expiry.IsZero() && !now.Add(leeway).Before(t.Expiry)
}

// Authorization: the start of the flow — the URL the browser opens and what the callback needs.
type Authorization struct {
	URL      string
	State    string
	Verifier string
}

// OAuthError: the authorization server's error answer (RFC 6749 §5.2).
type OAuthError struct {
	Status      int
	Code        string
	Description string
}

func (e *OAuthError) Error() string {
	s := fmt.Sprintf("oauth: %s (%d)", e.Code, e.Status)
	if e.Description != "" {
		s += ": " + e.Description
	}
	return s
}

// Is: an invalid_grant error is ErrInvalidGrant.
func (e *OAuthError) Is(target error) bool {
	return target == ErrInvalidGrant && e.Code == "invalid_grant"
}

var (
	// ErrInvalidGrant: the refresh token (or the code) is no longer valid: the user authorizes again.
	ErrInvalidGrant = errors.New("oauth: invalid_grant")
	// ErrNoAuth: the server took a request without a token: it needs no authorization.
	ErrNoAuth = errors.New("mcp: the server does not ask for authorization")
	// ErrNoPKCE: the authorization server does not support PKCE S256 (the MCP specification
	// forbids going on without it).
	ErrNoPKCE = errors.New("oauth: the authorization server does not support PKCE S256")
	// ErrState: the callback's state is not the authorization's.
	ErrState = errors.New("oauth: the state of the callback does not match")
)

// maxMetadata: the largest metadata document read.
const maxMetadata = 1 << 20

// Discover: the authorization of a server — its 401's challenge (asked without a token), the
// protected resource metadata (RFC 9728: the challenge's resource_metadata, else the well-known
// URLs of the server's path and root), the authorization server's metadata (RFC 8414, then
// OpenID Connect discovery), PKCE S256 required. A server without the resource metadata (the
// 2025-03-26 revision) has its origin as the authorization server.
func (c *Client) Discover(ctx context.Context, serverURL string) (Metadata, error) {
	if err := c.o.Guard.CheckURL(serverURL); err != nil {
		return Metadata{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()
	ch, err := c.challenge(ctx, serverURL)
	if err != nil {
		return Metadata{}, err
	}
	su, _ := url.Parse(serverURL)
	m := Metadata{Resource: canonical(su), Scope: ch.Scope}
	issuer := ""
	prm, err := c.resourceMetadata(ctx, su, ch.ResourceMetadata)
	switch {
	case err == nil:
		if !sameResource(prm.Resource, su) {
			return Metadata{}, fmt.Errorf("oauth: the resource metadata is of %q, not of %s", prm.Resource, m.Resource)
		}
		m.Resource = prm.Resource
		if len(prm.AuthorizationServers) == 0 {
			return Metadata{}, errors.New("oauth: the resource metadata names no authorization server")
		}
		issuer = prm.AuthorizationServers[0]
		if m.Scope == "" {
			m.Scope = strings.Join(prm.ScopesSupported, " ")
		}
	case errors.Is(err, errNotFound) && ch.ResourceMetadata == "":
		issuer = su.Scheme + "://" + su.Host
	default:
		return Metadata{}, err
	}
	if err := c.o.Guard.CheckURL(issuer); err != nil {
		return Metadata{}, fmt.Errorf("oauth: the authorization server: %w", err)
	}
	as, err := c.authServer(ctx, issuer)
	if err != nil {
		return Metadata{}, err
	}
	m.Server = as
	return m, nil
}

// challenge: the server's answer to an initialize without a token — its 401's challenge.
func (c *Client) challenge(ctx context.Context, serverURL string) (*UnauthorizedError, error) {
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},` +
		`"clientInfo":{"name":` + quote(c.o.Name) + `,"version":` + quote(c.o.Version) + `}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusUnauthorized {
		if resp.StatusCode < 300 {
			return nil, ErrNoAuth
		}
		return nil, fmt.Errorf("mcp: the server answered %d without a token", resp.StatusCode)
	}
	ua := ParseChallenge(resp.Header.Values("WWW-Authenticate"))
	ua.Status = resp.StatusCode
	return ua, nil
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

type protectedResource struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

var errNotFound = errors.New("oauth: no metadata")

func (c *Client) resourceMetadata(ctx context.Context, su *url.URL, fromChallenge string) (protectedResource, error) {
	var urls []string
	if fromChallenge != "" {
		urls = []string{fromChallenge}
	} else {
		base := su.Scheme + "://" + su.Host + "/.well-known/oauth-protected-resource"
		if p := strings.TrimRight(su.EscapedPath(), "/"); p != "" {
			urls = append(urls, base+p)
		}
		urls = append(urls, base)
	}
	var prm protectedResource
	for _, u := range urls {
		err := c.getJSON(ctx, u, &prm)
		if errors.Is(err, errNotFound) && fromChallenge == "" {
			continue
		}
		return prm, err
	}
	return prm, errNotFound
}

// authServer: RFC 8414 metadata of the issuer (with its path inserted after the well-known
// prefix), then OpenID Connect discovery; the issuer must be the one asked for.
func (c *Client) authServer(ctx context.Context, issuer string) (AuthServer, error) {
	iu, err := url.Parse(issuer)
	if err != nil {
		return AuthServer{}, err
	}
	origin := iu.Scheme + "://" + iu.Host
	p := strings.TrimRight(iu.EscapedPath(), "/")
	urls := []string{origin + "/.well-known/oauth-authorization-server" + p}
	if p != "" {
		urls = append(urls, origin+"/.well-known/openid-configuration"+p, origin+p+"/.well-known/openid-configuration")
	} else {
		urls = append(urls, origin+"/.well-known/openid-configuration")
	}
	for _, u := range urls {
		var as AuthServer
		err := c.getJSON(ctx, u, &as)
		if errors.Is(err, errNotFound) {
			continue
		}
		if err != nil {
			return AuthServer{}, err
		}
		if strings.TrimRight(as.Issuer, "/") != strings.TrimRight(issuer, "/") {
			return AuthServer{}, fmt.Errorf("oauth: the metadata's issuer %q is not %q", as.Issuer, issuer)
		}
		if !slices.Contains(as.CodeChallengeMethodsSupported, "S256") {
			return AuthServer{}, ErrNoPKCE
		}
		if as.AuthorizationEndpoint == "" || as.TokenEndpoint == "" {
			return AuthServer{}, errors.New("oauth: the metadata has no authorization or token endpoint")
		}
		for _, e := range []string{as.AuthorizationEndpoint, as.TokenEndpoint, as.RegistrationEndpoint} {
			if e == "" {
				continue
			}
			if err := c.o.Guard.CheckURL(e); err != nil {
				return AuthServer{}, fmt.Errorf("oauth: an endpoint of the metadata: %w", err)
			}
		}
		return as, nil
	}
	return AuthServer{}, fmt.Errorf("oauth: no authorization server metadata at %s", issuer)
}

// getJSON: a metadata document (errNotFound for a 4xx answer: the next URL is tried).
func (c *Client) getJSON(ctx context.Context, u string, v any) error {
	if err := c.o.Guard.CheckURL(u); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return errNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("oauth: %s answered %d", u, resp.StatusCode)
	}
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt != "application/json" {
		return fmt.Errorf("oauth: %s is not JSON", u)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMetadata)).Decode(v); err != nil {
		return fmt.Errorf("oauth: %s: %w", u, err)
	}
	return nil
}

// canonical: the server's URL as a resource identifier — lower-case scheme and host, no fragment,
// no trailing slash.
func canonical(u *url.URL) string {
	c := *u
	c.Scheme, c.Host, c.Fragment, c.RawFragment = strings.ToLower(u.Scheme), strings.ToLower(u.Host), "", ""
	c.Path, c.RawPath = strings.TrimRight(u.Path, "/"), ""
	return c.String()
}

// sameResource: the metadata's resource is the server's URL, or its origin or a parent path of it
// (servers name the resource without the endpoint's path).
func sameResource(resource string, server *url.URL) bool {
	ru, err := url.Parse(resource)
	if err != nil || !strings.EqualFold(ru.Scheme, server.Scheme) || !strings.EqualFold(ru.Host, server.Host) {
		return false
	}
	rp := strings.TrimRight(ru.Path, "/")
	sp := strings.TrimRight(server.Path, "/")
	return rp == "" || rp == sp || strings.HasPrefix(sp, rp+"/")
}

// Register: a client registered dynamically (RFC 7591): a public client (PKCE, no secret) when the
// token endpoint takes one, else one with a secret.
func (c *Client) Register(ctx context.Context, m Metadata, name, redirectURI string) (ClientInfo, error) {
	if m.Server.RegistrationEndpoint == "" {
		return ClientInfo{}, errors.New("oauth: the authorization server has no dynamic registration: an administrator gives a client id")
	}
	method := "client_secret_basic"
	if slices.Contains(m.Server.TokenEndpointAuthMethodsSupported, "none") {
		method = "none"
	}
	body, _ := json.Marshal(map[string]any{
		"client_name": name, "redirect_uris": []string{redirectURI}, "grant_types": []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"}, "token_endpoint_auth_method": method,
	})
	ctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()
	if err := c.o.Guard.CheckURL(m.Server.RegistrationEndpoint); err != nil {
		return ClientInfo{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.Server.RegistrationEndpoint, strings.NewReader(string(body)))
	if err != nil {
		return ClientInfo{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return ClientInfo{}, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadata))
	if err != nil {
		return ClientInfo{}, err
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return ClientInfo{}, oauthError(resp.StatusCode, b)
	}
	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		AuthMethod   string `json:"token_endpoint_auth_method"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.ClientID == "" {
		return ClientInfo{}, errors.New("oauth: the registration answered no client_id")
	}
	ci := ClientInfo{ID: out.ClientID, Secret: out.ClientSecret, AuthMethod: out.AuthMethod}
	if ci.AuthMethod == "" {
		ci.AuthMethod = method
	}
	return ci, nil
}

// Authorize: the authorization URL with a new state and PKCE verifier (S256), the resource and
// the scope.
func Authorize(m Metadata, cl ClientInfo, redirectURI string) (Authorization, error) {
	if m.Server.AuthorizationEndpoint == "" {
		return Authorization{}, errors.New("oauth: no authorization endpoint")
	}
	u, err := url.Parse(m.Server.AuthorizationEndpoint)
	if err != nil {
		return Authorization{}, err
	}
	a := Authorization{State: random(), Verifier: random() + random()}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", cl.ID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", a.State)
	q.Set("code_challenge", Challenge(a.Verifier))
	q.Set("code_challenge_method", "S256")
	q.Set("resource", m.Resource)
	if m.Scope != "" {
		q.Set("scope", m.Scope)
	}
	u.RawQuery = q.Encode()
	a.URL = u.String()
	return a, nil
}

// Challenge: the PKCE S256 challenge of a verifier (RFC 7636 §4.2).
func Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func random() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// CallbackCode: the code of the authorization's callback — its state must be the authorization's
// (ErrState), an error answer (the user declined) is an *OAuthError.
func CallbackCode(q url.Values, state string) (string, error) {
	if state == "" || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
		return "", ErrState
	}
	if e := q.Get("error"); e != "" {
		return "", &OAuthError{Code: e, Description: q.Get("error_description")}
	}
	code := q.Get("code")
	if code == "" {
		return "", &OAuthError{Code: "invalid_request", Description: "the callback has no code"}
	}
	return code, nil
}

// Exchange: the tokens of an authorization code (with the PKCE verifier and the resource).
func (c *Client) Exchange(ctx context.Context, m Metadata, cl ClientInfo, redirectURI, code, verifier string) (Token, error) {
	return c.token(ctx, m, cl, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirectURI},
		"code_verifier": {verifier}}, "")
}

// Refresh: new tokens of a refresh token (the old refresh token is kept when none is returned);
// ErrInvalidGrant when it is no longer valid.
func (c *Client) Refresh(ctx context.Context, m Metadata, cl ClientInfo, refreshToken string) (Token, error) {
	if refreshToken == "" {
		return Token{}, &OAuthError{Code: "invalid_grant", Description: "no refresh token"}
	}
	return c.token(ctx, m, cl, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}}, refreshToken)
}

func (c *Client) token(ctx context.Context, m Metadata, cl ClientInfo, form url.Values, oldRefresh string) (Token, error) {
	if err := c.o.Guard.CheckURL(m.Server.TokenEndpoint); err != nil {
		return Token{}, err
	}
	form.Set("resource", m.Resource)
	method := cl.AuthMethod
	if method == "" {
		method = "client_secret_basic"
		if cl.Secret == "" {
			method = "none"
		}
	}
	if method != "client_secret_basic" {
		form.Set("client_id", cl.ID)
	}
	if method == "client_secret_post" {
		form.Set("client_secret", cl.Secret)
	}
	ctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.Server.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if method == "client_secret_basic" {
		req.SetBasicAuth(url.QueryEscape(cl.ID), url.QueryEscape(cl.Secret))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return Token{}, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadata))
	if err != nil {
		return Token{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return Token{}, oauthError(resp.StatusCode, b)
	}
	var out struct {
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Scope        string `json:"scope"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.AccessToken == "" {
		return Token{}, errors.New("oauth: the token endpoint answered no access_token")
	}
	if out.TokenType != "" && !strings.EqualFold(out.TokenType, "bearer") {
		return Token{}, fmt.Errorf("oauth: the token type %q is not bearer", out.TokenType)
	}
	t := Token{AccessToken: out.AccessToken, RefreshToken: out.RefreshToken, Scope: out.Scope}
	if t.RefreshToken == "" {
		t.RefreshToken = oldRefresh
	}
	if out.ExpiresIn > 0 {
		t.Expiry = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	}
	return t, nil
}

func oauthError(status int, body []byte) error {
	var e struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &e)
	if e.Error == "" {
		e.Error = "http_" + fmt.Sprint(status)
	}
	return &OAuthError{Status: status, Code: e.Error, Description: e.Description}
}
