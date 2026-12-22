// Package telegramtest is a fake of the Telegram Bot API (fakex) for the projects' tests and dev
// fakes: one bot (Token), the methods of go_utils telegram — getMe, getUpdates, setWebhook,
// deleteWebhook, sendMessage, sendPhoto, editMessageText, editMessageMedia — with the API's
// errors (401 for another token, 400 for an empty or too long text, an unknown message or chat,
// "message is not modified", 409 for getUpdates under a webhook), the updates a test queues for
// getUpdates (or posts to its webhook itself) and the chats as the bot left them (the sent
// messages with their edits applied). It speaks the wire format with types of its own.
//
//	f := telegramtest.New().Start(t)
//	bot := f.API() // a telegram.Client of the fake's bot
//	f.Send(telegramtest.User{ID: 42, LanguageCode: "en"}, "/start") // an update for getUpdates
//	f.Texts(42)              // the bot's messages in the private chat of user 42
//	f.Channel("@news")       // … in a channel
//	f.Do(func() { f.MissingChats = []string{"@gone"} })
//	f.Fail("POST /{bot}/sendMessage", 1, 429, telegramtest.TooManyRequests(3))
package telegramtest

import (
	"encoding/json"
	"html"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/grey0ne/go_utils/fakex"
	"github.com/grey0ne/go_utils/telegram"
)

// Token of the fake's bot (its id 777).
const Token = "777:test-token"

// User of Telegram.
type User struct {
	ID           int64  `json:"id"`
	IsBot        bool   `json:"is_bot"`
	FirstName    string `json:"first_name,omitempty"`
	Username     string `json:"username,omitempty"`
	LanguageCode string `json:"language_code,omitempty"`
}

// Chat of a message.
type Chat struct {
	ID       int64  `json:"id"`
	Type     string `json:"type"`
	Username string `json:"username,omitempty"`
}

type PhotoSize struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
}

type LinkPreview struct {
	IsDisabled       bool   `json:"is_disabled,omitempty"`
	URL              string `json:"url,omitempty"`
	PreferSmallMedia bool   `json:"prefer_small_media,omitempty"`
	PreferLargeMedia bool   `json:"prefer_large_media,omitempty"`
	ShowAboveText    bool   `json:"show_above_text,omitempty"`
}

// Message as the API sends it.
type Message struct {
	MessageID int64        `json:"message_id"`
	From      *User        `json:"from,omitempty"`
	Chat      Chat         `json:"chat"`
	Date      int64        `json:"date"`
	Text      string       `json:"text,omitempty"`
	Caption   string       `json:"caption,omitempty"`
	Photo     []PhotoSize  `json:"photo,omitempty"`
	Preview   *LinkPreview `json:"link_preview_options,omitempty"`
	// ParseMode the text or caption was sent with (not part of the API's message).
	ParseMode string `json:"-"`
}

// PhotoURL: what a photo message was sent with (a URL or a file_id), "" for a text.
func (m Message) PhotoURL() string {
	if len(m.Photo) == 0 {
		return ""
	}
	return m.Photo[0].FileID
}

// NoPreview: sent with the link preview disabled.
func (m Message) NoPreview() bool { return m.Preview != nil && m.Preview.IsDisabled }

type Update struct {
	UpdateID int64    `json:"update_id"`
	Message  *Message `json:"message,omitempty"`
}

// Fake is the Bot API of one bot. Change its fields under Do once it is started.
type Fake struct {
	*fakex.Server
	Bot User
	// Updates waiting for getUpdates (confirmed ones are dropped by the next offset).
	Updates []Update
	// Sent: the bot's messages by chat (the chat_id as sent: "42", "@channel"), in order, with
	// their current content.
	Sent map[string][]Message
	// Webhook and its secret (setWebhook; deleteWebhook clears them).
	Webhook, Secret string
	// MissingChats: chats (as sent: "42", "@channel") answered "Bad Request: chat not found".
	MissingChats []string

	nextUpdate, nextMessage int64
}

func New() *Fake {
	f := &Fake{Server: fakex.New("telegram"), Bot: User{ID: 777, IsBot: true, FirstName: "Test bot", Username: "test_bot"},
		Sent: map[string][]Message{}, nextUpdate: 100, nextMessage: 1000}
	f.method("getMe", func(map[string]json.RawMessage) (any, *apiError) { return f.Bot, nil })
	f.method("getUpdates", f.getUpdates)
	f.method("setWebhook", func(p map[string]json.RawMessage) (any, *apiError) {
		f.Webhook, f.Secret = str(p["url"]), str(p["secret_token"])
		return true, nil
	})
	f.method("deleteWebhook", func(map[string]json.RawMessage) (any, *apiError) {
		f.Webhook, f.Secret = "", ""
		return true, nil
	})
	f.method("sendMessage", f.sendMessage)
	f.method("sendPhoto", f.sendPhoto)
	f.method("editMessageText", f.editMessageText)
	f.method("editMessageMedia", f.editMessageMedia)
	return f
}

// Start serves the fake for a test.
func (f *Fake) Start(t testing.TB) *Fake {
	f.Server.Start(t)
	return f
}

// API: a client of the fake's bot (after Start).
func (f *Fake) API() *telegram.Client {
	return &telegram.Client{BaseURL: f.URL, Token: Token, HTTP: f.Client()}
}

// ErrorBody is the API's error answer.
func ErrorBody(code int, description string) map[string]any {
	return map[string]any{"ok": false, "error_code": code, "description": description}
}

// TooManyRequests: the body of a 429 with its retry_after (for Fail).
func TooManyRequests(retryAfter int) map[string]any {
	b := ErrorBody(http.StatusTooManyRequests, "Too Many Requests: retry after "+strconv.Itoa(retryAfter))
	b["parameters"] = map[string]any{"retry_after": retryAfter}
	return b
}

type apiError struct {
	code        int
	description string
}

func badRequest(description string) *apiError {
	return &apiError{http.StatusBadRequest, "Bad Request: " + description}
}

// method registers a method of the API (POST /bot<token>/<method>, a JSON body); the pattern
// for Fail and Count is "POST /{bot}/<method>".
func (f *Fake) method(name string, fn func(map[string]json.RawMessage) (any, *apiError)) {
	f.HandleFunc("POST /{bot}/"+name, func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("bot") != "bot"+Token {
			fakex.Error(w, http.StatusUnauthorized, ErrorBody(http.StatusUnauthorized, "Unauthorized"))
			return
		}
		p := map[string]json.RawMessage{}
		if err := fakex.ReadJSON(r, &p); err != nil {
			fakex.Error(w, http.StatusBadRequest, ErrorBody(http.StatusBadRequest, "Bad Request: invalid JSON"))
			return
		}
		res, e := fn(p)
		if e != nil {
			fakex.Error(w, e.code, ErrorBody(e.code, e.description))
			return
		}
		fakex.JSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
	})
}

func str(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func num(raw json.RawMessage) int64 {
	var n int64
	_ = json.Unmarshal(raw, &n)
	return n
}

// chatKey: the chat_id as sent ("42", "@channel"), "" when missing.
func chatKey(raw json.RawMessage) string {
	if s := str(raw); s != "" {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return ""
	}
	return n.String()
}

func (f *Fake) chat(p map[string]json.RawMessage) (string, Chat, *apiError) {
	key := chatKey(p["chat_id"])
	if key == "" {
		return "", Chat{}, badRequest("chat_id is empty")
	}
	if slices.Contains(f.MissingChats, key) {
		return "", Chat{}, badRequest("chat not found")
	}
	if strings.HasPrefix(key, "@") {
		return key, Chat{ID: -1000000000000 - int64(len(key)), Type: "channel", Username: key[1:]}, nil
	}
	id, _ := strconv.ParseInt(key, 10, 64)
	typ := "private"
	if id < 0 {
		typ = "group"
	}
	return key, Chat{ID: id, Type: typ}, nil
}

// getUpdates answers at once (no long poll): the updates from offset on.
func (f *Fake) getUpdates(p map[string]json.RawMessage) (any, *apiError) {
	if f.Webhook != "" {
		return nil, &apiError{http.StatusConflict, "Conflict: can't use getUpdates method while webhook is active; use deleteWebhook to delete the webhook first"}
	}
	offset := num(p["offset"])
	f.Updates = slices.DeleteFunc(f.Updates, func(u Update) bool { return u.UpdateID < offset })
	return append([]Update{}, f.Updates...), nil
}

func preview(raw json.RawMessage) *LinkPreview {
	if len(raw) == 0 {
		return nil
	}
	var lp LinkPreview
	if json.Unmarshal(raw, &lp) != nil {
		return nil
	}
	return &lp
}

func photo(media string) []PhotoSize {
	return []PhotoSize{{FileID: media, FileUniqueID: "u-" + media, Width: 600, Height: 400}}
}

func (f *Fake) add(key string, m Message) Message {
	f.nextMessage++
	m.MessageID, m.From, m.Date = f.nextMessage, &f.Bot, 1
	f.Sent[key] = append(f.Sent[key], m)
	return m
}

func (f *Fake) sendMessage(p map[string]json.RawMessage) (any, *apiError) {
	key, chat, e := f.chat(p)
	if e != nil {
		return nil, e
	}
	text, mode := str(p["text"]), str(p["parse_mode"])
	if e := checkText(text, mode, telegram.MaxText, "message text"); e != nil {
		return nil, e
	}
	return f.add(key, Message{Chat: chat, Text: text, ParseMode: mode, Preview: preview(p["link_preview_options"])}), nil
}

func (f *Fake) sendPhoto(p map[string]json.RawMessage) (any, *apiError) {
	key, chat, e := f.chat(p)
	if e != nil {
		return nil, e
	}
	media, caption, mode := str(p["photo"]), str(p["caption"]), str(p["parse_mode"])
	if media == "" {
		return nil, badRequest("there is no photo in the request")
	}
	if e := checkCaption(caption, mode); e != nil {
		return nil, e
	}
	return f.add(key, Message{Chat: chat, Photo: photo(media), Caption: caption, ParseMode: mode}), nil
}

// find: the message of an edit.
func (f *Fake) find(p map[string]json.RawMessage) (*Message, *apiError) {
	key, _, e := f.chat(p)
	if e != nil {
		return nil, e
	}
	id := num(p["message_id"])
	for i := range f.Sent[key] {
		if f.Sent[key][i].MessageID == id {
			return &f.Sent[key][i], nil
		}
	}
	return nil, badRequest("message to edit not found")
}

func notModified() *apiError {
	return badRequest("message is not modified: specified new message content and reply markup are exactly the same as a current content and reply markup of the message")
}

func (f *Fake) editMessageText(p map[string]json.RawMessage) (any, *apiError) {
	m, e := f.find(p)
	if e != nil {
		return nil, e
	}
	text, mode, lp := str(p["text"]), str(p["parse_mode"]), preview(p["link_preview_options"])
	if e := checkText(text, mode, telegram.MaxText, "message text"); e != nil {
		return nil, e
	}
	if len(m.Photo) > 0 {
		return nil, badRequest("there is no text in the message to edit")
	}
	if m.Text == text && m.ParseMode == mode && samePreview(m.Preview, lp) {
		return nil, notModified()
	}
	m.Text, m.ParseMode, m.Preview = text, mode, lp
	return *m, nil
}

func samePreview(a, b *LinkPreview) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (f *Fake) editMessageMedia(p map[string]json.RawMessage) (any, *apiError) {
	m, e := f.find(p)
	if e != nil {
		return nil, e
	}
	var media struct {
		Type, Media, Caption string
		ParseMode            string `json:"parse_mode"`
	}
	if json.Unmarshal(p["media"], &media) != nil || media.Media == "" {
		return nil, badRequest("can't parse InputMedia")
	}
	if media.Type != "photo" {
		return nil, badRequest("the fake knows only InputMediaPhoto")
	}
	if e := checkCaption(media.Caption, media.ParseMode); e != nil {
		return nil, e
	}
	if len(m.Photo) == 0 {
		return nil, badRequest("there is no media in the message to edit")
	}
	if m.PhotoURL() == media.Media && m.Caption == media.Caption && m.ParseMode == media.ParseMode {
		return nil, notModified()
	}
	m.Photo, m.Caption, m.ParseMode = photo(media.Media), media.Caption, media.ParseMode
	return *m, nil
}

var tags = regexp.MustCompile(`<[^>]*>`)

// visible: the length Telegram checks, the text after entity parsing (HTML: the tags dropped,
// the entities decoded; MarkdownV2 is counted as sent).
func visible(text, mode string) int {
	if mode == telegram.ParseModeHTML {
		text = html.UnescapeString(tags.ReplaceAllString(text, ""))
	}
	return len(utf16.Encode([]rune(text)))
}

func checkText(text, mode string, limit int, what string) *apiError {
	switch {
	case strings.TrimSpace(text) == "":
		return badRequest(what + " is empty")
	case visible(text, mode) > limit:
		return badRequest("message is too long")
	}
	return nil
}

func checkCaption(caption, mode string) *apiError {
	if visible(caption, mode) > telegram.MaxCaption {
		return badRequest("message caption is too long")
	}
	return nil
}

// Send queues a text message of a user to the bot in their private chat (the chat's id is the
// user's) and returns its update.
func (f *Fake) Send(from User, text string) Update {
	var u Update
	f.Do(func() { u = f.newUpdate(from, text); f.Updates = append(f.Updates, u) })
	return u
}

// Update builds an update of a user's text message without queueing it (a webhook's body).
func (f *Fake) Update(from User, text string) Update {
	var u Update
	f.Do(func() { u = f.newUpdate(from, text) })
	return u
}

func (f *Fake) newUpdate(from User, text string) Update {
	f.nextUpdate++
	f.nextMessage++
	return Update{UpdateID: f.nextUpdate, Message: &Message{MessageID: f.nextMessage, From: &from, Chat: Chat{ID: from.ID, Type: "private"}, Date: 1, Text: text}}
}

func (f *Fake) messages(key string) []Message {
	var out []Message
	f.Do(func() { out = append(out, f.Sent[key]...) })
	return out
}

// Chat: the bot's messages in a chat (by id) as they are now.
func (f *Fake) Chat(id int64) []Message { return f.messages(strconv.FormatInt(id, 10)) }

// Channel: the bot's messages in a chat named by its "@username".
func (f *Fake) Channel(username string) []Message { return f.messages(username) }

// Texts: the texts of the bot's messages in a chat.
func (f *Fake) Texts(id int64) []string {
	var out []string
	for _, m := range f.Chat(id) {
		out = append(out, m.Text)
	}
	return out
}

// Pending: the updates not yet confirmed by an offset.
func (f *Fake) Pending() int {
	var n int
	f.Do(func() { n = len(f.Updates) })
	return n
}
