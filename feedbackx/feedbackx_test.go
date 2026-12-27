package feedbackx_test

import (
	"testing/fstest"

	"context"
	"errors"
	"github.com/grey0ne/go_utils/i18n"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/grey0ne/go_utils/feedbackx"
	"github.com/grey0ne/go_utils/feedbackx/feedbacktest"
)

func TestSend(t *testing.T) {
	f := feedbacktest.New().Start(t)
	c := feedbackx.New(feedbackx.Config{URL: f.URL + "/", Key: feedbacktest.Token})
	if !c.Enabled() {
		t.Fatal("a client with a key is off")
	}
	sent, err := c.Send(context.Background(), feedbackx.Message{
		User: feedbackx.User{Sub: "sub-1", Email: "ada@example.com"}, Text: "The chat is slow", Lang: "ru", PageURL: "https://ap.example/chat"})
	if err != nil || sent.ID != 1 || !strings.HasSuffix(sent.URL, "/requests/1") || !strings.HasSuffix(sent.MineURL, "/my") {
		t.Fatalf("send: %+v %v", sent, err)
	}
	got := f.Messages()
	if len(got) != 1 || got[0].User.Sub != "sub-1" || got[0].User.Email != "ada@example.com" || got[0].Text != "The chat is slow" ||
		got[0].Lang != "ru" || got[0].PageURL != "https://ap.example/chat" {
		t.Fatalf("the fake took %+v", got)
	}
	if c.MineURL() != f.URL+"/my" {
		t.Fatalf("mine: %s", c.MineURL())
	}

	if _, err := feedbackx.New(feedbackx.Config{URL: f.URL, Key: "fbk_other"}).Send(context.Background(),
		feedbackx.Message{User: feedbackx.User{Sub: "s"}, Text: "x"}); !errors.Is(err, feedbackx.ErrUnauthorized) {
		t.Fatalf("another key: %v", err)
	}
	if _, err := c.Send(context.Background(), feedbackx.Message{User: feedbackx.User{Sub: "s"}, Text: "  "}); !errors.Is(err, feedbackx.ErrInvalid) {
		t.Fatalf("empty: %v", err)
	}
	if _, err := c.Send(context.Background(), feedbackx.Message{Text: "x"}); err == nil {
		t.Fatal("no sub: sent")
	}
	f.Do(func() { f.Limit = 1 })
	if _, err := c.Send(context.Background(), feedbackx.Message{User: feedbackx.User{Sub: "sub-1"}, Text: "again"}); !errors.Is(err, feedbackx.ErrRateLimited) {
		t.Fatalf("past the limit: %v", err)
	}
	f.Fail("POST /api/messages", 1, http.StatusServiceUnavailable, feedbacktest.Unavailable())
	if _, err := c.Send(context.Background(), feedbackx.Message{User: feedbackx.User{Sub: "sub-2"}, Text: "x"}); err == nil ||
		errors.Is(err, feedbackx.ErrInvalid) || !strings.Contains(err.Error(), "503") {
		t.Fatalf("unavailable: %v", err)
	}
	if feedbackx.New(feedbackx.Config{}).Enabled() {
		t.Fatal("a client without a key is on")
	}
}

// widgetServer: the widget with a signed-in user when the request has the header X-User.
func widgetServer(t *testing.T, c *feedbackx.Client) *httptest.Server {
	w := &feedbackx.Widget{Client: c,
		User: func(r *http.Request) (feedbackx.User, bool) {
			sub := r.Header.Get("X-User")
			return feedbackx.User{Sub: sub, Name: "Ada"}, sub != ""
		},
		Lang: func(r *http.Request) string { return r.Header.Get("X-Lang") }}
	mux := http.NewServeMux()
	w.Routes(mux)
	mux.HandleFunc("GET /button", func(rw http.ResponseWriter, r *http.Request) { _, _ = rw.Write([]byte(w.Button(r))) })
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func call(t *testing.T, s *httptest.Server, method, path string, form url.Values, h map[string]string) (int, string) {
	t.Helper()
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	req, _ := http.NewRequest(method, s.URL+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range h {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return resp.StatusCode, b.String()
}

func TestWidget(t *testing.T) {
	f := feedbacktest.New().Start(t)
	s := widgetServer(t, feedbackx.New(feedbackx.Config{URL: f.URL, Key: feedbacktest.Token}))
	ada := map[string]string{"X-User": "sub-ada", "X-Lang": "en"}
	dialog := map[string]string{"X-User": "sub-ada", "X-Lang": "en", "HX-Request": "true", "HX-Target": "feedback-dialog",
		"HX-Current-URL": "https://ap.example/tracker?x=1#top"}

	// The button and the form: only for a signed-in user, the form only into the dialog.
	if _, body := call(t, s, "GET", "/button", nil, nil); body != "" {
		t.Fatalf("an anonymous visitor's button: %q", body)
	}
	if _, body := call(t, s, "GET", "/button", nil, ada); !strings.Contains(body, `class="shell-feedback-button"`) ||
		!strings.Contains(body, `hx-get="/feedback"`) || !strings.Contains(body, `aria-label="Feedback"`) ||
		!strings.Contains(body, `hx-target="#feedback-dialog"`) || !strings.Contains(body, `<dialog id="feedback-dialog" class="dialog" data-dialog`) {
		t.Fatalf("button: %s", body)
	}
	if _, body := call(t, s, "GET", "/button", nil, map[string]string{"X-User": "x", "X-Lang": "ru"}); !strings.Contains(body, "Обратная связь") {
		t.Fatalf("russian button: %s", body)
	}
	if code, _ := call(t, s, "GET", "/feedback", nil, map[string]string{"HX-Request": "true", "HX-Target": "feedback-dialog"}); code != 404 {
		t.Fatalf("anonymous form: %d", code)
	}
	if code, _ := call(t, s, "GET", "/feedback", nil, ada); code != 404 {
		t.Fatalf("the form outside the dialog: %d", code)
	}
	code, body := call(t, s, "GET", "/feedback", nil, dialog)
	if code != 200 || !strings.Contains(body, `id="feedback-dialog-title"`) || !strings.Contains(body, `name="text"`) ||
		!strings.Contains(body, `name="page_url" value="https://ap.example/tracker?x=1"`) {
		t.Fatalf("form: %d %s", code, body)
	}

	// Sending.
	if code, _ := call(t, s, "POST", "/feedback", url.Values{"text": {"x"}}, nil); code != 404 {
		t.Fatalf("anonymous post: %d", code)
	}
	if _, body := call(t, s, "POST", "/feedback", url.Values{"text": {"   "}}, dialog); !strings.Contains(body, "Write a message.") {
		t.Fatalf("empty: %s", body)
	}
	if n := len(f.Messages()); n != 0 {
		t.Fatalf("an empty message was sent: %d", n)
	}
	_, body = call(t, s, "POST", "/feedback", url.Values{"text": {" Add <dark> mode "}, "page_url": {"javascript:alert(1)"}}, dialog)
	if !strings.Contains(body, "Thank you!") || !strings.Contains(body, `href="`+f.URL+`/my"`) {
		t.Fatalf("sent: %s", body)
	}
	got := f.Messages()
	if len(got) != 1 || got[0].User.Sub != "sub-ada" || got[0].User.Name != "Ada" || got[0].Text != "Add <dark> mode" || got[0].Lang != "en" || got[0].PageURL != "" {
		t.Fatalf("the fake took %+v", got)
	}
	_, body = call(t, s, "POST", "/feedback", url.Values{"text": {"<b>again</b>"}, "page_url": {"https://ap.example/x"}}, dialog)
	if !strings.Contains(body, "Thank you!") || f.Messages()[1].PageURL != "https://ap.example/x" {
		t.Fatalf("second: %s %+v", body, f.Messages())
	}

	// The service's refusals keep the text in the form.
	f.Do(func() { f.Limit = 2 })
	_, body = call(t, s, "POST", "/feedback", url.Values{"text": {"<b>third</b>"}}, dialog)
	if !strings.Contains(body, "too many messages today") || !strings.Contains(body, "&lt;b&gt;third&lt;/b&gt;") {
		t.Fatalf("limit: %s", body)
	}
	f.Do(func() { f.Limit = 0 })
	f.Fail("POST /api/messages", 1, http.StatusServiceUnavailable, feedbacktest.Unavailable())
	if _, body := call(t, s, "POST", "/feedback", url.Values{"text": {"later"}}, dialog); !strings.Contains(body, "could not be sent") {
		t.Fatalf("unavailable: %s", body)
	}

	// Without a key: no button, no routes.
	off := widgetServer(t, feedbackx.New(feedbackx.Config{URL: f.URL}))
	if _, body := call(t, off, "GET", "/button", nil, ada); body != "" {
		t.Fatalf("button without a key: %s", body)
	}
	if code, _ := call(t, off, "POST", "/feedback", url.Values{"text": {"x"}}, dialog); code != 404 {
		t.Fatalf("post without a key: %d", code)
	}
}

// A service connects it with FromEnv and its user: the language of go_utils i18n by default.
func TestFromEnv(t *testing.T) {
	f := feedbacktest.New().Start(t)
	f.Setenv(t)
	w := feedbackx.FromEnv(func(r *http.Request) (feedbackx.User, bool) { return feedbackx.User{Sub: "sub-1"}, true }, nil)
	b, err := i18n.Load(i18n.Options{Default: "en"}, fstest.MapFS{"en.json": {Data: []byte("{}")}, "es.json": {Data: []byte("{}")}})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	w.Routes(mux)
	h := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		r = r.WithContext(i18n.WithLocalizer(r.Context(), b.Localizer(r.Header.Get("X-Lang"))))
		if r.URL.Path == "/button" {
			_, _ = rw.Write([]byte(w.Button(r)))
			return
		}
		mux.ServeHTTP(rw, r)
	})
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	if _, body := call(t, s, "GET", "/button", nil, map[string]string{"X-Lang": "es"}); !strings.Contains(body, `aria-label="Comentarios"`) {
		t.Fatalf("the button in the localizer's language: %s", body)
	}
	_, body := call(t, s, "POST", feedbackx.Path, url.Values{"text": {"Hola"}}, map[string]string{"X-Lang": "es", "HX-Request": "true", "HX-Target": feedbackx.DialogID})
	if got := f.Messages(); len(got) != 1 || got[0].Lang != "es" || got[0].Text != "Hola" || !strings.Contains(body, "Gracias") {
		t.Fatalf("sent through the environment's client: %+v %s", got, body)
	}
	t.Setenv("FEEDBACK_TOKEN", "")
	if off := feedbackx.FromEnv(w.User, nil); off.Client.Enabled() {
		t.Fatal("no FEEDBACK_TOKEN: the widget is on")
	}
}
