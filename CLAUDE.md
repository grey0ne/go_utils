# go_utils

Shared Go packages of the Grey projects' backends (`github.com/grey0ne/go_utils`), consumed as a
versioned module (`go get …@vX.Y.Z`) by greyid, greymail, odaq, money. See README.md.

Rules:
- Project-agnostic: no project names, routes, tables or texts. What differs between projects is a
  parameter (cookie name, redirect URI, migrations FS, CSP).
  The one exception: the shell's "services" list (`httpx.DefaultProjects`, the icons in
  `httpx/assets/projects`) — the Grey services, shared by every project (a project may override it with
  `GREY_PROJECTS`); the public projects are never in it.
- Backward compatible within v0 minor bumps as far as possible: the projects upgrade one by one.
  A breaking change gets a note in the tag message and the projects are updated in the same go.
- Dependencies: the standard library and pgx only. Think twice before adding one: every project
  inherits it. The one exception: `mcpx` (and its `mcpx/mcpclient`, the client of other MCP servers) uses the official MCP SDK (`modelcontextprotocol/go-sdk`),
  imported by no other package, so a project without MCP never compiles it; `apix` uses
  `google/jsonschema-go` (the MCP SDK's own schema library, no dependencies of its own): the schemas of
  the operations, their validation and the OpenAPI description; and `sentryx` uses the
  Sentry SDK (`getsentry/sentry-go`, no transitive dependencies of note): `app.Main` reports the
  log's errors through it, so every service gets Sentry by setting `SENTRY_DSN`.
  `metricsx` uses `VictoriaMetrics/metrics` (the text format, runtime/process metrics and
  histograms VictoriaMetrics reads natively; deps `valyala/histogram`, `valyala/fastrand`): `app.Main`
  serves the metrics of every service on `METRICS_ADDR`.
  `blobx` uses `minio/minio-go` (the S3 client every project with files had already: multipart
  streams, presigned URLs, the quirks of Spaces and MinIO), imported by no other package; `imagex`
  uses `golang.org/x/image` (the Go team's: WebP decoding, the scalers), imported by no other
  package — the projects' files and images go through them, never a project-local S3 client or
  image code (a format of its own, like AVIF, encodes from `imagex.Fit`). A project's buckets are
  configuration (deploy.json `s3`, handed to the backends by the deploy module), the endpoint
  `blobx.DefaultEndpoint`, a public bucket the code's choice (`PublicConfigFromEnv`): env.prod holds
  only the keys.
  `busx` uses `coder/websocket` (no dependencies of its own), imported by no other package: the
  client of the balancer's message bus (deploy's proxy, `bus.go`), over its own WebSocket or, in a
  node (NODE_URL), over the node connection (`nodex.HandleBus`). `nodex` (a service as a node
  of the balancer, used by `httpx.Serve` with NODE_URL) is standard library only: keep it so
  (HTTP/2 through `http.Server.Protocols`, no x/net). Its protocol is deploy's
  `proxy/NODES.md`: change both sides together. `nodex.Hub` is that protocol's accepting side for a service with nodes
  of its own (the balancer's role): a project never accepts nodes with its own upgrade, control stream
  or channel, it uses `Hub` and keeps only its records and its routing.
- Browser subscriptions (`busx.AuthHandler`, `busx/bus.js`) follow the balancer's browser bus
  (deploy's proxy): frames, error and close codes, the channel name rule (`ValidChannel`, the same
  regexp in bus.js) change on both sides together. `bus.js` stays a plain script (no build, no
  dependencies); its tests are `busx/bus_test.mjs` (node, run by `go test` when node is installed).
- `design_systems`: a shared system is for a class of projects (`service`), never named after a project and with no
  project's names, routes or texts; a project's look of its own stays in the project, built with `designsystem.New`.
  Every system keeps `designsystem.Contract` and passes `Check`; colours, sizes and radii are tokens; light and dark
  read at WCAG AA (the system's tests). A component is added with its `gallery.html` entry and its README row; tokens
  and classes are renamed only with a note in the tag message (every project of the class takes the change).
- `adminx` keeps the projects' administrations generic: a project describes its tables and gives its
  layout; what is specific stays in the project (its `Actions`, `Extra`). Identifiers of its SQL come only
  from the descriptions, every value of a request is a parameter; its own texts in ru, en, kk (`i18n.go`; Russian by default), the project's through `Admin.T`.
- Operations (`apix`): every project's MCP tools and JSON API are `apix` operations — one description,
  both surfaces, the OpenAPI from the same types (README "Operations"). Their conventions (errors
  `{"error", "message", "fields"}`, statuses, `limit`/`cursor`/`next_cursor`, times) are decided there,
  never per project; a new need is added to `apix`. The tokens page is `tokenpage` in every project.
  A token is given only what its owner may do: an operation of a role declares it (`Op.Role`,
  `apix.Role`) and the set's `HasRole` decides, so the tokens page shows a user only the operations
  available to them, mcpx lists only those tools and a call of another is refused; never a role
  checked only inside an operation.
- Every project's CSP is an `httpx.CSP` (the base and the project's additions, the counters' by
  `counters.Config.CSP()`), sent by `httpx.SecurityHeaders` or `httpx.SetCSP`: never a policy
  string written in a project (except the sandbox of the users' own bytes, served as files), so
  the base and the reporting of the violations to Sentry are the same everywhere.
- Security-sensitive code (`greyid`: state/nonce/PKCE, ID token signature and claims; `httpx.LocalPath`;
  `apitoken`: hash-only storage, owner scoping, the prefix check; `appauth`: one-time codes, the PKCE
  verifier, the expiry; the device flow: one approval by one user, one token per approval, the user codes' attempts)
  keeps its negative tests (forged state, replay, wrong issuer/nonce/signature, open redirects).
- Every Go project uses `db.Service` for its database (connection, pool, metrics, migrations,
  one-off commands) and the `db` error helpers: never a project-local Open/Migrate wrapper,
  DATABASE_* parsing or SQLSTATE literal. Migrations run only in the `migrate` command.
- `db.Migrate` records versions as file names without `.sql` in `schema_migrations (version text)`;
  it upgrades the older integer layout in place. Never change how versions are derived: projects'
  applied migrations would run again.
- Secrets: a service has one secret, `SECRET_KEY` (`secretkey`), and derives a key per purpose
  (`Derive`, `Box`); no feature-specific `*_KEY` variables. `secretkey`'s derivation and `Box`
  format are pinned by its tests: never change them (every project's sealed data depends on them).
- Every query has a name: `db.Query/QueryRow/Exec/Queue(…, name, sql, …)`, never `pool.Query(ctx, sql)` in
  a project's or go_utils' code (only tests may query unnamed). The name is a fixed identifier
  `<entity>.<action>` written at the call (`accounts.list`), one per query of the code — the label
  `query` of db_query_* and the SQL's leading comment; never built from data.
- Background tasks go through `tasks`: `Every` for work of the service (once per interval across
  instances, the table `background_tasks` in a migration of the project), `Local` only for what each
  instance does for itself; never a hand-written ticker loop in a project. A task's function is
  idempotent (a lease may expire under a stalled instance) and does not log its own failure (the
  scheduler does).
- Administrators are granted by the service's `admin` command, `app.AdminCommand` over the project's
  `app.AdminStore` (`pc go admin …` in dev, `pc execprod admin …` in production): never an UPDATE by
  hand and never a command of the project's own for it.
- Tests: `go test ./...`; `TEST_DATABASE_URL` for `db`: a project's `<name>_test` in the shared dev Postgres (`$(cd ../<project> && pc testdb)`, see README.md and deploy README: Tests), never a container of its own.
- Metrics' label values come from fixed sets (route patterns, methods, statuses), never from the
  raw request: every value is a series of its own.
- `i18n` catalogs keep the next-intl format of the frontends (`messages/<lang>.json`, ICU syntax):
  the same files must work on both sides.
- BEST_PRACTICES.md holds how the projects are made: their pages (and go_utils' own: adminx, the shell)
  and the fakes of external services in their tests — read it before building or changing a page or a
  test against an outside service, add a rule there when one is decided (e.g. no inline editing forms
  unless explicitly asked; one fake per service, next to its client, on `fakex`).
- A service's users write to the team only through `feedbackx` (the shell's button, the dialog, the
  feedback service's API with the user's Grey ID `sub`; the key `FEEDBACK_TOKEN` of the service's
  integration): never a form or a client of the feedback service of a project's own.
- Telegram's Bot API goes through `telegram` (its fake `telegram/telegramtest`), never a project-local client;
  a method a project needs is added there (with the fake's side), the project keeps only its bot and formatting.
- Requests to URLs that users or other servers give (`mcpx/mcpclient`: the MCP servers users connect and their
  OAuth metadata) go through `mcpclient.Guard` (https, the dialed address checked after DNS and on every redirect,
  `Public` by default): never a plain `http.Client` on such a URL. A credential goes only to its server's origin.
- `fakex` (fakes of external services for the projects' tests and dev containers) is standard library
  only and never imported by a service's own code; what several fakes need (OAuth, the journal,
  failures) is added there, never copied between projects.
- Release: commit, push, `git tag vX.Y.Z && git push --tags`; never move a tag.
