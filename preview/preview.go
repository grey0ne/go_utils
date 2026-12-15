// Package preview writes the tags of a page's preview — the card a link gets when it is shared in a
// messenger (Telegram, WhatsApp, Slack) or a social network: Open Graph (og:*) and Twitter Card
// (twitter:*). One writer for every project, so the tags, their escaping and the absolute URLs
// they need are the same everywhere.
//
//	p := preview.Page{Title: title, Description: description, URL: origin + path, SiteName: "Terra",
//		Image: preview.Image{URL: origin + "/static/touch-icon-512.png", Width: 512, Height: 512},
//		Locale: lang, AltLocales: otherLangs}
//	{{.Preview.Tags}} in <head>
//
// A page that must not be read by search engines still carries them (robots noindex does not stop
// a preview): a shared closed page shows its title and description, never its content.
package preview

import (
	"html/template"
	"strconv"
	"strings"
)

// Page is what the preview of a page shows.
type Page struct {
	Title       string
	Description string
	// URL: the page's absolute address (canonical: the preview links there).
	URL string
	// SiteName: the site's name above the title (og:site_name).
	SiteName string
	// Type: og:type, "website" when empty ("article", "profile", …).
	Type string
	// Image: the picture of the card (none: a card without one).
	Image Image
	// LargeCard: the large card for a picture of an unknown size known to be wide (covers); a picture
	// with its size gets it by itself.
	LargeCard bool
	// Locale: the page's language ("ru", "en" or a full "ru_RU"); AltLocales: its other languages.
	Locale     string
	AltLocales []string
}

// Image is the picture of a card. URL must be absolute (crawlers resolve nothing). Its size lets
// the crawler lay the card out before fetching it; a wide picture (1.9:1, 1200×630) gets the large
// card, a square one (an icon) the small one.
type Image struct {
	URL    string
	Alt    string
	Width  int
	Height int
	// Type: its MIME type ("image/png"), optional.
	Type string
}

// Large: the picture is wide enough for the large card (twitter:card summary_large_image).
func (i Image) Large() bool {
	return i.URL != "" && i.Width >= 600 && i.Height > 0 && float64(i.Width)/float64(i.Height) >= 1.5
}

// locales: the usual region of a language for og:locale (language_TERRITORY).
var locales = map[string]string{
	"en": "en_US", "ru": "ru_RU", "kk": "kk_KZ", "uk": "uk_UA", "be": "be_BY", "es": "es_ES", "de": "de_DE",
	"fr": "fr_FR", "it": "it_IT", "pt": "pt_PT", "pl": "pl_PL", "tr": "tr_TR", "uz": "uz_UZ", "ky": "ky_KG",
	"ka": "ka_GE", "hy": "hy_AM", "az": "az_AZ", "sr": "sr_RS", "zh": "zh_CN", "ja": "ja_JP", "ko": "ko_KR",
}

// Locale is Open Graph's form of a language: "ru" → "ru_RU", "en-GB" → "en_GB"; one it does not
// know stays as it is.
func Locale(lang string) string {
	lang = strings.ReplaceAll(strings.TrimSpace(lang), "-", "_")
	if l, ok := locales[strings.ToLower(lang)]; ok {
		return l
	}
	if i := strings.IndexByte(lang, '_'); i > 0 {
		return strings.ToLower(lang[:i]) + "_" + strings.ToUpper(lang[i+1:])
	}
	return lang
}

// Tags are the <meta> tags of the preview, for <head>. Empty values are left out.
func (p Page) Tags() template.HTML {
	var b strings.Builder
	meta := func(attr, name, content string) {
		if content == "" {
			return
		}
		b.WriteString(`<meta ` + attr + `="` + name + `" content="` + template.HTMLEscapeString(content) + "\">\n")
	}
	og := func(name, content string) { meta("property", "og:"+name, content) }
	tw := func(name, content string) { meta("name", "twitter:"+name, content) }
	typ := p.Type
	if typ == "" {
		typ = "website"
	}
	og("type", typ)
	og("site_name", p.SiteName)
	og("title", p.Title)
	og("description", p.Description)
	og("url", p.URL)
	if p.Locale != "" {
		og("locale", Locale(p.Locale))
		for _, l := range p.AltLocales {
			if Locale(l) != Locale(p.Locale) {
				og("locale:alternate", Locale(l))
			}
		}
	}
	card := "summary"
	if i := p.Image; i.URL != "" {
		og("image", i.URL)
		if strings.HasPrefix(i.URL, "https://") {
			og("image:secure_url", i.URL)
		}
		og("image:type", i.Type)
		if i.Width > 0 && i.Height > 0 {
			og("image:width", strconv.Itoa(i.Width))
			og("image:height", strconv.Itoa(i.Height))
		}
		og("image:alt", i.Alt)
		if i.Large() || p.LargeCard {
			card = "summary_large_image"
		}
	}
	tw("card", card)
	tw("title", p.Title)
	tw("description", p.Description)
	if p.Image.URL != "" {
		tw("image", p.Image.URL)
		tw("image:alt", p.Image.Alt)
	}
	return template.HTML(b.String())
}
