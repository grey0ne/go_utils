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

// fakeAdmins: users by id, the administrators among them.
type fakeAdmins struct {
	users  []Admin
	admins map[string]bool
}

func (f *fakeAdmins) Admins(context.Context) ([]Admin, error) {
	var out []Admin
	for _, u := range f.users {
		if f.admins[u.ID] {
			out = append(out, u)
		}
	}
	return out, nil
}

func (f *fakeAdmins) FindUsers(_ context.Context, who string) ([]Admin, error) {
	var out []Admin
	for _, u := range f.users {
		if u.ID == who || u.Email == who || u.GreyIDSub == who {
			out = append(out, u)
		}
	}
	return out, nil
}

func (f *fakeAdmins) SetAdmin(_ context.Context, id string, admin bool) error {
	f.admins[id] = admin
	return nil
}

func TestAdmin(t *testing.T) {
	ctx, log := context.Background(), slog.New(slog.DiscardHandler)
	st := &fakeAdmins{admins: map[string]bool{}, users: []Admin{
		{ID: "1", Email: "a@x", Name: "A", GreyIDSub: "sub-a"},
		{ID: "2", Email: "same@x", GreyIDSub: "sub-b"},
		{ID: "3", Email: "same@x", GreyIDSub: "sub-c"},
	}}
	run := func(args ...string) (string, error) {
		var out strings.Builder
		err := runAdmin(ctx, log, st, args, &out)
		return out.String(), err
	}
	if _, err := run("grant", "a@x"); err != nil || !st.admins["1"] {
		t.Fatalf("grant by email: %v %v", err, st.admins)
	}
	if _, err := run("grant", "sub-c"); err != nil || !st.admins["3"] {
		t.Fatalf("grant by sub: %v", err)
	}
	if out, err := run("list"); err != nil || out != "1\ta@x\tA\tsub-a\n3\tsame@x\t\tsub-c\n" {
		t.Fatalf("list: %v %q", err, out)
	}
	if _, err := run("revoke", "1"); err != nil || st.admins["1"] {
		t.Fatalf("revoke by id: %v", err)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"grant", "nobody@x"}, "sign in once first"},
		{[]string{"grant", "same@x"}, "2 users match"},
		{[]string{"grant"}, "usage"},
		{[]string{"grant", " "}, "usage"},
		{[]string{"list", "x"}, "usage"},
		{[]string{"promote", "a@x"}, "usage"},
	} {
		if _, err := run(c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v", c.args, err)
		}
	}
}
