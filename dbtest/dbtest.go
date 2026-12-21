// Package dbtest gives tests a migrated database in a schema of their own, dropped when the
// test ends: tests of a package can run in parallel against one Postgres.
//
// Every query of the code under test must have a name (db.Query, db.Exec, db.Named): one without
// fails the test. The tests' own queries (a _test.go file calling pgx directly) may go unnamed.
//
// The database comes from TEST_DATABASE_URL only; without it the test is skipped. Never the
// service's own DATABASE_* settings: in a dev container those name the dev data. In the Grey
// projects it is the project's test database <name>_test in the shared dev Postgres (deploy
// README: Tests):
//
//	pc test                                                     # in the dev container
//	TEST_DATABASE_URL=$(pc testdb) go -C go_backend test ./...  # on the host
package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io/fs"
	"net/url"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/grey0ne/go_utils/db"
)

// URL is TEST_DATABASE_URL; the test is skipped when it is not set.
func URL(t testing.TB) string {
	t.Helper()
	u := os.Getenv("TEST_DATABASE_URL")
	if u == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	return u
}

// Pool returns a pool whose search_path is a new schema with migrations applied (nil: empty).
func Pool(t testing.TB, migrations fs.FS) *pgxpool.Pool {
	t.Helper()
	pool, _ := PoolURL(t, migrations)
	return pool
}

// PoolURL is Pool that also returns a database URL of the same schema, for code under test
// that opens its own connections.
func PoolURL(t testing.TB, migrations fs.FS) (*pgxpool.Pool, string) {
	t.Helper()
	base := URL(t)
	ctx := context.Background()
	buf := make([]byte, 6)
	_, _ = rand.Read(buf)
	schema := "test_" + hex.EncodeToString(buf)

	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("test database: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		_ = admin.Close(ctx)
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		_ = admin.Close(context.Background())
	})

	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	schemaURL := u.String()

	pool, err := db.Open(ctx, schemaURL, db.Options{MaxConns: 8, Name: "dbtest", OnUnnamed: func(sql string) {
		if !AllowUnnamed && !fromTest() {
			t.Errorf("a query without a name (db.Query/db.Exec/db.Named): %s", short(sql))
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if migrations != nil {
		if _, err := db.Migrate(ctx, pool, migrations); err != nil {
			t.Fatalf("migrate: %v", err)
		}
	}
	return pool, schemaURL
}

// AllowUnnamed turns off the check of query names, for a project not yet converted to them. Set
// it in TestMain of the packages concerned; temporary.
var AllowUnnamed bool

// fromTest: the query comes from a _test.go file — the first caller outside pgx, the db package
// and this one.
func fromTest() bool {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	for {
		f, more := frames.Next()
		switch {
		case strings.HasPrefix(f.Function, "github.com/jackc/pgx/"),
			strings.HasPrefix(f.Function, "github.com/grey0ne/go_utils/db."),
			strings.HasPrefix(f.Function, "github.com/grey0ne/go_utils/dbtest."),
			strings.HasPrefix(f.Function, "runtime."):
		default:
			return strings.HasSuffix(f.File, "_test.go")
		}
		if !more {
			return false
		}
	}
}

func short(sql string) string {
	sql = strings.Join(strings.Fields(sql), " ")
	if len(sql) > 200 {
		sql = sql[:200] + "…"
	}
	return sql
}
