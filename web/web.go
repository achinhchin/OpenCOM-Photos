// Package web embeds the HTML templates and static files.
package web

import (
	"embed"
	"io/fs"
)

//go:embed templates static
var files embed.FS

// Templates holds web/templates/**.html.
var Templates, _ = fs.Sub(files, "templates")

// Static holds web/static (served at /static/).
var Static, _ = fs.Sub(files, "static")
