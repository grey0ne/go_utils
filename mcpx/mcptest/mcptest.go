// Package mcptest connects a project's tests to its MCP endpoint (mcpx) like an agent does:
// the SDK's client over Streamable HTTP with a bearer token.
//
//	cs := mcptest.Connect(t, srv.URL, secret)
//	var out ListOut
//	mcptest.Call(t, cs, "list_tasks", map[string]any{"limit": 10}, &out)
//	if msg := mcptest.CallError(t, cs, "get_task", map[string]any{"id": other}); …
package mcptest

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Bearer is a transport adding the token to every request ("" adds none).
type Bearer string

// RoundTrip implements http.RoundTripper.
func (b Bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b != "" {
		r.Header.Set("Authorization", "Bearer "+string(b))
	}
	return http.DefaultTransport.RoundTrip(r)
}

// Dial connects to the endpoint with the token; the error of a refused token.
func Dial(url, token string) (*mcp.ClientSession, error) {
	return mcp.NewClient(&mcp.Implementation{Name: "mcptest", Version: "1"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{
			Endpoint: url, HTTPClient: &http.Client{Transport: Bearer(token)}, MaxRetries: -1, DisableStandaloneSSE: true,
		}, nil)
}

// Connect connects to the endpoint with the token, closed at the test's end.
func Connect(t testing.TB, url, token string) *mcp.ClientSession {
	t.Helper()
	cs, err := Dial(url, token)
	if err != nil {
		t.Fatalf("mcp connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// Refused fails the test unless the endpoint refuses the token.
func Refused(t testing.TB, url, token string) {
	t.Helper()
	if cs, err := Dial(url, token); err == nil {
		_ = cs.Close()
		t.Fatalf("mcp: connected with the token %q", token)
	}
}

// Tools: the names of the session's tools.
func Tools(t testing.TB, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("mcp tools/list: %v", err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// Try calls the tool: its error text ("" on success) and, on success, the output decoded into out
// (nil: ignored).
func Try(t testing.TB, cs *mcp.ClientSession, name string, args, out any) string {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("mcp %s: %v", name, err)
	}
	if res.IsError {
		if msg := Text(res); msg != "" {
			return msg
		}
		return "(an error without text)"
	}
	if out != nil {
		var b []byte
		if res.StructuredContent != nil {
			b, _ = json.Marshal(res.StructuredContent)
		} else {
			b = []byte(Text(res))
		}
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("mcp %s: the output: %v", name, err)
		}
	}
	return ""
}

// Call calls the tool and fails the test on its error.
func Call(t testing.TB, cs *mcp.ClientSession, name string, args, out any) {
	t.Helper()
	if msg := Try(t, cs, name, args, out); msg != "" {
		t.Fatalf("mcp %s: %s", name, msg)
	}
}

// CallError calls the tool expecting an error: its text.
func CallError(t testing.TB, cs *mcp.ClientSession, name string, args any) string {
	t.Helper()
	msg := Try(t, cs, name, args, nil)
	if msg == "" {
		t.Fatalf("mcp %s: succeeded, an error was expected", name)
	}
	return msg
}

// Text: the text content of a result.
func Text(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}
