package telegram_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grey0ne/go_utils/telegram"
	"github.com/grey0ne/go_utils/telegram/telegramtest"
)

var ctx = context.Background()

func TestMessages(t *testing.T) {
	f := telegramtest.New().Start(t)
	c := f.API()

	me, err := c.GetMe(ctx)
	if err != nil || me.Username != "test_bot" || !me.IsBot || telegram.BotID(c.Token) != me.ID {
		t.Fatalf("getMe: %+v %v", me, err)
	}
	if telegram.BotID("bad") != 0 {
		t.Fatal("bot id of a malformed token")
	}

	chat := telegram.ChatID{ID: 42}
	m, err := c.SendMessage(ctx, telegram.SendMessage{ChatID: chat, Text: "Hi", LinkPreview: telegram.NoPreview})
	if err != nil || m.Text != "Hi" || m.Chat.ID != 42 || m.Chat.Type != "private" || m.From == nil || m.From.ID != 777 {
		t.Fatalf("sendMessage: %+v %v", m, err)
	}
	if err := c.EditMessageText(ctx, telegram.EditMessageText{ChatID: chat, MessageID: m.MessageID, Text: "Hi!", LinkPreview: telegram.NoPreview}); err != nil {
		t.Fatal(err)
	}
	// The same text again: no error.
	if err := c.EditMessageText(ctx, telegram.EditMessageText{ChatID: chat, MessageID: m.MessageID, Text: "Hi!", LinkPreview: telegram.NoPreview}); err != nil {
		t.Fatalf("not modified: %v", err)
	}
	if got := f.Chat(42); len(got) != 1 || got[0].Text != "Hi!" || !got[0].NoPreview() {
		t.Fatalf("chat: %+v", got)
	}
	var te *telegram.Error
	err = c.EditMessageText(ctx, telegram.EditMessageText{ChatID: chat, MessageID: 1, Text: "x"})
	if !errors.As(err, &te) || te.Code != 400 || te.Method != "editMessageText" || err.Error() != "telegram editMessageText: Bad Request: message to edit not found" {
		t.Fatalf("unknown message: %v", err)
	}
	if _, err := c.SendMessage(ctx, telegram.SendMessage{ChatID: chat, Text: " "}); !errors.As(err, &te) || !strings.Contains(te.Description, "empty") {
		t.Fatalf("empty: %v", err)
	}
	if _, err := c.SendMessage(ctx, telegram.SendMessage{ChatID: chat, Text: strings.Repeat("😀", telegram.MaxText/2+1)}); !errors.As(err, &te) || !strings.Contains(te.Description, "too long") {
		t.Fatalf("too long: %v", err)
	}
	// HTML: the tags do not count.
	long := "<b>" + strings.Repeat("a", telegram.MaxText) + "</b>"
	if _, err := c.SendMessage(ctx, telegram.SendMessage{ChatID: chat, Text: long, ParseMode: telegram.ParseModeHTML}); err != nil {
		t.Fatalf("HTML at the limit: %v", err)
	}
}

func TestChannelPhotos(t *testing.T) {
	f := telegramtest.New().Start(t)
	c := f.API()
	ch := telegram.ChatID{Username: "@news"}
	m, err := c.SendPhoto(ctx, telegram.SendPhoto{ChatID: ch, Photo: "https://media.test/a.jpg", Caption: "<i>A</i>", ParseMode: telegram.ParseModeHTML})
	if err != nil || len(m.Photo) == 0 || m.Caption != "<i>A</i>" || m.Chat.Username != "news" || m.Chat.Type != "channel" {
		t.Fatalf("sendPhoto: %+v %v", m, err)
	}
	media := telegram.InputMedia{Type: "photo", Media: "https://media.test/b.jpg", Caption: "B", ParseMode: telegram.ParseModeHTML}
	if err := c.EditMessageMedia(ctx, telegram.EditMessageMedia{ChatID: ch, MessageID: m.MessageID, Media: media}); err != nil {
		t.Fatal(err)
	}
	if err := c.EditMessageMedia(ctx, telegram.EditMessageMedia{ChatID: ch, MessageID: m.MessageID, Media: media}); err != nil {
		t.Fatalf("not modified: %v", err)
	}
	var te *telegram.Error
	if err := c.EditMessageText(ctx, telegram.EditMessageText{ChatID: ch, MessageID: m.MessageID, Text: "x"}); !errors.As(err, &te) || !strings.Contains(te.Description, "no text") {
		t.Fatalf("text of a photo: %v", err)
	}
	if err := c.EditMessageMedia(ctx, telegram.EditMessageMedia{ChatID: ch, MessageID: m.MessageID,
		Media: telegram.InputMedia{Type: "photo", Media: "x", Caption: strings.Repeat("a", telegram.MaxCaption+1)}}); !errors.As(err, &te) || !strings.Contains(te.Description, "caption is too long") {
		t.Fatalf("long caption: %v", err)
	}
	got := f.Channel("@news")
	if len(got) != 1 || got[0].PhotoURL() != "https://media.test/b.jpg" || got[0].Caption != "B" || got[0].ParseMode != "HTML" {
		t.Fatalf("channel: %+v", got)
	}
	// A text with a preview of a photo above it.
	lp := &telegram.LinkPreviewOptions{URL: "https://media.test/c.jpg", PreferLargeMedia: true, ShowAboveText: true}
	if _, err := c.SendMessage(ctx, telegram.SendMessage{ChatID: ch, Text: "C", LinkPreview: lp}); err != nil {
		t.Fatal(err)
	}
	if p := f.Channel("@news")[1].Preview; p == nil || p.URL != lp.URL || !p.ShowAboveText || !p.PreferLargeMedia {
		t.Fatalf("preview: %+v", p)
	}
	f.Do(func() { f.MissingChats = []string{"@gone"} })
	if _, err := c.SendMessage(ctx, telegram.SendMessage{ChatID: telegram.ChatID{Username: "@gone"}, Text: "x"}); !errors.As(err, &te) || te.Description != "Bad Request: chat not found" {
		t.Fatalf("missing chat: %v", err)
	}
}

func TestUpdatesAndWebhook(t *testing.T) {
	f := telegramtest.New().Start(t)
	c := f.API()
	u := f.Send(telegramtest.User{ID: 42, FirstName: "Ann", LanguageCode: "en"}, "/start")
	ups, err := c.GetUpdates(ctx, telegram.GetUpdates{Timeout: 1, AllowedUpdates: []string{"message"}})
	if err != nil || len(ups) != 1 || ups[0].UpdateID != u.UpdateID || ups[0].Message.Text != "/start" || ups[0].Message.From.LanguageCode != "en" {
		t.Fatalf("getUpdates: %+v %v", ups, err)
	}
	if ups, _ := c.GetUpdates(ctx, telegram.GetUpdates{Offset: u.UpdateID + 1}); len(ups) != 0 || f.Pending() != 0 {
		t.Fatalf("confirmed: %+v", ups)
	}
	if err := c.SetWebhook(ctx, telegram.SetWebhook{URL: "https://site.test/hook", SecretToken: "s3cret"}); err != nil {
		t.Fatal(err)
	}
	f.Do(func() {
		if f.Webhook != "https://site.test/hook" || f.Secret != "s3cret" {
			t.Errorf("webhook %q %q", f.Webhook, f.Secret)
		}
	})
	var te *telegram.Error
	if _, err := c.GetUpdates(ctx, telegram.GetUpdates{}); !errors.As(err, &te) || te.Code != http.StatusConflict {
		t.Fatalf("getUpdates under a webhook: %v", err)
	}
	if err := c.DeleteWebhook(ctx, false); err != nil {
		t.Fatal(err)
	}
	if f.Count("POST /{bot}/deleteWebhook") != 1 {
		t.Fatal("deleteWebhook not called")
	}
}

func TestErrors(t *testing.T) {
	f := telegramtest.New().Start(t)
	c := f.API()
	var te *telegram.Error

	f.Fail("POST /{bot}/sendMessage", 1, http.StatusTooManyRequests, telegramtest.TooManyRequests(7))
	_, err := c.SendMessage(ctx, telegram.SendMessage{ChatID: telegram.ChatID{ID: 1}, Text: "x"})
	if !errors.As(err, &te) || !te.TooManyRequests() || te.RetryAfter != 7 {
		t.Fatalf("429: %v", err)
	}

	bad := &telegram.Client{BaseURL: f.URL, Token: "1:wrong", HTTP: f.Client()}
	if _, err := bad.GetMe(ctx); !errors.As(err, &te) || !te.Unauthorized() || strings.Contains(err.Error(), "wrong") {
		t.Fatalf("401: %v", err)
	}

	// The token never in a transport error (a url.Error names the URL).
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	secret := telegram.New(srv.URL, "123:SECRET-TOKEN")
	if _, err := secret.GetMe(ctx); err == nil || strings.Contains(err.Error(), "SECRET-TOKEN") || !strings.HasPrefix(err.Error(), "telegram getMe: ") {
		t.Fatalf("transport error: %v", err)
	}

	// An answer that is not the API's.
	html := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "<html>bad gateway</html>", http.StatusBadGateway)
	}))
	t.Cleanup(html.Close)
	if _, err := telegram.New(html.URL, "1:x").GetMe(ctx); !errors.As(err, &te) || te.Code != http.StatusBadGateway {
		t.Fatalf("not JSON: %v", err)
	}

	var nilClient *telegram.Client
	if nilClient.Enabled() || telegram.New("", "").Enabled() || !c.Enabled() || telegram.New("", "").BaseURL != telegram.DefaultAPIURL {
		t.Fatal("enabled")
	}
}

func TestChatIDJSON(t *testing.T) {
	for want, id := range map[string]telegram.ChatID{`42`: {ID: 42}, `-100123`: {ID: -100123}, `"@news"`: {Username: "@news"}} {
		if b, _ := json.Marshal(id); string(b) != want {
			t.Errorf("%+v: %s", id, b)
		}
	}
}

func TestSplit(t *testing.T) {
	if got := telegram.Split("", telegram.MaxText); len(got) != 1 || got[0] != "" {
		t.Fatalf("empty: %q", got)
	}
	// An emoji is two UTF-16 units: never cut in half.
	s := strings.Repeat("a", telegram.MaxText-1) + "😀b"
	got := telegram.Split(s, telegram.MaxText)
	if len(got) != 2 || got[0] != strings.Repeat("a", telegram.MaxText-1) || got[1] != "😀b" {
		t.Fatalf("split: %d %q", len(got), got[len(got)-1])
	}
	if telegram.Len("a😀") != 3 {
		t.Fatal("len")
	}
	if got := telegram.Split("😀", 1); len(got) != 1 {
		t.Fatalf("a character longer than the limit: %q", got)
	}
}
