// Package fixtures loads dev data from backend-independent JSON files into Postgres: the same
// format and the same SQL as django_utils' `load_fixtures`, run by the deploy module's
// `pc load_fixtures` (fixtures/*.json at the top of the project).
//
// A file lists tables in the order their rows go in (referenced tables first):
//
//	{"tables": [
//	  {"table": "banks", "rows": [{"id": "6f1c…", "name": "Kaspi"}]},
//	  {"table": "public.accounts", "rows": [{"id": "…", "bank_id": "6f1c…", "opening_balance": 0}]}
//	]}
//
// Every row is upserted by the table's primary key, which it must contain: loading the files again
// updates the rows instead of adding them. Only the columns a row names are written (the others
// keep their defaults or values); values are JSON as Postgres reads it into the column's type
// (json_populate_recordset: strings for dates, uuids and decimals; objects and arrays for json).
// Unknown tables and columns are errors. All files load in one transaction, in name order; then
// the sequences of the tables' serial/identity columns move past their largest value.
package fixtures

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/grey0ne/go_utils/app"
	"github.com/grey0ne/go_utils/db"
)

// EnvAllow must be "1" for Command to write: fixtures are for dev databases (`pc load_fixtures`
// sets it), never production.
const EnvAllow = "FIXTURES_DEV"

// DefaultDir: where `pc load_fixtures` mounts the project's fixtures/ directory.
const DefaultDir = "/fixtures"

// File is one fixture file.
type File struct {
	Tables []Table `json:"tables"`
}

// Table: rows of one table (optionally schema-qualified), each a column → JSON value map.
type Table struct {
	Table string                       `json:"table"`
	Rows  []map[string]json.RawMessage `json:"rows"`
}

// Paths resolves the arguments to fixture files: a directory gives its *.json in name order, a
// file itself; no arguments mean dir.
func Paths(args []string, dir string) ([]string, error) {
	if len(args) == 0 {
		args = []string{dir}
	}
	var out []string
	for _, a := range args {
		st, err := os.Stat(a)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			out = append(out, a)
			continue
		}
		files, err := filepath.Glob(filepath.Join(a, "*.json"))
		if err != nil {
			return nil, err
		}
		slices.Sort(files)
		out = append(out, files...)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no fixture files (*.json) in %s", strings.Join(args, ", "))
	}
	return out, nil
}

// Read parses a fixture file.
func Read(path string) (File, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return File{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var f File
	if err := dec.Decode(&f); err != nil {
		return File{}, fmt.Errorf("%s: %w", path, err)
	}
	for i, t := range f.Tables {
		if t.Table == "" {
			return File{}, fmt.Errorf("%s: tables[%d]: no table name", path, i)
		}
	}
	return f, nil
}

// Count: rows written per table, in the order first met.
type Count struct {
	Table string
	Rows  int
}

// Load upserts the files' rows in one transaction and moves the sequences of the touched tables.
func Load(ctx context.Context, pool *pgxpool.Pool, paths []string) ([]Count, error) {
	files := make([]File, len(paths))
	for i, p := range paths {
		f, err := Read(p)
		if err != nil {
			return nil, err
		}
		files[i] = f
	}
	var counts []Count
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		index := map[string]int{}
		for i, f := range files {
			for _, t := range f.Tables {
				name, err := loadTable(ctx, tx, t)
				if err != nil {
					return fmt.Errorf("%s: %s: %w", paths[i], t.Table, err)
				}
				if _, ok := index[name]; !ok {
					index[name] = len(counts)
					counts = append(counts, Count{Table: name})
				}
				counts[index[name]].Rows += len(t.Rows)
			}
		}
		for _, c := range counts {
			if err := moveSequences(ctx, tx, c.Table); err != nil {
				return fmt.Errorf("%s: sequences: %w", c.Table, err)
			}
		}
		return nil
	})
	return counts, err
}

// loadTable upserts the rows, in runs of consecutive rows naming the same columns; returns the
// table's name as Postgres prints it.
func loadTable(ctx context.Context, tx pgx.Tx, t Table) (string, error) {
	var name *string
	if err := db.QueryRow(ctx, tx, "fixtures.table", `SELECT to_regclass($1)::text`, t.Table).Scan(&name); err != nil {
		return "", err
	}
	if name == nil {
		return "", errors.New("no such table")
	}
	columns, key, err := tableColumns(ctx, tx, *name)
	if err != nil {
		return "", err
	}
	if len(key) == 0 {
		return "", errors.New("the table has no primary key")
	}
	for start := 0; start < len(t.Rows); {
		cols := rowColumns(t.Rows[start])
		end := start + 1
		for end < len(t.Rows) && slices.Equal(rowColumns(t.Rows[end]), cols) {
			end++
		}
		for _, c := range cols {
			if !slices.Contains(columns, c) {
				return "", fmt.Errorf("row %d: no column %q", start+1, c)
			}
		}
		for _, k := range key {
			if !slices.Contains(cols, k) {
				return "", fmt.Errorf("row %d: the primary key column %q is missing", start+1, k)
			}
		}
		rows, err := json.Marshal(t.Rows[start:end])
		if err != nil {
			return "", err
		}
		if _, err := db.Exec(ctx, tx, "fixtures.upsert", UpsertSQL(*name, cols, key), string(rows)); err != nil {
			return "", fmt.Errorf("rows %d–%d: %w", start+1, end, err)
		}
		start = end
	}
	return *name, nil
}

// rowColumns: the row's column names, sorted.
func rowColumns(row map[string]json.RawMessage) []string {
	cols := make([]string, 0, len(row))
	for c := range row {
		cols = append(cols, c)
	}
	slices.Sort(cols)
	return cols
}

// tableColumns: the table's columns and its primary key columns (in key order).
func tableColumns(ctx context.Context, tx pgx.Tx, table string) ([]string, []string, error) {
	var columns, key []string
	err := db.QueryRow(ctx, tx, "fixtures.columns", `
		SELECT ARRAY(SELECT attname::text FROM pg_attribute WHERE attrelid = $1::regclass AND attnum > 0 AND NOT attisdropped ORDER BY attnum),
		       ARRAY(SELECT a.attname::text FROM pg_index i
		             JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
		             WHERE i.indrelid = $1::regclass AND i.indisprimary
		             ORDER BY array_position(i.indkey::int2[], a.attnum))`, table).Scan(&columns, &key)
	return columns, key, err
}

// Quote quotes an SQL identifier.
func Quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// UpsertSQL: the statement writing the rows of $1 (a JSON array) into table (as Postgres prints its
// name: quoted where needed), by its primary key. django_utils builds the same statement.
func UpsertSQL(table string, cols, key []string) string {
	quoted := make([]string, len(cols))
	var set []string
	for i, c := range cols {
		quoted[i] = Quote(c)
		if !slices.Contains(key, c) {
			set = append(set, quoted[i]+" = EXCLUDED."+quoted[i])
		}
	}
	keys := make([]string, len(key))
	for i, k := range key {
		keys[i] = Quote(k)
	}
	list := strings.Join(quoted, ", ")
	conflict := "DO NOTHING"
	if len(set) > 0 {
		conflict = "DO UPDATE SET " + strings.Join(set, ", ")
	}
	return "INSERT INTO " + table + " (" + list + ") SELECT " + list +
		" FROM json_populate_recordset(NULL::" + table + ", $1::json)" +
		" ON CONFLICT (" + strings.Join(keys, ", ") + ") " + conflict
}

// moveSequences sets each serial/identity sequence of the table to the column's largest value,
// so rows inserted later with generated ids do not collide with the fixtures' explicit ones.
func moveSequences(ctx context.Context, tx pgx.Tx, table string) error {
	rows, err := db.Query(ctx, tx, "fixtures.sequences", `
		SELECT attname::text, pg_get_serial_sequence($1, attname::text)
		FROM pg_attribute WHERE attrelid = $1::regclass AND attnum > 0 AND NOT attisdropped`, table)
	if err != nil {
		return err
	}
	type seq struct{ col, seq string }
	var seqs []seq
	for rows.Next() {
		var col string
		var s *string
		if err := rows.Scan(&col, &s); err != nil {
			return err
		}
		if s != nil {
			seqs = append(seqs, seq{col, *s})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, s := range seqs {
		if _, err := db.Exec(ctx, tx, "fixtures.setval", `SELECT setval($1, m) FROM (SELECT max(`+Quote(s.col)+`) AS m FROM `+table+`) x WHERE m IS NOT NULL`, s.seq); err != nil {
			return err
		}
	}
	return nil
}

// Command is `app load_fixtures [dir|file.json ...]` (default DefaultDir) over the pool open
// returns; it refuses to run unless EnvAllow is "1".
func Command(open func(ctx context.Context) (*pgxpool.Pool, error)) app.Command {
	return func(ctx context.Context, log *slog.Logger) error {
		if os.Getenv(EnvAllow) != "1" {
			return fmt.Errorf("load_fixtures writes into the database: dev only (%s=1, set by `pc load_fixtures`)", EnvAllow)
		}
		paths, err := Paths(os.Args[2:], DefaultDir)
		if err != nil {
			return err
		}
		pool, err := open(ctx)
		if err != nil {
			return err
		}
		defer pool.Close()
		counts, err := Load(ctx, pool, paths)
		if err != nil {
			return err
		}
		for _, c := range counts {
			log.Info("fixtures loaded", "table", c.Table, "rows", c.Rows)
		}
		return nil
	}
}
