package db_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/grey0ne/go_utils/db"
	"github.com/grey0ne/go_utils/dbtest"
)

func TestServiceMigrationsOnlyByTheCommand(t *testing.T) {
	ctx := context.Background()
	_, url := dbtest.PoolURL(t, nil)
	t.Setenv("DATABASE_URL", url)
	t.Setenv("PROJECT_NAME", "demo")
	t.Setenv(db.MigrateOnStartEnv, "")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	migrations := fstest.MapFS{"0001_init.sql": {Data: []byte(`CREATE TABLE items (id int)`)}}
	service := db.Service{Migrations: migrations}

	// serve refuses a database without the migrations of the binary
	if _, err := service.Connect(ctx, log); !errors.Is(err, db.ErrNotMigrated) || !strings.Contains(err.Error(), "0001_init") {
		t.Fatalf("not migrated: %v", err)
	}
	if err := service.MigrateCommand()(ctx, log); err != nil {
		t.Fatal(err)
	}
	pool, err := service.Connect(ctx, log)
	if err != nil {
		t.Fatal(err)
	}
	var name string
	if err := pool.QueryRow(ctx, `SELECT current_setting('application_name')`).Scan(&name); err != nil || name != "demo" {
		t.Fatalf("application_name %q %v", name, err)
	}
	if got := pool.Config().MaxConns; got != 3 {
		t.Fatalf("default pool size %d", got)
	}
	pool.Close()
	cmd, err := service.OpenCommand(ctx, log, "admin", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.QueryRow(ctx, `SELECT current_setting('application_name')`).Scan(&name); err != nil || name != "demo-admin" || cmd.Config().MaxConns != 1 {
		t.Fatalf("command pool %q %d %v", name, cmd.Config().MaxConns, err)
	}
	cmd.Close()

	// A new migration: refused again, applied on start in dev.
	migrations["0002_more.sql"] = &fstest.MapFile{Data: []byte(`ALTER TABLE items ADD COLUMN note text`)}
	if _, err := service.Connect(ctx, log); !errors.Is(err, db.ErrNotMigrated) {
		t.Fatalf("pending 0002: %v", err)
	}
	t.Setenv(db.MigrateOnStartEnv, "true")
	t.Setenv("DATABASE_MAX_CONNS", "2")
	pool, err = service.Connect(ctx, log)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if pending, err := db.Pending(ctx, pool, migrations); err != nil || len(pending) != 0 {
		t.Fatalf("after migrate on start: %v %v", pending, err)
	}
	if got := pool.Config().MaxConns; got != 2 {
		t.Fatalf("DATABASE_MAX_CONNS: %d", got)
	}
}

func TestErrors(t *testing.T) {
	if !errors.Is(db.NotFound(fmt.Errorf("x: %w", pgx.ErrNoRows)), db.ErrNotFound) {
		t.Fatal("ErrNoRows")
	}
	other := errors.New("other")
	if db.NotFound(other) != other || db.NotFound(nil) != nil {
		t.Fatal("other errors pass")
	}
	ctx := context.Background()
	pool := dbtest.Pool(t, fstest.MapFS{"0001.sql": {Data: []byte(`
		CREATE TABLE parents (id int PRIMARY KEY);
		CREATE TABLE children (id int PRIMARY KEY, parent int REFERENCES parents, n int CHECK (n > 0));
		CREATE TABLE pinned (parent int REFERENCES parents ON DELETE RESTRICT)`)}})
	_, err := pool.Exec(ctx, `INSERT INTO children VALUES (1, 42, 1)`)
	if !db.IsForeignKeyViolation(err) {
		t.Fatalf("foreign key: %v", err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO parents VALUES (1); INSERT INTO children VALUES (1, 1, 0)`)
	if !db.IsCheckViolation(err) {
		t.Fatalf("check: %v", err)
	}
	// A delete refused by RESTRICT (23001 since PostgreSQL 18) is a foreign key violation too.
	_, err = pool.Exec(ctx, `INSERT INTO parents VALUES (2); INSERT INTO pinned VALUES (2); DELETE FROM parents WHERE id = 2`)
	if !db.IsForeignKeyViolation(err) {
		t.Fatalf("restrict: %v", err)
	}
	_, err = pool.Exec(ctx, `SELECT 'x'::uuid`)
	if !db.IsInvalidText(err) || !db.IsDataError(err) {
		t.Fatalf("invalid text: %v", err)
	}
}
