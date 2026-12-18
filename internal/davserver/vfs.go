package davserver

import (
	"bufio"
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/net/webdav"

	"easydav/internal/filesvc"
	"easydav/internal/trash"
)

// mountWebDAVFS adapts filesvc.MountSet to golang.org/x/net/webdav.FileSystem,
// supporting virtual mounts, dotfile hiding, per-mount read-only rules, and Trash soft-delete.
type mountWebDAVFS struct {
	ms           *filesvc.MountSet
	showHidden   bool
	trashMgr     *trash.Manager
	trashEnabled bool
	username     string
}

func newMountWebDAVFS(ms *filesvc.MountSet, showHidden bool, trashMgr *trash.Manager, trashEnabled bool, username string) webdav.FileSystem {
	return &mountWebDAVFS{
		ms:           ms,
		showHidden:   showHidden,
		trashMgr:     trashMgr,
		trashEnabled: trashEnabled,
		username:     username,
	}
}

func (f *mountWebDAVFS) blocked(name string) bool {
	return !f.showHidden && filesvc.HasHiddenSegment(name)
}

func (f *mountWebDAVFS) Mkdir(_ context.Context, name string, perm os.FileMode) error {
	if f.blocked(name) {
		return os.ErrPermission
	}
	abs, ro, isVRoot, err := f.ms.Resolve(name)
	if err != nil {
		return err
	}
	if isVRoot || ro || f.ms.IsMountRoot(name) {
		return os.ErrPermission
	}
	return os.Mkdir(abs, perm)
}

func (f *mountWebDAVFS) OpenFile(_ context.Context, name string, flag int, perm os.FileMode) (webdav.File, error) {
	cleaned := filesvc.CleanRel(name)
	if f.ms.IsMulti() && cleaned == "/" {
		if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0 {
			return nil, os.ErrPermission
		}
		return f.openVirtualRoot(), nil
	}
	if f.blocked(cleaned) {
		return nil, os.ErrNotExist
	}
	abs, ro, _, err := f.ms.Resolve(cleaned)
	if err != nil {
		return nil, err
	}
	isWrite := flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0
	if ro && isWrite {
		return nil, os.ErrPermission
	}
	if isWrite {
		_ = os.MkdirAll(filepath.Dir(abs), 0o755)
	}
	file, err := os.OpenFile(abs, flag, perm)
	if err != nil {
		return nil, err
	}
	if isWrite && flag&os.O_RDWR == 0 {
		// Pure write-only WebDAV PUT: buffer disk writes in 4 MB sequential chunks.
		return &bufferedWriteOSFile{
			File: file,
			bw:   bufio.NewWriterSize(file, 4*1024*1024),
		}, nil
	}
	return &filteredOSFile{File: file, showHidden: f.showHidden}, nil
}

func (f *mountWebDAVFS) RemoveAll(_ context.Context, name string) error {
	cleaned := filesvc.CleanRel(name)
	if f.blocked(cleaned) || cleaned == "/" || f.ms.IsMountRoot(cleaned) {
		return os.ErrPermission
	}
	abs, ro, isVRoot, err := f.ms.Resolve(cleaned)
	if err != nil {
		return err
	}
	if isVRoot || ro {
		return os.ErrPermission
	}
	if f.trashEnabled && f.trashMgr != nil {
		if _, err := os.Stat(abs); err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		_, err := f.trashMgr.MoveToTrash(abs, cleaned, f.username)
		return err
	}
	return os.RemoveAll(abs)
}

func (f *mountWebDAVFS) Rename(_ context.Context, oldName, newName string) error {
	cOld := filesvc.CleanRel(oldName)
	cNew := filesvc.CleanRel(newName)
	if f.blocked(cOld) || f.blocked(cNew) || cOld == "/" || cNew == "/" || f.ms.IsMountRoot(cOld) || f.ms.IsMountRoot(cNew) {
		return os.ErrPermission
	}
	oldAbs, oldRO, oldVRoot, err := f.ms.Resolve(cOld)
	if err != nil {
		return err
	}
	newAbs, newRO, newVRoot, err := f.ms.Resolve(cNew)
	if err != nil {
		return err
	}
	if oldVRoot || newVRoot || oldRO || newRO {
		return os.ErrPermission
	}
	_ = os.MkdirAll(filepath.Dir(newAbs), 0o755)
	return os.Rename(oldAbs, newAbs)
}

func (f *mountWebDAVFS) Stat(_ context.Context, name string) (os.FileInfo, error) {
	cleaned := filesvc.CleanRel(name)
	if f.ms.IsMulti() && cleaned == "/" {
		return virtualDirInfo{name: "/", modTime: time.Now().UTC()}, nil
	}
	if f.blocked(cleaned) {
		return nil, os.ErrNotExist
	}
	abs, _, _, err := f.ms.Resolve(cleaned)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	return typedFileInfo{FileInfo: fi}, nil
}

func (f *mountWebDAVFS) openVirtualRoot() webdav.File {
	mounts := f.ms.Mounts()
	infos := make([]os.FileInfo, 0, len(mounts))
	for _, m := range mounts {
		mod := time.Now().UTC()
		if st, err := os.Stat(m.Path); err == nil {
			mod = st.ModTime().UTC()
		}
		infos = append(infos, virtualDirInfo{name: m.Name, modTime: mod})
	}
	return &virtualRootFile{entries: infos}
}

type filteredOSFile struct {
	*os.File
	showHidden bool
}

// bufferedWriteOSFile wraps a write-only WebDAV PUT file with a 4 MB sequential buffer
// and pooled FastCopy ReaderFrom so multi-GB WebDAV uploads saturate LAN bandwidth.
type bufferedWriteOSFile struct {
	*os.File
	bw *bufio.Writer
}

func (bf *bufferedWriteOSFile) Write(p []byte) (int, error) {
	return bf.bw.Write(p)
}

func (bf *bufferedWriteOSFile) ReadFrom(r io.Reader) (int64, error) {
	return filesvc.FastCopy(bf.bw, r)
}

func (bf *bufferedWriteOSFile) Seek(offset int64, whence int) (int64, error) {
	if err := bf.bw.Flush(); err != nil {
		return 0, err
	}
	return bf.File.Seek(offset, whence)
}

func (bf *bufferedWriteOSFile) Stat() (os.FileInfo, error) {
	_ = bf.bw.Flush()
	fi, err := bf.File.Stat()
	if err != nil {
		return nil, err
	}
	return typedFileInfo{FileInfo: fi}, nil
}

func (bf *bufferedWriteOSFile) Close() error {
	flushErr := bf.bw.Flush()
	closeErr := bf.File.Close()
	if flushErr != nil {
		return flushErr
	}
	return closeErr
}

func (ff *filteredOSFile) Stat() (os.FileInfo, error) {
	fi, err := ff.File.Stat()
	if err != nil {
		return nil, err
	}
	return typedFileInfo{FileInfo: fi}, nil
}

func (ff *filteredOSFile) Readdir(count int) ([]os.FileInfo, error) {
	entries, err := ff.File.Readdir(count)
	if len(entries) == 0 {
		return entries, err
	}
	out := make([]os.FileInfo, 0, len(entries))
	for _, e := range entries {
		if !ff.showHidden && strings.HasPrefix(e.Name(), ".") {
			continue
		}
		out = append(out, typedFileInfo{FileInfo: e})
	}
	return out, err
}

// typedFileInfo implements webdav.ContentTyper so PROPFIND reports accurate video/audio/subtitle
// MIME types instantly without reading 512 bytes from every movie file on disk.
type typedFileInfo struct {
	os.FileInfo
}

func (t typedFileInfo) ContentType(_ context.Context) (string, error) {
	if t.IsDir() {
		return "", webdav.ErrNotImplemented
	}
	if mt := MediaContentType(t.Name()); mt != "" {
		return mt, nil
	}
	return "", webdav.ErrNotImplemented
}

type virtualDirInfo struct {
	name    string
	modTime time.Time
}

func (v virtualDirInfo) Name() string       { return v.name }
func (v virtualDirInfo) Size() int64        { return 0 }
func (v virtualDirInfo) Mode() fs.FileMode  { return os.ModeDir | 0o755 }
func (v virtualDirInfo) ModTime() time.Time { return v.modTime }
func (v virtualDirInfo) IsDir() bool        { return true }
func (v virtualDirInfo) Sys() any           { return nil }

type virtualRootFile struct {
	entries []os.FileInfo
	pos     int
}

func (v *virtualRootFile) Close() error                       { return nil }
func (v *virtualRootFile) Read([]byte) (int, error)           { return 0, io.EOF }
func (v *virtualRootFile) Write([]byte) (int, error)          { return 0, os.ErrPermission }
func (v *virtualRootFile) Seek(int64, int) (int64, error)     { return 0, nil }
func (v *virtualRootFile) Stat() (os.FileInfo, error)         { return virtualDirInfo{name: "/", modTime: time.Now().UTC()}, nil }
func (v *virtualRootFile) Readdir(count int) ([]os.FileInfo, error) {
	if count <= 0 {
		out := v.entries[v.pos:]
		v.pos = len(v.entries)
		return out, nil
	}
	if v.pos >= len(v.entries) {
		return nil, io.EOF
	}
	end := v.pos + count
	if end > len(v.entries) {
		end = len(v.entries)
	}
	out := v.entries[v.pos:end]
	v.pos = end
	return out, nil
}
