package httpx

import (
	"bytes"
	"net/http"
	"strings"
)

// ErrorPage renders the page of an error response: its status and the text the handler gave to
// http.Error ("" for the routers' own 404 / 405 texts and for http.StatusText). It returns false
// to keep the original response (e.g. for a request that does not want HTML: see WantsHTML).
type ErrorPage func(w http.ResponseWriter, r *http.Request, status int, message string) bool

// ErrorPages replaces the plain-text error responses of the handlers inside it with the
// project's page: http.Error, http.NotFound, the 404 and 405 of http.ServeMux and chi (whatever
// the router), the 500 of Recover (put Recover inside). Responses with a body type of their own
// (JSON errors of an API, an HTML page) and statuses below 400 pass unchanged; the headers the
// handler set stay (Allow of a 405). Put it inside the middleware the page needs (the language
// of i18n.Middleware, the session):
//
//	r.Use(bundle.Middleware(cookie), httpx.ErrorPages(s.errorPage), httpx.Recover(log))
func ErrorPages(page ErrorPage) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ew := &errorWriter{ResponseWriter: w}
			next.ServeHTTP(ew, r)
			if ew.status == 0 {
				return
			}
			msg := strings.TrimSpace(ew.body.String())
			if isStockErrorText(msg, ew.status) {
				msg = ""
			}
			h := w.Header()
			h.Del("Content-Type")
			h.Del("Content-Length")
			if page(w, r, ew.status, msg) {
				return
			}
			h.Set("Content-Type", ew.contentType)
			w.WriteHeader(ew.status)
			_, _ = w.Write(ew.body.Bytes())
		})
	}
}

// WantsHTML: the request is a browser's page or an htmx request, not an API call.
func WantsHTML(r *http.Request) bool {
	return IsHTMX(r) || strings.Contains(r.Header.Get("Accept"), "text/html")
}

// isStockErrorText: the text says nothing the status does not ("Not Found", "404 page not found").
func isStockErrorText(msg string, status int) bool {
	return msg == "" || strings.EqualFold(msg, http.StatusText(status)) ||
		strings.EqualFold(msg, "404 page not found")
}

// maxErrorText: the error text kept for the page (a plain-text error is a short message).
const maxErrorText = 4 << 10

// errorWriter holds back a plain-text error response until the handler returns.
type errorWriter struct {
	http.ResponseWriter
	wroteHeader bool
	status      int // != 0: an intercepted error
	contentType string
	body        bytes.Buffer
}

func (w *errorWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	if code >= 100 && code < 200 { // informational: more headers follow
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.wroteHeader = true
	ct := w.Header().Get("Content-Type")
	if code >= 400 && (ct == "" || strings.HasPrefix(ct, "text/plain")) {
		w.status, w.contentType = code, ct
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *errorWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader { // an implicit 200: the writer below detects the content type as usual
		w.wroteHeader = true
	}
	if w.status != 0 {
		if room := maxErrorText - w.body.Len(); room > 0 {
			w.body.Write(b[:min(len(b), room)])
		}
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

func (w *errorWriter) Flush() {
	if w.status != 0 {
		return
	}
	w.wroteHeader = true
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *errorWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
