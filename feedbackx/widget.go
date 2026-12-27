package feedbackx

import (
	"bytes"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/grey0ne/go_utils/httpx"
)

// Widget is the feedback form of a service's pages: a button in the shell's head opens a dialog
// (httpx.Dialog: the page has the #dialog element and dialog.js) with one field; the form posts to
// the service's own backend, which sends the message with the signed-in user's Grey ID identity
// (Client.Send). Only users with a Grey ID account see the button; the routes answer 404 to
// anyone else, and to everyone while the client has no key.
//
//	fb := &feedbackx.Widget{Client: feedbackx.New(feedbackx.ConfigFromEnv()), Path: "/feedback",
//		User: func(r *http.Request) (feedbackx.User, bool) { … the session's user … },
//		Lang: func(r *http.Request) string { … the page's language … }, Log: log}
//	fb.Routes(mux)                     // behind the site's CSRF protection (a POST of the cookie session)
//	{{.Feedback}}                      // in .shell-head, after the brand: fb.Button(r)
type Widget struct {
	Client *Client
	// Path of the form's routes (default "/feedback").
	Path string
	// User: the request's signed-in user with a Grey ID account; false hides the widget.
	User func(*http.Request) (User, bool)
	// Lang: the page's language (ru, en, es, kk; another gets English; nil: ru).
	Lang func(*http.Request) string
	Log  *slog.Logger
}

func (w *Widget) path() string {
	if w.Path == "" {
		return "/feedback"
	}
	return w.Path
}

func (w *Widget) user(r *http.Request) (User, bool) {
	if !w.Client.Enabled() || w.User == nil {
		return User{}, false
	}
	u, ok := w.User(r)
	return u, ok && u.Sub != ""
}

func (w *Widget) texts(r *http.Request) texts {
	lang := "ru"
	if w.Lang != nil {
		lang = w.Lang(r)
	}
	if t, ok := allTexts[lang]; ok {
		return t
	}
	return allTexts["en"]
}

func (w *Widget) lang(r *http.Request) string {
	if w.Lang == nil {
		return "ru"
	}
	return w.Lang(r)
}

// Routes mounts GET and POST of the form on mux.
func (w *Widget) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+w.path(), w.handleForm)
	mux.HandleFunc("POST "+w.path(), w.handleSend)
}

// Button is the opener for the shell's head: empty for a visitor who may not write.
func (w *Widget) Button(r *http.Request) template.HTML {
	if _, ok := w.user(r); !ok {
		return ""
	}
	return w.render("button", view{T: w.texts(r), Path: w.path()})
}

type view struct {
	T       texts
	Path    string
	Text    string
	PageURL string
	Error   string
	MineURL string
	Max     int
}

func (w *Widget) render(name string, v view) template.HTML {
	var b bytes.Buffer
	if err := tmpl.ExecuteTemplate(&b, name, v); err != nil {
		if w.Log != nil {
			w.Log.Error("feedback widget", "template", name, "err", err)
		}
		return ""
	}
	return template.HTML(b.String()) //nolint:gosec // html/template escaped it
}

func (w *Widget) write(rw http.ResponseWriter, name string, v view) {
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-store")
	_, _ = rw.Write([]byte(w.render(name, v)))
}

func (w *Widget) handleForm(rw http.ResponseWriter, r *http.Request) {
	if _, ok := w.user(r); !ok || !httpx.InDialog(r) {
		http.NotFound(rw, r)
		return
	}
	w.write(rw, "form", view{T: w.texts(r), Path: w.path(), PageURL: pageURL(r.Header.Get("HX-Current-URL")), Max: MaxText})
}

func (w *Widget) handleSend(rw http.ResponseWriter, r *http.Request) {
	u, ok := w.user(r)
	if !ok {
		http.NotFound(rw, r)
		return
	}
	t := w.texts(r)
	v := view{T: t, Path: w.path(), Text: r.PostFormValue("text"), PageURL: pageURL(r.PostFormValue("page_url")), Max: MaxText}
	text := strings.TrimSpace(v.Text)
	switch {
	case text == "":
		v.Error = t.Empty
	case utf8.RuneCountInString(text) > MaxText:
		v.Error = t.TooLong
	}
	if v.Error != "" {
		w.write(rw, "form", v)
		return
	}
	sent, err := w.Client.Send(r.Context(), Message{User: u, Text: text, Lang: w.lang(r), PageURL: v.PageURL})
	switch {
	case errors.Is(err, ErrRateLimited):
		v.Error = t.RateLimited
	case errors.Is(err, ErrInvalid):
		v.Error = t.TooLong
	case err != nil:
		if w.Log != nil {
			w.Log.Error("feedback: sending a message", "err", err)
		}
		v.Error = t.Failed
	}
	if v.Error != "" {
		w.write(rw, "form", v)
		return
	}
	mine := sent.MineURL
	if mine == "" {
		mine = w.Client.MineURL()
	}
	w.write(rw, "sent", view{T: t, MineURL: mine})
}

// pageURL keeps an http(s) URL of at most 2000 bytes, without its fragment.
func pageURL(s string) string {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	u.Fragment, u.User = "", nil
	if out := u.String(); len(out) <= 2000 {
		return out
	}
	return ""
}

// The icon: a speech bubble in the colour of the text.
const bubble = `<svg viewBox="0 0 24 24" width="18" height="18" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round"><path d="M4 5.5A1.5 1.5 0 0 1 5.5 4h13A1.5 1.5 0 0 1 20 5.5v9a1.5 1.5 0 0 1-1.5 1.5H10l-4.5 4v-4h0A1.5 1.5 0 0 1 4 14.5z"/></svg>`

var tmpl = template.Must(template.New("feedback").Funcs(template.FuncMap{"bubble": func() template.HTML { return bubble }}).Parse(`
{{define "button"}}<button type="button" class="shell-feedback-button" hx-get="{{.Path}}" hx-target="#dialog" aria-haspopup="dialog" aria-label="{{.T.Button}}" title="{{.T.Button}}">{{bubble}}</button>{{end}}

{{define "head"}}<header class="dialog-head"><h2 id="dialog-title">{{.T.Title}}</h2>
  <button type="button" class="dialog-close" data-dialog-close aria-label="{{.T.Close}}">×</button></header>{{end}}

{{define "form"}}{{template "head" .}}
<form class="form" method="post" action="{{.Path}}" hx-post="{{.Path}}" hx-target="#dialog">
  {{with .Error}}<div class="form-error" role="alert">{{.}}</div>{{end}}
  <input type="hidden" name="page_url" value="{{.PageURL}}">
  <label class="field"><span>{{.T.Label}}</span>
    <textarea name="text" rows="6" maxlength="{{.Max}}" required autofocus>{{.Text}}</textarea>
    <span class="hint">{{.T.Hint}}</span></label>
  <div class="form-actions"><button class="button primary">{{.T.Send}}</button>
    <button type="button" class="button" data-dialog-close>{{.T.Cancel}}</button></div>
</form>{{end}}

{{define "sent"}}{{template "head" .}}
<div class="notice success" role="status">{{.T.Thanks}}</div>
<p><a href="{{.MineURL}}" target="_blank" rel="noopener">{{.T.Mine}}</a></p>
<div class="form-actions"><button type="button" class="button" data-dialog-close autofocus>{{.T.Close}}</button></div>{{end}}
`))

type texts struct {
	Button, Title, Label, Hint, Send, Cancel, Close, Thanks, Mine, Empty, TooLong, RateLimited, Failed string
}

var allTexts = map[string]texts{
	"ru": {
		Button: "Обратная связь", Title: "Обратная связь", Label: "Что хотите сказать команде?",
		Hint: "Идея, ошибка, вопрос. Ответ и статус появятся в Feedback: войдите туда с тем же Grey ID.",
		Send: "Отправить", Cancel: "Отмена", Close: "Закрыть",
		Thanks: "Спасибо! Сообщение отправлено команде.", Mine: "Мои сообщения в Feedback",
		Empty: "Напишите сообщение.", TooLong: "Сообщение слишком длинное.",
		RateLimited: "Сегодня вы отправили слишком много сообщений: попробуйте завтра.",
		Failed:      "Не удалось отправить сообщение. Попробуйте ещё раз позже.",
	},
	"en": {
		Button: "Feedback", Title: "Feedback", Label: "What would you like to tell the team?",
		Hint: "An idea, a bug, a question. The answer and the status will be in Feedback: sign in there with the same Grey ID.",
		Send: "Send", Cancel: "Cancel", Close: "Close",
		Thanks: "Thank you! The message has been sent to the team.", Mine: "My messages in Feedback",
		Empty: "Write a message.", TooLong: "The message is too long.",
		RateLimited: "You have sent too many messages today: try again tomorrow.",
		Failed:      "The message could not be sent. Please try again later.",
	},
	"es": {
		Button: "Comentarios", Title: "Comentarios", Label: "¿Qué quiere decirle al equipo?",
		Hint: "Una idea, un error, una pregunta. La respuesta y el estado estarán en Feedback: entre allí con el mismo Grey ID.",
		Send: "Enviar", Cancel: "Cancelar", Close: "Cerrar",
		Thanks: "¡Gracias! El mensaje se ha enviado al equipo.", Mine: "Mis mensajes en Feedback",
		Empty: "Escriba un mensaje.", TooLong: "El mensaje es demasiado largo.",
		RateLimited: "Hoy ha enviado demasiados mensajes: inténtelo mañana.",
		Failed:      "No se pudo enviar el mensaje. Inténtelo de nuevo más tarde.",
	},
	"kk": {
		Button: "Кері байланыс", Title: "Кері байланыс", Label: "Командаға не айтқыңыз келеді?",
		Hint: "Идея, қате, сұрақ. Жауап пен күйі Feedback-те болады: сол Grey ID арқылы кіріңіз.",
		Send: "Жіберу", Cancel: "Бас тарту", Close: "Жабу",
		Thanks: "Рақмет! Хабарлама командаға жіберілді.", Mine: "Feedback-тегі хабарламаларым",
		Empty: "Хабарлама жазыңыз.", TooLong: "Хабарлама тым ұзын.",
		RateLimited: "Бүгін тым көп хабарлама жібердіңіз: ертең қайталап көріңіз.",
		Failed:      "Хабарламаны жіберу мүмкін болмады. Кейінірек қайталап көріңіз.",
	},
}
