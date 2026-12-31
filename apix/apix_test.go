package apix_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/grey0ne/go_utils/apitoken"
	"github.com/grey0ne/go_utils/apix"
	"github.com/grey0ne/go_utils/apix/apitest"
)

type Task struct {
	ID    string    `json:"id"`
	Owner string    `json:"owner"`
	Title string    `json:"title"`
	Tags  []string  `json:"tags,omitempty"`
	Due   time.Time `json:"due,omitzero"`
}

type GetIn struct {
	ID string `json:"id" jsonschema:"the task's id"`
}

type ListIn struct {
	Limit int      `json:"limit,omitempty"`
	Done  bool     `json:"done,omitempty"`
	Tags  []string `json:"tags,omitempty"`
}

type ListOut struct {
	Tasks []Task `json:"tasks"`
	Limit int    `json:"limit"`
}

type CreateIn struct {
	Title string   `json:"title"`
	Tags  []string `json:"tags,omitempty"`
}

var errMissing = errors.New("missing")

func testSet(t *testing.T) *apix.Set {
	tasks := map[string]Task{"1": {ID: "1", Owner: "alice", Title: "One"}}
	get := apix.Op[GetIn, Task]{
		Name: "get_task", Kind: apix.Read, Description: "A task.", Method: "GET", Path: "/api/tasks/{id}",
		Do: func(ctx context.Context, in GetIn) (Task, error) {
			task, ok := tasks[in.ID]
			if !ok || task.Owner != apix.Owner(ctx) {
				return Task{}, errMissing
			}
			return task, nil
		},
	}
	list := apix.Op[ListIn, ListOut]{
		Name: "list_tasks", Kind: apix.Read, Path: "/api/tasks",
		Do: func(ctx context.Context, in ListIn) (ListOut, error) {
			return ListOut{Tasks: []Task{{ID: "x", Owner: apix.Owner(ctx), Title: strings.Join(in.Tags, "+")}}, Limit: apix.Limit(in.Limit, 50, 100)}, nil
		},
	}
	create := apix.Op[CreateIn, Task]{
		Name: "create_task", Kind: apix.Add, Path: "/api/tasks", Status: 201,
		Do: func(ctx context.Context, in CreateIn) (Task, error) {
			if strings.TrimSpace(in.Title) == "" {
				return Task{}, apix.InvalidField("title", "empty")
			}
			return Task{ID: "2", Owner: apix.Owner(ctx), Title: in.Title, Tags: in.Tags}, nil
		},
	}
	del := apix.Op[GetIn, struct{}]{
		Name: "delete_task", Kind: apix.Destructive, Method: "DELETE", Path: "/api/tasks/{id}", Status: 204,
		Do: func(ctx context.Context, in GetIn) (struct{}, error) {
			if in.ID == "boom" {
				return struct{}{}, errors.New("database down")
			}
			return struct{}{}, nil
		},
	}
	ping := apix.Op[struct{}, map[string]string]{
		Name: "ping", Kind: apix.Read, Path: "/api/ping", Public: true,
		Do: func(ctx context.Context, _ struct{}) (map[string]string, error) {
			return map[string]string{"owner": apix.Owner(ctx)}, nil
		},
	}
	onlyMCP := apix.Op[struct{}, struct{}]{Name: "only_mcp", Kind: apix.Change, Do: func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil }}
	raw := apix.Raw{
		Name: "download", Kind: apix.Read, Method: "GET", Path: "/api/files/{path...}", ResponseContent: "application/octet-stream",
		Handler: func(w http.ResponseWriter, r *http.Request) error {
			if r.PathValue("path") == "none" {
				return apix.NotFound("no file")
			}
			_, err := w.Write([]byte(apix.Owner(r.Context()) + ":" + r.PathValue("path")))
			return err
		},
	}
	return &apix.Set{
		Ops: []apix.Operation{get, list, create, del, ping, onlyMCP, raw},
		Authorize: func(ctx context.Context) (context.Context, error) {
			if apix.Owner(ctx) == "mallory" {
				return nil, apix.Forbidden("not any more")
			}
			return ctx, nil
		},
		Errors: func(err error) *apix.Error {
			if errors.Is(err, errMissing) {
				return apix.NotFound("no such task")
			}
			return nil
		},
	}
}

// auth: the bearer token is the owner's name; "bad" is refused.
func auth(r *http.Request) (string, string, error) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token == "bad" {
		return "", "", apix.Unauthorized("unknown or revoked token")
	}
	return token, "", nil
}

func handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	testSet(t).Register(mux, apix.HTTP{Auth: auth, Hint: "create one at /tokens", Prefix: "/api/", Info: apix.Info{Title: "tasks", Version: "1"}})
	return mux
}

func TestHTTP(t *testing.T) {
	h := handler(t)
	var task Task
	apitest.Do(t, h, "GET", "/api/tasks/1", "alice", nil, &task)
	if task.Title != "One" {
		t.Errorf("get: %+v", task)
	}
	var list ListOut
	apitest.Do(t, h, "GET", "/api/tasks?limit=500&tags=a,b&tags=c&done=true", "bob", nil, &list)
	if list.Limit != 100 || list.Tasks[0].Title != "a+b+c" || list.Tasks[0].Owner != "bob" {
		t.Errorf("list: %+v", list)
	}
	if code := apitest.Do(t, h, "POST", "/api/tasks", "alice", map[string]any{"title": "Two", "tags": []string{"x"}}, &task); code != 201 || task.Title != "Two" {
		t.Errorf("create: %d %+v", code, task)
	}
	if code := apitest.Do(t, h, "DELETE", "/api/tasks/1", "alice", nil, nil); code != 204 {
		t.Errorf("delete: %d", code)
	}
	var ping map[string]string
	apitest.Do(t, h, "GET", "/api/ping", "", nil, &ping)
	if ping["owner"] != "" {
		t.Errorf("ping: %v", ping)
	}
	w := apitest.Request(t, h, "GET", "/api/files/a/b.txt", "alice", nil)
	if w.Code != 200 || w.Body.String() != "alice:a/b.txt" {
		t.Errorf("raw: %d %q", w.Code, w.Body)
	}

	for _, c := range []struct {
		method, path, token string
		body                any
		status              int
		code                string
	}{
		{"GET", "/api/tasks/1", "", nil, 401, "unauthorized"},
		{"GET", "/api/tasks/1", "bad", nil, 401, "unauthorized"},
		{"GET", "/api/tasks/1", "mallory", nil, 403, "forbidden"},
		{"GET", "/api/tasks/1", "bob", nil, 404, "not_found"},             // another's: as missing
		{"GET", "/api/tasks?limit=x", "bob", nil, 400, "invalid_request"}, // not an integer
		{"GET", "/api/tasks?colour=red", "bob", nil, 400, "invalid_request"},
		{"POST", "/api/tasks", "alice", map[string]any{"title": " "}, 422, "invalid"},
		{"POST", "/api/tasks", "alice", map[string]any{}, 400, "invalid_request"}, // title is required
		{"POST", "/api/tasks", "alice", map[string]any{"title": "x", "extra": 1}, 400, "invalid_request"},
		{"POST", "/api/tasks", "alice", map[string]any{"title": 5}, 400, "invalid_request"},
		{"POST", "/api/tasks", "alice", []byte("[1]"), 400, "invalid_request"},
		{"DELETE", "/api/tasks/boom", "alice", nil, 500, "internal"}, // its text is not shown
		{"GET", "/api/files/none", "alice", nil, 404, "not_found"},
		{"GET", "/api/files/x", "", nil, 401, "unauthorized"},
		{"GET", "/api/nothing", "alice", nil, 404, "not_found"},
	} {
		e := apitest.Fail(t, h, c.method, c.path, c.token, c.body)
		if e.Status != c.status || e.Error != c.code || strings.Contains(e.Message, "database") {
			t.Errorf("%s %s %q: %+v", c.method, c.path, c.token, e)
		}
		if c.status == 401 && !strings.Contains(e.Message, "/tokens") {
			t.Errorf("%s %s: no hint: %q", c.method, c.path, e.Message)
		}
	}
	e := apitest.Fail(t, h, "POST", "/api/tasks", "alice", map[string]any{"title": ""})
	if e.Fields["title"] != "empty" {
		t.Errorf("fields: %+v", e)
	}
	w = apitest.Request(t, h, "POST", "/api/tasks", "alice", []byte(`{"title":"`+strings.Repeat("x", 2<<20)+`"}`))
	if w.Code != 413 {
		t.Errorf("a large body: %d", w.Code)
	}
}

func TestOpenAPI(t *testing.T) {
	h := handler(t)
	var doc map[string]any
	apitest.Do(t, h, "GET", "/api/openapi.json", "", nil, &doc)
	if doc["openapi"] != "3.1.0" {
		t.Fatalf("%v", doc["openapi"])
	}
	paths := doc["paths"].(map[string]any)
	var ops []string
	for p, item := range paths {
		for m := range item.(map[string]any) {
			ops = append(ops, m+" "+p)
		}
	}
	want := []string{"get /api/tasks/{id}", "delete /api/tasks/{id}", "get /api/tasks", "post /api/tasks", "get /api/ping", "get /api/files/{path}"}
	if len(ops) != len(want) {
		t.Errorf("operations: %v", ops)
	}
	for _, w := range want {
		found := false
		for _, o := range ops {
			found = found || o == w
		}
		if !found {
			t.Errorf("no %s in %v", w, ops)
		}
	}
	b, _ := json.Marshal(paths)
	s := string(b)
	for _, frag := range []string{
		`"operationId":"create_task"`, `"in":"query","name":"limit"`, `"in":"path","name":"id","required":true`,
		`"description":"the task's id"`, `"201":`, `"format":"date-time"`, `"$ref":"#/components/responses/Error"`,
		`"application/octet-stream"`, `"bearer"`,
	} {
		if !strings.Contains(s, frag) && !strings.Contains(strings.ReplaceAll(s, `"in":"path","name":"id","required":true`, ""), frag) {
			t.Errorf("no %s", frag)
		}
	}
	get := paths["/api/tasks/{id}"].(map[string]any)["get"].(map[string]any)
	if p := get["parameters"].([]any)[0].(map[string]any); p["in"] != "path" || p["name"] != "id" || p["required"] != true {
		t.Errorf("the path parameter: %v", p)
	}
	post := paths["/api/tasks"].(map[string]any)["post"].(map[string]any)
	body := post["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
	if body["required"].([]any)[0] != "title" {
		t.Errorf("the body: %v", body)
	}
}

func TestMalformed(t *testing.T) {
	for name, ops := range map[string][]apix.Operation{
		"name":       {apix.Op[struct{}, struct{}]{Name: "Bad-Name", Kind: apix.Read, Do: func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil }}},
		"no do":      {apix.Op[struct{}, struct{}]{Name: "x"}},
		"no kind":    {apix.Op[struct{}, struct{}]{Name: "x", Do: func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil }}},
		"not struct": {apix.Op[string, struct{}]{Name: "x", Kind: apix.Read, Do: func(context.Context, string) (struct{}, error) { return struct{}{}, nil }}},
		"twice": {
			apix.Op[struct{}, struct{}]{Name: "x", Kind: apix.Read, Do: func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil }},
			apix.Op[struct{}, struct{}]{Name: "x", Kind: apix.Read, Do: func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil }},
		},
		"path field": {apix.Op[struct{}, struct{}]{Name: "x", Kind: apix.Read, Path: "/api/{id}", Do: func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil }}},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			s := &apix.Set{Ops: ops}
			s.Register(http.NewServeMux(), apix.HTTP{})
		}()
	}
}

func TestDecode(t *testing.T) {
	in, err := apix.Decode[ListIn](nil)
	if err != nil || in.Limit != 0 {
		t.Errorf("empty: %v %+v", err, in)
	}
	in, err = apix.Decode[ListIn](json.RawMessage(`{"limit": 3, "tags": ["a"]}`))
	if err != nil || in.Limit != 3 || in.Tags[0] != "a" {
		t.Errorf("%v %+v", err, in)
	}
	for _, bad := range []string{`{"limit": 1.5}`, `{"limit": "1"}`, `{"x": 1}`, `[]`, `{`} {
		if _, err := apix.Decode[ListIn](json.RawMessage(bad)); apix.AsError(err) == nil || apix.AsError(err).Status != 400 {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestParseTime(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	for s, want := range map[string]time.Time{
		"":                     now,
		"-1h":                  now.Add(-time.Hour),
		"now-2d":               now.Add(-48 * time.Hour),
		"2026-12-01":           time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		"2026-12-01T10:00:00Z": time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		"1797069600":           time.Unix(1797069600, 0).UTC(),
	} {
		got, err := apix.ParseTime(s, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("%q: %v %v", s, got, err)
		}
	}
	if _, err := apix.ParseTime("yesterday", now); err == nil {
		t.Error("yesterday")
	}
	if apix.Limit(0, 50, 100) != 50 || apix.Limit(500, 50, 100) != 100 || apix.Limit(7, 50, 100) != 7 {
		t.Error("Limit")
	}
}

type caller struct{ name string }

func (c *caller) hello(_ context.Context, in GetIn) (Task, error) {
	return Task{ID: in.ID, Owner: c.name}, nil
}

func TestBind(t *testing.T) {
	op := apix.NewOp("hello", apix.Read, "Hello.", apix.Bind((*caller).hello)).At("", "/api/hello/{id}")
	set := &apix.Set{Ops: []apix.Operation{op}, Authorize: func(ctx context.Context) (context.Context, error) {
		return apix.WithValue(ctx, &caller{name: "c:" + apix.Owner(ctx)}), nil
	}}
	mux := http.NewServeMux()
	set.Register(mux, apix.HTTP{Auth: auth})
	var task Task
	apitest.Do(t, mux, "GET", "/api/hello/7", "ann", nil, &task)
	if task.Owner != "c:ann" || task.ID != "7" {
		t.Errorf("%+v", task)
	}
	// Without Authorize putting it: an internal error, not a panic.
	set2 := &apix.Set{Ops: []apix.Operation{op}}
	if _, err := set2.Run(context.Background(), op, json.RawMessage(`{"id":"1"}`)); err == nil || apix.AsError(err) != nil {
		t.Errorf("%v", err)
	}
}

type Node struct {
	Name     string  `json:"name"`
	Children []*Node `json:"children,omitempty"`
}

type TreeIn struct {
	Root Node `json:"root"`
}

func TestSchemaForAndCookie(t *testing.T) {
	apix.SchemaFor[Node](&jsonschema.Schema{Type: "object", Description: "a node of the tree"})
	op := apix.NewOp("tree", apix.Change, "A tree.", func(_ context.Context, in TreeIn) (TreeIn, error) { return in, nil }).At("", "/api/tree")
	set := &apix.Set{Ops: []apix.Operation{op}}
	mux := http.NewServeMux()
	h := apix.HTTP{Auth: auth, Prefix: "/api/", Cookie: "sid", CookieOnly: true}
	set.Register(mux, h)
	var out TreeIn
	apitest.Do(t, mux, "POST", "/api/tree", "ann", map[string]any{"root": map[string]any{"name": "a", "children": []any{map[string]any{"name": "b"}}}}, &out)
	if len(out.Root.Children) != 1 || out.Root.Children[0].Name != "b" {
		t.Errorf("%+v", out)
	}
	w := apitest.Request(t, mux, "POST", "/api/tree", "", map[string]any{})
	if w.Code != 401 || w.Header().Get("WWW-Authenticate") != "" {
		t.Errorf("cookie only: %d %v", w.Code, w.Header())
	}
	b, _ := json.Marshal(set.OpenAPI(h))
	if !strings.Contains(string(b), `"session":{"in":"cookie","name":"sid","type":"apiKey"}`) || strings.Contains(string(b), `"bearer"`) ||
		!strings.Contains(string(b), "a node of the tree") {
		t.Errorf("%s", b)
	}
	mux = http.NewServeMux()
	set.Register(mux, apix.HTTP{Auth: auth, Realm: "app"})
	if w := apitest.Request(t, mux, "POST", "/api/tree", "", map[string]any{}); w.Header().Get("WWW-Authenticate") != `Bearer realm="app"` {
		t.Errorf("realm: %v", w.Header())
	}
}

// TestPermissions: a token limited by its permissions (the authenticator's Restrict) runs only
// what they allow, in the API and in Run; a session or a full token runs everything.
func TestPermissions(t *testing.T) {
	limited := map[string]apitoken.Permissions{"reader": {apitoken.Read}, "creator": {"create_task"}, "none": {}}
	mux := http.NewServeMux()
	testSet(t).Register(mux, apix.HTTP{Prefix: "/api/", Auth: func(r *http.Request) (string, string, error) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		apix.Restrict(r, limited[token])
		return "alice", "", nil
	}})
	call := func(token, method, path, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code == 403 && !strings.Contains(w.Body.String(), "the token does not allow") {
			t.Errorf("%s %s: %s", method, path, w.Body)
		}
		return w.Code
	}
	for _, c := range []struct {
		token, method, path string
		want                int
	}{
		{"full", "GET", "/api/tasks/1", 200}, {"full", "POST", "/api/tasks", 201},
		{"reader", "GET", "/api/tasks/1", 200}, {"reader", "GET", "/api/files/a", 200}, {"reader", "POST", "/api/tasks", 403},
		{"reader", "DELETE", "/api/tasks/1", 403},
		{"creator", "POST", "/api/tasks", 201}, {"creator", "GET", "/api/tasks/1", 403}, {"creator", "GET", "/api/files/a", 403},
		{"none", "GET", "/api/tasks/1", 403},
	} {
		body := ""
		if c.method == "POST" {
			body = `{"title": "x"}`
		}
		if got := call(c.token, c.method, c.path, body); got != c.want {
			t.Errorf("%s %s %s: %d, want %d", c.token, c.method, c.path, got, c.want)
		}
	}
	set := testSet(t)
	ctx := apitoken.WithPermissions(apix.WithCaller(context.Background(), "alice", ""), apitoken.Permissions{apitoken.Read})
	if _, err := set.Run(ctx, set.Ops[2], json.RawMessage(`{"title": "x"}`)); apix.AsError(err) == nil || apix.AsError(err).Status != 403 {
		t.Errorf("run: %v", err)
	}
	if _, err := set.Run(ctx, set.Ops[0], json.RawMessage(`{"id": "1"}`)); err != nil {
		t.Errorf("run a read: %v", err)
	}
}

// TestGroups: Group puts the operations into a section, the spec tags them.
func TestGroups(t *testing.T) {
	noop := func(context.Context, GetIn) (Task, error) { return Task{}, nil }
	set := &apix.Set{Ops: append(apix.Group("Tasks", apix.Op[GetIn, Task]{Name: "get_task", Kind: apix.Read, Path: "/api/tasks/{id}", Do: noop}),
		apix.Op[GetIn, Task]{Name: "other", Kind: apix.Read, Group: "Other", Path: "/api/other/{id}", Do: noop})}
	if m := set.Metas(); m[0].Group != "Tasks" || m[1].Group != "Other" || m[0].Name != "get_task" {
		t.Fatalf("metas: %+v", m)
	}
	b, _ := json.Marshal(set.OpenAPI(apix.HTTP{Prefix: "/api/"}))
	if !strings.Contains(string(b), `"tags":["Tasks"]`) || !strings.Contains(string(b), `"tags":["Other"]`) {
		t.Errorf("spec: %s", b)
	}
}

// TestRoles: an operation of a role runs only for a caller who has it (HasRole after Authorize);
// a role without HasRole is a declaration's mistake.
func TestRoles(t *testing.T) {
	noop := func(context.Context, GetIn) (Task, error) { return Task{}, nil }
	type admin bool
	set := &apix.Set{
		Ops: append(apix.Role("admin", apix.Op[GetIn, Task]{Name: "purge", Kind: apix.Destructive, Path: "/api/purge/{id}", Do: noop}),
			apix.Op[GetIn, Task]{Name: "get_task", Kind: apix.Read, Path: "/api/tasks/{id}", Do: noop}),
		Authorize: func(ctx context.Context) (context.Context, error) {
			return apix.WithValue(ctx, admin(apix.Owner(ctx) == "root")), nil
		},
		HasRole: func(ctx context.Context, role string) bool {
			a, _ := apix.Value[admin](ctx)
			return role == "admin" && bool(a)
		},
	}
	if m := set.Metas()[0]; m.Role != "admin" {
		t.Fatalf("meta: %+v", m)
	}
	mux := http.NewServeMux()
	set.Register(mux, apix.HTTP{Prefix: "/api/", Auth: func(r *http.Request) (string, string, error) { return r.Header.Get("X-User"), "", nil }})
	for _, c := range []struct {
		who, method, path string
		want              int
	}{{"ann", "POST", "/api/purge/1", 403}, {"root", "POST", "/api/purge/1", 200}, {"ann", "GET", "/api/tasks/1", 200}} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader("{}"))
		req.Header.Set("X-User", c.who)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != c.want {
			t.Errorf("%s %s: %d %s", c.who, c.path, w.Code, w.Body)
		}
	}
	for who, want := range map[string]bool{"ann": false, "root": true} {
		can, err := set.AvailableTo(context.Background(), who, "")
		if err != nil || can(set.Metas()[0]) != want || !can(set.Metas()[1]) {
			t.Errorf("%s: available %v %v", who, can(set.Metas()[0]), err)
		}
	}
	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "HasRole") {
			t.Errorf("recovered: %v", r)
		}
	}()
	(&apix.Set{Ops: apix.Role("admin", apix.Op[GetIn, Task]{Name: "x", Kind: apix.Read, Do: noop})}).Metas()
}
