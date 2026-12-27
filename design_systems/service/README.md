# service — the design system of the service projects

The tools of the Grey projects: money, mail, metrics, todo, feedback. Pages to work in: dense,
calm, the data first; light and dark by the browser's preference; one accent, the service blue,
for all of them (`--brand` exists for a project of the class that needs another). The catalogue: `/static/ds/service/gallery.html` of any project using it.

```go
mux.Handle("GET "+service.System.Prefix(), service.System)
```
```html
{{designSystem}}   <!-- service.System.Tags(): /static/ds/service/service.css?v=… -->
<link rel="stylesheet" href="/static/shell.css">
<link rel="stylesheet" href="/static/app.css?v=…">
```
```css
/* app.css: only what is the project's own. The service projects share the default blue; a
   project of the class sets --brand / --brand-dark only for a reason of its own. */
```
```go
func TestBrand(t *testing.T) { // with a --brand of its own: it reads on the surfaces and under its text
	if err := service.CheckBrand(service.Brand{Light: "#0f7b6c", Dark: "#3fc1ad"}); err != nil {
		t.Fatal(err)
	}
}
```

## Tokens (`tokens.css`)

| Group | Tokens |
|---|---|
| surfaces, text | `--bg` (the page), `--surface` (cards, inputs, the sidebar), `--surface-sunken` (code, hovered rows), `--text`, `--muted`, `--border`, `--border-strong` (buttons) |
| accent | `--accent` (= `--brand`, `--brand-dark` in dark; the service blue by default), `--accent-text` (= `--brand-text`, `--brand-dark-text`), `--accent-soft` |
| statuses | `--success` `--warning` `--danger` `--info` and their `-soft` backgrounds; `--danger-text` (on `--danger`); `--positive` / `--negative` (signs of amounts) |
| data | `--series-1` … `--series-8` (a validated categorical palette: use in this order), `--grid` (chart lines) |
| shape | `--radius-sm` (6px: controls), `--radius` (10px: cards), `--radius-lg`, `--radius-pill`, `--shadow`, `--shadow-pop` (toasts, popovers, dialogs), `--backdrop` (the page under a modal dialog) |
| space | `--space-1` 4px · `-2` 8 · `-3` 12 · `-4` 16 · `-5` 24 · `-6` 32 · `-8` 48 |
| type | `--font-body`, `--font-mono`, `--text-xs` `-sm` `-md` (15px, the body) `-lg` `-xl` (h1) `-2xl` (hero), `--leading` |
| layout | `--page-width` (980px), `--page-narrow` (680px), `--control-height`, `--focus-ring` |

Text pairs are WCAG AA (4.5:1) in both themes: `service_test.go` checks them, `CheckBrand` the brand.

## Components (`components.css`)

| Component | Markup |
|---|---|
| page | `<div class="page">` (`.narrow` for forms and settings) · `<header class="page-head"><h1>…</h1><div class="actions">…</div></header>` · `<p class="crumbs">` · `.hero` (a landing) · `.columns` (a grid of ≥300px) · `.stack` |
| buttons | `<button class="button primary">` (one per form or page), `.button` (neutral), `.danger`, `.danger.primary` (irreversible), `.small`; a bare `<button>` looks like `.button`; `<button class="link">` (an action that reads as a link, `.link.danger`) |
| forms | `<form class="form">` › `<label class="field"><span>Label</span><input>…<span class="hint">…</span></label>`, `.field.has-error` + `<span class="field-error">`, `<div class="form-error" role="alert">` (above the fields), `.form-row` (fields side by side), `.form-actions`, `<label class="checkbox">`, `<fieldset class="choice">` |
| combobox | go_utils `httpx.Combobox` (`<div class="combobox">` with its input and listbox, filled by `combobox.js`): the dropdown, the selected option, its hint, nothing found, loading |
| filters | `<form class="filters">` › `<label>Text<input></label>`, `.grow` for the widest |
| surfaces | `.card` (also `<a class="card">`), `<ul class="cards">` (a grid of cards), `<ul class="list">` › `<li>` or `<li><a class="row" href>… <span class="num">…</span></a>` (the last `.num` / `.end` goes right), `<li class="more">` |
| tables | `<div class="table-wrap"><table class="table">` (numbers: `<td class="num">`) |
| labels | `<span class="badge">` (+ `.accent` `.success` `.warning` `.danger`) |
| messages | `<div class="notice">` (+ `.success` `.warning` `.danger`), `<p class="empty">` (nothing to show) |
| in-page navigation | `<nav class="tabs"><a aria-current="page">…` · `<nav class="pager">` (← previous, `<span class="muted">` page N of M, next →) |
| confirmation | go_utils `httpx.Confirm` (`confirm.js` builds it): `<dialog class="dialog confirm-dialog">` › `<p class="confirm-message">` and `.form-actions` (the confirm button `.button.primary`, `.danger.primary` for a dangerous one; "cancel" `.button`) |
| dialog | go_utils `httpx.Dialog`: `<dialog class="dialog" data-dialog>` (`.wide` for a wide form) › `<header class="dialog-head"><h2>…</h2><button class="dialog-close">×</button></header>` and the `.form`, its `.form-actions` at the bottom |
| shell parts | `.logo` (the brand's svg), `.shell-icon` (a link's icon, see the rules), `.shell-section` (a section's title), `.shell-count` (hidden when empty), `.langs` (the language switch in `.shell-foot`) |
| agents | the tokens page: `<section class="card token-new">` (the new token, shown once), `<ul class="tokens"><li>… <form><button class="link danger">` |
| htmx | `.htmx-indicator`, the error toast `#htmx-error.htmx-error` (go_utils `httpx.HTMXErrors`) |

Utilities (`base.css`): `.muted` `.hint` `.lead` `.positive` `.negative` `.num` `.mono` (identifiers) `.nowrap` `.text` (users' plain
text: `pre-line`) `.inline` `.visually-hidden` `.skip`. Inputs, selects and textareas are styled as elements.

## From the projects' former styles

The system took the common parts of their stylesheets; moving a project is renaming, then deleting:

| Before | Now |
|---|---|
| greymail `--panel`, `--line` | `--surface`, `--border` |
| feedback, todo `.paper` | `.card` |
| todo, feedback `.button` (accent) | `.button.primary` |
| money, metrics `button, .button` / `.primary` | the same (`.primary` now with `.button`) |
| money `.empty-state`; feedback `.empty` | `.empty` |
| money `.error`, `.warning`; metrics `.alert`, `.notice` | `.notice.danger`, `.notice.warning`, `.notice` |
| money `.accounts`, `.tx-list`, `.categories`; todo `.task-list` (the frame) | `.list` (the rows' own grid stays the project's) |
| feedback `.chip` | `.badge` |
| feedback `.tabs` (underlined) | `.tabs` (segments) |
| metrics `--s0`…`--s9`; money `--series-*` | `--series-1`…`--series-8` |
| `--radius` 10px, `8px` of controls | `--radius`, `--radius-sm` |
| `--pop-shadow` | `--shadow-pop` |

## Rules

- A colour, a radius, a size: a token. A component two projects need: here, with its gallery entry
  and its row above.
- The project's stylesheet holds the brand and the project's own parts only.
- Every page keeps one `<h1>`, the labels of its inputs, `aria-current` on the current tab or link.
- The sidebar: its links grouped under sections (`<span class="shell-section">`, a short noun: «Аккаунт»,
  «Администрирование»), the whole list short — a list of the user's things (projects, mailboxes,
  dashboards) gets a page of its own and one link to it, not a link per thing. Every link of the
  sidebar has an icon: `<a href="…"><span class="shell-icon" aria-hidden="true">⌂</span>Главная</a>`,
  first, before the text. An icon is one Unicode symbol, monochrome, in the colour of the link's text
  (it follows the hover and the current link): never an emoji, a picture or a colour of its own. A
  symbol that also has an emoji form gets U+FE0E (VS15) after it (`⚙︎`, `✉︎`); `.shell-icon` asks for
  the text form too. One meaning, one symbol in every project:

  | Link | Symbol | | Link | Symbol |
  |---|---|---|---|---|
  | home, overview | `⌂` | | access for agents, tokens | `⚿` |
  | search | `⌕` | | the administration | `⛭` |
  | a list (projects, tasks, mailboxes, applications) | `▤` | | users, members | `☺︎` |
  | one of the user's things in a list (a roadmap, an organization) | `◇` | | the account, a profile | `◉` |
  | done | `✓` | | domains | `◎` |
  | a calendar, events | `▦` | | filters | `▽` |
  | mail, messages, a chat | `✉︎` | | connected accounts, transfers, sync | `⇄` |
  | history, recent | `◷` | | files, photos, a gallery | `▣` |
  | charts, dashboards, a market | `◔` | | money, operations | `¤` |
  | logs | `≣` | | real estate | `▥` |
  | checks | `⚑` | | subscriptions, repeating | `↻` |
  | alerts | `⚠︎` | | categories, tags | `◈` |
  | sources, imports | `⇣` | | rates | `≈` |
  | builds | `⚒︎` | | banks | `⊞` |
  | machines, workers, nodes | `⎔` | | places, merchants | `⌖` |
  | agents, bots | `⌬` | | ratings, top players | `★` |
  | code | `⌨︎` | | about | `ⓘ` |
  | git, GitHub | `⎇` | | phrases, quotes | `❝` |
  | keys (of providers) | `⌥` | | a new item | `＋` |
  | settings | `⚙︎` | |  |  |

  A link of no row above takes a symbol of its own of the same kind (geometric shapes, arrows,
  miscellaneous technical and symbols blocks), added here.
