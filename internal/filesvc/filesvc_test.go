package filesvc

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSafeJoinPreventsTraversal(t *testing.T) {
	root := t.TempDir()
	joined, err := SafeJoin(root, "../../etc/passwd")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// CleanRel clamps leading .. so the resolved path MUST remain inside root.
	rel, err := filepath.Rel(root, joined)
	if err != nil || strings.HasPrefix(rel, "..") {
		t.Fatalf("path escaped root: root=%s joined=%s rel=%s", root, joined, rel)
	}
}

func TestFileOperationsAndHiddenFilter(t *testing.T) {
	root := t.TempDir()

	if err := os.WriteFile(filepath.Join(root, ".secret"), []byte("hidden"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateDir(root, "/", "docs"); err != nil {
		t.Fatalf("CreateDir: %v", err)
	}
	if _, err := SaveUpload(root, "/docs", "hello.txt", bytes.NewBufferString("hello world"), 1024); err != nil {
		t.Fatalf("SaveUpload: %v", err)
	}
	if _, err := SaveUpload(root, "/docs", "big.bin", bytes.NewBufferString("0123456789"), 5); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}

	entries, err := List(root, "/", false)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "docs" {
		t.Fatalf("expected only docs when showHidden=false, got %+v", entries)
	}

	entriesWithHidden, err := List(root, "/", true)
	if err != nil {
		t.Fatalf("List showHidden=true: %v", err)
	}
	if len(entriesWithHidden) != 2 {
		t.Fatalf("expected 2 entries when showHidden=true, got %d", len(entriesWithHidden))
	}

	newRel, err := Rename(root, "/docs/hello.txt", "greeting.txt")
	if err != nil || newRel != "/docs/greeting.txt" {
		t.Fatalf("Rename failed: rel=%q err=%v", newRel, err)
	}

	if err := Delete(root, "/docs/greeting.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := Delete(root, "/"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath when deleting root, got %v", err)
	}
}
