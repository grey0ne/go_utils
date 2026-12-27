package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestShell(t *testing.T) {
	for _, c := range []struct {
		h          http.Handler
		ctype, has string
	}{{ShellCSS, "text/css", ".shell-nav"}, {ShellJS, "text/javascript", "data-shell-toggle"}, {ShellJS, "text/javascript", "window.greyDialog"}} {
		rec := httptest.NewRecorder()
		c.h.ServeHTTP(rec, httptest.NewRequest("GET", "/static/x", nil))
		etag := rec.Header().Get("ETag")
		if rec.Code != 200 || etag == "" || !strings.HasPrefix(rec.Header().Get("Content-Type"), c.ctype) || !strings.Contains(rec.Body.String(), c.has) {
			t.Fatalf("%s: %d %v", c.ctype, rec.Code, rec.Header())
		}
		req := httptest.NewRequest("GET", "/static/x", nil)
		req.Header.Set("If-None-Match", etag)
		rec = httptest.NewRecorder()
		c.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotModified {
			t.Fatalf("%s revalidation: %d", c.ctype, rec.Code)
		}
	}
}
