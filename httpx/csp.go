package httpx

import (
	"slices"
	"strings"
)

// CSP is the Content-Security-Policy of a project's pages: the same strict base in every project and
// only what a project needs on top of it. The base: everything from the page's own origin
// (default-src, script-src, style-src, connect-src, font-src 'self'), images of its own and data:
// URLs, no inline scripts or styles, no plugins (object-src 'none'), never framed
// (frame-ancestors 'none'), forms sent only to itself, no <base>. Each field adds sources to its
// directive ("'none'" closes it instead: CSP{Connect: []string{"'none'"}}); the counters' sources
// (go_utils counters: Config.CSP()) are merged with With.
//
//	httpx.SecurityHeaders(httpx.CSP{Img: []string{"https:"}}.With(cfg.Counters.CSP()).String())
//
// SecurityHeaders and SetCSP send it with the reporting of its violations to Sentry.
type CSP struct {
	Script, Style, Img, Connect, Font, Media, Worker []string
	// Frame: the frames the page may show (frame-src; without one the default-src 'self' applies).
	Frame []string
	// FrameAncestors: who may frame the page (default 'none').
	FrameAncestors []string
	// FormAction: more places the forms may be sent to (besides 'self').
	FormAction []string
	// NoDataImages: no data: images (the base allows them: inline SVG icons, previews).
	NoDataImages bool
	// Frameable: no frame-ancestors at all, for a page framed where no source can name its
	// ancestor (a desktop app's file:// page); X-Frame-Options must be left out too.
	Frameable bool
}

// With is the policy with the sources of another one added (the counters, a page's extras).
func (c CSP) With(o CSP) CSP {
	join := func(a, b []string) []string {
		out := slices.Clone(a)
		for _, s := range b {
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
		return out
	}
	return CSP{
		Script: join(c.Script, o.Script), Style: join(c.Style, o.Style), Img: join(c.Img, o.Img),
		Connect: join(c.Connect, o.Connect), Font: join(c.Font, o.Font), Media: join(c.Media, o.Media),
		Worker: join(c.Worker, o.Worker), Frame: join(c.Frame, o.Frame),
		FrameAncestors: join(c.FrameAncestors, o.FrameAncestors), FormAction: join(c.FormAction, o.FormAction),
		NoDataImages: c.NoDataImages || o.NoDataImages, Frameable: c.Frameable || o.Frameable,
	}
}

// String is the header's value.
func (c CSP) String() string {
	var b strings.Builder
	dir := func(name string, base []string, extra []string) {
		if b.Len() > 0 {
			b.WriteString("; ")
		}
		b.WriteString(name)
		all := append(slices.Clone(base), extra...)
		if slices.Contains(extra, "'none'") {
			all = []string{"'none'"}
		}
		seen := map[string]bool{}
		for _, s := range all {
			s = strings.TrimSpace(s)
			if s == "" || seen[s] || strings.ContainsAny(s, ";,\r\n") {
				continue
			}
			seen[s] = true
			b.WriteString(" " + s)
		}
	}
	self := []string{"'self'"}
	img := []string{"'self'", "data:"}
	if c.NoDataImages {
		img = self
	}
	dir("default-src", self, nil)
	dir("script-src", self, c.Script)
	dir("style-src", self, c.Style)
	dir("img-src", img, c.Img)
	dir("connect-src", self, c.Connect)
	dir("font-src", self, c.Font)
	if len(c.Media) > 0 {
		dir("media-src", self, c.Media)
	}
	if len(c.Worker) > 0 {
		dir("worker-src", self, c.Worker)
	}
	if len(c.Frame) > 0 {
		dir("frame-src", self, c.Frame)
	}
	switch {
	case c.Frameable:
	case len(c.FrameAncestors) > 0:
		dir("frame-ancestors", nil, c.FrameAncestors)
	default:
		dir("frame-ancestors", []string{"'none'"}, nil)
	}
	dir("form-action", self, c.FormAction)
	dir("base-uri", []string{"'none'"}, nil)
	dir("object-src", []string{"'none'"}, nil)
	return b.String()
}
