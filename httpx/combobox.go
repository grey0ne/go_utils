package httpx

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed assets/combobox.js
var comboboxJS []byte

var comboboxETag = func() string {
	sum := sha256.Sum256(comboboxJS)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}()

// Combobox serves the script of a combobox whose options the server finds as the user types (for
// choices too many for a <select>): mount it next to the static files and load it on the pages;
// the markup and the JSON it reads are described in the script. It revalidates by ETag.
//
//	mux.Handle("GET /static/combobox.js", httpx.Combobox)
//	<script src="/static/combobox.js" defer></script>
//
// The options endpoint reads the typed text with OptionsQuery and answers with WriteOptions.
var Combobox http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/javascript; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", comboboxETag)
	http.ServeContent(w, r, "combobox.js", time.Time{}, bytes.NewReader(comboboxJS))
})

// Option is one choice of a combobox: the value the form sends, the label shown and typed, and
// an optional hint shown next to it (a count, a code).
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
	Hint  string `json:"hint,omitempty"`
}

// MaxOptionsQuery caps the text OptionsQuery returns (longer text matches nothing useful).
const MaxOptionsQuery = 100

// OptionsQuery returns the text typed into a combobox (the q parameter): trimmed, inner spaces
// folded, at most MaxOptionsQuery characters.
func OptionsQuery(r *http.Request) string {
	q := strings.Join(strings.Fields(r.URL.Query().Get("q")), " ")
	if utf8.RuneCountInString(q) > MaxOptionsQuery {
		q = string([]rune(q)[:MaxOptionsQuery])
	}
	return q
}

// WriteOptions answers a combobox's request: {"options": [...]} (never null), not cached (the
// options depend on the data, which changes).
func WriteOptions(w http.ResponseWriter, opts []Option) {
	if opts == nil {
		opts = []Option{}
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(struct {
		Options []Option `json:"options"`
	}{opts})
}
