// Package adminx is the administration of a project: generic pages over the descriptions of its
// tables (the list with search, filters and pages; the record with its form; creation, deletion;
// switches of boolean columns right in the list; the project's own actions and parts of a record),
// in Russian by default — or in the request's language (Lang: ru, en, kk), the project's texts
// through its catalogs (T). The project gives the tables, the database and its layout; it mounts the
// handler behind its own check of the administrators and its CSRF protection (every change is a POST):
//
//	admin := &adminx.Admin{DB: pool, Tables: tables, Base: "/admin", Page: s.adminPage}
//	mux.Handle("/admin/", s.requireAdmin(admin.Handler()))
//	mux.Handle("GET /admin", s.requireAdmin(admin.Handler()))
//
// The SQL is built only of the descriptions; every value of a request is a parameter.
package adminx

import (
	"bytes"
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grey0ne/go_utils/db"
	"github.com/grey0ne/go_utils/httpx"
)

//go:embed templates/*.html assets/admin.css
var files embed.FS

// cellData is what a cell of the list gets: the cell, its column and the row's link, the list's URL.
type cellData struct {
	Cell  cell
	Index int
	Link  string
	Back  string
}

// templates is never executed: every render clones it with "m", the texts of its language.
var templates = template.Must(template.New("adminx").Funcs(template.FuncMap{
	"m":         func(key string, args ...any) string { return key },
	"add":       func(a, b int) int { return a + b },
	"hasSuffix": func(s, a, b string) bool { return strings.HasSuffix(s, a+b) },
	"dict": func(c cell, i int, link, back string) cellData {
		return cellData{Cell: c, Index: i, Link: link, Back: back}
	},
}).ParseFS(files, "templates/*.html"))

// Page is a page of the administration for the project's layout: Body goes into its content.
type Page struct {
	Status int
	Title  string
	Body   template.HTML
}

// Link is a page of the project listed on the index of the administration.
type Link struct{ Title, URL string }

// Admin is the administration of a project.
type Admin struct {
	DB     db.Querier
	Tables []Table
	// Base: the path of the administration (default /admin).
	Base string
	// Page renders a page in the project's layout.
	Page func(w http.ResponseWriter, r *http.Request, p Page)
	// ImageURL: the address of an Image value (a key of the project's bucket; nil: the value).
	ImageURL func(value string) string
	// Links: the project's own pages of the administration (the index lists them).
	Links []Link
	// Actions: the buttons of the index (changes of the whole project; Run gets the key "").
	Actions []Action
	// Lang: the language of a request for the package's own texts (ru, en, kk; nil: ru).
	Lang func(r *http.Request) string
	// T translates the project's texts of a request: the titles of the tables, fields, choices,
	// actions, related lists and links, the messages of its *Error and FieldErrors (nil: as written;
	// a multilingual project writes the keys of its catalogs there).
	T   func(r *http.Request, text string) string
	Log *slog.Logger

	once  sync.Once
	index map[string]*Table
}

const perPage = 50

// req is the administration for one request: the project's texts translated into its language.
type req struct {
	*Admin
	lang    string
	tr      func(string) string
	tables  []Table
	index   map[string]*Table
	actions []Action
	links   []Link
}

func (a *Admin) request(r *http.Request) *req {
	a.init()
	q := &req{Admin: a, lang: "ru", tr: func(s string) string { return s }}
	if a.Lang != nil {
		if l := a.Lang(r); messages[l] != nil {
			q.lang = l
		}
	}
	if a.T != nil {
		q.tr = func(s string) string {
			if s == "" {
				return s
			}
			return a.T(r, s)
		}
	}
	fields := func(in []Field) []Field {
		out := make([]Field, len(in))
		for i, f := range in {
			f.Title = q.tr(f.Title)
			if f.Choices != nil {
				cs := make([]Choice, len(f.Choices))
				for j, c := range f.Choices {
					cs[j] = Choice{Value: c.Value, Title: q.tr(c.Title)}
				}
				f.Choices = cs
			}
			out[i] = f
		}
		return out
	}
	actions := func(in []Action) []Action {
		out := make([]Action, len(in))
		for i, act := range in {
			act.Title, act.Confirm, act.Done, act.Fields = q.tr(act.Title), q.tr(act.Confirm), q.tr(act.Done), fields(act.Fields)
			out[i] = act
		}
		return out
	}
	q.tables = make([]Table, len(a.Tables))
	q.index = make(map[string]*Table, len(a.Tables))
	for i, t := range a.Tables {
		t.Title, t.Plural, t.Group = q.tr(t.Title), q.tr(t.Plural), q.tr(t.Group)
		t.Fields, t.Actions = fields(t.Fields), actions(t.Actions)
		rel := make([]Related, len(t.Related))
		for j, x := range t.Related {
			x.Title = q.tr(x.Title)
			rel[j] = x
		}
		t.Related = rel
		q.tables[i] = t
		if _, dup := q.index[t.Name]; !dup {
			q.index[t.Name] = &q.tables[i]
		}
	}
	q.actions = actions(a.Actions)
	for _, l := range a.Links {
		q.links = append(q.links, Link{Title: q.tr(l.Title), URL: l.URL})
	}
	return q
}

// table: a table of the request (its texts translated).
func (a *req) table(name string) (*Table, bool) {
	t, ok := a.index[name]
	return t, ok
}

// m is a text of the package in the request's language.
func (a *req) m(key string, args ...any) string { return msg(a.lang, key, args...) }

// errorText: a refusal in the request's language.
func (a *req) errorText(e *Error) string {
	if e.key != "" {
		return a.m(e.key) + e.detail
	}
	return a.tr(e.Message)
}

func (a *Admin) base() string {
	if a.Base == "" {
		return "/admin"
	}
	return strings.TrimRight(a.Base, "/")
}

func (a *Admin) table(name string) (*Table, bool) {
	a.init()
	t, ok := a.index[name]
	return t, ok
}

// init indexes the tables and resolves the type of every foreign key: the type of its Ref's key.
func (a *Admin) init() {
	a.once.Do(func() {
		a.index = map[string]*Table{}
		for i := range a.Tables {
			if _, dup := a.index[a.Tables[i].Name]; !dup {
				a.index[a.Tables[i].Name] = &a.Tables[i]
			}
		}
		resolve := func(fs []Field) {
			for i := range fs {
				if ref, ok := a.index[fs[i].Ref]; ok && fs[i].Type == FK {
					fs[i].refUUID = ref.KeyUUID
				}
			}
		}
		for i := range a.Tables {
			resolve(a.Tables[i].Fields)
			for j := range a.Tables[i].Actions {
				resolve(a.Tables[i].Actions[j].Fields)
			}
		}
		for j := range a.Actions {
			resolve(a.Actions[j].Fields)
		}
	})
}

// Handler serves the pages under Base.
func (a *Admin) Handler() http.Handler {
	b := a.base()
	mux := http.NewServeMux()
	h := func(f func(*req, http.ResponseWriter, *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { f(a.request(r), w, r) }
	}
	mux.HandleFunc("GET "+b, h((*req).handleIndex))
	mux.HandleFunc("GET "+b+"/{$}", h((*req).handleIndex))
	mux.HandleFunc("POST "+b, h((*req).handleIndexAction))
	mux.HandleFunc("POST "+b+"/{$}", h((*req).handleIndexAction))
	mux.Handle("GET "+b+"/admin.css", asset("assets/admin.css", "text/css; charset=utf-8"))
	// The confirmation of the deletions and the actions (data-adminx-confirm): httpx.Confirm's modal
	// dialog, the same script a page of the project may load too (it listens once).
	mux.Handle("GET "+b+"/admin.js", httpx.Confirm)
	mux.Handle("GET "+b+"/combobox.js", httpx.Combobox)
	mux.HandleFunc("GET "+b+"/{table}/{$}", h((*req).handleList))
	mux.HandleFunc("GET "+b+"/{table}/options", h((*req).handleOptions))
	mux.HandleFunc("GET "+b+"/{table}/new", h((*req).handleNew))
	mux.HandleFunc("POST "+b+"/{table}/new", h((*req).handleCreate))
	mux.HandleFunc("GET "+b+"/{table}/{key}/{$}", h((*req).handleRecord))
	mux.HandleFunc("POST "+b+"/{table}/{key}/{$}", h((*req).handleSave))
	mux.HandleFunc("POST "+b+"/{table}/{key}/delete", h((*req).handleDelete))
	mux.HandleFunc("POST "+b+"/{table}/{key}/toggle/{field}", h((*req).handleToggle))
	mux.HandleFunc("POST "+b+"/{table}/{key}/action/{action}", h((*req).handleAction))
	return mux
}

func asset(name, contentType string) http.Handler {
	b, err := files.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write(b)
	})
}

func (a *req) render(w http.ResponseWriter, r *http.Request, status int, name, title string, data any) {
	var buf bytes.Buffer
	tpl, err := templates.Clone()
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	tpl.Funcs(template.FuncMap{"m": a.m})
	if err := tpl.ExecuteTemplate(&buf, name, data); err != nil {
		a.serverError(w, r, err)
		return
	}
	a.Page(w, r, Page{Status: status, Title: title, Body: template.HTML(buf.String())})
}

func (a *req) serverError(w http.ResponseWriter, r *http.Request, err error) {
	if a.Log != nil {
		a.Log.Error("admin", "method", r.Method, "path", r.URL.Path, "err", err)
	}
	http.Error(w, "Internal Server Error", http.StatusInternalServerError)
}

func (a *req) tableOf(w http.ResponseWriter, r *http.Request) (*Table, bool) {
	t, ok := a.table(r.PathValue("table"))
	if !ok {
		http.NotFound(w, r)
	}
	return t, ok
}

// ---- values ----

// display is a value as text in a list or a read-only field ("" for NULL).
func display(lang string, f Field, v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case time.Time:
		return v.UTC().Format("2006-01-02 15:04")
	case bool:
		if v {
			return msg(lang, "yes")
		}
		return msg(lang, "no")
	case string:
		if f.Type == Select {
			for _, c := range f.Choices {
				if c.Value == v {
					return c.Title
				}
			}
		}
		return v
	}
	if f.Type == Select {
		s := formValue(f, v)
		for _, c := range f.Choices {
			if c.Value == s {
				return c.Title
			}
		}
	}
	return formValue(f, v)
}

// formValue is a value as the text of its input (lossless: a save without changes keeps it).
func formValue(f Field, v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case time.Time:
		return v.UTC().Format("2006-01-02 15:04:05.999999")
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(v), 'g', -1, 32)
	case int64:
		return strconv.FormatInt(v, 10)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case int16:
		return strconv.FormatInt(int64(v), 10)
	case bool:
		return strconv.FormatBool(v)
	case string:
		if f.Type == JSON {
			var buf bytes.Buffer
			if json.Indent(&buf, []byte(v), "", "  ") == nil {
				return buf.String()
			}
		}
		return v
	case []byte:
		return "(binary)"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// refKey is the value of a foreign key as the text of the referenced key ("" for none): a bigint
// is scanned as a number, a uuid as text (columns).
func refKey(v any) string {
	switch v := v.(type) {
	case int64:
		return strconv.FormatInt(v, 10)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case int16:
		return strconv.FormatInt(int64(v), 10)
	case string:
		return v
	}
	return ""
}

// refText names a referenced row: its title and key; a uuid (long, not for reading) only without
// a title.
func refText(f Field, key, title string) string {
	switch {
	case title == "":
		return "#" + key
	case f.refUUID:
		return title
	}
	return title + " (#" + key + ")"
}

func (a *req) imageURL(v string) string {
	if v == "" {
		return ""
	}
	if a.ImageURL != nil {
		return a.ImageURL(v)
	}
	return v
}

// refTitles names the rows the foreign keys of the rows point to: titles[table][id].
func (a *req) refTitles(r *http.Request, t *Table, rows []Row, cols []string) (map[string]map[string]string, error) {
	ids := map[string][]string{}
	for _, name := range cols {
		f, ok := t.Field(name)
		if !ok || f.Type != FK {
			continue
		}
		for _, row := range rows {
			if id := refKey(row.Values[name]); id != "" {
				ids[f.Ref] = append(ids[f.Ref], id)
			}
		}
	}
	out := map[string]map[string]string{}
	for ref, list := range ids {
		titles, err := a.titles(r.Context(), ref, list)
		if err != nil {
			return nil, err
		}
		out[ref] = titles
	}
	return out, nil
}

// cell is a value shown in a list or a record: its text, the link of a foreign key, an image, a
// switch.
type cell struct {
	Text  string
	Link  string
	Image string
	// Toggle: a switch of the list (Field, On: its state, URL: where it posts).
	Toggle bool
	Field  string
	On     bool
	URL    string
}

func (a *req) cellOf(t *Table, name string, row Row, titles map[string]map[string]string) cell {
	v := row.Values[name]
	if name == t.Key {
		return cell{Text: formValue(Field{}, v)}
	}
	f, _ := t.Field(name)
	switch f.Type {
	case FK:
		if id := refKey(v); id != "" {
			c := cell{Text: refText(f, id, titles[f.Ref][id])}
			if _, ok := a.table(f.Ref); ok {
				c.Link = a.base() + "/" + f.Ref + "/" + url.PathEscape(id) + "/"
			}
			return c
		}
	case Image:
		if s, ok := v.(string); ok && s != "" {
			return cell{Image: a.imageURL(s), Text: s}
		}
	case Bool:
		if f.Toggle && t.Key != "" {
			on, _ := v.(bool)
			return cell{Toggle: true, Field: f.Name, On: on, Text: display(a.lang, f, v),
				URL: a.base() + "/" + t.Name + "/" + row.Key + "/toggle/" + f.Name}
		}
	}
	text := display(a.lang, f, v)
	if r := []rune(text); len(r) > 80 {
		text = string(r[:80]) + "…"
	}
	return cell{Text: text}
}

// ---- the index ----

type indexGroup struct {
	Title  string
	Tables []indexTable
}

type indexTable struct {
	Name, Plural, URL string
	Count             int64
}

type indexPage struct {
	Groups  []indexGroup
	Links   []Link
	Base    string
	Actions []actionView
	Done    string
	Error   string
}

func (a *req) handleIndex(w http.ResponseWriter, r *http.Request) {
	counts, err := a.counts(r.Context())
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	data := indexPage{Links: a.links, Base: a.base(), Done: a.doneText(nil, r.URL.Query().Get("done"))}
	for _, act := range a.actions {
		data.Actions = append(data.Actions, a.actionView(act, a.base()+"/"))
	}
	for _, t := range a.tables {
		if len(data.Groups) == 0 || data.Groups[len(data.Groups)-1].Title != t.Group {
			data.Groups = append(data.Groups, indexGroup{Title: t.Group})
		}
		g := &data.Groups[len(data.Groups)-1]
		g.Tables = append(g.Tables, indexTable{Name: t.Name, Plural: t.Plural, URL: a.base() + "/" + t.Name + "/", Count: counts[t.Name]})
	}
	if msg := r.Context().Value(indexErrorKey{}); msg != nil {
		data.Error, data.Done = msg.(string), ""
		a.render(w, r, http.StatusUnprocessableEntity, "index", a.m("title"), data)
		return
	}
	a.render(w, r, http.StatusOK, "index", a.m("title"), data)
}

type indexErrorKey struct{}

// handleIndexAction runs an action of the index (the form's "action"); a refusal is shown on the
// index (422).
func (a *req) handleIndexAction(w http.ResponseWriter, r *http.Request) {
	var act Action
	found := false
	for _, x := range a.actions {
		if x.Name == r.FormValue("action") {
			act, found = x, true
		}
	}
	if !found || act.Reveal != nil { // Reveal: only actions of a record
		http.NotFound(w, r)
		return
	}
	msg, err := a.run(r, act, "", nil)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	if msg != "" {
		a.handleIndex(w, r.WithContext(context.WithValue(r.Context(), indexErrorKey{}, msg)))
		return
	}
	http.Redirect(w, r, a.base()+"?done=a."+act.Name, http.StatusSeeOther)
}

// run checks the inputs of an action and runs it: the refusal to show ("" when it ran), or an
// error of the server.
// run: the action's inputs checked, then Run (or Reveal, its secret into *secret); the text of a
// refusal, else "".
func (a *req) run(r *http.Request, act Action, key string, secret *string) (string, error) {
	if err := r.ParseForm(); err != nil {
		return a.m("bad_form"), nil
	}
	in, errs := (&Table{Fields: act.Fields}).parse(r.PostForm, true)
	for _, f := range act.Fields {
		// An empty text is a value of a column; of an action, a missing input (unless Null or Default).
		if v, ok := in[f.Name]; ok && v != nil && *v == "" && !f.Null && !f.Default && errs[f.Name] == "" {
			errs[f.Name] = "err.required"
		}
	}
	if len(errs) > 0 {
		var parts []string
		for _, f := range act.Fields {
			if e := errs[f.Name]; e != "" {
				parts = append(parts, f.Title+": "+fieldError(a.lang, e))
			}
		}
		return strings.Join(parts, "; "), nil
	}
	var err error
	if act.Reveal != nil {
		*secret, err = act.Reveal(r.Context(), key, Input(in))
	} else {
		err = act.Run(r.Context(), key, Input(in))
	}
	var ae *Error
	if errors.As(err, &ae) {
		return a.errorText(ae), nil
	}
	return "", err
}

// ---- the list ----

type column struct{ Name, Title string }

type listRow struct {
	Key   string
	Link  string
	Site  string
	Cells []cell
}

type filter struct {
	Name, Title string
	Value       string
	// Options: a select (the choices, yes/no, the rows of a small table); none: an id input.
	Options []choice
}

type choice struct{ Value, Title string }

type listPage struct {
	Base    string
	Table   *Table
	Columns []column
	Rows    []listRow
	Search  string
	Filters []filter
	Total   int64
	Page    int
	Pages   int
	PrevURL string
	NextURL string
	// Back: this page (the switches return here).
	Back string
	Done string
}

func (a *req) handleList(w http.ResponseWriter, r *http.Request) {
	t, ok := a.tableOf(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	pageNo, _ := strconv.Atoi(q.Get("p"))
	pageNo = max(pageNo, 1)
	qu := query{Search: q.Get("q"), Filters: map[string]string{}, Offset: (pageNo - 1) * perPage, Limit: perPage}
	for _, name := range t.Filters {
		qu.Filters[name] = q.Get(name)
	}
	rows, total, err := a.list(r.Context(), t, qu)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	cols := t.List
	if t.Key != "" && (len(cols) == 0 || cols[0] != t.Key) {
		cols = append([]string{t.Key}, cols...)
	}
	titles, err := a.refTitles(r, t, rows, cols)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	data := listPage{Base: a.base(), Table: t, Search: qu.Search, Total: total, Page: pageNo,
		Pages: int(math.Max(1, math.Ceil(float64(total)/perPage))), Back: r.URL.RequestURI(), Done: a.doneText(t, q.Get("done"))}
	for _, name := range cols {
		title := "id"
		if f, ok := t.Field(name); ok {
			title = f.Title
		}
		data.Columns = append(data.Columns, column{Name: name, Title: title})
	}
	for _, row := range rows {
		lr := listRow{Key: row.Key, Site: row.link()}
		if t.Key != "" {
			lr.Link = a.base() + "/" + t.Name + "/" + row.Key + "/"
		}
		for _, name := range cols {
			lr.Cells = append(lr.Cells, a.cellOf(t, name, row, titles))
		}
		data.Rows = append(data.Rows, lr)
	}
	if data.Filters, err = a.filters(r, t, qu.Filters); err != nil {
		a.serverError(w, r, err)
		return
	}
	page := func(n int) string {
		v := url.Values{}
		for k, vals := range q {
			if k != "p" && k != "done" {
				v[k] = vals
			}
		}
		if n > 1 {
			v.Set("p", strconv.Itoa(n))
		}
		if len(v) == 0 {
			return r.URL.Path
		}
		return r.URL.Path + "?" + v.Encode()
	}
	if pageNo > 1 {
		data.PrevURL = page(pageNo - 1)
	}
	if pageNo < data.Pages {
		data.NextURL = page(pageNo + 1)
	}
	a.render(w, r, http.StatusOK, "list", t.Plural, data)
}

// filters are the filters of a list: a select of the choices, yes/no, the rows of a small table
// (at most 100), else an id input.
func (a *req) filters(r *http.Request, t *Table, values map[string]string) ([]filter, error) {
	var out []filter
	for _, name := range t.Filters {
		f, ok := t.Field(name)
		if !ok {
			continue
		}
		af := filter{Name: name, Title: f.Title, Value: values[name]}
		switch f.Type {
		case Select:
			for _, c := range f.Choices {
				af.Options = append(af.Options, choice{c.Value, c.Title})
			}
		case Bool:
			af.Options = []choice{{"true", a.m("yes")}, {"false", a.m("no")}}
		case FK:
			opts, err := a.options(r.Context(), f.Ref, "", 101)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return nil, err
			}
			if len(opts) <= 100 {
				for _, o := range opts {
					af.Options = append(af.Options, choice{o.ID, refText(f, o.ID, o.Title)})
				}
			}
		}
		out = append(out, af)
	}
	return out, nil
}

// handleOptions finds the rows of a table for the combobox of a foreign key.
func (a *req) handleOptions(w http.ResponseWriter, r *http.Request) {
	t, ok := a.tableOf(w, r)
	if !ok {
		return
	}
	opts, err := a.options(r.Context(), t.Name, httpx.OptionsQuery(r), 20)
	if errors.Is(err, ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	var out []httpx.Option
	for _, o := range opts {
		hint := "#" + o.ID
		if t.KeyUUID {
			hint = ""
		}
		out = append(out, httpx.Option{Value: o.ID, Label: o.Title, Hint: hint})
	}
	httpx.WriteOptions(w, out)
}

// ---- the record ----

type formField struct {
	Field Field
	// Value: the input's text; Text, Link: the read-only view (a foreign key's title and page);
	// Image: the picture of an Image field.
	Value   string
	Text    string
	Link    string
	Image   string
	Checked bool
	Error   string
	// Combobox: a foreign key edited with the combobox; OptionsURL: its options.
	Combobox   bool
	OptionsURL string
}

// Kind: the input of the field (text, textarea, json, number, bool, select, time, fk, image).
func (f formField) Kind() string {
	switch f.Field.Type {
	case Textarea:
		return "textarea"
	case JSON:
		return "json"
	case Int, Float:
		return "number"
	case Bool:
		return "bool"
	case Select:
		return "select"
	case Time:
		return "time"
	case FK:
		return "fk"
	}
	return "text"
}

// ReadOnly: shown, not an input.
func (f formField) ReadOnly() bool { return !f.Field.writable() }

type actionView struct {
	Name, Title, Confirm, URL string
	Fields                    []formField
}

// actionView: the form of an action posting to url.
func (a *req) actionView(act Action, url string) actionView {
	v := actionView{Name: act.Name, Title: act.Title, Confirm: act.Confirm, URL: url}
	for _, f := range act.Fields {
		ff := formField{Field: f}
		if f.Type == FK {
			if ref, ok := a.table(f.Ref); ok && ref.Key != "" {
				ff.Combobox, ff.OptionsURL = true, a.base()+"/"+f.Ref+"/options"
			}
		}
		v.Fields = append(v.Fields, ff)
	}
	return v
}

type recordPage struct {
	Base    string
	Table   *Table
	Key     string
	Site    string
	Create  bool
	Fields  []formField
	Actions []actionView
	Related []relatedView
	Error   string
	Done    string
	// Secret: what a Reveal action returned, shown once.
	Secret string
	Extra  template.HTML
}

// relatedView is a Related table on a record's page.
type relatedView struct {
	Base    string
	Title   string
	Table   string
	Columns []column
	Rows    []listRow
	Total   int64
	AllURL  string
	NewURL  string
	Delete  bool
	Back    string
}

func (a *req) related(r *http.Request, rel Related, key string) (relatedView, error) {
	t, ok := a.table(rel.Table)
	if !ok {
		return relatedView{}, fmt.Errorf("adminx: related table %q is not described", rel.Table)
	}
	rows, total, err := a.list(r.Context(), t, query{Filters: map[string]string{rel.Column: key}, Limit: 20})
	if err != nil {
		return relatedView{}, err
	}
	cols := t.List
	if t.Key != "" && (len(cols) == 0 || cols[0] != t.Key) {
		cols = append([]string{t.Key}, cols...)
	}
	titles, err := a.refTitles(r, t, rows, cols)
	if err != nil {
		return relatedView{}, err
	}
	q := url.Values{rel.Column: {key}}.Encode()
	v := relatedView{Base: a.base(), Title: rel.Title, Table: t.Name, Total: total, AllURL: a.base() + "/" + t.Name + "/?" + q,
		Delete: rel.Delete && !t.NoDelete && t.Key != "", Back: r.URL.Path}
	if !t.NoCreate && t.Key != "" {
		v.NewURL = a.base() + "/" + t.Name + "/new?" + q
	}
	for _, name := range cols {
		title := "id"
		if f, ok := t.Field(name); ok {
			title = f.Title
		}
		v.Columns = append(v.Columns, column{Name: name, Title: title})
	}
	for _, row := range rows {
		lr := listRow{Key: row.Key, Site: row.link()}
		if t.Key != "" {
			lr.Link = a.base() + "/" + t.Name + "/" + row.Key + "/"
		}
		for _, name := range cols {
			c := a.cellOf(t, name, row, titles)
			c.Toggle = false
			lr.Cells = append(lr.Cells, c)
		}
		v.Rows = append(v.Rows, lr)
	}
	return v, nil
}

func (a *req) formFields(r *http.Request, t *Table, row Row) ([]formField, error) {
	names := make([]string, len(t.Fields))
	for i, f := range t.Fields {
		names[i] = f.Name
	}
	titles, err := a.refTitles(r, t, []Row{row}, names)
	if err != nil {
		return nil, err
	}
	var out []formField
	for _, f := range t.Fields {
		v := row.Values[f.Name]
		ff := formField{Field: f, Value: formValue(f, v)}
		c := a.cellOf(t, f.Name, row, titles)
		ff.Link, ff.Image = c.Link, c.Image
		switch f.Type {
		case FK:
			if id := refKey(v); id != "" {
				ff.Text = titles[f.Ref][id]
			}
			if ref, ok := a.table(f.Ref); ok && ref.Key != "" {
				ff.Combobox, ff.OptionsURL = true, a.base()+"/"+f.Ref+"/options"
			}
		case Select:
			ff.Text = display(a.lang, f, v)
		default:
			ff.Text = display(a.lang, f, v)
		}
		if b, ok := v.(bool); ok {
			ff.Checked = b
		}
		out = append(out, ff)
	}
	return out, nil
}

func (a *req) recordData(r *http.Request, t *Table, row Row) (recordPage, error) {
	fields, err := a.formFields(r, t, row)
	if err != nil {
		return recordPage{}, err
	}
	data := recordPage{Base: a.base(), Table: t, Key: row.Key, Site: row.link(), Fields: fields, Done: a.doneText(t, r.URL.Query().Get("done"))}
	for _, act := range t.Actions {
		if act.Allowed == nil || act.Allowed(row) {
			data.Actions = append(data.Actions, a.actionView(act, a.base()+"/"+t.Name+"/"+row.Key+"/action/"+act.Name))
		}
	}
	for _, rel := range t.Related {
		v, err := a.related(r, rel, row.Key)
		if err != nil {
			return recordPage{}, err
		}
		data.Related = append(data.Related, v)
	}
	if t.Extra != nil {
		if data.Extra, err = t.Extra(r, row); err != nil {
			return recordPage{}, err
		}
	}
	return data, nil
}

func (a *req) handleRecord(w http.ResponseWriter, r *http.Request) {
	t, ok := a.tableOf(w, r)
	if !ok {
		return
	}
	row, err := a.get(r.Context(), t, r.PathValue("key"))
	if errors.Is(err, ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	data, err := a.recordData(r, t, row)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	a.render(w, r, http.StatusOK, "record", t.Title+" #"+row.Key, data)
}

func (a *req) handleNew(w http.ResponseWriter, r *http.Request) {
	t, ok := a.tableOf(w, r)
	if !ok {
		return
	}
	if t.NoCreate || t.Key == "" {
		http.NotFound(w, r)
		return
	}
	row := Row{Values: map[string]any{}}
	// Prefilled from the query (a link from a filtered list: ?user_id=3).
	for _, f := range t.Fields {
		if v := r.URL.Query().Get(f.Name); v != "" {
			row.Values[f.Name] = v
		}
	}
	fields, err := a.formFields(r, t, row)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	a.render(w, r, http.StatusOK, "record", t.Title+": "+a.m("new_record"), recordPage{Base: a.base(), Table: t, Create: true, Fields: fields})
}

func (a *req) handleCreate(w http.ResponseWriter, r *http.Request) {
	t, ok := a.tableOf(w, r)
	if !ok {
		return
	}
	if t.NoCreate || t.Key == "" {
		http.NotFound(w, r)
		return
	}
	a.write(w, r, t, "")
}

func (a *req) handleSave(w http.ResponseWriter, r *http.Request) {
	t, ok := a.tableOf(w, r)
	if !ok {
		return
	}
	if !t.Editable() {
		http.NotFound(w, r)
		return
	}
	if _, err := a.get(r.Context(), t, r.PathValue("key")); errors.Is(err, ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		a.serverError(w, r, err)
		return
	}
	a.write(w, r, t, r.PathValue("key"))
}

// write saves the form of a record (key "": creates one); errors show the form again (422).
func (a *req) write(w http.ResponseWriter, r *http.Request, t *Table, key string) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	create := key == ""
	vals, errs := t.parse(r.PostForm, create)
	for k, e := range errs {
		errs[k] = fieldError(a.lang, e)
	}
	var dbErr string
	if len(errs) == 0 && t.Check != nil {
		var fe FieldErrors
		var ae *Error
		switch err := t.Check(r.Context(), key, Input(vals)); {
		case errors.As(err, &fe):
			for k, e := range fe {
				errs[k] = a.tr(e)
			}
		case errors.As(err, &ae):
			dbErr = a.errorText(ae)
		case err != nil:
			a.serverError(w, r, err)
			return
		}
	}
	if len(errs) == 0 && dbErr == "" {
		saved, err := a.save(r.Context(), t, key, vals)
		var ae *Error
		switch {
		case err == nil:
			done := "saved"
			if create {
				done = "created"
			}
			http.Redirect(w, r, a.base()+"/"+t.Name+"/"+saved+"/?done="+done, http.StatusSeeOther)
			return
		case errors.As(err, &ae):
			if c, ok := t.Constraints[ae.constraint]; ok && ae.constraint != "" {
				if c.Field != "" {
					errs[c.Field] = a.tr(c.Message)
				} else {
					dbErr = a.tr(c.Message)
				}
			} else {
				dbErr = a.errorText(ae)
			}
		case errors.Is(err, ErrNotFound):
			http.NotFound(w, r)
			return
		default:
			a.serverError(w, r, err)
			return
		}
	}
	// The form again with what was typed and the errors.
	row := Row{Key: key, Values: map[string]any{}}
	if !create {
		cur, err := a.get(r.Context(), t, key)
		if err != nil {
			a.serverError(w, r, err)
			return
		}
		row = cur
	}
	data, err := a.recordData(r, t, row)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	data.Create, data.Done = create, ""
	for i := range data.Fields {
		f := data.Fields[i].Field
		if !f.writable() {
			continue
		}
		data.Fields[i].Value = r.PostForm.Get(f.Name)
		data.Fields[i].Checked = r.PostForm.Get(f.Name) != ""
		data.Fields[i].Error = errs[f.Name]
	}
	data.Error = dbErr
	if len(errs) > 0 && dbErr == "" {
		data.Error = a.m("form_errors")
	}
	title := t.Title + " #" + key
	if create {
		title = t.Title + ": " + a.m("new_record")
	}
	a.render(w, r, http.StatusUnprocessableEntity, "record", title, data)
}

func (a *req) handleDelete(w http.ResponseWriter, r *http.Request) {
	t, ok := a.tableOf(w, r)
	if !ok {
		return
	}
	err := a.remove(r.Context(), t, r.PathValue("key"))
	var ae *Error
	switch {
	case errors.Is(err, ErrNotFound):
		http.NotFound(w, r)
		return
	case errors.As(err, &ae):
		text := a.errorText(ae)
		if ae.key == "db.fk" && t.InUse != "" {
			text = a.tr(t.InUse)
		}
		a.refused(w, r, t, r.PathValue("key"), text)
		return
	case err != nil:
		a.serverError(w, r, err)
		return
	}
	http.Redirect(w, r, a.back(r, a.base()+"/"+t.Name+"/", "deleted"), http.StatusSeeOther)
}

// refused shows a record with a refusal (422); the record gone: the refusal alone.
func (a *req) refused(w http.ResponseWriter, r *http.Request, t *Table, key, text string) {
	row, err := a.get(r.Context(), t, key)
	if errors.Is(err, ErrNotFound) {
		http.Error(w, text, http.StatusUnprocessableEntity)
		return
	}
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	data, err := a.recordData(r, t, row)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	data.Error, data.Done = text, ""
	a.render(w, r, http.StatusUnprocessableEntity, "record", t.Title+" #"+key, data)
}

// handleToggle switches a boolean column of a row from the list (form field on: true / false).
func (a *req) handleToggle(w http.ResponseWriter, r *http.Request) {
	t, ok := a.tableOf(w, r)
	if !ok {
		return
	}
	on := r.FormValue("on") == "true"
	var err error
	if t.Check != nil {
		v := strconv.FormatBool(on)
		err = t.Check(r.Context(), r.PathValue("key"), Input{r.PathValue("field"): &v})
		var fe FieldErrors
		if errors.As(err, &fe) {
			var parts []string
			for _, e := range fe {
				parts = append(parts, e)
			}
			err = &Error{Message: strings.Join(parts, "; ")}
		}
	}
	if err == nil {
		err = a.toggle(r.Context(), t, r.PathValue("key"), r.PathValue("field"), on)
	}
	var ae *Error
	switch {
	case errors.Is(err, ErrNotFound):
		http.NotFound(w, r)
		return
	case errors.As(err, &ae):
		http.Error(w, a.errorText(ae), http.StatusUnprocessableEntity)
		return
	case err != nil:
		a.serverError(w, r, err)
		return
	}
	http.Redirect(w, r, a.back(r, a.base()+"/"+t.Name+"/", "saved"), http.StatusSeeOther)
}

// handleAction runs an action of a record; a refusal is shown on the record (422).
func (a *req) handleAction(w http.ResponseWriter, r *http.Request) {
	t, ok := a.tableOf(w, r)
	if !ok {
		return
	}
	act, ok := t.action(r.PathValue("action"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	key := r.PathValue("key")
	row, err := a.get(r.Context(), t, key)
	if errors.Is(err, ErrNotFound) || (err == nil && act.Allowed != nil && !act.Allowed(row)) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	var secret string
	msg, err := a.run(r, act, key, &secret)
	switch {
	case err != nil:
		a.serverError(w, r, err)
	case msg == "" && act.Reveal != nil:
		row, gerr := a.get(r.Context(), t, key)
		if gerr != nil {
			a.serverError(w, r, gerr)
			return
		}
		data, derr := a.recordData(r, t, row)
		if derr != nil {
			a.serverError(w, r, derr)
			return
		}
		data.Done, data.Secret = cmp.Or(act.Done, a.m("done.done")), secret
		w.Header().Set("Cache-Control", "no-store")
		a.render(w, r, http.StatusOK, "record", t.Title+" #"+key, data)
	case msg == "":
		http.Redirect(w, r, a.back(r, a.base()+"/"+t.Name+"/"+key+"/", "a."+act.Name), http.StatusSeeOther)
	default:
		row, gerr := a.get(r.Context(), t, key)
		if errors.Is(gerr, ErrNotFound) {
			http.Error(w, msg, http.StatusUnprocessableEntity)
			return
		}
		if gerr != nil {
			a.serverError(w, r, gerr)
			return
		}
		data, derr := a.recordData(r, t, row)
		if derr != nil {
			a.serverError(w, r, derr)
			return
		}
		data.Error, data.Done = msg, ""
		a.render(w, r, http.StatusUnprocessableEntity, "record", t.Title+" #"+key, data)
	}
}

// back is where a change returns: the form's "next" (a path of the administration) with done, or def.
func (a *req) back(r *http.Request, def, done string) string {
	next := r.FormValue("next")
	if next == "" || !strings.HasPrefix(next, a.base()+"/") || strings.HasPrefix(next, "//") {
		next = def
	}
	u, err := url.Parse(next)
	if err != nil {
		u, _ = url.Parse(def)
	}
	q := u.Query()
	q.Set("done", done)
	u.RawQuery = q.Encode()
	return u.String()
}

// doneText: the message after a change (?done=…; a.<name>: the action's Done of t, or of the index).
func (a *req) doneText(t *Table, code string) string {
	if name, ok := strings.CutPrefix(code, "a."); ok {
		acts := a.actions
		if t != nil {
			acts = t.Actions
		}
		for _, act := range acts {
			if act.Name == name && act.Done != "" {
				return act.Done
			}
		}
		return a.m("done.done")
	}
	switch code {
	case "saved", "created", "deleted", "done":
		return a.m("done." + code)
	}
	return ""
}
