package filesvc

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

var (
	ErrInvalidPath = errors.New("invalid path")
	ErrHiddenPath  = errors.New("hidden file access denied")
	ErrTooLarge    = errors.New("file exceeds maximum upload size")
)

// Entry describes a file or folder inside the shared directory.
type Entry struct {
	Name        string    `json:"name"`
	Path        string    `json:"path"`
	IsDir       bool      `json:"is_dir"`
	Size        int64     `json:"size"`
	ModTime     time.Time `json:"mod_time"`
	MimeType    string    `json:"mime_type"`
	PreviewKind string    `json:"preview_kind"`
}

// CleanRel normalizes a URL-style relative path ("/", "/docs/a.txt").
func CleanRel(rel string) string {
	rel = strings.TrimSpace(strings.ReplaceAll(rel, "\\", "/"))
	if rel == "" {
		return "/"
	}
	if !strings.HasPrefix(rel, "/") {
		rel = "/" + rel
	}
	cleaned := path.Clean(rel)
	if cleaned == "." || strings.HasPrefix(cleaned, "/..") {
		return "/"
	}
	return cleaned
}

// HasHiddenSegment reports whether any segment of rel starts with a dot.
func HasHiddenSegment(rel string) bool {
	cleaned := CleanRel(rel)
	if cleaned == "/" {
		return false
	}
	for _, seg := range strings.Split(strings.TrimPrefix(cleaned, "/"), "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

// SafeJoin resolves relPath inside rootDir and guarantees the result stays within rootDir.
func SafeJoin(rootDir, relPath string) (string, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return "", err
	}
	absRoot = filepath.Clean(absRoot)

	cleaned := CleanRel(relPath)
	relOS := filepath.FromSlash(strings.TrimPrefix(cleaned, "/"))
	full := filepath.Join(absRoot, relOS)
	full = filepath.Clean(full)

	relCheck, err := filepath.Rel(absRoot, full)
	if err != nil {
		return "", ErrInvalidPath
	}
	if relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(os.PathSeparator)) {
		return "", ErrInvalidPath
	}
	return full, nil
}

// List returns sorted entries (directories first, then files alphabetically) for relPath.
func List(rootDir, relPath string, showHidden bool) ([]Entry, error) {
	cleaned := CleanRel(relPath)
	if !showHidden && HasHiddenSegment(cleaned) {
		return nil, ErrHiddenPath
	}
	full, err := SafeJoin(rootDir, cleaned)
	if err != nil {
		return nil, err
	}
	dirEntries, err := os.ReadDir(full)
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

// DetectMimeAndPreview returns MIME type and a UI preview category for a filename.
func DetectMimeAndPreview(name string) (string, string) {
	ext := strings.ToLower(filepath.Ext(name))
	mt := mime.TypeByExtension(ext)
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".bmp", ".ico", ".avif":
		if mt == "" {
			mt = "image/" + strings.TrimPrefix(ext, ".")
		}
		return mt, "image"
	case ".pdf":
		return "application/pdf", "pdf"
	case ".mp4", ".webm", ".mov", ".m4v", ".ogv", ".mkv", ".avi", ".m2ts", ".mts", ".flv", ".wmv", ".mpg", ".mpeg", ".vob", ".3gp":
		if mt == "" {
			mt = "video/mp4"
		}
		return mt, "video"
	case ".mp3", ".wav", ".ogg", ".flac", ".m4a", ".aac":
		if mt == "" {
			mt = "audio/mpeg"
		}
		return mt, "audio"
	case ".txt", ".md", ".markdown", ".json", ".yaml", ".yml", ".toml", ".xml", ".csv",
		".log", ".ini", ".conf", ".env", ".go", ".py", ".js", ".ts", ".jsx", ".tsx",
		".html", ".htm", ".css", ".scss", ".sql", ".sh", ".bash", ".zsh", ".c", ".h",
		".cpp", ".hpp", ".rs", ".java", ".kt", ".rb", ".php", ".dockerfile":
		if mt == "" {
			mt = "text/plain; charset=utf-8"
		}
		return mt, "text"
	}
	if strings.HasPrefix(mt, "text/") {
		return mt, "text"
	}
	if strings.HasPrefix(mt, "image/") {
		return mt, "image"
	}
	if strings.HasPrefix(mt, "audio/") {
		return mt, "audio"
	}
	if strings.HasPrefix(mt, "video/") {
		return mt, "video"
	}
	if mt == "" {
		mt = "application/octet-stream"
	}
	return mt, "other"
}

// ValidateName ensures a single file/folder name is safe across Windows, macOS, and Linux.
func ValidateName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "", ErrInvalidPath
	}
	if strings.ContainsAny(name, `/\:*?"<>|`+"\x00") {
		return "", fmt.Errorf("name contains invalid characters")
	}
	return name, nil
}

// CreateDir creates a directory inside parentRel.
func CreateDir(rootDir, parentRel, name string) (string, error) {
	safeName, err := ValidateName(name)
	if err != nil {
		return "", err
	}
	targetRel := path.Join(CleanRel(parentRel), safeName)
	full, err := SafeJoin(rootDir, targetRel)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(full, 0o755); err != nil {
		return "", err
	}
	return targetRel, nil
}

// Rename renames a file or folder within the same parent directory.
func Rename(rootDir, relPath, newName string) (string, error) {
	cleaned := CleanRel(relPath)
	if cleaned == "/" {
		return "", ErrInvalidPath
	}
	safeName, err := ValidateName(newName)
	if err != nil {
		return "", err
	}
	oldFull, err := SafeJoin(rootDir, cleaned)
	if err != nil {
		return "", err
	}
	newRel := path.Join(path.Dir(cleaned), safeName)
	newFull, err := SafeJoin(rootDir, newRel)
	if err != nil {
		return "", err
	}
	if err := os.Rename(oldFull, newFull); err != nil {
		return "", err
	}
	return newRel, nil
}

// Delete removes a file or folder (recursively) inside rootDir. Never deletes rootDir itself.
func Delete(rootDir, relPath string) error {
	cleaned := CleanRel(relPath)
	if cleaned == "/" {
		return ErrInvalidPath
	}
	full, err := SafeJoin(rootDir, cleaned)
	if err != nil {
		return err
	}
	return os.RemoveAll(full)
}

// SaveUpload writes an uploaded file stream into dirRel/filename, enforcing maxBytes if > 0.
func SaveUpload(rootDir, dirRel, filename string, r io.Reader, maxBytes int64) (int64, error) {
	base := filepath.Base(strings.ReplaceAll(filename, "\\", "/"))
	safeName, err := ValidateName(base)
	if err != nil {
		return 0, err
	}
	targetRel := path.Join(CleanRel(dirRel), safeName)
	full, err := SafeJoin(rootDir, targetRel)
	if err != nil {
		return 0, err
	}

	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return 0, err
	}

	tmpPath := full + ".easydav-upload.tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}

	var written int64
	var copyErr error
	if maxBytes > 0 {
		lr := io.LimitReader(r, maxBytes+1)
		written, copyErr = io.Copy(f, lr)
		if copyErr == nil && written > maxBytes {
			copyErr = ErrTooLarge
		}
	} else {
		written, copyErr = io.Copy(f, r)
	}
	closeErr := f.Close()

	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return 0, copyErr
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

// ResolveFile resolves a file path for download/preview, enforcing hidden rules.
func ResolveFile(rootDir, relPath string, showHidden bool) (string, os.FileInfo, error) {
	cleaned := CleanRel(relPath)
	if !showHidden && HasHiddenSegment(cleaned) {
		return "", nil, ErrHiddenPath
	}
	full, err := SafeJoin(rootDir, cleaned)
	if err != nil {
		return "", nil, err
	}
	info, err := os.Stat(full)
	if err != nil {
		return "", nil, err
	}
	return full, info, nil
}
