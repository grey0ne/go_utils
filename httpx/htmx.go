package httpx

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"net/http"
	"time"
)

//go:embed assets/htmx-errors.js
var htmxErrorsJS []byte

var htmxErrorsETag = func() string {
	sum := sha256.Sum256(htmxErrorsJS)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}()

// HTMXErrors serves the script that shows the errors of htmx requests (htmx does not swap 4xx/5xx
// responses, the user would see nothing): mount it next to the static files and load it after
// htmx; the page provides the element #htmx-error (see the script). It revalidates by ETag.
//
//	r.Get("/static/htmx-errors.js", httpx.HTMXErrors.ServeHTTP)
//	<script src="/static/htmx-errors.js" defer></script>
var HTMXErrors http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/javascript; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", htmxErrorsETag)
	http.ServeContent(w, r, "htmx-errors.js", time.Time{}, bytes.NewReader(htmxErrorsJS))
})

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
