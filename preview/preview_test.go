package preview

import (
	"strings"
	"testing"
)

func TestTags(t *testing.T) {
	p := Page{Title: `Routes of "ann" <b>`, Description: "The map & more", URL: "https://terra.test/ru/user/ann",
		SiteName: "Terra", Locale: "ru", AltLocales: []string{"en", "ru"},
		Image: Image{URL: "https://terra.test/static/icon-512.png", Width: 512, Height: 512, Alt: "Terra", Type: "image/png"}}
	got := string(p.Tags())
	for _, want := range []string{
		`<meta property="og:type" content="website">`,
		`<meta property="og:site_name" content="Terra">`,
		`<meta property="og:title" content="Routes of &#34;ann&#34; &lt;b&gt;">`,
		`<meta property="og:description" content="The map &amp; more">`,
		`<meta property="og:url" content="https://terra.test/ru/user/ann">`,
		`<meta property="og:locale" content="ru_RU">`,
		`<meta property="og:locale:alternate" content="en_US">`,
		`<meta property="og:image" content="https://terra.test/static/icon-512.png">`,
		`<meta property="og:image:secure_url" content="https://terra.test/static/icon-512.png">`,
		`<meta property="og:image:type" content="image/png">`,
		`<meta property="og:image:width" content="512">`,
		`<meta property="og:image:height" content="512">`,
		`<meta property="og:image:alt" content="Terra">`,
		`<meta name="twitter:card" content="summary">`,
		`<meta name="twitter:title" content="Routes of &#34;ann&#34; &lt;b&gt;">`,
		`<meta name="twitter:image" content="https://terra.test/static/icon-512.png">`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in\n%s", want, got)
		}
	}
	if strings.Count(got, "og:locale:alternate") != 1 {
		t.Errorf("the page's own locale listed as an alternate:\n%s", got)
	}
}

func TestTagsMinimal(t *testing.T) {
	got := string(Page{Title: "Home", Type: "profile"}.Tags())
	want := "<meta property=\"og:type\" content=\"profile\">\n<meta property=\"og:title\" content=\"Home\">\n" +
		"<meta name=\"twitter:card\" content=\"summary\">\n<meta name=\"twitter:title\" content=\"Home\">\n"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestLargeCard(t *testing.T) {
	wide := Page{Image: Image{URL: "https://x.test/a.jpg", Width: 1200, Height: 630}}
	if !strings.Contains(string(wide.Tags()), `content="summary_large_image"`) {
		t.Error("a wide picture: not the large card")
	}
	for _, i := range []Image{{URL: "https://x.test/a.jpg", Width: 512, Height: 512}, {URL: "https://x.test/a.jpg"}, {Width: 1200, Height: 630}} {
		if i.Large() {
			t.Errorf("%+v: large", i)
		}
	}
	if !strings.Contains(string(Page{Image: Image{URL: "https://x.test/a.jpg"}, LargeCard: true}.Tags()), `content="summary_large_image"`) {
		t.Error("LargeCard: not the large card")
	}
	if strings.Contains(string(Page{LargeCard: true}.Tags()), "summary_large_image") {
		t.Error("LargeCard without a picture: the large card")
	}
	if strings.Contains(string(Page{Image: Image{URL: "http://x.test/a.jpg"}}.Tags()), "secure_url") {
		t.Error("secure_url of an http picture")
	}
}

func TestLocale(t *testing.T) {
	for in, want := range map[string]string{"ru": "ru_RU", "EN": "en_US", "en-GB": "en_GB", "pt_br": "pt_BR", "xx": "xx", "": ""} {
		if got := Locale(in); got != want {
			t.Errorf("Locale(%q) = %q, want %q", in, got, want)
		}
	}
}
