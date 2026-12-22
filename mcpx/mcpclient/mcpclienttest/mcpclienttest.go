// Package mcpclienttest is a fake MCP server (Streamable HTTP, on fakex) for the tests of the
// projects that call other MCP servers (mcpclient): its tools are the test's, it takes no token, a
// bearer token or OAuth tokens (fakex.OAuth with the MCP authorization's metadata: the 401
// challenge, RFC 9728 protected resource metadata, RFC 8414, dynamic registration), and it keeps
// a journal of the tool calls with the token each was made with.
//
//	f := mcpclienttest.New().Start(t)            // no authorization, the tool "echo"
//	f := mcpclienttest.NewBearer("tok").Start(t) // Authorization: Bearer tok
//	f := mcpclienttest.NewOAuth().Start(t)       // OAuth (f.OAuth), dynamic registration on
//	f.Do(func() { f.Tools = append(f.Tools, mcpclienttest.Tool{Name: "search", …}) })
//	url := f.Endpoint()                          // f.URL + "/mcp"
//	f.Do(func() { calls = f.ToolCalls })
package mcpclienttest

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/grey0ne/go_utils/fakex"
)

// Path of the MCP endpoint.
const Path = "/mcp"

// Tool is a tool of the fake.
type Tool struct {
	Name, Description string
	// Schema of the arguments (nil: an object of any properties).
	Schema map[string]any
	// ReadOnly: the readOnlyHint annotation.
	ReadOnly bool
	// Result: the tool's text and whether it is an error (nil: the arguments as JSON).
	Result func(args map[string]any) (string, bool)
}

// ToolCall is a call the fake got.
type ToolCall struct {
	Name string
	Args map[string]any
	// Token: the bearer token of the request ("" none).
	Token string
}

// Fake is the MCP server.
type Fake struct {
	*fakex.Server
	// Tokens: the bearer tokens accepted (none: no token needed, unless OAuth).
	Tokens []string
	// OAuth: the tokens of its authorization server are required (nil: none).
	OAuth *fakex.OAuth
	// Scope: the scope of the 401's challenge ("" none).
	Scope string
	// NoResourceMetadata: the 401 names no resource_metadata and the well-known document is
	// missing (the 2025-03-26 revision: the server's origin is the authorization server).
	NoResourceMetadata bool
	Tools              []Tool
	ToolCalls          []ToolCall
}

// Echo: the tool echo — its "text" argument back.
var Echo = Tool{Name: "echo", Description: "Echo the text back.", ReadOnly: true,
	Schema: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}, "required": []string{"text"}},
	Result: func(args map[string]any) (string, bool) {
		s, _ := args["text"].(string)
		return s, false
	}}

// New is a server without authorization with the tool echo.
func New() *Fake {
	f := &Fake{Server: fakex.New("mcp"), Tools: []Tool{Echo}}
	h := mcp.NewStreamableHTTPHandler(f.server, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	f.Handle("POST "+Path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !f.authorized(r) {
			f.unauthorized(w)
			return
		}
		h.ServeHTTP(w, r)
	}))
	f.Handle("GET "+Path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed) // no standalone stream
	}))
	f.Handle("DELETE "+Path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	f.HandleFunc("GET /.well-known/oauth-protected-resource"+Path, f.resourceMetadata)
	return f
}

// NewBearer: a server taking the bearer tokens.
func NewBearer(tokens ...string) *Fake {
	f := New()
	f.Tokens = tokens
	return f
}

// NewOAuth: a server of OAuth tokens, its authorization server at /oauth (dynamic registration
// on, the resource the endpoint's URL).
func NewOAuth() *Fake {
	f := New()
	f.OAuth = &fakex.OAuth{Dynamic: true}
	f.OAuth.Mount(f.Server, "/oauth")
	return f
}

// Start serves the fake for the test (fakex.Server.Start) and, with OAuth, sets its Resource.
func (f *Fake) Start(t testing.TB) *Fake {
	t.Helper()
	f.Server.Start(t)
	if f.OAuth != nil {
		f.OAuth.Resource = f.Endpoint()
	}
	return f
}

// Endpoint: the URL of the MCP endpoint.
func (f *Fake) Endpoint() string { return f.URL + Path }

func token(r *http.Request) string {
	t, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return t
}

func (f *Fake) authorized(r *http.Request) bool {
	switch {
	case f.OAuth != nil:
		return f.OAuth.Valid(r)
	case len(f.Tokens) > 0:
		return slices.Contains(f.Tokens, token(r))
	}
	return true
}

func (f *Fake) unauthorized(w http.ResponseWriter) {
	ch := `Bearer realm="fake"`
	if f.OAuth != nil && !f.NoResourceMetadata {
		ch += `, resource_metadata="` + f.URL + `/.well-known/oauth-protected-resource` + Path + `"`
	}
	if f.Scope != "" {
		ch += `, scope="` + f.Scope + `"`
	}
	w.Header().Set("WWW-Authenticate", ch)
	fakex.Error(w, http.StatusUnauthorized, map[string]any{"error": "invalid_token"})
}

func (f *Fake) resourceMetadata(w http.ResponseWriter, r *http.Request) {
	if f.OAuth == nil || f.NoResourceMetadata {
		fakex.Error(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	fakex.JSON(w, http.StatusOK, map[string]any{"resource": f.Endpoint(), "authorization_servers": []string{f.URL + "/oauth"},
		"bearer_methods_supported": []string{"header"}})
}

// server: the SDK server of a request, with the fake's tools as they are now (under the lock:
// the request runs in ServeHTTP).
func (f *Fake) server(r *http.Request) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"}, nil)
	tok := token(r)
	for _, t := range f.Tools {
		schema := t.Schema
		if schema == nil {
			schema = map[string]any{"type": "object"}
		}
		tool := &mcp.Tool{Name: t.Name, Description: t.Description, InputSchema: schema}
		if t.ReadOnly {
			tool.Annotations = &mcp.ToolAnnotations{ReadOnlyHint: true}
		}
		s.AddTool(tool, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args map[string]any
			_ = json.Unmarshal(req.Params.Arguments, &args)
			f.ToolCalls = append(f.ToolCalls, ToolCall{Name: t.Name, Args: args, Token: tok})
			var text string
			var isErr bool
			if t.Result != nil {
				text, isErr = t.Result(args)
			} else {
				b, _ := json.Marshal(args)
				text = string(b)
			}
			return &mcp.CallToolResult{IsError: isErr, Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
		})
	}
	return s
}
