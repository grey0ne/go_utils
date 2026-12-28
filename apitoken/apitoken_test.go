package apitoken

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/grey0ne/go_utils/dbtest"
)

// Owners of two kinds: uuid users (money) and text subjects (greymail).
var migrations = fstest.MapFS{"0001_init.sql": {Data: []byte(`
CREATE TABLE users (id uuid PRIMARY KEY DEFAULT gen_random_uuid());
CREATE TABLE api_tokens (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name text NOT NULL CHECK (name <> '' AND length(name) <= 100),
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);
CREATE TABLE people (sub text PRIMARY KEY);
CREATE TABLE agent_tokens (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_sub text NOT NULL REFERENCES people (sub) ON DELETE CASCADE,
    name text NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);
CREATE TABLE limited_tokens (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name text NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    permissions text[] NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);
CREATE TABLE org_tokens (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    organization_id uuid NOT NULL,
    name text NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);`)}}

func TestTokens(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Pool(t, migrations)
	var alice, bob string
	if err := pool.QueryRow(ctx, `INSERT INTO users DEFAULT VALUES RETURNING id::text`).Scan(&alice); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO users DEFAULT VALUES RETURNING id::text`).Scan(&bob); err != nil {
		t.Fatal(err)
	}
	s := New(pool, Options{Prefix: "test_"})

	secret, tok, err := s.Create(ctx, alice, "  my   laptop ")
	if err != nil || !strings.HasPrefix(secret, "test_") || len(secret) < 40 || tok.Name != "my laptop" || tok.ID == "" {
		t.Fatalf("create: %q %+v %v", secret, tok, err)
	}
	if _, _, err := s.Create(ctx, alice, "   "); !errors.Is(err, ErrNameRequired) {
		t.Errorf("empty name: %v", err)
	}
	if _, _, err := s.Create(ctx, alice, strings.Repeat("я", 101)); !errors.Is(err, ErrNameTooLong) {
		t.Errorf("long name: %v", err)
	}
	var stored []byte
	if err := pool.QueryRow(ctx, `SELECT token_hash FROM api_tokens`).Scan(&stored); err != nil || string(stored) != string(Hash(secret)) {
		t.Fatalf("only the hash is stored: %v", err)
	}

	if owner, err := s.Owner(ctx, secret); err != nil || owner != alice {
		t.Fatalf("owner: %q %v", owner, err)
	}
	for _, bad := range []string{"", "test_nope", secret[5:], "other_" + secret[5:], secret + "x"} {
		if _, err := s.Owner(ctx, bad); !errors.Is(err, ErrNotFound) {
			t.Errorf("owner of %q: %v", bad, err)
		}
	}
	list, err := s.List(ctx, alice)
	if err != nil || len(list) != 1 || list[0].LastUsedAt == nil {
		t.Fatalf("list: %+v %v", list, err)
	}
	if list, _ := s.List(ctx, bob); len(list) != 0 {
		t.Fatalf("bob sees alice's token: %+v", list)
	}

	// Another owner's id, an unknown and a malformed id are not found; the owner revokes.
	for _, c := range []struct{ owner, id string }{{bob, tok.ID}, {alice, "00000000-0000-0000-0000-000000000000"}, {alice, "x"}} {
		if err := s.Revoke(ctx, c.owner, c.id); !errors.Is(err, ErrNotFound) {
			t.Errorf("revoke %v: %v", c, err)
		}
	}
	if err := s.Revoke(ctx, alice, tok.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Owner(ctx, secret); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked token works: %v", err)
	}

	// A text owner column of another table.
	if _, err := pool.Exec(ctx, `INSERT INTO people VALUES ('sub-1')`); err != nil {
		t.Fatal(err)
	}
	g := New(pool, Options{Prefix: "gm_", Table: "agent_tokens", OwnerColumn: "user_sub"})
	secret, _, err = g.Create(ctx, "sub-1", "agent")
	if err != nil {
		t.Fatal(err)
	}
	if owner, err := g.Owner(ctx, secret); err != nil || owner != "sub-1" {
		t.Fatalf("text owner: %q %v", owner, err)
	}
	if _, err := s.Owner(ctx, secret); !errors.Is(err, ErrNotFound) {
		t.Fatal("a token of another store")
	}
	if err := g.RevokeAll(ctx, "sub-1"); err != nil {
		t.Fatal(err)
	}
	if list, _ := g.List(ctx, "sub-1"); len(list) != 0 {
		t.Fatal("revoke all")
	}

	// Require: 401 without or with a bad token, the owner in the context with a good one.
	secret, _, _ = s.Create(ctx, bob, "cli")
	h := s.Require("test", "create one at /tokens", nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(OwnerFrom(r.Context())))
	}))
	for header, want := range map[string]int{"": 401, "Bearer ": 401, "Bearer test_x": 401, "Basic abc": 401, "Bearer " + secret: 200, "bearer " + secret: 200} {
		req := httptest.NewRequest("POST", "/mcp", nil)
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want || (want == 401 && (rec.Header().Get("WWW-Authenticate") != `Bearer realm="test"` || !strings.Contains(rec.Body.String(), "/tokens"))) ||
			(want == 200 && rec.Body.String() != bob) {
			t.Errorf("%q: %d %v %q", header, rec.Code, rec.Header(), rec.Body.String())
		}
	}
}

func TestOptions(t *testing.T) {
	for _, o := range []Options{{}, {Prefix: "x_", Table: "t; DROP"}, {Prefix: "x_", OwnerColumn: "a b"}, {Prefix: "x_", ScopeColumn: "x--"}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%+v: no panic", o)
				}
			}()
			New(nil, o)
		}()
	}
}

// TestScopes: the tokens of one owner in two scopes (organizations) are apart; the scope of a
// token reaches the request.
func TestScopes(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Pool(t, migrations)
	var alice string
	if err := pool.QueryRow(ctx, `INSERT INTO users DEFAULT VALUES RETURNING id::text`).Scan(&alice); err != nil {
		t.Fatal(err)
	}
	orgA, orgB := "00000000-0000-0000-0000-00000000000a", "00000000-0000-0000-0000-00000000000b"
	s := New(pool, Options{Prefix: "org_", Table: "org_tokens", ScopeColumn: "organization_id"})

	if _, _, err := s.Create(ctx, alice, "x"); !errors.Is(err, ErrScopeRequired) {
		t.Fatalf("create without a scope: %v", err)
	}
	if _, err := s.List(ctx, alice); !errors.Is(err, ErrScopeRequired) {
		t.Fatalf("list without a scope: %v", err)
	}
	if err := s.Revoke(ctx, alice, "x"); !errors.Is(err, ErrScopeRequired) {
		t.Fatalf("revoke without a scope: %v", err)
	}
	a, b := s.Scoped(orgA), s.Scoped(orgB)
	secretA, tokA, err := a.Create(ctx, alice, "in A")
	if err != nil {
		t.Fatal(err)
	}
	secretB, _, err := b.Create(ctx, alice, "in B")
	if err != nil {
		t.Fatal(err)
	}
	if list, err := a.List(ctx, alice); err != nil || len(list) != 1 || list[0].Name != "in A" {
		t.Fatalf("list A: %+v %v", list, err)
	}
	if err := b.Revoke(ctx, alice, tokA.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoke A's token in B: %v", err)
	}
	if id, err := s.Identify(ctx, secretB); err != nil || id.Owner != alice || id.Scope != orgB {
		t.Fatalf("identify B: %+v %v", id, err)
	}
	if owner, err := s.Owner(ctx, secretA); err != nil || owner != alice {
		t.Fatalf("owner A: %q %v", owner, err)
	}
	// Without a scope column the scope is empty.
	plain := New(pool, Options{Prefix: "test_"})
	secret, _, err := plain.Create(ctx, alice, "plain")
	if err != nil {
		t.Fatal(err)
	}
	if id, err := plain.Identify(ctx, secret); err != nil || id.Owner != alice || id.Scope != "" {
		t.Fatalf("identify plain: %+v %v", id, err)
	}

	h := s.Require("test", "hint", nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(OwnerFrom(r.Context()) + "@" + ScopeFrom(r.Context())))
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+secretA)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Body.String() != alice+"@"+orgA {
		t.Fatalf("require: %q", rec.Body.String())
	}
	if err := a.RevokeAll(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if list, _ := b.List(ctx, alice); len(list) != 1 {
		t.Fatal("RevokeAll in A touched B")
	}
	if _, err := s.Identify(ctx, secretA); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked: %v", err)
	}
}

func TestPermissions(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Pool(t, migrations)
	var alice string
	if err := pool.QueryRow(ctx, `INSERT INTO users DEFAULT VALUES RETURNING id::text`).Scan(&alice); err != nil {
		t.Fatal(err)
	}
	s := New(pool, Options{Prefix: "test_", Table: "limited_tokens", PermissionsColumn: "permissions"})
	if !s.HasPermissions() || New(pool, Options{Prefix: "x_"}).HasPermissions() {
		t.Fatal("HasPermissions")
	}
	secret, tok, err := s.CreateWith(ctx, alice, "triage", Permissions{"set_request_triaged", " list_requests", Read, "list_requests"})
	if err != nil || strings.Join(tok.Permissions, ",") != "read,list_requests,set_request_triaged" {
		t.Fatalf("create: %+v %v", tok, err)
	}
	// No token of the full access: Create (no permissions) is refused.
	if _, _, err := s.Create(ctx, alice, "laptop"); !errors.Is(err, ErrPermissions) {
		t.Fatalf("full: %v", err)
	}
	id, err := s.Identify(ctx, secret)
	if err != nil || id.Owner != alice || !id.Limited || strings.Join(id.Permissions, ",") != "read,list_requests,set_request_triaged" {
		t.Fatalf("identify: %+v %v", id, err)
	}
	if !id.Permissions.Allows("get_request", true) || !id.Permissions.Allows("set_request_triaged", false) || id.Permissions.Allows("set_request_status", false) {
		t.Error("allows")
	}
	// A token issued before the permissions (none in its row) may do nothing.
	empty, _, err := s.CreateWith(ctx, alice, "old", Permissions{Read})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE limited_tokens SET permissions = '{}' WHERE name = 'old'`); err != nil {
		t.Fatal(err)
	}
	if id, err := s.Identify(ctx, empty); err != nil || !id.Limited || id.Limit() == nil || len(id.Limit()) != 0 || id.Permissions.Allows("get_request", true) {
		t.Fatalf("empty: %+v %v", id, err)
	}
	list, err := s.List(ctx, alice)
	if err != nil || len(list) != 2 || len(list[0].Permissions) != 0 || len(list[1].Permissions) != 3 {
		t.Fatalf("list: %+v %v", list, err)
	}
	// Another store's tokens (no column) are not limited.
	plain := New(pool, Options{Prefix: "test_"})
	ps, _, err := plain.Create(ctx, alice, "device")
	if err != nil {
		t.Fatal(err)
	}
	if id, err := plain.Identify(ctx, ps); err != nil || id.Limited || id.Limit() != nil {
		t.Fatalf("plain: %+v %v", id, err)
	}
	if !Permits(context.Background(), "x", false) || Permits(WithPermissions(context.Background(), Permissions{}), "x", true) {
		t.Error("permits")
	}
	for _, bad := range []Permissions{{"Bad"}, {"a b"}, {""}, make(Permissions, MaxPermissions+1)} {
		if _, _, err := s.CreateWith(ctx, alice, "x", bad); !errors.Is(err, ErrPermissions) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	// A store without the column issues only full tokens.
	if _, _, err := New(pool, Options{Prefix: "test_"}).CreateWith(ctx, alice, "x", Permissions{Read}); !errors.Is(err, ErrPermissions) {
		t.Errorf("no column: %v", err)
	}
	// Require puts them into the context.
	var got Permissions
	h := s.Require("test", "hint", nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got, _ = PermissionsFrom(r.Context()) }))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if len(got) != 3 {
		t.Errorf("require: %v", got)
	}
}
