// Package app is the entry point of a service binary: a JSON logger, a context cancelled on
// SIGINT/SIGTERM and a command chosen by the first argument ("serve" when there is none).
//
//	func main() {
//		app.Main(map[string]app.Command{"serve": serve, "migrate": migrate})
//	}
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/grey0ne/go_utils/metricsx"
	"github.com/grey0ne/go_utils/sentryx"
)

// Command runs until it is done or ctx is cancelled (a signal).
type Command func(ctx context.Context, log *slog.Logger) error

// ErrUnknownCommand: no command of that name. Main exits with ExitUnknownCommand for it, so tools
// (the deploy module's `pc load_fixtures`) tell "not implemented in this project" from a failure.
var ErrUnknownCommand = errors.New("unknown command")

// ExitUnknownCommand: the exit status of Main for an unknown command (1 for any other error).
const ExitUnknownCommand = 2

// Main runs the command named by os.Args[1] (default "serve") and exits with 1 on an error, with
// ExitUnknownCommand when there is no such command. With SENTRY_DSN set, the log's errors go to
// Sentry too (package sentryx). The "serve" command also serves the metrics on METRICS_ADDR
// (package metricsx; default ":9090", "off" disables).
func Main(commands map[string]Command) {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	reporting, err := sentryx.Init()
	if err != nil {
		log.Error("sentry disabled", "err", err)
	} else if reporting {
		log = slog.New(sentryx.NewHandler(log.Handler()))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	if addr := metricsx.Addr(); addr != "" && (len(os.Args) < 2 || os.Args[1] == "serve") {
		go metricsx.Serve(ctx, addr, log)
	}
	err = Run(ctx, log, commands, os.Args[1:])
	stop()
	code, level := outcome(ctx, err)
	if err != nil {
		log.Log(context.Background(), level, "fatal", "err", err)
	}
	if reporting {
		sentryx.Flush()
	}
	os.Exit(code)
}

// outcome: the exit status of a command's result and the level it is logged at. A command stopped
// by a signal before it was ready (cancelled while connecting or migrating) is a normal stop, not
// a fault worth an alert; an unknown command is a typo (a warning).
func outcome(ctx context.Context, err error) (int, slog.Level) {
	switch {
	case err == nil:
		return 0, slog.LevelInfo
	case ctx.Err() != nil && errors.Is(err, context.Canceled):
		return 0, slog.LevelInfo
	case errors.Is(err, ErrUnknownCommand):
		return ExitUnknownCommand, slog.LevelWarn
	default:
		return 1, slog.LevelError
	}
}

// HelpCommand lists the commands, one per line (sorted), unless the service defines its own: the
// deploy module's `pc listprodcommands` runs it in the production image.
const HelpCommand = "help"

// output of HelpCommand (tests replace it).
var output io.Writer = os.Stdout

// Run dispatches args[0] (default "serve") to its command; the command sees os.Args unchanged.
func Run(ctx context.Context, log *slog.Logger, commands map[string]Command, args []string) error {
	name := "serve"
	if len(args) > 0 {
		name = args[0]
	}
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	slices.Sort(names)
	cmd, ok := commands[name]
	switch {
	case ok:
		return cmd(ctx, log)
	case name == HelpCommand:
		_, err := fmt.Fprintln(output, strings.Join(names, "\n"))
		return err
	}
	return fmt.Errorf("%w %q (%s)", ErrUnknownCommand, name, strings.Join(names, ", "))
}
