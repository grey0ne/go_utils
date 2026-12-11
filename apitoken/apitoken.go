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
package apitoken

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/grey0ne/go_utils/httpx"
)

var (
	ErrNotFound     = errors.New("apitoken: not found")
	ErrNameRequired = errors.New("apitoken: a name is required")
	ErrNameTooLong  = errors.New("apitoken: the name is longer than 100 characters")
)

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
}

var identifier = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// Store issues, lists, revokes and checks the tokens.
type Store struct {
	pool   *pgxpool.Pool
	prefix string
	table  string
	owner  string
}

// New returns the store; it panics on bad options (a programming error).
func New(pool *pgxpool.Pool, opts Options) *Store {
	if opts.Table == "" {
		opts.Table = "api_tokens"
	}
	if opts.OwnerColumn == "" {
		opts.OwnerColumn = "user_id"
	}
	if opts.Prefix == "" || !identifier.MatchString(opts.Table) || !identifier.MatchString(opts.OwnerColumn) {
		panic("apitoken: a prefix and plain table and column names are required")
	}
	return &Store{pool: pool, prefix: opts.Prefix, table: opts.Table, owner: opts.OwnerColumn}
}

// Token is an issued token as its owner sees it (never the secret).
type Token struct {
	ID         string
	Name       string
	CreatedAt  time.Time
	LastUsedAt *time.Time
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

// Create issues a token of the owner: the secret is returned this once.
func (s *Store) Create(ctx context.Context, owner, name string) (string, Token, error) {
	name, err := NormalizeName(name)
	if err != nil {
		return "", Token{}, err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", Token{}, err
	}
	secret := s.prefix + base64.RawURLEncoding.EncodeToString(b)
	t := Token{Name: name}
	err = s.pool.QueryRow(ctx, `INSERT INTO `+s.table+` (`+s.owner+`, name, token_hash) VALUES ($1, $2, $3)
		RETURNING id::text, created_at`, owner, name, Hash(secret)).Scan(&t.ID, &t.CreatedAt)
	if err != nil {
		return "", Token{}, err
	}
	return secret, t, nil
}

// List returns the owner's tokens, newest first.
func (s *Store) List(ctx context.Context, owner string) ([]Token, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text, name, created_at, last_used_at FROM `+s.table+`
		WHERE `+s.owner+`::text = $1 ORDER BY created_at DESC, id`, owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Token, error) {
		var t Token
		err := r.Scan(&t.ID, &t.Name, &t.CreatedAt, &t.LastUsedAt)
		return t, err
	})
}

// Revoke deletes the owner's token; ErrNotFound for another owner's or an unknown id.
func (s *Store) Revoke(ctx context.Context, owner, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM `+s.table+` WHERE `+s.owner+`::text = $1 AND id::text = $2`, owner, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RevokeAll deletes every token of the owner (e.g. when the owner loses access).
func (s *Store) RevokeAll(ctx context.Context, owner string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM `+s.table+` WHERE `+s.owner+`::text = $1`, owner)
	return err
}

// Owner returns the owner of a token and records its use; ErrNotFound for an unknown or revoked
// token, or one without the prefix.
func (s *Store) Owner(ctx context.Context, token string) (string, error) {
	if !strings.HasPrefix(token, s.prefix) {
		return "", ErrNotFound
	}
	var owner string
	err := s.pool.QueryRow(ctx, `UPDATE `+s.table+` SET last_used_at = now() WHERE token_hash = $1
		RETURNING `+s.owner+`::text`, Hash(token)).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return owner, err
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

// Require lets only requests with a valid bearer token through, their owner in the context
// (OwnerFrom). Without one: 401 with WWW-Authenticate of the realm (the project's name) and the
// hint in the body (where to issue a token, e.g. "create one at https://money.grey.one/tokens").
// These requests carry no cookies: mount them outside the CSRF protection of the pages.
func (s *Store) Require(realm, hint string, logError func(msg string, args ...any)) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := Bearer(r)
			if token == "" {
				unauthorized(w, realm, "a bearer token is required: "+hint)
				return
			}
			owner, err := s.Owner(r.Context(), token)
			if errors.Is(err, ErrNotFound) {
				unauthorized(w, realm, "unknown or revoked token: "+hint)
				return
			} else if err != nil {
				if logError != nil {
					logError("apitoken: lookup", "err", err)
				}
				http.Error(w, "Internal Server Error", http.StatusInternalServerError)
				return
			}
			next.ServeHTTP(w, r.WithContext(WithOwner(r.Context(), owner)))
		})
	}
}

func unauthorized(w http.ResponseWriter, realm, message string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="`+strings.ReplaceAll(realm, `"`, "")+`"`)
	http.Error(w, message, http.StatusUnauthorized)
}
