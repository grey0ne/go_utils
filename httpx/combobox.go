package httpx

import (
	"encoding/json"
	"net/http"
	"strings"
	"unicode/utf8"
)

// Combobox serves the script of a combobox whose options the server finds as the user types (for
// choices too many for a <select>): mount it next to the static files and load it on the pages;
// the markup and the JSON it reads are described in the script. It revalidates by ETag.
//
//	mux.Handle("GET /static/combobox.js", httpx.Combobox)
//	<script src="/static/combobox.js" defer></script>
//
// The options endpoint reads the typed text with OptionsQuery and answers with WriteOptions.
var Combobox = asset("combobox.js", "text/javascript; charset=utf-8")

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
