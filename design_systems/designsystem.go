// Package designsystem is the mechanism of the design systems of the Grey projects' pages: a
// System is a named set of stylesheets (tokens, base, components) and its other files (a gallery,
// fonts), served by the project at /static/ds/<name>/ and linked in <head> as one versioned bundle.
//
// The shared systems live in the subdirectories of design_systems (service: the service projects);
// a project with a look of its own builds its System the same way from its own files. Every system
// keeps the Contract: the tokens go_utils' own components (httpx shell.css, adminx, the combobox,
// the htmx error toast) take from the page, so they fit any system. See README.md.
//
//	mux.Handle("GET "+service.System.Prefix(), service.System)
//	<head>… {{.DesignSystem}} <link rel="stylesheet" href="/static/shell.css"> <link rel="stylesheet" href="/static/app.css?v=…">
package designsystem

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Contract: the tokens every system defines (in :root, for light and dark alike). go_utils' own
// components read them: the navigation shell, the administration, the combobox, the error toast.
var Contract = []string{
	"bg",          // the page's background
	"surface",     // cards, the sidebar, inputs
	"text",        // the main text
	"muted",       // secondary text
	"border",      // lines and outlines
	"accent",      // links, primary buttons, the current item
	"accent-text", // text on the accent
	"danger",      // errors, destructive actions
	"success",     // done, saved, switched on
}

// System is a design system: stylesheets bundled in order and the other files it serves.
type System struct {
	name    string
	files   fs.FS
	sheets  []string
	bundle  []byte
	version string
	etags   map[string]string
}

var validName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// New makes the system name of files; stylesheets are the CSS files of the bundle, in order (the
// tokens first). Every file of files is served under Prefix: embed only what pages may load.
func New(name string, files fs.FS, stylesheets ...string) (*System, error) {
	if !validName.MatchString(name) {
		return nil, fmt.Errorf("designsystem: name %q: lowercase letters, digits and dashes", name)
	}
	if len(stylesheets) == 0 {
		return nil, fmt.Errorf("designsystem %s: no stylesheets", name)
	}
	s := &System{name: name, files: files, sheets: stylesheets, etags: map[string]string{}}
	var b bytes.Buffer
	for _, f := range stylesheets {
		data, err := fs.ReadFile(files, f)
		if err != nil {
			return nil, fmt.Errorf("designsystem %s: %w", name, err)
		}
		fmt.Fprintf(&b, "/* ---- %s/%s ---- */\n", name, f)
		b.Write(data)
		if !bytes.HasSuffix(data, []byte("\n")) {
			b.WriteByte('\n')
		}
	}
	s.bundle = b.Bytes()
	s.version = hash(s.bundle)
	err := fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(files, p)
		if err != nil {
			return err
		}
		s.etags[p] = `"` + hash(data) + `"`
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("designsystem %s: %w", name, err)
	}
	if _, clash := s.etags[s.bundleName()]; clash {
		return nil, fmt.Errorf("designsystem %s: a file is named like the bundle %s", name, s.bundleName())
	}
	return s, nil
}

// Must panics on the error of New (the systems are built at start-up from embedded files).
func Must(s *System, err error) *System {
	if err != nil {
		panic(err)
	}
	return s
}

func hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:12]
}

func (s *System) Name() string { return s.name }

// Prefix is the path its files are served under: /static/ds/<name>/.
func (s *System) Prefix() string { return "/static/ds/" + s.name + "/" }

func (s *System) bundleName() string { return s.name + ".css" }

// Version changes with the bundle (a hash of it).
func (s *System) Version() string { return s.version }

// URL of the bundle with its version: cached by browsers (and pwa's Immutable) until it changes.
func (s *System) URL() string { return s.Prefix() + s.bundleName() + "?v=" + s.version }

// CSS is the bundle: every stylesheet in order.
func (s *System) CSS() []byte { return s.bundle }

// Tags is the <link> of the bundle for the page's <head>, before shell.css and the project's own
// stylesheet (they build on its tokens).
func (s *System) Tags() template.HTML {
	return template.HTML(`<link rel="stylesheet" href="` + template.HTMLEscapeString(s.URL()) + `">`)
}

// ServeHTTP serves the bundle (<name>.css) and the system's files under Prefix. The bundle with
// the current ?v= is immutable; everything else revalidates by ETag.
func (s *System) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	name, ok := strings.CutPrefix(r.URL.Path, s.Prefix())
	if !ok || name == "" || path.Clean(name) != name || strings.HasPrefix(name, "../") {
		http.NotFound(w, r)
		return
	}
	var data []byte
	etag := ""
	if name == s.bundleName() {
		data, etag = s.bundle, `"`+s.version+`"`
	} else if etag = s.etags[name]; etag != "" {
		var err error
		if data, err = fs.ReadFile(s.files, name); err != nil {
			http.NotFound(w, r)
			return
		}
	} else {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	ctype := mime.TypeByExtension(path.Ext(name))
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	h.Set("Content-Type", ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("ETag", etag)
	if name == s.bundleName() && r.URL.Query().Get("v") == s.version {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

var (
	cssComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	tokenDef   = regexp.MustCompile(`(?:^|[;{\s])--([a-zA-Z0-9_-]+)\s*:`)
	// var(--x) without a fallback: must be defined by the system.
	tokenUse = regexp.MustCompile(`var\(\s*--([a-zA-Z0-9_-]+)\s*\)`)
)

// Check is the test of a system (shared or a project's own): it defines every token of the
// Contract, and every var(--x) it uses without a fallback is one it defines. Private tokens of a
// component (--_x) are its own business; inputs a project may set (--brand) take a fallback.
func Check(s *System) error {
	css := cssComment.ReplaceAllString(string(s.bundle), "")
	defined := map[string]bool{}
	for _, m := range tokenDef.FindAllStringSubmatch(css, -1) {
		defined[m[1]] = true
	}
	var errs []error
	for _, t := range Contract {
		if !defined[t] {
			errs = append(errs, fmt.Errorf("designsystem %s: the contract's token --%s is not defined", s.name, t))
		}
	}
	missing := map[string]bool{}
	for _, m := range tokenUse.FindAllStringSubmatch(css, -1) {
		if t := m[1]; !defined[t] && !strings.HasPrefix(t, "_") {
			missing[t] = true
		}
	}
	names := make([]string, 0, len(missing))
	for t := range missing {
		names = append(names, t)
	}
	sort.Strings(names)
	for _, t := range names {
		errs = append(errs, fmt.Errorf("designsystem %s: var(--%s) is used without a fallback and never defined", s.name, t))
	}
	return errors.Join(errs...)
}
