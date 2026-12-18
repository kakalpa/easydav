package davserver

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/webdav"

	"easydav/internal/config"
	"easydav/internal/filesvc"
	"easydav/internal/netinfo"
	"easydav/internal/ratelimit"
	"easydav/internal/security"
	"easydav/internal/sharelinks"
	"easydav/internal/trash"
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
	Kind       string    `json:"kind"` // "webdav", "browser", or "share"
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
	ShareCount   int        `json:"share_count"`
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
	trashMgr     *trash.Manager
	linkStore    *sharelinks.Store
	limiter      *ratelimit.Limiter
	ipFilter     *security.IPFilter
	bwLimiter    *security.ByteLimiter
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
		limiter:    ratelimit.New(true, 10, 5*time.Minute),
		uiFS:       uiAssets,
		logs:       make([]LogEntry, 0, maxLogEntries),
		logSubs:    make(map[chan LogEntry]struct{}),
	}
}

// SetExtras attaches optional Trash, ShareLinks, and RateLimiter dependencies.
func (m *Manager) SetExtras(trashMgr *trash.Manager, linkStore *sharelinks.Store, limiter *ratelimit.Limiter) {
	m.mu.Lock()
	if trashMgr != nil {
		m.trashMgr = trashMgr
	}
	if linkStore != nil {
		m.linkStore = linkStore
	}
	if limiter != nil {
		m.limiter = limiter
	}
	m.mu.Unlock()
}

// Limiter returns the active brute-force rate limiter.
func (m *Manager) Limiter() *ratelimit.Limiter {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.limiter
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

	if len(snap.Shares) == 0 {
		if err := os.MkdirAll(snap.SharedDir, 0o755); err != nil {
			m.lastError = fmt.Sprintf("cannot access shared folder: %v", err)
			return fmt.Errorf("create shared dir: %w", err)
		}
		st, err := os.Stat(snap.SharedDir)
		if err != nil || !st.IsDir() {
			m.lastError = "shared path is not a readable folder"
			return errors.New(m.lastError)
		}
	} else {
		for _, sh := range snap.Shares {
			if err := os.MkdirAll(sh.Path, 0o755); err != nil {
				m.lastError = fmt.Sprintf("cannot access shared folder %q (%s): %v", sh.Name, sh.Path, err)
				return fmt.Errorf("create share dir %s: %w", sh.Name, err)
			}
		}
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

	ipFilter, err := security.NewIPFilter(snap.IPAllowlist, snap.IPDenylist)
	if err != nil {
		m.lastError = fmt.Sprintf("invalid IP access rule: %v", err)
		return err
	}
	m.ipFilter = ipFilter
	m.bwLimiter = security.NewByteLimiter(snap.BandwidthLimitKBps)

	if m.limiter != nil {
		m.limiter.Configure(snap.RateLimitEnabled, snap.RateLimitMaxAttempts, time.Duration(snap.RateLimitWindowMin)*time.Minute)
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

	shareCount := len(cfg.Shares)
	if shareCount == 0 {
		shareCount = 1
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
		ShareCount:   shareCount,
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

func (sr *statusRecorder) Flush() {
	if f, ok := sr.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

func clientIPFromReq(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func (m *Manager) buildHandler(cfg *config.Config) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sr := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		clientIP := clientIPFromReq(r)

		// Baseline security headers (skip nosniff on raw media downloads so TV/mobile players can demux freely).
		sr.Header().Set("Referrer-Policy", "no-referrer")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			sr.Header().Set("X-Content-Type-Options", "nosniff")
		}

		// Enforce IP allowlist / denylist before authentication or file access.
		if m.ipFilter != nil {
			if allowed, reason := m.ipFilter.Allowed(clientIP); !allowed {
				http.Error(sr, "Access denied ("+reason+")", http.StatusForbidden)
				m.logRequest(start, r, sr, "ip-blocked", "webdav")
				return
			}
		}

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

		// Public Local Root CA certificate download (public cert only, never private key).
		if r.URL.Path == "/_ui/ca.crt" && cfg.TLSCACertFile != "" {
			if _, err := os.Stat(cfg.TLSCACertFile); err == nil {
				sr.Header().Set("Content-Type", "application/x-x509-ca-cert")
				sr.Header().Set("Content-Disposition", `attachment; filename="EasyDAV-Root-CA.crt"`)
				http.ServeFile(sr, r, cfg.TLSCACertFile)
				return
			}
		}

		// Static assets for the shared web file browser & public share pages.
		if strings.HasPrefix(r.URL.Path, "/_ui/assets/") {
			m.serveShareAsset(sr, r)
			return
		}

		// Temporary public share links: /s/<token>
		if strings.HasPrefix(r.URL.Path, "/s/") {
			m.handlePublicShareLink(sr, r, cfg, clientIP)
			m.logRequest(start, r, sr, "share-link", "share")
			return
		}

		// Authenticate if enabled (with brute-force rate limiting).
		var authedUser *config.User
		username := "guest"
		if cfg.AuthEnabled {
			if m.limiter != nil {
				if blocked, retryAfter := m.limiter.Check(clientIP); blocked {
					sr.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfter))
					http.Error(sr, fmt.Sprintf("Too many failed login attempts. Try again in %d seconds.", retryAfter), http.StatusTooManyRequests)
					m.logRequest(start, r, sr, "blocked", "webdav")
					return
				}
			}
			u, p, ok := r.BasicAuth()
			if !ok {
				sr.Header().Set("WWW-Authenticate", `Basic realm="EasyDAV"`)
				http.Error(sr, "Authentication required", http.StatusUnauthorized)
				m.logRequest(start, r, sr, "anonymous", "webdav")
				return
			}
			user, valid := cfg.Authenticate(u, p)
			if !valid {
				if m.limiter != nil {
					if blocked, retryAfter := m.limiter.RecordFailure(clientIP); blocked {
						sr.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfter))
						http.Error(sr, fmt.Sprintf("Too many failed login attempts. Try again in %d seconds.", retryAfter), http.StatusTooManyRequests)
						m.logRequest(start, r, sr, u, "webdav")
						return
					}
				}
				sr.Header().Set("WWW-Authenticate", `Basic realm="EasyDAV"`)
				http.Error(sr, "Invalid username or password", http.StatusUnauthorized)
				m.logRequest(start, r, sr, u, "webdav")
				return
			}
			if m.limiter != nil {
				m.limiter.RecordSuccess(clientIP)
			}
			authedUser = user
			username = user.Username
		}

		// Resolve per-user MountSet, effective permission, and quota.
		subPath := "/"
		perm := config.PermReadWrite
		if cfg.ReadOnly {
			perm = config.PermReadOnly
		}
		var quotaMB int64
		if authedUser != nil {
			perm = authedUser.EffectivePermission(cfg.ReadOnly)
			subPath = authedUser.SubPath
			quotaMB = authedUser.QuotaMB
		}
		readOnly := perm == config.PermReadOnly
		uploadOnly := perm == config.PermUploadOnly

		ms, err := filesvc.NewMountSet(cfg, subPath)
		if err != nil {
			http.Error(sr, "Invalid user folder scope", http.StatusForbidden)
			m.logRequest(start, r, sr, username, "webdav")
			return
		}

		// Shared Web File Browser API endpoints.
		if cfg.EnableWebBrowser && strings.HasPrefix(r.URL.Path, "/_ui/api/") {
			m.handleShareAPI(sr, r, cfg, ms, username, perm, quotaMB)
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

		handlerPrefix := ""
		if isPrefixMatch {
			handlerPrefix = prefix
		}

		// Enforce Upload-Only ("Drop Box") mode on WebDAV methods: allow uploading new files & MKCOL,
		// block browsing (PROPFIND), downloading (GET/HEAD), deleting, moving, and overwriting existing files.
		if uploadOnly {
			switch r.Method {
			case http.MethodOptions, "MKCOL", "LOCK", "UNLOCK":
				// Permitted for Drop Box clients.
			case http.MethodPut:
				rel := strings.TrimPrefix(r.URL.Path, handlerPrefix)
				if abs, _, _, rErr := ms.Resolve(rel); rErr == nil {
					if _, sErr := os.Stat(abs); sErr == nil {
						http.Error(sr, "Drop Box mode does not allow overwriting existing files", http.StatusForbidden)
						m.logRequest(start, r, sr, username, "webdav")
						return
					}
				}
			default:
				http.Error(sr, "This account is Upload-Only (Drop Box) — browsing, downloading, and deleting are disabled", http.StatusForbidden)
				m.logRequest(start, r, sr, username, "webdav")
				return
			}
		}

		// Enforce upload size limit & per-user disk quota on PUT.
		if r.Method == http.MethodPut {
			var limitBytes int64
			if cfg.MaxUploadMB > 0 {
				limitBytes = cfg.MaxUploadMB * 1024 * 1024
			}
			if quotaMB > 0 {
				quotaBytes := quotaMB * 1024 * 1024
				used := security.DirUsageBytes(ms.RootDirs()...)
				remaining := quotaBytes - used
				if remaining <= 0 || (r.ContentLength > 0 && r.ContentLength > remaining) {
					http.Error(sr, fmt.Sprintf("Storage quota exceeded (%d MB limit)", quotaMB), http.StatusInsufficientStorage)
					m.logRequest(start, r, sr, username, "webdav")
					return
				}
				if limitBytes == 0 || remaining < limitBytes {
					limitBytes = remaining
				}
			}
			if limitBytes > 0 {
				r.Body = http.MaxBytesReader(sr, r.Body, limitBytes)
			}
			if m.bwLimiter != nil {
				r.Body = security.NewThrottledReadCloser(r.Context(), r.Body, m.bwLimiter)
			}
		}

		if r.Method == http.MethodOptions {
			sr.Header().Set("DAV", "1, 2")
			switch perm {
			case config.PermReadOnly:
				sr.Header().Set("Allow", "OPTIONS, GET, HEAD, PROPFIND")
			case config.PermUploadOnly:
				sr.Header().Set("Allow", "OPTIONS, PUT, MKCOL, LOCK, UNLOCK")
			default:
				sr.Header().Set("Allow", "OPTIONS, GET, HEAD, PUT, DELETE, PROPFIND, PROPPATCH, MKCOL, COPY, MOVE, LOCK, UNLOCK")
			}
		}

		m.mu.RLock()
		trashMgr := m.trashMgr
		bwLimiter := m.bwLimiter
		m.mu.RUnlock()

		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			relPath := strings.TrimPrefix(r.URL.Path, handlerPrefix)
			if _, info, rErr := ms.ResolveFile(relPath, cfg.ShowHidden); rErr == nil && !info.IsDir() {
				// Explicitly advertise byte-range seeking and accurate media Content-Type before
				// ServeContent runs — critical for MX Player, ExoPlayer, VLC, and Smart TV players.
				sr.Header().Set("Accept-Ranges", "bytes")
				if mt := MediaContentType(info.Name()); mt != "" {
					sr.Header().Set("Content-Type", mt)
				}
			}
		}

		var davWriter http.ResponseWriter = sr
		if r.Method == http.MethodGet && bwLimiter != nil {
			davWriter = security.NewThrottledResponseWriter(r.Context(), sr, bwLimiter)
		}

		davHandler := &webdav.Handler{
			Prefix:     handlerPrefix,
			FileSystem: newMountWebDAVFS(ms, cfg.ShowHidden, trashMgr, cfg.TrashEnabled, username),
			LockSystem: m.lockSystem,
		}
		davHandler.ServeHTTP(davWriter, r)
		m.logRequest(start, r, sr, username, "webdav")
	})
}

func (m *Manager) logRequest(start time.Time, r *http.Request, sr *statusRecorder, user, kind string) {
	m.recordLog(LogEntry{
		Time:       time.Now().UTC(),
		Method:     r.Method,
		Path:       r.URL.Path,
		Status:     sr.status,
		User:       user,
		ClientIP:   clientIPFromReq(r),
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
	case strings.HasSuffix(name, ".ico"):
		w.Header().Set("Content-Type", "image/x-icon")
	case strings.HasSuffix(name, ".png"):
		w.Header().Set("Content-Type", "image/png")
	}
	_, _ = w.Write(data)
}

func (m *Manager) handleShareAPI(w http.ResponseWriter, r *http.Request, cfg *config.Config, ms *filesvc.MountSet, username, perm string, quotaMB int64) {
	readOnly := perm == config.PermReadOnly
	uploadOnly := perm == config.PermUploadOnly
	action := strings.TrimPrefix(r.URL.Path, "/_ui/api/")
	switch action {
	case "info":
		var usedBytes int64
		if quotaMB > 0 {
			usedBytes = security.DirUsageBytes(ms.RootDirs()...)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"user":          username,
			"permission":    perm,
			"read_only":     readOnly,
			"upload_only":   uploadOnly,
			"quota_mb":      quotaMB,
			"used_bytes":    usedBytes,
			"auth_enabled":  cfg.AuthEnabled,
			"trash_enabled": cfg.TrashEnabled,
			"is_multi":      ms.IsMulti(),
			"max_upload_mb": cfg.MaxUploadMB,
			"dav_prefix":    cfg.Prefix,
		})

	case "list":
		if uploadOnly {
			writeJSON(w, http.StatusOK, map[string]any{
				"path":            "/",
				"entries":         []filesvc.Entry{},
				"read_only":       false,
				"upload_only":     true,
				"is_virtual_root": ms.IsMulti(),
			})
			return
		}
		rel := r.URL.Query().Get("path")
		entries, err := ms.List(rel, cfg.ShowHidden)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		_, mountRO, isVRoot, _ := ms.Resolve(rel)
		writeJSON(w, http.StatusOK, map[string]any{
			"path":            filesvc.CleanRel(rel),
			"entries":         entries,
			"read_only":       readOnly || mountRO || isVRoot,
			"is_virtual_root": isVRoot,
		})

	case "download":
		if uploadOnly {
			http.Error(w, "Downloads are disabled in Upload-Only (Drop Box) mode", http.StatusForbidden)
			return
		}
		rel := r.URL.Query().Get("path")
		full, info, err := ms.ResolveFile(rel, cfg.ShowHidden)
		if err != nil || info.IsDir() {
			http.Error(w, "File not found", http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("dl") == "1" {
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", info.Name()))
		}
		w.Header().Set("Accept-Ranges", "bytes")
		if mt := MediaContentType(info.Name()); mt != "" {
			w.Header().Set("Content-Type", mt)
		}
		dst := security.NewThrottledResponseWriter(r.Context(), w, m.bwLimiter)
		http.ServeFile(dst, r, full)

	case "zip":
		if uploadOnly {
			writeJSONError(w, http.StatusForbidden, "Downloads are disabled in Upload-Only (Drop Box) mode")
			return
		}
		var paths []string
		if r.Method == http.MethodPost {
			var req struct {
				Paths []string `json:"paths"`
			}
			if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
				_ = json.NewDecoder(r.Body).Decode(&req)
				paths = req.Paths
			} else {
				_ = r.ParseForm()
				paths = r.Form["path"]
			}
		} else {
			if p := r.URL.Query().Get("path"); p != "" {
				paths = []string{p}
			}
		}
		if len(paths) == 0 {
			writeJSONError(w, http.StatusBadRequest, "No files or folders selected")
			return
		}
		zipName := "easydav-files.zip"
		if len(paths) == 1 {
			base := path.Base(filesvc.CleanRel(paths[0]))
			if base != "" && base != "/" && base != "." {
				zipName = base + ".zip"
			}
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", zipName))
		dst := security.NewThrottledResponseWriter(r.Context(), w, m.bwLimiter)
		_ = ms.StreamZIP(dst, paths, cfg.ShowHidden)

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
		}
		var quotaRemaining int64 = -1
		if quotaMB > 0 {
			quotaBytes := quotaMB * 1024 * 1024
			used := security.DirUsageBytes(ms.RootDirs()...)
			quotaRemaining = quotaBytes - used
			if quotaRemaining <= 0 {
				writeJSONError(w, http.StatusInsufficientStorage, fmt.Sprintf("Storage quota exceeded (%d MB limit)", quotaMB))
				return
			}
		}
		if maxBytes > 0 {
			r.Body = http.MaxBytesReader(w, r.Body, maxBytes+10*1024*1024)
		}
		if m.bwLimiter != nil {
			r.Body = security.NewThrottledReadCloser(r.Context(), r.Body, m.bwLimiter)
		}
		mr, err := r.MultipartReader()
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid multipart upload")
			return
		}
		dirRel := r.URL.Query().Get("path")
		if uploadOnly && ms.IsMulti() && filesvc.CleanRel(dirRel) == "/" {
			// In multi-mount Drop Box mode, route root uploads to the first writable mount.
			for _, mnt := range ms.Mounts() {
				if !mnt.ReadOnly {
					dirRel = "/" + mnt.Name
					break
				}
			}
		}
		var uploaded []string
		var pendingRelPath string
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			if part.FormName() == "rel_path" && part.FileName() == "" {
				b, _ := io.ReadAll(io.LimitReader(part, 4096))
				pendingRelPath = strings.TrimSpace(string(b))
				_ = part.Close()
				continue
			}
			if part.FileName() == "" {
				_ = part.Close()
				continue
			}
			targetName := part.FileName()
			if pendingRelPath != "" {
				targetName = pendingRelPath
				pendingRelPath = ""
			}
			if uploadOnly {
				// Prevent overwriting existing files in Drop Box mode by assigning a unique filename.
				targetName = ms.UniqueUploadRelPath(dirRel, targetName)
			}
			fileMax := maxBytes
			if quotaRemaining >= 0 {
				if quotaRemaining == 0 {
					_ = part.Close()
					writeJSONError(w, http.StatusInsufficientStorage, fmt.Sprintf("Storage quota exceeded (%d MB limit)", quotaMB))
					return
				}
				if fileMax == 0 || quotaRemaining < fileMax {
					fileMax = quotaRemaining
				}
			}
			written, err := ms.SaveUpload(dirRel, targetName, part, fileMax)
			_ = part.Close()
			if err != nil {
				status := http.StatusBadRequest
				if errors.Is(err, filesvc.ErrTooLarge) {
					if quotaRemaining >= 0 && fileMax == quotaRemaining {
						status = http.StatusInsufficientStorage
						err = fmt.Errorf("storage quota exceeded (%d MB limit)", quotaMB)
					} else {
						status = http.StatusRequestEntityTooLarge
					}
				} else if errors.Is(err, filesvc.ErrReadOnly) {
					status = http.StatusForbidden
				}
				writeJSONError(w, status, err.Error())
				return
			}
			if quotaRemaining >= 0 {
				quotaRemaining -= written
				if quotaRemaining < 0 {
					quotaRemaining = 0
				}
			}
			uploaded = append(uploaded, targetName)
		}
		writeJSON(w, http.StatusOK, map[string]any{"uploaded": uploaded})

	case "raw":
		if r.Method != http.MethodPut && r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "PUT or POST required")
			return
		}
		if readOnly {
			writeJSONError(w, http.StatusForbidden, "This share is read-only")
			return
		}
		dirRel := r.URL.Query().Get("path")
		targetName := strings.TrimSpace(r.URL.Query().Get("name"))
		if targetName == "" {
			writeJSONError(w, http.StatusBadRequest, "Missing file name")
			return
		}
		if uploadOnly && ms.IsMulti() && filesvc.CleanRel(dirRel) == "/" {
			for _, mnt := range ms.Mounts() {
				if !mnt.ReadOnly {
					dirRel = "/" + mnt.Name
					break
				}
			}
		}
		if uploadOnly {
			targetName = ms.UniqueUploadRelPath(dirRel, targetName)
		}
		var maxBytes int64
		if cfg.MaxUploadMB > 0 {
			maxBytes = cfg.MaxUploadMB * 1024 * 1024
			if r.ContentLength > maxBytes {
				writeJSONError(w, http.StatusRequestEntityTooLarge, filesvc.ErrTooLarge.Error())
				return
			}
		}
		var quotaRemaining int64 = -1
		if quotaMB > 0 {
			quotaBytes := quotaMB * 1024 * 1024
			used := security.DirUsageBytes(ms.RootDirs()...)
			quotaRemaining = quotaBytes - used
			if quotaRemaining <= 0 || (r.ContentLength > 0 && r.ContentLength > quotaRemaining) {
				writeJSONError(w, http.StatusInsufficientStorage, fmt.Sprintf("Storage quota exceeded (%d MB limit)", quotaMB))
				return
			}
			if maxBytes == 0 || quotaRemaining < maxBytes {
				maxBytes = quotaRemaining
			}
		}
		body := io.Reader(r.Body)
		if m.bwLimiter != nil {
			body = security.NewThrottledReadCloser(r.Context(), r.Body, m.bwLimiter)
		}
		written, err := ms.SaveUpload(dirRel, targetName, body, maxBytes)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, filesvc.ErrTooLarge) {
				if quotaRemaining >= 0 && maxBytes == quotaRemaining {
					status = http.StatusInsufficientStorage
					err = fmt.Errorf("storage quota exceeded (%d MB limit)", quotaMB)
				} else {
					status = http.StatusRequestEntityTooLarge
				}
			} else if errors.Is(err, filesvc.ErrReadOnly) {
				status = http.StatusForbidden
			}
			writeJSONError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"uploaded": []string{targetName}, "bytes": written})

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
		created, err := ms.CreateDir(req.Path, req.Name)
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
		if readOnly || uploadOnly {
			writeJSONError(w, http.StatusForbidden, "Rename is not permitted for this account")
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
		newRel, err := ms.Rename(req.Path, req.NewName)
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
		if readOnly || uploadOnly {
			writeJSONError(w, http.StatusForbidden, "Delete is not permitted for this account")
			return
		}
		var req struct {
			Path  string   `json:"path"`
			Paths []string `json:"paths"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid JSON")
			return
		}
		targets := req.Paths
		if len(targets) == 0 && req.Path != "" {
			targets = []string{req.Path}
		}
		m.mu.RLock()
		trashMgr := m.trashMgr
		m.mu.RUnlock()
		for _, t := range targets {
			if err := ms.Delete(t, trashMgr, cfg.TrashEnabled, username); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "trashed": cfg.TrashEnabled && trashMgr != nil})

	default:
		writeJSONError(w, http.StatusNotFound, "Unknown API endpoint")
	}
}

// handlePublicShareLink serves temporary public share links at /s/<token>.
func (m *Manager) handlePublicShareLink(w http.ResponseWriter, r *http.Request, cfg *config.Config, clientIP string) {
	m.mu.RLock()
	store := m.linkStore
	limiter := m.limiter
	m.mu.RUnlock()

	if store == nil {
		http.NotFound(w, r)
		return
	}

	rest := strings.TrimPrefix(r.URL.Path, "/s/")
	parts := strings.SplitN(rest, "/", 2)
	token := strings.TrimSpace(parts[0])
	if token == "" {
		http.NotFound(w, r)
		return
	}

	link, ok := store.Get(token)
	if !ok {
		renderSimpleSharePage(w, http.StatusNotFound, "Link Not Found", "This share link does not exist or has been revoked.")
		return
	}
	if link.IsExpired() {
		renderSimpleSharePage(w, http.StatusGone, "Link Expired", "This temporary share link has expired or reached its maximum download limit.")
		return
	}

	// Check optional password protection (rate-limited).
	if link.PasswordHash != "" {
		if limiter != nil {
			if blocked, retryAfter := limiter.Check(clientIP); blocked {
				w.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfter))
				renderSimpleSharePage(w, http.StatusTooManyRequests, "Too Many Attempts", fmt.Sprintf("Please wait %d seconds before trying again.", retryAfter))
				return
			}
		}
		provided := r.URL.Query().Get("pw")
		if provided == "" && r.Method == http.MethodPost {
			_ = r.ParseForm()
			provided = r.FormValue("pw")
		}
		if provided == "" {
			if c, err := r.Cookie("easydav_share_" + token); err == nil {
				provided = c.Value
			}
		}
		if provided == "" {
			renderSharePasswordPrompt(w, link.Label, "")
			return
		}
		if !link.CheckPassword(provided) {
			if limiter != nil {
				limiter.RecordFailure(clientIP)
			}
			renderSharePasswordPrompt(w, link.Label, "Incorrect password. Please try again.")
			return
		}
		if limiter != nil {
			limiter.RecordSuccess(clientIP)
		}
		if r.Method == http.MethodPost {
			http.SetCookie(w, &http.Cookie{
				Name:     "easydav_share_" + token,
				Value:    provided,
				Path:     "/s/" + token,
				HttpOnly: true,
				SameSite: http.SameSiteLaxMode,
				MaxAge:   3600,
			})
			http.Redirect(w, r, "/s/"+token, http.StatusSeeOther)
			return
		}
	}

	ms, err := filesvc.NewMountSet(cfg, "/")
	if err != nil {
		renderSimpleSharePage(w, http.StatusInternalServerError, "Unavailable", "Shared folder configuration error.")
		return
	}

	full, info, err := ms.ResolveFile(link.Path, cfg.ShowHidden)
	if err != nil {
		renderSimpleSharePage(w, http.StatusNotFound, "File Missing", "The shared file or folder is no longer available.")
		return
	}

	// Single file share link
	if !info.IsDir() {
		if r.URL.Query().Get("dl") == "1" {
			store.RecordDownload(token)
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", info.Name()))
			http.ServeFile(w, r, full)
			return
		}
		dlURL := "/s/" + url.PathEscape(token) + "?dl=1"
		if pw := r.URL.Query().Get("pw"); pw != "" {
			dlURL += "&pw=" + url.QueryEscape(pw)
		}
		renderFileSharePage(w, link.Label, info.Name(), info.Size(), dlURL)
		return
	}

	// Folder share link: support ?zip=1, ?file=<subpath>, or folder listing HTML
	if r.URL.Query().Get("zip") == "1" {
		store.RecordDownload(token)
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", info.Name()+".zip"))
		_ = ms.StreamZIP(w, []string{link.Path}, cfg.ShowHidden)
		return
	}

	if sub := r.URL.Query().Get("file"); sub != "" {
		subClean := filesvc.CleanRel(sub)
		targetRel := path.Join(filesvc.CleanRel(link.Path), strings.TrimPrefix(subClean, "/"))
		targetFull, targetInfo, err := ms.ResolveFile(targetRel, cfg.ShowHidden)
		if err != nil || targetInfo.IsDir() {
			http.NotFound(w, r)
			return
		}
		store.RecordDownload(token)
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", targetInfo.Name()))
		http.ServeFile(w, r, targetFull)
		return
	}

	subDir := filesvc.CleanRel(r.URL.Query().Get("sub"))
	listRel := filesvc.CleanRel(link.Path)
	if subDir != "/" {
		listRel = path.Join(listRel, strings.TrimPrefix(subDir, "/"))
	}
	entries, err := ms.List(listRel, cfg.ShowHidden)
	if err != nil {
		renderSimpleSharePage(w, http.StatusNotFound, "Folder Not Found", err.Error())
		return
	}
	renderFolderSharePage(w, token, link.Label, subDir, entries)
}

func renderSimpleSharePage(w http.ResponseWriter, status int, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html><html lang="en"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>%s — EasyDAV</title><link rel="stylesheet" href="/_ui/assets/styles.css"></head><body><main class="container" style="max-width:560px;padding-top:60px;"><div class="card"><h1 class="hero-title">%s</h1><p class="muted">%s</p></div></main></body></html>`,
		html.EscapeString(title), html.EscapeString(title), html.EscapeString(body))
}

func renderSharePasswordPrompt(w http.ResponseWriter, label, errMsg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	errBlock := ""
	if errMsg != "" {
		errBlock = `<div class="callout callout-danger" style="margin-bottom:12px;">` + html.EscapeString(errMsg) + `</div>`
	}
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html><html lang="en"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Password Required — EasyDAV</title><link rel="stylesheet" href="/_ui/assets/styles.css"></head><body><main class="container" style="max-width:440px;padding-top:60px;"><div class="card"><h1 class="hero-title">🔒 %s</h1><p class="muted">Enter the password to access this shared item.</p>%s<form method="POST"><div class="field"><input class="input" type="password" name="pw" placeholder="Password" autofocus required></div><button class="btn btn-primary" type="submit" style="width:100%%;">Unlock</button></form></div></main></body></html>`,
		html.EscapeString(label), errBlock)
}

func renderFileSharePage(w http.ResponseWriter, label, fileName string, size int64, dlURL string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html><html lang="en"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>%s — EasyDAV</title><link rel="stylesheet" href="/_ui/assets/styles.css"></head><body><main class="container" style="max-width:520px;padding-top:60px;"><div class="card" style="text-align:center;"><div style="font-size:44px;margin-bottom:8px;">📄</div><h1 class="hero-title">%s</h1><p class="muted small">%s · %d bytes</p><div style="margin-top:20px;"><a class="btn btn-lg btn-primary" href="%s">Download File</a></div></div></main></body></html>`,
		html.EscapeString(label), html.EscapeString(label), html.EscapeString(fileName), size, html.EscapeString(dlURL))
}

func renderFolderSharePage(w http.ResponseWriter, token, label, subDir string, entries []filesvc.Entry) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var rows strings.Builder
	if subDir != "/" {
		parent := path.Dir(subDir)
		rows.WriteString(fmt.Sprintf(`<tr><td colspan="3"><a href="/s/%s?sub=%s">⬅ Up one folder</a></td></tr>`,
			url.PathEscape(token), url.QueryEscape(parent)))
	}
	for _, e := range entries {
		relInShare := path.Join(subDir, e.Name)
		if e.IsDir {
			rows.WriteString(fmt.Sprintf(`<tr><td>📁 <a href="/s/%s?sub=%s"><strong>%s</strong></a></td><td class="muted small">Folder</td><td style="text-align:right;"></td></tr>`,
				url.PathEscape(token), url.QueryEscape(relInShare), html.EscapeString(e.Name)))
		} else {
			rows.WriteString(fmt.Sprintf(`<tr><td>📄 %s</td><td class="muted small">%d B</td><td style="text-align:right;"><a class="btn btn-sm btn-primary" href="/s/%s?file=%s">Download</a></td></tr>`,
				html.EscapeString(e.Name), e.Size, url.PathEscape(token), url.QueryEscape(relInShare)))
		}
	}
	if len(entries) == 0 {
		rows.WriteString(`<tr><td colspan="3" class="empty-state">This shared folder is empty.</td></tr>`)
	}
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html><html lang="en"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>%s — EasyDAV</title><link rel="stylesheet" href="/_ui/assets/styles.css"></head><body><main class="container" style="max-width:820px;padding-top:32px;"><div class="card"><div class="card-header"><div><h1 class="hero-title">📁 %s</h1><p class="muted small">Temporary shared folder · %s</p></div><a class="btn btn-primary" href="/s/%s?zip=1">Download All as ZIP</a></div><div class="table-wrap"><table><thead><tr><th>Name</th><th style="width:120px;">Size</th><th style="width:130px;text-align:right;">Action</th></tr></thead><tbody>%s</tbody></table></div></div></main></body></html>`,
		html.EscapeString(label), html.EscapeString(label), html.EscapeString(subDir), url.PathEscape(token), rows.String())
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
