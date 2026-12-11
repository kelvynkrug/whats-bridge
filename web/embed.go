// Package web embeds the dashboard (static HTML, CSS and JS, no build step) that the
// daemon serves under /dashboard/.
package web

import (
	"embed"
	"io/fs"
)

// mock-data.js stays out on purpose: the mock mode is for development only and runs from
// the web/ folder served directly (see the header of app.js).
//
//go:embed index.html app.js i18n.js style.css manifest.webmanifest app-icon.svg apple-touch-icon.png icon-512.png
var files embed.FS

// FS returns the dashboard files, with index.html at the root.
func FS() fs.FS {
	return files
}
