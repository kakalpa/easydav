package trash

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Item represents a deleted file or folder held in EasyDAV's Recycle Bin.
type Item struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	OriginalRel string    `json:"original_rel"`
	OriginalAbs string    `json:"original_abs"`
	IsDir       bool      `json:"is_dir"`
	Size        int64     `json:"size"`
	DeletedBy   string    `json:"deleted_by"`
	DeletedAt   time.Time `json:"deleted_at"`
}

// Manager provides thread-safe Recycle Bin operations (soft-delete, list, restore, permanent delete).
type Manager struct {
	mu       sync.Mutex
	rootDir  string
	itemsDir string
	metaFile string
	items    map[string]Item
}

// NewManager initializes a Trash Manager stored under rootDir.
func NewManager(rootDir string) *Manager {
	m := &Manager{
		rootDir:  rootDir,
		itemsDir: filepath.Join(rootDir, "items"),
		metaFile: filepath.Join(rootDir, "index.json"),
		items:    make(map[string]Item),
	}
	m.load()
	return m
}

func (m *Manager) load() {
	data, err := os.ReadFile(m.metaFile)
	if err != nil {
		return
	}
	var list []Item
	if err := json.Unmarshal(data, &list); err != nil {
		return
	}
	for _, it := range list {
		if _, err := os.Stat(filepath.Join(m.itemsDir, it.ID)); err == nil {
			m.items[it.ID] = it
		}
	}
}

func (m *Manager) saveLocked() error {
	if err := os.MkdirAll(m.itemsDir, 0o700); err != nil {
		return err
	}
	list := make([]Item, 0, len(m.items))
	for _, it := range m.items {
		list = append(list, it)
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.metaFile + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.metaFile)
}

func newID() string {
	var b [10]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// MoveToTrash moves absPath into the Recycle Bin instead of deleting it permanently.
func (m *Manager) MoveToTrash(absPath, originalRel, deletedBy string) (Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	st, err := os.Stat(absPath)
	if err != nil {
		return Item{}, err
	}
	if err := os.MkdirAll(m.itemsDir, 0o700); err != nil {
		return Item{}, fmt.Errorf("create trash dir: %w", err)
	}

	size := st.Size()
	if st.IsDir() {
		size = dirSize(absPath)
	}

	id := newID()
	dst := filepath.Join(m.itemsDir, id)
	if err := movePath(absPath, dst); err != nil {
		return Item{}, fmt.Errorf("move to trash: %w", err)
	}

	if deletedBy == "" {
		deletedBy = "local"
	}
	it := Item{
		ID:          id,
		Name:        filepath.Base(absPath),
		OriginalRel: originalRel,
		OriginalAbs: absPath,
		IsDir:       st.IsDir(),
		Size:        size,
		DeletedBy:   deletedBy,
		DeletedAt:   time.Now().UTC(),
	}
	m.items[id] = it
	_ = m.saveLocked()
	return it, nil
}

// List returns trashed items sorted newest first, plus total byte size.
func (m *Manager) List() ([]Item, int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Item, 0, len(m.items))
	var total int64
	for id, it := range m.items {
		if _, err := os.Stat(filepath.Join(m.itemsDir, id)); err != nil {
			delete(m.items, id)
			continue
		}
		out = append(out, it)
		total += it.Size
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].DeletedAt.After(out[j].DeletedAt)
	})
	return out, total
}

// Restore moves an item back to its original path (avoiding overwriting existing files).
func (m *Manager) Restore(id string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	it, ok := m.items[id]
	if !ok {
		return "", errors.New("trash item not found")
	}
	src := filepath.Join(m.itemsDir, id)
	if _, err := os.Stat(src); err != nil {
		delete(m.items, id)
		_ = m.saveLocked()
		return "", errors.New("trash payload missing")
	}

	target := uniqueRestorePath(it.OriginalAbs)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", fmt.Errorf("create restore parent dir: %w", err)
	}
	if err := movePath(src, target); err != nil {
		return "", fmt.Errorf("restore file: %w", err)
	}
	delete(m.items, id)
	_ = m.saveLocked()
	return target, nil
}

// DeletePermanent permanently removes a single item from the Recycle Bin.
func (m *Manager) DeletePermanent(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.items[id]; !ok {
		return errors.New("trash item not found")
	}
	_ = os.RemoveAll(filepath.Join(m.itemsDir, id))
	delete(m.items, id)
	return m.saveLocked()
}

// Empty permanently removes every item in the Recycle Bin.
func (m *Manager) Empty() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for id := range m.items {
		_ = os.RemoveAll(filepath.Join(m.itemsDir, id))
	}
	m.items = make(map[string]Item)
	return m.saveLocked()
}

func uniqueRestorePath(orig string) string {
	if _, err := os.Stat(orig); errors.Is(err, os.ErrNotExist) {
		return orig
	}
	dir := filepath.Dir(orig)
	base := filepath.Base(orig)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 1; i <= 999; i++ {
		cand := filepath.Join(dir, fmt.Sprintf("%s (restored %d)%s", stem, i, ext))
		if _, err := os.Stat(cand); errors.Is(err, os.ErrNotExist) {
			return cand
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s-restored-%d%s", stem, time.Now().Unix(), ext))
}

func dirSize(root string) int64 {
	var total int64
	_ = filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func movePath(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Cross-device fallback: copy recursively then remove original.
	if err := copyRecursive(src, dst); err != nil {
		_ = os.RemoveAll(dst)
		return err
	}
	return os.RemoveAll(src)
}

func copyRecursive(src, dst string) error {
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	if st.IsDir() {
		if err := os.MkdirAll(dst, st.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyRecursive(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, st.Mode().Perm())
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}
