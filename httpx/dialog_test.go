package httpx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDialogScript(t *testing.T) {
	rec := httptest.NewRecorder()
	Dialog.ServeHTTP(rec, httptest.NewRequest("GET", "/static/dialog.js", nil))
	if rec.Code != 200 || rec.Header().Get("ETag") == "" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") ||
		!strings.Contains(rec.Body.String(), "data-dialog") {
		t.Fatalf("script: %d %v", rec.Code, rec.Header())
	}
}

func TestInDialog(t *testing.T) {
	for _, c := range []struct {
		headers map[string]string
		want    bool
	}{
		{nil, false},
		{map[string]string{"HX-Request": "true"}, false},
		{map[string]string{"HX-Request": "true", "HX-Target": "list"}, false},
		{map[string]string{"HX-Request": "true", "HX-Target": "dialog"}, true},
		{map[string]string{"HX-Request": "true", "HX-Target": "dialog", "HX-Boosted": "true"}, false},
		{map[string]string{"HX-Request": "true", "HX-Target": "dialog", "HX-History-Restore-Request": "true"}, false},
		{map[string]string{"HX-Target": "dialog"}, false},
	} {
		r := httptest.NewRequest("GET", "/things/new", nil)
		for k, v := range c.headers {
			r.Header.Set(k, v)
		}
		if got := InDialog(r); got != c.want {
			t.Errorf("%v: %v", c.headers, got)
		}
	}
}

func TestDialogDone(t *testing.T) {
	// A plain request: 303 to the page.
	rec := httptest.NewRecorder()
	DialogDone(rec, httptest.NewRequest("POST", "/things/1", nil), "/things?page=2")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/things?page=2" || rec.Header().Get("HX-Location") != "" {
		t.Fatalf("plain: %d %v", rec.Code, rec.Header())
	}
	// From the dialog: htmx loads the page into the body, nothing is swapped into the dialog.
	r := httptest.NewRequest("POST", "/things/1", nil)
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-Target", "dialog")
	rec = httptest.NewRecorder()
	DialogDone(rec, r, "/things?q=a&page=2")
	var loc struct{ Path, Target string }
	if err := json.Unmarshal([]byte(rec.Header().Get("HX-Location")), &loc); err != nil || rec.Code != http.StatusOK ||
		loc.Path != "/things?q=a&page=2" || loc.Target != "body" || rec.Header().Get("Location") != "" || rec.Body.Len() != 0 {
		t.Fatalf("dialog: %d %v %+v", rec.Code, rec.Header(), loc)
	}
}

func TestConfirmScript(t *testing.T) {
	mux := http.NewServeMux()
	ShellRoutes(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/static/confirm.js", nil))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") ||
		!strings.Contains(body, "if (window.greyConfirm) return;") || !strings.Contains(body, "htmx:confirm") ||
		!strings.Contains(body, `"data-adminx-confirm"`) || !strings.Contains(body, `"hx-confirm"`) || strings.Contains(body, "window.confirm(") {
		t.Fatalf("script: %d %v", rec.Code, rec.Header())
	}
}
