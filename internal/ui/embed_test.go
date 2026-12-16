package ui

import (
	"io/fs"
	"testing"
)

func TestEmbeddedAssetsPresent(t *testing.T) {
	assets, err := Assets()
	if err != nil {
		t.Fatalf("Assets: %v", err)
	}

	required := []string{
		"index.html",
		"share.html",
		"styles.css",
		"app.js",
		"share.js",
		"qrcode.js",
		"logo.svg",
		"favicon.ico",
		"icon-256.png",
	}
	for _, name := range required {
		data, err := fs.ReadFile(assets, name)
		if err != nil {
			t.Errorf("missing embedded asset %q: %v", name, err)
			continue
		}
		if len(data) == 0 {
			t.Errorf("embedded asset %q is empty", name)
		}
	}
}
