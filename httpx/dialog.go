package httpx

import (
	"encoding/json"
	"net/http"
)

// Dialog serves the script of the pages' modal dialog: a form (a new record, an edit) opened over
// the page instead of below it or in place of it. Mount it next to the static files and load it
// after htmx; the markup is described in the script and in the README (Dialog).
//
//	mux.Handle("GET /static/dialog.js", httpx.Dialog)
//	<script src="/static/dialog.js" defer></script>
//	<dialog id="dialog" class="dialog" data-dialog aria-labelledby="dialog-title"></dialog>
//
// The same URL serves the form as a page of its own to a plain request (a link opened in a new
// tab, a reload): InDialog tells the two apart, DialogDone ends a successful submission.
var Dialog = asset("dialog.js", "text/javascript; charset=utf-8")

// Confirm serves the script of the pages' confirmation: a modal dialog in place of the browser's
// confirm() for forms with data-confirm (and adminx's data-adminx-confirm) and htmx's hx-confirm;
// mounted by ShellRoutes, loaded by every page (the markup is described in the script and in the
// README, Confirm). Loaded twice it listens once.
//
//	<script src="/static/confirm.js" defer></script>
//	<form method="post" action="/things/1/delete" data-confirm="Delete the thing?">…
var Confirm = asset("confirm.js", "text/javascript; charset=utf-8")

// DialogID is the id of the page's dialog element: the htmx target of its openers and forms.
const DialogID = "dialog"

// InDialog: the request is htmx's and its answer goes into the page's dialog (HX-Target
// "dialog"), so the handler writes only the dialog's content; otherwise the whole page.
func InDialog(r *http.Request) bool {
	return IsHTMX(r) && r.Header.Get("HX-Target") == DialogID &&
		r.Header.Get("HX-History-Restore-Request") == "" && r.Header.Get("HX-Boosted") == ""
}

// DialogDone ends a successful submission of a form: from the dialog, htmx loads the page `to`
// into the body (HX-Location: the dialog closes with the page it was on, the URL is pushed), so
// the answer is never swapped into the dialog; a plain request is redirected with 303. `to` must
// be a path of the site (LocalPath).
func DialogDone(w http.ResponseWriter, r *http.Request, to string) {
	if !InDialog(r) {
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	loc, _ := json.Marshal(struct {
		Path   string `json:"path"`
		Target string `json:"target"`
	}{to, "body"})
	w.Header().Set("HX-Location", string(loc))
	w.WriteHeader(http.StatusOK)
}
