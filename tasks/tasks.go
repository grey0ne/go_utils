// Package tasks runs the background tasks of a service: periodic jobs (a cleanup, a sync) that
// must run once per interval however many instances of the service are up — replicas, or the old
// and the new container side by side during a start-first deploy — and local ones that every
// instance runs for itself (reloading keys into its memory).
//
//	sched := tasks.New(pool, log)
//	sched.Every("cleanup", time.Hour, st.DeleteExpired)             // one instance per hour
//	sched.Every("rates_sync", 6*time.Hour, syncRates, tasks.Timeout(10*time.Minute))
//	sched.Local("keys_reload", 10*time.Minute, keys.Reload)         // every instance
//	defer sched.Start(ctx)() // after the pool's deferred Close: the runs are released first
//
// A shared task (Every) is coordinated through the table background_tasks of the service's
// database, which the project creates in a migration of its own:
//
//	CREATE TABLE background_tasks (
//	    name text PRIMARY KEY,
//	    locked_by text,                 -- the instance running it now
//	    locked_until timestamptz,       -- its lease, extended while it runs
//	    last_started_at timestamptz,
//	    last_finished_at timestamptz,
//	    last_error text,                -- of the last run, NULL after a success
//	    run_requested_at timestamptz    -- RunNow: due at once
//	);
//
// An instance claims the shared tasks that are due — never started, started an interval ago or
// more, or requested by RunNow — and not leased by another instance, in one UPDATE: two instances
// never claim the same run. The same statement returns when the next of its other tasks falls due
// (its interval after the last start, or the end of another instance's lease), and the instance
// sleeps until then: it does not poll. It also wakes when RunNow is called in it, when one of its
// runs ends (a run requested meanwhile starts again), and every Poll at the latest (a row changed
// by another process). The interval is the code's (a changed interval applies at once) and counts
// from the start of the last run, on the database's clock. While a task runs its
// lease (Lease) is extended; an instance that dies leaves a lease that expires, and another one
// runs the task again; an instance that cannot extend its lease (lost it, or the database is gone
// for a whole lease) cancels the run. A run cancelled by the shutdown is due again at once, for
// another instance. A failed run waits for its interval like a successful one.
//
// A task's function is still idempotent: a lease may expire under a stalled instance.
//
// Every run is recorded (metricsx.TaskDone: background_task_runs_total{task,result},
// background_task_last_success_timestamp_seconds{task}); a failure or a panic is logged as an error
// (a failure as a warning with the option Warn).
package tasks

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime/debug"
	"sync"
	"time"

	"github.com/grey0ne/go_utils/db"
	"github.com/grey0ne/go_utils/metricsx"
)

// Func is the work of a task; ctx is cancelled by the shutdown, a lost lease or the Timeout.
type Func func(ctx context.Context) error

// Option of a task.
type Option func(*task)

// Timeout bounds a run: its context is cancelled after d (default: no bound but the shutdown).
func Timeout(d time.Duration) Option {
	return func(t *task) { t.timeout = d }
}

// Warn logs the task's failures as warnings, not errors (which go to Sentry): for work against
// external services whose failures are expected now and then (a revoked token, a service down)
// and visible in background_task_runs_total{result="error"} anyway.
func Warn() Option {
	return func(t *task) { t.level = slog.LevelWarn }
}

type task struct {
	name     string
	interval time.Duration
	fn       Func
	timeout  time.Duration
	local    bool
	level    slog.Level
}

// Scheduler runs the tasks of one instance.
type Scheduler struct {
	// Poll: the longest sleep between two looks at background_tasks (default 1 h). A task starts
	// when it falls due whatever the Poll; the Poll only bounds how late a change made by another
	// process (a row changed by hand, RunNow of a process that runs no scheduler) is seen.
	Poll time.Duration
	// Lease: how long a claimed run is held without being extended (default 1 min); it is
	// extended every third of it, and bounds how soon a run of a dead instance is taken over.
	Lease time.Duration
	// Owner: this instance in locked_by (default the hostname and a random suffix).
	Owner string

	q     db.Querier
	log   *slog.Logger
	tasks []*task
	wake  chan struct{}

	mu         sync.Mutex
	running    map[string]bool
	started    bool
	registered bool
}

// New returns a scheduler of the service's pool; log gets the failures.
func New(q db.Querier, log *slog.Logger) *Scheduler {
	return &Scheduler{q: q, log: log, wake: make(chan struct{}, 1), running: map[string]bool{}}
}

// Every adds a shared task: run by one instance at a time, once per interval (the first time as
// soon as an instance runs the scheduler). It panics on a duplicate or invalid name or a
// non-positive interval, and after Run: a programming error.
func (s *Scheduler) Every(name string, interval time.Duration, fn Func, opts ...Option) {
	s.add(&task{name: name, interval: interval, fn: fn, level: slog.LevelError}, opts)
}

// Local adds a task every instance runs for itself, at start and then every interval: reloading
// what it keeps in memory, or polling a queue whose items are claimed one by one (FOR UPDATE
// SKIP LOCKED), so instances share the work. Not in background_tasks.
func (s *Scheduler) Local(name string, interval time.Duration, fn Func, opts ...Option) {
	s.add(&task{name: name, interval: interval, fn: fn, local: true, level: slog.LevelError}, opts)
}

func (s *Scheduler) add(t *task, opts []Option) {
	for _, o := range opts {
		o(t)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.started:
		panic("tasks: " + t.name + " added after Run")
	case !db.ValidName(t.name):
		panic(fmt.Sprintf("tasks: invalid name %q (lowercase letters, digits, _ and .)", t.name))
	case t.interval <= 0 || t.fn == nil:
		panic("tasks: " + t.name + " needs a positive interval and a function")
	}
	for _, o := range s.tasks {
		if o.name == t.name {
			panic("tasks: duplicate " + t.name)
		}
	}
	s.tasks = append(s.tasks, t)
}

// RunNow makes a shared task due at once: this instance claims it immediately; a task running
// (here or on another instance) runs again when that run ends.
func (s *Scheduler) RunNow(ctx context.Context, name string) error {
	tag, err := db.Exec(ctx, s.q, "background_tasks.run_now", `
		INSERT INTO background_tasks (name, run_requested_at) VALUES ($1, now())
		ON CONFLICT (name) DO UPDATE SET run_requested_at = now()`, name)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		s.wakeUp()
	}
	return nil
}

// Start runs the tasks in the background until ctx is cancelled; the returned function waits for
// them to stop (their runs released). Defer it after the pool's Close, so it runs first:
//
//	defer pool.Close()
//	…
//	defer sched.Start(ctx)()
func (s *Scheduler) Start(ctx context.Context) (wait func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	return func() { <-done }
}

// Run runs the tasks until ctx is cancelled, then waits for the running ones to stop.
func (s *Scheduler) Run(ctx context.Context) {
	s.mu.Lock()
	s.started = true
	s.Poll = cmp.Or(s.Poll, defaultPoll)
	s.Lease = cmp.Or(s.Lease, time.Minute)
	if s.Owner == "" {
		host, _ := os.Hostname()
		buf := make([]byte, 3)
		_, _ = rand.Read(buf)
		s.Owner = cmp.Or(host, "instance") + "-" + hex.EncodeToString(buf)
	}
	s.mu.Unlock()

	var wg sync.WaitGroup
	var shared []*task
	for _, t := range s.tasks {
		if t.local {
			wg.Go(func() { s.loop(ctx, t) })
		} else {
			shared = append(shared, t)
		}
	}
	for len(shared) > 0 {
		claimed, wait := s.claim(ctx, shared)
		for _, t := range claimed {
			wg.Go(func() { s.runShared(ctx, t) })
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-s.wake:
		case <-ctx.Done():
		}
		timer.Stop()
		if ctx.Err() != nil {
			break
		}
	}
	wg.Wait()
}

const (
	// defaultPoll: the longest sleep, by default.
	defaultPoll = time.Hour
	// retryAfter: the sleep after a database error (at most the Poll).
	retryAfter = 10 * time.Second
	// minSleep: the sleep when a task looked due but was not claimed (another instance claimed it
	// while the statement ran), so that a stale view never makes the loop spin.
	minSleep = time.Second
)

// wakeUp wakes the loop at once (a buffered signal: several calls before it wakes are one).
func (s *Scheduler) wakeUp() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// claim takes the due shared tasks this instance is not running and says how long to sleep:
// until the next of the others falls due, at most the Poll. A database error is logged and the
// claim tried again after retryAfter.
func (s *Scheduler) claim(ctx context.Context, shared []*task) (claimed []*task, wait time.Duration) {
	byName := map[string]*task{}
	var names []string
	var secs []float64
	s.mu.Lock()
	for _, t := range shared {
		if !s.running[t.name] {
			byName[t.name] = t
			names = append(names, t.name)
			secs = append(secs, t.interval.Seconds())
		}
	}
	s.mu.Unlock()
	if len(names) == 0 {
		return nil, s.Poll // every one is running here: the end of a run wakes the loop
	}
	failed := func(err error) ([]*task, time.Duration) {
		s.logDB(ctx, err)
		return nil, min(retryAfter, s.Poll)
	}
	// The rows of new tasks once; then one statement claims the due ones — a row locked by another
	// instance's claim is re-checked after its commit, so a run is claimed once — and returns, in
	// a row without a name, the seconds until the next of the others falls due: its interval after
	// the last start, at once when requested, or the end of another instance's lease (it may die).
	// The SELECT sees the rows as they were before the UPDATE (one snapshot): the claimed ones are
	// left out by name.
	if !s.registered {
		if _, err := db.Exec(ctx, s.q, "background_tasks.register", `
			INSERT INTO background_tasks (name) SELECT unnest($1::text[]) ON CONFLICT (name) DO NOTHING`, names); err != nil {
			return failed(err)
		}
		s.registered = true
	}
	rows, err := db.Query(ctx, s.q, "background_tasks.claim", `
		WITH d AS (SELECT * FROM unnest($1::text[], $2::float8[]) AS d(name, secs)),
		claimed AS (
			UPDATE background_tasks t
			SET locked_by = $3, locked_until = now() + make_interval(secs => $4),
			    last_started_at = now(), run_requested_at = NULL
			FROM d
			WHERE t.name = d.name
			  AND (t.locked_until IS NULL OR t.locked_until < now())
			  AND (t.last_started_at IS NULL OR t.run_requested_at IS NOT NULL
			       OR t.last_started_at <= now() - make_interval(secs => d.secs))
			RETURNING t.name)
		SELECT name, NULL::float8 FROM claimed
		UNION ALL
		SELECT NULL, extract(epoch FROM min(CASE
			WHEN t.locked_until >= now() THEN t.locked_until
			WHEN t.last_started_at IS NULL OR t.run_requested_at IS NOT NULL THEN now()
			ELSE t.last_started_at + make_interval(secs => d.secs) END) - now())::float8
		FROM background_tasks t JOIN d ON d.name = t.name
		WHERE t.name NOT IN (SELECT name FROM claimed)`, names, secs, s.Owner, s.Lease.Seconds())
	if err != nil {
		return failed(err)
	}
	wait = s.Poll
	for rows.Next() {
		var name *string
		var next *float64
		if err := rows.Scan(&name, &next); err != nil {
			rows.Close()
			return failed(err)
		}
		switch {
		case name != nil:
			claimed = append(claimed, byName[*name])
		case next != nil && *next <= 0:
			wait = min(minSleep, s.Poll)
		case next != nil:
			wait = min(time.Duration(*next*float64(time.Second)), s.Poll)
		}
	}
	if err := rows.Err(); err != nil {
		// The UPDATE may have committed: the leases expire and the tasks are claimed again.
		return failed(err)
	}
	s.mu.Lock()
	for _, t := range claimed {
		s.running[t.name] = true
	}
	s.mu.Unlock()
	return claimed, wait
}

func (s *Scheduler) logDB(ctx context.Context, err error) {
	if ctx.Err() == nil {
		s.log.Error("background tasks: claim", "err", err)
	}
}

// runShared runs a claimed task under its lease, then releases it.
func (s *Scheduler) runShared(ctx context.Context, t *task) {
	defer func() {
		s.mu.Lock()
		delete(s.running, t.name)
		s.mu.Unlock()
		s.wakeUp() // its next run is due again: an interval after this start, or at once if requested
	}()
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	done := make(chan struct{})
	go s.holdLease(runCtx, t.name, cancel, done)
	err := s.run(runCtx, t)
	close(done)

	lost := errors.Is(context.Cause(runCtx), errLeaseLost)
	if lost {
		// Another instance may hold the task already: its row is not ours to write.
		if ctx.Err() == nil {
			s.log.Error("background task stopped: lease lost", "task", t.name)
		}
		return
	}
	var lastErr *string
	if err != nil {
		msg := err.Error()
		lastErr = &msg
	}
	// Stopped by the shutdown: due again at once, for another instance.
	again := ctx.Err() != nil
	if _, rerr := db.Exec(context.WithoutCancel(ctx), s.q, "background_tasks.release", `
		UPDATE background_tasks
		SET locked_by = NULL, locked_until = NULL, last_finished_at = now(), last_error = $3,
		    run_requested_at = CASE WHEN $4 THEN now() ELSE run_requested_at END
		WHERE name = $1 AND locked_by = $2`, t.name, s.Owner, lastErr, again); rerr != nil {
		s.log.Error("background task: release", "task", t.name, "err", rerr)
	}
}

var errLeaseLost = errors.New("tasks: lease lost")

// holdLease extends the lease every third of it until done; when the row is no longer ours, or
// no extension succeeded for a whole lease, it cancels the run.
func (s *Scheduler) holdLease(ctx context.Context, name string, cancel context.CancelCauseFunc, done <-chan struct{}) {
	tick := time.NewTicker(s.Lease / 3)
	defer tick.Stop()
	extended := time.Now()
	for {
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		tag, err := db.Exec(ctx, s.q, "background_tasks.extend", `
			UPDATE background_tasks SET locked_until = now() + make_interval(secs => $3)
			WHERE name = $1 AND locked_by = $2`, name, s.Owner, s.Lease.Seconds())
		switch {
		case err == nil && tag.RowsAffected() == 1:
			extended = time.Now()
		case err == nil || time.Since(extended) >= s.Lease:
			cancel(errLeaseLost)
			return
		}
	}
}

// loop runs a local task at start and every interval until ctx is cancelled.
func (s *Scheduler) loop(ctx context.Context, t *task) {
	tick := time.NewTicker(t.interval)
	defer tick.Stop()
	for {
		_ = s.run(ctx, t)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// run is one run: its timeout, a panic as an error, the metrics and the log.
func (s *Scheduler) run(ctx context.Context, t *task) (err error) {
	runCtx := ctx
	if t.timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, t.timeout)
		defer cancel()
	}
	panicked := false
	func() {
		defer func() {
			if p := recover(); p != nil {
				panicked = true
				err = fmt.Errorf("panic: %v", p)
				if ctx.Err() == nil {
					s.log.Error("background task panicked", "task", t.name, "panic", p, "stack", string(debug.Stack()))
				}
			}
		}()
		err = t.fn(runCtx)
	}()
	// A run cut short by the shutdown or a lost lease is not a failure of the task (TaskDone
	// skips it); its Timeout is.
	metricsx.TaskDone(ctx, t.name, err)
	if err != nil && !panicked && ctx.Err() == nil {
		s.log.Log(ctx, t.level, "background task failed", "task", t.name, "err", err)
	}
	return err
}
