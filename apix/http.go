package apix

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/grey0ne/go_utils/apitoken"
)

// Authenticator finds the caller of an API request: its owner and scope ("" and nil: no
// credentials; an error refuses the request, an *Error with its status, e.g. Unauthorized).
type Authenticator func(r *http.Request) (owner, scope string, err error)

type permissionsKey struct{}

// Restrict records the permissions of the request's credentials (an Authenticator calls it; Tokens
// does): the route then runs only the operations they allow (nil: no limit; empty: none). Outside a
// route it does nothing.
func Restrict(r *http.Request, p apitoken.Permissions) {
	if l, ok := r.Context().Value(permissionsKey{}).(*apitoken.Permissions); ok {
		*l = p
	}
}

// Tokens authenticates the bearer token of an apitoken store (the same tokens as mcpx's), limited
// to the token's permissions.
func Tokens(store *apitoken.Store) Authenticator {
	return func(r *http.Request) (string, string, error) {
		token := apitoken.Bearer(r)
		if token == "" {
			return "", "", nil
		}
		id, err := store.Identify(r.Context(), token)
		if errors.Is(err, apitoken.ErrNotFound) {
			return "", "", Unauthorized("unknown or revoked token")
		} else if err != nil {
			return "", "", err
		}
		Restrict(r, id.Limit())
		return id.Owner, id.Scope, nil
	}
}

// Either tries the authenticators in order: the first that finds a caller (or fails) decides.
func Either(auths ...Authenticator) Authenticator {
	return func(r *http.Request) (string, string, error) {
		for _, a := range auths {
			if owner, scope, err := a(r); err != nil || owner != "" {
				return owner, scope, err
			}
		}
		return "", "", nil
	}
}

// HTTP is how a Set is served as a JSON API.
type HTTP struct {
	// Auth finds the caller; nil: every call is anonymous (only Public operations answer).
	Auth Authenticator
	// Realm of the WWW-Authenticate challenge of a 401 (Bearer realm="…"; default: none).
	Realm string
	// Cookie: the name of the session cookie Auth also accepts, for the description (a cookie
	// scheme besides bearer). CookieOnly: Auth reads only the cookie (no bearer scheme, no
	// WWW-Authenticate challenge).
	Cookie     string
	CookieOnly bool
	// Hint: where a client gets credentials, in a 401's message ("create a token at https://…/tokens").
	Hint string
	// Prefix of the API ("/api/"): any other path under it answers a JSON 404, and the OpenAPI
	// description is served at Prefix+"openapi.json".
	Prefix string
	// Info of the OpenAPI description.
	Info Info
	// MaxBody: the largest JSON body (default 1 MiB).
	MaxBody int64
	// Middleware wraps every route (optional; e.g. a project's own rate limit).
	Middleware func(http.Handler) http.Handler
	Log        *slog.Logger
}

// Info of the OpenAPI description.
type Info struct {
	Title, Version, Description string
	// ServerURL: the API's base URL (https://money.grey.one), optional.
	ServerURL string
}

var wildcardRe = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)(\.\.\.)?\}`)

// pathParams of a ServeMux pattern ("/api/files/{path...}" → path).
func pathParams(path string) []string {
	var names []string
	for _, m := range wildcardRe.FindAllStringSubmatch(path, -1) {
		names = append(names, m[1])
	}
	return names
}

// Register adds the operations with a Path to the mux (one route each: "GET /api/tasks/{id}"),
// the JSON 404 of Prefix and the OpenAPI description. Bearer endpoints need no CSRF protection:
// mount the mux's API outside http.CrossOriginProtection unless the API accepts the session's
// cookie too (then keep it inside).
func (s *Set) Register(mux *http.ServeMux, h HTTP) {
	if h.MaxBody <= 0 {
		h.MaxBody = 1 << 20
	}
	if h.Log == nil {
		h.Log = slog.New(slog.DiscardHandler)
	}
	wrap := func(x http.Handler) http.Handler {
		if h.Middleware != nil {
			return h.Middleware(x)
		}
		return x
	}
	for i, m := range s.Metas() {
		if m.Path == "" {
			continue
		}
		for _, p := range pathParams(m.Path) {
			if m.Handler == nil && (m.Input.Properties == nil || m.Input.Properties[p] == nil) {
				panic("apix: operation " + m.Name + ": the input has no field " + p + " of its path")
			}
		}
		mux.Handle(m.Method+" "+m.Path, wrap(s.route(s.Ops[i], m, h)))
	}
	if h.Prefix != "" {
		spec, err := json.MarshalIndent(s.OpenAPI(h), "", "  ")
		if err != nil {
			panic("apix: the OpenAPI description: " + err.Error())
		}
		mux.Handle("GET "+h.Prefix+"openapi.json", wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write(spec)
		})))
		mux.Handle(h.Prefix, wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			WriteError(w, NotFound("no such API endpoint: "+r.Method+" "+r.URL.Path))
		})))
	}
}

// route serves one operation.
func (s *Set) route(op Operation, m Meta, h HTTP) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fail := func(err error) {
			e := AsError(err)
			if e == nil {
				h.Log.Error("api: "+m.Name, "err", err)
			} else if e.Status == http.StatusUnauthorized && !h.CookieOnly && w.Header().Get("WWW-Authenticate") == "" {
				challenge := "Bearer"
				if h.Realm != "" {
					challenge += ` realm="` + strings.ReplaceAll(h.Realm, `"`, "") + `"`
				}
				w.Header().Set("WWW-Authenticate", challenge)
			}
			WriteError(w, err)
		}
		ctx := context.WithValue(r.Context(), requestKey{}, r)
		if h.Auth != nil {
			var limit apitoken.Permissions
			r = r.WithContext(context.WithValue(r.Context(), permissionsKey{}, &limit))
			owner, scope, err := h.Auth(r)
			if err != nil {
				if e := AsError(err); e != nil && e.Status == http.StatusUnauthorized && h.Hint != "" {
					err = Unauthorized(e.Message + ": " + h.Hint)
				}
				fail(err)
				return
			}
			ctx = apitoken.WithPermissions(WithCaller(ctx, owner, scope), limit)
		}
		if Owner(ctx) == "" && !m.Public {
			msg := "credentials are required"
			if h.Hint != "" {
				msg = "a bearer token is required: " + h.Hint
			}
			fail(Unauthorized(msg))
			return
		}
		if m.Handler != nil {
			if err := Permitted(ctx, m); err != nil {
				fail(err)
				return
			}
			if s.Authorize != nil {
				var err error
				if ctx, err = s.Authorize(ctx); err != nil {
					fail(s.mapError(err))
					return
				}
			}
			if !s.Available(ctx, m) {
				fail(unavailable(m))
				return
			}
			if err := m.Handler(w, r.WithContext(ctx)); err != nil {
				fail(s.mapError(err))
			}
			return
		}
		input, err := requestInput(w, r, m, h.MaxBody)
		if err != nil {
			fail(err)
			return
		}
		out, err := s.Run(ctx, op, input)
		if err != nil {
			fail(err)
			return
		}
		if m.Status == http.StatusNoContent {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, m.Status, out)
	})
}

// requestInput gathers the input object of a request: the path's values, the query's parameters
// (each a field of the input; its schema's type converts the text) and the JSON body's fields.
func requestInput(w http.ResponseWriter, r *http.Request, m Meta, maxBody int64) (json.RawMessage, error) {
	obj := map[string]any{}
	if r.Body != nil && r.Body != http.NoBody {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				return nil, NewError(http.StatusRequestEntityTooLarge, CodeInvalidRequest, "the body is larger than "+strconv.FormatInt(maxBody, 10)+" bytes")
			}
			return nil, BadRequest("reading the body: " + err.Error())
		}
		if len(bytes.TrimSpace(body)) > 0 {
			dec := json.NewDecoder(bytes.NewReader(body))
			dec.UseNumber()
			if err := dec.Decode(&obj); err != nil || obj == nil {
				return nil, BadRequest("the body must be a JSON object")
			}
		}
	}
	props := m.Input.Properties
	for key, values := range r.URL.Query() {
		p := props[key]
		if p == nil {
			return nil, BadRequest("unknown parameter " + key)
		}
		if _, ok := obj[key]; ok {
			return nil, BadRequest("parameter " + key + " is both in the query and in the body")
		}
		v, err := convertParam(p, values)
		if err != nil {
			return nil, BadRequest("parameter " + key + ": " + err.Error())
		}
		obj[key] = v
	}
	for _, name := range pathParams(m.Path) {
		v, err := convertParam(props[name], []string{r.PathValue(name)})
		if err != nil {
			return nil, BadRequest("path " + name + ": " + err.Error())
		}
		obj[name] = v
	}
	return json.Marshal(obj)
}

func schemaTypes(s *jsonschema.Schema) []string {
	if s.Type != "" {
		return []string{s.Type}
	}
	return s.Types
}

// convertParam reads text values as the property's type.
func convertParam(p *jsonschema.Schema, values []string) (any, error) {
	types := schemaTypes(p)
	if slices.Contains(types, "array") {
		items := &jsonschema.Schema{Type: "string"}
		if p.Items != nil {
			items = p.Items
		}
		var vs []string
		for _, v := range values {
			vs = append(vs, strings.Split(v, ",")...)
		}
		out := make([]any, 0, len(vs))
		for _, v := range vs {
			if v == "" {
				continue
			}
			x, err := convertParam(items, []string{v})
			if err != nil {
				return nil, err
			}
			out = append(out, x)
		}
		return out, nil
	}
	v := values[len(values)-1]
	switch {
	case slices.Contains(types, "integer"):
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, errors.New("not an integer")
		}
		return n, nil
	case slices.Contains(types, "number"):
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return nil, errors.New("not a number")
		}
		return f, nil
	case slices.Contains(types, "boolean"):
		b, err := strconv.ParseBool(v)
		if err != nil {
			return nil, errors.New("not true or false")
		}
		return b, nil
	}
	return v, nil
}

type requestKey struct{}

// Request is the HTTP request of an operation called through the JSON API (its headers, the
// client's address); nil for an MCP call.
func Request(ctx context.Context) *http.Request {
	r, _ := ctx.Value(requestKey{}).(*http.Request)
	return r
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Raw is an API route that is not JSON in and out (a file's bytes): its handler writes the
// answer itself; the caller is authenticated and authorized like an Op's, its errors answered
// like an Op's. It is in the OpenAPI description, never an MCP tool.
type Raw struct {
	Name, Title, Description string
	// Group: its section (Op.Group); Role: the role the caller needs (Op.Role).
	Group, Role  string
	Kind         Kind
	Method, Path string
	Public       bool
	// The media types of the body and of the answer ("application/octet-stream"; "" none) and
	// the answer's status (default 200), for the description.
	RequestContent, ResponseContent string
	Status                          int
	// Query: the query parameters, for the description (a struct of them, like an Op's input).
	Query   any
	Handler func(w http.ResponseWriter, r *http.Request) error
}

// Meta implements Operation.
func (o Raw) Meta() Meta {
	if !nameRe.MatchString(o.Name) || o.Path == "" || o.Method == "" || o.Handler == nil || o.Kind < Read || o.Kind > Destructive {
		panic("apix: raw route " + o.Name + ": a snake_case name, a Kind, a method, a path and a handler are required")
	}
	m := Meta{Name: o.Name, Title: o.Title, Description: o.Description, Group: o.Group, Role: o.Role, Kind: o.Kind, Method: o.Method, Path: o.Path,
		Status: o.Status, Public: o.Public, Handler: o.Handler, RequestContent: o.RequestContent, ResponseContent: o.ResponseContent}
	if m.Status == 0 {
		m.Status = 200
	}
	m.Input = &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{}}
	if o.Query != nil {
		ts := schemaOfValue(o.Query)
		if ts.err != nil {
			panic("apix: raw route " + o.Name + ": " + ts.err.Error())
		}
		m.Input = ts.schema
	}
	return m
}

// Call implements Operation: a raw route is not callable with a JSON input.
func (o Raw) Call(context.Context, json.RawMessage) (any, error) {
	return nil, BadRequest(o.Name + " is served only over HTTP")
}

// copyProps is a shallow copy of a schema's properties without the names.
func copyProps(props map[string]*jsonschema.Schema, without []string) map[string]*jsonschema.Schema {
	out := maps.Clone(props)
	for _, n := range without {
		delete(out, n)
	}
	return out
}
