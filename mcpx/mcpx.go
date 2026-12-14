// Package mcpx is the MCP endpoint of a project (official Go SDK, Streamable HTTP, stateless):
// an agent (Claude Code or another MCP client) authenticates with a personal access token
// (apitoken) and every request gets a server whose tools are bound to the token's owner, so a
// tool never sees another user's data.
//
//	mux.Handle("/mcp", mcpx.Handler(mcpx.Options{
//		Name: "money", Version: version, Instructions: instructions,
//		Tokens: tokens, Hint: "create one at " + publicURL + "/tokens", Log: log,
//		Tools: func(s *mcp.Server, owner string) {
//			t := &tools{store: st, userID: owner}
//			mcp.AddTool(s, &mcp.Tool{Name: "list_accounts", Description: "…", Annotations: mcpx.ReadOnly}, t.listAccounts)
//		},
//	}))
//
// The endpoint uses no cookies: keep it outside the CSRF protection of the pages (the SDK checks
// cross-origin requests and DNS rebinding itself) and outside httpx.ErrorPages.
package mcpx

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/grey0ne/go_utils/apitoken"
)

// Options of the endpoint.
type Options struct {
	Name         string // the server's name (the project)
	Version      string
	Instructions string // how the tools fit together, for the agent
	// Tools registers the tools of one request's server, bound to the owner of its token.
	Tools func(s *mcp.Server, owner string)
	// ScopedTools instead of Tools: bound to the owner and the scope of the token (a store with
	// apitoken.Options.ScopeColumn, e.g. the organization the token was issued in).
	ScopedTools func(s *mcp.Server, owner, scope string)
	Tokens      *apitoken.Store
	// Hint: where a user issues a token, in the 401 answer ("create one at https://…/tokens").
	Hint string
	Log  *slog.Logger
}

// Handler is the endpoint: bearer token, then a stateless server per request (JSON responses,
// no sessions to keep: any replica answers).
func Handler(o Options) http.Handler {
	if (o.Tools == nil) == (o.ScopedTools == nil) || o.Tokens == nil || o.Name == "" {
		panic("mcpx: Name, Tokens and one of Tools and ScopedTools are required")
	}
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		owner := apitoken.OwnerFrom(r.Context())
		if owner == "" {
			return nil
		}
		s := mcp.NewServer(&mcp.Implementation{Name: o.Name, Version: o.Version}, &mcp.ServerOptions{Instructions: o.Instructions})
		if o.ScopedTools != nil {
			o.ScopedTools(s, owner, apitoken.ScopeFrom(r.Context()))
		} else {
			o.Tools(s, owner)
		}
		return s
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return o.Tokens.Require(o.Name, o.Hint, log.Error)(withoutDeadlines(h))
}

// withoutDeadlines lifts the server's read and write timeouts (httpx.Serve: 30 s) for an MCP
// request: a client's "subscriptions/listen" (SEP-2575) streams for as long as it listens, and
// a tool may run long. With the timeouts the server cut the stream every 30 s mid-response
// (the balancer logged "ReverseProxy read error during body copy: unexpected EOF") and the
// client reconnected and listed the tools again. The request ends when the client goes.
func withoutDeadlines(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})
		_ = rc.SetReadDeadline(time.Time{})
		h.ServeHTTP(w, r)
	})
}

var no = false

// Annotations of the tools: what the agent's client may run without asking.
var (
	// ReadOnly: the tool changes nothing.
	ReadOnly = &mcp.ToolAnnotations{ReadOnlyHint: true}
	// Change: changes data, not destructively, the same call twice is the same as once.
	Change = &mcp.ToolAnnotations{DestructiveHint: &no, IdempotentHint: true}
	// Add: adds data (not destructive), each call adds again.
	Add = &mcp.ToolAnnotations{DestructiveHint: &no}
	// Destructive: removes or overwrites data; repeating it changes nothing more.
	Destructive = &mcp.ToolAnnotations{IdempotentHint: true}
)

// ClaudeCommand is the command that connects Claude Code to the endpoint, for the tokens page:
// in the user scope, so the server is available in every directory, not only the current one.
func ClaudeCommand(name, url, token string) string {
	return "claude mcp add --scope user --transport http " + name + " " + url + ` --header "Authorization: Bearer ` + token + `"`
}
