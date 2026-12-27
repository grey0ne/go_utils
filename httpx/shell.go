package httpx

import "net/http"

// ShellCSS and ShellJS serve the navigation shell of the Grey projects: a sidebar on wide screens,
// a top bar with a burger opening it as a drawer on narrow ones. The markup and the colors it takes
// from the page are described in shell.css; the page's own stylesheet comes after it.
//
//	httpx.ShellRoutes(mux)   // shell.css, shell.js, confirm.js and the icons of the projects' dialog
//	<link rel="stylesheet" href="/static/shell.css"> <script src="/static/shell.js" defer></script>
//	<script src="/static/confirm.js" defer></script>
var (
	ShellCSS = asset("shell.css", "text/css; charset=utf-8")
	// ShellJS includes dialog.js (httpx.Dialog): every page of the shell has the modal dialog.
	ShellJS = asset("shell.js", "text/javascript; charset=utf-8", "dialog.js")
)

// ShellRoutes mounts the shell's files on a ServeMux: /static/shell.css, /static/shell.js, the
// pages' confirmation /static/confirm.js (Confirm) and the icons of the "services" dialog
// (ProjectIconsPrefix).
func ShellRoutes(mux *http.ServeMux) {
	mux.Handle("GET /static/shell.css", ShellCSS)
	mux.Handle("GET /static/shell.js", ShellJS)
	mux.Handle("GET /static/confirm.js", Confirm)
	mux.Handle("GET "+ProjectIconsPrefix+"{name}", ProjectIcons)
}
