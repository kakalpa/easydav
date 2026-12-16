package sharelinks

import (
	"path/filepath"
	"testing"
)

func TestShareLinksLifecyclePasswordAndExpiry(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "links.json")
	store := NewStore(storePath)

	pub, err := store.Create(CreateOptions{
		Path:          "/Photos/trip.jpg",
		Password:      "secret42",
		ExpiresInHour: 24,
		MaxDownloads:  1,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !pub.HasPassword || pub.Expired {
		t.Fatalf("unexpected created link: %+v", pub)
	}

	// Reload from disk to verify persistence.
	reloaded := NewStore(storePath)
	link, ok := reloaded.Get(pub.Token)
	if !ok {
		t.Fatal("expected link to persist on disk")
	}
	if !link.CheckPassword("secret42") || link.CheckPassword("wrong") {
		t.Fatal("password check failed")
	}

	reloaded.RecordDownload(pub.Token)
	after, _ := reloaded.Get(pub.Token)
	if !after.IsExpired() {
		t.Fatal("expected one-time link to expire after 1 download")
	}

	if err := reloaded.Delete(pub.Token); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if len(reloaded.List()) != 0 {
		t.Fatal("expected 0 links after Delete")
	}
}
