package tasks_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/grey0ne/go_utils/db"
	"github.com/grey0ne/go_utils/dbtest"
	"github.com/grey0ne/go_utils/tasks"
)

var migrations = fstest.MapFS{"0001_tasks.sql": {Data: []byte(`
	CREATE TABLE background_tasks (
	    name text PRIMARY KEY,
	    locked_by text,
	    locked_until timestamptz,
	    last_started_at timestamptz,
	    last_finished_at timestamptz,
	    last_error text,
	    run_requested_at timestamptz
	);`)}}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// scheduler: an instance that never polls (Poll an hour), so every test shows the tasks start
// when they fall due, a lease's end and RunNow wake it, not a poll.
func scheduler(q db.Querier, owner string) *tasks.Scheduler {
	s := tasks.New(q, quiet)
	s.Poll = time.Hour
	s.Lease = 300 * time.Millisecond
	s.Owner = owner
	return s
}

// counting counts the claims of a scheduler.
type counting struct {
	db.Querier
	claims atomic.Int32
}

func (c *counting) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "background_tasks.claim") {
		c.claims.Add(1)
	}
	return c.Querier.Query(ctx, sql, args...)
}

// start runs the schedulers until the test ends.
func start(t *testing.T, ss ...*tasks.Scheduler) context.CancelFunc {
	ctx, cancel := context.WithCancel(context.Background())
	var waits []func()
	for _, s := range ss {
		waits = append(waits, s.Start(ctx))
	}
	stop := func() {
		cancel()
		for _, w := range waits {
			w()
		}
	}
	t.Cleanup(stop)
	return stop
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

// Two instances: a shared task runs once per interval, never on both at once; a local one on each.
func TestSharedOncePerInterval(t *testing.T) {
	pool := dbtest.Pool(t, migrations)
	var runs, concurrent, overlap atomic.Int32
	var local [2]atomic.Int32
	var ss []*tasks.Scheduler
	for i := range 2 {
		s := scheduler(pool, []string{"a", "b"}[i])
		s.Every("cleanup", 400*time.Millisecond, func(ctx context.Context) error {
			if concurrent.Add(1) > 1 {
				overlap.Add(1)
			}
			time.Sleep(50 * time.Millisecond)
			concurrent.Add(-1)
			runs.Add(1)
			return nil
		})
		s.Local("reload", time.Hour, func(ctx context.Context) error { local[i].Add(1); return nil })
		ss = append(ss, s)
	}
	stop := start(t, ss...)
	time.Sleep(1100 * time.Millisecond) // starts at about 0, 400, 800 ms
	stop()
	if n := runs.Load(); n < 2 || n > 3 {
		t.Errorf("runs in 1.1 s at 400 ms: %d", n)
	}
	if overlap.Load() > 0 {
		t.Error("the task ran on both instances at once")
	}
	if local[0].Load() != 1 || local[1].Load() != 1 {
		t.Errorf("local runs: %d %d, want 1 each", local[0].Load(), local[1].Load())
	}
	var lockedBy *string
	var lastErr *string
	if err := pool.QueryRow(context.Background(), `SELECT locked_by, last_error FROM background_tasks WHERE name = 'cleanup'`).Scan(&lockedBy, &lastErr); err != nil {
		t.Fatal(err)
	}
	if lockedBy != nil || lastErr != nil {
		t.Errorf("after the runs: locked_by %v, last_error %v", lockedBy, lastErr)
	}
}

// The interval counts from the last start in the database: a new instance does not run it again.
func TestIntervalSurvivesRestart(t *testing.T) {
	pool := dbtest.Pool(t, migrations)
	var runs atomic.Int32
	add := func(s *tasks.Scheduler) {
		s.Every("sync", time.Hour, func(context.Context) error { runs.Add(1); return nil })
	}
	first := scheduler(pool, "a")
	add(first)
	stop := start(t, first)
	eventually(t, "the first run", func() bool { return runs.Load() == 1 })
	stop()
	second := scheduler(pool, "b")
	add(second)
	start(t, second)
	time.Sleep(200 * time.Millisecond)
	if runs.Load() != 1 {
		t.Errorf("runs after a restart: %d, want 1", runs.Load())
	}
	// RunNow: due at once.
	if err := second.RunNow(context.Background(), "sync"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the requested run", func() bool { return runs.Load() == 2 })
}

// A failure is recorded and waits for the interval; a panic is a failure, not a crash.
func TestFailure(t *testing.T) {
	pool := dbtest.Pool(t, migrations)
	var runs atomic.Int32
	s := scheduler(pool, "a")
	s.Every("fails", time.Hour, func(context.Context) error { runs.Add(1); return errors.New("boom") })
	s.Every("panics", time.Hour, func(context.Context) error { panic("oops") })
	start(t, s)
	errOf := func(name string) string {
		var e *string
		_ = pool.QueryRow(context.Background(), `SELECT last_error FROM background_tasks WHERE name = $1 AND last_finished_at IS NOT NULL`, name).Scan(&e)
		if e == nil {
			return ""
		}
		return *e
	}
	eventually(t, "both recorded", func() bool { return errOf("fails") == "boom" && errOf("panics") == "panic: oops" })
	time.Sleep(100 * time.Millisecond)
	if runs.Load() != 1 {
		t.Errorf("a failed run is retried before its interval: %d runs", runs.Load())
	}
}

// An instance that dies mid-run leaves a lease that expires: another one takes the task over.
func TestDeadInstance(t *testing.T) {
	pool := dbtest.Pool(t, migrations)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO background_tasks (name, locked_by, locked_until, last_started_at)
		VALUES ('sync', 'dead', now() + interval '200 milliseconds', now() - interval '2 hours')`); err != nil {
		t.Fatal(err)
	}
	var runs atomic.Int32
	s := scheduler(pool, "a")
	s.Every("sync", time.Hour, func(context.Context) error { runs.Add(1); return nil })
	start(t, s)
	time.Sleep(100 * time.Millisecond)
	if runs.Load() != 0 {
		t.Fatal("ran while another instance held the lease")
	}
	eventually(t, "the takeover", func() bool { return runs.Load() == 1 })
}

// A long run keeps its lease; a run whose lease is taken away is cancelled.
func TestLease(t *testing.T) {
	pool := dbtest.Pool(t, migrations)
	ctx := context.Background()
	var runs atomic.Int32
	cancelled := make(chan struct{})
	a := scheduler(pool, "a")
	a.Every("long", time.Hour, func(ctx context.Context) error {
		runs.Add(1)
		select {
		case <-time.After(time.Second): // three leases
		case <-ctx.Done():
			close(cancelled)
			return ctx.Err()
		}
		// Taken away: the lease is another instance's now.
		if _, err := pool.Exec(context.Background(), `UPDATE background_tasks SET locked_by = 'b'`); err != nil {
			t.Error(err)
		}
		<-ctx.Done()
		close(cancelled)
		return ctx.Err()
	})
	b := scheduler(pool, "b")
	b.Every("long", time.Hour, func(context.Context) error { runs.Add(1); return nil })
	start(t, a)
	eventually(t, "the run on a", func() bool { return runs.Load() == 1 })
	start(t, b)
	eventually(t, "the cancellation", func() bool {
		select {
		case <-cancelled:
			return true
		default:
			return false
		}
	})
	if runs.Load() != 1 {
		t.Errorf("runs: %d, want 1 (b never claims a held lease)", runs.Load())
	}
	var lockedBy string
	if err := pool.QueryRow(ctx, `SELECT locked_by FROM background_tasks`).Scan(&lockedBy); err != nil || lockedBy != "b" {
		t.Errorf("the cancelled run released the row of another instance: %q %v", lockedBy, err)
	}
}

// A run stopped by the shutdown is due again at once, for the next instance.
func TestShutdownHandsOver(t *testing.T) {
	pool := dbtest.Pool(t, migrations)
	started := make(chan struct{})
	a := scheduler(pool, "a")
	a.Every("sync", time.Hour, func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	stop := start(t, a)
	<-started
	stop()
	var runs atomic.Int32
	b := scheduler(pool, "b")
	b.Every("sync", time.Hour, func(context.Context) error { runs.Add(1); return nil })
	start(t, b)
	eventually(t, "the run on the next instance", func() bool { return runs.Load() == 1 })
}

// Between two runs an instance sleeps: no claim until the task falls due.
func TestNoPolling(t *testing.T) {
	q := &counting{Querier: dbtest.Pool(t, migrations)}
	var runs atomic.Int32
	s := scheduler(q, "a")
	s.Every("sync", 500*time.Millisecond, func(context.Context) error { runs.Add(1); return nil })
	start(t, s)
	time.Sleep(1200 * time.Millisecond) // runs at about 0, 500, 1000 ms
	if n := runs.Load(); n != 3 {
		t.Errorf("runs in 1.2 s at 500 ms: %d, want 3", n)
	}
	// Each run: the claim that starts it and the one after it ends; no others.
	if n := q.claims.Load(); n > 7 {
		t.Errorf("claims in 1.2 s: %d, want at most 7 for 3 runs", n)
	}
}

// RunNow during a run of this instance: the task runs again as soon as it ends.
func TestRunNowWhileRunning(t *testing.T) {
	pool := dbtest.Pool(t, migrations)
	var runs atomic.Int32
	release := make(chan struct{})
	s := scheduler(pool, "a")
	s.Every("sync", time.Hour, func(context.Context) error {
		if runs.Add(1) == 1 {
			<-release
		}
		return nil
	})
	start(t, s)
	eventually(t, "the first run", func() bool { return runs.Load() == 1 })
	if err := s.RunNow(context.Background(), "sync"); err != nil {
		t.Fatal(err)
	}
	close(release)
	eventually(t, "the requested run", func() bool { return runs.Load() == 2 })
}

// An instance stopped mid-run hands the task over to one already running: the other wakes at
// the end of the lease it saw, not at a poll.
func TestShutdownHandsOverToRunning(t *testing.T) {
	pool := dbtest.Pool(t, migrations)
	started := make(chan struct{})
	a := scheduler(pool, "a")
	a.Every("sync", time.Hour, func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	stopA := start(t, a)
	<-started
	var runs atomic.Int32
	b := scheduler(pool, "b")
	b.Every("sync", time.Hour, func(context.Context) error { runs.Add(1); return nil })
	start(t, b)
	time.Sleep(100 * time.Millisecond) // b has seen a's lease
	stopA()
	eventually(t, "the run on b", func() bool { return runs.Load() == 1 })
}

func TestTimeout(t *testing.T) {
	pool := dbtest.Pool(t, migrations)
	s := scheduler(pool, "a")
	s.Every("slow", time.Hour, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
		tasks.Timeout(50*time.Millisecond))
	start(t, s)
	eventually(t, "the timeout recorded", func() bool {
		var e *string
		_ = pool.QueryRow(context.Background(), `SELECT last_error FROM background_tasks WHERE name = 'slow'`).Scan(&e)
		return e != nil && *e == context.DeadlineExceeded.Error()
	})
}

func TestInvalid(t *testing.T) {
	s := tasks.New(nil, quiet)
	fn := func(context.Context) error { return nil }
	s.Every("ok", time.Minute, fn)
	for name, add := range map[string]func(){
		"duplicate":    func() { s.Local("ok", time.Minute, fn) },
		"invalid name": func() { s.Every("Bad Name", time.Minute, fn) },
		"no interval":  func() { s.Every("zero", 0, fn) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			add()
		}()
	}
}
