package greyid_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/grey0ne/go_utils/greyid"
	"github.com/grey0ne/go_utils/greyid/greyidtest"
)

// TestSocial: the client reports follows and reads suggestions (against the fake).
func TestSocial(t *testing.T) {
	p := greyidtest.New(t, "terra")
	c := greyid.New(p.Config("https://terra.example.com/complete/greyid/"))
	ctx := context.Background()
	p.Befriend("greyim", "Grey IM", "ann", "bob")
	p.Befriend("greyim", "Grey IM", "ann", "cat")
	p.Befriend("drawr", "Drawr", "ann", "bob")
	p.Unknown = []string{"ghost"}
	p.Use("terra", "cat")

	unknown, err := c.ReportFollows(ctx, []greyid.Follow{{Follower: "bob", Followee: "dan", Follow: true}, {Follower: "ann", Followee: "ghost", Follow: true}})
	if err != nil || !slices.Equal(unknown, []string{"ghost"}) {
		t.Fatalf("report: %v %v", unknown, err)
	}
	if got := p.Reported(); len(got) != 1 || got[0].Followee != "dan" {
		t.Fatalf("reported: %v", got)
	}
	list, err := c.Suggestions(ctx, "ann", 10)
	if err != nil || len(list) != 2 || list[0].Sub != "bob" || len(list[0].Clients) != 2 || list[1].Sub != "cat" || list[1].Clients[0].Name != "Grey IM" {
		t.Fatalf("suggestions: %+v %v", list, err)
	}
	// Followed in the project: no longer suggested.
	if _, err := c.ReportFollows(ctx, []greyid.Follow{{Follower: "ann", Followee: "bob", Follow: true}}); err != nil {
		t.Fatal(err)
	}
	if list, _ := c.Suggestions(ctx, "ann", 0); len(list) != 1 || list[0].Sub != "cat" {
		t.Fatalf("after following: %+v", list)
	}
	p.SocialDown = true
	if _, err := c.Suggestions(ctx, "ann", 0); !errors.Is(err, greyid.ErrSocial) {
		t.Fatalf("down: %v", err)
	}
	wrong := greyid.New(greyid.Config{Issuer: greyidtest.Issuer, InternalURL: p.URL, ClientID: "terra", ClientSecret: "nope"})
	if _, err := wrong.ReportFollows(ctx, nil); !errors.Is(err, greyid.ErrSocial) {
		t.Fatalf("wrong secret: %v", err)
	}
}

func TestAvatarURL(t *testing.T) {
	c := greyid.New(greyid.Config{Issuer: "https://id.example/", ClientID: "x"})
	if got := c.AvatarURL("a-b"); got != "https://id.example/avatars/a-b" {
		t.Errorf("avatar: %s", got)
	}
	if c.AvatarURL("") != "" || c.AvatarOrigin() != "https://id.example" {
		t.Error("none / origin")
	}
}
