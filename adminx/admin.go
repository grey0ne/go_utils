// Package adminx is the administration of a project: generic pages over the descriptions of its
// tables (the list with search, filters and pages; the record with its form; creation, deletion;
// switches of boolean columns right in the list; the project's own actions and parts of a record),
// in Russian, as the projects' administrations are. The project gives the tables, the database and
// its layout; it mounts the handler behind its own check of the administrators and its CSRF
// protection (every change is a POST):
//
//	admin := &adminx.Admin{DB: pool, Tables: tables, Base: "/admin", Page: s.adminPage}
//	mux.Handle("/admin/", s.requireAdmin(admin.Handler()))
//	mux.Handle("GET /admin", s.requireAdmin(admin.Handler()))
//
// The SQL is built only of the descriptions; every value of a request is a parameter.
package adminx

import (
	"bytes"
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

//go:embed templates/*.html assets/admin.css assets/admin.js
var files embed.FS

// cellData is what a cell of the list gets: the cell, its column and the row's link, the list's URL.
type cellData struct {
	Cell  cell
	Index int
	Link  string
	Back  string
}

var templates = template.Must(template.New("adminx").Funcs(template.FuncMap{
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
	Log     *slog.Logger

	once  sync.Once
	index map[string]*Table
}

const perPage = 50

func (a *Admin) base() string {
	if a.Base == "" {
		return "/admin"
	}
	return strings.TrimRight(a.Base, "/")
}

func (a *Admin) table(name string) (*Table, bool) {
	a.once.Do(func() {
		a.index = map[string]*Table{}
		for i := range a.Tables {
			a.index[a.Tables[i].Name] = &a.Tables[i]
		}
	})
	t, ok := a.index[name]
	return t, ok
}

// Handler serves the pages under Base.
func (a *Admin) Handler() http.Handler {
	b := a.base()
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+b, a.handleIndex)
	mux.HandleFunc("GET "+b+"/{$}", a.handleIndex)
	mux.HandleFunc("POST "+b, a.handleIndexAction)
	mux.HandleFunc("POST "+b+"/{$}", a.handleIndexAction)
	mux.Handle("GET "+b+"/admin.css", asset("assets/admin.css", "text/css; charset=utf-8"))
	mux.Handle("GET "+b+"/admin.js", asset("assets/admin.js", "text/javascript; charset=utf-8"))
	mux.Handle("GET "+b+"/combobox.js", httpx.Combobox)
	mux.HandleFunc("GET "+b+"/{table}/{$}", a.handleList)
	mux.HandleFunc("GET "+b+"/{table}/options", a.handleOptions)
	mux.HandleFunc("GET "+b+"/{table}/new", a.handleNew)
	mux.HandleFunc("POST "+b+"/{table}/new", a.handleCreate)
	mux.HandleFunc("GET "+b+"/{table}/{key}/{$}", a.handleRecord)
	mux.HandleFunc("POST "+b+"/{table}/{key}/{$}", a.handleSave)
	mux.HandleFunc("POST "+b+"/{table}/{key}/delete", a.handleDelete)
	mux.HandleFunc("POST "+b+"/{table}/{key}/toggle/{field}", a.handleToggle)
	mux.HandleFunc("POST "+b+"/{table}/{key}/action/{action}", a.handleAction)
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

func (a *Admin) render(w http.ResponseWriter, r *http.Request, status int, name, title string, data any) {
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, name, data); err != nil {
		a.serverError(w, r, err)
		return
	}
	a.Page(w, r, Page{Status: status, Title: title, Body: template.HTML(buf.String())})
}

func (a *Admin) serverError(w http.ResponseWriter, r *http.Request, err error) {
	if a.Log != nil {
		a.Log.Error("admin", "method", r.Method, "path", r.URL.Path, "err", err)
	}
	http.Error(w, "Internal Server Error", http.StatusInternalServerError)
}

func (a *Admin) tableOf(w http.ResponseWriter, r *http.Request) (*Table, bool) {
	t, ok := a.table(r.PathValue("table"))
	if !ok {
		http.NotFound(w, r)
	}
	return t, ok
}

// ---- values ----

// display is a value as text in a list or a read-only field ("" for NULL).
func display(f Field, v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case time.Time:
		return v.UTC().Format("2006-01-02 15:04")
	case bool:
		if v {
			return "да"
		}
		return "нет"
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
		return "(двоичные данные)"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func asInt64(v any) (int64, bool) {
	switch v := v.(type) {
	case int64:
		return v, true
	case int32:
		return int64(v), true
	case int16:
		return int64(v), true
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		return n, err == nil
	}
	return 0, false
}

func (a *Admin) imageURL(v string) string {
	if v == "" {
		return ""
	}
	if a.ImageURL != nil {
		return a.ImageURL(v)
	}
	return v
}

// refTitles names the rows the foreign keys of the rows point to: titles[table][id].
func (a *Admin) refTitles(r *http.Request, t *Table, rows []Row, cols []string) (map[string]map[int64]string, error) {
	ids := map[string][]int64{}
	for _, name := range cols {
		f, ok := t.Field(name)
		if !ok || f.Type != FK {
			continue
		}
		for _, row := range rows {
			if id, ok := asInt64(row.Values[name]); ok {
				ids[f.Ref] = append(ids[f.Ref], id)
			}
		}
	}
	out := map[string]map[int64]string{}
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

func (a *Admin) cellOf(t *Table, name string, row Row, titles map[string]map[int64]string) cell {
	v := row.Values[name]
	if name == t.Key {
		return cell{Text: formValue(Field{}, v)}
	}
	f, _ := t.Field(name)
	switch f.Type {
	case FK:
		if id, ok := asInt64(v); ok {
			text := "#" + strconv.FormatInt(id, 10)
			if title := titles[f.Ref][id]; title != "" {
				text = title + " (#" + strconv.FormatInt(id, 10) + ")"
			}
			c := cell{Text: text}
			if _, ok := a.table(f.Ref); ok {
				c.Link = a.base() + "/" + f.Ref + "/" + strconv.FormatInt(id, 10) + "/"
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
			return cell{Toggle: true, Field: f.Name, On: on, Text: display(f, v),
				URL: a.base() + "/" + t.Name + "/" + row.Key + "/toggle/" + f.Name}
		}
	}
	text := display(f, v)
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

func (a *Admin) handleIndex(w http.ResponseWriter, r *http.Request) {
	counts, err := a.counts(r.Context())
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	data := indexPage{Links: a.Links, Base: a.base(), Done: a.doneText(nil, r.URL.Query().Get("done"))}
	for _, act := range a.Actions {
		data.Actions = append(data.Actions, a.actionView(act, a.base()+"/"))
	}
	for _, t := range a.Tables {
		if len(data.Groups) == 0 || data.Groups[len(data.Groups)-1].Title != t.Group {
			data.Groups = append(data.Groups, indexGroup{Title: t.Group})
		}
		g := &data.Groups[len(data.Groups)-1]
		g.Tables = append(g.Tables, indexTable{Name: t.Name, Plural: t.Plural, URL: a.base() + "/" + t.Name + "/", Count: counts[t.Name]})
	}
	if msg := r.Context().Value(indexErrorKey{}); msg != nil {
		data.Error, data.Done = msg.(string), ""
		a.render(w, r, http.StatusUnprocessableEntity, "index", "Администрирование", data)
		return
	}
	a.render(w, r, http.StatusOK, "index", "Администрирование", data)
}

type indexErrorKey struct{}

// handleIndexAction runs an action of the index (the form's "action"); a refusal is shown on the
// index (422).
func (a *Admin) handleIndexAction(w http.ResponseWriter, r *http.Request) {
	var act Action
	found := false
	for _, x := range a.Actions {
		if x.Name == r.FormValue("action") {
			act, found = x, true
		}
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	msg, err := a.run(r, act, "")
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
func (a *Admin) run(r *http.Request, act Action, key string) (string, error) {
	if err := r.ParseForm(); err != nil {
		return "Неверная форма.", nil
	}
	in, errs := (&Table{Fields: act.Fields}).parse(r.PostForm, true)
	for _, f := range act.Fields {
		// An empty text is a value of a column; of an action, a missing input (unless Null or Default).
		if v, ok := in[f.Name]; ok && v != nil && *v == "" && !f.Null && !f.Default && errs[f.Name] == "" {
			errs[f.Name] = "Обязательное поле"
		}
	}
	if len(errs) > 0 {
		var parts []string
		for _, f := range act.Fields {
			if e := errs[f.Name]; e != "" {
				parts = append(parts, f.Title+": "+e)
			}
		}
		return strings.Join(parts, "; "), nil
	}
	err := act.Run(r.Context(), key, Input(in))
	var ae *Error
	if errors.As(err, &ae) {
		return ae.Message, nil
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

func (a *Admin) handleList(w http.ResponseWriter, r *http.Request) {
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
func (a *Admin) filters(r *http.Request, t *Table, values map[string]string) ([]filter, error) {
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
			af.Options = []choice{{"true", "да"}, {"false", "нет"}}
		case FK:
			opts, err := a.options(r.Context(), f.Ref, "", 101)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return nil, err
			}
			if len(opts) <= 100 {
				for _, o := range opts {
					af.Options = append(af.Options, choice{strconv.FormatInt(o.ID, 10), o.Title + " (#" + strconv.FormatInt(o.ID, 10) + ")"})
				}
			}
		}
		out = append(out, af)
	}
	return out, nil
}

// handleOptions finds the rows of a table for the combobox of a foreign key.
func (a *Admin) handleOptions(w http.ResponseWriter, r *http.Request) {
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
		out = append(out, httpx.Option{Value: strconv.FormatInt(o.ID, 10), Label: o.Title, Hint: "#" + strconv.FormatInt(o.ID, 10)})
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
func (a *Admin) actionView(act Action, url string) actionView {
	v := actionView{Name: act.Name, Title: act.Title, Confirm: act.Confirm, URL: url}
	for _, f := range act.Fields {
		ff := formField{Field: f}
		if f.Type == FK {
			if ref, ok := a.table(f.Ref); ok && ref.Key != "" && !ref.KeyUUID {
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
	Extra   template.HTML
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

func (a *Admin) related(r *http.Request, rel Related, key string) (relatedView, error) {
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

func (a *Admin) formFields(r *http.Request, t *Table, row Row) ([]formField, error) {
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
			if id, ok := asInt64(v); ok {
				ff.Text = titles[f.Ref][id]
			}
			if ref, ok := a.table(f.Ref); ok && ref.Key != "" && !ref.KeyUUID {
				ff.Combobox, ff.OptionsURL = true, a.base()+"/"+f.Ref+"/options"
			}
		case Select:
			ff.Text = display(f, v)
		default:
			ff.Text = display(f, v)
		}
		if b, ok := v.(bool); ok {
			ff.Checked = b
		}
		out = append(out, ff)
	}
	return out, nil
}

func (a *Admin) recordData(r *http.Request, t *Table, row Row) (recordPage, error) {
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

func (a *Admin) handleRecord(w http.ResponseWriter, r *http.Request) {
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

func (a *Admin) handleNew(w http.ResponseWriter, r *http.Request) {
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
	a.render(w, r, http.StatusOK, "record", t.Title+": новая запись", recordPage{Base: a.base(), Table: t, Create: true, Fields: fields})
}

func (a *Admin) handleCreate(w http.ResponseWriter, r *http.Request) {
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

func (a *Admin) handleSave(w http.ResponseWriter, r *http.Request) {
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
func (a *Admin) write(w http.ResponseWriter, r *http.Request, t *Table, key string) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	create := key == ""
	vals, errs := t.parse(r.PostForm, create)
	var dbErr string
	if len(errs) == 0 {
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
			dbErr = ae.Message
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
	if len(errs) > 0 {
		data.Error = "Исправьте ошибки в полях."
	}
	title := t.Title + " #" + key
	if create {
		title = t.Title + ": новая запись"
	}
	a.render(w, r, http.StatusUnprocessableEntity, "record", title, data)
}

func (a *Admin) handleDelete(w http.ResponseWriter, r *http.Request) {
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
		http.Error(w, ae.Message, http.StatusUnprocessableEntity)
		return
	case err != nil:
		a.serverError(w, r, err)
		return
	}
	http.Redirect(w, r, a.back(r, a.base()+"/"+t.Name+"/", "deleted"), http.StatusSeeOther)
}

// handleToggle switches a boolean column of a row from the list (form field on: true / false).
func (a *Admin) handleToggle(w http.ResponseWriter, r *http.Request) {
	t, ok := a.tableOf(w, r)
	if !ok {
		return
	}
	err := a.toggle(r.Context(), t, r.PathValue("key"), r.PathValue("field"), r.FormValue("on") == "true")
	var ae *Error
	switch {
	case errors.Is(err, ErrNotFound):
		http.NotFound(w, r)
		return
	case errors.As(err, &ae):
		http.Error(w, ae.Message, http.StatusUnprocessableEntity)
		return
	case err != nil:
		a.serverError(w, r, err)
		return
	}
	http.Redirect(w, r, a.back(r, a.base()+"/"+t.Name+"/", "saved"), http.StatusSeeOther)
}

// handleAction runs an action of a record; a refusal is shown on the record (422).
func (a *Admin) handleAction(w http.ResponseWriter, r *http.Request) {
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
	msg, err := a.run(r, act, key)
	switch {
	case err != nil:
		a.serverError(w, r, err)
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
func (a *Admin) back(r *http.Request, def, done string) string {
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
func (a *Admin) doneText(t *Table, code string) string {
	if name, ok := strings.CutPrefix(code, "a."); ok {
		acts := a.Actions
		if t != nil {
			acts = t.Actions
		}
		for _, act := range acts {
			if act.Name == name && act.Done != "" {
				return act.Done
			}
		}
		return "Готово."
	}
	switch code {
	case "saved":
		return "Сохранено."
	case "created":
		return "Запись создана."
	case "deleted":
		return "Запись удалена."
	case "done":
		return "Готово."
	}
	return ""
}
