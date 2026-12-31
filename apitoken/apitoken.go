// Package apitoken is personal access tokens: a signed-in user issues a token in the UI (shown
// once), an agent or a script sends it as "Authorization: Bearer <token>" and acts as that user.
// Only the SHA-256 of a token is stored; a token is recognizable by the project's prefix
// ("money_…") in configs and secret scanners.
//
// The table belongs to the project (its migration, its foreign key to its users):
//
//	CREATE TABLE api_tokens (
//	    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
//	    user_id      uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,   -- any type: the owner
//	    name         text NOT NULL CHECK (name <> '' AND length(name) <= 100),
//	    token_hash   bytea NOT NULL UNIQUE,
//	    created_at   timestamptz NOT NULL DEFAULT now(),
//	    last_used_at timestamptz
//	);
//	CREATE INDEX api_tokens_user_idx ON api_tokens (user_id);
//
// Every query is scoped by the owner, except the lookup of a token's owner by its hash.
//
// A scope (Options.ScopeColumn, e.g. organization_id): the tokens also belong to a scope the owner
// acts in. Then the store is used through Scoped(scope): Create writes the scope, List and Revoke
// see only its tokens; Require puts the token's scope into the context (ScopeFrom).
//
// Permissions (Options.PermissionsColumn: permissions text[] NOT NULL DEFAULT '{}'): every personal
// access token is limited to the operations it was issued for (CreateWith; tokenpage issues no other
// kind) — there is no token of the owner's full access. Each entry is an operation's name (apix: the
// tool of MCP, the route of the API; or a surface of the project's own, e.g. /v1) or Read, every
// operation that changes nothing; a token without any may do nothing. A limit only narrows: the
// operations still check what the owner may do. Require puts them into the context
// (PermissionsFrom); apix and mcpx enforce them (a tool the token does not allow is not listed, its
// call and its API route answer 403). A store without the column is of another kind of credential
// (a device's sign-in of appauth, a bot's, a source's): its tokens are not limited.
//
//	ALTER TABLE api_tokens ADD COLUMN permissions text[] NOT NULL DEFAULT '{}';
//	UPDATE api_tokens SET permissions = ARRAY['list_tasks', …]; -- the tokens issued before: every operation of then
package apitoken

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/grey0ne/go_utils/db"

	"github.com/grey0ne/go_utils/httpx"
)

var (
	ErrNotFound     = errors.New("apitoken: not found")
	ErrNameRequired = errors.New("apitoken: a name is required")
	ErrNameTooLong  = errors.New("apitoken: the name is longer than 100 characters")
	// ErrScopeRequired: a store with a ScopeColumn is used without Scoped.
	ErrScopeRequired = errors.New("apitoken: the store has a scope column: use Scoped(scope)")
	// ErrPermissions: a permission that is not an operation's name or Read, too many of them, none
	// for a store with a PermissionsColumn (Create there), or any for a store without one.
	ErrPermissions = errors.New("apitoken: invalid permissions")
)

// Read: the permission of every operation that changes nothing (apix.Read).
const Read = "read"

// MaxPermissions: the most entries of a token's permissions.
const MaxPermissions = 100

var permissionRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// Permissions of a token: the operations it may run (names, or Read for every reading one); none:
// nothing.
type Permissions []string

// Allows: the operation of the name (read: it changes nothing) may run with the token.
func (p Permissions) Allows(name string, read bool) bool {
	for _, e := range p {
		if e == name || e == Read && read {
			return true
		}
	}
	return false
}

// Normalize checks the entries and returns them sorted without repeats (Read first).
func (p Permissions) Normalize() (Permissions, error) {
	if len(p) > MaxPermissions {
		return nil, ErrPermissions
	}
	seen := map[string]bool{}
	var out Permissions
	for _, e := range p {
		e = strings.TrimSpace(e)
		if !permissionRe.MatchString(e) {
			return nil, ErrPermissions
		}
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		switch {
		case a == b:
			return 0
		case a == Read:
			return -1
		case b == Read:
			return 1
		}
		return strings.Compare(a, b)
	})
	return out, nil
}

// MaxNameLength: the name says where the token is used ("laptop, Claude Code").
const MaxNameLength = 100

// Options of a Store.
type Options struct {
	// Prefix of the issued tokens, e.g. "money_" (required).
	Prefix string
	// Table and OwnerColumn: default "api_tokens" and "user_id". The owner column may be of any
	// type with a text form (uuid, text): owners are strings here.
	Table       string
	OwnerColumn string
	// ScopeColumn: optional, the column of the scope the owner acts in (e.g. "organization_id").
	ScopeColumn string
	// PermissionsColumn: the text[] column of the tokens' permissions ("permissions"): required of
	// the personal access tokens (tokenpage); a store of another credential leaves it out.
	PermissionsColumn string
}

var identifier = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// Store issues, lists, revokes and checks the tokens.
type Store struct {
	pool   *pgxpool.Pool
	prefix string
	table  string
	owner  string
	// scopeCol: "" without scopes; scope: the value of a Scoped store ("" when not scoped).
	scopeCol string
	scope    string
	// permsCol: "" without permissions.
	permsCol string
}

// New returns the store; it panics on bad options (a programming error).
func New(pool *pgxpool.Pool, opts Options) *Store {
	if opts.Table == "" {
		opts.Table = "api_tokens"
	}
	if opts.OwnerColumn == "" {
		opts.OwnerColumn = "user_id"
	}
	if opts.Prefix == "" || !identifier.MatchString(opts.Table) || !identifier.MatchString(opts.OwnerColumn) ||
		opts.ScopeColumn != "" && !identifier.MatchString(opts.ScopeColumn) ||
		opts.PermissionsColumn != "" && !identifier.MatchString(opts.PermissionsColumn) {
		panic("apitoken: a prefix and plain table and column names are required")
	}
	return &Store{pool: pool, prefix: opts.Prefix, table: opts.Table, owner: opts.OwnerColumn, scopeCol: opts.ScopeColumn, permsCol: opts.PermissionsColumn}
}

// HasPermissions: the tokens are limited (a PermissionsColumn).
func (s *Store) HasPermissions() bool { return s.permsCol != "" }

// perms is the select expression of the permissions ('{}' without the column).
func (s *Store) perms() string {
	if s.permsCol == "" {
		return `'{}'::text[]`
	}
	return s.permsCol
}

// Scoped is the store bound to a scope (a store with Options.ScopeColumn): Create writes it, List,
// Revoke and RevokeAll see only its tokens.
func (s *Store) Scoped(scope string) *Store {
	c := *s
	c.scope = scope
	return &c
}

// Scope of a Scoped store ("" when not scoped).
func (s *Store) Scope() string { return s.scope }

// where: the condition of the owner's (and the scope's) tokens, its arguments from $1.
func (s *Store) where(owner string) (string, []any, error) {
	if s.scopeCol == "" {
		return s.owner + `::text = $1`, []any{owner}, nil
	}
	if s.scope == "" {
		return "", nil, ErrScopeRequired
	}
	return s.owner + `::text = $1 AND ` + s.scopeCol + `::text = $2`, []any{owner, s.scope}, nil
}

// Token is an issued token as its owner sees it (never the secret).
type Token struct {
	ID         string
	Name       string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	// Permissions: what it may do (empty without a PermissionsColumn).
	Permissions Permissions
}

// Hash is what is stored of a token.
func Hash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// NormalizeName collapses the spaces of a token's name and checks it.
func NormalizeName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	switch {
	case name == "":
		return "", ErrNameRequired
	case utf8.RuneCountInString(name) > MaxNameLength:
		return name, ErrNameTooLong
	}
	return name, nil
}

// Create issues a token of a store without permissions (a device's, a bot's): the secret is
// returned this once. A store with a PermissionsColumn refuses it (ErrPermissions): CreateWith.
func (s *Store) Create(ctx context.Context, owner, name string) (string, Token, error) {
	return s.CreateWith(ctx, owner, name, nil)
}

// CreateWith issues a token limited to the permissions (at least one with a PermissionsColumn,
// none without); ErrPermissions otherwise or for invalid ones. The caller checks that the names are
// its operations (tokenpage offers only those).
func (s *Store) CreateWith(ctx context.Context, owner, name string, perms Permissions) (string, Token, error) {
	name, err := NormalizeName(name)
	if err != nil {
		return "", Token{}, err
	}
	if perms, err = perms.Normalize(); err != nil {
		return "", Token{}, err
	}
	if (len(perms) > 0) != (s.permsCol != "") {
		return "", Token{}, ErrPermissions
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", Token{}, err
	}
	secret := s.prefix + base64.RawURLEncoding.EncodeToString(b)
	t := Token{Name: name, Permissions: perms}
	columns, values, args := s.owner+`, name, token_hash`, `$1, $2, $3`, []any{owner, name, Hash(secret)}
	if s.scopeCol != "" {
		if s.scope == "" {
			return "", Token{}, ErrScopeRequired
		}
		columns, values, args = columns+`, `+s.scopeCol, values+`, $`+strconv.Itoa(len(args)+1), append(args, s.scope)
	}
	if s.permsCol != "" {
		columns, values, args = columns+`, `+s.permsCol, values+`, $`+strconv.Itoa(len(args)+1), append(args, []string(perms))
	}
	err = db.QueryRow(ctx, s.pool, "apitoken.create", `INSERT INTO `+s.table+` (`+columns+`) VALUES (`+values+`)
		RETURNING id::text, created_at`, args...).Scan(&t.ID, &t.CreatedAt)
	if err != nil {
		return "", Token{}, err
	}
	return secret, t, nil
}

// List returns the owner's tokens, newest first.
func (s *Store) List(ctx context.Context, owner string) ([]Token, error) {
	cond, args, err := s.where(owner)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, s.pool, "apitoken.list", `SELECT id::text, name, created_at, last_used_at, `+s.perms()+` FROM `+s.table+`
		WHERE `+cond+` ORDER BY created_at DESC, id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Token, error) {
		var t Token
		var perms []string
		err := r.Scan(&t.ID, &t.Name, &t.CreatedAt, &t.LastUsedAt, &perms)
		if len(perms) > 0 {
			t.Permissions = perms
		}
		return t, err
	})
}

// Get returns the owner's token (of the scope, when scoped); ErrNotFound for another owner's or an
// unknown id.
func (s *Store) Get(ctx context.Context, owner, id string) (Token, error) {
	cond, args, err := s.where(owner)
	if err != nil {
		return Token{}, err
	}
	var t Token
	var perms []string
	err = db.QueryRow(ctx, s.pool, "apitoken.get", `SELECT id::text, name, created_at, last_used_at, `+s.perms()+` FROM `+s.table+`
		WHERE `+cond+` AND id::text = $`+strconv.Itoa(len(args)+1), append(args, id)...).Scan(&t.ID, &t.Name, &t.CreatedAt, &t.LastUsedAt, &perms)
	if errors.Is(err, pgx.ErrNoRows) {
		return Token{}, ErrNotFound
	}
	if len(perms) > 0 {
		t.Permissions = perms
	}
	return t, err
}

// Revoke deletes the owner's token; ErrNotFound for another owner's or an unknown id.
func (s *Store) Revoke(ctx context.Context, owner, id string) error {
	cond, args, err := s.where(owner)
	if err != nil {
		return err
	}
	tag, err := db.Exec(ctx, s.pool, "apitoken.revoke", `DELETE FROM `+s.table+` WHERE `+cond+` AND id::text = $`+strconv.Itoa(len(args)+1), append(args, id)...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RevokeAll deletes every token of the owner (of the scope, when scoped; e.g. when the owner loses
// access).
func (s *Store) RevokeAll(ctx context.Context, owner string) error {
	cond, args, err := s.where(owner)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, s.pool, "apitoken.revoke_all", `DELETE FROM `+s.table+` WHERE `+cond, args...)
	return err
}

// Owner returns the owner of a token and records its use; ErrNotFound for an unknown or revoked
// token, or one without the prefix.
func (s *Store) Owner(ctx context.Context, token string) (string, error) {
	id, err := s.Identify(ctx, token)
	return id.Owner, err
}

// Identity of a token: its owner, scope ("" without a ScopeColumn) and permissions (Limited: the
// store has a PermissionsColumn; then empty Permissions allow nothing).
type Identity struct {
	Owner       string
	Scope       string
	Permissions Permissions
	Limited     bool
}

// Identify returns the owner and the scope of a token and records its use; ErrNotFound for an
// unknown or revoked token, or one without the prefix.
func (s *Store) Identify(ctx context.Context, token string) (Identity, error) {
	if !strings.HasPrefix(token, s.prefix) {
		return Identity{}, ErrNotFound
	}
	scope := `''`
	if s.scopeCol != "" {
		scope = s.scopeCol + `::text`
	}
	var id Identity
	var perms []string
	err := db.QueryRow(ctx, s.pool, "apitoken.identify", `UPDATE `+s.table+` SET last_used_at = now() WHERE token_hash = $1
		RETURNING `+s.owner+`::text, `+scope+`, `+s.perms(), Hash(token)).Scan(&id.Owner, &id.Scope, &perms)
	if errors.Is(err, pgx.ErrNoRows) {
		return Identity{}, ErrNotFound
	}
	if len(perms) > 0 {
		id.Permissions = perms
	}
	id.Limited = s.permsCol != ""
	return id, err
}

// Bearer is the token of "Authorization: Bearer <token>" ("" without one).
func Bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) < 7 || !strings.EqualFold(h[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(h[7:])
}

type ownerKey struct{}

// OwnerFrom is the owner of the request's token (Require), "" without one.
func OwnerFrom(ctx context.Context) string {
	o, _ := ctx.Value(ownerKey{}).(string)
	return o
}

// WithOwner puts an owner into the context (Require does it; tests may).
func WithOwner(ctx context.Context, owner string) context.Context {
	return context.WithValue(ctx, ownerKey{}, owner)
}

type scopeKey struct{}

// ScopeFrom is the scope of the request's token (Require; "" without a ScopeColumn).
func ScopeFrom(ctx context.Context) string {
	sc, _ := ctx.Value(scopeKey{}).(string)
	return sc
}

// WithScope puts a scope into the context (Require does it; tests may).
func WithScope(ctx context.Context, scope string) context.Context {
	return context.WithValue(ctx, scopeKey{}, scope)
}

type permissionsKey struct{}

// PermissionsFrom: the permissions of the request's token (Require) and whether the caller is
// limited by them (false: a session's caller, a token of a store without permissions).
func PermissionsFrom(ctx context.Context) (Permissions, bool) {
	p, ok := ctx.Value(permissionsKey{}).(Permissions)
	return p, ok
}

// WithPermissions limits the context's caller to the permissions (Require does it; tests may).
// A nil p is no limit; an empty non-nil one allows nothing.
func WithPermissions(ctx context.Context, p Permissions) context.Context {
	if p == nil {
		return ctx
	}
	return context.WithValue(ctx, permissionsKey{}, p)
}

// Limit: the identity's permissions for WithPermissions (nil: not limited, a store without
// permissions; else non-nil, empty allowing nothing).
func (id Identity) Limit() Permissions {
	if !id.Limited {
		return nil
	}
	if id.Permissions == nil {
		return Permissions{}
	}
	return id.Permissions
}

// Permits: the caller of the context (limited or not) may run the operation.
func Permits(ctx context.Context, name string, read bool) bool {
	p, limited := PermissionsFrom(ctx)
	return !limited || p.Allows(name, read)
}

// Require lets only requests with a valid bearer token through, their owner in the context
// (OwnerFrom) with its scope (ScopeFrom) and permissions (PermissionsFrom). Without one: 401 with WWW-Authenticate of the realm (the project's name) and the
// hint in the JSON error (httpx.JSONError: {"error": "unauthorized", "message": …} — where to
// issue a token, e.g. "create one at https://money.grey.one/tokens").
// These requests carry no cookies: mount them outside the CSRF protection of the pages.
func (s *Store) Require(realm, hint string, logError func(msg string, args ...any)) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := Bearer(r)
			if token == "" {
				unauthorized(w, realm, "a bearer token is required: "+hint)
				return
			}
			id, err := s.Identify(r.Context(), token)
			if errors.Is(err, ErrNotFound) {
				unauthorized(w, realm, "unknown or revoked token: "+hint)
				return
			} else if err != nil {
				if logError != nil {
					logError("apitoken: lookup", "err", err)
				}
				httpx.JSONError(w, http.StatusInternalServerError, "internal", "internal error")
				return
			}
			next.ServeHTTP(w, r.WithContext(WithPermissions(WithScope(WithOwner(r.Context(), id.Owner), id.Scope), id.Limit())))
		})
	}
}

func unauthorized(w http.ResponseWriter, realm, message string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="`+strings.ReplaceAll(realm, `"`, "")+`"`)
	httpx.JSONError(w, http.StatusUnauthorized, "unauthorized", message)
}
