package httpx

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"net/http"
	"time"
)

//go:embed assets
var assets embed.FS

// asset serves an embedded file of assets/ with its type, revalidated by its ETag (a page loads it
// as /static/<name>: it changes with a go_utils upgrade, the same URL).
func asset(name, contentType string, more ...string) http.Handler {
	data, err := assets.ReadFile("assets/" + name)
	if err != nil {
		panic(err)
	}
	for _, m := range more { // served as one file after it
		next, err := assets.ReadFile("assets/" + m)
		if err != nil {
			panic(err)
		}
		data = append(append(data, '\n'), next...)
	}
	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", contentType)
		h.Set("Cache-Control", "no-cache")
		h.Set("ETag", etag)
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
	})
}

// HTMXErrors serves the script that shows the errors of htmx requests (htmx does not swap 4xx/5xx
// responses, the user would see nothing): mount it next to the static files and load it after
// htmx; the page provides the element #htmx-error (see the script). It revalidates by ETag.
//
//	r.Get("/static/htmx-errors.js", httpx.HTMXErrors.ServeHTTP)
//	<script src="/static/htmx-errors.js" defer></script>
var HTMXErrors = asset("htmx-errors.js", "text/javascript; charset=utf-8")

// HTMXErrorText answers an htmx request with a short error text for the script of HTMXErrors
// (an ErrorPage does it for htmx requests instead of a whole page).
func HTMXErrorText(w http.ResponseWriter, status int, text string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Del("Content-Length")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text))
}
