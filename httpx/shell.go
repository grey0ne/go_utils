package httpx

// ShellCSS and ShellJS serve the navigation shell of the Grey projects: a sidebar on wide screens,
// a top bar with a burger opening it as a drawer on narrow ones. The markup and the colors it takes
// from the page are described in shell.css; the page's own stylesheet comes after it.
//
//	mux.Handle("GET /static/shell.css", httpx.ShellCSS)
//	mux.Handle("GET /static/shell.js", httpx.ShellJS)
//	<link rel="stylesheet" href="/static/shell.css"> <script src="/static/shell.js" defer></script>
var (
	ShellCSS = asset("shell.css", "text/css; charset=utf-8")
	ShellJS  = asset("shell.js", "text/javascript; charset=utf-8")
)
