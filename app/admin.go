package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
)

// Admin is a user as the admin command lists and finds them.
type Admin struct {
	ID, Name, Email, GreyIDSub string
}

// AdminStore is what AdminCommand needs of a project's store (its users table and its flag or
// role of an administrator).
type AdminStore interface {
	// Admins: the administrators.
	Admins(ctx context.Context) ([]Admin, error)
	// FindUsers: the users an argument names — their id, Grey ID sub or email (exact match);
	// none when nobody has signed in with it yet.
	FindUsers(ctx context.Context, who string) ([]Admin, error)
	// SetAdmin grants (true) or takes away (false) the administration.
	SetAdmin(ctx context.Context, id string, admin bool) error
}

// AdminUsage is the admin command's usage.
const AdminUsage = "usage: admin list | admin grant <email, Grey ID sub or user id> | admin revoke <…>"

// AdminCommand is the "admin" command of a service: the administrators are granted from the
// command line, never by hand in the database — `pc go admin grant me@example.com` in dev,
// `pc execprod admin grant …` in production. open gives the store for one run (connected to the
// service's database) and its close. A user is granted only after their first sign-in (the row
// exists), and only when the argument names exactly one.
//
//	app.Main(map[string]app.Command{"serve": serve, "migrate": …, "admin": app.AdminCommand(openAdmins)})
func AdminCommand(open func(ctx context.Context, log *slog.Logger) (AdminStore, func(), error)) Command {
	return func(ctx context.Context, log *slog.Logger) error {
		args := os.Args[2:]
		if !validAdminArgs(args) {
			return errors.New(AdminUsage)
		}
		st, closeStore, err := open(ctx, log)
		if err != nil {
			return err
		}
		defer closeStore()
		return runAdmin(ctx, log, st, args, output)
	}
}

func validAdminArgs(args []string) bool {
	switch {
	case len(args) == 1 && args[0] == "list":
		return true
	case len(args) == 2 && (args[0] == "grant" || args[0] == "revoke") && strings.TrimSpace(args[1]) != "":
		return true
	}
	return false
}

func runAdmin(ctx context.Context, log *slog.Logger, st AdminStore, args []string, out io.Writer) error {
	if !validAdminArgs(args) {
		return errors.New(AdminUsage)
	}
	if args[0] == "list" {
		admins, err := st.Admins(ctx)
		if err != nil {
			return err
		}
		for _, a := range admins {
			if _, err := fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", a.ID, a.Email, a.Name, a.GreyIDSub); err != nil {
				return err
			}
		}
		return nil
	}
	who := strings.TrimSpace(args[1])
	users, err := st.FindUsers(ctx, who)
	if err != nil {
		return err
	}
	switch len(users) {
	case 0:
		return fmt.Errorf("no user %q: they must sign in once first", who)
	case 1:
	default:
		return fmt.Errorf("%d users match %q: give the Grey ID sub or the user id", len(users), who)
	}
	u := users[0]
	if err := st.SetAdmin(ctx, u.ID, args[0] == "grant"); err != nil {
		return err
	}
	log.Info("admin "+args[0], "user", u.ID, "email", u.Email)
	return nil
}
