package greyidtest

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/grey0ne/go_utils/greyid"
)

// The fake social API: the follows reported by the project (Reported) build its part of the graph,
// Befriend adds friendships of other projects, Use a user of one; the suggestions come from the
// graph as Grey ID makes them. Every sub is a user but those of Provider.Unknown.

// socialState of the Provider.
type socialState struct {
	// follows[client][follower][followee]
	follows map[string]map[string]map[string]bool
	names   map[string]string
	users   map[string]map[string]bool
}

// Reported: the follows reported by the project, in order.
func (p *Provider) Reported() []greyid.Follow {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.reported)
}

// Befriend makes a and b friends (mutual follows) in another project (named name) and users of
// it; both use the project under test too once either is reported or asked about.
func (p *Provider) Befriend(client, name, a, b string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.social.names[client] = name
	p.follow(client, a, b, true)
	p.follow(client, b, a, true)
}

// Use records that the sub uses the project (a sign-in there).
func (p *Provider) Use(client, sub string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.use(client, sub)
}

func (p *Provider) use(client, sub string) {
	if p.social.users[client] == nil {
		p.social.users[client] = map[string]bool{}
	}
	p.social.users[client][sub] = true
}

func (p *Provider) follow(client, a, b string, on bool) {
	p.use(client, a)
	p.use(client, b)
	if p.social.follows[client] == nil {
		p.social.follows[client] = map[string]map[string]bool{}
	}
	if p.social.follows[client][a] == nil {
		p.social.follows[client][a] = map[string]bool{}
	}
	if on {
		p.social.follows[client][a][b] = true
	} else {
		delete(p.social.follows[client][a], b)
	}
}

func (p *Provider) socialAuth(w http.ResponseWriter, r *http.Request) bool {
	id, secret, _ := r.BasicAuth()
	id, _ = url.QueryUnescape(id)
	secret, _ = url.QueryUnescape(secret)
	if id != p.ClientID || secret != p.Secret {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized", "message": "invalid client credentials"})
		return false
	}
	if p.SocialDown {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
		return false
	}
	return true
}

func (p *Provider) reportFollows(w http.ResponseWriter, r *http.Request) {
	if !p.socialAuth(w, r) {
		return
	}
	var in struct {
		Events []greyid.Follow `json:"events"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Events) > greyid.MaxFollows {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	unknown := []string{}
	for _, e := range in.Events {
		if slices.Contains(p.Unknown, e.Follower) || slices.Contains(p.Unknown, e.Followee) {
			for _, s := range []string{e.Follower, e.Followee} {
				if slices.Contains(p.Unknown, s) && !slices.Contains(unknown, s) {
					unknown = append(unknown, s)
				}
			}
			continue
		}
		p.reported = append(p.reported, e)
		p.follow(p.ClientID, e.Follower, e.Followee, e.Follow)
	}
	writeJSON(w, http.StatusOK, map[string]any{"unknown": unknown})
}

func (p *Provider) suggestions(w http.ResponseWriter, r *http.Request) {
	if !p.socialAuth(w, r) {
		return
	}
	sub := r.PathValue("sub")
	p.mu.Lock()
	defer p.mu.Unlock()
	p.use(p.ClientID, sub)
	var order []string
	byFriend := map[string]*greyid.Suggestion{}
	clients := make([]string, 0, len(p.social.follows))
	for c := range p.social.follows {
		clients = append(clients, c)
	}
	slices.Sort(clients)
	for _, c := range clients {
		if c == p.ClientID {
			continue
		}
		for f := range p.social.follows[c][sub] {
			if !p.social.follows[c][f][sub] || !p.social.users[p.ClientID][f] || p.social.follows[p.ClientID][sub][f] {
				continue
			}
			if byFriend[f] == nil {
				byFriend[f] = &greyid.Suggestion{Sub: f}
				order = append(order, f)
			}
			byFriend[f].Clients = append(byFriend[f].Clients, greyid.SocialClient{ClientID: c, Name: p.social.names[c]})
		}
	}
	res := make([]greyid.Suggestion, 0, len(order))
	for _, f := range order {
		res = append(res, *byFriend[f])
	}
	slices.SortStableFunc(res, func(a, b greyid.Suggestion) int {
		if d := len(b.Clients) - len(a.Clients); d != 0 {
			return d
		}
		return strings.Compare(a.Sub, b.Sub)
	})
	writeJSON(w, http.StatusOK, map[string]any{"suggestions": res})
}
