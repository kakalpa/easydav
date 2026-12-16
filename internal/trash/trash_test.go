package trash

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTrashMoveRestoreCollisionAndEmpty(t *testing.T) {
	dir := t.TempDir()
	trashDir := filepath.Join(dir, "trash")
	workDir := filepath.Join(dir, "work")
	_ = os.MkdirAll(workDir, 0o755)

	mgr := NewManager(trashDir)

	fileA := filepath.Join(workDir, "photo.jpg")
	_ = os.WriteFile(fileA, []byte("original-photo"), 0o644)

	it, err := mgr.MoveToTrash(fileA, "/photo.jpg", "alice")
	if err != nil {
		t.Fatalf("MoveToTrash: %v", err)
	}
	if _, err := os.Stat(fileA); !os.IsNotExist(err) {
		t.Fatal("expected original file to be moved out of workDir")
	}

	// Reload from disk to verify persistence.
	mgr2 := NewManager(trashDir)
	items, total := mgr2.List()
	if len(items) != 1 || total != int64(len("original-photo")) {
		t.Fatalf("unexpected trash list after reload: len=%d total=%d", len(items), total)
	}

	// Create a conflicting file at the original location to verify safe restore renaming.
	_ = os.WriteFile(fileA, []byte("new-photo"), 0o644)
	restoredPath, err := mgr2.Restore(it.ID)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if restoredPath == fileA {
		t.Fatal("expected restored file to use a unique name to avoid overwriting existing file")
	}
	b, _ := os.ReadFile(restoredPath)
	if string(b) != "original-photo" {
		t.Fatalf("unexpected restored contents: %q", string(b))
	}

	// Move a folder to trash and empty trash.
	subDir := filepath.Join(workDir, "album")
	_ = os.MkdirAll(subDir, 0o755)
	_ = os.WriteFile(filepath.Join(subDir, "1.txt"), []byte("12345"), 0o644)
	if _, err := mgr2.MoveToTrash(subDir, "/album", "bob"); err != nil {
		t.Fatalf("MoveToTrash dir: %v", err)
	}
	if err := mgr2.Empty(); err != nil {
		t.Fatalf("Empty: %v", err)
	}
	items, _ = mgr2.List()
	if len(items) != 0 {
		t.Fatalf("expected empty trash, got %d items", len(items))
	}
}
