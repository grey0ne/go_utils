package db

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/grey0ne/go_utils/env"
	"github.com/grey0ne/go_utils/metricsx"
)

// Service is the database of a service, the same way in every project: the connection from
// the environment (DATABASE_URL or DATABASE_HOST/…, see env.DatabaseURL), a small pool named
// after PROJECT_NAME, its metrics, and the migrations applied by the `migrate` command only
// (deploy runs it before the stack update; `serve` refuses an outdated schema).
//
//	var database = db.Service{Migrations: store.Migrations()}
//	app.Main(map[string]app.Command{"serve": serve, "migrate": database.MigrateCommand()})
//	// in serve: pool, err := database.Connect(ctx, log)
type Service struct {
	// Migrations: the directory of the *.sql files (fs.Sub of an embed.FS), see Migrate.
	Migrations fs.FS
	// Name: application_name of the connections and the pool's metrics label; default
	// PROJECT_NAME. The migrate command's connection is "<name>-migrate".
	Name string
	// MaxConns: the pool size when DATABASE_MAX_CONNS is not set (default 3: the production
	// cluster is shared by every project).
	MaxConns int32
	// Schema: see Options.Schema.
	Schema string
}

// MigrateOnStartEnv: when true, Connect applies the migrations itself instead of refusing an
// outdated schema. Deploy's dev compose sets it (dev has no migrate step); production never.
const MigrateOnStartEnv = "DATABASE_MIGRATE_ON_START"

// ErrNotMigrated: the database lacks migrations of this binary (run the migrate command).
var ErrNotMigrated = errors.New("the database is not migrated")

func (s Service) name() string {
	return cmp.Or(s.Name, env.String("PROJECT_NAME", ""), "app")
}

func (s Service) open(ctx context.Context, name string, maxConns int32) (*pgxpool.Pool, error) {
	url, err := env.DatabaseURL()
	if err != nil {
		return nil, err
	}
	return Open(ctx, url, Options{MaxConns: maxConns, Name: name, Schema: s.Schema})
}

// Connect opens the pool of the serving process (DATABASE_MAX_CONNS, else MaxConns), registers
// its metrics and checks that every migration is applied: ErrNotMigrated otherwise, unless
// DATABASE_MIGRATE_ON_START is true (dev), then it applies them.
func (s Service) Connect(ctx context.Context, log *slog.Logger) (*pgxpool.Pool, error) {
	conns, err := env.Int("DATABASE_MAX_CONNS", int(cmp.Or(s.MaxConns, 3)), 1, 100)
	if err != nil {
		return nil, err
	}
	migrateOnStart, err := env.Bool(MigrateOnStartEnv, false)
	if err != nil {
		return nil, err
	}
	pool, err := s.openChecked(ctx, log, s.name(), int32(conns), migrateOnStart)
	if err != nil {
		return nil, err
	}
	metricsx.Pool(s.name(), pool)
	return pool, nil
}

// OpenCommand opens the pool of a one-off command (admin, fixtures, an import): conns
// connections (default 1) named "<name>-<purpose>", the schema checked like Connect's (applied
// in dev). No metrics: the command is not the serving process.
func (s Service) OpenCommand(ctx context.Context, log *slog.Logger, purpose string, conns int32) (*pgxpool.Pool, error) {
	migrateOnStart, err := env.Bool(MigrateOnStartEnv, false)
	if err != nil {
		return nil, err
	}
	return s.openChecked(ctx, log, s.name()+"-"+purpose, cmp.Or(conns, 1), migrateOnStart)
}

func (s Service) openChecked(ctx context.Context, log *slog.Logger, name string, conns int32, migrate bool) (*pgxpool.Pool, error) {
	pool, err := s.open(ctx, name, conns)
	if err != nil {
		return nil, err
	}
	if s.Migrations != nil {
		if migrate {
			err = logMigrate(ctx, pool, s.Migrations, log)
		} else {
			err = CheckMigrated(ctx, pool, s.Migrations)
		}
		if err != nil {
			pool.Close()
			return nil, err
		}
	}
	return pool, nil
}

// MigrateCommand is the `migrate` command of app.Main: one connection named "<name>-migrate"
// applies the pending migrations and logs them.
func (s Service) MigrateCommand() func(ctx context.Context, log *slog.Logger) error {
	return func(ctx context.Context, log *slog.Logger) error {
		if s.Migrations == nil {
			return errors.New("db.Service: no Migrations")
		}
		pool, err := s.open(ctx, s.name()+"-migrate", 1)
		if err != nil {
			return err
		}
		defer pool.Close()
		return logMigrate(ctx, pool, s.Migrations, log)
	}
}

func logMigrate(ctx context.Context, pool *pgxpool.Pool, migrations fs.FS, log *slog.Logger) error {
	applied, err := Migrate(ctx, pool, migrations)
	if len(applied) > 0 {
		log.Info("migrations applied", "names", applied)
	} else if err == nil {
		log.Info("no new migrations")
	}
	return err
}

// Pending: the migrations of the directory that the database has not applied (nil without a
// schema_migrations table: all of them).
func Pending(ctx context.Context, pool *pgxpool.Pool, migrations fs.FS) ([]string, error) {
	names, err := fs.Glob(migrations, "*.sql")
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	var exists bool
	if err := QueryRow(ctx, pool, "db.migrations_exist", `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		return nil, err
	}
	var done []string
	if exists {
		rows, err := Query(ctx, pool, "db.migrations_applied", `SELECT version::text FROM schema_migrations`)
		if err != nil {
			return nil, err
		}
		if done, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return nil, err
		}
	}
	var pending []string
	for _, name := range names {
		if version := strings.TrimSuffix(name, ".sql"); !slices.Contains(done, version) {
			pending = append(pending, version)
		}
	}
	return pending, nil
}

// CheckMigrated: ErrNotMigrated naming the pending migrations, nil when every one is applied.
func CheckMigrated(ctx context.Context, pool *pgxpool.Pool, migrations fs.FS) error {
	pending, err := Pending(ctx, pool, migrations)
	if err != nil {
		return fmt.Errorf("check migrations: %w", err)
	}
	if len(pending) > 0 {
		return fmt.Errorf("%w: %s pending (run the migrate command: pc migrate in dev, deployprod runs it)",
			ErrNotMigrated, strings.Join(pending, ", "))
	}
	return nil
}

// ErrNotFound: no row. Stores return it (or wrap it) instead of pgx.ErrNoRows, so handlers
// never import pgx.
var ErrNotFound = errors.New("not found")

// NotFound maps pgx.ErrNoRows to ErrNotFound and returns any other error unchanged.
func NotFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// IsForeignKeyViolation: a reference refused — a missing referenced row, or a row still referred
// to (NO ACTION 23503, RESTRICT 23001).
func IsForeignKeyViolation(err error) bool {
	c := Code(err)
	return c == ForeignKeyViolation || c == RestrictViolation
}
func IsCheckViolation(err error) bool { return Code(err) == CheckViolation }
func IsInvalidText(err error) bool    { return Code(err) == InvalidText }

// IsDataError: the database refused the data itself (SQLSTATE class 22: invalid text, a value
// out of range), so storing it again fails the same way.
func IsDataError(err error) bool { return strings.HasPrefix(Code(err), "22") }
