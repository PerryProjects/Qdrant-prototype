// Package web embeds the built single-page frontend (run `npm run build` in this directory first).
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist returns the built frontend with index.html at its root. When the frontend has not been built,
// the directory only contains a placeholder and the server answers with a hint instead.
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		return nil // cannot happen: the directory is embedded
	}
	return sub
}
