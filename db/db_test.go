package db_test

import (
	"context"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/grey0ne/go_utils/db"
	"github.com/grey0ne/go_utils/dbtest"
)

func TestMigrate(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Pool(t, nil)
	migrations := fstest.MapFS{
		"0001_init.sql": {Data: []byte(`CREATE TABLE items (id int PRIMARY KEY, name text UNIQUE)`)},
		"0002_more.sql": {Data: []byte(`ALTER TABLE items ADD COLUMN note text`)},
		"README.md":     {Data: []byte(`not a migration`)},
	}
	applied, err := db.Migrate(ctx, pool, migrations)
	if err != nil || !slices.Equal(applied, []string{"0001_init", "0002_more"}) {
		t.Fatalf("first run: %v %v", applied, err)
	}
	if applied, err := db.Migrate(ctx, pool, migrations); err != nil || len(applied) != 0 {
		t.Fatalf("second run: %v %v", applied, err)
	}
	migrations["0003_bad.sql"] = &fstest.MapFile{Data: []byte(`ALTER TABLE nope ADD COLUMN x int`)}
	if _, err := db.Migrate(ctx, pool, migrations); err == nil {
		t.Fatal("failing migration: no error")
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("failed migration recorded: %d %v", n, err)
	}

	_, err = pool.Exec(ctx, `INSERT INTO items (id, name) VALUES (1, 'a'), (2, 'a')`)
	if !db.IsUniqueViolation(err) {
		t.Fatalf("unique violation: %v", err)
	}
}

// The layout greymail used: version integer, name with the file name.
func TestMigrateLegacyTable(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Pool(t, nil)
	if _, err := pool.Exec(ctx, `
		CREATE TABLE schema_migrations (version integer PRIMARY KEY, name text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now());
		CREATE TABLE items (id int);
		INSERT INTO schema_migrations (version, name) VALUES (1, '001_init.sql')`); err != nil {
		t.Fatal(err)
	}
	migrations := fstest.MapFS{
		"001_init.sql": {Data: []byte(`CREATE TABLE items (id int)`)},
		"002_more.sql": {Data: []byte(`ALTER TABLE items ADD COLUMN note text`)},
	}
	applied, err := db.Migrate(ctx, pool, migrations)
	if err != nil || !slices.Equal(applied, []string{"002_more"}) {
		t.Fatalf("legacy: %v %v", applied, err)
	}
}
