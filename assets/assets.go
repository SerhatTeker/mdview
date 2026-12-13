// Package assets holds the vendored browser files, embedded in the binary.
//
// The files in vendor/ are written by tools/update-assets, which also writes
// vendor/SHA256SUMS. Do not edit them by hand.
package assets

import (
	"embed"
	"io/fs"
)

//go:embed vendor/mermaid.min.js
var vendor embed.FS

// FS serves the vendored files by their plain names, such as "mermaid.min.js".
var FS fs.FS = sub(vendor, "vendor")

func sub(fsys fs.FS, dir string) fs.FS {
	s, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(err)
	}
	return s
}
