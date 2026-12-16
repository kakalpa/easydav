package ui

import (
	"embed"
	"io/fs"
)

//go:embed all:assets
var embeddedAssets embed.FS

// Assets returns the embedded static UI assets rooted at the assets directory.
func Assets() (fs.FS, error) {
	return fs.Sub(embeddedAssets, "assets")
}
