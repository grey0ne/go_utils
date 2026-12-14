package db_test

import (
	"context"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/grey0ne/go_utils/db"
	"github.com/grey0ne/go_utils/dbtest"
	"github.com/grey0ne/go_utils/metricsx"
)

func scrape(t *testing.T) string {
	t.Helper()
	rec := httptest.NewRecorder()
	metricsx.Handler.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	return rec.Body.String()
}

// value of a series in the scrape ("" when it is missing).
func value(out, series string) string {
	m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(series) + ` (\S+)$`).FindStringSubmatch(out)
	if m == nil {
		return ""
	}
	return m[1]
}

func TestNamed(t *testing.T) {
	for name, want := range map[string]string{
		"accounts.list":   "/* accounts.list */ SELECT 1",
		"a_1.b2":          "/* a_1.b2 */ SELECT 1",
		"":                "/* invalid */ SELECT 1",
		"Accounts":        "/* invalid */ SELECT 1",
		"x */ DROP TABLE": "/* invalid */ SELECT 1",
		"1st":             "/* invalid */ SELECT 1",
	} {
		if got := db.Named(name, "SELECT 1"); got != want {
			t.Errorf("Named(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestQueryMetrics(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Pool(t, nil)
	if _, err := db.Exec(ctx, pool, "qtest.create", `CREATE TABLE qtest_items (id int PRIMARY KEY, name text)`); err != nil {
		t.Fatal(err)
	}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := db.Exec(ctx, tx, "qtest.insert", `INSERT INTO qtest_items VALUES (1, 'a'), (2, 'b'), (3, 'c')`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(ctx, pool, "qtest.list", `SELECT name FROM qtest_items ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || strings.Join(names, ",") != "a,b,c" {
		t.Fatalf("list: %v %v", names, err)
	}
	var n int
	if err := db.QueryRow(ctx, pool, "qtest.count", `SELECT count(*) FROM qtest_items`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("count: %d %v", n, err)
	}
	if _, err := db.Exec(ctx, pool, "qtest.dup", `INSERT INTO qtest_items VALUES (1, 'x')`); !db.IsUniqueViolation(err) {
		t.Fatalf("duplicate: %v", err)
	}
	b := &pgx.Batch{}
	db.Queue(b, "qtest.batch_one", `SELECT 1`)
	db.Queue(b, "qtest.batch_two", `UPDATE qtest_items SET name = name`)
	if err := pool.SendBatch(ctx, b).Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.CopyFrom(ctx, pgx.Identifier{"qtest_items"}, []string{"id", "name"},
		pgx.CopyFromRows([][]any{{4, "d"}, {5, "e"}})); err != nil {
		t.Fatal(err)
	}

	out := scrape(t)
	for series, want := range map[string]string{
		`db_query_duration_seconds_count{query="qtest.list"}`:       "1",
		`db_query_rows_total{query="qtest.list"}`:                   "3",
		`db_query_rows_total{query="qtest.insert"}`:                 "3",
		`db_query_rows_total{query="qtest.count"}`:                  "1",
		`db_query_errors_total{query="qtest.dup",code="23505"}`:     "1",
		`db_query_duration_seconds_count{query="qtest.batch_one"}`:  "1",
		`db_query_rows_total{query="qtest.batch_two"}`:              "3",
		`db_query_rows_total{query="copy.qtest_items"}`:             "2",
		`db_query_duration_seconds_count{query="copy.qtest_items"}`: "1",
		`db_query_duration_seconds_count{query="qtest.create"}`:     "1",
		`db_query_duration_seconds_count{query="qtest.batch_two"}`:  "1",
		`db_query_duration_seconds_count{query="qtest.dup"}`:        "1",
		`db_query_rows_total{query="qtest.batch_one"}`:              "1",
		`db_query_duration_seconds_count{query="qtest.count"}`:      "1",
		`db_query_duration_seconds_count{query="qtest.insert"}`:     "1",
	} {
		if got := value(out, series); got != want {
			t.Errorf("%s = %q, want %q", series, got, want)
		}
	}
	// the transaction's own statements are named by pgx's SQL
	for _, name := range []string{"tx.begin", "tx.commit"} {
		if value(out, `db_query_duration_seconds_count{query="`+name+`"}`) == "" {
			t.Errorf("no %s", name)
		}
	}
}

// A query without a name reaches Options.OnUnnamed and is counted as "unnamed".
func TestUnnamed(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var got []string
	pool, err := db.Open(ctx, dbtest.URL(t), db.Options{OnUnnamed: func(sql string) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, sql)
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `SELECT 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `/* Bad-Name */ SELECT 2`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, pool, "qtest.named", `SELECT 3`); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0] != "SELECT 1" || got[1] != "/* Bad-Name */ SELECT 2" {
		t.Fatalf("unnamed: %q", got)
	}
	out := scrape(t)
	if value(out, `db_query_duration_seconds_count{query="unnamed"}`) == "" || value(out, `db_query_duration_seconds_count{query="invalid"}`) == "" {
		t.Errorf("unnamed or invalid not counted")
	}
}
