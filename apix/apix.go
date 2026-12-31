// Package apix describes a project's operations once and serves them as the MCP tools of mcpx,
// as a JSON API on a ServeMux and in an OpenAPI 3.1 description: the same Go types give the
// tool's schemas, the validation of every call and request, and the spec, so the three never
// drift apart.
//
//	var getTask = apix.Op[GetTaskIn, Task]{
//		Name: "get_task", Description: "A task by its id.", Kind: apix.Read,
//		Method: "GET", Path: "/api/tasks/{id}", // optional: an operation without a path is MCP only
//		Do: func(ctx context.Context, in GetTaskIn) (Task, error) {
//			return st.Task(ctx, apix.Owner(ctx), in.ID)
//		},
//	}
//	set := &apix.Set{Ops: []apix.Operation{getTask, listTasks}, Errors: mapStoreErrors}
//	mux.Handle("/mcp", mcpx.Handler(mcpx.Options{Name: "todo", Set: set, Tokens: tokens, …}))
//	set.Register(mux, apix.HTTP{Auth: apix.Tokens(tokens), Title: "todo", …}) // when the project has an API
//
// The caller (the owner of the token or of the session, and its scope) is in the context:
// Owner, Scope. Set.Authorize runs before every call of either surface: the place to check that
// the caller still may act (an administrator of the organization) and to put what the operations
// need into the context. Errors: return an *Error (NotFound, Invalid, Forbidden, Conflict…) or
// map the project's own errors in Set.Errors; any other error is an internal one (500, logged).
package apix

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/grey0ne/go_utils/apitoken"
)

// Kind of an operation: what the client may run without asking (MCP annotations) and the
// default HTTP method.
type Kind uint8

const (
	// Read changes nothing (GET). Every operation names its Kind: there is no default, so a
	// change is never marked read-only by omission.
	Read Kind = iota + 1
	// Add adds data; each call adds again (POST).
	Add
	// Change changes data, not destructively; the same call twice is the same as once (POST).
	Change
	// Destructive removes or overwrites data; repeating it changes nothing more (POST).
	Destructive
)

func (k Kind) String() string {
	switch k {
	case Read:
		return "read"
	case Add:
		return "add"
	case Change:
		return "change"
	case Destructive:
		return "destructive"
	}
	return "unknown"
}

// Op is an operation with its input and output types: structs with json tags (a field without
// omitempty is required) and `jsonschema:"…"` descriptions for the agent and the spec.
type Op[In, Out any] struct {
	// Name: snake_case, the tool's name and the spec's operationId.
	Name string
	// Title: a short human name (optional).
	Title string
	// Description: what it does, for the agent and the spec.
	Description string
	// Group: the section it belongs to ("Счета", or a catalog key the project translates): the
	// tokens page lists the permissions by it, the spec tags it. Or Group(title, ops...).
	Group string
	// Role: the role the caller needs ("": every caller), checked by Set.HasRole — the tokens page
	// offers the operation only to a user who has it, MCP lists it only to them, a call of another
	// is refused (403). Or Role(role, ops...).
	Role string
	Kind Kind
	// Method and Path: its route in the JSON API (ServeMux pattern syntax; a {name} of the path
	// fills the input's field of that json name). Empty Path: MCP only.
	Method string
	Path   string
	// Status of a success (default 200).
	Status int
	// Public: the API serves it without credentials too (the caller may be empty). MCP always
	// requires a token.
	Public bool
	Do     func(ctx context.Context, in In) (Out, error)
}

// Operation is an Op of any types, as the surfaces see it.
type Operation interface {
	Meta() Meta
	// Call validates the input (a JSON object) against the input schema, decodes it and runs the
	// operation.
	Call(ctx context.Context, input json.RawMessage) (any, error)
}

// Meta: what the surfaces need to know of an operation.
type Meta struct {
	Name, Title, Description string
	// Group: the operation's section (Op.Group, Group).
	Group string
	// Role: the role the caller needs (Op.Role, Role); "": every caller.
	Role         string
	Kind         Kind
	Method, Path string
	Status       int
	Public       bool
	// The schemas of the input and the output (JSON Schema 2020-12, from the Go types).
	Input, Output *jsonschema.Schema
	// Of a Raw route: its handler and media types.
	Handler                         func(w http.ResponseWriter, r *http.Request) error
	RequestContent, ResponseContent string
}

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// schemas are inferred once per type.
var schemas sync.Map // reflect.Type -> *typeSchema

type typeSchema struct {
	schema   *jsonschema.Schema
	resolved *jsonschema.Resolved
	err      error
}

var timeType = reflect.TypeFor[time.Time]()

func schemaOf(t reflect.Type) *typeSchema {
	if v, ok := schemas.Load(t); ok {
		return v.(*typeSchema)
	}
	ts := &typeSchema{}
	given := map[reflect.Type]*jsonschema.Schema{timeType: {Type: "string", Format: "date-time"}}
	customMu.RLock()
	for k, v := range custom {
		given[k] = v
	}
	customMu.RUnlock()
	ts.schema, ts.err = jsonschema.ForType(t, &jsonschema.ForOptions{TypeSchemas: given})
	if ts.err == nil {
		ts.resolved, ts.err = ts.schema.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
	}
	v, _ := schemas.LoadOrStore(t, ts)
	return v.(*typeSchema)
}

var (
	customMu sync.RWMutex
	custom   = map[reflect.Type]*jsonschema.Schema{}
)

// SchemaFor gives the schema of a type wherever it appears in an input or an output: a type
// jsonschema-go cannot infer (a recursive one, an interface) or one marshalled its own way.
// Call it before the operations are used (in the constructor of the Set, or init).
func SchemaFor[T any](s *jsonschema.Schema) {
	customMu.Lock()
	custom[reflect.TypeFor[T]()] = s
	customMu.Unlock()
	schemas.Clear()
}

func typeOf[T any]() reflect.Type { return reflect.TypeFor[T]() }

func schemaOfValue(v any) *typeSchema { return schemaOf(reflect.TypeOf(v)) }

// Meta of the operation; it panics on a malformed operation (a programming error, found by the
// first test that builds the set).
func (o Op[In, Out]) Meta() Meta {
	if !nameRe.MatchString(o.Name) {
		panic(fmt.Sprintf("apix: operation name %q: snake_case, at most 64", o.Name))
	}
	if o.Do == nil {
		panic("apix: operation " + o.Name + " has no Do")
	}
	in, out := schemaOf(reflect.TypeFor[In]()), schemaOf(reflect.TypeFor[Out]())
	if in.err != nil || out.err != nil {
		panic(fmt.Sprintf("apix: operation %s: schema: %v", o.Name, errors.Join(in.err, out.err)))
	}
	if o.Kind < Read || o.Kind > Destructive {
		panic("apix: operation " + o.Name + " has no Kind")
	}
	if t := in.schema.Type; t != "object" {
		panic("apix: operation " + o.Name + ": the input must be a struct")
	}
	m := Meta{Name: o.Name, Title: o.Title, Description: o.Description, Group: o.Group, Role: o.Role, Kind: o.Kind, Method: o.Method, Path: o.Path,
		Status: o.Status, Public: o.Public, Input: in.schema, Output: out.schema}
	if m.Path != "" && m.Method == "" {
		m.Method = "POST"
		if m.Kind == Read {
			m.Method = "GET"
		}
	}
	if m.Status == 0 {
		m.Status = 200
	}
	return m
}

// Call implements Operation.
func (o Op[In, Out]) Call(ctx context.Context, input json.RawMessage) (any, error) {
	in, err := Decode[In](input)
	if err != nil {
		return nil, err
	}
	return o.Do(ctx, in)
}

// Decode validates a JSON object against the schema of In and decodes it ("" or null: {}).
// The error is an *Error invalid_request with the schema's message.
func Decode[In any](input json.RawMessage) (In, error) {
	var in In
	ts := schemaOf(reflect.TypeFor[In]())
	if ts.err != nil {
		return in, ts.err
	}
	if len(bytes.TrimSpace(input)) == 0 || bytes.Equal(bytes.TrimSpace(input), []byte("null")) {
		input = json.RawMessage("{}")
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return in, BadRequest("the input is not valid JSON: " + err.Error())
	}
	if err := ts.resolved.Validate(numbers(v)); err != nil {
		return in, BadRequest(strings.TrimPrefix(err.Error(), "validating root: "))
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return in, BadRequest(err.Error())
	}
	return in, nil
}

// numbers turns json.Number into int64 or float64, which the validator knows.
func numbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		f, _ := x.Float64()
		return f
	case map[string]any:
		for k, e := range x {
			x[k] = numbers(e)
		}
	case []any:
		for i, e := range x {
			x[i] = numbers(e)
		}
	}
	return v
}

// Set is a project's operations with what applies to all of them.
type Set struct {
	Ops []Operation
	// Authorize runs before every call (MCP and API) with the caller in the context; an error
	// refuses the call (Forbidden; any other is internal). The context it returns is the
	// operation's: put there what the operations need (the user, the organization's projects).
	// For MCP a failing Authorize also leaves the server without tools.
	Authorize func(ctx context.Context) (context.Context, error)
	// Errors maps the project's errors (store.ErrNotFound…) to *Error; nil leaves one as it is.
	Errors func(err error) *Error
	// HasRole: the caller has the role (an operation's Role), with the context Authorize returned
	// (the user it put there). Required when an operation has a Role. A token can be given only
	// what its owner may do: the tokens page offers an operation only to a user who has its role.
	HasRole func(ctx context.Context, role string) bool

	once  sync.Once
	metas []Meta
}

// Metas of the operations in their order; it panics on a malformed or duplicated operation.
func (s *Set) Metas() []Meta {
	s.once.Do(func() {
		names, routes := map[string]bool{}, map[string]bool{}
		for _, op := range s.Ops {
			m := op.Meta()
			if names[m.Name] {
				panic("apix: two operations named " + m.Name)
			}
			names[m.Name] = true
			if m.Path != "" {
				route := m.Method + " " + m.Path
				if routes[route] {
					panic("apix: two operations of " + route)
				}
				routes[route] = true
			}
			if m.Role != "" && s.HasRole == nil {
				panic("apix: operation " + m.Name + " has the role " + m.Role + ": the set needs HasRole")
			}
			s.metas = append(s.metas, m)
		}
	})
	return s.metas
}

// Available: the caller has the operation's role (none: always), with the context Authorize
// returned. It says nothing of the token's permissions (Allowed).
func (s *Set) Available(ctx context.Context, m Meta) bool {
	return m.Role == "" || s.HasRole != nil && s.HasRole(ctx, m.Role)
}

// AvailableTo: which operations the owner (in the scope) may run — the session's user on the
// tokens page, which offers only those. Authorize runs as for a call; its refusal: none.
func (s *Set) AvailableTo(ctx context.Context, owner, scope string) (func(m Meta) bool, error) {
	ctx = WithCaller(ctx, owner, scope)
	if s.Authorize != nil {
		var err error
		if ctx, err = s.Authorize(ctx); err != nil {
			return func(Meta) bool { return false }, s.mapError(err)
		}
	}
	return func(m Meta) bool { return s.Available(ctx, m) }, nil
}

// Role gives the operations a role (their Meta's Role): only a caller with it may run them, the
// tokens page offers them only to a user who has it.
//
//	ops := append(userOps, apix.Role("admin", apix.Group("Администрирование", listUsers, setAdmin)...)...)
func Role(role string, ops ...Operation) []Operation {
	out := make([]Operation, len(ops))
	for i, op := range ops {
		out[i] = withRole{Operation: op, role: role}
	}
	return out
}

type withRole struct {
	Operation
	role string
}

func (o withRole) Meta() Meta {
	m := o.Operation.Meta()
	m.Role = o.role
	return m
}

// unavailable: the 403 of an operation whose role the caller does not have.
func unavailable(m Meta) error {
	return Forbidden(m.Name + " is only for the role " + m.Role + ", which the caller does not have")
}

// Group puts the operations into a section (their Meta's Group): the tokens page lists the
// permissions by it, the spec tags them with it.
//
//	ops := append(apix.Group("Счета", listAccounts, getAccount), apix.Group("Операции", listTransactions, …)...)
func Group(title string, ops ...Operation) []Operation {
	out := make([]Operation, len(ops))
	for i, op := range ops {
		out[i] = grouped{Operation: op, group: title}
	}
	return out
}

type grouped struct {
	Operation
	group string
}

func (g grouped) Meta() Meta {
	m := g.Operation.Meta()
	m.Group = g.group
	return m
}

// Names of the operations, in their order: a token allowed all of them (tests; the migration
// that limited the older tokens lists them).
func (s *Set) Names() apitoken.Permissions {
	var out apitoken.Permissions
	for _, m := range s.Metas() {
		out = append(out, m.Name)
	}
	return out
}

// Run authorizes the call and runs the operation; the error is mapped (Errors) but may still be
// a plain one (internal). A token limited to other operations (apitoken.Permissions) is refused
// (403) before Authorize, a caller without the operation's role (HasRole) after it.
func (s *Set) Run(ctx context.Context, op Operation, input json.RawMessage) (any, error) {
	if err := Permitted(ctx, op.Meta()); err != nil {
		return nil, err
	}
	if s.Authorize != nil {
		var err error
		if ctx, err = s.Authorize(ctx); err != nil {
			return nil, s.mapError(err)
		}
	}
	if m := op.Meta(); !s.Available(ctx, m) {
		return nil, unavailable(m)
	}
	out, err := op.Call(ctx, input)
	if err != nil {
		return nil, s.mapError(err)
	}
	return out, nil
}

func (s *Set) mapError(err error) error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if s.Errors != nil {
		if e := s.Errors(err); e != nil {
			return e
		}
	}
	return err
}

// Allowed: the caller's token (apitoken.PermissionsFrom) allows the operation; always for a caller
// without a limit (a session).
func Allowed(ctx context.Context, m Meta) bool {
	return apitoken.Permits(ctx, m.Name, m.Kind == Read)
}

// Permitted: nil when Allowed, else the 403 that names the operation.
func Permitted(ctx context.Context, m Meta) error {
	if Allowed(ctx, m) {
		return nil
	}
	p, _ := apitoken.PermissionsFrom(ctx)
	has := strings.Join(p, ", ")
	if has == "" {
		has = "none"
	}
	return Forbidden("the token does not allow " + m.Name + " (its permissions: " + has + "); issue a token that allows it")
}

// Owner of the call: the owner of the token (apitoken) or of the session (the project's API
// authentication puts it with WithCaller); "" for an anonymous call of a Public operation.
func Owner(ctx context.Context) string { return apitoken.OwnerFrom(ctx) }

// Scope of the call: the token's scope (apitoken.Options.ScopeColumn), e.g. the organization.
func Scope(ctx context.Context) string { return apitoken.ScopeFrom(ctx) }

// WithCaller puts the caller into the context (what an Authenticator's middleware does).
func WithCaller(ctx context.Context, owner, scope string) context.Context {
	return apitoken.WithScope(apitoken.WithOwner(ctx, owner), scope)
}

// NewOp is an Op whose types come from do (no type arguments to write):
//
//	apix.NewOp("list_targets", apix.Read, "The scrape targets…", apix.Bind((*tools).listTargets))
func NewOp[In, Out any](name string, kind Kind, description string, do func(context.Context, In) (Out, error)) Op[In, Out] {
	return Op[In, Out]{Name: name, Kind: kind, Description: description, Do: do}
}

// At is the operation with its API route ("GET", "/api/tasks/{id}"; method "": by its Kind).
func (o Op[In, Out]) At(method, path string) Op[In, Out] {
	o.Method, o.Path = method, path
	return o
}

type valueKey[T any] struct{}

// WithValue puts the caller's value of type T into the context (Set.Authorize does it: the
// caller's user, its organization, clients restricted to it).
func WithValue[T any](ctx context.Context, v T) context.Context {
	return context.WithValue(ctx, valueKey[T]{}, v)
}

// Value of type T that Authorize put into the context, and whether there is one.
func Value[T any](ctx context.Context) (T, bool) {
	v, ok := ctx.Value(valueKey[T]{}).(T)
	return v, ok
}

// Bind makes a method of the caller's value (T, put into the context by Authorize with
// WithValue) the Do of an operation: Bind((*tools).listTasks) with
// func (t *tools) listTasks(ctx context.Context, in ListIn) (ListOut, error).
func Bind[T, In, Out any](f func(T, context.Context, In) (Out, error)) func(context.Context, In) (Out, error) {
	return func(ctx context.Context, in In) (Out, error) {
		v, ok := Value[T](ctx)
		if !ok {
			var zero Out
			return zero, fmt.Errorf("apix: no %T in the context: Set.Authorize must put it there (WithValue)", v)
		}
		return f(v, ctx, in)
	}
}
