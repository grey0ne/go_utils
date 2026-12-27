// Package feedbacktest is a fake of the feedback service's API (fakex) for the tests of the
// services sending messages through go_utils feedbackx: POST /api/messages with the integration's
// key (Token), the API's errors ({"error", "message", "fields"}: 401 for another key, 422 for an
// empty or too long text or no sub, 429 past Limit messages of a user) and the messages it took.
// It speaks the wire format with types of its own.
//
//	f := feedbacktest.New().Start(t)
//	client := feedbackx.New(feedbackx.Config{URL: f.URL, Key: feedbacktest.Token})
//	f.Messages()                         // what it took, in order
//	f.Do(func() { f.Limit = 1 })
//	f.Fail("POST /api/messages", 1, 503, feedbacktest.Unavailable())
package feedbacktest

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/grey0ne/go_utils/fakex"
)

// Token is the integration's key the fake accepts.
const Token = "fbk_test-key"

// Message as the fake took it.
type Message struct {
	ID   int64 `json:"-"`
	User struct {
		Sub   string `json:"sub"`
		Email string `json:"email"`
		Name  string `json:"name"`
	} `json:"user"`
	Text    string `json:"text"`
	Lang    string `json:"lang"`
	PageURL string `json:"page_url"`
}

// Fake is the feedback service.
type Fake struct {
	*fakex.Server
	// Limit: the messages one user may send (0: no limit).
	Limit    int
	messages []Message
}

// New makes the fake; Start serves it.
func New() *Fake {
	f := &Fake{Server: fakex.New("feedback")}
	f.HandleFunc("POST /api/messages", f.create)
	return f
}

// Start serves the fake for the test.
func (f *Fake) Start(t testing.TB) *Fake {
	f.Server.Start(t)
	return f
}

// Messages it took, in order.
func (f *Fake) Messages() []Message {
	var out []Message
	f.Do(func() { out = append(out, f.messages...) })
	return out
}

// errorBody is the API's error: {"error": code, "message": …}.
func errorBody(code, message string) map[string]any {
	return map[string]any{"error": code, "message": message}
}

// Unavailable is the body of a 503.
func Unavailable() any { return errorBody("unavailable", "try again later") }

func fail(w http.ResponseWriter, status int, code, message string) {
	fakex.Error(w, status, errorBody(code, message))
}

func (f *Fake) create(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+Token {
		fail(w, http.StatusUnauthorized, "unauthorized", "unknown or revoked key")
		return
	}
	var m Message
	if err := fakex.ReadJSON(r, &m); err != nil {
		fail(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	text := strings.TrimSpace(m.Text)
	switch {
	case m.User.Sub == "":
		fail(w, http.StatusBadRequest, "invalid_request", "user.sub is required")
		return
	case text == "" || utf8.RuneCountInString(text) > 10000:
		fail(w, http.StatusUnprocessableEntity, "invalid", "text: empty or longer than 10000 characters")
		return
	}
	if f.Limit > 0 {
		n := 0
		for _, x := range f.messages {
			if x.User.Sub == m.User.Sub {
				n++
			}
		}
		if n >= f.Limit {
			fail(w, http.StatusTooManyRequests, "too_many_requests", "too many requests today")
			return
		}
	}
	m.ID = int64(len(f.messages) + 1)
	f.messages = append(f.messages, m)
	base := "http://" + r.Host
	fakex.JSON(w, http.StatusCreated, map[string]any{
		"id": m.ID, "url": base + "/requests/" + strconv.FormatInt(m.ID, 10), "mine_url": base + "/my",
	})
}

// Setenv points ConfigFromEnv (feedbackx.FromEnv) at the fake for the test: FEEDBACK_URL and
// FEEDBACK_TOKEN (Token). Only in a test that does not run in parallel (t.Setenv); a parallel one
// sets the widget's Client to feedbackx.New(feedbackx.Config{URL: f.URL, Key: Token}).
func (f *Fake) Setenv(t testing.TB) {
	t.Helper()
	t.Setenv("FEEDBACK_URL", f.URL)
	t.Setenv("FEEDBACK_TOKEN", Token)
}
