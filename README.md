# go_utils

Shared packages of the Go backends of the Grey projects (greyid, greymail, odaq, money): the Go
counterpart of `django_utils` and `next_utils`. A regular, versioned Go module:

```bash
go get github.com/grey0ne/go_utils@v0.1.0
```

| Package | |
|---|---|
| `app` | `app.Main(map[string]app.Command{"serve": …, "migrate": …})`: JSON log, context cancelled on SIGINT/SIGTERM, the command from the first argument (default `serve`); exit 1 on an error, 2 (`ExitUnknownCommand`) for an unknown command; `app help` lists the commands (one per line) unless the service defines its own `help`. |
| `env` | Settings from the environment: `String`, `Bool`, `Int`, `Duration`, `List`, `DatabaseURL()` (`DATABASE_URL` or the `DATABASE_*` variables of the deploy module), `PublicURL("PUBLIC_URL")` (else `https://$PROJECT_DOMAIN`). |
| `db` | `Open` (a small pool that waits for the database; `Options.MaxConns` wins over `pool_max_conns` in the URL), `Migrate` (the `*.sql` files of an `fs.FS` in name order, recorded in `schema_migrations`, under an advisory lock), SQLSTATE helpers. |
| `fixtures` | Dev data from backend-independent JSON (`fixtures/*.json` of the project, the same format and SQL as django_utils' `load_fixtures`): `{"tables": [{"table": "…", "rows": [{…}]}]}`, upserted by primary key in one transaction, sequences moved past the explicit ids. Register `"load_fixtures": fixtures.Command(openPool)`; the deploy module's `pc load_fixtures` runs it (refused without `FIXTURES_DEV=1`). |
| `dbtest` | `Pool(t, migrations)`: a migrated database in a schema of its own per test (`TEST_DATABASE_URL`, skipped without it). |
| `greyid` | Sign-in with Grey ID: `Start` / `Finish` of the authorization code flow with PKCE, state and nonce; the ID token is verified with the provider's keys (RS256). |
| `greyid/greyidtest` | A fake Grey ID for the projects' tests (signs tokens, serves JWKS). |
| `httpx` | `SecurityHeaders`, `LogRequests`, `Recover`, `Chain`, `Serve` (graceful), `LocalPath` (no open redirect), `ClientIP`, `IsHTMX`. |

## Using it in a project

```go
//go:embed migrations/*.sql
var migrationsFS embed.FS

func migrate(ctx context.Context, log *slog.Logger) error {
	url, err := env.DatabaseURL()
	…
	pool, err := db.Open(ctx, url, db.Options{MaxConns: 1, Name: "money-migrate"})
	sub, _ := fs.Sub(migrationsFS, "migrations")
	applied, err := db.Migrate(ctx, pool, sub)
}
```

Grey ID: register the client at https://id.grey.one/admin/ with the callback URL, then

```go
gid := greyid.New(greyid.ConfigFromEnv(publicURL + "/complete/greyid/"))   // GREYID_* variables
// sign-in route
gid.Start(w, r, greyid.LoginState{Next: httpx.LocalPath(r.URL.Query().Get("next"), "/")})
// callback route
acc, login, err := gid.Finish(w, r)   // errors.Is(err, greyid.ErrNoLogin / ErrDeclined / ErrFailed)
// → the project's own user (by acc.Sub) and session, then redirect to login.Next
```

## Changing it

Work on a project and this module together with a local `go.work` (never committed):

```bash
cd <project>/go_backend && go work init . ../../go_utils
```

Then commit and push here, tag (`git tag v0.1.1 && git push --tags`), and update the projects:
`go get github.com/grey0ne/go_utils@v0.1.1` (dependabot proposes it too). Tags are immutable:
never move or reuse one.

Tests: `go test ./...`; the database tests need a throwaway Postgres:

```bash
docker run -d --rm --name test-pg -e POSTGRES_PASSWORD=test -p 55432:5432 postgres:16.15-alpine
TEST_DATABASE_URL='postgres://postgres:test@localhost:55432/postgres?sslmode=disable' go test ./...
```
