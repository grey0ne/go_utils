# go_utils

Shared packages of the Go backends of the Grey projects (greyid, greymail, odaq, money): the Go
counterpart of `django_utils` and `next_utils`. A regular, versioned Go module:

```bash
go get github.com/grey0ne/go_utils@v0.1.0
```

| Package | |
|---|---|
| `app` | `app.Main(map[string]app.Command{"serve": …, "migrate": …})`: JSON log, context cancelled on SIGINT/SIGTERM, the command from the first argument (default `serve`); exit 1 on an error, 2 (`ExitUnknownCommand`) for an unknown command; a command stopped by the signal before it was ready (it returns `context.Canceled`) exits 0, logged at info — a deploy stopping a starting instance is no alert; `app help` lists the commands (one per line) unless the service defines its own `help`. `app.AdminCommand(open)` is the `admin` command of every service with administrators: `admin list`, `admin grant|revoke <email, Grey ID sub or user id>` (exactly one user, who has signed in once), over the project's `app.AdminStore` (`Admins`, `FindUsers`, `SetAdmin`) — run as `pc go admin grant …` in dev and `pc execprod admin grant …` in production. With `SENTRY_DSN` set the log's errors go to Sentry (`sentryx`). |
| `sentryx` | Errors to Sentry: `Init` (`SENTRY_DSN`, release `PROJECT_VERSION`, `SENTRY_ENVIRONMENT` default `production`), `Handler`: a slog handler reporting every record at `LevelError`+ as an event — type the message, value the error attribute (or `panic`), tag `error.type` (the innermost wrapped type), the attributes in the context `log`, the stack of the log call (so an issue is where the error was logged; a recovered panic keeps the panic's stack). `app.Main` does both and flushes before exiting: a service only logs `log.Error("…", "err", err)` — handlers' internal errors, `httpx.Recover`'s panics, background jobs. Sentry project per service: `<name>-backend`, platform `go`. |
| `nodex` | The service as a node of the shared balancer (deploy `proxy/NODES.md`): `Serve(ctx, handler, opts)` opens one connection to the balancer (`NODE_URL`: `http://proxy:7070/node` on the server's network, or `https://<its site's domain>/_grey/node` over TLS from another machine — the balancer's client with `remote_nodes: true`, `Options.TLSConfig` optional; token `NODE_TOKEN` or `BUS_TOKEN`, `NODE_INSTANCE` default the hostname), serves the handler over it (HTTP/2, the balancer is the client; WebSocket upgrades through a tunnel, hijacking handlers unchanged), reconnects, and on ctx cancel says "draining" and waits for the balancer to close the connection (`Drain`, default 25 s, as a safety net). `NODE_READY_FILE` (`ReadyFile`) is created once the node first served: the container's healthcheck. `HandleBus(fn)` carries the message bus over the same connection (busx does it). TCP ports served through the balancer (deploy `go.ports` with transport node): `nodex.ListenTCP(":25")` is `Listen(25)` in a node (else `net.Listen`), a `net.Listener` whose connections (`*nodex.Conn`) have the client's `RemoteAddr` (`*net.TCPAddr`) and `TLS()` — the TLS the balancer terminated (TLS from the first byte, or SMTP STARTTLS), nil for a plain connection: such a service needs no certificate. `httpx.Serve` uses it when `NODE_URL` is set: a service needs no change. Several balancers: `NODE_URL` lists them separated by spaces (`Options.URLs`), the first the balancer of the instance's server — a connection to each, served on all, the bus only on the first; `NODE_READY_FILE` once every balancer heard `ready` (at most `ReadyWait`, 20 s, after the first). Keys (deploy `proxy/NODES.md` 10–12): `Announce(key)` / `Withdraw(key)` — what the process holds (e.g. a connection of a client of its own), routed to it by every balancer it is connected to, announced again after every reconnect; `Forwarder` (`NewForwarder`, `ForwarderFromEnv`; `Do(req, key)`, `Transport(key)`) sends a request to the key's holder through the internal listener of the first balancer (`/_node/forward/…`), `ErrNoHolder` when none held it within the balancer's hold time; the balancer vouches for nothing: the holder authenticates forwarded requests itself (a header of its own with a key derived from `SECRET_KEY`). The accepting side, for a service whose own nodes (workers, machines of its users) connect to it with the same `Serve` (`NODE_URL=https://<the service's domain>/<its connect path>`): `nodex.NewHub(nodex.HubOptions[N]{Authenticate, Ready, Connected, Disconnected, Key})` is the `http.Handler` of the connect path (GET, outside CSRF and error pages) — `Authenticate(r, token)` gives the node's id and its value `N` (a `nodex.Refuse(status, message)` is answered as is), `Ready(ctx, peer)` checks the node once it said "ready" (ask its status or hello; an error closes it), then it is registered under its id (a reconnect replaces and closes the previous connection; `Disconnected(peer, current)`); the hub sends requests over HTTP/2 (`hub.Client(id)`, `hub.RoundTrip(id, r)`, `peer.Client()`; `ErrNotConnected`), pings it (30 s / 15 s), stops sending when the node says "draining" and closes it once its answers are read; `peer.Keys()` / `Key` — what the node holds (its `Announce`); `peer.Session()` tells a reconnect apart; `hub.Shutdown(ctx)` closes the connections once idle and refuses new ones. Where nodes are recorded and reaching a node held by another instance (a key its holder announces, `Forwarder`) stay the service's. Standard library only. |
| `busx` | The message bus of the shared balancer (deploy.json `bus.enabled`: `BUS_URL`, `BUS_TOKEN`): `busx.FromEnv(log)` (nil without `BUS_URL` and `NODE_URL`; with `NODE_URL` the client rides the process's node connection, `nodex.HandleBus`, which must be served by `nodex.Serve`/`httpx.Serve`; else its own WebSocket to `BUS_URL`), `Subscribe(channel, handler)` (before or after `Run`; sent again after every reconnect; handlers run on the read loop and must return quickly), `OnConnect(fn)` (after every connect, once subscribed: resync what may have been missed), `Publish(ctx, channel, data)` (JSON; `ErrNotConnected` while disconnected), `go client.Run(ctx)` (reconnects, pause up to 30 s). Channels: `<PROJECT_NAME>.…` only. At most once, never echoed to the publisher, nothing stored: notifications between instances, not data that must arrive. Browsers subscribe too (`AuthHandler`/`AuthCheckHandler`, `BrowserScript`: see "Browser subscriptions" below). |
| `metricsx` | Metrics for the metrics project's VictoriaMetrics (Prometheus text format): `app.Main` serves `GET /metrics` for the `serve` command on `METRICS_ADDR` (default `:9090`, a port of its own the balancer never routes; `off` disables) with go_*/process_* and `app_version_info{version}`. `HTTP` (outermost middleware) + `Routes` around every `ServeMux`: `http_requests_total{route,method,status}`, `http_request_duration_seconds{route,method}` (route = the mux pattern without the method, `unmatched` for the mux's 404). Another router (chi): `SetRoute(ctx, pattern)` from a middleware inside it. `Pool(name, pool)`: `db_pool_*`. `Query(name, d, rows, code)` (called by `db`'s tracer): `db_query_duration_seconds{query}`, `db_query_rows_total{query}`, `db_query_errors_total{query,code}`. `TaskDone(ctx, task, err)` after each run of a background task: `background_task_runs_total{task,result}`, `background_task_last_success_timestamp_seconds{task}`. A service's own metrics: `github.com/VictoriaMetrics/metrics` (`metrics.GetOrCreateCounter(...)`). The metrics project scrapes `<project>-go:9090` (its `victoriametrics/scrape.yml`). |
| `secretkey` | The service's one secret, `SECRET_KEY`, and keys derived from it per purpose (HKDF-SHA256): `FromEnv()`, `Key.Derive(purpose, n)`, `Key.Box(purpose)` → `Seal(plaintext, additional)` / `Open` (AES-256-GCM, a random nonce in front). See "Secrets" below. |
| `env` | Settings from the environment: `String`, `Bool`, `Int`, `Duration`, `List`, `DatabaseURL()` (`DATABASE_URL` or the `DATABASE_*` variables of the deploy module), `PublicURL("PUBLIC_URL")` (else `https://$PROJECT_DOMAIN`). |
| `db` | `Service` — the database of a service, the same way in every project: `var Database = db.Service{Name, Migrations, MaxConns, Schema}` in the store; `Database.Connect(ctx, log)` for `serve` (the URL from `DATABASE_*`, the pool size `DATABASE_MAX_CONNS` (default `MaxConns` or 3), `application_name` = `Name`/`PROJECT_NAME`, `metricsx.Pool`; refuses to start with `ErrNotMigrated` while migrations are pending — `DATABASE_MIGRATE_ON_START=true`, set by deploy's dev compose only, applies them instead), `"migrate": Database.MigrateCommand()` (the only place migrations run in production: deployprod's `go.migrate_command`), `Database.OpenCommand(ctx, log, purpose, n)` for one-off commands (`<name>-<purpose>`). Queries are named: `db.Query/QueryRow/Exec(ctx, q, name, sql, args…)` (`q`: a pool, a `pgx.Tx`, a conn — `db.Querier`), `db.Queue(batch, name, …)`, `db.Named(name, sql)`; the name (`[a-z][a-z0-9_.]*`, e.g. `accounts.list`) goes into the SQL as a leading comment (`/* accounts.list */ SELECT …`, seen in `pg_stat_activity`/`pg_stat_statements`), and the tracer `Open` installs measures every query by it (`metricsx.Query`); pgx's transaction statements are `tx.begin|commit|rollback|savepoint`, `CopyFrom` is `copy.<table>`, the rest `unnamed` (`Options.OnUnnamed`). Errors: `ErrNotFound` / `NotFound(err)` (pgx.ErrNoRows), `IsUniqueViolation`, `IsForeignKeyViolation`, `IsCheckViolation`, `IsInvalidText`, `IsDataError`, `Code`. Lower level: `Open` (a small pool that waits for the database; `Options.MaxConns` wins over `pool_max_conns` in the URL; `Options.Schema`: the tables in a schema of their own, created when missing — a rewrite next to the old tables of a database), `Migrate` (the `*.sql` files of an `fs.FS` in name order, recorded in `schema_migrations`, under an advisory lock), SQLSTATE helpers. |
| `tasks` | Background tasks: `s := tasks.New(pool, log)`, `s.Every(name, interval, fn)` — a shared task, run by one instance per interval however many are up (replicas, the old and the new container of a start-first deploy), coordinated by the table `background_tasks` (the project's migration, schema in the package doc): an instance claims the due tasks in one UPDATE with a lease, and the same statement says when the next of the others falls due — the instance sleeps until then instead of polling (it also wakes on its own `RunNow`, at the end of each of its runs, at the end of another instance's lease, and every `Poll`, 1 h by default, for rows changed by another process: an hourly cleanup costs about two claims an hour per instance, not sixty) (`Lease`, 1 min, extended while it runs; a dead instance's lease expires and another takes over; a lost lease cancels the run); the interval counts from the last start on the database's clock, so a deploy does not restart it; a run stopped by the shutdown is due at once for the next instance. `s.Local(name, interval, fn)`: on every instance, at start and every interval (memory reloads, queue pollers whose items are claimed with `SKIP LOCKED`). `tasks.Timeout(d)`, `tasks.Warn()` (failures logged as warnings, not to Sentry: external services), `s.RunNow(ctx, name)`; `defer s.Start(ctx)()` after the pool's deferred `Close` (the wait runs first: runs stopped by the shutdown are released while the pool is open). Each run: `metricsx.TaskDone`, a failure or a panic logged as an error. |
| `adminx` | The administration of a project: generic pages over the descriptions of its tables (`adminx.Table`: fields — text, textarea, int, float, bool, time, json, choice, fk (to a bigint or a uuid key), uuid, image; `Expr` computed read-only columns; `Toggle` switches of boolean columns in the list; `LinkSQL` the row's page on the site; filters, search, pages of 50 rows), the record with its form (errors 422, the database's refusals as messages), creation, deletion (the database cascades), the combobox of foreign keys, the project's `Actions` of a record or of the index (a button with typed `Fields` checked as the form's — text, number, choice, a foreign key's combobox; a `Done` message; `*adminx.Error` is shown on the page; `Reveal` in place of `Run`: a secret such as a new token returned by the action and shown once on the record's page, in the answer itself, never in a URL), `Related` tables listed on a record (its rows, a link to all of them and to a new one prefilled, optional delete buttons) and `Extra` parts of a record. The project's rules of a write (`Check`: `FieldErrors`, normalization), its texts of the database's refusals (`Constraints` by name, `InUse` for a delete), an `Updated` column. Russian by default; `Lang` (ru, en, kk) and `T` (the project's catalogs: titles, choices, actions, messages) for a multilingual project. The project gives `DB`, the tables, `Page` (its layout) and `ImageURL`, and mounts `Handler()` behind its own check of the administrators and its CSRF protection (every change is a POST). See "Administration" below. |
| `fixtures` | Dev data from backend-independent JSON (`fixtures/*.json` of the project, the same format and SQL as django_utils' `load_fixtures`): `{"tables": [{"table": "…", "rows": [{…}]}]}`, upserted by primary key in one transaction, sequences moved past the explicit ids. Register `"load_fixtures": fixtures.Command(openPool)`; the deploy module's `pc load_fixtures` runs it (refused without `FIXTURES_DEV=1`). |
| `fakex` | Fakes of the external services a project talks to, for its tests and its dev site (see BEST_PRACTICES.md "Fakes of external services"): `New(name)` — endpoints as ServeMux patterns, handlers one at a time under the fake's lock (`Do` for the tests), `Start(t)` on httptest (`URL`, `Client()`); the journal `Calls()` / `Count(pattern)` (also `GET /_fake/calls`, `POST /_fake/reset`), `Fail(pattern, times, status, body)`, a JSON 404 naming the fake for an unknown endpoint; `JSON`, `Error`, `ReadJSON`, `Page`; `OAuth` (authorize with PKCE, token, refresh, revoke, `Valid(r)` for the API's handlers, `Authorize(t, url)` instead of a browser; its RFC 8414 metadata at `/.well-known/oauth-authorization-server<prefix>`, `Dynamic` registration (RFC 7591, `Registered()`), `Resource` required of authorize and token (RFC 8707)); `Mux(base, fakes…)` for a project's dev-only `cmd/fakes` container. Standard library only. |
| `dbtest` | `Pool(t, migrations)`: a migrated database in a schema of its own per test (only `TEST_DATABASE_URL`, never the service's `DATABASE_*`: the dev data; skipped without it). A query without a name from the code under test fails the test (the tests' own queries in `_test.go` may go unnamed; `dbtest.AllowUnnamed = true` turns it off for a project not yet converted). |
| `greyid` | Sign-in with Grey ID: `Start` / `Finish` of the authorization code flow with PKCE, state and nonce; the ID token is verified with the provider's keys (RS256). `Account`: `Sub`, `Email`/`EmailVerified`, `Name`, `Username` (`preferred_username`: the optional public handle shared by the Grey projects, lowercase, may change), `Picture`. | The social API (`social.go`, the client's own id and secret): `ReportFollows` — the follows made in the project (in order, from a queue of the project's: `ErrSocial` when Grey ID fails), `Suggestions` — the user's friends (mutual follows) of other projects who use this one and whom the user does not follow here; Grey ID never befriends anyone itself. `AvatarURL(sub)` — the user's public avatar at Grey ID (`/avatars/<sub>`, 404: none), `AvatarOrigin()` for a CSP's img-src.
| `greyid/greyidtest` | A fake Grey ID for the projects' tests (signs tokens, serves JWKS); `Provider.Account` (with `Username`) is who signs in next. The social API: `Reported` (the follows reported), `Befriend` (friends of another project), `Use`, `Unknown`, `SocialDown`. |
| `telegram` | A thin client of the Telegram Bot API (no SDK, standard library only): `New(baseURL, token)` (`DefaultAPIURL`; `Enabled()` nil-safe), `GetMe`, `GetUpdates`, `SetWebhook` / `DeleteWebhook`, `SendMessage`, `SendPhoto`, `EditMessageText`, `EditMessageMedia` (an edit to the same content is no error), `Call` for any other method; chats by id or `@username` (`ChatID`), `LinkPreviewOptions` (`NoPreview`), parse modes. An answer with ok=false is an `*Error` (`Code`, `Description`, `RetryAfter` of a 429; `Unauthorized`, `TooManyRequests`, `NotModified`); the token, part of every URL, never appears in an error. `MaxText` / `MaxCaption`, `Len` and `Split` count UTF-16 code units as Telegram does; `SecretHeader` of a webhook's requests, `BotID(token)`. A project's formatting (Markdown to HTML) and its bot stay in the project. |
| `telegram/telegramtest` | The fake Bot API (`fakex`) of one bot (`Token`): the client's methods with the API's errors, `Send`/`Update` (a user's message for getUpdates or a webhook), the chats as the bot left them (`Chat(id)`, `Channel("@name")`, `Texts`), `MissingChats`, `TooManyRequests(n)` for `Fail`, `API()` a client of the fake. |
| `counters` | The visit counters of production (Yandex Metrica, Google Analytics): `FromEnv` (`YANDEX_METRICA_ID`, `GOOGLE_ANALYTICS_ID`), the script `JS` and its `Tag`, the hosts they need in the CSP (`ScriptSrc`, `ConnectSrc`, `ImgSrc`, `FrameSrcDirective`) — one list for every project. |
| `preview` | The tags of a page's preview, the card of a shared link in messengers and social networks: `preview.Page{Title, Description, URL, SiteName, Type, Image{URL, Alt, Width, Height, Type}, LargeCard, Locale, AltLocales}.Tags()` for `<head>` — Open Graph (`og:*`, the image's size and `secure_url`, `og:locale` as `ru_RU`: `Locale(lang)`) and Twitter Card (`summary`, `summary_large_image` for a wide picture or `LargeCard`), escaped, empty values left out. URLs absolute. |
| `pwa` | The site as an installable app: `pwa.New(Config)` — the manifest (`/manifest.webmanifest`, per language by `?lang=`), with `Worker` the service worker `/sw.js` (pages always from the network, offline a "no connection" page in the path's language; `Immutable` prefixes cache first, a new `Version` drops the cache; nothing else touched) and its script `/pwa.js`; `Register(mux)`, `Tags(lang)` for `<head>` (manifest, theme color, iOS's apple-* tags), `Paths` for `i18n.SkipPrefixes`. The project keeps its icons (192, 512, a maskable 512, an apple-touch 180). |
| `i18n` | Localization of the htmx pages: catalogs `messages/<lang>.json` in the frontends' next-intl format (nested keys, ICU `{arg}`, `plural`, `select`), the language of a request (cookie, then `Accept-Language`, then the default), template functions `t` / `thtml` / `lang` / `langs` / `lpath` / `pathIn` / `alternates` / `switches` / `langMenu` (the language menu with the flags: `MenuAssets`), a language switch or the language in the path (`PrefixMiddleware`), `Check` for the tests. |
| `apitoken` | Personal access tokens: `Create` (prefix + 32 random bytes, shown once), `List`, `Get` (one of the owner's), `Revoke`, `RevokeAll`, `Owner` (by SHA-256, records the use), `Require` middleware (bearer → `OwnerFrom(ctx)`, a JSON 401 with a hint). The table is the project's (schema in the package doc). With `Options.ScopeColumn` (e.g. `organization_id`) the tokens also belong to a scope: use `Scoped(scope)` (`ErrScopeRequired` otherwise), `Identify` returns owner and scope, `Require` adds `ScopeFrom(ctx)`. Personal access tokens are always limited — `Options.PermissionsColumn` (`permissions text[] NOT NULL DEFAULT '{}'`), `CreateWith(ctx, owner, name, Permissions{…})`: operation names and `Read` (every operation that changes nothing); there is no token of the full access (`Create` is for a store without the column: devices, bots), a row without permissions may do nothing; `Require` adds `PermissionsFrom(ctx)`, which apix and mcpx enforce, `Permits(ctx, name, read)` for a surface of the project's own. |
| `appauth` | The sign-in of a project's own native app (iOS): `New(pool, Options{Prefix, Scheme})` over apitoken's device tokens. `Connect(w, r, owner)` on the project's page `/app/connect?challenge=<S256>&device=<name>` (behind its own session: the user signs in as on any page, no consent screen) stores a one-time code and redirects to `<Scheme>://auth?code=…`; `TokenHandler(user)` exchanges `{code, verifier}` (once, PKCE S256, 5 min) for `{token, user}`; `Require` (bearer → `apitoken.OwnerFrom`, JSON 401), `LogoutHandler`, `Devices()` (List/Revoke for the user's page), `DeleteExpiredCodes` (a cleanup task). Tables `device_tokens`, `app_codes` of the project (schema in the package doc). The device flow (RFC 8628, a device without a keyboard: TV, console, a shell under a controller; `Options.VerificationURI`, `Scheme` may then be empty): `DeviceStartHandler` (`{device}` → `{device_code, user_code "KQ7M-3XHP", verification_uri, verification_uri_complete, expires_in, interval}`), the project's page behind its session calls `LookupDevice(owner, code)` (unknown codes counted per user: `CodeAttempts`) and on the user's POST `ApproveDevice` / `DenyDevice`; `DeviceTokenHandler` answers the polls (`authorization_pending`, `slow_down`, `access_denied`, `expired_token`, `invalid_grant`, then `{token, user}` once); `NormalizeUserCode` (case, dashes, Cyrillic look-alikes), `DeleteExpiredDeviceCodes`; table `device_codes` (device.go). |
| `blobx` | The files of a service in a bucket of S3 (DigitalOcean Spaces in production, the deploy module's shared MinIO in dev): `Store` — `Put(ctx, key, r, size, PutOptions{ContentType, CacheControl, ContentDisposition})` (size -1: a stream, uploaded in parts of `PartSize`), `Get` (an `Object`: `io.ReadSeekCloser` + `Info()`, so `http.ServeContent` answers ranges), `Stat`, `Delete` (a missing object is no error), `List(prefix)`; `ErrNotFound`, `Exists`. `ConfigFromEnv(bucketVar)` for a private bucket: the bucket variable (`S3_MEDIA_BUCKET`, `S3_PRIVATE_BUCKET`…) the deploy module sets from `deploy.json` `s3` (`"buckets": ["media"]`: `S3_MEDIA_BUCKET=<project>-media`), `S3_ENDPOINT_URL` (default `DefaultEndpoint`, Spaces ams3; dev: the deploy module's MinIO), the keys `S3_ACCESS_KEY_ID`, `S3_SECRET_KEY` (env.prod's only S3 lines, written by `pc spaces`), `S3_REGION` (default us-east-1), `S3_CREATE_BUCKET` (dev); `PublicConfigFromEnv(bucketVar)`: the same with `PublicACL` (public-read) on every Put, for a bucket whose objects browsers read at its URL — which bucket is public is the code's choice, never an env file's; `Open(ctx, cfg)` → `*S3` (path-style requests, `Presigner.PresignGet(key, ttl, PresignOptions)`: a URL reading the object without credentials, with the answer's Content-Disposition/Type), `NewMemory()` for the tests (`Keys(prefix)`, `Data(key)`, presigned URLs `https://blobx.memory/…`). `Attachment(name)`: the Content-Disposition of a download (RFC 6266). Its tests run against MinIO with `TEST_S3_ENDPOINT_URL`. |
| `imagex` | Uploaded images, decoded safely, and their previews: `Decode(ctx, data, Limits{MaxBytes, MaxPixels, Formats})` — JPEG, PNG, GIF, WebP (`ErrType`, `ErrInvalid`, `ErrTooLarge`: the size checked from the header before decoding, default `DefaultMaxPixels`), at most `Concurrency` decoded at once, turned upright by the EXIF orientation; `Image{Image, Format, Width, Height, Meta}` with `JPEG(side, quality)` and `Previews(sides, quality)` (re-encoded JPEG: no metadata, never the position or the camera of the original); `Probe` (the header only), `Fit`, `Flatten`, `Orient`, `EncodeJPEG`; `ReadMeta(data)` — the EXIF of a JPEG, PNG or WebP: `Meta{Orientation, TakenAt, TakenZone, Make, Model, Lens, Software, FNumber, ExposureTime, ISO, FocalLength, GPS{Lat, Lon, Altitude}}` (JSON tags for a project's `jsonb`), `Camera()`. Another format (AVIF) is the project's, encoded from `Fit(img.Image, side)`. |
| `feedbackx` | A service's users write to the team: the dialog of one field (`FromEnv(user, log)`: the shell's button with its own dialog, `GET`/`POST /feedback`), the client of the feedback service's API (`Client.Send` with the user's Grey ID `sub`, the integration's `FEEDBACK_TOKEN`); its fake `feedbackx/feedbacktest`. See "Feedback" below. |
| `apix` | A project's operations described once (`Op[In, Out]`: name, kind, description, optional API route, `Role`, `Do`) in a `Set` (`Authorize`, `Errors`, `HasRole`: the roles of the caller; `Role(role, ops...)`, `AvailableTo`): MCP tools through `mcpx`, the JSON API (`Register` on a ServeMux: input from path, query and body validated against the input's schema, `{"error", "message", "fields"}` errors, `Raw` routes for bytes) and its OpenAPI 3.1 description (`OpenAPI`, served at `/api/openapi.json`), all from the same Go types (`google/jsonschema-go`); `ParseTime`, `ParseDuration`, `Limit`; tests: `apix/apitest`. See "Operations" below. |
| `tokenpage` | The tokens page of every project (personal access tokens of `apitoken` for MCP and the API): `Page{Name, MCPURL, APIURL, Intro, Caller, Render, Extra, Base, Path, Lang, T, Date}`, `Routes(mux, "/tokens", requireUser)` (`Path`: the page in the request's language on a site with the language in the path — `i18n.FromContext(r.Context()).Path`; `ShowStatus` for a form of the project's own in `Extra`) — the list (each token's name, how much it may: "3 operations", its dates; a New token button), the form on a page of its own (`/tokens/new`, posting to `/tokens`), a token's page (`/tokens/{id}`: its permissions by section — every reading operation as one line, names no operation has any more apart — and Revoke; another's: 404), the new token shown once on its page with the `claude mcp remove …; claude mcp add …` command (a new token replaces the connection of that name); drawn in the project's layout with the service design system's components; texts in ru, en, es, kk (another language: English); revoking asks through `hx-confirm` (htmx, or `shell.js` without it). `Ops` (the project's `apix.Set`, required) and a store with permissions: a token gets only the operations ticked one by one, of `Ops` and `More` (`[]Permission`: the project's own surfaces, e.g. `/v1`), listed by their sections — the form only helps to tick them (`form.js` at `/tokens/form.js`: a section's box ticks all of it, buttons tick every reading operation, all or none), never a permission of a kind (`apitoken.Read`: tokens made before keep it) (every operation declares its `Group`: the page panics at `Routes` on one without); only those of the user's roles (`apix.Op.Role` with `Set.HasRole`, `Permission.Role`): a token never gets more than its owner may do; no full access. |
| `mcpx` | The MCP endpoint: `Handler` (Streamable HTTP, stateless, bearer token of `apitoken`, a server per request with the tools bound to the token's owner; `Set`: an `apix.Set`'s operations as the tools); its requests have no server read/write deadlines (a `subscriptions/listen` stream lasts as long as the client listens, `httpx.Serve`'s 30 s would cut it), annotations `ReadOnly` / `Change` / `Add` / `Destructive`, `ClaudeCommand` for the tokens page; `ScopedTools` instead of `Tools` gets the token's scope too; a limited token (`apitoken.Permissions`) lists and calls only the operations of `Set` it allows (hand-registered `Tools` are not filtered); tests: `mcpx/mcptest`. Its dependency: the MCP SDK. |
| `mcpx/mcpclient` | A client of other MCP servers (Streamable HTTP), the tools a project's users connect: `New(Options{Name, Version, Guard, Timeout, MaxResponse})`, `ListTools(ctx, Server{URL, Token})` (at most `MaxTools`; name, title, description, input schema, read-only/destructive hints), `CallTool(ctx, server, name, args)` → `Result{Text, IsError}` (text content; other content named in brackets); a connection per operation (initialize, request, close: any instance serves any call); `*UnauthorizedError` (401/403 with the challenge: `resource_metadata`, `scope`, `error`; `ParseChallenge`), `ErrTooLarge`; the token sent only to the server's origin (never to a redirect elsewhere). `Guard{AllowHTTP, Allow}`: https only (http for a dev site), the dialed address checked after DNS on every connection and redirect (`Allow`, default `Public`: no private, loopback, link-local, CGNAT, documentation or other non-global ranges), `CheckURL`; `ErrRefused`. OAuth of the MCP authorization in steps a web server runs across requests (nothing kept in memory: the project stores what each step returns): `Discover(ctx, url)` (a 401 without a token → RFC 9728 protected resource metadata from the challenge or the well-known URLs → RFC 8414 / OpenID metadata of the issuer; PKCE S256 required, `ErrNoPKCE`; every endpoint through the Guard; no resource metadata: the server's origin; `ErrNoAuth` for a server taking requests without a token) → `Metadata{Resource, Scope, Server}`, `Register(ctx, meta, name, redirectURI)` (RFC 7591: a public client when the token endpoint takes `none`) or an administrator's `ClientInfo{ID, Secret, AuthMethod}`, `Authorize(meta, client, redirectURI)` → `Authorization{URL, State, Verifier}` (S256, `resource` of RFC 8707, the scope), `CallbackCode(query, state)` (`ErrState`; a declined authorization an `*OAuthError`), `Exchange`, `Refresh` (`ErrInvalidGrant`: authorize again; the old refresh token kept when none is returned) → `Token{AccessToken, RefreshToken, Expiry, Scope}` (`Expired(now, leeway)`). Metrics `mcp_client_requests_total{method, result}`, `mcp_client_request_duration_seconds{method}`. Its dependency: the MCP SDK. |
| `mcpx/mcpclient/mcpclienttest` | The fake MCP server (`fakex`) of the tests of `mcpclient`'s users: `New()` (no authorization, the tool `Echo`), `NewBearer(tokens…)`, `NewOAuth()` (`fakex.OAuth` at `/oauth` with dynamic registration, the 401's `resource_metadata`, the protected resource metadata, the resource checked); `Tools` (`Tool{Name, Description, Schema, ReadOnly, Result}`), the journal `ToolCalls` (name, arguments, the token used), `Scope` of the challenge, `NoResourceMetadata` (the older revision); `Endpoint()`. |
| `httpx` | `CSP`: the Content-Security-Policy of every project's pages — one strict base (own scripts, styles, connections and fonts, images of its own and `data:`, no framing, no plugins, forms to itself, no `<base>`) and the project's additions per directive (`Script`, `Style`, `Img`, `Connect`, `Font`, `Media`, `Worker`, `Frame`, `FrameAncestors`, `FormAction`; `'none'` closes a directive, `Frameable` leaves `frame-ancestors` out), merged with the counters' (`counters.Config.CSP()`) by `With`, `String()` for the header; `SecurityHeaders` (with `SENTRY_DSN` the CSP reports its violations to the service's Sentry project: `report-uri`/`report-to` of `CSPReportURL`, the security endpoint of the DSN with the environment and the release — a page that sets its CSP itself uses `SetCSP(h, csp)`), `LogRequests`, `Recover`, `ValidUTF8` (400 for a path or query that is not UTF-8: such bytes never reach the handlers and Postgres), `Chain`, `Serve` (graceful), `LocalPath` (no open redirect), `ClientIP`, `IsHTMX`, `WantsHTML`, `WriteJSON` / `JSONError` (`{"error", "message"}`: the answers of APIs to apps); `ErrorPages`: the project's error page for every plain-text error, `HTMXErrors` / `HTMXErrorText`: errors of htmx requests shown to the user (see below); `Combobox` (the script `combobox.js`) / `OptionsQuery` / `WriteOptions`: a field whose options the server finds as the user types (see below); `Dialog` (the script `dialog.js`) / `InDialog` / `DialogDone`: a form in a modal dialog over the page, the same URL a page of its own without htmx (see below); `Confirm` (the script `confirm.js`, mounted by `ShellRoutes`): the confirmation of `data-confirm` forms and `hx-confirm` in a modal dialog instead of the browser's `confirm()` (see below); `ShellCSS` / `ShellJS`: the navigation shell of the projects' pages (shell.js includes dialog.js: every page of the shell has the modal dialog), `Project` / `ParseProjects` / `DefaultProjects`: its "services" dialog (see below), whose icons are embedded here (`assets/projects/<host>.svg`, a new project adds its favicon there; `ProjectIcon(host)`, `default.svg` otherwise) and served from the page's own origin, so `img-src 'self'` shows them; `ShellRoutes(mux)` mounts shell.css, shell.js and the icons (`ProjectIconsPrefix`). |
| `design_systems` | The looks of the pages (see `design_systems/README.md`): package `designsystem` — a `System` of stylesheets served as one versioned bundle at `/static/ds/<name>/<name>.css` with its files (a gallery, fonts), `Tags()` for `<head>`, the `Contract` (the tokens go_utils' shell, adminx and the combobox read: `--bg` `--surface` `--text` `--muted` `--border` `--accent` `--accent-text` `--danger` `--success`) and `Check` (every system's test); shared systems in its subdirectories — `service` (money, mail, metrics, todo, feedback: tokens light and dark, base, components, `gallery.html`, `CheckBrand` for a project's `--brand`). A project with a look of its own builds its `System` the same way. |

How the projects are made — their pages (forms and the like) and the fakes of external services in their tests: [BEST_PRACTICES.md](BEST_PRACTICES.md).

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
// acc.Username: the user's Grey handle or "" (key users by acc.Sub: the handle may change)
```

## Localization (`i18n`)

```
go_backend/internal/web/messages/en.json   {"Login": {"title": "Sign in", "signInTo": "Sign in to {name}"},
                                            "Events": {"count": "{n, plural, one {# event} other {# events}}"}}
go_backend/internal/web/messages/ru.json   {"Login": {"title": "Вход", "signInTo": "Вход в {name}"},
                                            "Events": {"count": "{n, plural, one {# событие} few {# события} many {# событий} other {# события}}"}}
```

```go
//go:embed messages/*.json
var messagesFS embed.FS

sub, _ := fs.Sub(messagesFS, "messages")
bundle, err := i18n.Load(i18n.Options{Default: "en"}, sub)   // shared catalogs first, the project's last
cookie := i18n.Cookie{Name: "lang", Secure: cfg.SecureCookies()}

// templates: parsed once per language with its functions
pages, err := i18n.PerLang(bundle, func(l *i18n.Localizer) (*template.Template, error) {
	return template.New("page").Funcs(funcs).Funcs(l.Funcs()).ParseFS(templatesFS, "templates/layout.html", "templates/page.html")
})
// render: pages[i18n.FromContext(r.Context()).Lang()]

// routes (browser group, behind http.CrossOriginProtection)
r.Use(bundle.Middleware(cookie))          // Content-Language, Vary; i18n.T(r.Context(), "Errors.notFound")
r.Post("/lang", bundle.SwitchHandler(cookie).ServeHTTP)
```

```html
<html lang="{{lang}}">
<h1>{{t "Login.signInTo" "name" .App.Name}}</h1>
<p>{{t "Events.count" "n" (len .Events)}}</p>
<p>{{thtml "Login.consent"}}</p>   <!-- the message is trusted HTML, the arguments are escaped -->
<form method="post" action="/lang"><input type="hidden" name="next" value="{{.Path}}">
  <select name="lang" hx-post="/lang" hx-trigger="change" hx-include="closest form">
    {{range langs}}<option value="{{.Code}}" {{if eq .Code lang}}selected{{end}}>{{.Name}}</option>{{end}}
  </select></form>
```

The switch sets the cookie and redirects to `next` (htmx: `HX-Redirect`, a full reload); an empty
`lang` removes the cookie (the browser's language again). In the tests: `bundle.Check()` (missing
and extra keys, other arguments, plural categories of the language) and
`Options.OnMissing: func(lang, key string) { t.Errorf(…) }` while rendering the pages.

**The language in the path** (a site moved from a next-intl frontend with `localePrefix:
'as-needed'` keeps its URLs): `PrefixMiddleware` instead of `Middleware`. The default language has
no prefix (`/topics/x`), the others theirs (`/ru/topics/x`); the prefix is stripped before the
routes (one route per page), `/en/x` redirects to `/x` (301, not stored by the browser), and with
`Detect` a path without a prefix redirects to the language chosen explicitly — the cookie (307;
GET/HEAD only). `Accept-Language` never redirects: `/x` is the default language's page for every
first visit and for the crawlers (which send `Accept-Language` too: Yandex's `ru` would never see the
default pages); `bundle.Suggest(r, cookie, lang)` names the browser's language for a hint "this
page is in Russian" (link `SwitchPath`; the page adds `Vary: Accept-Language`). The page's
language is remembered in the cookie (next-intl's `NEXT_LOCALE`). `Skip` paths (static files,
sign-in, API) are left as they are.

```go
handler := bundle.PrefixMiddleware(i18n.Prefixes{
	Cookie: i18n.Cookie{Name: "NEXT_LOCALE", Secure: true},
	Detect: true,
	Skip:   i18n.SkipPrefixes("/static/", "/health", "/login", "/complete", "/logout"),
})(mux)
```

```html
<a href="{{lpath "/topics/x"}}">…</a>          <!-- /topics/x in English, /ru/topics/x in Russian -->
<link rel="canonical" href="{{$.Origin}}{{lpath .Path}}">
{{range alternates .Path}}<link rel="alternate" hreflang="{{.Lang}}" href="{{$.Origin}}{{.Path}}">{{end}}
<!-- the switch: the menu with the flags (below), or switches by hand; never alternates / pathIn -->
{{langMenu .Path (t "Layout.language")}}
{{range switches .Path}}<a href="{{.URL}}" hreflang="{{.Code}}" lang="{{.Code}}"{{if .Current}} aria-current="true"{{end}}>{{.Name}}</a>{{end}}
```

The language menu (`Localizer.Menu`, the template function `langMenu`): a button with the flag and
the code of the page's language opening the list of the languages, each with its flag and its name,
the current one checked; closed by a click outside and Escape; `"up"` as the last argument opens it
upwards (the bottom of a sidebar). Its files are `i18n.MenuAssets`; its colours come from the page's
tokens (`--surface`, `--text`, `--muted`, `--border`, `--accent`; `--paper`, `--line`, `--primary` of
the older stylesheets), so it fits a design system and a project's own look alike:

```go
mux.Handle("GET "+i18n.MenuAssetsPrefix, i18n.MenuAssets)   // /static/i18n/: lang-menu.css, lang-menu.js, flags/*.svg
```
```html
<link rel="stylesheet" href="/static/i18n/lang-menu.css">   <!-- before the page's stylesheet -->
<script src="/static/i18n/lang-menu.js" defer></script>
```

The switch's links always carry the language's prefix, the default one's too (`/en/x`): the prefix
remembers the choice, then the default language's prefix redirects to `/x`. A canonical `/x` would
not do: with `Detect` it follows the remembered language, so a visitor who once chose Russian could
never come back to English. `pathIn` (`Path`) is for hreflang and sitemaps only.

`Split`, `Path`, `SwitchPath`, `Alternates` do the same in Go (sitemaps, redirects).

## Error pages (`httpx.ErrorPages`)

Every plain-text error response inside it becomes the project's page: `http.Error`,
`http.NotFound`, the 404 / 405 of the router (http.ServeMux or chi alike, the `Allow` header kept),
the 500 of `Recover`. JSON errors, HTML pages and statuses below 400 pass unchanged. The page gets
the status and the handler's text (`""` for the stock texts like "404 page not found"); it returns
false to keep the plain answer, e.g. for API callers:

```go
func (s *Server) errorPage(w http.ResponseWriter, r *http.Request, status int, msg string) bool {
	if !httpx.WantsHTML(r) {   // text/html in Accept, or htmx
		return false
	}
	s.render(w, r, status, "error", …)   // title by status (i18n), msg as the detail
	return true
}

// inside the middleware the page needs (language, session), Recover inside it:
r.Use(bundle.Middleware(cookie), httpx.ErrorPages(s.errorPage), httpx.Recover(log))
```

So handlers just call `http.Error(w, i18n.T(ctx, "Errors.x"), status)` or `http.NotFound`.
### Errors of htmx requests

htmx does not swap 4xx/5xx responses: without help the user sees nothing. `httpx.HTMXErrors`
serves a small script (no texts of its own) that shows them in the page's element `#htmx-error`:
the text of a `text/plain` error response, else its `data-error`; `data-network` when the server
cannot be reached. The ErrorPage answers htmx with that text:

```go
r.Get("/static/htmx-errors.js", httpx.HTMXErrors.ServeHTTP)   // ETag, revalidated

// in the ErrorPage, before rendering the page:
if httpx.IsHTMX(r) {
	httpx.HTMXErrorText(w, status, title+". "+msg)
	return true
}
```

```html
<script src="/static/htmx-errors.js" defer></script>   <!-- after htmx -->
<div id="htmx-error" class="htmx-error" role="alert" hidden data-error="{{t "Errors.request"}}" data-network="{{t "Errors.network"}}">
  <span data-text></span> <button type="button" data-close aria-label="{{t "Errors.close"}}">×</button>
</div>
```

The style of `.htmx-error` is the project's (a fixed toast at the bottom, `[hidden] { display: none }`).

With chi, register no wildcard route of one method (`r.Options("/*", …)` for CORS): every unknown
path would then be a 405 instead of a 404.

## Operations: MCP, JSON API and OpenAPI (`apix`, `mcpx`, `apitoken`)

A project describes each thing an agent or a client may do **once**, as an `apix.Op` with typed
input and output; the same operation is an MCP tool (`mcpx`) and, when the project has an API, a
route of its JSON API with an OpenAPI 3.1 description generated from the same Go types. Never a
hand-written tool, handler or spec next to it.

```go
// ops.go of the project: one constructor gathers the operations and their dependencies
func Ops(st *store.Store) *apix.Set {
	listAccounts := apix.Op[ListAccountsIn, ListAccountsOut]{
		Name: "list_accounts", Kind: apix.Read, Description: "…",
		Path: "/api/accounts", // only in a project with an API; GET for Read, POST otherwise (Method overrides)
		Do: func(ctx context.Context, in ListAccountsIn) (ListAccountsOut, error) {
			return list(ctx, st, apix.Owner(ctx), apix.Limit(in.Limit, 100, 500))
		},
	}
	return &apix.Set{
		Ops:       []apix.Operation{listAccounts /* … */},
		Authorize: func(ctx context.Context) (context.Context, error) { … }, // the caller still may act
		Errors:    func(err error) *apix.Error { … },                         // store.ErrNotFound → apix.NotFound(…)
	}
}

// outside the CSRF protection and ErrorPages (no cookies; the SDK checks origins itself)
root.Handle("/mcp", mcpx.Handler(mcpx.Options{
	Name: "money", Version: version, Instructions: "…how the tools fit together…",
	Tokens: tokens, Hint: "create one at " + publicURL + "/tokens", Log: log, Set: set,
}))
// a project with an API: the routes, the JSON 404 of /api/ and /api/openapi.json
set.Register(apiMux, apix.HTTP{Auth: apix.Tokens(tokens), Hint: …, Prefix: "/api/", Info: apix.Info{Title: "money", Version: version}, Log: log})
```

The conventions, the same in every project:
- An operation's input and output are structs with json tags (snake_case); a field without
  `omitempty`/`omitzero` is required; `jsonschema:"…"` describes it. The input is validated against
  its schema before `Do` (unknown fields, types, required ones): `400 invalid_request`.
- `Kind` is required: `Read`, `Add`, `Change`, `Destructive` (the tool's annotations, the default method).
- The caller is in the context: `apix.Owner(ctx)` (the token's or the session's owner), `apix.Scope(ctx)`
  (the token's scope: the organization); `Set.Authorize` runs before every call of either surface (the
  role re-read; put what the operations need into the context); `apix.Request(ctx)` is the HTTP request
  of an API call.
- Errors: `apix.NotFound`, `Invalid` / `InvalidField` (422), `BadRequest` (400), `Forbidden`, `Conflict`,
  `TooManyRequests`, `Unavailable`, `NewError`; the project's own mapped once in `Set.Errors`. The API
  answers `{"error": code, "message", "fields"}` (`apix.WriteError`; the same shape as `httpx.JSONError`
  and `apitoken.Require`), a tool returns the message. Any other error is internal: logged, `500 internal`
  in the API (its text is not shown), its text to the agent.
- Lists: `limit` (`apix.Limit(n, default, max)`) and an opaque `cursor` in, `next_cursor` out (empty on the
  last page). Times: RFC3339 out; in, `apix.ParseTime` (RFC3339, a date, unix seconds, `-1h`) and
  `apix.ParseDuration` (`30s`, `2d`, `1w`).
- A type the schema cannot be inferred for (recursive, an interface, its own marshalling): `apix.SchemaFor[T](schema)`.
- `apix.HTTP`: `Realm` of the 401's `WWW-Authenticate`; `Cookie` (the session cookie's name) and `CookieOnly`
  describe a cookie API in the OpenAPI document (no bearer scheme and no challenge with `CookieOnly`).
- Non-JSON routes (a file's bytes): `apix.Raw` (authenticated, authorized and described like an Op; its
  handler writes the answer and returns an error); never an MCP tool.
- Bearer-only API routes go outside `http.CrossOriginProtection`; an API that accepts the session's
  cookie (`apix.Either(apix.Tokens(tokens), sessionAuth)`) stays inside it.

The tokens: a user issues a personal token on the project's tokens page — `tokenpage`, the same page
in every project (never a page of the project's own) — and an agent or a script acts as that user with
it. The project keeps the table (its migration, the foreign key to its users):

```go
tokens := apitoken.New(pool, apitoken.Options{Prefix: "money_"})   // table api_tokens, owner user_id
secret, tok, err := tokens.Create(ctx, userID, r.PostFormValue("name"))   // ErrNameRequired / ErrNameTooLong
// show secret once, with mcpx.ClaudeCommand("money", publicURL+"/mcp", secret)
```

Every token is limited: an agent gets a token of only what it needs — the knowledge base read only, a
triage agent the requests and their triage mark and nothing else; there is no token of the owner's full
access. The project has the column and gives the tokens page its operations; the migration that adds
the column gives the tokens issued before it every operation of then (they keep working, but get no new
operation later):

```sql
ALTER TABLE api_tokens ADD COLUMN permissions text[] NOT NULL DEFAULT '{}';
UPDATE api_tokens SET permissions = ARRAY['read', 'create_task', 'update_task'];  -- every operation of then
```

```go
tokens := apitoken.New(pool, apitoken.Options{Prefix: "kb_", PermissionsColumn: "permissions"})
page := &tokenpage.Page{…, Ops: set} // the form: full / read only / chosen operations
```

Every operation declares its section — `apix.Op.Group` / `apix.Raw.Group`, or a list wrapped in
`apix.Group("Счета", listAccounts, getAccount)` — the tokens page lists the permissions by it (in the
order declared; a group is text or a catalog key, through `Page.T`) and the OpenAPI description tags
the operations with it. The tokens page refuses an operation without a group.

**A token is given only what its owner may do.** An operation of a role (site administrators,
managers of an organization, a granted tool) declares it — `apix.Op.Role` / `apix.Raw.Role`, or
`apix.Role("admin", ops...)` — and the set says who has it: `Set.HasRole(ctx, role)`, with the
context `Authorize` returned (the user it put there). Then the tokens page offers the operation
only to a user who has the role (and `Create` drops it from a form of anyone else), mcpx lists its
tool only to such an owner, and a call of anyone else is refused (403 `forbidden`, after
`Authorize`: an owner who lost the role keeps the token but not the operation). A `More`
permission of a role names it in `tokenpage.Permission.Role` (checked by `Ops.HasRole`; the
project's own surface checks the role itself). `Set.AvailableTo(ctx, owner, scope)` is the same
question for another surface. Never check a role only inside an operation's `Do`: the page would
offer the operation to everyone.

```go
set := &apix.Set{
	Ops: append(userOps, apix.Role("admin", apix.Group("Администрирование", listUsers, setAdmin)...)...),
	Authorize: func(ctx context.Context) (context.Context, error) { … apix.WithValue(ctx, &tools{user: u}) … },
	HasRole: func(ctx context.Context, role string) bool {
		t, _ := apix.Value[*tools](ctx)
		return t != nil && role == "admin" && t.user.IsAdmin
	},
}
```

A permission is an operation's name (its tool, its API route) or `apitoken.Read` (every `apix.Read`
operation); a token without any may do nothing. A limit only narrows what the owner may do: the
operations check the owner's rights as before. `Set.Run` refuses an operation the token does
not allow (403 `forbidden`, before `Authorize`), the API's routes the same (`apix.Tokens` records the
token's permissions with `apix.Restrict(r, perms)`; a project's own `Authenticator` may too), mcpx does
not list its tool. A session's caller is never limited, nor a token of a store without the column
(another kind of credential: a device's, a bot's). A surface outside apix (Agent Platform's `/v1`)
checks `apitoken.Permits(ctx, "chat_completions", false)` and offers the permission on the tokens page
(`Page.More`).

Tests: `mcpx/mcptest` (`Connect`, `Refused`, `Tools`, `Call`, `CallError`) connects like an agent, with two
owners: neither sees the other's data; `apix/apitest` (`Do`, `Fail`) calls the API.

## Secrets: one `SECRET_KEY` per service

A service keeps **one** secret of its own in `environment/env.prod` (and `env.dev`, a different value):
`SECRET_KEY`, at least 32 bytes, made with `openssl rand -base64 48`, never committed. Every use takes
a key **derived** from it for a purpose — never the secret itself, never a separate `*_KEY` variable per
feature:

```go
key, err := secretkey.FromEnv() // ErrMissing / ErrShort
box, err := key.Box("money bank tokens")      // encrypting at rest
sealed := box.Seal(token, []byte(userID))     // bytea column
token, err := box.Open(sealed, []byte(userID))
mac := key.Derive("money cookie signatures", 32) // HMAC, other keys
```

- The purpose is `"<project> <what>"`, fixed forever: it is part of the key. Changing the purpose or
  `SECRET_KEY` makes everything sealed before unreadable (tokens must be connected again, cookies
  signed again) — say so in the env example next to the variable.
- Additional data binds a sealed value to its row's owner (the user's or organization's id): a value
  copied into another row does not open.
- What a key is derived for is independent of the rest: a leaked derived key reveals neither the
  secret nor the other keys. A leaked `SECRET_KEY` means a new one and everything it protects redone.
- A feature that needs the key only when configured (an optional integration) checks it at start-up
  and refuses its own configuration without it, instead of failing on first use.
- Other services' credentials (OAuth client secrets, S3 keys, API tokens) stay variables of their own:
  they are not ours to derive.

The derivation is HKDF-SHA256 with no salt and the purpose as the info, and `Box` stores nonce ‖
AES-256-GCM — the format secstore's TOTP secrets were sealed in, so they open with
`key.Box("secstore two-factor secrets")`.

## Browser subscriptions (`busx`)

Pages subscribe to the project's bus channels through the balancer itself (no centrifugo): a WebSocket at
`wss://<the site>/_bus`, same origin as the pages, so the project's cookies go along. Services publish as
before (`client.Publish(ctx, "money.accounts.42", payload)`; Django: `POST http://proxy:7070/publish`),
and every subscriber of the channel gets it, services and browsers. At most once, nothing stored: a page
re-fetches what it shows after every (re)connect.

deploy.json:

```json
"bus": {
  "enabled": true,
  "browser": {
    "path": "/_bus",
    "public": ["main_page", "game.*"],
    "auth": "/api/bus/auth"
  }
}
```

`path` defaults to `/_bus`; `public` patterns (an exact name or `prefix.*`, relative to the project's
namespace) are allowed to anyone; any other channel is checked by `GET <auth>?channel=<name>` sent by the
balancer to the backend with the browser's cookies (and `X-Bus-Auth: 1`) on every subscribe: 2xx allows,
401/403/404 refuse, anything else is "try later". Channel names: dot-separated segments of `[a-z0-9_-]`,
at most 200 bytes (`busx.ValidChannel`), full names (`money.accounts.42`), never secrets.

The backend's check — `allow` reads the session and must have no side effects:

```go
mux.Handle("/api/bus/auth", busx.AuthHandler(func(r *http.Request, channel string) bool {
	user := userFrom(r.Context())
	id, ok := strings.CutPrefix(channel, "money.accounts.")
	return ok && user != nil && store.OwnsAccount(r.Context(), user.ID, id)
})) // 204 allowed, 403 not, 400 a bad name, 405 not GET
```

A check that can fail (its database) is `busx.AuthCheckHandler(func(r, channel) (bool, error))`: an
error answers 503, which the browser gets as `unavailable` and retries, never as a final `forbidden`.

The page — `busx.BrowserScript` serves `bus.js` (`window.GreyBus`, no dependencies, no inline code):

```go
mux.Handle("GET /static/bus.js", busx.BrowserScript)
```

```html
<script src="/static/bus.js" defer></script>
```

```js
const bus = new GreyBus('/_bus');                 // connects on the first subscribe
const sub = bus.subscribe('money.accounts.42', data => refresh(data), {
  onError: (code, message) => …,  // forbidden | invalid | limit: dropped; unavailable: retried
  onReady: () => …,               // active (after every (re)subscribe)
});
bus.onConnect(() => resync());    // after every (re)connect, once the subscriptions are answered
sub.unsubscribe(); bus.close();
```

Subscribers of one channel share one subscription; reconnects pause 1 s doubling to 30 s with jitter
(30 s after a protocol violation, close code 4002) and subscribe every channel again. The client's tests:
`node --test busx/bus_test.mjs` (a fake WebSocket; `go test ./busx` runs them when node is installed).

## Administration (`adminx`)

```go
admin := &adminx.Admin{
	DB: pool, Base: "/admin", Page: s.adminPage, ImageURL: s.mediaURL, Log: log,
	Tables: []adminx.Table{{
		Name: "guesses", Title: "Догадка", Plural: "Догадки", Group: "Игра", Key: "id", TitleSQL: "phrase",
		LinkSQL: `'/guess/' || id`,
		Fields: []adminx.Field{
			{Name: "phrase", Title: "Догадка", Type: adminx.Text},
			{Name: "shown", Title: "В галерее", Type: adminx.Bool, Toggle: true},
			{Name: "picture", Title: "Рисунок", Type: adminx.Image, Expr: "(SELECT thumbnail FROM pictures p WHERE p.id = picture_id)"},
		},
		List: []string{"picture", "phrase", "shown"}, Search: []string{"phrase"}, Filters: []string{"shown"},
		Actions: []adminx.Action{{Name: "move", Title: "Перенести", Confirm: "Точно?", Done: "Перенесено.",
			Fields: []adminx.Field{{Name: "game", Title: "Игра", Type: adminx.FK, Ref: "games"}},
			Run: func(ctx context.Context, key string, in adminx.Input) error { return move(ctx, key, in.Int("game")) }}},
		Related: []adminx.Related{{Table: "likes", Column: "guess_id", Title: "Лайки", Delete: true}},
	}},
	Actions: []adminx.Action{{Name: "reindex", Title: "Переиндексировать", Run: reindex}}, // the index's buttons
}
h := s.requireAdmin(admin.Handler()) // the project's check: administrators only
mux.Handle("/admin", h)
mux.Handle("/admin/", h)
```

`Page(w, r, adminx.Page{Status, Title, Body})` renders `Body` (it links `/admin/admin.css` and its scripts) in the
project's layout. Paths: `/admin` (the index: the groups, the counts, `Links`), `/admin/<table>/` (the list),
`/admin/<table>/new`, `/admin/<table>/<key>/` (the record; POST saves), `…/delete`, `…/toggle/<field>`,
`…/action/<name>`, `/admin/<table>/options` (the combobox); the index's actions post to `/admin` (`action=<name>`).
Its forms ask with `data-adminx-confirm` (its own script), so a project's `data-confirm` handler never asks twice.
Colors: the project's `--text`, `--muted`, `--border`, `--surface`, `--accent`, `--danger`, `--success`; a palette of other
names sets `--adminx-text`, `--adminx-muted`, `--adminx-line`, `--adminx-paper`, `--adminx-accent`, `--adminx-danger` on `.adminx`.
A multilingual project gives `Lang` (the request's language of the package's texts: ru, en, kk) and `T` (its catalogs: the
titles, choices, actions, links and messages of its descriptions are keys). A project whose mux has `/{x}/…` patterns serves
`/admin` and `/admin/` before that mux (Go's mux finds `/admin/…` and `/{x}/literal` in conflict). The URLs keep their trailing slash: a project that
redirects such URLs must leave `/admin/` alone. Every identifier of the SQL comes from the descriptions; the queries
are named `admin.<action>`.

## Changing it

Work on a project and this module together with a local `go.work` (never committed):

```bash
cd <project>/go_backend && go work init . ../../go_utils
```

Then commit and push here, tag (`git tag v0.1.1 && git push --tags`), and update the projects:
`go get github.com/grey0ne/go_utils@v0.1.1` (dependabot proposes it too). Tags are immutable:
never move or reuse one.

Tests: `go test ./...`; the database tests (`TEST_DATABASE_URL`, skipped without it) use the test
database of the shared dev Postgres like every project (deploy README: Tests). go_utils has none of
its own: borrow a project's (`dbtest` works in a schema of its own per test):

```bash
TEST_DATABASE_URL=$(cd ../money && pc testdb) go test ./...
```

## Combobox: options from the server as the user types

For choices too many for a `<select>` (merchants, contacts…). `httpx.Combobox` serves `combobox.js` (no
dependencies, WAI-ARIA combobox + listbox, delegated events: works on pages htmx swaps in, no texts of its
own). The page gives the markup and the style; the form sends the hidden input:

```html
<script src="/static/combobox.js" defer></script>   <!-- mux.Handle("GET /static/combobox.js", httpx.Combobox) -->

<span class="combobox" data-combobox data-url="/things/options" data-empty="Nothing found">
  <input type="hidden" name="thing" value="{{.ThingID}}">
  <input type="text" role="combobox" value="{{.ThingName}}" placeholder="Any" aria-label="Thing">
  <ul role="listbox" hidden></ul>
</span>
```

```go
func (s *Server) handleThingOptions(w http.ResponseWriter, r *http.Request) {
	things, err := s.store.SearchThings(r.Context(), userFrom(r.Context()).ID, httpx.OptionsQuery(r), 20)
	…
	opts := []httpx.Option{}
	for _, t := range things {
		opts = append(opts, httpx.Option{Value: t.ID, Label: t.Name, Hint: strconv.Itoa(t.Count)})
	}
	httpx.WriteOptions(w, opts) // {"options": [{"value", "label", "hint"}]}
}
```

Focus shows the first options (`q=`), typing asks again after `data-delay` ms (default 200; the previous
request is aborted). Arrows and Enter or the mouse choose: the hidden input gets the value and a bubbling
`change` (an htmx form with `hx-trigger="change"` reloads); Enter never submits a half-typed text; Escape or
leaving the field restores the chosen label; leaving it empty chooses `""`. Style hooks: the root gets
`is-loading` during a request, the active option `aria-selected="true"`, its hint is a `<small>`, the
"nothing found" line has the class `combobox-empty`. Labels are inserted as text, never HTML.

## Confirm: a question before an action

Everything that asks before it acts (a deletion, a new token, an irreversible action) asks in a
modal dialog of the design system, never with the browser's `confirm()`. `httpx.Confirm`
(`/static/confirm.js`, mounted by `ShellRoutes`) is loaded by every page; adminx serves the same
script as its `admin.js`; loaded twice (htmx runs a swapped page's scripts again) it listens once.

```html
<script src="/static/confirm.js" defer></script>

<form method="post" action="/things/1/delete" data-confirm="Delete the thing?">
  <button class="button danger">Delete</button></form>
<button hx-delete="/things/1" hx-confirm="Delete the thing?" class="link danger">Delete</button>
```

The form is sent after "confirm" as it would have been (htmx, a boosted form, a plain post, the
same submit button). An `hx-confirm` on a form htmx does not send (no `hx-boost`, no `hx-post`:
tokenpage's revoke on a page without htmx) asks in the dialog too; shell.js asks it with
`confirm()` only on a page without confirm.js. The confirm button is `.danger` when the element, its submit button or the
form's first button is (or with `data-confirm-danger`), and a dangerous question focuses "cancel".
The buttons' texts: `data-confirm-ok` / `data-confirm-cancel`, else by the page's `lang` (ru, en,
kk). Escape, "cancel" and the backdrop decline. A script asks with `window.greyConfirm(message,
{danger, ok, cancel})` (a Promise of true or false). A page's own older `data-confirm` listener
with `confirm()` is not called (the script takes the question off while the form is sent): remove
it when the project moves to this script.

## Dialog: a form over the page

A new record's form or an edit opens in a modal dialog over the list it belongs to (BEST_PRACTICES:
Forms), never as a form always open below the list or inline in its rows. `httpx.Dialog` serves the
script (no texts of its own), the service design system styles `.dialog`; one empty dialog in the
layout, the openers load into it with htmx. A page of the navigation shell has the script already
(`httpx.ShellJS` includes it; loaded twice it runs once); another page mounts it:

```go
mux.Handle("GET /static/dialog.js", httpx.Dialog)
```
```html
<script src="/static/dialog.js" defer></script>   <!-- after htmx; not needed with shell.js -->
<dialog id="dialog" class="dialog" data-dialog aria-labelledby="dialog-title"></dialog>

<a class="button" href="/things/1/edit" hx-get="/things/1/edit" hx-target="#dialog">Edit</a>
```

The same route answers both: the dialog's content to htmx (`httpx.InDialog(r)`: HX-Target
`dialog`), the whole page with the same form otherwise (a link opened in a new tab, a reload). The
content is a `<header class="dialog-head">` (the title `#dialog-title`, a `data-dialog-close`
button) and the form, which posts back into the dialog (`hx-post` = its `action`,
`hx-target="#dialog"`; `enctype="multipart/form-data"` is kept). A validation error answers with
the content again (status 422 needs `responseHandling` that swaps it, or answer 200); success with
`httpx.DialogDone(w, r, to)`: htmx loads `to` into the body (HX-Location) and the dialog closes
with the old page, a plain request gets 303. `to` is a path of the site, its query URL-encoded
(a header carries it). Escape, `[data-dialog-close]` and a click on the backdrop (only while nothing
was typed) close the dialog; it opens with the `[autofocus]` field or the form's first one.

## Feedback: a message to the team from any service (`feedbackx`)

A signed-in user of a service writes to the team in a dialog of the service's pages; the service's
backend sends it with the user's Grey ID identity (`sub`, email, name) to the feedback service's API
(`POST https://feedback.grey.one/api/messages`), and the user sees it, its status and the team's
answers on the feedback service's "my messages" page after signing in there with the same Grey ID.
The service authenticates with the key of its integration: an administrator of the feedback service
creates it at `/admin/integrations` (it names the project the messages go to) and the service keeps
it in env.prod as `FEEDBACK_TOKEN` (`FEEDBACK_URL` overrides `feedbackx.DefaultURL`). Without the key
the widget is off: no button, the routes answer 404.

Connecting a service is three lines and the user of its session (with a Grey ID account: a user
of a bot alone has none, the widget hides):

```go
fb := feedbackx.FromEnv(func(r *http.Request) (feedbackx.User, bool) {
	u := userFrom(r.Context())
	if u == nil || u.GreyIDSub == "" { return feedbackx.User{}, false }
	return feedbackx.User{Sub: u.GreyIDSub, Email: u.Email, Name: u.Name}, true
}, log)
fb.Routes(mux)                   // GET and POST feedbackx.Path, behind the site's CSRF protection
data.Feedback = fb.Button(r)     // the page's data, for every page of the layout
```
```html
<div class="shell-head"><a class="shell-brand" href="/">…</a>{{.Feedback}} <button class="shell-apps-button" …>…</div>
```

- The button comes with a dialog of its own (`#feedback-dialog`, `feedbackx.DialogID`): shell.js
  moves it out of the sidebar to the body and opens it (`httpx.ShellJS` includes `dialog.js`), so the
  page needs neither a `#dialog` nor a script of its own for it.
- The language is the request's go_utils `i18n` localizer (`Widget.Lang` overrides it; without one,
  Russian); the texts are the package's (ru, en, es, kk).
- A site with language prefixes skips `feedbackx.Path` (`i18n.Prefixes.Skip`).
- Tests: the fake `feedbacktest.New().Start(t)` as the widget's client,
  `w.Client = feedbackx.New(feedbackx.Config{URL: f.URL, Key: feedbacktest.Token})` (`Setenv(t)`
  points `FromEnv` at it instead, only in a test that does not run in parallel: `t.Setenv`);
  `Messages()` are what was sent.
- The feedback service keeps the messages as requests of kind `feedback` of the integration's
  project: private, seen by their author and the team only.

The form has one field (the message, at most `feedbackx.MaxText` characters) and sends the page it
was opened on (htmx's `HX-Current-URL`) for the team; the answers (the form again with its error, or
the thanks with the link to the user's messages) are 200, so no `responseHandling` is needed.

## Navigation shell: a sidebar, a burger on phones

The pages of the projects share one navigation: a sidebar on wide screens (≥ 900 px; the brand, an optional
block such as a switch or a search, the sections, the user and sign-out at the bottom) and, on narrow ones, a
top bar with a burger that opens the same sidebar as a drawer over a backdrop (closed by ×, the backdrop,
Escape, a link or a wider window; the rest of the page is inert while it is open). `httpx.ShellCSS` and
`httpx.ShellJS` serve `shell.css` and `shell.js`; the markup is described at the top of `shell.css`:

```go
mux.Handle("GET /static/shell.css", httpx.ShellCSS)
mux.Handle("GET /static/shell.js", httpx.ShellJS)
```

```html
<link rel="stylesheet" href="/static/shell.css">   <!-- before the project's own stylesheet -->
<script src="/static/shell.js" defer></script>

<div class="shell" data-shell>
  <header class="shell-bar">
    <button type="button" class="shell-burger" data-shell-toggle aria-controls="shell-nav" aria-expanded="false" aria-label="Меню"><span></span></button>
    <a class="shell-brand" href="/">Name</a>
  </header>
  <aside class="shell-nav" id="shell-nav" aria-label="Разделы">
    <div class="shell-head"><a class="shell-brand" href="/">Name</a>
      <button type="button" class="shell-close" data-shell-close aria-label="Закрыть меню">×</button></div>
    <nav class="shell-links"><a href="/" aria-current="page"><span class="shell-icon" aria-hidden="true">⌂</span>…</a> <span class="shell-section">…</span> …</nav>
    <div class="shell-foot"><span class="shell-user">…</span> <form method="post" action="/logout">…</form></div>
  </aside>
  <div class="shell-backdrop" data-shell-close></div>
  <main class="shell-main">…</main>
</div>
```

Services: a button in the sidebar's head (`.shell-apps-button`, `data-shell-apps`) opens a `<dialog
id="shell-apps">` of tiles — each project's `/static/favicon.svg` (lazy; one that fails becomes the name's
first letter) and name, the current one marked. The list is shared: `httpx.DefaultProjects`
(the Grey services; the public projects — sites and games for everyone — are not in it, a new service is added
there with its icon). A project reads it with `httpx.ParseProjects(env.String("GREY_PROJECTS", ""), publicURL)`
(the project on the service's own host is `Current`): an empty or absent `GREY_PROJECTS` gives the shared list,
`GREY_PROJECTS=Name|https://host,…` in the project's `env.base` overrides it (no project does today),
`GREY_PROJECTS=-` (`httpx.NoProjects`) gives no button. Markup in `shell.css`.

Colors come from the project's variables `--surface`, `--border`, `--text`, `--muted`, `--bg`, `--accent`
(or `--shell-*` overrides); `--shell-width` sets the sidebar's width; `.shell-count` is a link's badge,
`.shell-icon` its icon (a monochrome Unicode symbol before the text, the symbols in the service design
system's rules), `.shell-section` a section's title (bold, in the colour of the text).

