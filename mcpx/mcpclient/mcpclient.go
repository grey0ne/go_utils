// Package mcpclient is a client of other MCP servers (Streamable HTTP): a project calls the tools
// of a server its users connect (a personal or shared connection), with no token, a bearer token
// or an OAuth access token (oauth.go: the MCP authorization flow — RFC 9728 discovery from the
// 401, RFC 8414 metadata, RFC 7591 registration, PKCE S256, RFC 8707 resource, refresh).
//
//	c := mcpclient.New(mcpclient.Options{Name: "money", Version: version,
//		Guard: mcpclient.Guard{AllowHTTP: dev}})          // only public addresses, https
//	tools, err := c.ListTools(ctx, mcpclient.Server{URL: u, Token: token})
//	res, err := c.CallTool(ctx, mcpclient.Server{URL: u, Token: token}, "search", args)
//	var ua *mcpclient.UnauthorizedError                  // the token is refused (401): refresh or ask
//	if errors.As(err, &ua) { … }
//
// Every operation connects (initialize), makes its request and closes: no sessions are kept, so
// any instance of the project serves any call. The server is untrusted: every response body is
// limited (MaxResponse), every operation bounded (Timeout), the addresses dialed are checked by
// the Guard after DNS resolution and on every redirect, and the token is sent only to the
// server's own origin. A tool's text is the server's: a project shows it to a model as data.
//
// Metrics: mcp_client_requests_total{method, result} and mcp_client_request_duration_seconds{method}
// (method tools/list or tools/call; result ok, tool_error, unauthorized, error).
//
// Tests use the fake server of mcpclienttest (none, bearer or OAuth).
package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/VictoriaMetrics/metrics"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// Defaults of Options.
const (
	DefaultTimeout     = 60 * time.Second
	DefaultMaxResponse = 4 << 20
	// MaxTools: the most tools ListTools reads (a server listing more is cut there).
	MaxTools = 500
)

// Options of a Client.
type Options struct {
	// Name and Version of the client in the initialize request (the project).
	Name, Version string
	// Guard: the URLs and addresses the client may reach (the zero Guard: https, public addresses).
	Guard Guard
	// Timeout of one operation, connecting included (default DefaultTimeout).
	Timeout time.Duration
	// MaxResponse: the largest body of one HTTP response in bytes (default DefaultMaxResponse).
	MaxResponse int64
	// Transport under the guard (tests; default a clone of http.DefaultTransport without a proxy).
	// A transport of its own must dial through Guard.DialContext to keep the address checks.
	Transport http.RoundTripper
}

// Client of MCP servers: safe for concurrent use.
type Client struct {
	o    Options
	http *http.Client
}

// New is a client with the options.
func New(o Options) *Client {
	if o.Name == "" {
		o.Name = "go_utils-mcpclient"
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if o.MaxResponse <= 0 {
		o.MaxResponse = DefaultMaxResponse
	}
	c := &Client{o: o}
	c.http = o.Guard.client(o.Transport, o.MaxResponse)
	return c
}

// HTTP is the guarded HTTP client of the OAuth requests and the MCP requests (limits applied).
func (c *Client) HTTP() *http.Client { return c.http }

// Guard is the client's.
func (c *Client) Guard() Guard { return c.o.Guard }

// Server is one server and the credential of the caller.
type Server struct {
	// URL of the MCP endpoint (Streamable HTTP).
	URL string
	// Token: the bearer token (a personal token or an OAuth access token); "" for none.
	Token string
}

// Tool is a tool a server offers.
type Tool struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	// InputSchema: the JSON schema of the arguments (an object schema; {"type":"object"} when the
	// server gave none).
	InputSchema json.RawMessage `json:"input_schema"`
	// ReadOnly, Destructive: the server's hints (untrusted, informative only).
	ReadOnly    bool `json:"read_only,omitempty"`
	Destructive bool `json:"destructive,omitempty"`
}

// Result of a tool call.
type Result struct {
	// Text: the text content (an embedded text resource's text too); other content is named in
	// brackets ("[image/png content]"); the structured content as JSON when there is no text.
	Text string
	// IsError: the tool reported an error (its text says which).
	IsError bool
}

// UnauthorizedError: the server answered 401 (no token, or one it no longer takes) or 403 (a
// scope missing). Its challenge (WWW-Authenticate) points at the OAuth metadata.
type UnauthorizedError struct {
	Status int
	// ResourceMetadata: the challenge's resource_metadata (RFC 9728 §5.1), "" without one.
	ResourceMetadata string
	// Scope the server asks for ("" none); Code: the challenge's error (invalid_token,
	// insufficient_scope).
	Scope, Code string
}

func (e *UnauthorizedError) Error() string {
	s := fmt.Sprintf("mcp: the server refused the credentials (%d)", e.Status)
	if e.Code != "" {
		s += ": " + e.Code
	}
	return s
}

// ErrTooLarge: a response body was larger than MaxResponse.
var ErrTooLarge = errors.New("mcp: the server's response is too large")

// ListTools: the server's tools (at most MaxTools, in its order).
func (c *Client) ListTools(ctx context.Context, s Server) (tools []Tool, err error) {
	defer observe("tools/list", time.Now(), &err, nil)
	err = c.session(ctx, s, func(ctx context.Context, cs *mcp.ClientSession) error {
		for t, err := range cs.Tools(ctx, nil) {
			if err != nil {
				return err
			}
			tools = append(tools, convertTool(t))
			if len(tools) >= MaxTools {
				break
			}
		}
		return nil
	})
	return tools, err
}

func convertTool(t *mcp.Tool) Tool {
	out := Tool{Name: t.Name, Title: t.Title, Description: t.Description}
	if a := t.Annotations; a != nil {
		out.ReadOnly = a.ReadOnlyHint
		out.Destructive = !a.ReadOnlyHint && (a.DestructiveHint == nil || *a.DestructiveHint)
		if out.Title == "" {
			out.Title = a.Title
		}
	}
	if t.InputSchema != nil {
		if b, err := json.Marshal(t.InputSchema); err == nil && len(b) > 0 && b[0] == '{' {
			out.InputSchema = b
		}
	}
	if out.InputSchema == nil {
		out.InputSchema = json.RawMessage(`{"type":"object"}`)
	}
	return out
}

// CallTool calls a tool with arguments (a JSON object; nil: {}). A tool's own failure is a Result
// with IsError, not an error.
func (c *Client) CallTool(ctx context.Context, s Server, name string, args json.RawMessage) (res Result, err error) {
	defer observe("tools/call", time.Now(), &err, &res)
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	err = c.session(ctx, s, func(ctx context.Context, cs *mcp.ClientSession) error {
		out, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			return err
		}
		res = Result{Text: resultText(out), IsError: out.IsError}
		return nil
	})
	return res, err
}

func resultText(r *mcp.CallToolResult) string {
	var parts []string
	for _, c := range r.Content {
		switch v := c.(type) {
		case *mcp.TextContent:
			parts = append(parts, v.Text)
		case *mcp.ImageContent:
			parts = append(parts, "["+v.MIMEType+" image]")
		case *mcp.AudioContent:
			parts = append(parts, "["+v.MIMEType+" audio]")
		case *mcp.ResourceLink:
			parts = append(parts, "[resource "+v.URI+"]")
		case *mcp.EmbeddedResource:
			if v.Resource != nil && v.Resource.Text != "" {
				parts = append(parts, v.Resource.Text)
			} else if v.Resource != nil {
				parts = append(parts, "[resource "+v.Resource.URI+"]")
			}
		}
	}
	if len(parts) == 0 && r.StructuredContent != nil {
		if b, err := json.Marshal(r.StructuredContent); err == nil {
			return string(b)
		}
	}
	return strings.Join(parts, "\n")
}

// session connects, runs fn and closes, within the timeout; a refusal of the credentials is an
// *UnauthorizedError, a body past the limit ErrTooLarge.
func (c *Client) session(ctx context.Context, s Server, fn func(context.Context, *mcp.ClientSession) error) error {
	if err := c.o.Guard.CheckURL(s.URL); err != nil {
		return err
	}
	u, _ := url.Parse(s.URL)
	ctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()
	tr := &credentials{base: c.http.Transport, origin: origin(u), token: s.Token}
	hc := &http.Client{Transport: tr, CheckRedirect: c.http.CheckRedirect}
	cl := mcp.NewClient(&mcp.Implementation{Name: c.o.Name, Version: c.o.Version}, nil)
	cs, err := cl.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: s.URL, HTTPClient: hc, MaxRetries: -1, DisableStandaloneSSE: true}, nil)
	if err == nil {
		err = fn(ctx, cs)
		_ = cs.Close()
	}
	if err == nil {
		return nil
	}
	if ua := tr.refused(); ua != nil {
		return ua
	}
	if errors.Is(err, ErrTooLarge) || tr.tooLarge() {
		return ErrTooLarge
	}
	if ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
		return fmt.Errorf("%w: %v", ctx.Err(), err)
	}
	return err
}

// credentials adds the token to the requests of the server's origin only (never to a redirect's
// other host) and records a refusal.
type credentials struct {
	base   http.RoundTripper
	origin string
	token  string

	mu  sync.Mutex
	ua  *UnauthorizedError
	big bool
}

func (t *credentials) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Del("Authorization")
	if t.token != "" && origin(r.URL) == t.origin {
		r.Header.Set("Authorization", "Bearer "+t.token)
	}
	resp, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		ua := ParseChallenge(resp.Header.Values("WWW-Authenticate"))
		ua.Status = resp.StatusCode
		if resp.StatusCode == http.StatusUnauthorized || ua.Code == "insufficient_scope" || ua.Code == "invalid_token" {
			t.mu.Lock()
			t.ua = ua
			t.mu.Unlock()
		}
	}
	if lb, ok := resp.Body.(*limitedBody); ok {
		lb.onLimit = func() { t.mu.Lock(); t.big = true; t.mu.Unlock() }
	}
	return resp, nil
}

func (t *credentials) refused() *UnauthorizedError {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ua
}

func (t *credentials) tooLarge() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.big
}

func origin(u *url.URL) string { return strings.ToLower(u.Scheme + "://" + u.Host) }

// ParseChallenge reads the Bearer challenge of WWW-Authenticate values (RFC 6750 §3, RFC 9728
// §5.1): resource_metadata, scope, error. Other schemes and malformed values give an empty one.
func ParseChallenge(values []string) *UnauthorizedError {
	out := &UnauthorizedError{}
	challenges, err := oauthex.ParseWWWAuthenticate(values)
	if err != nil {
		return out
	}
	for _, c := range challenges {
		if c.Scheme == "bearer" {
			out.ResourceMetadata, out.Scope, out.Code = c.Params["resource_metadata"], c.Params["scope"], c.Params["error"]
			break
		}
	}
	return out
}

// limitedBody fails a read past the limit with ErrTooLarge.
type limitedBody struct {
	r       io.ReadCloser
	left    int64
	onLimit func()
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		if b.onLimit != nil {
			b.onLimit()
		}
		return 0, ErrTooLarge
	}
	if int64(len(p)) > b.left {
		p = p[:b.left+1] // one byte more tells a body of exactly the limit from a longer one
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	if b.left < 0 {
		if b.onLimit != nil {
			b.onLimit()
		}
		return n - 1, ErrTooLarge
	}
	return n, err
}

func (b *limitedBody) Close() error { return b.r.Close() }

// limitTransport wraps every response body in a limitedBody.
type limitTransport struct {
	base http.RoundTripper
	max  int64
}

func (t limitTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	resp.Body = &limitedBody{r: resp.Body, left: t.max}
	return resp, nil
}

func observe(method string, start time.Time, err *error, res *Result) {
	result := "ok"
	var ua *UnauthorizedError
	switch {
	case *err != nil && errors.As(*err, &ua):
		result = "unauthorized"
	case *err != nil:
		result = "error"
	case res != nil && res.IsError:
		result = "tool_error"
	}
	metrics.GetOrCreateCounter(`mcp_client_requests_total{method="` + method + `",result="` + result + `"}`).Inc()
	metrics.GetOrCreateHistogram(`mcp_client_request_duration_seconds{method="` + method + `"}`).UpdateDuration(start)
}
