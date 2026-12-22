// Package telegram is a thin client of the Telegram Bot API (https://core.telegram.org/bots/api):
// the methods the projects call, JSON in and out, no SDK. The token is part of every request's
// URL: it never appears in an error (a transport error drops the URL). An answer with ok=false is
// an *Error (its code, description and a 429's retry_after). Its fake is telegram/telegramtest.
//
//	c := telegram.New(env.String("TELEGRAM_API_URL", telegram.DefaultAPIURL), token)
//	m, err := c.SendMessage(ctx, telegram.SendMessage{ChatID: telegram.ChatID{ID: 42}, Text: "Hi"})
//	err = c.EditMessageText(ctx, telegram.EditMessageText{ChatID: telegram.ChatID{ID: 42}, MessageID: m.MessageID, Text: "Hi!"})
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// DefaultAPIURL is the Bot API (a fake's URL in tests and dev).
const DefaultAPIURL = "https://api.telegram.org"

// Limits of the Bot API, in UTF-16 code units of the text after entity parsing (Telegram counts
// them so).
const (
	MaxText    = 4096
	MaxCaption = 1024
)

// SecretHeader carries a webhook's secret_token in Telegram's requests to the webhook.
const SecretHeader = "X-Telegram-Bot-Api-Secret-Token"

// Parse modes of a text or caption.
const (
	ParseModeHTML       = "HTML"
	ParseModeMarkdownV2 = "MarkdownV2"
)

// Client of one bot.
type Client struct {
	// BaseURL: DefaultAPIURL or a fake's, without a trailing slash.
	BaseURL string
	Token   string
	// HTTP without a timeout of its own: every call is bounded by its context (CallTimeout when
	// the context has no deadline; getUpdates holds the request for the poll's timeout).
	HTTP *http.Client
}

// CallTimeout bounds a call whose context has no deadline.
const CallTimeout = 30 * time.Second

// New is a client of the bot with the token at baseURL ("" — DefaultAPIURL).
func New(baseURL, token string) *Client {
	if baseURL == "" {
		baseURL = DefaultAPIURL
	}
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Token: token, HTTP: &http.Client{}}
}

// Enabled: a client with a token (nil is none).
func (c *Client) Enabled() bool { return c != nil && c.Token != "" }

// BotID: the bot's id, the part of its token before ":" (0 for a malformed token).
func BotID(token string) int64 {
	head, _, _ := strings.Cut(token, ":")
	id, _ := strconv.ParseInt(head, 10, 64)
	return id
}

// ---- types ----

// User of Telegram.
type User struct {
	ID           int64  `json:"id"`
	IsBot        bool   `json:"is_bot,omitempty"`
	FirstName    string `json:"first_name,omitempty"`
	LastName     string `json:"last_name,omitempty"`
	Username     string `json:"username,omitempty"`
	LanguageCode string `json:"language_code,omitempty"`
}

// Chat of a message; Type "private" is the chat of a user with the bot (its ID the user's).
type Chat struct {
	ID       int64  `json:"id"`
	Type     string `json:"type"`
	Title    string `json:"title,omitempty"`
	Username string `json:"username,omitempty"`
}

// PhotoSize: one size of a photo.
type PhotoSize struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id,omitempty"`
	Width        int    `json:"width,omitempty"`
	Height       int    `json:"height,omitempty"`
}

// Message of a chat (the fields the projects read).
type Message struct {
	MessageID int64       `json:"message_id"`
	From      *User       `json:"from,omitempty"`
	Chat      Chat        `json:"chat"`
	Date      int64       `json:"date,omitempty"`
	Text      string      `json:"text,omitempty"`
	Caption   string      `json:"caption,omitempty"`
	Photo     []PhotoSize `json:"photo,omitempty"`
}

// Update the bot gets (messages; ask for others with allowed_updates and Call).
type Update struct {
	UpdateID int64    `json:"update_id"`
	Message  *Message `json:"message,omitempty"`
}

// ChatID names the chat of a request: a chat's id, or a channel's or group's "@username".
type ChatID struct {
	ID       int64
	Username string
}

func (c ChatID) MarshalJSON() ([]byte, error) {
	if c.Username != "" {
		return json.Marshal(c.Username)
	}
	return json.Marshal(c.ID)
}

func (c ChatID) String() string {
	if c.Username != "" {
		return c.Username
	}
	return strconv.FormatInt(c.ID, 10)
}

// LinkPreviewOptions of a text message: IsDisabled, or the link to preview (URL, else the
// text's first) and how.
type LinkPreviewOptions struct {
	IsDisabled       bool   `json:"is_disabled,omitempty"`
	URL              string `json:"url,omitempty"`
	PreferSmallMedia bool   `json:"prefer_small_media,omitempty"`
	PreferLargeMedia bool   `json:"prefer_large_media,omitempty"`
	ShowAboveText    bool   `json:"show_above_text,omitempty"`
}

// NoPreview: the link preview turned off.
var NoPreview = &LinkPreviewOptions{IsDisabled: true}

// ---- errors ----

// Error is the Bot API's answer {"ok": false, "error_code", "description", "parameters"} (or an
// answer that is not JSON: Code its HTTP status).
type Error struct {
	Method      string
	Code        int
	Description string
	// RetryAfter: the seconds to wait after a 429 ("Too Many Requests: retry after N").
	RetryAfter int
}

func (e *Error) Error() string { return "telegram " + e.Method + ": " + e.Description }

// Unauthorized: the token is wrong or revoked (401): nothing will work until it is changed.
func (e *Error) Unauthorized() bool { return e.Code == http.StatusUnauthorized }

// TooManyRequests: a 429; wait RetryAfter seconds.
func (e *Error) TooManyRequests() bool { return e.Code == http.StatusTooManyRequests }

// NotModified: an edit to the content the message has already (the Edit methods return nil
// for it).
func (e *Error) NotModified() bool {
	return e.Code == http.StatusBadRequest && strings.Contains(e.Description, "message is not modified")
}

// ---- calls ----

// Call invokes a method with params (JSON); result, unless nil, receives the answer's "result".
func (c *Client) Call(ctx context.Context, method string, params any, result any) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, CallTimeout)
		defer cancel()
	}
	if params == nil {
		params = struct{}{}
	}
	body, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("telegram %s: %w", method, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/bot"+c.Token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("telegram %s: bad API URL", method)
	}
	req.Header.Set("Content-Type", "application/json")
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		// A url.Error names the URL, and the URL holds the token.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("telegram %s: %w", method, err)
	}
	defer resp.Body.Close()
	var out struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return &Error{Method: method, Code: resp.StatusCode, Description: "unreadable answer (HTTP " + strconv.Itoa(resp.StatusCode) + ")"}
	}
	if !out.OK {
		code := out.ErrorCode
		if code == 0 {
			code = resp.StatusCode
		}
		return &Error{Method: method, Code: code, Description: out.Description, RetryAfter: out.Parameters.RetryAfter}
	}
	if result != nil {
		if err := json.Unmarshal(out.Result, result); err != nil {
			return fmt.Errorf("telegram %s: unreadable result: %w", method, err)
		}
	}
	return nil
}

// GetMe: the bot itself (its username makes the t.me links).
func (c *Client) GetMe(ctx context.Context) (User, error) {
	var u User
	err := c.Call(ctx, "getMe", nil, &u)
	return u, err
}

// GetUpdates are the parameters of getUpdates.
type GetUpdates struct {
	// Offset: the first update wanted (the last one's id + 1 confirms the ones before).
	Offset int64 `json:"offset,omitempty"`
	// Timeout of the long poll, seconds (0: answers at once).
	Timeout        int      `json:"timeout,omitempty"`
	Limit          int      `json:"limit,omitempty"`
	AllowedUpdates []string `json:"allowed_updates,omitempty"`
}

// GetUpdates long-polls the updates: the request may last Timeout seconds (the call's own
// deadline is Timeout + 15 s).
func (c *Client) GetUpdates(ctx context.Context, p GetUpdates) ([]Update, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(p.Timeout)*time.Second+15*time.Second)
	defer cancel()
	var ups []Update
	err := c.Call(ctx, "getUpdates", p, &ups)
	return ups, err
}

// SetWebhook are the parameters of setWebhook.
type SetWebhook struct {
	URL string `json:"url"`
	// SecretToken: sent back in SecretHeader of every update's request.
	SecretToken        string   `json:"secret_token,omitempty"`
	AllowedUpdates     []string `json:"allowed_updates,omitempty"`
	DropPendingUpdates bool     `json:"drop_pending_updates,omitempty"`
}

// SetWebhook registers the URL Telegram posts the updates to.
func (c *Client) SetWebhook(ctx context.Context, p SetWebhook) error {
	return c.Call(ctx, "setWebhook", p, nil)
}

// DeleteWebhook removes the webhook (polling needs none); dropPending drops the waiting updates.
func (c *Client) DeleteWebhook(ctx context.Context, dropPending bool) error {
	return c.Call(ctx, "deleteWebhook", map[string]any{"drop_pending_updates": dropPending}, nil)
}

// SendMessage are the parameters of sendMessage.
type SendMessage struct {
	ChatID      ChatID              `json:"chat_id"`
	Text        string              `json:"text"`
	ParseMode   string              `json:"parse_mode,omitempty"`
	LinkPreview *LinkPreviewOptions `json:"link_preview_options,omitempty"`
}

// SendMessage sends a text message.
func (c *Client) SendMessage(ctx context.Context, p SendMessage) (Message, error) {
	var m Message
	err := c.Call(ctx, "sendMessage", p, &m)
	return m, err
}

// SendPhoto are the parameters of sendPhoto.
type SendPhoto struct {
	ChatID ChatID `json:"chat_id"`
	// Photo: an HTTP URL Telegram downloads, or a file_id.
	Photo     string `json:"photo"`
	Caption   string `json:"caption,omitempty"`
	ParseMode string `json:"parse_mode,omitempty"`
}

// SendPhoto sends a photo with its caption.
func (c *Client) SendPhoto(ctx context.Context, p SendPhoto) (Message, error) {
	var m Message
	err := c.Call(ctx, "sendPhoto", p, &m)
	return m, err
}

// EditMessageText are the parameters of editMessageText.
type EditMessageText struct {
	ChatID      ChatID              `json:"chat_id"`
	MessageID   int64               `json:"message_id"`
	Text        string              `json:"text"`
	ParseMode   string              `json:"parse_mode,omitempty"`
	LinkPreview *LinkPreviewOptions `json:"link_preview_options,omitempty"`
}

// EditMessageText replaces a text message's text; the same content again is no error.
func (c *Client) EditMessageText(ctx context.Context, p EditMessageText) error {
	return notModified(c.Call(ctx, "editMessageText", p, nil))
}

// InputMedia: the new media of a message (InputMediaPhoto: Type "photo").
type InputMedia struct {
	Type string `json:"type"`
	// Media: an HTTP URL or a file_id.
	Media     string `json:"media"`
	Caption   string `json:"caption,omitempty"`
	ParseMode string `json:"parse_mode,omitempty"`
}

// EditMessageMedia are the parameters of editMessageMedia.
type EditMessageMedia struct {
	ChatID    ChatID     `json:"chat_id"`
	MessageID int64      `json:"message_id"`
	Media     InputMedia `json:"media"`
}

// EditMessageMedia replaces a media message's media and caption; the same content again is no
// error.
func (c *Client) EditMessageMedia(ctx context.Context, p EditMessageMedia) error {
	return notModified(c.Call(ctx, "editMessageMedia", p, nil))
}

func notModified(err error) error {
	var te *Error
	if errors.As(err, &te) && te.NotModified() {
		return nil
	}
	return err
}

// ---- texts ----

// Len: the length of a text as Telegram counts it, in UTF-16 code units.
func Len(text string) int {
	n := 0
	for _, r := range text {
		n += runeLen(r)
	}
	return n
}

func runeLen(r rune) int {
	if w := utf16.RuneLen(r); w > 0 {
		return w
	}
	return 1
}

// Split cuts a plain text into pieces of at most limit UTF-16 code units (MaxText for
// messages), never inside a character; an empty text is one empty piece.
func Split(text string, limit int) []string {
	var out []string
	var b strings.Builder
	n := 0
	for _, r := range text {
		w := runeLen(r)
		if n+w > limit && n > 0 {
			out = append(out, b.String())
			b.Reset()
			n = 0
		}
		b.WriteRune(r)
		n += w
	}
	if b.Len() > 0 || len(out) == 0 {
		out = append(out, b.String())
	}
	return out
}
