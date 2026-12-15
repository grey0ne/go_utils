# Design systems

The looks of the Grey projects' pages: tokens (colours, space, type, shape), the base styles of
the elements and the components, as plain CSS served by the projects themselves (no build, no
Node). Package `designsystem` (this directory) is the mechanism; every subdirectory is a shared
system for a class of projects.

| System | For | Package |
|---|---|---|
| `service` | the service projects: money, mail, metrics, todo, feedback — tools to work in, dense, light and dark | `design_systems/service` |

A project uses **exactly one** system: a shared one of its class, or **its own** (drawr: a game
with a brand of its own), built in the project with the same package.

## Layout

```
design_systems/
  designsystem.go       System (New, ServeHTTP, Tags, URL), Contract, Check
  README.md             this file
  <name>/               a shared system
    <name>.go           var System = designsystem.Must(designsystem.New("<name>", files, "tokens.css", "base.css", "components.css"))
    tokens.css          the tokens, light and dark (the first stylesheet)
    base.css            the elements and the utility classes
    components.css      the components
    gallery.html        the catalogue: every component as the projects write it (+ gallery.css, its own styles)
    README.md           the tokens, the components with their markup, the rules of the class
    <name>_test.go      designsystem.Check, contrast, the gallery's classes
```

A system's stylesheets are served as **one bundle**, `/static/ds/<name>/<name>.css?v=<hash>`
(immutable while the hash is the same), its other files under `/static/ds/<name>/` (revalidated by
ETag): the gallery, fonts. Embed only what pages may load.

## Using one in a project

```go
import "github.com/grey0ne/go_utils/design_systems/service"

mux.Handle("GET "+service.System.Prefix(), service.System)                       // /static/ds/service/…
funcs["designSystem"] = func() template.HTML { return service.System.Tags() }   // <link> of the bundle
```

```html
<head>
  {{designSystem}}                                     <!-- 1. the system: tokens, base, components -->
  <link rel="stylesheet" href="/static/shell.css">     <!-- 2. go_utils' navigation shell (reads the tokens) -->
  <link rel="stylesheet" href="/static/app.css?v=…">   <!-- 3. the project: its brand and its own parts only -->
```

The project's stylesheet sets the brand the system offers (service: `--brand`, `--brand-dark`) and
styles only what is the project's own (a list of transactions, a mail pane), **from the tokens**:
no colour, radius or size of its own when a token exists. A component two projects need belongs in
the system, not in both stylesheets.

The catalogue of a running project: `https://<domain>/static/ds/<name>/gallery.html`.

## The contract

`designsystem.Contract` — the tokens every system defines, for light and dark alike, because
go_utils' own components read them from the page: the navigation shell (`httpx.ShellCSS`), the
administration (`adminx`), the combobox, the htmx error toast:

`--bg` `--surface` `--text` `--muted` `--border` `--accent` `--accent-text` `--danger` `--success`

So these components look right in every project whatever its system. A system names everything
else as it likes; its own tokens are documented in its README.

`designsystem.Check(system)` is every system's test (shared or own): the contract is defined, and
every `var(--x)` used without a fallback is a token the system defines. A project's input (the
brand) is used with a fallback (`var(--brand, #2b68e0)`); a component's private value is `--_x`.

## A project's own system

```go
//go:embed design/*.css design/gallery.html
var designFS embed.FS

var designFiles, _ = fs.Sub(designFS, "design")
var DesignSystem = designsystem.Must(designsystem.New("drawr", designFiles, "tokens.css", "base.css", "components.css"))

func TestDesignSystem(t *testing.T) {
	if err := designsystem.Check(DesignSystem); err != nil { t.Fatal(err) }
}
```

It lives in the project (`go_backend/internal/web/design/`), keeps the contract and the layout
above, and is served and linked the same way (`/static/ds/drawr/drawr.css`). When a second project
wants the same look, the system moves here as a shared one of their class.

## A new shared system

For a class of projects whose pages differ from the others' in kind (public sites to read, games),
not for one project's taste — a brand is a token, not a system.

1. `design_systems/<name>/` with the layout above; the name is the class (`service`, `site`), never a
   project's name.
2. Project-agnostic: no project names, routes or texts; what differs between the projects of the
   class is a token they set (the brand).
3. Light and dark, the text at WCAG AA (4.5:1) — its test checks the pairs it defines.
4. Every component is in the gallery with its markup, and in the README.
5. A row in the table above; the projects move to it one by one.

## Changing a system

Every project of the class takes the change with its next `go get` of go_utils, so:

- Tokens and classes are renamed only with a note in the tag message and the projects updated in
  the same go; prefer adding to renaming.
- A change of the look is checked in the gallery in both themes, at a narrow and a wide width.
- The bundle's hash changes by itself: browsers and service workers fetch the new one.
