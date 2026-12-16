package filesvc

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"easydav/internal/config"
	"easydav/internal/trash"
)

func TestMountSetMultiShareNestedUploadZIPAndTrash(t *testing.T) {
	root := t.TempDir()
	photosDir := filepath.Join(root, "photos")
	docsDir := filepath.Join(root, "docs")
	_ = os.MkdirAll(photosDir, 0o755)
	_ = os.MkdirAll(docsDir, 0o755)

	cfg := config.Default()
	cfg.Shares = []config.ShareMount{
		{Name: "Photos", Path: photosDir, ReadOnly: false},
		{Name: "Docs", Path: docsDir, ReadOnly: true},
	}

	ms, err := NewMountSet(cfg, "/")
	if err != nil {
		t.Fatalf("NewMountSet: %v", err)
	}
	if !ms.IsMulti() {
		t.Fatal("expected IsMulti()=true")
	}

	rootEntries, err := ms.List("/", false)
	if err != nil || len(rootEntries) != 2 {
		t.Fatalf("expected 2 virtual root mounts, got len=%d err=%v", len(rootEntries), err)
	}

	// Nested folder upload inside writable Photos mount
	if _, err := ms.SaveUpload("/Photos", "Trip2026/Day1/beach.txt", bytes.NewBufferString("sunny"), 1024); err != nil {
		t.Fatalf("nested SaveUpload: %v", err)
	}

	// Uploading into Read-Only Docs mount must fail
	if _, err := ms.SaveUpload("/Docs", "nope.txt", bytes.NewBufferString("blocked"), 1024); err != ErrReadOnly {
		t.Fatalf("expected ErrReadOnly on Docs mount, got %v", err)
	}

	// StreamZIP of /Photos
	var zipBuf bytes.Buffer
	if err := ms.StreamZIP(&zipBuf, []string{"/Photos"}, false); err != nil {
		t.Fatalf("StreamZIP: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBuf.Bytes()), int64(zipBuf.Len()))
	if err != nil {
		t.Fatalf("open generated zip: %v", err)
	}
	if len(zr.File) != 1 || zr.File[0].Name != "Photos/Trip2026/Day1/beach.txt" {
		t.Fatalf("unexpected zip entries: %+v", zr.File)
	}

	// Delete into Trash
	tm := trash.NewManager(filepath.Join(root, "trash"))
	if err := ms.Delete("/Photos/Trip2026/Day1/beach.txt", tm, true, "tester"); err != nil {
		t.Fatalf("Delete to trash: %v", err)
	}
	trashed, _ := tm.List()
	if len(trashed) != 1 || trashed[0].Name != "beach.txt" {
		t.Fatalf("expected beach.txt in trash, got %+v", trashed)
	}
}
