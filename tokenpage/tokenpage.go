// Package tokenpage is the page where a user issues and revokes the personal access tokens
// (apitoken) of a project's MCP endpoint and JSON API: the same page in every project, drawn in
// the project's layout with the service design system's components (card token-new, tokens,
// form card), its texts in ru, en and kk.
//
//	tp := &tokenpage.Page{
//		Name: "money", MCPURL: publicURL + "/mcp",
//		Intro: "Tokens.intro", T: func(r *http.Request, key string) string { return i18n.T(r.Context(), key) },
//		Caller: func(r *http.Request) (*apitoken.Store, string) { return st.Tokens(), userFrom(r.Context()).ID },
//		Render: func(w http.ResponseWriter, r *http.Request, status int, title string, body template.HTML) { … the layout … },
//	}
//	tp.Routes(mux, "/tokens", requireUser) // GET /tokens, POST /tokens, POST /tokens/{id}/delete
//
// Revoking asks first through hx-confirm: htmx on a boosted page, go_utils' shell.js elsewhere.
// The token is shown once, right after it is created (the page is rendered, not redirected);
// only its SHA-256 is stored. The forms post to the page's own path, so a path with a language
// prefix (/en/tokens) works as it is. Every request needs the project's session: Caller gives the
// store (Scoped to the session's organization when the tokens have a scope) and the owner.
//
// Every token is limited (apitoken permissions; the store needs a PermissionsColumn) to the
// operations ticked on the form, one by one: of Ops (the project's apix.Set) and More (surfaces of
// the project's own, e.g. /v1) — so that an agent gets only what it needs (the knowledge base read
// only, a triage agent the requests and their triage mark). The form only helps to tick them: a
// section's box ticks all of it, the buttons every reading operation, all or none (form.js, served
// at Base/form.js). A token never gets a permission of a kind ("read": every reading operation,
// apitoken.Read) — a token of those made before keeps it — nor the owner's full access.
//
// A token is given only what its owner may do: the form offers the operations whose role
// (apix.Op.Role, Set.HasRole; Permission.Role) the session's user has, and Create drops any other
// a form sends. A user who is not an administrator never sees the administrators' operations.
package tokenpage

import (
	"bytes"
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/grey0ne/go_utils/apitoken"
	"github.com/grey0ne/go_utils/apix"
)

// Page is a project's tokens page.
type Page struct {
	// Name of the MCP server in Claude Code (claude mcp add <Name> …): the project.
	Name string
	// MCPURL: the MCP endpoint (https://money.grey.one/mcp); "" when the tokens serve only the API.
	MCPURL string
	// APIURL: the JSON API's base (https://cloud.grey.one/api), its description at APIURL/openapi.json;
	// "" without an API.
	APIURL string
	// Intro: what a token gives an agent, the project's text (through T).
	Intro string
	// Caller: the store and the owner of the request's session (the project's middleware has
	// signed the user in).
	Caller func(r *http.Request) (store *apitoken.Store, owner string)
	// Render draws the page in the project's layout.
	Render func(w http.ResponseWriter, r *http.Request, status int, title string, body template.HTML)
	// Base: the page's path ("/tokens"; Routes sets it). Path gives it in the request's language
	// on a site with the language in the path (i18n: FromContext(r.Context()).Path; nil: as is):
	// the forms post there and a revoke goes back there.
	Base string
	Path func(r *http.Request, p string) string
	// Extra: the project's own part of the page after the tokens (optional).
	Extra func(r *http.Request) template.HTML
	// Lang: the request's language for the package's texts (ru, en, es, kk; nil or "": ru; another: en).
	Lang func(r *http.Request) string
	// Date writes a token's dates (nil: "14 дек 2026" in the page's language, UTC): a project's
	// own format or time zone.
	Date func(r *http.Request, t time.Time) template.HTML
	// T translates the project's texts (Intro) for the request (nil: as written).
	T func(r *http.Request, text string) string
	// Ops: the operations a token may be given (the set of the MCP endpoint and the API; required).
	Ops *apix.Set
	// More: permissions of the project's own surfaces besides Ops (Agent Platform's /v1), checked by
	// the project with apitoken.Permits.
	More []Permission
	Log  *slog.Logger
}

//go:embed list.html new.html token.html form.js
var files embed.FS

var tmpl = template.Must(template.New("").ParseFS(files, "*.html"))

// Routes mounts the page on the mux at path: GET and POST path, POST path/{id}/delete, each
// through wrap (the project's session requirement; nil: none).
func (p *Page) Routes(mux *http.ServeMux, path string, wrap func(http.Handler) http.Handler) {
	if p.Caller == nil || p.Render == nil || p.Ops == nil {
		panic("tokenpage: Caller, Render and Ops are required")
	}
	// Every permission is listed in its section: one without a group is a declaration's mistake.
	for _, m := range p.Ops.Metas() {
		if m.Group == "" {
			panic("tokenpage: operation " + m.Name + " has no Group (apix.Op.Group or apix.Group)")
		}
	}
	for _, m := range p.More {
		if m.Group == "" {
			panic("tokenpage: permission " + m.Name + " has no Group")
		}
		if m.Role != "" && p.Ops.HasRole == nil {
			panic("tokenpage: permission " + m.Name + " has the role " + m.Role + ": Ops needs HasRole")
		}
	}
	if wrap == nil {
		wrap = func(h http.Handler) http.Handler { return h }
	}
	if p.Base == "" {
		p.Base = path
	}
	mux.Handle("GET "+path, wrap(http.HandlerFunc(p.Show)))
	mux.HandleFunc("GET "+path+"/form.js", serveScript)
	mux.Handle("GET "+path+"/new", wrap(http.HandlerFunc(p.New)))
	mux.Handle("POST "+path, wrap(http.HandlerFunc(p.Create)))
	mux.Handle("GET "+path+"/{id}", wrap(http.HandlerFunc(p.Get)))
	mux.Handle("POST "+path+"/{id}/delete", wrap(http.HandlerFunc(p.Revoke)))
}

// serveScript: form.js, the same for everyone (no session needed).
func serveScript(w http.ResponseWriter, r *http.Request) {
	b, _ := files.ReadFile("form.js")
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(b)
}

// The pages: the list (GET Base), the new token's form (GET Base/new, POST Base), a token's page
// (GET Base/{id}: its permissions by section, revoke) — the secret shown once on it right after it
// is created (the answer of POST Base, rendered, not redirected).
const (
	pageList  = "list.html"
	pageNew   = "new.html"
	pageToken = "token.html"
)

// view is what the templates draw.
type view struct {
	T       map[string]string
	Intro   string
	List    string // the list's path in the request's language
	MCPURL  string
	APIURL  string
	SpecURL string
	Extra   template.HTML
	// The list.
	Tokens []tokenView
	// The form: the refused values, the operations by section, its script's path.
	Name   string
	Error  string
	Groups []groupView
	Script string
	chosen []string
	// A token's page; New: it was created by this request (the secret shown once).
	Token  *tokenView
	New    *created
	Reads  bool // its permissions include every reading operation (a token made before they were given one by one)
	Others []string
}

type tokenView struct {
	ID, Name, Confirm, Access string
	Created, Used             template.HTML
	LastUsed                  template.HTML // the date alone, or "never" (a token's page)
}

type created struct {
	Title, Secret, Command string
}

// Permission: a permission of More.
type Permission struct {
	Name  string // snake_case, as an operation's
	Title string // what it gives, in the page's language (through T)
	Group string // its section, as an operation's Group (through T)
	Read  bool   // it changes nothing: ticked by the form's "every reading operation"
	// Role: the role the owner needs (Ops.HasRole), as an operation's Role; "": every user.
	Role string
}

// groupView: the permissions of a section, in the order declared.
type groupView struct {
	Title string
	Ops   []opView
}

type opView struct {
	Name, Title string
	Read        bool
	Checked     bool
}

// Show is the list.
func (p *Page) Show(w http.ResponseWriter, r *http.Request) {
	p.render(w, r, http.StatusOK, pageList, view{})
}

// ShowStatus is the list with a status: the answer of a project's own form in Extra (422 for its
// refused values, the new secret of its own kind of token shown once).
func (p *Page) ShowStatus(w http.ResponseWriter, r *http.Request, status int) {
	p.render(w, r, status, pageList, view{})
}

// New is the new token's form.
func (p *Page) New(w http.ResponseWriter, r *http.Request) {
	p.render(w, r, http.StatusOK, pageNew, view{})
}

// Get is a token's page (404: another's or unknown).
func (p *Page) Get(w http.ResponseWriter, r *http.Request) {
	store, owner := p.Caller(r)
	tok, err := store.Get(r.Context(), owner, r.PathValue("id"))
	if errors.Is(err, apitoken.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		p.fail(w, r, err)
		return
	}
	p.render(w, r, http.StatusOK, pageToken, p.tokenPage(r, tok, nil))
}

// Create issues a token named by the form's name, with the ticked operations, and shows its page with
// the secret once; a refused form comes back with the values (422).
func (p *Page) Create(w http.ResponseWriter, r *http.Request) {
	store, owner := p.Caller(r)
	t := messages[p.lang(r)]
	_ = r.ParseForm() // a malformed body: an empty form, refused below
	if !store.HasPermissions() {
		p.fail(w, r, errors.New("tokenpage: the store has no PermissionsColumn"))
		return
	}
	perms, ok := p.permissions(r, p.available(r))
	again := view{Name: strings.Join(strings.Fields(r.PostFormValue("name")), " "), chosen: r.PostForm["op"]}
	if !ok {
		again.Error = t["ops_required"]
		p.render(w, r, http.StatusUnprocessableEntity, pageNew, again)
		return
	}
	secret, tok, err := store.CreateWith(r.Context(), owner, r.PostFormValue("name"), perms)
	switch {
	case errors.Is(err, apitoken.ErrNameRequired):
		again.Error = t["name_required"]
		p.render(w, r, http.StatusUnprocessableEntity, pageNew, again)
		return
	case errors.Is(err, apitoken.ErrNameTooLong):
		again.Error = t["name_too_long"]
		p.render(w, r, http.StatusUnprocessableEntity, pageNew, again)
		return
	case err != nil:
		p.fail(w, r, err)
		return
	}
	p.log().Info("api token created", "owner", owner, "token", tok.ID, "permissions", strings.Join(tok.Permissions, ","))
	c := &created{Title: strings.ReplaceAll(t["created_title"], "{name}", tok.Name), Secret: secret}
	if p.MCPURL != "" {
		c.Command = ClaudeCommand(p.Name, p.MCPURL, secret)
	}
	p.render(w, r, http.StatusOK, pageToken, p.tokenPage(r, tok, c))
}

// Revoke deletes a token of the caller and goes back to the list.
func (p *Page) Revoke(w http.ResponseWriter, r *http.Request) {
	store, owner := p.Caller(r)
	err := store.Revoke(r.Context(), owner, r.PathValue("id"))
	if errors.Is(err, apitoken.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		p.fail(w, r, err)
		return
	}
	p.log().Info("api token revoked", "owner", owner, "token", r.PathValue("id"))
	http.Redirect(w, r, p.page(r), http.StatusSeeOther)
}

// available: the permissions the session's user may give (the operations and those of More
// whose role they have).
func (p *Page) available(r *http.Request) func(name string) bool {
	store, owner := p.Caller(r)
	can, err := p.Ops.AvailableTo(r.Context(), owner, store.Scope())
	if err != nil && apix.AsError(err) == nil {
		p.log().Error("tokens page: authorize", "owner", owner, "err", err)
	}
	ok := map[string]bool{}
	for _, m := range p.Ops.Metas() {
		ok[m.Name] = can(m)
	}
	for _, m := range p.More {
		ok[m.Name] = can(apix.Meta{Name: m.Name, Role: m.Role})
	}
	return func(name string) bool { return ok[name] }
}

// permissions of the form: the ticked operations (none: not ok). Names that are not of Ops or More
// ("read" among them), or not available to the user, are dropped.
func (p *Page) permissions(r *http.Request, available func(name string) bool) (apitoken.Permissions, bool) {
	known := map[string]bool{}
	for _, m := range p.Ops.Metas() {
		known[m.Name] = available(m.Name)
	}
	for _, m := range p.More {
		known[m.Name] = available(m.Name)
	}
	var ops apitoken.Permissions
	for _, o := range r.PostForm["op"] {
		if known[o] {
			ops = append(ops, o)
		}
	}
	return ops, len(ops) > 0
}

// summary: what a token may do, in short (the list, its page).
func summary(lang string, perms apitoken.Permissions) string {
	t := messages[lang]
	n, reads := 0, false
	for _, e := range perms {
		if e == apitoken.Read {
			reads = true
		} else {
			n++
		}
	}
	switch {
	case n == 0 && !reads:
		return t["access_none"]
	case n == 0:
		return t["access_read"]
	case reads:
		return strings.ReplaceAll(t["access_read_plus"], "{ops}", count(lang, n))
	}
	return count(lang, n)
}

// count: "3 операции", "5 operations".
func count(lang string, n int) string {
	t := messages[lang]
	key := "ops_many"
	switch lang {
	case "ru":
		switch m10, m100 := n%10, n%100; {
		case m10 == 1 && m100 != 11:
			key = "ops_one"
		case m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14):
			key = "ops_few"
		}
	case "kk":
	default:
		if n == 1 {
			key = "ops_one"
		}
	}
	return strconv.Itoa(n) + " " + t[key]
}

// sections: the operations of Ops and More by section, in the order declared; keep (nil: all)
// limits them to those it holds.
func (p *Page) sections(r *http.Request, keep func(name string) bool, checked map[string]bool) []groupView {
	var out []groupView
	at := map[string]int{}
	add := func(group string, o opView) {
		if keep != nil && !keep(o.Name) {
			return
		}
		i, ok := at[group]
		if !ok {
			i, at[group] = len(out), len(out)
			out = append(out, groupView{Title: p.tr(r, group)})
		}
		out[i].Ops = append(out[i].Ops, o)
	}
	for _, m := range p.Ops.Metas() {
		add(m.Group, opView{Name: m.Name, Title: m.Title, Read: m.Kind == apix.Read, Checked: checked[m.Name]})
	}
	for _, m := range p.More {
		add(m.Group, opView{Name: m.Name, Title: p.tr(r, m.Title), Read: m.Read, Checked: checked[m.Name]})
	}
	return out
}

// tokenPage: a token's page — its permissions by section (every reading operation as one line;
// names no operation has any more apart).
func (p *Page) tokenPage(r *http.Request, tok apitoken.Token, c *created) view {
	lang := p.lang(r)
	tv := p.tokenView(r, lang, tok)
	v := view{Token: &tv, New: c}
	held := map[string]bool{}
	for _, e := range tok.Permissions {
		held[e] = true
	}
	v.Reads = held[apitoken.Read]
	v.Groups = p.sections(r, func(name string) bool { return held[name] }, nil)
	known := map[string]bool{apitoken.Read: true}
	for _, m := range p.Ops.Metas() {
		known[m.Name] = true
	}
	for _, m := range p.More {
		known[m.Name] = true
	}
	for _, e := range tok.Permissions {
		if !known[e] {
			v.Others = append(v.Others, e)
		}
	}
	return v
}

func (p *Page) tokenView(r *http.Request, lang string, t apitoken.Token) tokenView {
	msgs := messages[lang]
	tv := tokenView{ID: t.ID, Name: t.Name, Created: p.date(r, lang, t.CreatedAt), Access: summary(lang, t.Permissions),
		Used: template.HTML(template.HTMLEscapeString(msgs["unused"])), Confirm: strings.ReplaceAll(msgs["revoke_confirm"], "{name}", t.Name)}
	tv.LastUsed = tv.Used
	if t.LastUsedAt != nil {
		tv.LastUsed = p.date(r, lang, *t.LastUsedAt)
		tv.Used = template.HTML(strings.ReplaceAll(template.HTMLEscapeString(msgs["used"]), "{date}", string(tv.LastUsed)))
	}
	return tv
}

func (p *Page) render(w http.ResponseWriter, r *http.Request, status int, name string, v view) {
	lang := p.lang(r)
	v.T = messages[lang]
	v.Intro = p.tr(r, p.Intro)
	v.List = p.page(r)
	v.MCPURL, v.APIURL = p.MCPURL, strings.TrimSuffix(p.APIURL, "/")
	if v.APIURL != "" {
		v.SpecURL = v.APIURL + "/openapi.json"
	}
	title := v.T["title"]
	switch name {
	case pageList:
		store, owner := p.Caller(r)
		tokens, err := store.List(r.Context(), owner)
		if err != nil {
			p.fail(w, r, err)
			return
		}
		for _, t := range tokens {
			v.Tokens = append(v.Tokens, p.tokenView(r, lang, t))
		}
		if p.Extra != nil {
			v.Extra = p.Extra(r)
		}
	case pageNew:
		title = v.T["new_title"]
		v.Script = v.List + "/form.js"
		checked := map[string]bool{}
		for _, o := range v.chosen {
			checked[o] = true
		}
		v.Groups = p.sections(r, p.available(r), checked)
	case pageToken:
		title = v.Token.Name
	}
	var b bytes.Buffer
	if err := tmpl.ExecuteTemplate(&b, name, v); err != nil {
		p.fail(w, r, err)
		return
	}
	// Never cached: a page may show a new token.
	w.Header().Set("Cache-Control", "no-store")
	p.Render(w, r, status, title, template.HTML(b.String()))
}

// page: the page's path in the request's language (Base and Path; without Base the request's
// path, …/new, …/{id} and …/{id}/delete cut off).
func (p *Page) page(r *http.Request) string {
	base := p.Base
	if base == "" {
		base = strings.TrimSuffix(r.URL.Path, "/")
		switch {
		case strings.HasSuffix(base, "/delete"):
			base = path.Dir(path.Dir(base))
		case r.PathValue("id") != "", strings.HasSuffix(base, "/new"):
			base = path.Dir(base)
		}
	}
	if p.Path != nil {
		return p.Path(r, base)
	}
	return base
}

func (p *Page) fail(w http.ResponseWriter, r *http.Request, err error) {
	p.log().Error("tokens page", "path", r.URL.Path, "err", err)
	http.Error(w, messages[p.lang(r)]["internal"], http.StatusInternalServerError)
}

func (p *Page) log() *slog.Logger {
	if p.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return p.Log
}

func (p *Page) lang(r *http.Request) string {
	l := ""
	if p.Lang != nil {
		l = p.Lang(r)
	}
	switch {
	case l == "":
		return "ru"
	case messages[l] != nil:
		return l
	}
	return "en"
}

func (p *Page) tr(r *http.Request, s string) string {
	if p.T == nil || s == "" {
		return s
	}
	return p.T(r, s)
}

// ClaudeCommand is the command that connects Claude Code to an MCP endpoint with a token, in the
// user scope (every directory), as mcpx.ClaudeCommand. It removes a connection of the same name
// first: a new token replaces the old one (claude mcp add refuses a name that exists).
func ClaudeCommand(name, url, token string) string {
	return "claude mcp remove --scope user " + name + " 2>/dev/null; " +
		"claude mcp add --scope user --transport http " + name + " " + url + ` --header "Authorization: Bearer ` + token + `"`
}

func (p *Page) date(r *http.Request, lang string, t time.Time) template.HTML {
	if p.Date != nil {
		return p.Date(r, t)
	}
	return template.HTML(template.HTMLEscapeString(date(lang, t)))
}

var months = map[string][]string{
	"es": {"ene", "feb", "mar", "abr", "may", "jun", "jul", "ago", "sept", "oct", "nov", "dic"},
	"ru": {"янв", "фев", "мар", "апр", "мая", "июн", "июл", "авг", "сен", "окт", "ноя", "дек"},
	"kk": {"қаң", "ақп", "нау", "сәу", "мам", "мау", "шіл", "там", "қыр", "қаз", "қар", "жел"},
}

// date: "14 дек 2026", "14 dic 2026", "Dec 14, 2026" (UTC).
func date(lang string, t time.Time) string {
	t = t.UTC()
	if m := months[lang]; m != nil {
		return t.Format("2") + " " + m[t.Month()-1] + " " + t.Format("2006")
	}
	return t.Format("Jan 2, 2006")
}
