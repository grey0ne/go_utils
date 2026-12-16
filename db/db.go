// Package db opens the Postgres pool of a service and applies its SQL migrations.
package db

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Options of the pool. Production databases of the projects share one cluster with a small
// connection limit per project: keep pools small and let idle connections go.
type Options struct {
	// MaxConns: connections of the pool (default 3).
	MaxConns int32
	// Name: application_name, so pg_stat_activity shows whose connections these are.
	Name string
	// Wait: how long to wait for the database to accept connections (default 60s: in dev
	// compose the server may start before Postgres).
	Wait time.Duration
	// Schema: the service's tables live in this schema of the database (search_path), created
	// when missing. Two generations of a service can share a database this way (a rewrite next to
	// the old one's tables in public, which it reads as public.<table>). Empty: the URL's
	// search_path (public by default).
	Schema string
	// OnUnnamed, when set, is called with the SQL of every query without a valid name (see
	// Named); dbtest fails the test there.
	OnUnnamed func(sql string)
}

// Open creates the pool and waits until the database answers.
func Open(ctx context.Context, databaseURL string, opts Options) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("database url: %w", err)
	}
	cfg.MaxConns = cmp.Or(opts.MaxConns, 3)
	cfg.MinConns = 0
	cfg.MaxConnIdleTime = time.Minute
	cfg.ConnConfig.Tracer = &tracer{onUnnamed: opts.OnUnnamed}
	if opts.Name != "" {
		cfg.ConnConfig.RuntimeParams["application_name"] = opts.Name
	}
	if opts.Schema != "" {
		cfg.ConnConfig.RuntimeParams["search_path"] = pgx.Identifier{opts.Schema}.Sanitize()
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect to database: %w", err)
	}
	deadline := time.Now().Add(cmp.Or(opts.Wait, 60*time.Second))
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = pool.Ping(pingCtx)
		cancel()
		if err == nil && opts.Schema != "" {
			if _, err = Exec(ctx, pool, "db.create_schema", "CREATE SCHEMA IF NOT EXISTS "+pgx.Identifier{opts.Schema}.Sanitize()); err != nil {
				pool.Close()
				return nil, fmt.Errorf("create schema %s: %w", opts.Schema, err)
			}
		}
		if err == nil {
			return pool, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			pool.Close()
			return nil, fmt.Errorf("ping database: %w", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// migrationLock: any constant; advisory locks are per database, so only instances of the same
// service compete for it.
const migrationLock = 5_241_870_336

// Migrate applies the *.sql files at the root of migrations (e.g. fs.Sub of an embed.FS) that
// are not applied yet, in name order, each in its own transaction; it returns their versions
// (file names without .sql). Applied versions are recorded in schema_migrations. Name files
// NNNN_description.sql; add new files, never edit applied ones.
//
// An advisory lock keeps concurrent instances from migrating at the same time.
func Migrate(ctx context.Context, pool *pgxpool.Pool, migrations fs.FS) ([]string, error) {
	names, err := fs.Glob(migrations, "*.sql")
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, errors.New("no migrations: pass the directory of the .sql files (fs.Sub)")
	}
	slices.Sort(names)

	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	if _, err := Exec(ctx, conn, "db.migrations_lock", `SELECT pg_advisory_lock($1)`, migrationLock); err != nil {
		return nil, fmt.Errorf("lock migrations: %w", err)
	}
	defer Exec(context.WithoutCancel(ctx), conn, "db.migrations_unlock", `SELECT pg_advisory_unlock($1)`, migrationLock) //nolint:errcheck

	if err := upgradeLegacyTable(ctx, conn); err != nil {
		return nil, fmt.Errorf("upgrade schema_migrations: %w", err)
	}
	if _, err := Exec(ctx, conn, "db.migrations_table", `CREATE TABLE IF NOT EXISTS schema_migrations (
		version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return nil, fmt.Errorf("create schema_migrations: %w", err)
	}
	rows, err := Query(ctx, conn, "db.migrations_applied", `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, err
	}
	done, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}

	var applied []string
	for _, name := range names {
		version := strings.TrimSuffix(name, ".sql")
		if slices.Contains(done, version) {
			continue
		}
		sql, err := fs.ReadFile(migrations, name)
		if err != nil {
			return applied, err
		}
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := Exec(ctx, tx, "db.migration", string(sql)); err != nil {
				return err
			}
			_, err := Exec(ctx, tx, "db.migration_record", `INSERT INTO schema_migrations (version) VALUES ($1)`, version)
			return err
		})
		if err != nil {
			return applied, fmt.Errorf("migration %s: %w", version, err)
		}
		applied = append(applied, version)
	}
	return applied, nil
}

// upgradeLegacyTable converts the older layout of schema_migrations (version integer, name text
// with the file name; greymail) into this one: the version becomes the file name without .sql.
func upgradeLegacyTable(ctx context.Context, conn *pgxpool.Conn) error {
	var legacy bool
	err := QueryRow(ctx, conn, "db.migrations_legacy", `
		SELECT EXISTS (SELECT 1 FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'schema_migrations'
		  AND column_name = 'version' AND data_type = 'integer')`).Scan(&legacy)
	if err != nil || !legacy {
		return err
	}
	_, err = Exec(ctx, conn, "db.migrations_upgrade", `
		ALTER TABLE schema_migrations ALTER COLUMN version TYPE text USING regexp_replace(name, '\.sql$', '');
		ALTER TABLE schema_migrations DROP COLUMN name`)
	return err
}

// Code is the SQLSTATE of a Postgres error ("" for other errors).
func Code(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

// SQLSTATE codes the stores map to their own errors.
const (
	UniqueViolation     = "23505"
	ForeignKeyViolation = "23503"
	// RestrictViolation: a delete refused by ON DELETE RESTRICT (PostgreSQL 18 reports it with
	// its own code; NO ACTION is still 23503). IsForeignKeyViolation covers both.
	RestrictViolation = "23001"
	CheckViolation    = "23514"
	// InvalidText: e.g. a malformed uuid from a URL or a form.
	InvalidText = "22P02"
)

func IsUniqueViolation(err error) bool { return Code(err) == UniqueViolation }
