# Best practices of the Grey projects' pages

How the pages of the projects built on go_utils (server-rendered, htmx) behave, and what to avoid.
These rules hold for the projects and for go_utils' own pages (`adminx`, the shell, the combobox).
A rule is broken only when the task explicitly asks for it; then say so in the code next to it.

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
