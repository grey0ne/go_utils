package mcpx

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/grey0ne/go_utils/apitoken"
	"github.com/grey0ne/go_utils/apix"
	"github.com/grey0ne/go_utils/dbtest"
)

var migrations = fstest.MapFS{"0001_init.sql": {Data: []byte(`
CREATE TABLE api_tokens (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id text NOT NULL,
    name text NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);
CREATE TABLE limited_tokens (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id text NOT NULL,
    name text NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    permissions text[] NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);
CREATE TABLE scoped_tokens (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id text NOT NULL,
    org text NOT NULL,
    name text NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);`)}}

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b != "" {
		r.Header.Set("Authorization", "Bearer "+string(b))
	}
	return http.DefaultTransport.RoundTrip(r)
}

type WhoamiOut struct {
	Owner string `json:"owner"`
}

func TestHandler(t *testing.T) {
	ctx := context.Background()
	tokens := apitoken.New(dbtest.Pool(t, migrations), apitoken.Options{Prefix: "t_"})
	srv := httptest.NewServer(Handler(Options{
		Name: "test", Version: "1", Instructions: "Who is it.", Tokens: tokens, Hint: "create one at /tokens",
		Tools: func(s *mcp.Server, owner string) {
			mcp.AddTool(s, &mcp.Tool{Name: "whoami", Description: "The token's owner.", Annotations: ReadOnly},
				func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, WhoamiOut, error) {
					return nil, WhoamiOut{Owner: owner}, nil
				})
		},
	}))
	defer srv.Close()
	connect := func(token string) (*mcp.ClientSession, error) {
		return mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: srv.URL, HTTPClient: &http.Client{Transport: bearer(token)}, MaxRetries: -1, DisableStandaloneSSE: true,
		}, nil)
	}

	for _, token := range []string{"", "t_unknown"} {
		if cs, err := connect(token); err == nil {
			cs.Close()
			t.Errorf("connected with %q", token)
		}
	}
	for _, owner := range []string{"alice", "bob"} {
		secret, _, err := tokens.Create(ctx, owner, "agent")
		if err != nil {
			t.Fatal(err)
		}
		cs, err := connect(secret)
		if err != nil {
			t.Fatal(err)
		}
		if init := cs.InitializeResult(); init.ServerInfo.Name != "test" || init.Instructions != "Who is it." {
			t.Errorf("init: %+v", init)
		}
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "whoami", Arguments: map[string]any{}})
		if err != nil || res.IsError {
			t.Fatalf("call: %v %+v", err, res)
		}
		if out, _ := res.StructuredContent.(map[string]any); out["owner"] != owner {
			t.Errorf("owner: %+v", res.StructuredContent)
		}
		cs.Close()
	}

	resp, err := http.Post(srv.URL, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") != `Bearer realm="test"` {
		t.Errorf("no token: %d %v", resp.StatusCode, resp.Header)
	}
	if got := ClaudeCommand("money", "https://m/mcp", "t_x"); got != `claude mcp remove --scope user money 2>/dev/null; claude mcp add --scope user --transport http money https://m/mcp --header "Authorization: Bearer t_x"` {
		t.Errorf("command: %s", got)
	}
}

// TestScopedTools: the tools get the scope of the token too.
func TestScopedTools(t *testing.T) {
	ctx := context.Background()
	tokens := apitoken.New(dbtest.Pool(t, migrations), apitoken.Options{Prefix: "s_", Table: "scoped_tokens", ScopeColumn: "org"})
	srv := httptest.NewServer(Handler(Options{
		Name: "test", Version: "1", Tokens: tokens, Hint: "create one at /tokens",
		ScopedTools: func(s *mcp.Server, owner, scope string) {
			mcp.AddTool(s, &mcp.Tool{Name: "whoami", Description: "The token's owner and scope.", Annotations: ReadOnly},
				func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, WhoamiOut, error) {
					return nil, WhoamiOut{Owner: owner + "@" + scope}, nil
				})
		},
	}))
	defer srv.Close()
	secret, _, err := tokens.Scoped("grey").Create(ctx, "bob", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: srv.URL, HTTPClient: &http.Client{Transport: bearer(secret)}, MaxRetries: -1, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "whoami"})
	if err != nil || res.IsError {
		t.Fatalf("call %+v %v", res, err)
	}
	if out, _ := res.StructuredContent.(map[string]any); out["owner"] != "bob@grey" {
		t.Fatalf("owner %v", res.StructuredContent)
	}
	for _, o := range []Options{{Name: "x", Tokens: tokens}, {Name: "x", Tokens: tokens, Tools: func(*mcp.Server, string) {}, ScopedTools: func(*mcp.Server, string, string) {}}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("no panic for %+v", o)
				}
			}()
			Handler(o)
		}()
	}
}

// An MCP request outlives the server's write timeout (httpx.Serve sets one): the handler lifts
// it, so a long stream is not cut mid-response.
func TestWithoutDeadlines(t *testing.T) {
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(300 * time.Millisecond)
		io.WriteString(w, "data: late\n\n") //nolint:errcheck
	})
	for _, tc := range []struct {
		handler http.Handler
		whole   bool
	}{
		{slow, false}, // the timeout cuts it, like the 30 s of httpx.Serve did
		{withoutDeadlines(slow), true},
	} {
		srv := httptest.NewUnstartedServer(tc.handler)
		srv.Config.WriteTimeout = 100 * time.Millisecond
		srv.Start()
		resp, err := http.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		srv.Close()
		if got := err == nil && strings.Contains(string(body), "late"); got != tc.whole {
			t.Fatalf("whole response %v (err %v, body %q), want %v", got, err, body, tc.whole)
		}
	}
}

type PermIn struct {
	Text string `json:"text"`
}

// TestPermissions: a limited token lists and calls only the operations its permissions allow.
func TestPermissions(t *testing.T) {
	ctx := context.Background()
	tokens := apitoken.New(dbtest.Pool(t, migrations), apitoken.Options{Prefix: "t_", Table: "limited_tokens", PermissionsColumn: "permissions"})
	noop := func(context.Context, PermIn) (WhoamiOut, error) { return WhoamiOut{Owner: "x"}, nil }
	set := &apix.Set{Ops: []apix.Operation{
		apix.NewOp("read_notes", apix.Read, "Reads.", noop),
		apix.NewOp("add_note", apix.Add, "Adds.", noop),
		apix.NewOp("delete_note", apix.Destructive, "Deletes.", noop),
	}}
	srv := httptest.NewServer(Handler(Options{Name: "test", Tokens: tokens, Set: set}))
	defer srv.Close()
	for _, c := range []struct {
		perms apitoken.Permissions
		want  string
	}{
		{apitoken.Permissions{"read", "add_note", "delete_note"}, "add_note delete_note read_notes"},
		{apitoken.Permissions{apitoken.Read}, "read_notes"},
		{apitoken.Permissions{"add_note", "read"}, "add_note read_notes"},
	} {
		secret, _, err := tokens.CreateWith(ctx, "alice", "agent", c.perms)
		if err != nil {
			t.Fatal(err)
		}
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: srv.URL, HTTPClient: &http.Client{Transport: bearer(secret)}, MaxRetries: -1, DisableStandaloneSSE: true,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		list, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range list.Tools {
			names = append(names, tool.Name)
		}
		slices.Sort(names)
		if got := strings.Join(names, " "); got != c.want {
			t.Errorf("%v: tools %s, want %s", c.perms, got, c.want)
		}
		allowed := strings.Contains(c.want, "delete_note")
		if res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "delete_note", Arguments: map[string]any{"text": "a"}}); allowed && (err != nil || res.IsError) ||
			!allowed && err == nil && !res.IsError {
			t.Errorf("%v: delete: %v %+v", c.perms, err, res)
		}
		cs.Close()
	}
}

// TestRoles: the tools of a role are listed only to an owner who has it, whatever the token
// allows, and a call is refused (the owner lost the role after the token was issued).
func TestRoles(t *testing.T) {
	ctx := context.Background()
	tokens := apitoken.New(dbtest.Pool(t, migrations), apitoken.Options{Prefix: "t_", Table: "limited_tokens", PermissionsColumn: "permissions"})
	noop := func(context.Context, PermIn) (WhoamiOut, error) { return WhoamiOut{Owner: "x"}, nil }
	admins := map[string]bool{"root": true}
	type admin bool
	set := &apix.Set{
		Ops: append([]apix.Operation{apix.NewOp("read_notes", apix.Read, "Reads.", noop)},
			apix.Role("admin", apix.NewOp("list_users", apix.Read, "Users.", noop))...),
		Authorize: func(ctx context.Context) (context.Context, error) {
			return apix.WithValue(ctx, admin(admins[apix.Owner(ctx)])), nil
		},
		HasRole: func(ctx context.Context, role string) bool {
			a, _ := apix.Value[admin](ctx)
			return role == "admin" && bool(a)
		},
	}
	srv := httptest.NewServer(Handler(Options{Name: "test", Tokens: tokens, Set: set}))
	defer srv.Close()
	tools := func(owner string) (string, bool) {
		secret, _, err := tokens.CreateWith(ctx, owner, "agent", apitoken.Permissions{apitoken.Read})
		if err != nil {
			t.Fatal(err)
		}
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: srv.URL, HTTPClient: &http.Client{Transport: bearer(secret)}, MaxRetries: -1, DisableStandaloneSSE: true,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer cs.Close()
		list, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range list.Tools {
			names = append(names, tool.Name)
		}
		slices.Sort(names)
		delete(admins, owner) // the role is checked at every call too
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_users", Arguments: map[string]any{"text": "a"}})
		return strings.Join(names, " "), err == nil && !res.IsError
	}
	if got, called := tools("ann"); got != "read_notes" || called {
		t.Errorf("a user: %s, called %v", got, called)
	}
	if got, called := tools("root"); got != "list_users read_notes" || called {
		t.Errorf("an administrator: %s, called after losing the role %v", got, called)
	}
}
