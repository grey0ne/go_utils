// Package mcpx is the MCP endpoint of a project (official Go SDK, Streamable HTTP, stateless):
// an agent (Claude Code or another MCP client) authenticates with a personal access token
// (apitoken) and every request gets a server whose tools are bound to the token's owner, so a
// tool never sees another user's data.
//
// The tools are a project's operations (apix.Set: described once, also its JSON API and its
// OpenAPI description when it has one), each bound to the caller of the request:
//
//	mux.Handle("/mcp", mcpx.Handler(mcpx.Options{
//		Name: "money", Version: version, Instructions: instructions,
//		Tokens: tokens, Hint: "create one at " + publicURL + "/tokens", Log: log,
//		Set: ops, // apix.Owner(ctx) in an operation is the token's owner
//	}))
//
// Tools/ScopedTools register SDK tools by hand instead (or besides).
//
// The endpoint uses no cookies: keep it outside the CSRF protection of the pages (the SDK checks
// cross-origin requests and DNS rebinding itself) and outside httpx.ErrorPages.
package mcpx

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/grey0ne/go_utils/apitoken"
	"github.com/grey0ne/go_utils/apix"
	"github.com/grey0ne/go_utils/tokenpage"
)

// Options of the endpoint.
type Options struct {
	Name         string // the server's name (the project)
	Version      string
	Instructions string // how the tools fit together, for the agent
	// Set: the operations, each a tool (its Kind the annotations, its types the schemas); its
	// Authorize runs for every request (failing: the server has no tools) and every call.
	Set *apix.Set
	// Tools registers the tools of one request's server, bound to the owner of its token.
	Tools func(s *mcp.Server, owner string)
	// ScopedTools instead of Tools: bound to the owner and the scope of the token (a store with
	// apitoken.Options.ScopeColumn, e.g. the organization the token was issued in).
	ScopedTools func(s *mcp.Server, owner, scope string)
	Tokens      *apitoken.Store
	// Hint: where a user issues a token, in the 401 answer ("create one at https://…/tokens").
	Hint string
	Log  *slog.Logger
	// MaxRequestBody: the largest request in bytes (default the SDK's 4 MiB): more for tools that
	// take files (base64 in the arguments); the balancer's max_body_size must allow it too.
	MaxRequestBody int64
}

// Handler is the endpoint: bearer token, then a stateless server per request (JSON responses,
// no sessions to keep: any replica answers).
func Handler(o Options) http.Handler {
	if (o.Tools != nil && o.ScopedTools != nil) || (o.Tools == nil && o.ScopedTools == nil && o.Set == nil) || o.Tokens == nil || o.Name == "" {
		panic("mcpx: Name, Tokens and Set or one of Tools and ScopedTools are required")
	}
	if o.Set != nil {
		o.Set.Metas() // a malformed operation panics now, not at the first request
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
		scope := apitoken.ScopeFrom(r.Context())
		perms, limited := apitoken.PermissionsFrom(r.Context())
		if limited && perms == nil {
			perms = apitoken.Permissions{}
		}
		s := mcp.NewServer(&mcp.Implementation{Name: o.Name, Version: o.Version}, &mcp.ServerOptions{Instructions: o.Instructions})
		if o.Set != nil {
			actx := r.Context()
			if o.Set.Authorize != nil {
				var err error
				if actx, err = o.Set.Authorize(actx); err != nil {
					if apix.AsError(err) == nil {
						log.Error("mcp: authorize", "err", err)
					}
					return s // no tools: the caller may not act (any more)
				}
			}
			// Only the operations of the owner's roles: a token never gives more than its owner may do.
			addOperations(s, o.Set, owner, scope, perms, func(m apix.Meta) bool { return o.Set.Available(actx, m) }, log)
		}
		if o.ScopedTools != nil {
			o.ScopedTools(s, owner, scope)
		} else if o.Tools != nil {
			o.Tools(s, owner)
		}
		return s
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: o.MaxRequestBody})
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

// addOperations registers the set's operations (not its Raw routes) as tools of the caller: those
// the token's permissions allow and whose role the owner has (available).
func addOperations(s *mcp.Server, set *apix.Set, owner, scope string, perms apitoken.Permissions, available func(apix.Meta) bool, log *slog.Logger) {
	for i, m := range set.Metas() {
		if m.Handler != nil || perms != nil && !perms.Allows(m.Name, m.Kind == apix.Read) || !available(m) {
			continue
		}
		op := set.Ops[i]
		tool := &mcp.Tool{Name: m.Name, Title: m.Title, Description: m.Description, InputSchema: m.Input, Annotations: annotations(m.Kind)}
		structured := m.Output != nil && m.Output.Type == "object"
		if structured {
			tool.OutputSchema = m.Output
		}
		name := m.Name
		s.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			out, err := set.Run(apitoken.WithPermissions(apix.WithCaller(ctx, owner, scope), perms), op, req.Params.Arguments)
			if err != nil {
				return errorResult(name, err, log), nil
			}
			b, err := json.Marshal(out)
			if err != nil {
				return nil, fmt.Errorf("marshaling the output: %w", err)
			}
			res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}
			if structured {
				res.StructuredContent = json.RawMessage(b)
			}
			return res, nil
		})
	}
}

// errorResult: the tool's error for the agent: an apix.Error's message (and fields), another
// error's text, logged as a warning (an agent's wrong input often ends as a plain error of the
// project's validation: never an error report for it).
func errorResult(name string, err error, log *slog.Logger) *mcp.CallToolResult {
	text := err.Error()
	if e := apix.AsError(err); e != nil {
		for _, f := range slices.Sorted(maps.Keys(e.Fields)) {
			if !strings.HasPrefix(e.Message, f+": ") {
				text += "\n" + f + ": " + e.Fields[f]
			}
		}
	} else {
		log.Warn("mcp: "+name, "err", err)
	}
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func annotations(k apix.Kind) *mcp.ToolAnnotations {
	switch k {
	case apix.Read:
		return ReadOnly
	case apix.Add:
		return Add
	case apix.Change:
		return Change
	}
	return Destructive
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
func ClaudeCommand(name, url, token string) string { return tokenpage.ClaudeCommand(name, url, token) }
