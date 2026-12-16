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
package tokenpage

import (
	"bytes"
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/grey0ne/go_utils/apitoken"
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
	T   func(r *http.Request, text string) string
	Log *slog.Logger
}

//go:embed page.html
var files embed.FS

var tmpl = template.Must(template.New("page.html").ParseFS(files, "page.html"))

// Routes mounts the page on the mux at path: GET and POST path, POST path/{id}/delete, each
// through wrap (the project's session requirement; nil: none).
func (p *Page) Routes(mux *http.ServeMux, path string, wrap func(http.Handler) http.Handler) {
	if p.Caller == nil || p.Render == nil {
		panic("tokenpage: Caller and Render are required")
	}
	if wrap == nil {
		wrap = func(h http.Handler) http.Handler { return h }
	}
	if p.Base == "" {
		p.Base = path
	}
	mux.Handle("GET "+path, wrap(http.HandlerFunc(p.Show)))
	mux.Handle("POST "+path, wrap(http.HandlerFunc(p.Create)))
	mux.Handle("POST "+path+"/{id}/delete", wrap(http.HandlerFunc(p.Revoke)))
}

// view is what the template draws.
type view struct {
	T       map[string]string
	Intro   string
	Action  string
	MCPURL  string
	APIURL  string
	SpecURL string
	Tokens  []tokenView
	New     *created
	Name    string
	Error   string
	Extra   template.HTML
}

type tokenView struct {
	ID, Name, Confirm string
	Created, Used     template.HTML
}

type created struct {
	Name, Title, Secret, Command string
}

// Show is the page.
func (p *Page) Show(w http.ResponseWriter, r *http.Request) {
	p.render(w, r, http.StatusOK, view{})
}

// ShowStatus is the page with a status: the answer of a project's own form in Extra (422 for
// its refused values, the new secret of its own kind of token shown once).
func (p *Page) ShowStatus(w http.ResponseWriter, r *http.Request, status int) {
	p.render(w, r, status, view{})
}

// Create issues a token named by the form's name and shows it once.
func (p *Page) Create(w http.ResponseWriter, r *http.Request) {
	store, owner := p.Caller(r)
	t := messages[p.lang(r)]
	secret, tok, err := store.Create(r.Context(), owner, r.PostFormValue("name"))
	switch {
	case errors.Is(err, apitoken.ErrNameRequired):
		p.render(w, r, http.StatusUnprocessableEntity, view{Error: t["name_required"]})
		return
	case errors.Is(err, apitoken.ErrNameTooLong):
		name, _ := apitoken.NormalizeName(r.PostFormValue("name"))
		p.render(w, r, http.StatusUnprocessableEntity, view{Name: name, Error: t["name_too_long"]})
		return
	case err != nil:
		p.fail(w, r, err)
		return
	}
	p.log().Info("api token created", "owner", owner, "token", tok.ID)
	v := view{New: &created{Name: tok.Name, Secret: secret}}
	if p.MCPURL != "" {
		v.New.Command = ClaudeCommand(p.Name, p.MCPURL, secret)
	}
	p.render(w, r, http.StatusOK, v)
}

// Revoke deletes a token of the caller and goes back to the page.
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

func (p *Page) render(w http.ResponseWriter, r *http.Request, status int, v view) {
	store, owner := p.Caller(r)
	tokens, err := store.List(r.Context(), owner)
	if err != nil {
		p.fail(w, r, err)
		return
	}
	lang := p.lang(r)
	v.T = messages[lang]
	v.Intro = p.tr(r, p.Intro)
	v.Action = p.page(r)
	v.MCPURL, v.APIURL = p.MCPURL, strings.TrimSuffix(p.APIURL, "/")
	if v.APIURL != "" {
		v.SpecURL = v.APIURL + "/openapi.json"
	}
	for _, t := range tokens {
		tv := tokenView{ID: t.ID, Name: t.Name, Created: p.date(r, lang, t.CreatedAt),
			Used: template.HTML(template.HTMLEscapeString(v.T["unused"])), Confirm: strings.ReplaceAll(v.T["revoke_confirm"], "{name}", t.Name)}
		if t.LastUsedAt != nil {
			used := strings.ReplaceAll(template.HTMLEscapeString(v.T["used"]), "{date}", string(p.date(r, lang, *t.LastUsedAt)))
			tv.Used = template.HTML(used)
		}
		v.Tokens = append(v.Tokens, tv)
	}
	if v.New != nil {
		v.New.Title = strings.ReplaceAll(v.T["created_title"], "{name}", v.New.Name)
	}
	if p.Extra != nil {
		v.Extra = p.Extra(r)
	}
	var b bytes.Buffer
	if err := tmpl.Execute(&b, v); err != nil {
		p.fail(w, r, err)
		return
	}
	// Never cached: the page may show a new token.
	w.Header().Set("Cache-Control", "no-store")
	p.Render(w, r, status, v.T["title"], template.HTML(b.String()))
}

// page: the page's path in the request's language (Base and Path; without Base the request's
// path, …/{id}/delete cut off).
func (p *Page) page(r *http.Request) string {
	base := p.Base
	if base == "" {
		base = strings.TrimSuffix(r.URL.Path, "/")
		if r.PathValue("id") != "" {
			base = path.Dir(path.Dir(base))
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
// user scope (every directory), as mcpx.ClaudeCommand.
func ClaudeCommand(name, url, token string) string {
	return "claude mcp add --scope user --transport http " + name + " " + url + ` --header "Authorization: Bearer ` + token + `"`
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
