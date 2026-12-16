# Best practices of the Grey projects

How the projects built on go_utils are made, and what to avoid: their pages (server-rendered, htmx;
the rules hold for go_utils' own pages too — `adminx`, the shell, the combobox) and their tests.
A rule is broken only when the task explicitly asks for it; then say so in the code next to it.

- [Forms](#forms): no inline editing forms.
- [Fakes of external services](#fakes-of-external-services): one fake per service, next to its
  client, on `fakex`.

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
  form is large. The form has **Save** and **Cancel**; Cancel brings the read-only block back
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
