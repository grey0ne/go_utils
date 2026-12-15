// Package service is the design system of the Grey service projects (money, mail, metrics, todo,
// feedback…): tokens (light and dark), the base and the components, with the project's brand as
// the only colour of its own. Its catalogue is gallery.html, its documentation README.md.
//
//	mux.Handle("GET "+service.System.Prefix(), service.System)   // /static/ds/service/…
//	<head>… {{designSystem}} <link rel="stylesheet" href="/static/shell.css"> <link rel="stylesheet" href="/static/app.css?v=…">
//	                ^ service.System.Tags()
//
// The catalogue of a running project: /static/ds/service/gallery.html.
package service

import (
	"embed"

	designsystem "github.com/grey0ne/go_utils/design_systems"
)

//go:embed tokens.css base.css components.css gallery.html gallery.css
var files embed.FS

// System is the service design system: the bundle service.css is tokens.css, base.css and
// components.css in this order.
var System = designsystem.Must(designsystem.New("service", files, "tokens.css", "base.css", "components.css"))
