package greyid

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

// The social API of Grey ID (/api/social/): a project reports the follows of its users and asks
// for the friends to suggest to one of them — the people who are friends (mutual follows) with
// the user in other Grey projects and use this one. Grey ID never makes anyone a friend: the
// project shows the suggestions, the user decides, and the project reports the follow it made.
// The calls authenticate with the client's own id and secret (those of Exchange).
//
//	unknown, err := gid.ReportFollows(ctx, []greyid.Follow{{Follower: me.Sub, Followee: them.Sub, Follow: true}})
//	list, err := gid.Suggestions(ctx, me.Sub, 20)
//
// Report from a queue of the project's own (a background task): Grey ID may be unreachable, and
// the reports must reach it in the order the follows were made.

// ErrSocial: the social API failed (unreachable, or an answer other than success).
var ErrSocial = errors.New("greyid: social API failed")

// Follow: in the project, Follower started (Follow) or stopped following Followee (subs).
type Follow struct {
	Follower string `json:"follower"`
	Followee string `json:"followee"`
	Follow   bool   `json:"follow"`
}

// MaxFollows: the most follows of one ReportFollows call.
const MaxFollows = 500

// ReportFollows records the follows made in the project, in order (at most MaxFollows);
// repeating one changes nothing. unknown: subs of no Grey ID user, whose follows were skipped.
func (c *Client) ReportFollows(ctx context.Context, follows []Follow) (unknown []string, err error) {
	if len(follows) > MaxFollows {
		return nil, fmt.Errorf("%w: at most %d follows a call", ErrSocial, MaxFollows)
	}
	var out struct {
		Unknown []string `json:"unknown"`
	}
	err = c.social(ctx, http.MethodPost, "/api/social/follows", map[string]any{"events": follows}, &out)
	return out.Unknown, err
}

// Suggestion: a friend of the user in other projects (Clients) who uses this one and whom the
// user does not follow in it.
type Suggestion struct {
	Sub     string         `json:"sub"`
	Clients []SocialClient `json:"clients"`
}

// SocialClient: a Grey project, by its client id and name.
type SocialClient struct {
	ClientID string `json:"client_id"`
	Name     string `json:"name"`
}

// Suggestions for the user (at most limit, ≤ 100; 0: 20), friends of more projects first.
func (c *Client) Suggestions(ctx context.Context, sub string, limit int) ([]Suggestion, error) {
	path := "/api/social/users/" + url.PathEscape(sub) + "/suggestions"
	if limit > 0 {
		path += "?limit=" + strconv.Itoa(limit)
	}
	var out struct {
		Suggestions []Suggestion `json:"suggestions"`
	}
	err := c.social(ctx, http.MethodGet, path, nil, &out)
	return out.Suggestions, err
}

func (c *Client) social(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.internal()+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(url.QueryEscape(c.cfg.ClientID), url.QueryEscape(c.cfg.ClientSecret))
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrSocial, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("%w: read the answer: %v", ErrSocial, err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &e)
		return fmt.Errorf("%w: %s %s answered %d %s %s", ErrSocial, method, path, resp.StatusCode, e.Error, e.Message)
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%w: the answer: %v", ErrSocial, err)
	}
	return nil
}

// AvatarURL is the user's avatar at Grey ID (public, a JPEG of 256×256; it answers 404 when the
// user has none: show the initial). sub "": none.
func (c *Client) AvatarURL(sub string) string {
	if sub == "" {
		return ""
	}
	return c.cfg.Issuer + "/avatars/" + url.PathEscape(sub)
}

// AvatarOrigin is the origin of the avatars (for a CSP's img-src).
func (c *Client) AvatarOrigin() string { return c.cfg.Issuer }
