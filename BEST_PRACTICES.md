# Best practices of the Grey projects

How the projects built on go_utils are made, and what to avoid: their pages (server-rendered, htmx;
the rules hold for go_utils' own pages too — `adminx`, the shell, the combobox) and their tests.
A rule is broken only when the task explicitly asks for it; then say so in the code next to it.

- [Forms](#forms): no inline editing forms; a list's new and edit forms open in a dialog.
- [Lists](#lists): a list that can grow past 20 rows is paged.
- [Fakes of external services](#fakes-of-external-services): one fake per service, next to its
  client, on `fakex`.
- [Access](#access): a section the user may not use answers 403 with the reason, never 404.

## Forms

### No inline editing forms

An inline form (also called edit-in-place) is a record's page that shows its values as an always-open
form: inputs that hold the current values and a Save button, with nothing to show the values
read-only. It is an **anti-pattern**. Use it only when the task explicitly asks for an inline form.

Why:
- The page is mostly read and seldom edited. Inputs make every visit look like editing: the values
  are harder to read (the input's chrome, cut-off long values) and easy to change by accident.
- The state is unclear: a typed value that was never saved looks the same as a saved one, and
  leaving the page loses it without a word.
- Validation errors, the saved notice and the values mix in one place.

Instead:
- Show the values read-only (a `<dl>` of labels and values, "Not set" for an empty one) with an
  explicit **Edit** button.
- Edit opens the form in place of the values (htmx: `hx-get` of the form's partial,
  `hx-target` the block, `hx-swap="outerHTML"`), or on a page or in a dialog of its own when the
  form is large (`httpx.Dialog`, below). The form has **Save** and **Cancel**; Cancel brings the read-only block back
  (`hx-get` of the view's partial) without saving.
- Save answers with the read-only block and the saved notice. Other places on the page that show the
  same values are updated with it (htmx `hx-swap-oob`). A validation error answers with the form
  again: the submitted values and the error, status 200 (htmx swaps only successful answers).
- Each state is a partial of its own on its own route (`GET …/edit` the form, `GET …` the view,
  `POST …` the save), so the page, the htmx answers and the tests use the same templates.

The test is what the page is for. A page that is mostly read (a profile, a record's card) shows the
values and opens the form by Edit. A page whose purpose is editing — one people open to change the
record, e.g. an administrator's settings of an application — keeps its form open: an Edit button
there is only an extra click. Say so in a comment next to such a form, so it is not taken for the
anti-pattern.

Not covered by this rule either: forms that are the page's purpose in another way (a sign-in, a
search, a filter, a new record's form) and single controls that act at once (a toggle, a language
switch, a delete button with a confirmation).

### Questions before an action ask in a dialog

An action that asks first (a deletion, a new token that revokes the old one, anything
irreversible) asks in the modal confirmation of the design system: `data-confirm` on the form or
`hx-confirm` on the htmx element, with go_utils `httpx.Confirm` (`/static/confirm.js`) on every
page. Never the browser's `confirm()` and never a project's own listener for it: the browser's
dialog cannot be styled, and a listener added by a script in the page's body is added again by
every htmx navigation (`hx-boost` runs the swapped body's scripts), so one click asks again and
again.

### A list's forms open in a dialog

A list of records (an administrator's reference list, a user's categories) is the same: rows to
read, each with an **Edit** button, and one **Add** button above the list. Never an editing form in
every row (the inline anti-pattern times the number of rows: the page is a wall of inputs, the
saves of one row mix with another's errors), and never the new record's form always open below the
list (it pushes the list down, and with a long list it is off the screen).

Edit and Add open the form in a modal dialog over the list (`httpx.Dialog`, README "Dialog"): the
list stays where it was, with its page, search and scroll. The form's URL is a page of its own
too (`GET /things/new`, `GET /things/{id}/edit`): the same handler answers htmx with the dialog's
content (`httpx.InDialog`) and anything else with the whole page, so a link opened in a new tab, a
reload or a test work. Save answers with `httpx.DialogDone`: the list again (with its page and
search: the form carries them, e.g. a hidden `back` checked by `httpx.LocalPath`), the dialog
closed. A form too large for a dialog (many sections, a chart beside it) is a page of its own,
opened by a plain link. A record's own page (a card) follows the rule above.

## Lists

### Page lists that can grow past 20 rows

A list whose length the data decides — the records of a table, the operations of an account, the
results of a search — is paged as soon as it may hold more than about **20** rows. Only lists bounded
by design (the days of a week, the currencies of an account, a user's handful of settings) are shown
whole. A list shown whole that grew to hundreds of rows is a bug: the page is slow to render and
to read, and every row's icon or count is a query.

How:
- The database pages: `LIMIT`/`OFFSET` (or a keyset: `WHERE (sort key, id) > (…)` for long or
  often-changing lists), always with a total order (the sort key and then the id). Never fetch all
  rows to cut them in Go.
- Pages of a reference list or a table: `?page=N` (from 1) and `<nav class="pager">` with
  ← previous, "page N of M" and next → (the total from the same query: `count(*) OVER ()`). A feed
  (newest first, read from the top): "Show more" (`<li class="more">`, htmx loads the next rows
  after the last one: `hx-get` with the cursor, `hx-swap="outerHTML"` of the item) instead.
- A list long enough to page is long enough to search: a filter `?q=` above it (a `.filters` form,
  `hx-get` with `hx-trigger` on input with a delay), the page reset to the first when it changes,
  both kept in the pager's links and in the forms that return to the list.
- A page past the last one shows the last; an empty result says so (`.empty`), with the filter
  that caused it.
- The same for a JSON API and MCP tools: `limit`/`cursor`/`next_cursor` of `apix`, never an
  unbounded list.

## Access

### A section a user may not use answers 403, not 404

A signed-in user who opens a section their role does not allow (the administration, a
moderator's page, a feature of an organization's owners) gets **403** with the reason, never a
404. A 404 looks like a missing page or a broken deploy: the user cannot tell "no rights" from
"no such page", and nobody knows to ask for the rights (a new page of the administration was
taken for an undeployed one this way).

- The error page says whose section it is and how to get in: "This section is for the
  administrators of Feedback only. An administrator grants the rights." (a catalog key,
  in the page's language), through the project's error page (`httpx.ErrorPages`).
- The same for every method: a POST of a user without the role is a 403 too.
- An anonymous visitor is sent to sign in (GET) and comes back after it; the role is checked then.
- The link to the section is shown only to those who may use it: the 403 is for a link
  shared or typed, not for the navigation.
- Not for **records**: another user's dialog, task or private project (a path with an id or a
  slug) stays a 404, the same as one that does not exist, so that the answer never tells
  whether a record exists. 403 is for sections whose existence is no secret (`/admin/…`, a
  feature's pages), 404 for things that are someone else's.
- The JSON API and MCP: `apix.Forbidden` (403, `{"error":"forbidden","message":…}`) for an
  operation of a role, `ErrNotFound` for another's record.

### An agent gets a token of only what it needs

Every personal access token is **limited** to the operations it was issued for — there is no token of
the owner's full access: the knowledge base read only, a triage agent the requests and their triage
mark, Claude Code on the laptop the operations it uses. A prompt injected into the data the agent reads (a request, a mail, a
page) then cannot make it do more than its token allows, whatever the owner may do.

- Every project with personal tokens has `apitoken.Options.PermissionsColumn` and `tokenpage.Page.Ops`
  (the go_utils README, "Operations"); the migration adding the column gave the older tokens every
  operation of then.
- A new operation is in no existing token: the owner issues a token that allows it.
- A token is given only what its owner may do: the tokens page shows a user only the operations
  available to them. An operation of a role (an administrator's, an organization manager's, a
  granted tool) declares it with `apix.Op.Role` / `apix.Role(...)` and the set's `HasRole` says who
  has it — never a check inside the operation alone, which the page cannot see (it would offer the
  operation to everyone and the token would fail at the call).
- Name the token after the agent and its job ("ap: разбор обращений") so that its list says who uses it.

## Fakes of external services

A project that talks to an outside service (an OAuth provider, Google's or Yandex's APIs, Strava,
GitHub, Telegram, OpenAI …) is tested against a **fake** of that service: an HTTP server answering
as the real one does, with data and failures the test controls. Never the real service in a test,
never a mock of the project's own client (the request it builds and the answer it parses are what
breaks), and never a fake written ad hoc inside one test file.

Where it lives:
- One fake per service, in the test package next to the client it stands in for:
  `internal/strava/stravatest`, `internal/sources/sourcestest`, `greyid/greyidtest` — the Go
  convention of `net/http/httptest`. Every test of the project (the client's, the pages', the MCP
  tools') uses that one fake; a second fake of the same service is a bug.
- The service's code never imports it. A fake is never mounted in the application (no `/dev/fake`
  routes, no `FAKE_INTEGRATIONS` switch in the production binary).
- The dev site and its browser (e2e) tests reach the same fakes through a dev-only container: the
  project's `cmd/fakes` serves them with `fakex.Mux(base, fakes…)`, a deploy.json component with
  `"environments": ["dev"]`, and the dev env points the service's URLs at it
  (`STRAVA_API_URL=http://<project>-fakes:8080/strava/api/v3`). A browser test reads what a fake
  got at `GET /<name>/_fake/calls` and clears it with `POST /<name>/_fake/reset`.
- A fake two projects need (Grey ID) moves to go_utils next to the shared client.

How it is built — on `fakex`, never from scratch:
- `fakex.New(name)` and the endpoints as ServeMux patterns with the method (`"GET /api/v3/athlete"`);
  the fake's data are fields of its struct, changed by tests under `Do` (handlers run one at a time
  under the server's lock, so a fake has no mutex of its own). `Start(t)` serves it for a test
  (`URL`, `Client()`).
- OAuth: `fakex.OAuth` mounted under the provider's prefix — authorize (redirects back at once with a
  code; `Decline` refuses), token (code with PKCE checked, refresh), revoke; the API's handlers check
  `OAuth.Valid(r)`. `StaticCode` for a test that builds the callback itself; `Revoked`, `ExpiresIn`
  for the token's life.
- Answers: `fakex.JSON`, `fakex.Error` with **the service's own error body** (Google's
  `{"error": {"code", "message"}}`, Metrica's `{"errors": [...]}`): the client's error handling is
  part of what is tested. `fakex.ReadJSON`, `fakex.Page` for the paging.
- The journal instead of hand-kept request lists: `Calls()` (method, path, query, matched pattern,
  headers, body, status), `Count(pattern)`; failures instead of ad hoc flags where the fake need not
  understand them: `Fail(pattern, times, status, body)` (a 429, a 500, a refused scope). Flags stay
  for behaviour with state (a read-only token that may still read, a revoked application).
- Answer what the client really sends and nothing more: an unknown endpoint is a JSON 404 naming
  the fake, so a client calling a wrong path fails the test instead of reading an empty answer.
- What does not fit yet (a signature scheme, a streaming API) is added to `fakex` when a second
  fake needs it, not copied between projects.
- A fake speaks the service's wire format with types of its own when the client's package must use
  it in its internal tests (`package logship` testing against `logshiptest`): a fake that imported its
  client would be an import cycle there, and it should not share the client's understanding anyway.

Not fakes, and not under this rule:
- The client's own tests of its decoding (`vm_test.go`): a fixed answer per test, recorded from the
  real service — NaN, a scalar result, an error body. A fake encoded by the project's own code could
  not catch a misreading of the real format; everything above the client uses the fake.
- A test server standing for an arbitrary site the code is pointed at (the target of an uptime
  check, a webhook's receiver): it has no API to imitate. Keep it a few lines in the test.
- The project's own server under test (`httptest.NewServer(s.Handler())`).
