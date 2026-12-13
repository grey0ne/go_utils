package httpx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCombobox(t *testing.T) {
	rec := httptest.NewRecorder()
	Combobox.ServeHTTP(rec, httptest.NewRequest("GET", "/static/combobox.js", nil))
	etag := rec.Header().Get("ETag")
	if rec.Code != 200 || etag == "" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") ||
		!strings.Contains(rec.Body.String(), "data-combobox") {
		t.Fatalf("script: %d %v", rec.Code, rec.Header())
	}
	req := httptest.NewRequest("GET", "/static/combobox.js", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	Combobox.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("revalidation: %d", rec.Code)
	}
}

func TestOptions(t *testing.T) {
	for raw, want := range map[string]string{
		"":                       "",
		"  яндекс   go ":         "яндекс go",
		strings.Repeat("я", 150): strings.Repeat("я", MaxOptionsQuery),
		"a%26b":                  "a&b",
	} {
		r := httptest.NewRequest("GET", "/options?q="+strings.ReplaceAll(raw, " ", "%20"), nil)
		if got := OptionsQuery(r); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}

	rec := httptest.NewRecorder()
	WriteOptions(rec, nil)
	if rec.Body.String() != `{"options":[]}`+"\n" || rec.Header().Get("Cache-Control") != "no-store" ||
		!strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("empty: %q %v", rec.Body.String(), rec.Header())
	}
	rec = httptest.NewRecorder()
	WriteOptions(rec, []Option{{Value: "1", Label: "<b>Яндекс</b>", Hint: "5"}, {Value: "2", Label: "Apple"}})
	var got struct{ Options []Option }
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Options) != 2 || got.Options[0].Label != "<b>Яндекс</b>" ||
		strings.Contains(rec.Body.String(), "<b>") || strings.Contains(rec.Body.String(), `"hint":""`) {
		t.Fatalf("options: %s %v", rec.Body.String(), err)
	}
}
