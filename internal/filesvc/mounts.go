package filesvc

import (
	"archive/zip"
	"bufio"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"easydav/internal/config"
	"easydav/internal/trash"
)

const uploadBufSize = 4 * 1024 * 1024 // 4 MB sequential write buffer for high-speed 4K/multi-GB uploads

var copyBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, uploadBufSize)
		return &b
	},
}

// FastCopy streams from src to dst using a pooled 4 MB buffer to minimize syscalls and GC overhead.
func FastCopy(dst io.Writer, src io.Reader) (int64, error) {
	bufPtr := copyBufPool.Get().(*[]byte)
	defer copyBufPool.Put(bufPtr)
	return io.CopyBuffer(dst, src, *bufPtr)
}

var (
	ErrReadOnly      = errors.New("this folder is read-only")
	ErrVirtualRootOp = errors.New("cannot modify top-level virtual mount list; choose a shared folder first")
)

// MountSet resolves virtual paths against either a single root directory or multiple named ShareMounts.
type MountSet struct {
	singleRoot string
	singleRO   bool
	mounts     []config.ShareMount
	byName     map[string]config.ShareMount
}

// NewMountSet builds a MountSet for the given config and optional user subpath scope.
func NewMountSet(cfg *config.Config, userSubPath string) (*MountSet, error) {
	sub := config.NormalizeSubPath(userSubPath)

	if len(cfg.Shares) == 0 {
		root := cfg.SharedDir
		if sub != "/" {
			joined, err := SafeJoin(cfg.SharedDir, sub)
			if err != nil {
				return nil, err
			}
			_ = os.MkdirAll(joined, 0o755)
			root = joined
		}
		return &MountSet{
			singleRoot: filepath.Clean(root),
			singleRO:   cfg.ReadOnly,
		}, nil
	}

	// Multi-share mode: if a user is scoped to a specific mount (e.g. /Photos or /Photos/2026),
	// jail them directly into that mount as a singleRoot MountSet.
	if sub != "/" {
		segs := strings.Split(strings.TrimPrefix(sub, "/"), "/")
		mountName := segs[0]
		for _, m := range cfg.Shares {
			if strings.EqualFold(m.Name, mountName) {
				innerRel := "/"
				if len(segs) > 1 {
					innerRel = "/" + strings.Join(segs[1:], "/")
				}
				joined, err := SafeJoin(m.Path, innerRel)
				if err != nil {
					return nil, err
				}
				_ = os.MkdirAll(joined, 0o755)
				return &MountSet{
					singleRoot: filepath.Clean(joined),
					singleRO:   cfg.ReadOnly || m.ReadOnly,
				}, nil
			}
		}
		return nil, ErrInvalidPath
	}

	ms := &MountSet{
		mounts: make([]config.ShareMount, 0, len(cfg.Shares)),
		byName: make(map[string]config.ShareMount, len(cfg.Shares)),
	}
	for _, m := range cfg.Shares {
		cp := m
		cp.ReadOnly = cfg.ReadOnly || m.ReadOnly
		ms.mounts = append(ms.mounts, cp)
		ms.byName[strings.ToLower(cp.Name)] = cp
	}
	return ms, nil
}

// IsMulti reports whether this MountSet exposes multiple virtual folders at "/".
func (ms *MountSet) IsMulti() bool {
	return len(ms.mounts) > 0
}

// Mounts returns a copy of configured virtual mounts (empty in single-root mode).
func (ms *MountSet) Mounts() []config.ShareMount {
	out := make([]config.ShareMount, len(ms.mounts))
	copy(out, ms.mounts)
	return out
}

// RootDirs returns all local OS root directories belonging to this MountSet (for quota accounting).
func (ms *MountSet) RootDirs() []string {
	if !ms.IsMulti() {
		return []string{ms.singleRoot}
	}
	dirs := make([]string, 0, len(ms.mounts))
	for _, m := range ms.mounts {
		dirs = append(dirs, m.Path)
	}
	return dirs
}

// UniqueUploadRelPath returns a collision-free relative file path inside dirRel (used in Drop Box mode).
func (ms *MountSet) UniqueUploadRelPath(dirRel, relFilePath string) string {
	norm := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(relFilePath), "\\", "/"), "/")
	if norm == "" {
		return relFilePath
	}
	cleanedDir := CleanRel(dirRel)
	candRel := path.Join(cleanedDir, norm)
	abs, _, _, err := ms.Resolve(candRel)
	if err != nil {
		return norm
	}
	if _, statErr := os.Stat(abs); errors.Is(statErr, os.ErrNotExist) {
		return norm
	}
	subDir := path.Dir(norm)
	base := path.Base(norm)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 1; i <= 999; i++ {
		altBase := stem + " (" + strconvItoa(i) + ")" + ext
		alt := altBase
		if subDir != "." && subDir != "" {
			alt = path.Join(subDir, altBase)
		}
		absAlt, _, _, err := ms.Resolve(path.Join(cleanedDir, alt))
		if err == nil {
			if _, statErr := os.Stat(absAlt); errors.Is(statErr, os.ErrNotExist) {
				return alt
			}
		}
	}
	return norm
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// Resolve maps a virtual path (e.g. "/Photos/a.jpg") to a local OS path and effective read-only state.
func (ms *MountSet) Resolve(relPath string) (absPath string, readOnly bool, isVirtualRoot bool, err error) {
	cleaned := CleanRel(relPath)
	if !ms.IsMulti() {
		full, err := SafeJoin(ms.singleRoot, cleaned)
		return full, ms.singleRO, false, err
	}
	if cleaned == "/" {
		return "", true, true, nil
	}
	trimmed := strings.TrimPrefix(cleaned, "/")
	parts := strings.SplitN(trimmed, "/", 2)
	mount, ok := ms.byName[strings.ToLower(parts[0])]
	if !ok {
		return "", true, false, os.ErrNotExist
	}
	inner := "/"
	if len(parts) == 2 && parts[1] != "" {
		inner = "/" + parts[1]
	}
	full, err := SafeJoin(mount.Path, inner)
	if err != nil {
		return "", true, false, err
	}
	return full, mount.ReadOnly, false, nil
}

// IsMountRoot reports whether relPath points directly at one of the top-level virtual mounts.
func (ms *MountSet) IsMountRoot(relPath string) bool {
	if !ms.IsMulti() {
		return false
	}
	cleaned := CleanRel(relPath)
	if cleaned == "/" {
		return false
	}
	return !strings.Contains(strings.TrimPrefix(cleaned, "/"), "/")
}

// List lists entries at relPath across single-root or multi-mount configurations.
func (ms *MountSet) List(relPath string, showHidden bool) ([]Entry, error) {
	cleaned := CleanRel(relPath)
	if ms.IsMulti() && cleaned == "/" {
		entries := make([]Entry, 0, len(ms.mounts))
		for _, m := range ms.mounts {
			mod := time.Now().UTC()
			if st, err := os.Stat(m.Path); err == nil {
				mod = st.ModTime().UTC()
			}
			entries = append(entries, Entry{
				Name:        m.Name,
				Path:        "/" + m.Name,
				IsDir:       true,
				Size:        0,
				ModTime:     mod,
				PreviewKind: "folder",
			})
		}
		sort.Slice(entries, func(i, j int) bool {
			return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
		})
		return entries, nil
	}

	if !showHidden && HasHiddenSegment(cleaned) {
		return nil, ErrHiddenPath
	}
	abs, _, _, err := ms.Resolve(cleaned)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, err
	}
	dirEntries, err := os.ReadDir(abs)
	if err != nil {
		return nil, err
	}

	entries := make([]Entry, 0, len(dirEntries))
	for _, de := range dirEntries {
		name := de.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		entryPath := path.Join(cleaned, name)
		isDir := info.IsDir()
		mimeType := ""
		previewKind := "other"
		size := info.Size()
		if isDir {
			size = 0
			previewKind = "folder"
		} else {
			mimeType, previewKind = DetectMimeAndPreview(name)
		}
		entries = append(entries, Entry{
			Name:        name,
			Path:        entryPath,
			IsDir:       isDir,
			Size:        size,
			ModTime:     info.ModTime().UTC(),
			MimeType:    mimeType,
			PreviewKind: previewKind,
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return entries, nil
}

// CreateDir creates a subdirectory inside parentRel.
func (ms *MountSet) CreateDir(parentRel, name string) (string, error) {
	safeName, err := ValidateName(name)
	if err != nil {
		return "", err
	}
	cleanedParent := CleanRel(parentRel)
	absParent, ro, isVRoot, err := ms.Resolve(cleanedParent)
	if err != nil {
		return "", err
	}
	if isVRoot {
		return "", ErrVirtualRootOp
	}
	if ro {
		return "", ErrReadOnly
	}
	targetRel := path.Join(cleanedParent, safeName)
	full, _, _, err := ms.Resolve(targetRel)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(absParent, 0o755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(full, 0o755); err != nil {
		return "", err
	}
	return targetRel, nil
}

// Rename renames a file or folder within the same parent directory.
func (ms *MountSet) Rename(relPath, newName string) (string, error) {
	cleaned := CleanRel(relPath)
	if cleaned == "/" || ms.IsMountRoot(cleaned) {
		return "", ErrVirtualRootOp
	}
	safeName, err := ValidateName(newName)
	if err != nil {
		return "", err
	}
	oldAbs, ro, isVRoot, err := ms.Resolve(cleaned)
	if err != nil {
		return "", err
	}
	if isVRoot {
		return "", ErrVirtualRootOp
	}
	if ro {
		return "", ErrReadOnly
	}
	newRel := path.Join(path.Dir(cleaned), safeName)
	newAbs, _, _, err := ms.Resolve(newRel)
	if err != nil {
		return "", err
	}
	if err := os.Rename(oldAbs, newAbs); err != nil {
		return "", err
	}
	return newRel, nil
}

// Delete removes relPath, moving it to Trash when trashEnabled is true and trashMgr is non-nil.
func (ms *MountSet) Delete(relPath string, trashMgr *trash.Manager, trashEnabled bool, deletedBy string) error {
	cleaned := CleanRel(relPath)
	if cleaned == "/" || ms.IsMountRoot(cleaned) {
		return ErrVirtualRootOp
	}
	abs, ro, isVRoot, err := ms.Resolve(cleaned)
	if err != nil {
		return err
	}
	if isVRoot {
		return ErrVirtualRootOp
	}
	if ro {
		return ErrReadOnly
	}
	if trashEnabled && trashMgr != nil {
		_, err := trashMgr.MoveToTrash(abs, cleaned, deletedBy)
		return err
	}
	return os.RemoveAll(abs)
}

// SaveUpload writes an uploaded stream into dirRel/relFilePath (supporting nested folder uploads like "Album/01.jpg").
func (ms *MountSet) SaveUpload(dirRel, relFilePath string, r io.Reader, maxBytes int64) (int64, error) {
	cleanedDir := CleanRel(dirRel)
	_, ro, isVRoot, err := ms.Resolve(cleanedDir)
	if err != nil {
		return 0, err
	}
	if isVRoot {
		return 0, ErrVirtualRootOp
	}
	if ro {
		return 0, ErrReadOnly
	}

	norm := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(relFilePath), "\\", "/"), "/")
	rawSegs := strings.Split(norm, "/")
	safeSegs := make([]string, 0, len(rawSegs))
	for _, seg := range rawSegs {
		if seg == "" {
			continue
		}
		valid, err := ValidateName(seg)
		if err != nil {
			return 0, err
		}
		safeSegs = append(safeSegs, valid)
	}
	if len(safeSegs) == 0 {
		return 0, ErrInvalidPath
	}

	targetRel := path.Join(append([]string{cleanedDir}, safeSegs...)...)
	full, targetRO, _, err := ms.Resolve(targetRel)
	if err != nil {
		return 0, err
	}
	if targetRO {
		return 0, ErrReadOnly
	}

	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return 0, err
	}

	tmpPath := full + ".easydav-upload.tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}

	bw := bufio.NewWriterSize(f, uploadBufSize)
	var written int64
	var copyErr error
	if maxBytes > 0 {
		lr := io.LimitReader(r, maxBytes+1)
		written, copyErr = FastCopy(bw, lr)
		if copyErr == nil && written > maxBytes {
			copyErr = ErrTooLarge
		}
	} else {
		written, copyErr = FastCopy(bw, r)
	}
	flushErr := bw.Flush()
	closeErr := f.Close()

	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return 0, copyErr
	}
	if flushErr != nil {
		_ = os.Remove(tmpPath)
		return 0, flushErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return 0, closeErr
	}
	if err := os.Rename(tmpPath, full); err != nil {
		_ = os.Remove(tmpPath)
		return 0, err
	}
	return written, nil
}

// ResolveFile resolves a file or directory for download/preview, enforcing hidden rules.
func (ms *MountSet) ResolveFile(relPath string, showHidden bool) (string, os.FileInfo, error) {
	cleaned := CleanRel(relPath)
	if !showHidden && HasHiddenSegment(cleaned) {
		return "", nil, ErrHiddenPath
	}
	abs, _, isVRoot, err := ms.Resolve(cleaned)
	if err != nil {
		return "", nil, err
	}
	if isVRoot {
		return "", nil, ErrVirtualRootOp
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", nil, err
	}
	return abs, info, nil
}

// StreamZIP writes a ZIP archive containing all specified virtual paths directly to w.
func (ms *MountSet) StreamZIP(w io.Writer, relPaths []string, showHidden bool) error {
	if len(relPaths) == 0 {
		return errors.New("no paths specified")
	}
	zw := zip.NewWriter(w)
	defer zw.Close()

	added := map[string]struct{}{}
	addFile := func(zipName, absPath string, info os.FileInfo) error {
		zipName = strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(zipName, "\\", "/")), "/")
		if zipName == "" {
			return nil
		}
		if _, dup := added[zipName]; dup {
			return nil
		}
		added[zipName] = struct{}{}

		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hdr.Name = zipName
		hdr.Method = zip.Deflate
		entryWriter, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		f, err := os.Open(absPath)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(entryWriter, f)
		_ = f.Close()
		return copyErr
	}

	walkDir := func(baseZip, absDir string) error {
		return filepath.Walk(absDir, func(p string, info os.FileInfo, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			rel, err := filepath.Rel(absDir, p)
			if err != nil {
				return nil
			}
			if rel == "." {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			if !showHidden && HasHiddenSegment("/"+relSlash) {
				if info.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if info.IsDir() {
				return nil
			}
			targetName := relSlash
			if baseZip != "" {
				targetName = path.Join(baseZip, relSlash)
			}
			return addFile(targetName, p, info)
		})
	}

	for _, raw := range relPaths {
		cleaned := CleanRel(raw)
		if cleaned == "/" && ms.IsMulti() {
			for _, m := range ms.mounts {
				if err := walkDir(m.Name, m.Path); err != nil {
					return err
				}
			}
			continue
		}
		if !showHidden && HasHiddenSegment(cleaned) {
			continue
		}
		abs, _, _, err := ms.Resolve(cleaned)
		if err != nil {
			continue
		}
		info, err := os.Stat(abs)
		if err != nil {
			continue
		}
		baseName := path.Base(cleaned)
		if cleaned == "/" {
			baseName = ""
		}
		if info.IsDir() {
			if err := walkDir(baseName, abs); err != nil {
				return err
			}
		} else {
			if err := addFile(baseName, abs, info); err != nil {
				return err
			}
		}
	}
	return zw.Close()
}
