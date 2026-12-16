package davserver

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/webdav"

	"easydav/internal/config"
	"easydav/internal/filesvc"
	"easydav/internal/netinfo"
)

const maxLogEntries = 200

// LogEntry captures a single request to the WebDAV / shared web server.
type LogEntry struct {
	ID         int64     `json:"id"`
	Time       time.Time `json:"time"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Status     int       `json:"status"`
	User       string    `json:"user"`
	ClientIP   string    `json:"client_ip"`
	DurationMs int64     `json:"duration_ms"`
	Bytes      int64     `json:"bytes"`
	Kind       string    `json:"kind"` // "webdav" or "browser"
}

// URLInfo describes connection URLs for the running (or configured) server.
type URLInfo struct {
	PrimaryDAV     string   `json:"primary_dav"`
	PrimaryBrowser string   `json:"primary_browser"`
	LocalDAV       string   `json:"local_dav"`
	LocalBrowser   string   `json:"local_browser"`
	AllLAN         []string `json:"all_lan"`
}

// Status reports live state of the WebDAV server.
type Status struct {
	Running      bool       `json:"running"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	UptimeSec    int64      `json:"uptime_sec"`
	Scheme       string     `json:"scheme"`
	Host         string     `json:"host"`
	Port         int        `json:"port"`
	Prefix       string     `json:"prefix"`
	SharedDir    string     `json:"shared_dir"`
	AuthEnabled  bool       `json:"auth_enabled"`
	ReadOnly     bool       `json:"read_only"`
	TLSEnabled   bool       `json:"tls_enabled"`
	RequestCount int64      `json:"request_count"`
	BytesOut     int64      `json:"bytes_out"`
	LastError    string     `json:"last_error,omitempty"`
	URLs         URLInfo    `json:"urls"`
}

// Manager owns the lifecycle of the WebDAV + shared browser HTTP server.
type Manager struct {
	mu           sync.RWMutex
	server       *http.Server
	listener     net.Listener
	cfg          *config.Config
	lockSystem   webdav.LockSystem
	running      bool
	startedAt    time.Time
	lastError    string
	uiFS         fs.FS
	requestCount atomic.Int64
	bytesOut     atomic.Int64
	logSeq       atomic.Int64

	logMu   sync.RWMutex
	logs    []LogEntry
	logSubs map[chan LogEntry]struct{}
}

// NewManager creates a new WebDAV server manager.
func NewManager(uiAssets fs.FS) *Manager {
	return &Manager{
		lockSystem: webdav.NewMemLS(),
		uiFS:       uiAssets,
		logs:       make([]LogEntry, 0, maxLogEntries),
		logSubs:    make(map[chan LogEntry]struct{}),
	}
}

// Start launches the WebDAV server using a snapshot of cfg.
func (m *Manager) Start(cfg *config.Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.running {
		return nil
	}

	snap := cfg.Clone()
	snap.Normalize()

	if snap.AuthEnabled && len(snap.Users) == 0 {
		err := errors.New("password protection is enabled, but no user accounts are configured")
		m.lastError = err.Error()
		return err
	}

	if err := os.MkdirAll(snap.SharedDir, 0o755); err != nil {
		m.lastError = fmt.Sprintf("cannot access shared folder: %v", err)
		return fmt.Errorf("create shared dir: %w", err)
	}
	st, err := os.Stat(snap.SharedDir)
	if err != nil || !st.IsDir() {
		m.lastError = "shared path is not a readable folder"
		return errors.New(m.lastError)
	}

	var tlsCfg *tls.Config
	if snap.TLSEnabled {
		if snap.TLSCertFile == "" || snap.TLSKeyFile == "" {
			m.lastError = "HTTPS is enabled, but certificate or key file is missing"
			return errors.New(m.lastError)
		}
		cert, err := tls.LoadX509KeyPair(snap.TLSCertFile, snap.TLSKeyFile)
		if err != nil {
			m.lastError = fmt.Sprintf("failed to load HTTPS certificate: %v", err)
			return fmt.Errorf("load tls cert: %w", err)
		}
		tlsCfg = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
		}
	}

	addr := fmt.Sprintf("%s:%d", snap.Host, snap.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		m.lastError = fmt.Sprintf("could not open port %d on %s (it may already be in use): %v", snap.Port, snap.Host, err)
		return fmt.Errorf("listen %s: %w", addr, err)
	}

	if tlsCfg != nil {
		ln = tls.NewListener(ln, tlsCfg)
	}

	m.lockSystem = webdav.NewMemLS()
	m.cfg = snap
	m.listener = ln
	m.running = true
	m.startedAt = time.Now()
	m.lastError = ""
	m.requestCount.Store(0)
	m.bytesOut.Store(0)

	srv := &http.Server{
		Handler:           m.buildHandler(snap),
		ReadHeaderTimeout: 30 * time.Second,
	}
	m.server = srv

	go func() {
		err := srv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			m.mu.Lock()
			if m.server == srv {
				m.running = false
				m.lastError = err.Error()
			}
			m.mu.Unlock()
		}
	}()

	return nil
}

// Stop gracefully shuts down the running WebDAV server.
func (m *Manager) Stop() error {
	m.mu.Lock()
	if !m.running || m.server == nil {
		m.running = false
		m.mu.Unlock()
		return nil
	}
	srv := m.server
	m.running = false
	m.server = nil
	m.listener = nil
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}

// Restart stops (if running) and starts the server with updated configuration.
func (m *Manager) Restart(cfg *config.Config) error {
	_ = m.Stop()
	return m.Start(cfg)
}

// IsRunning reports whether the WebDAV server is active.
func (m *Manager) IsRunning() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.running
}

// Status builds a Status snapshot using either the running config or the provided fallback config.
func (m *Manager) Status(fallback *config.Config) Status {
	m.mu.RLock()
	running := m.running
	startedAt := m.startedAt
	lastErr := m.lastError
	cfg := m.cfg
	m.mu.RUnlock()

	if !running || cfg == nil {
		cfg = fallback.Clone()
		cfg.Normalize()
	}

	scheme := "http"
	if cfg.TLSEnabled {
		scheme = "https"
	}

	var startedPtr *time.Time
	var uptime int64
	if running {
		t := startedAt.UTC()
		startedPtr = &t
		uptime = int64(time.Since(startedAt).Seconds())
	}

	return Status{
		Running:      running,
		StartedAt:    startedPtr,
		UptimeSec:    uptime,
		Scheme:       scheme,
		Host:         cfg.Host,
		Port:         cfg.Port,
		Prefix:       cfg.Prefix,
		SharedDir:    cfg.SharedDir,
		AuthEnabled:  cfg.AuthEnabled,
		ReadOnly:     cfg.ReadOnly,
		TLSEnabled:   cfg.TLSEnabled,
		RequestCount: m.requestCount.Load(),
		BytesOut:     m.bytesOut.Load(),
		LastError:    lastErr,
		URLs:         BuildURLs(cfg),
	}
}

// BuildURLs computes helpful connection URLs for the given configuration.
func BuildURLs(cfg *config.Config) URLInfo {
	scheme := "http"
	if cfg.TLSEnabled {
		scheme = "https"
	}
	prefix := config.NormalizePrefix(cfg.Prefix)
	davSuffix := prefix
	if davSuffix == "/" {
		davSuffix = ""
	}

	lanIP := netinfo.PreferredLANIP()
	primaryHost := lanIP
	if cfg.Host != "" && cfg.Host != "0.0.0.0" && cfg.Host != "::" {
		primaryHost = cfg.Host
	}

	var allLAN []string
	if cfg.Host == "0.0.0.0" || cfg.Host == "" {
		for _, iface := range netinfo.ListLocalIPs() {
			if iface.IsLoopback {
				continue
			}
			allLAN = append(allLAN, fmt.Sprintf("%s://%s:%d%s", scheme, iface.IP, cfg.Port, davSuffix))
		}
	}
	if len(allLAN) == 0 {
		allLAN = append(allLAN, fmt.Sprintf("%s://%s:%d%s", scheme, primaryHost, cfg.Port, davSuffix))
	}

	return URLInfo{
		PrimaryDAV:     fmt.Sprintf("%s://%s:%d%s", scheme, primaryHost, cfg.Port, davSuffix),
		PrimaryBrowser: fmt.Sprintf("%s://%s:%d/", scheme, primaryHost, cfg.Port),
		LocalDAV:       fmt.Sprintf("%s://127.0.0.1:%d%s", scheme, cfg.Port, davSuffix),
		LocalBrowser:   fmt.Sprintf("%s://127.0.0.1:%d/", scheme, cfg.Port),
		AllLAN:         allLAN,
	}
}

// Logs returns a copy of the recent activity log (newest last).
func (m *Manager) Logs() []LogEntry {
	m.logMu.RLock()
	defer m.logMu.RUnlock()
	out := make([]LogEntry, len(m.logs))
	copy(out, m.logs)
	return out
}

// ClearLogs empties the in-memory activity log.
func (m *Manager) ClearLogs() {
	m.logMu.Lock()
	m.logs = m.logs[:0]
	m.logMu.Unlock()
}

// SubscribeLogs registers a live channel for incoming request logs.
func (m *Manager) SubscribeLogs() (chan LogEntry, func()) {
	ch := make(chan LogEntry, 32)
	m.logMu.Lock()
	m.logSubs[ch] = struct{}{}
	m.logMu.Unlock()

	cancel := func() {
		m.logMu.Lock()
		if _, ok := m.logSubs[ch]; ok {
			delete(m.logSubs, ch)
			close(ch)
		}
		m.logMu.Unlock()
	}
	return ch, cancel
}

func (m *Manager) recordLog(entry LogEntry) {
	entry.ID = m.logSeq.Add(1)
	m.requestCount.Add(1)
	m.bytesOut.Add(entry.Bytes)

	m.logMu.Lock()
	if len(m.logs) >= maxLogEntries {
		copy(m.logs, m.logs[1:])
		m.logs[len(m.logs)-1] = entry
	} else {
		m.logs = append(m.logs, entry)
	}
	for ch := range m.logSubs {
		select {
		case ch <- entry:
		default:
			// Drop if subscriber is slow.
		}
	}
	m.logMu.Unlock()
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Write(p []byte) (int, error) {
	if sr.status == 0 {
		sr.status = http.StatusOK
	}
	n, err := sr.ResponseWriter.Write(p)
	sr.bytes += int64(n)
	return n, err
}

func (m *Manager) buildHandler(cfg *config.Config) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sr := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

		// Optional CORS support for browser-based external WebDAV clients.
		if cfg.EnableCORS {
			sr.Header().Set("Access-Control-Allow-Origin", "*")
			sr.Header().Set("Access-Control-Allow-Methods", "OPTIONS, GET, HEAD, POST, PUT, DELETE, PROPFIND, PROPPATCH, MKCOL, COPY, MOVE, LOCK, UNLOCK")
			sr.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Depth, Destination, If, Lock-Token, Overwrite, Timeout, X-Requested-With")
			sr.Header().Set("Access-Control-Expose-Headers", "DAV, Content-Length, ETag, Lock-Token")
			if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
				sr.WriteHeader(http.StatusNoContent)
				return
			}
		}

		// Always announce WebDAV capabilities for Finder & Windows Explorer.
		sr.Header().Set("MS-Author-Via", "DAV")

		// Static assets for the shared web file browser can load cleanly while API/HTML stay protected.
		if strings.HasPrefix(r.URL.Path, "/_ui/assets/") {
			m.serveShareAsset(sr, r)
			return
		}

		// Authenticate if enabled.
		var authedUser *config.User
		username := "guest"
		if cfg.AuthEnabled {
			u, p, ok := r.BasicAuth()
			if !ok {
				sr.Header().Set("WWW-Authenticate", `Basic realm="EasyDAV"`)
				http.Error(sr, "Authentication required", http.StatusUnauthorized)
				m.logRequest(start, r, sr, "anonymous", "webdav")
				return
			}
			user, valid := cfg.Authenticate(u, p)
			if !valid {
				sr.Header().Set("WWW-Authenticate", `Basic realm="EasyDAV"`)
				http.Error(sr, "Invalid username or password", http.StatusUnauthorized)
				m.logRequest(start, r, sr, u, "webdav")
				return
			}
			authedUser = user
			username = user.Username
		}

		// Resolve per-user root directory & read-only status.
		userRoot := cfg.SharedDir
		readOnly := cfg.ReadOnly
		if authedUser != nil {
			if authedUser.ReadOnly {
				readOnly = true
			}
			if sub := config.NormalizeSubPath(authedUser.SubPath); sub != "/" {
				joined, err := filesvc.SafeJoin(cfg.SharedDir, sub)
				if err != nil {
					http.Error(sr, "Invalid user folder scope", http.StatusForbidden)
					m.logRequest(start, r, sr, username, "webdav")
					return
				}
				_ = os.MkdirAll(joined, 0o755)
				userRoot = joined
			}
		}

		// Shared Web File Browser API endpoints.
		if cfg.EnableWebBrowser && strings.HasPrefix(r.URL.Path, "/_ui/api/") {
			m.handleShareAPI(sr, r, cfg, userRoot, username, readOnly)
			m.logRequest(start, r, sr, username, "browser")
			return
		}

		// Decide whether to serve the Shared Web File Browser UI or WebDAV protocol.
		prefix := config.NormalizePrefix(cfg.Prefix)
		isPrefixMatch := prefix != "/" && (r.URL.Path == prefix || strings.HasPrefix(r.URL.Path, prefix+"/"))

		if !isPrefixMatch && cfg.EnableWebBrowser && shouldServeWebBrowser(r) {
			m.serveShareIndex(sr, r)
			m.logRequest(start, r, sr, username, "browser")
			return
		}

		// Enforce read-only mode on mutating WebDAV methods.
		if readOnly && isWriteMethod(r.Method) {
			http.Error(sr, "This WebDAV share is read-only", http.StatusForbidden)
			m.logRequest(start, r, sr, username, "webdav")
			return
		}

		// Enforce upload size limit on PUT.
		if r.Method == http.MethodPut && cfg.MaxUploadMB > 0 {
			r.Body = http.MaxBytesReader(sr, r.Body, cfg.MaxUploadMB*1024*1024)
		}

		// Choose active WebDAV prefix: match configured prefix if targeted, else root "".
		handlerPrefix := ""
		if isPrefixMatch {
			handlerPrefix = prefix
		}

		// Special case: OPTIONS should clearly advertise WebDAV compliance.
		if r.Method == http.MethodOptions {
			sr.Header().Set("DAV", "1, 2")
			if readOnly {
				sr.Header().Set("Allow", "OPTIONS, GET, HEAD, PROPFIND")
			} else {
				sr.Header().Set("Allow", "OPTIONS, GET, HEAD, PUT, DELETE, PROPFIND, PROPPATCH, MKCOL, COPY, MOVE, LOCK, UNLOCK")
			}
		}

		davHandler := &webdav.Handler{
			Prefix:     handlerPrefix,
			FileSystem: newFilteredFS(userRoot, cfg.ShowHidden),
			LockSystem: m.lockSystem,
		}
		davHandler.ServeHTTP(sr, r)
		m.logRequest(start, r, sr, username, "webdav")
	})
}

func (m *Manager) logRequest(start time.Time, r *http.Request, sr *statusRecorder, user, kind string) {
	ip := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		ip = host
	}
	m.recordLog(LogEntry{
		Time:       time.Now().UTC(),
		Method:     r.Method,
		Path:       r.URL.Path,
		Status:     sr.status,
		User:       user,
		ClientIP:   ip,
		DurationMs: time.Since(start).Milliseconds(),
		Bytes:      sr.bytes,
		Kind:       kind,
	})
}

func shouldServeWebBrowser(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	if r.URL.Path != "/" && r.URL.Path != "/index.html" {
		return false
	}
	ua := strings.ToLower(r.Header.Get("User-Agent"))
	for _, davUA := range []string{"webdav", "davfs", "gvfs", "rclone", "cyberduck", "cadaver", "winscp", "curl", "python"} {
		if strings.Contains(ua, davUA) {
			return false
		}
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	return strings.Contains(accept, "text/html") || strings.Contains(accept, "*/*") || accept == ""
}

func isWriteMethod(method string) bool {
	switch method {
	case http.MethodPut, http.MethodDelete, http.MethodPost,
		"MKCOL", "COPY", "MOVE", "PROPPATCH", "LOCK", "UNLOCK":
		return true
	default:
		return false
	}
}

func (m *Manager) serveShareIndex(w http.ResponseWriter, r *http.Request) {
	data, err := fs.ReadFile(m.uiFS, "share.html")
	if err != nil {
		http.Error(w, "Web file browser unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(data)
}

func (m *Manager) serveShareAsset(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/_ui/assets/")
	name = path.Clean("/" + name)
	name = strings.TrimPrefix(name, "/")
	if name == "" || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(m.uiFS, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	switch {
	case strings.HasSuffix(name, ".css"):
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case strings.HasSuffix(name, ".js"):
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	case strings.HasSuffix(name, ".svg"):
		w.Header().Set("Content-Type", "image/svg+xml")
	}
	_, _ = w.Write(data)
}

func (m *Manager) handleShareAPI(w http.ResponseWriter, r *http.Request, cfg *config.Config, userRoot, username string, readOnly bool) {
	action := strings.TrimPrefix(r.URL.Path, "/_ui/api/")
	switch action {
	case "info":
		writeJSON(w, http.StatusOK, map[string]any{
			"user":          username,
			"read_only":     readOnly,
			"auth_enabled":  cfg.AuthEnabled,
			"max_upload_mb": cfg.MaxUploadMB,
			"dav_prefix":    cfg.Prefix,
		})

	case "list":
		rel := r.URL.Query().Get("path")
		entries, err := filesvc.List(userRoot, rel, cfg.ShowHidden)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"path":    filesvc.CleanRel(rel),
			"entries": entries,
		})

	case "download":
		rel := r.URL.Query().Get("path")
		full, info, err := filesvc.ResolveFile(userRoot, rel, cfg.ShowHidden)
		if err != nil || info.IsDir() {
			http.Error(w, "File not found", http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("dl") == "1" {
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", info.Name()))
		}
		http.ServeFile(w, r, full)

	case "upload":
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		if readOnly {
			writeJSONError(w, http.StatusForbidden, "This share is read-only")
			return
		}
		var maxBytes int64
		if cfg.MaxUploadMB > 0 {
			maxBytes = cfg.MaxUploadMB * 1024 * 1024
			r.Body = http.MaxBytesReader(w, r.Body, maxBytes+10*1024*1024)
		}
		mr, err := r.MultipartReader()
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid multipart upload")
			return
		}
		dirRel := r.URL.Query().Get("path")
		var uploaded []string
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			if part.FileName() == "" {
				_ = part.Close()
				continue
			}
			_, err = filesvc.SaveUpload(userRoot, dirRel, part.FileName(), part, maxBytes)
			_ = part.Close()
			if err != nil {
				status := http.StatusBadRequest
				if errors.Is(err, filesvc.ErrTooLarge) {
					status = http.StatusRequestEntityTooLarge
				}
				writeJSONError(w, status, err.Error())
				return
			}
			uploaded = append(uploaded, part.FileName())
		}
		writeJSON(w, http.StatusOK, map[string]any{"uploaded": uploaded})

	case "mkdir":
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		if readOnly {
			writeJSONError(w, http.StatusForbidden, "This share is read-only")
			return
		}
		var req struct {
			Path string `json:"path"`
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid JSON")
			return
		}
		created, err := filesvc.CreateDir(userRoot, req.Path, req.Name)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"path": created})

	case "rename":
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		if readOnly {
			writeJSONError(w, http.StatusForbidden, "This share is read-only")
			return
		}
		var req struct {
			Path    string `json:"path"`
			NewName string `json:"new_name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid JSON")
			return
		}
		newRel, err := filesvc.Rename(userRoot, req.Path, req.NewName)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"path": newRel})

	case "delete":
		if r.Method != http.MethodPost && r.Method != http.MethodDelete {
			writeJSONError(w, http.StatusMethodNotAllowed, "POST or DELETE required")
			return
		}
		if readOnly {
			writeJSONError(w, http.StatusForbidden, "This share is read-only")
			return
		}
		var req struct {
			Path string `json:"path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid JSON")
			return
		}
		if err := filesvc.Delete(userRoot, req.Path); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		writeJSONError(w, http.StatusNotFound, "Unknown API endpoint")
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// filteredFS wraps webdav.Dir to hide dotfiles when showHidden is false.
type filteredFS struct {
	dir        webdav.Dir
	showHidden bool
}

func newFilteredFS(root string, showHidden bool) webdav.FileSystem {
	return &filteredFS{
		dir:        webdav.Dir(filepath.Clean(root)),
		showHidden: showHidden,
	}
}

func (f *filteredFS) blocked(name string) bool {
	return !f.showHidden && filesvc.HasHiddenSegment(name)
}

func (f *filteredFS) Mkdir(ctx context.Context, name string, perm os.FileMode) error {
	if f.blocked(name) {
		return os.ErrPermission
	}
	return f.dir.Mkdir(ctx, name, perm)
}

func (f *filteredFS) OpenFile(ctx context.Context, name string, flag int, perm os.FileMode) (webdav.File, error) {
	if f.blocked(name) {
		return nil, os.ErrNotExist
	}
	file, err := f.dir.OpenFile(ctx, name, flag, perm)
	if err != nil {
		return nil, err
	}
	if f.showHidden {
		return file, nil
	}
	return &filteredFile{File: file}, nil
}

func (f *filteredFS) RemoveAll(ctx context.Context, name string) error {
	if f.blocked(name) {
		return os.ErrPermission
	}
	return f.dir.RemoveAll(ctx, name)
}

func (f *filteredFS) Rename(ctx context.Context, oldName, newName string) error {
	if f.blocked(oldName) || f.blocked(newName) {
		return os.ErrPermission
	}
	return f.dir.Rename(ctx, oldName, newName)
}

func (f *filteredFS) Stat(ctx context.Context, name string) (os.FileInfo, error) {
	if f.blocked(name) {
		return nil, os.ErrNotExist
	}
	return f.dir.Stat(ctx, name)
}

type filteredFile struct {
	webdav.File
}

func (ff *filteredFile) Readdir(count int) ([]os.FileInfo, error) {
	entries, err := ff.File.Readdir(count)
	if len(entries) == 0 {
		return entries, err
	}
	out := make([]os.FileInfo, 0, len(entries))
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e)
		}
	}
	return out, err
}
