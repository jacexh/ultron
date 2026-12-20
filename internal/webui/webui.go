// Package webui holds the build output of the Web interface, whose source is
// in web/ at the root of the repository. The output is committed, so that
// the module builds without Node; `make web` rebuilds it.
package webui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// FS returns the build output, with index.html at its root.
func FS() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // "dist" is a valid path
	}
	return sub
}
