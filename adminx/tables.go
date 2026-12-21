package adminx

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
)

// FieldType: how a column is shown and edited.
type FieldType string

const (
	Text     FieldType = "text"
	Textarea FieldType = "textarea"
	Int      FieldType = "int"
	Float    FieldType = "float"
	Bool     FieldType = "bool"
	Time     FieldType = "time"
	JSON     FieldType = "json"
	// Select: one of Field.Choices.
	Select FieldType = "choice"
	// FK: the key of a row of Field.Ref (a table of the same Admin): a link, a combobox in the form.
	// The column has the type of Ref's key: bigint, or uuid when Ref has KeyUUID.
	FK FieldType = "fk"
	// UUID: a uuid shown as text (never edited).
	UUID FieldType = "uuid"
	// Image: a key (or URL) of an image, shown through Admin.ImageURL; edited as text.
	Image FieldType = "image"
)

// Choice is a value of a Select field.
type Choice struct{ Value, Title string }

// Field is a column of a table (or, with Expr, a value computed for each row: read-only).
type Field struct {
	Name  string
	Title string
	Type  FieldType
	// Ref: the table of a foreign key (its Name).
	Ref     string
	Choices []Choice
	// Null: the column may be NULL (an empty input saves NULL).
	Null bool
	// ReadOnly: shown, never written by the forms.
	ReadOnly bool
	// Default: the column has a default (an empty input on creation leaves it to the database).
	Default bool
	// Expr: an SQL expression over the row's columns instead of a column (always read-only), e.g.
	// the thumbnail of a related row: (SELECT thumbnail FROM pictures p WHERE p.id = picture_id).
	Expr string
	// Toggle: a Bool field switched right in the list (a checkbox posting at once).
	Toggle bool

	// refUUID: an FK whose Ref has a uuid key (resolved by the Admin from the descriptions).
	refUUID bool
}

// Row is a row of a table: its key as text and the values of its fields (json and uuid as text).
type Row struct {
	Key    string
	Values map[string]any
}

// Action is a button of a record (Table.Actions) or of the index (Admin.Actions): a change the
// generic form cannot make (cancel a game, merge accounts, start a sync). Its Fields are the inputs
// sent with it, checked as the form's (a required one is neither Null nor Default).
type Action struct {
	// Name: the path segment (/admin/<table>/<key>/action/<name>; the index: the form's "action").
	Name  string
	Title string
	// Confirm: the question asked before (none: no question).
	Confirm string
	// Fields: the inputs of the action (Text, Int, Float, Bool, Select, FK with its combobox, Time).
	Fields []Field
	// Done: the message after it ran (default "Готово.").
	Done string
	// Allowed: the action is offered for the row (nil: always; not used on the index).
	Allowed func(Row) bool
	// Run makes the change (key: the row's, "" on the index); an *Error is shown on the page,
	// another error is a server error.
	Run func(ctx context.Context, key string, in Input) error
	// Reveal, in place of Run, makes the change and returns a secret shown once (a new token): the
	// record's page is rendered with it in the answer itself — never in a URL, a redirect or a log.
	// Only actions of a record (Table.Actions).
	Reveal func(ctx context.Context, key string, in Input) (string, error)
}

// Input is what the form of an action sent, checked by its Fields (nil: empty and Null).
type Input map[string]*string

// String is a value as text ("" for none).
func (in Input) String(name string) string {
	if v := in[name]; v != nil {
		return *v
	}
	return ""
}

// Int is an Int value or the FK of a bigint key (0 for none); the FK of a uuid key is a String.
func (in Input) Int(name string) int64 {
	n, _ := strconv.ParseInt(in.String(name), 10, 64)
	return n
}

// Bool is a Bool value.
func (in Input) Bool(name string) bool { return in.String(name) == "true" }

// Related is a table listed on a record's page: its rows whose Column is the record's key (the
// first 20; links to all of them and to a new one prefilled).
type Related struct {
	// Table: the Name of a table of the same Admin; Column: its column pointing to the record.
	Table, Column string
	Title         string
	// Delete: each row has a delete button returning to the record.
	Delete bool
}

// Error is a refusal shown to the administrator (a form, an action, a check): Message is a text of
// the project (through Admin.T). The database's refusals are Errors of the package's own texts.
type Error struct {
	Message string
	// key, detail, constraint: a refusal of the database (a text of the package's catalog, its
	// detail, the name of the constraint).
	key, detail, constraint string
}

// Constraint is the project's text of a refusal of the database by a named constraint (a unique
// key: "a complex with this name exists"), shown at its field ("" : above the form).
type Constraint struct{ Field, Message string }

func (e *Error) Error() string {
	if e.key != "" {
		return msg("en", e.key) + e.detail
	}
	return e.Message
}

// FieldErrors refuses a write of a form by its fields (Table.Check): field name → a text of the
// project (through Admin.T).
type FieldErrors map[string]string

func (e FieldErrors) Error() string { return fmt.Sprint(map[string]string(e)) }

// Table is a table of the administration. Every identifier of the generic SQL comes from here,
// never from a request.
type Table struct {
	// Name: the table (and the path /admin/<name>/). A schema-qualified name is not supported:
	// the tables are those of the connection's search_path.
	Name   string
	Title  string
	Plural string
	// Group: the heading of the index the table is listed under.
	Group string
	// Key: the primary key column ("" for a table without a single key: listed only).
	Key string
	// KeyUUID: the key is a uuid (otherwise bigint). An FK to the table is then a uuid column too: its
	// links, titles, filters and combobox work alike; an action reads it with Input.String.
	KeyUUID bool
	Fields  []Field
	// List: the columns of the list (the key is shown first anyway).
	List []string
	// Search: the columns the search looks in (case-insensitive substring; the key matches exactly).
	Search []string
	// Filters: the columns of the filters (FK, Select, Bool, Int fields).
	Filters []string
	// TitleSQL: the expression naming a row (the links of foreign keys, the combobox).
	TitleSQL string
	// LinkSQL: the expression of the row's page on the site ("" for none), e.g. '/game/' || key.
	LinkSQL string
	// Order: the order of the list (default: the key, newest first).
	Order    string
	NoCreate bool
	NoEdit   bool
	NoDelete bool
	Actions  []Action
	Related  []Related
	// Check: the project's rules of a write (a form's save or creation, a switch of the list): vals
	// are the columns written, checked by their types already (key "" on creation); it may change
	// them (normalize). A FieldErrors marks fields, an *Error refuses the write.
	Check func(ctx context.Context, key string, vals Input) error
	// Updated: a column set to now() by every save of the form ("" for none).
	Updated string
	// Constraints: the project's texts of the refusals of the database by constraint name.
	Constraints map[string]Constraint
	// InUse: the project's text when the database refuses a delete because other records refer
	// to the row ("" : the package's own).
	InUse string
	// Extra: a part of the record page under the form (the project's own forms), or "".
	Extra func(r *http.Request, row Row) (template.HTML, error)
}

// Field returns a field by its name.
func (t *Table) Field(name string) (Field, bool) {
	for _, f := range t.Fields {
		if f.Name == name {
			return f, true
		}
	}
	return Field{}, false
}

// Editable: the record page has a form.
func (t *Table) Editable() bool { return !t.NoEdit && t.Key != "" }

func (t *Table) action(name string) (Action, bool) {
	for _, a := range t.Actions {
		if a.Name == name {
			return a, true
		}
	}
	return Action{}, false
}

// writable: a field the forms write.
func (f Field) writable() bool { return !f.ReadOnly && f.Expr == "" && f.Type != UUID }
