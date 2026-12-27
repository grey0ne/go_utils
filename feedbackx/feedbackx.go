// Package feedbackx connects a service to the Grey projects' feedback service: a user signed in with
// Grey ID writes a message in a dialog of the service's pages (Widget), the service's backend sends it
// with the user's Grey ID identity to the feedback service's API (Client), and the user finds it, its
// status and the team's answers there after signing in with the same Grey ID account.
//
// The service authenticates with the key of its integration, created by an administrator of the
// feedback service (its /admin/integrations): the key names the project the messages go to.
package feedbackx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/grey0ne/go_utils/env"
)

// DefaultURL is the feedback service of the Grey projects.
const DefaultURL = "https://feedback.grey.one"

// MaxText is the longest message, in characters (the feedback service refuses a longer one).
const MaxText = 10000

// Config: the feedback service and the integration's key.
type Config struct {
	// URL of the feedback service (DefaultURL when empty).
	URL string
	// Key of the service's integration; empty: feedback is off (no button, the routes answer 404).
	Key string
}

// ConfigFromEnv reads FEEDBACK_URL (optional) and FEEDBACK_TOKEN (the integration's key, a secret: env.prod).
func ConfigFromEnv() Config {
	return Config{URL: env.String("FEEDBACK_URL", DefaultURL), Key: env.String("FEEDBACK_TOKEN", "")}
}

// User is the author: their Grey ID account. Sub is required; Email and Name fill the profile the
// feedback service shows until the user signs in there.
type User struct {
	Sub   string `json:"sub"`
	Email string `json:"email,omitempty"`
	Name  string `json:"name,omitempty"`
}

// Message is what the user wrote, with where they were.
type Message struct {
	User User   `json:"user"`
	Text string `json:"text"`
	// Lang: the page's language (en, ru, es; another becomes en).
	Lang string `json:"lang,omitempty"`
	// PageURL: the page the message was written on (shown to the team).
	PageURL string `json:"page_url,omitempty"`
}

// Sent is the feedback service's answer: the request it became and the user's list of messages.
type Sent struct {
	ID      int64  `json:"id"`
	URL     string `json:"url"`
	MineURL string `json:"mine_url"`
}

// Errors of Send besides the transport's.
var (
	// ErrInvalid: the feedback service refused the message (empty, too long).
	ErrInvalid = errors.New("feedback: invalid message")
	// ErrRateLimited: the user sent too many messages today.
	ErrRateLimited = errors.New("feedback: too many messages today")
	// ErrUnauthorized: the key is unknown or revoked.
	ErrUnauthorized = errors.New("feedback: the integration's key is refused")
)

// Client sends messages to the feedback service.
type Client struct {
	cfg  Config
	http *http.Client
}

// New makes a client (a 15 s timeout of its own).
func New(cfg Config) *Client {
	if cfg.URL == "" {
		cfg.URL = DefaultURL
	}
	cfg.URL = strings.TrimRight(cfg.URL, "/")
	return &Client{cfg: cfg, http: &http.Client{Timeout: 15 * time.Second}}
}

// Enabled: a key is set.
func (c *Client) Enabled() bool { return c != nil && c.cfg.Key != "" }

// MineURL is the user's list of messages in the feedback service.
func (c *Client) MineURL() string { return c.cfg.URL + "/my" }

// Send posts a message to the feedback service's API (POST /api/messages).
func (c *Client) Send(ctx context.Context, m Message) (Sent, error) {
	if !c.Enabled() {
		return Sent{}, errors.New("feedback: no key")
	}
	if m.User.Sub == "" {
		return Sent{}, errors.New("feedback: no Grey ID sub")
	}
	body, err := json.Marshal(m)
	if err != nil {
		return Sent{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL+"/api/messages", bytes.NewReader(body))
	if err != nil {
		return Sent{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.cfg.Key)
	resp, err := c.http.Do(req)
	if err != nil {
		return Sent{}, fmt.Errorf("feedback: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 == 2 {
		var s Sent
		if err := json.Unmarshal(data, &s); err != nil {
			return Sent{}, fmt.Errorf("feedback: the answer: %w", err)
		}
		return s, nil
	}
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(data, &e)
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return Sent{}, ErrUnauthorized
	case resp.StatusCode == http.StatusTooManyRequests:
		return Sent{}, ErrRateLimited
	case resp.StatusCode == http.StatusUnprocessableEntity || resp.StatusCode == http.StatusBadRequest:
		return Sent{}, fmt.Errorf("%w: %s", ErrInvalid, e.Message)
	}
	return Sent{}, fmt.Errorf("feedback: %d %s %s", resp.StatusCode, e.Error, e.Message)
}
