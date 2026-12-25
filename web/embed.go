// Package web embeds the built admin UI assets served by the admin listener.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distRaw embed.FS

// DistFS returns a filesystem rooted at web/dist.
func DistFS() (fs.FS, error) {
	return fs.Sub(distRaw, "dist")
}

// HasBuild reports whether fsys contains a built index.html entry point.
func HasBuild(fsys fs.FS) bool {
	if fsys == nil {
		return false
	}

	info, err := fs.Stat(fsys, "index.html")
	return err == nil && !info.IsDir()
}
