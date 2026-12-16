package mcpx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/grey0ne/go_utils/apitoken"
	"github.com/grey0ne/go_utils/apix"
	"github.com/grey0ne/go_utils/dbtest"
	"github.com/grey0ne/go_utils/mcpx/mcptest"
)

type NoteIn struct {
	Text string `json:"text" jsonschema:"the note"`
}

type NoteOut struct {
	Owner string `json:"owner"`
	Text  string `json:"text"`
}

func TestSet(t *testing.T) {
	ctx := context.Background()
	tokens := apitoken.New(dbtest.Pool(t, migrations), apitoken.Options{Prefix: "t_"})
	var revoked = map[string]bool{}
	set := &apix.Set{
		Ops: []apix.Operation{
			apix.Op[NoteIn, NoteOut]{Name: "echo", Kind: apix.Add, Description: "Echoes.", Do: func(ctx context.Context, in NoteIn) (NoteOut, error) {
				switch in.Text {
				case "missing":
					return NoteOut{}, errors.New("missing")
				case "short":
					return NoteOut{}, apix.InvalidField("text", "too short")
				}
				return NoteOut{Owner: apix.Owner(ctx), Text: in.Text}, nil
			}},
			apix.Op[struct{}, []string]{Name: "list", Kind: apix.Read, Do: func(ctx context.Context, _ struct{}) ([]string, error) {
				return []string{apix.Owner(ctx)}, nil
			}},
			apix.Raw{Name: "raw", Kind: apix.Read, Method: "GET", Path: "/raw", Handler: func(http.ResponseWriter, *http.Request) error { return nil }},
		},
		Authorize: func(ctx context.Context) (context.Context, error) {
			if revoked[apix.Owner(ctx)] {
				return nil, apix.Forbidden("not an administrator any more")
			}
			return ctx, nil
		},
		Errors: func(err error) *apix.Error {
			if err.Error() == "missing" {
				return apix.NotFound("no such note")
			}
			return nil
		},
	}
	srv := httptest.NewServer(Handler(Options{Name: "test", Tokens: tokens, Hint: "create one at /tokens", Set: set}))
	defer srv.Close()

	mcptest.Refused(t, srv.URL, "")
	mcptest.Refused(t, srv.URL, "t_unknown")
	secret, _, err := tokens.Create(ctx, "alice", "agent")
	if err != nil {
		t.Fatal(err)
	}
	cs := mcptest.Connect(t, srv.URL, secret)
	if names := mcptest.Tools(t, cs); !slices.Equal(names, []string{"echo", "list"}) {
		t.Errorf("tools: %v", names)
	}
	var out NoteOut
	mcptest.Call(t, cs, "echo", map[string]any{"text": "hi"}, &out)
	if out.Owner != "alice" || out.Text != "hi" {
		t.Errorf("echo: %+v", out)
	}
	var list []string
	mcptest.Call(t, cs, "list", nil, &list)
	if !slices.Equal(list, []string{"alice"}) {
		t.Errorf("list: %v", list)
	}
	for args, want := range map[string]string{"missing": "no such note", "short": "text: too short"} {
		if msg := mcptest.CallError(t, cs, "echo", map[string]any{"text": args}); msg != want {
			t.Errorf("%s: %q", args, msg)
		}
	}
	if msg := mcptest.CallError(t, cs, "echo", map[string]any{"text": 1}); !strings.Contains(msg, "text") {
		t.Errorf("a wrong type: %q", msg)
	}
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range res.Tools {
		if tool.Name == "list" && (tool.Annotations == nil || !tool.Annotations.ReadOnlyHint || tool.OutputSchema != nil) {
			t.Errorf("list: %+v", tool)
		}
		if tool.Name == "echo" && (tool.OutputSchema == nil || tool.Annotations.ReadOnlyHint) {
			t.Errorf("echo: %+v", tool)
		}
	}

	// Authorize: a caller that may not act any more gets no tools and no calls.
	revoked["alice"] = true
	if res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"text": "hi"}}); err == nil && !res.IsError {
		t.Errorf("revoked: %+v", res)
	}
	cs2 := mcptest.Connect(t, srv.URL, secret)
	if names := mcptest.Tools(t, cs2); len(names) != 0 {
		t.Errorf("revoked: tools %v", names)
	}
}
