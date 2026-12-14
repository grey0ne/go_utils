package db

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/grey0ne/go_utils/metricsx"
)

// Every query has a name: a fixed identifier of its class written next to its SQL
// ("accounts.list", "transactions.insert"), the label of its metrics (metricsx.Query:
// db_query_duration_seconds{query}, db_query_rows_total, db_query_errors_total) and a comment at
// the start of the SQL ("/* accounts.list */ SELECT …"), so pg_stat_activity, pg_stat_statements
// and the slow query log of Postgres show it too.
//
//	rows, err := db.Query(ctx, s.pool, "accounts.list", `SELECT …`, owner)
//	err := db.QueryRow(ctx, tx, "accounts.get", `SELECT …`, id).Scan(&a.Name)
//
// The tracer Open installs measures every query of the pool, transactions and batches included,
// and reads the name from that comment; the statements of pgx itself are named by their SQL
// (tx.begin, tx.commit, tx.rollback, tx.savepoint), CopyFrom by its table (copy.<table>), anything
// else is "unnamed" (an invalid name "invalid"), and dbtest fails a test on such a query.

// Querier: what runs a query — *pgxpool.Pool, pgx.Tx, *pgx.Conn, *pgxpool.Conn.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Exec runs a statement named name (see Named).
func Exec(ctx context.Context, q Querier, name, sql string, args ...any) (pgconn.CommandTag, error) {
	return q.Exec(ctx, Named(name, sql), args...)
}

// Query runs a query named name (see Named).
func Query(ctx context.Context, q Querier, name, sql string, args ...any) (pgx.Rows, error) {
	return q.Query(ctx, Named(name, sql), args...)
}

// QueryRow runs a query of one row named name (see Named).
func QueryRow(ctx context.Context, q Querier, name, sql string, args ...any) pgx.Row {
	return q.QueryRow(ctx, Named(name, sql), args...)
}

// Queue adds a query named name to a batch (see Named).
func Queue(b *pgx.Batch, name, sql string, args ...any) *pgx.QueuedQuery {
	return b.Queue(Named(name, sql), args...)
}

// Named returns sql with its name as the leading comment, for the places the functions above do
// not fit. A name is lowercase letters, digits, "_" and "." starting with a letter (at most 100
// bytes): an invalid one becomes "invalid", never part of the SQL.
func Named(name, sql string) string {
	if !ValidName(name) {
		name = "invalid"
	}
	return "/* " + name + " */ " + sql
}

// ValidName reports whether name can be a query's name.
func ValidName(name string) bool {
	if name == "" || len(name) > 100 || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

// Name of a query by its SQL; ok is false for "unnamed" and "invalid".
func queryName(sql string) (name string, ok bool) {
	if rest, found := strings.CutPrefix(sql, "/* "); found {
		if n, _, found := strings.Cut(rest, " */"); found {
			if ValidName(n) {
				return n, true
			}
			return "invalid", false
		}
	}
	// pgx's own statements of transactions (lowercase, see pgx tx.go).
	switch {
	case strings.HasPrefix(sql, "begin"):
		return "tx.begin", true
	case sql == "commit":
		return "tx.commit", true
	case strings.HasPrefix(sql, "rollback"):
		return "tx.rollback", true
	case strings.HasPrefix(sql, "savepoint "), strings.HasPrefix(sql, "release savepoint "):
		return "tx.savepoint", true
	}
	return "unnamed", false
}

// errorCode: the label of a failed query — its SQLSTATE, "canceled", "timeout" or "other".
func errorCode(err error) string {
	if err == nil {
		return ""
	}
	if c := Code(err); c != "" {
		return c
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err):
		return "timeout"
	}
	return "other"
}

// tracer measures the queries of a pool (pgx's QueryTracer, BatchTracer, CopyFromTracer).
type tracer struct {
	// onUnnamed: Options.OnUnnamed.
	onUnnamed func(sql string)
}

type traceKey struct{}

// trace: the state of one query, batch or copy between its start and its end.
type trace struct {
	name  string
	start time.Time
}

func (t *tracer) begin(ctx context.Context, sql string) context.Context {
	name, ok := queryName(sql)
	if !ok && t.onUnnamed != nil {
		t.onUnnamed(sql)
	}
	return context.WithValue(ctx, traceKey{}, &trace{name: name, start: time.Now()})
}

func (t *tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return t.begin(ctx, data.SQL)
}

// TraceQueryEnd: for Query when its rows are closed, so the time includes reading them.
func (t *tracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if tr, ok := ctx.Value(traceKey{}).(*trace); ok {
		metricsx.Query(tr.name, time.Since(tr.start), data.CommandTag.RowsAffected(), errorCode(data.Err))
	}
}

func (t *tracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return context.WithValue(ctx, traceKey{}, &trace{start: time.Now()})
}

// TraceBatchQuery: the results of a batch are read in order, so a query's time is the time since
// the previous one's result (the first: since the batch was sent).
func (t *tracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	name, ok := queryName(data.SQL)
	if !ok && t.onUnnamed != nil {
		t.onUnnamed(data.SQL)
	}
	now := time.Now()
	var d time.Duration
	if tr, ok := ctx.Value(traceKey{}).(*trace); ok {
		d = now.Sub(tr.start)
		tr.start = now
	}
	metricsx.Query(name, d, data.CommandTag.RowsAffected(), errorCode(data.Err))
}

func (t *tracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (t *tracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	name := "copy." + strings.Join(data.TableName, ".")
	if !ValidName(name) {
		name = "copy"
	}
	return context.WithValue(ctx, traceKey{}, &trace{name: name, start: time.Now()})
}

func (t *tracer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromEndData) {
	if tr, ok := ctx.Value(traceKey{}).(*trace); ok {
		metricsx.Query(tr.name, time.Since(tr.start), data.CommandTag.RowsAffected(), errorCode(data.Err))
	}
}
