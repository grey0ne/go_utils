package fixtures

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/grey0ne/go_utils/dbtest"
)

var schema = fstest.MapFS{"0001_init.sql": {Data: []byte(`
CREATE TABLE banks (id uuid PRIMARY KEY, name text NOT NULL, note text NOT NULL DEFAULT 'none');
CREATE TABLE items (id serial PRIMARY KEY, bank_id uuid NOT NULL REFERENCES banks (id), price numeric(10, 2),
                    day date, tags jsonb, active boolean NOT NULL DEFAULT true);
CREATE TABLE pairs (a int, b int, label text, PRIMARY KEY (a, b));
`)}}

func write(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoad(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Pool(t, schema)
	dir := t.TempDir()
	write(t, dir, "01_banks.json", `{"tables": [
		{"table": "banks", "rows": [
			{"id": "11111111-1111-1111-1111-111111111111", "name": "Kaspi"},
			{"id": "22222222-2222-2222-2222-222222222222", "name": "BCC", "note": "dev"}]}]}`)
	write(t, dir, "02_items.json", `{"tables": [
		{"table": "items", "rows": [
			{"id": 7, "bank_id": "11111111-1111-1111-1111-111111111111", "price": "12.50", "day": "2026-12-01", "tags": {"a": [1, 2]}}]},
		{"table": "pairs", "rows": [{"a": 1, "b": 2, "label": "x"}]}]}`)
	write(t, dir, "notes.txt", "ignored")

	paths, err := Paths(nil, dir)
	if err != nil || len(paths) != 2 || !strings.HasSuffix(paths[0], "01_banks.json") {
		t.Fatalf("paths: %v %v", paths, err)
	}
	counts, err := Load(ctx, pool, paths)
	if err != nil || len(counts) != 3 || counts[0] != (Count{"banks", 2}) {
		t.Fatalf("load: %v %v", counts, err)
	}
	var note, price, day, tags string
	var active bool
	if err := pool.QueryRow(ctx, `SELECT b.note, i.price::text, i.day::text, i.tags::text, i.active FROM items i JOIN banks b ON b.id = i.bank_id`).
		Scan(&note, &price, &day, &tags, &active); err != nil || note != "none" || price != "12.50" || day != "2026-12-01" || tags != `{"a": [1, 2]}` || !active {
		t.Fatalf("row: %s %s %s %s %v %v", note, price, day, tags, active, err)
	}
	// The serial sequence moved past the explicit id.
	var next int
	if err := pool.QueryRow(ctx, `INSERT INTO items (bank_id) VALUES ('11111111-1111-1111-1111-111111111111') RETURNING id`).Scan(&next); err != nil || next != 8 {
		t.Fatalf("next id: %d %v", next, err)
	}

	// Loading again updates by the primary key; columns a row leaves out keep their values.
	write(t, dir, "01_banks.json", `{"tables": [{"table": "banks", "rows": [{"id": "22222222-2222-2222-2222-222222222222", "name": "Center Credit"}]}]}`)
	if _, err := Load(ctx, pool, paths); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM banks`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("banks: %d %v", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT name || '/' || note FROM banks WHERE id = '22222222-2222-2222-2222-222222222222'`).Scan(&note); err != nil || note != "Center Credit/dev" {
		t.Fatalf("updated: %s %v", note, err)
	}
}

func TestLoadErrorsRollBack(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Pool(t, schema)
	dir := t.TempDir()
	ok := write(t, dir, "a.json", `{"tables": [{"table": "banks", "rows": [{"id": "11111111-1111-1111-1111-111111111111", "name": "Kaspi"}]}]}`)
	for body, want := range map[string]string{
		`{"tables": [{"table": "nope", "rows": []}]}`:                                                              "no such table",
		`{"tables": [{"table": "banks", "rows": [{"id": "33333333-3333-3333-3333-333333333333", "nmae": "x"}]}]}`:  `no column "nmae"`,
		`{"tables": [{"table": "banks", "rows": [{"name": "x"}]}]}`:                                                `primary key column "id" is missing`,
		`{"tables": [{"table": "items", "rows": [{"id": 1, "bank_id": "44444444-4444-4444-4444-444444444444"}]}]}`: "foreign key",
		`{"table": "banks"}`: "unknown field",
	} {
		bad := write(t, dir, "b.json", body)
		if _, err := Load(ctx, pool, []string{ok, bad}); err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "b.json") {
			t.Errorf("%s: %v, want %q", body, err, want)
		}
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM banks`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rolled back: %d %v", n, err)
	}
}

func TestUpsertSQL(t *testing.T) {
	got := UpsertSQL(`"My Table"`, []string{"id", "na\"me"}, []string{"id"})
	want := `INSERT INTO "My Table" ("id", "na""me") SELECT "id", "na""me" FROM json_populate_recordset(NULL::"My Table", $1::json) ON CONFLICT ("id") DO UPDATE SET "na""me" = EXCLUDED."na""me"`
	if got != want {
		t.Fatalf("\n%s\n%s", got, want)
	}
	if got := UpsertSQL("pairs", []string{"a", "b"}, []string{"a", "b"}); !strings.HasSuffix(got, `ON CONFLICT ("a", "b") DO NOTHING`) {
		t.Fatal(got)
	}
}

func TestCommandNeedsDev(t *testing.T) {
	t.Setenv(EnvAllow, "")
	err := Command(nil)(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), EnvAllow) {
		t.Fatalf("%v", err)
	}
}
