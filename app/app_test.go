package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	ran := ""
	cmds := map[string]Command{
		"serve":   func(context.Context, *slog.Logger) error { ran = "serve"; return nil },
		"migrate": func(context.Context, *slog.Logger) error { ran = "migrate"; return nil },
	}
	log := slog.New(slog.DiscardHandler)
	if err := Run(context.Background(), log, cmds, nil); err != nil || ran != "serve" {
		t.Fatalf("default: %v %s", err, ran)
	}
	if err := Run(context.Background(), log, cmds, []string{"migrate"}); err != nil || ran != "migrate" {
		t.Fatalf("migrate: %v %s", err, ran)
	}
	var help strings.Builder
	output = &help
	defer func() { output = os.Stdout }()
	if err := Run(context.Background(), log, cmds, []string{"help"}); err != nil || help.String() != "migrate\nserve\n" {
		t.Fatalf("help: %v %q", err, help.String())
	}
	if err := Run(context.Background(), log, cmds, []string{"nope"}); !errors.Is(err, ErrUnknownCommand) || !strings.Contains(err.Error(), "migrate, serve") {
		t.Fatalf("unknown: %v", err)
	}
}

func TestOutcome(t *testing.T) {
	stopped, stop := context.WithCancel(context.Background())
	stop()
	running := context.Background()
	failed := errors.New("boom")
	for _, c := range []struct {
		ctx   context.Context
		err   error
		code  int
		level slog.Level
	}{
		{running, nil, 0, slog.LevelInfo},
		{stopped, fmt.Errorf("ping database: %w", context.Canceled), 0, slog.LevelInfo},
		{running, context.Canceled, 1, slog.LevelError}, // cancelled by the command itself: a fault
		{stopped, failed, 1, slog.LevelError},
		{running, fmt.Errorf("%w: x", ErrUnknownCommand), ExitUnknownCommand, slog.LevelWarn},
	} {
		if code, level := outcome(c.ctx, c.err); code != c.code || level != c.level {
			t.Errorf("%v (stopped %v): %d %v", c.err, c.ctx.Err() != nil, code, level)
		}
	}
}
