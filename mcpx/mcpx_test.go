package mcpx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/grey0ne/go_utils/apitoken"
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
	if got := ClaudeCommand("money", "https://m/mcp", "t_x"); got != `claude mcp add --scope user --transport http money https://m/mcp --header "Authorization: Bearer t_x"` {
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
