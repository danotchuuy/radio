// Package web holds the built front end so that the radio binary can serve it.
//
// The build output (web/dist) is not committed. A placeholder, web/dist/.gitkeep, is, so
// that this package compiles on a fresh clone before `npm run build` has been run. In that
// state Dist returns a tree with no index.html; build the front end first for a real binary:
//
//	cd web && npm ci && npm run build
package web

import (
	"embed"
	"io/fs"
)

// The "all:" prefix includes files whose names start with "." or "_", which the
// placeholder needs and which keeps any such build output from being dropped silently.
//
//go:embed all:dist
var dist embed.FS

// Dist returns the built front end: index.html (the application), landing.html (the
// public landing page) and assets/ (content-hashed files that can be cached for a long time).
func Dist() (fs.FS, error) {
	return fs.Sub(dist, "dist")
}

// Built reports whether the embedded tree contains a real build, not just the placeholder.
func Built() bool {
	_, err := fs.Stat(dist, "dist/index.html")
	return err == nil
}
