package httpx

import "net/http"

// ShellCSS and ShellJS serve the navigation shell of the Grey projects: a sidebar on wide screens,
// a top bar with a burger opening it as a drawer on narrow ones. The markup and the colors it takes
// from the page are described in shell.css; the page's own stylesheet comes after it.
//
//	httpx.ShellRoutes(mux)   // shell.css, shell.js and the icons of the projects' dialog
//	<link rel="stylesheet" href="/static/shell.css"> <script src="/static/shell.js" defer></script>
var (
	ShellCSS = asset("shell.css", "text/css; charset=utf-8")
	ShellJS  = asset("shell.js", "text/javascript; charset=utf-8")
)

// ShellRoutes mounts the shell's files on a ServeMux: /static/shell.css, /static/shell.js and the
// icons of the "all projects" dialog (ProjectIconsPrefix).
func ShellRoutes(mux *http.ServeMux) {
	mux.Handle("GET /static/shell.css", ShellCSS)
	mux.Handle("GET /static/shell.js", ShellJS)
	mux.Handle("GET "+ProjectIconsPrefix+"{name}", ProjectIcons)
}
