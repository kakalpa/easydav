package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"easydav/internal/config"
	"easydav/internal/davserver"
	"easydav/internal/filesvc"
	"easydav/internal/netinfo"
	"easydav/internal/ratelimit"
	"easydav/internal/security"
	"easydav/internal/service"
	"easydav/internal/sharelinks"
	"easydav/internal/tlsgen"
	"easydav/internal/trash"
	"easydav/internal/updater"
)

// Server handles the local-only Control Panel UI & REST API.
type Server struct {
	mu          sync.RWMutex
	cfg         *config.Config
	cfgPath     string
	dav         *davserver.Manager
	svc         *service.Manager
	upd         *updater.Manager
	trashMgr    *trash.Manager
	linkStore   *sharelinks.Store
	limiter     *ratelimit.Limiter
	restartHook func()
	uiHost      string
	uiPort      int
	uiUser      string
	uiPassHash  string
	uiFS        fs.FS
	version     string
	mux         *http.ServeMux
}

// NewServer constructs a Control Panel HTTP server.
func NewServer(cfg *config.Config, cfgPath string, dav *davserver.Manager, uiFS fs.FS, version string) *Server {
	cfgDir := filepath.Dir(cfgPath)
	trashMgr := trash.NewManager(filepath.Join(cfgDir, "trash"))
	linkStore := sharelinks.NewStore(filepath.Join(cfgDir, "sharelinks.json"))
	limiter := dav.Limiter()
	if limiter == nil {
		limiter = ratelimit.New(cfg.RateLimitEnabled, cfg.RateLimitMaxAttempts, time.Duration(cfg.RateLimitWindowMin)*time.Minute)
	}
	dav.SetExtras(trashMgr, linkStore, limiter)

	s := &Server{
		cfg:       cfg,
		cfgPath:   cfgPath,
		dav:       dav,
		svc:       service.NewManager(),
		upd:       updater.NewManager(version),
		trashMgr:  trashMgr,
		linkStore: linkStore,
		limiter:   limiter,
		uiHost:    "127.0.0.1",
		uiPort:    8080,
		uiUser:    "admin",
		uiFS:      uiFS,
		version:   version,
		mux:       http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

// SetExtras replaces the shared Trash, ShareLinks, and RateLimiter managers.
func (s *Server) SetExtras(trashMgr *trash.Manager, linkStore *sharelinks.Store, limiter *ratelimit.Limiter) {
	s.mu.Lock()
	if trashMgr != nil {
		s.trashMgr = trashMgr
	}
	if linkStore != nil {
		s.linkStore = linkStore
	}
	if limiter != nil {
		s.limiter = limiter
	}
	s.mu.Unlock()
	s.dav.SetExtras(trashMgr, linkStore, limiter)
}

// SetUpdater overrides the updater manager and optional self-restart callback.
func (s *Server) SetUpdater(upd *updater.Manager, onRestart func()) {
	s.mu.Lock()
	if upd != nil {
		s.upd = upd
	}
	s.restartHook = onRestart
	s.mu.Unlock()
}

// SetServiceManager overrides the service manager and configured Control Panel port.
func (s *Server) SetServiceManager(mgr *service.Manager, uiPort int) {
	s.mu.Lock()
	if mgr != nil {
		s.svc = mgr
	}
	if uiPort > 0 && uiPort <= 65535 {
		s.uiPort = uiPort
	}
	s.mu.Unlock()
}

// SetUIAccess configures Control Panel bind host and optional Basic Auth credentials for headless servers.
func (s *Server) SetUIAccess(uiHost, uiUser, uiPassword string) error {
	var hash string
	if uiPassword != "" {
		var err error
		hash, err = config.HashPassword(uiPassword)
		if err != nil {
			return err
		}
	}
	s.mu.Lock()
	if strings.TrimSpace(uiHost) != "" {
		s.uiHost = strings.TrimSpace(uiHost)
	}
	if strings.TrimSpace(uiUser) != "" {
		s.uiUser = strings.TrimSpace(uiUser)
	}
	s.uiPassHash = hash
	s.mu.Unlock()
	return nil
}

func isLoopbackHost(hostport string) bool {
	if hostport == "" {
		return true
	}
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	uiHost := s.uiHost
	uiUser := s.uiUser
	uiPassHash := s.uiPassHash
	s.mu.RUnlock()

	localOnly := isLoopbackHost(uiHost)
	// Prevent DNS rebinding when Control Panel is bound to localhost.
	if localOnly && !isLoopbackHost(r.Host) {
		http.Error(w, "Forbidden host header", http.StatusForbidden)
		return
	}
	// Prevent cross-site CSRF from external web pages on mutating API calls.
	if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete {
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			u, err := url.Parse(origin)
			if err != nil {
				http.Error(w, "Cross-origin request rejected", http.StatusForbidden)
				return
			}
			if localOnly {
				if !isLoopbackHost(u.Host) {
					http.Error(w, "Cross-origin request rejected", http.StatusForbidden)
					return
				}
			} else if !strings.EqualFold(u.Host, r.Host) {
				http.Error(w, "Cross-origin request rejected", http.StatusForbidden)
				return
			}
		}
	}

	// Optional Basic Auth for remote headless Control Panel access.
	if uiPassHash != "" {
		u, p, ok := r.BasicAuth()
		if !ok || u != uiUser || !config.CheckPassword(uiPassHash, p) {
			w.Header().Set("WWW-Authenticate", `Basic realm="EasyDAV Control Panel"`)
			http.Error(w, "Control Panel authentication required", http.StatusUnauthorized)
			return
		}
	}

	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("/api/status", s.handleStatus)
	s.mux.HandleFunc("/api/config", s.handleConfig)
	s.mux.HandleFunc("/api/config/export", s.handleConfigExport)
	s.mux.HandleFunc("/api/config/import", s.handleConfigImport)
	s.mux.HandleFunc("/api/simple-auth", s.handleSimpleAuth)
	s.mux.HandleFunc("/api/server/start", s.handleServerStart)
	s.mux.HandleFunc("/api/server/stop", s.handleServerStop)
	s.mux.HandleFunc("/api/server/restart", s.handleServerRestart)
	s.mux.HandleFunc("/api/users", s.handleUsers)
	s.mux.HandleFunc("/api/users/", s.handleUserByName)
	s.mux.HandleFunc("/api/fs/browse", s.handleFSBrowse)
	s.mux.HandleFunc("/api/fs/mkdir", s.handleFSMkdir)
	s.mux.HandleFunc("/api/files/list", s.handleFilesList)
	s.mux.HandleFunc("/api/files/download", s.handleFilesDownload)
	s.mux.HandleFunc("/api/files/zip", s.handleFilesZIP)
	s.mux.HandleFunc("/api/files/upload", s.handleFilesUpload)
	s.mux.HandleFunc("/api/files/raw", s.handleFilesRawUpload)
	s.mux.HandleFunc("/api/files/mkdir", s.handleFilesMkdir)
	s.mux.HandleFunc("/api/files/rename", s.handleFilesRename)
	s.mux.HandleFunc("/api/files/delete", s.handleFilesDelete)
	s.mux.HandleFunc("/api/trash", s.handleTrashList)
	s.mux.HandleFunc("/api/trash/restore", s.handleTrashRestore)
	s.mux.HandleFunc("/api/trash/delete", s.handleTrashDelete)
	s.mux.HandleFunc("/api/trash/empty", s.handleTrashEmpty)
	s.mux.HandleFunc("/api/shares", s.handleShares)
	s.mux.HandleFunc("/api/shares/", s.handleShareByToken)
	s.mux.HandleFunc("/api/security/ratelimit", s.handleRateLimitStatus)
	s.mux.HandleFunc("/api/security/ratelimit/clear", s.handleRateLimitClear)
	s.mux.HandleFunc("/api/tls/generate", s.handleTLSGenerate)
	s.mux.HandleFunc("/api/tls/ca.crt", s.handleTLSCADownload)
	s.mux.HandleFunc("/api/service/status", s.handleServiceStatus)
	s.mux.HandleFunc("/api/service/install", s.handleServiceInstall)
	s.mux.HandleFunc("/api/service/uninstall", s.handleServiceUninstall)
	s.mux.HandleFunc("/api/service/start", s.handleServiceStart)
	s.mux.HandleFunc("/api/service/stop", s.handleServiceStop)
	s.mux.HandleFunc("/api/service/restart", s.handleServiceRestart)
	s.mux.HandleFunc("/api/update/status", s.handleUpdateStatus)
	s.mux.HandleFunc("/api/update/check", s.handleUpdateCheck)
	s.mux.HandleFunc("/api/update/apply", s.handleUpdateApply)
	s.mux.HandleFunc("/api/logs", s.handleLogs)
	s.mux.HandleFunc("/api/logs/stream", s.handleLogsStream)
	s.mux.HandleFunc("/", s.handleUI)
}

func (s *Server) handleUI(w http.ResponseWriter, r *http.Request) {
	reqPath := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if reqPath == "" {
		reqPath = "index.html"
	}
	data, err := fs.ReadFile(s.uiFS, reqPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	switch {
	case strings.HasSuffix(reqPath, ".html"):
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	case strings.HasSuffix(reqPath, ".css"):
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case strings.HasSuffix(reqPath, ".js"):
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	case strings.HasSuffix(reqPath, ".svg"):
		w.Header().Set("Content-Type", "image/svg+xml")
	case strings.HasSuffix(reqPath, ".ico"):
		w.Header().Set("Content-Type", "image/x-icon")
	case strings.HasSuffix(reqPath, ".png"):
		w.Header().Set("Content-Type", "image/png")
	}
	_, _ = w.Write(data)
}

func (s *Server) snapshotConfig() *config.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Clone()
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	cfg := s.snapshotConfig()
	hostname, _ := os.Hostname()
	trashItems, _ := s.trashMgr.List()
	links := s.linkStore.List()
	var blockedCount int
	if s.limiter != nil {
		blockedCount = len(s.limiter.Blocked())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           s.dav.Status(cfg),
		"config":           cfg.ToPublic(),
		"service":          s.serviceManager().Status(),
		"update":           s.updaterManager().Status(),
		"trash_count":      len(trashItems),
		"share_link_count": len(links),
		"blocked_ip_count": blockedCount,
		"interfaces":       netinfo.ListLocalIPs(),
		"platform": map[string]string{
			"os":          runtime.GOOS,
			"arch":        runtime.GOARCH,
			"hostname":    hostname,
			"version":     s.version,
			"config_path": s.cfgPath,
		},
	})
}

type configPatch struct {
	SharedDir            *string              `json:"shared_dir"`
	Shares               *[]config.ShareMount `json:"shares"`
	Host                 *string              `json:"host"`
	Port                 *int                 `json:"port"`
	Prefix               *string              `json:"prefix"`
	AuthEnabled          *bool                `json:"auth_enabled"`
	ReadOnly             *bool                `json:"read_only"`
	ShowHidden           *bool                `json:"show_hidden"`
	TrashEnabled         *bool                `json:"trash_enabled"`
	EnableWebBrowser     *bool                `json:"enable_web_browser"`
	EnableCORS           *bool                `json:"enable_cors"`
	MaxUploadMB          *int64               `json:"max_upload_mb"`
	AutoStart            *bool                `json:"auto_start"`
	CheckUpdates         *bool                `json:"check_updates"`
	AutoUpdate           *bool                `json:"auto_update"`
	RateLimitEnabled     *bool                `json:"rate_limit_enabled"`
	RateLimitMaxAttempts *int                 `json:"rate_limit_max_attempts"`
	RateLimitWindowMin   *int                 `json:"rate_limit_window_min"`
	IPAllowlist          *[]string            `json:"ip_allowlist"`
	IPDenylist           *[]string            `json:"ip_denylist"`
	BandwidthLimitKBps   *int64               `json:"bandwidth_limit_kbps"`
	TLSEnabled           *bool                `json:"tls_enabled"`
	TLSCertFile          *string              `json:"tls_cert_file"`
	TLSKeyFile           *string              `json:"tls_key_file"`
	UIMode               *string              `json:"ui_mode"`
	ApplyNow             bool                 `json:"apply_now"`
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg := s.snapshotConfig()
		writeJSON(w, http.StatusOK, cfg.ToPublic())

	case http.MethodPut, http.MethodPost:
		var patch configPatch
		if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
			writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
			return
		}

		s.mu.Lock()
		next := s.cfg.Clone()
		if patch.SharedDir != nil {
			dir := strings.TrimSpace(*patch.SharedDir)
			if dir != "" {
				next.SharedDir = filepath.Clean(dir)
			}
		}
		if patch.Shares != nil {
			next.Shares = append([]config.ShareMount(nil), (*patch.Shares)...)
		}
		if patch.Host != nil {
			next.Host = strings.TrimSpace(*patch.Host)
		}
		if patch.Port != nil {
			if *patch.Port < 1 || *patch.Port > 65535 {
				s.mu.Unlock()
				writeErr(w, http.StatusBadRequest, "Port must be between 1 and 65535")
				return
			}
			next.Port = *patch.Port
		}
		if patch.Prefix != nil {
			next.Prefix = config.NormalizePrefix(*patch.Prefix)
		}
		if patch.AuthEnabled != nil {
			next.AuthEnabled = *patch.AuthEnabled
		}
		if patch.ReadOnly != nil {
			next.ReadOnly = *patch.ReadOnly
		}
		if patch.ShowHidden != nil {
			next.ShowHidden = *patch.ShowHidden
		}
		if patch.TrashEnabled != nil {
			next.TrashEnabled = *patch.TrashEnabled
		}
		if patch.EnableWebBrowser != nil {
			next.EnableWebBrowser = *patch.EnableWebBrowser
		}
		if patch.EnableCORS != nil {
			next.EnableCORS = *patch.EnableCORS
		}
		if patch.MaxUploadMB != nil {
			if *patch.MaxUploadMB < 0 {
				s.mu.Unlock()
				writeErr(w, http.StatusBadRequest, "Max upload size cannot be negative")
				return
			}
			next.MaxUploadMB = *patch.MaxUploadMB
		}
		if patch.AutoStart != nil {
			next.AutoStart = *patch.AutoStart
		}
		if patch.CheckUpdates != nil {
			next.CheckUpdates = *patch.CheckUpdates
		}
		if patch.AutoUpdate != nil {
			next.AutoUpdate = *patch.AutoUpdate
		}
		if patch.RateLimitEnabled != nil {
			next.RateLimitEnabled = *patch.RateLimitEnabled
		}
		if patch.RateLimitMaxAttempts != nil {
			next.RateLimitMaxAttempts = *patch.RateLimitMaxAttempts
		}
		if patch.RateLimitWindowMin != nil {
			next.RateLimitWindowMin = *patch.RateLimitWindowMin
		}
		if patch.IPAllowlist != nil {
			if err := security.ValidateRules(*patch.IPAllowlist); err != nil {
				s.mu.Unlock()
				writeErr(w, http.StatusBadRequest, "Invalid IP allowlist rule: "+err.Error())
				return
			}
			next.IPAllowlist = append([]string(nil), (*patch.IPAllowlist)...)
		}
		if patch.IPDenylist != nil {
			if err := security.ValidateRules(*patch.IPDenylist); err != nil {
				s.mu.Unlock()
				writeErr(w, http.StatusBadRequest, "Invalid IP denylist rule: "+err.Error())
				return
			}
			next.IPDenylist = append([]string(nil), (*patch.IPDenylist)...)
		}
		if patch.BandwidthLimitKBps != nil {
			if *patch.BandwidthLimitKBps < 0 {
				s.mu.Unlock()
				writeErr(w, http.StatusBadRequest, "Bandwidth limit cannot be negative")
				return
			}
			next.BandwidthLimitKBps = *patch.BandwidthLimitKBps
		}
		if patch.TLSEnabled != nil {
			next.TLSEnabled = *patch.TLSEnabled
		}
		if patch.TLSCertFile != nil {
			next.TLSCertFile = strings.TrimSpace(*patch.TLSCertFile)
		}
		if patch.TLSKeyFile != nil {
			next.TLSKeyFile = strings.TrimSpace(*patch.TLSKeyFile)
		}
		if patch.UIMode != nil && (*patch.UIMode == "simple" || *patch.UIMode == "advanced") {
			next.UIMode = *patch.UIMode
		}
		next.Normalize()

		if err := config.Save(s.cfgPath, next); err != nil {
			s.mu.Unlock()
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to save settings: %v", err))
			return
		}
		s.cfg = next
		snap := next.Clone()
		if s.limiter != nil {
			s.limiter.Configure(snap.RateLimitEnabled, snap.RateLimitMaxAttempts, time.Duration(snap.RateLimitWindowMin)*time.Minute)
		}
		s.mu.Unlock()

		restarted := false
		var restartErr string
		if patch.ApplyNow && s.dav.IsRunning() {
			if err := s.dav.Restart(snap); err != nil {
				restartErr = err.Error()
			} else {
				restarted = true
			}
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"config":        snap.ToPublic(),
			"status":        s.dav.Status(snap),
			"restarted":     restarted,
			"restart_error": restartErr,
		})

	default:
		writeErr(w, http.StatusMethodNotAllowed, "GET or PUT required")
	}
}

// handleSimpleAuth saves beginner-mode access settings (Open vs Password Protected + Read-Only) in one step.
func (s *Server) handleSimpleAuth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		AuthEnabled bool   `json:"auth_enabled"`
		ReadOnly    bool   `json:"read_only"`
		Username    string `json:"username"`
		Password    string `json:"password"`
		ApplyNow    bool   `json:"apply_now"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON")
		return
	}

	s.mu.Lock()
	next := s.cfg.Clone()
	next.AuthEnabled = req.AuthEnabled
	next.ReadOnly = req.ReadOnly

	if req.AuthEnabled {
		uname := strings.TrimSpace(req.Username)
		if uname == "" {
			if len(next.Users) > 0 {
				uname = next.Users[0].Username
			} else {
				s.mu.Unlock()
				writeErr(w, http.StatusBadRequest, "Please enter a username")
				return
			}
		}
		foundIdx := -1
		for i, u := range next.Users {
			if u.Username == uname {
				foundIdx = i
				break
			}
		}
		if req.Password != "" {
			hash, err := config.HashPassword(req.Password)
			if err != nil {
				s.mu.Unlock()
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			if foundIdx >= 0 {
				next.Users[foundIdx].PasswordHash = hash
				next.Users[foundIdx].ReadOnly = req.ReadOnly
			} else {
				next.Users = append(next.Users, config.User{
					Username:     uname,
					PasswordHash: hash,
					ReadOnly:     req.ReadOnly,
					SubPath:      "/",
				})
			}
		} else if foundIdx >= 0 {
			next.Users[foundIdx].ReadOnly = req.ReadOnly
		} else {
			s.mu.Unlock()
			writeErr(w, http.StatusBadRequest, "Please set a password for the new account")
			return
		}
	}

	next.Normalize()
	if err := config.Save(s.cfgPath, next); err != nil {
		s.mu.Unlock()
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to save settings: %v", err))
		return
	}
	s.cfg = next
	snap := next.Clone()
	s.mu.Unlock()

	var restartErr string
	if req.ApplyNow && s.dav.IsRunning() {
		if err := s.dav.Restart(snap); err != nil {
			restartErr = err.Error()
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"config":        snap.ToPublic(),
		"status":        s.dav.Status(snap),
		"restart_error": restartErr,
	})
}

func (s *Server) handleServerStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	cfg := s.snapshotConfig()
	if err := s.dav.Start(cfg); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": s.dav.Status(cfg),
	})
}

func (s *Server) handleServerStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	if err := s.dav.Stop(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	cfg := s.snapshotConfig()
	writeJSON(w, http.StatusOK, map[string]any{
		"status": s.dav.Status(cfg),
	})
}

func (s *Server) handleServerRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	cfg := s.snapshotConfig()
	if err := s.dav.Restart(cfg); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": s.dav.Status(cfg),
	})
}

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		Username   string `json:"username"`
		Password   string `json:"password"`
		ReadOnly   bool   `json:"read_only"`
		Permission string `json:"permission"`
		QuotaMB    int64  `json:"quota_mb"`
		SubPath    string `json:"sub_path"`
		ApplyNow   bool   `json:"apply_now"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	uname := strings.TrimSpace(req.Username)
	if uname == "" {
		writeErr(w, http.StatusBadRequest, "Username is required")
		return
	}
	if strings.Contains(uname, ":") {
		writeErr(w, http.StatusBadRequest, "Username cannot contain ':'")
		return
	}

	s.mu.Lock()
	next := s.cfg.Clone()
	idx := -1
	for i, u := range next.Users {
		if u.Username == uname {
			idx = i
			break
		}
	}

	var hash string
	if req.Password != "" {
		var err error
		hash, err = config.HashPassword(req.Password)
		if err != nil {
			s.mu.Unlock()
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	} else if idx >= 0 {
		hash = next.Users[idx].PasswordHash
	} else {
		s.mu.Unlock()
		writeErr(w, http.StatusBadRequest, "Password is required for a new user")
		return
	}

	perm := config.NormalizePermission(req.Permission, req.ReadOnly)
	quota := req.QuotaMB
	if quota < 0 {
		quota = 0
	}
	user := config.User{
		Username:     uname,
		PasswordHash: hash,
		ReadOnly:     perm == config.PermReadOnly,
		Permission:   perm,
		QuotaMB:      quota,
		SubPath:      config.NormalizeSubPath(req.SubPath),
	}
	if idx >= 0 {
		next.Users[idx] = user
	} else {
		next.Users = append(next.Users, user)
	}
	next.Normalize()

	if err := config.Save(s.cfgPath, next); err != nil {
		s.mu.Unlock()
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to save user: %v", err))
		return
	}
	s.cfg = next
	snap := next.Clone()
	s.mu.Unlock()

	if req.ApplyNow && s.dav.IsRunning() {
		_ = s.dav.Restart(snap)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"config": snap.ToPublic(),
		"status": s.dav.Status(snap),
	})
}

func (s *Server) handleUserByName(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeErr(w, http.StatusMethodNotAllowed, "DELETE required")
		return
	}
	uname := strings.TrimPrefix(r.URL.Path, "/api/users/")
	uname = strings.TrimSpace(uname)
	if uname == "" {
		writeErr(w, http.StatusBadRequest, "Username is required")
		return
	}

	s.mu.Lock()
	next := s.cfg.Clone()
	filtered := make([]config.User, 0, len(next.Users))
	found := false
	for _, u := range next.Users {
		if u.Username == uname {
			found = true
			continue
		}
		filtered = append(filtered, u)
	}
	if !found {
		s.mu.Unlock()
		writeErr(w, http.StatusNotFound, "User not found")
		return
	}
	next.Users = filtered
	if err := config.Save(s.cfgPath, next); err != nil {
		s.mu.Unlock()
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.cfg = next
	snap := next.Clone()
	s.mu.Unlock()

	if s.dav.IsRunning() {
		if snap.AuthEnabled && len(snap.Users) == 0 {
			_ = s.dav.Stop()
		} else {
			_ = s.dav.Restart(snap)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"config": snap.ToPublic(),
		"status": s.dav.Status(snap),
	})
}

func (s *Server) handleFSBrowse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	target := strings.TrimSpace(r.URL.Query().Get("path"))
	if target == "" {
		home, err := os.UserHomeDir()
		if err == nil && home != "" {
			target = home
		} else {
			target, _ = os.Getwd()
		}
	}
	target = filepath.Clean(target)
	if _, err := os.Stat(target); err != nil {
		// Fall back to parent or home if target doesn't exist yet.
		parent := filepath.Dir(target)
		if _, pErr := os.Stat(parent); pErr == nil {
			target = parent
		} else if home, hErr := os.UserHomeDir(); hErr == nil && home != "" {
			target = home
		}
	}

	entries, err := os.ReadDir(target)
	if err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Cannot open folder: %v", err))
		return
	}

	type dirItem struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	dirs := make([]dirItem, 0)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dirs = append(dirs, dirItem{
			Name: e.Name(),
			Path: filepath.Join(target, e.Name()),
		})
	}
	sort.Slice(dirs, func(i, j int) bool {
		return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name)
	})

	parent := filepath.Dir(target)
	if parent == target {
		parent = ""
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"path":      target,
		"parent":    parent,
		"dirs":      dirs,
		"shortcuts": netinfo.FolderShortcuts(),
	})
}

func (s *Server) handleFSMkdir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		Parent string `json:"parent"`
		Name   string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	safeName, err := filesvc.ValidateName(req.Name)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	target := filepath.Join(filepath.Clean(req.Parent), safeName)
	if err := os.MkdirAll(target, 0o755); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Could not create folder: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": target})
}

func (s *Server) controlMountSet(cfg *config.Config) (*filesvc.MountSet, error) {
	// The local Control Panel owner can organize files even if remote WebDAV guests are read-only.
	cp := cfg.Clone()
	cp.ReadOnly = false
	for i := range cp.Shares {
		cp.Shares[i].ReadOnly = false
	}
	return filesvc.NewMountSet(cp, "/")
}

func (s *Server) handleFilesList(w http.ResponseWriter, r *http.Request) {
	cfg := s.snapshotConfig()
	if len(cfg.Shares) == 0 {
		if err := os.MkdirAll(cfg.SharedDir, 0o755); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("Cannot access shared folder: %v", err))
			return
		}
	}
	ms, err := s.controlMountSet(cfg)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rel := r.URL.Query().Get("path")
	entries, err := ms.List(rel, cfg.ShowHidden)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _, isVRoot, _ := ms.Resolve(rel)
	writeJSON(w, http.StatusOK, map[string]any{
		"path":            filesvc.CleanRel(rel),
		"shared_dir":      cfg.SharedDir,
		"is_multi":        ms.IsMulti(),
		"is_virtual_root": isVRoot,
		"trash_enabled":   cfg.TrashEnabled,
		"entries":         entries,
	})
}

func (s *Server) handleFilesDownload(w http.ResponseWriter, r *http.Request) {
	cfg := s.snapshotConfig()
	ms, err := s.controlMountSet(cfg)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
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
	http.ServeFile(w, r, full)
}

func (s *Server) handleFilesZIP(w http.ResponseWriter, r *http.Request) {
	cfg := s.snapshotConfig()
	ms, err := s.controlMountSet(cfg)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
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
		writeErr(w, http.StatusBadRequest, "No files or folders selected")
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
	_ = ms.StreamZIP(w, paths, cfg.ShowHidden)
}

func (s *Server) handleFilesUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	cfg := s.snapshotConfig()
	ms, err := s.controlMountSet(cfg)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid multipart upload")
		return
	}
	dirRel := r.URL.Query().Get("path")
	var maxBytes int64
	if cfg.MaxUploadMB > 0 {
		maxBytes = cfg.MaxUploadMB * 1024 * 1024
	}
	var uploaded []string
	var pendingRelPath string
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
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
		_, err = ms.SaveUpload(dirRel, targetName, part, maxBytes)
		_ = part.Close()
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		uploaded = append(uploaded, targetName)
	}
	writeJSON(w, http.StatusOK, map[string]any{"uploaded": uploaded})
}

// handleFilesRawUpload streams a single file directly from r.Body via PUT/POST with zero multipart boundary overhead.
func (s *Server) handleFilesRawUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut && r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "PUT or POST required")
		return
	}
	cfg := s.snapshotConfig()
	ms, err := s.controlMountSet(cfg)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	dirRel := r.URL.Query().Get("path")
	relName := strings.TrimSpace(r.URL.Query().Get("name"))
	if relName == "" {
		writeErr(w, http.StatusBadRequest, "Missing file name")
		return
	}
	var maxBytes int64
	if cfg.MaxUploadMB > 0 {
		maxBytes = cfg.MaxUploadMB * 1024 * 1024
		if r.ContentLength > maxBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, filesvc.ErrTooLarge.Error())
			return
		}
	}
	written, err := ms.SaveUpload(dirRel, relName, r.Body, maxBytes)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, filesvc.ErrTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		writeErr(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"uploaded": relName, "bytes": written})
}

func (s *Server) handleFilesMkdir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	cfg := s.snapshotConfig()
	ms, err := s.controlMountSet(cfg)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	created, err := ms.CreateDir(req.Path, req.Name)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": created})
}

func (s *Server) handleFilesRename(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	cfg := s.snapshotConfig()
	ms, err := s.controlMountSet(cfg)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		Path    string `json:"path"`
		NewName string `json:"new_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	newRel, err := ms.Rename(req.Path, req.NewName)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": newRel})
}

func (s *Server) handleFilesDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		writeErr(w, http.StatusMethodNotAllowed, "POST or DELETE required")
		return
	}
	cfg := s.snapshotConfig()
	ms, err := s.controlMountSet(cfg)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		Path  string   `json:"path"`
		Paths []string `json:"paths"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	targets := req.Paths
	if len(targets) == 0 && req.Path != "" {
		targets = []string{req.Path}
	}
	for _, t := range targets {
		if err := ms.Delete(t, s.trashMgr, cfg.TrashEnabled, "control-panel"); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	items, _ := s.trashMgr.List()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"trashed":     cfg.TrashEnabled,
		"trash_count": len(items),
	})
}

func (s *Server) handleTrashList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	items, total := s.trashMgr.List()
	writeJSON(w, http.StatusOK, map[string]any{
		"items":      items,
		"total_size": total,
	})
}

func (s *Server) handleTrashRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" {
		writeErr(w, http.StatusBadRequest, "Trash item ID required")
		return
	}
	restoredPath, err := s.trashMgr.Restore(req.ID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	items, total := s.trashMgr.List()
	writeJSON(w, http.StatusOK, map[string]any{
		"restored_path": restoredPath,
		"items":         items,
		"total_size":    total,
	})
}

func (s *Server) handleTrashDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		writeErr(w, http.StatusMethodNotAllowed, "POST or DELETE required")
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" {
		writeErr(w, http.StatusBadRequest, "Trash item ID required")
		return
	}
	if err := s.trashMgr.DeletePermanent(req.ID); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	items, total := s.trashMgr.List()
	writeJSON(w, http.StatusOK, map[string]any{
		"items":      items,
		"total_size": total,
	})
}

func (s *Server) handleTrashEmpty(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	if err := s.trashMgr.Empty(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":      []trash.Item{},
		"total_size": 0,
	})
}

func (s *Server) handleShares(w http.ResponseWriter, r *http.Request) {
	cfg := s.snapshotConfig()
	baseURL := strings.TrimRight(davserver.BuildURLs(cfg).PrimaryBrowser, "/")

	switch r.Method {
	case http.MethodGet:
		links := s.linkStore.List()
		type view struct {
			sharelinks.PublicLink
			URL string `json:"url"`
		}
		out := make([]view, len(links))
		for i, l := range links {
			out[i] = view{PublicLink: l, URL: baseURL + "/s/" + l.Token}
		}
		writeJSON(w, http.StatusOK, map[string]any{"links": out})

	case http.MethodPost:
		var req struct {
			Path          string `json:"path"`
			Label         string `json:"label"`
			Password      string `json:"password"`
			ExpiresInHour int    `json:"expires_in_hours"`
			MaxDownloads  int    `json:"max_downloads"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "Invalid JSON")
			return
		}
		ms, err := s.controlMountSet(cfg)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		_, info, err := ms.ResolveFile(req.Path, cfg.ShowHidden)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "Target file or folder not found")
			return
		}
		created, err := s.linkStore.Create(sharelinks.CreateOptions{
			Path:          filesvc.CleanRel(req.Path),
			Label:         req.Label,
			IsDir:         info.IsDir(),
			Password:      req.Password,
			ExpiresInHour: req.ExpiresInHour,
			MaxDownloads:  req.MaxDownloads,
		})
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"link": created,
			"url":  baseURL + "/s/" + created.Token,
		})

	default:
		writeErr(w, http.StatusMethodNotAllowed, "GET or POST required")
	}
}

func (s *Server) handleShareByToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeErr(w, http.StatusMethodNotAllowed, "DELETE required")
		return
	}
	token := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/shares/"))
	if token == "" {
		writeErr(w, http.StatusBadRequest, "Token required")
		return
	}
	if err := s.linkStore.Delete(token); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRateLimitStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	cfg := s.snapshotConfig()
	blocked := []ratelimit.BlockedIP{}
	if s.limiter != nil {
		blocked = s.limiter.Blocked()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":      cfg.RateLimitEnabled,
		"max_attempts": cfg.RateLimitMaxAttempts,
		"window_min":   cfg.RateLimitWindowMin,
		"blocked":      blocked,
	})
}

func (s *Server) handleRateLimitClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		IP string `json:"ip"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if s.limiter != nil {
		s.limiter.Unblock(strings.TrimSpace(req.IP))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"blocked": s.limiter.Blocked(),
	})
}

func (s *Server) handleTLSGenerate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	certDir := filepath.Join(filepath.Dir(s.cfgPath), "certs")
	caCertPath := filepath.Join(certDir, "easydav-ca.crt")
	caKeyPath := filepath.Join(certDir, "easydav-ca-key.pem")
	certPath := filepath.Join(certDir, "easydav-cert.pem")
	keyPath := filepath.Join(certDir, "easydav-key.pem")
	if err := tlsgen.GenerateLocalCAAndServerCert(caCertPath, caKeyPath, certPath, keyPath); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to generate certificate: %v", err))
		return
	}

	s.mu.Lock()
	next := s.cfg.Clone()
	next.TLSCACertFile = caCertPath
	next.TLSCertFile = certPath
	next.TLSKeyFile = keyPath
	next.TLSEnabled = true
	if err := config.Save(s.cfgPath, next); err != nil {
		s.mu.Unlock()
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.cfg = next
	snap := next.Clone()
	s.mu.Unlock()

	if s.dav.IsRunning() {
		_ = s.dav.Restart(snap)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ca_cert_file": caCertPath,
		"cert_file":    certPath,
		"key_file":     keyPath,
		"config":       snap.ToPublic(),
		"status":       s.dav.Status(snap),
	})
}

func (s *Server) handleTLSCADownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	cfg := s.snapshotConfig()
	if cfg.TLSCACertFile == "" {
		http.Error(w, "No Local Root CA has been generated yet", http.StatusNotFound)
		return
	}
	if _, err := os.Stat(cfg.TLSCACertFile); err != nil {
		http.Error(w, "Root CA certificate file not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/x-x509-ca-cert")
	w.Header().Set("Content-Disposition", `attachment; filename="EasyDAV-Root-CA.crt"`)
	http.ServeFile(w, r, cfg.TLSCACertFile)
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"logs": s.dav.Logs(),
		})
	case http.MethodDelete:
		s.dav.ClearLogs()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "GET or DELETE required")
	}
}

func (s *Server) handleLogsStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "Streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, cancel := s.dav.SubscribeLogs()
	defer cancel()

	// Send initial comment to establish stream cleanly.
	_, _ = fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case entry, ok := <-ch:
			if !ok {
				return
			}
			b, err := json.Marshal(entry)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
			flusher.Flush()
		}
	}
}

func (s *Server) handleConfigExport(w http.ResponseWriter, r *http.Request) {
	cfg := s.snapshotConfig()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="easydav-config.json"`)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(cfg.ToPublic())
}

func (s *Server) handleConfigImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var incoming config.PublicConfig
	if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid configuration JSON")
		return
	}

	s.mu.Lock()
	next := s.cfg.Clone()
	if incoming.SharedDir != "" {
		next.SharedDir = incoming.SharedDir
	}
	if incoming.Shares != nil {
		next.Shares = append([]config.ShareMount(nil), incoming.Shares...)
	}
	if incoming.Host != "" {
		next.Host = incoming.Host
	}
	if incoming.Port >= 1 && incoming.Port <= 65535 {
		next.Port = incoming.Port
	}
	if incoming.Prefix != "" {
		next.Prefix = incoming.Prefix
	}
	next.AuthEnabled = incoming.AuthEnabled
	next.ReadOnly = incoming.ReadOnly
	next.ShowHidden = incoming.ShowHidden
	next.TrashEnabled = incoming.TrashEnabled
	next.EnableWebBrowser = incoming.EnableWebBrowser
	next.EnableCORS = incoming.EnableCORS
	next.MaxUploadMB = incoming.MaxUploadMB
	next.AutoStart = incoming.AutoStart
	next.CheckUpdates = incoming.CheckUpdates
	next.AutoUpdate = incoming.AutoUpdate
	next.RateLimitEnabled = incoming.RateLimitEnabled
	next.RateLimitMaxAttempts = incoming.RateLimitMaxAttempts
	next.RateLimitWindowMin = incoming.RateLimitWindowMin
	if incoming.IPAllowlist != nil {
		next.IPAllowlist = append([]string(nil), incoming.IPAllowlist...)
	}
	if incoming.IPDenylist != nil {
		next.IPDenylist = append([]string(nil), incoming.IPDenylist...)
	}
	next.BandwidthLimitKBps = incoming.BandwidthLimitKBps
	next.TLSEnabled = incoming.TLSEnabled
	next.TLSCertFile = incoming.TLSCertFile
	next.TLSKeyFile = incoming.TLSKeyFile
	next.TLSCACertFile = incoming.TLSCACertFile
	if incoming.UIMode != "" {
		next.UIMode = incoming.UIMode
	}
	next.Normalize()
	if err := config.Save(s.cfgPath, next); err != nil {
		s.mu.Unlock()
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.cfg = next
	snap := next.Clone()
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"config": snap.ToPublic(),
		"status": s.dav.Status(snap),
	})
}

func (s *Server) serviceManager() *service.Manager {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.svc
}

func (s *Server) handleServiceStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service": s.serviceManager().Status(),
	})
}

func (s *Server) handleServiceInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		StartNow bool `json:"start_now"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	// Enable auto_start in config so the background service automatically starts sharing files.
	s.mu.Lock()
	next := s.cfg.Clone()
	next.AutoStart = true
	if err := config.Save(s.cfgPath, next); err == nil {
		s.cfg = next
	}
	uiHost := s.uiHost
	uiPort := s.uiPort
	svcMgr := s.svc
	snap := s.cfg.Clone()
	s.mu.Unlock()

	st, err := svcMgr.Install(service.Options{
		ConfigPath: s.cfgPath,
		UIHost:     uiHost,
		UIPort:     uiPort,
		StartNow:   req.StartNow,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service": st,
		"config":  snap.ToPublic(),
	})
}

func (s *Server) handleServiceUninstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	st, err := s.serviceManager().Uninstall()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service": st,
	})
}

func (s *Server) handleServiceStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	st, err := s.serviceManager().Start()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"service": st})
}

func (s *Server) handleServiceStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	st, err := s.serviceManager().Stop()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"service": st})
}

func (s *Server) handleServiceRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	st, err := s.serviceManager().Restart()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"service": st})
}

func (s *Server) updaterManager() *updater.Manager {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.upd
}

func (s *Server) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"update": s.updaterManager().Status(),
	})
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "POST or GET required")
		return
	}
	st, err := s.updaterManager().Check(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":  err.Error(),
			"update": st,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"update": st,
	})
}

func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	res, err := s.updaterManager().Apply(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	s.mu.RLock()
	restartHook := s.restartHook
	s.mu.RUnlock()

	restarting := res.Updated && restartHook != nil
	writeJSON(w, http.StatusOK, map[string]any{
		"result":     res,
		"update":     s.updaterManager().Status(),
		"restarting": restarting,
	})

	if restarting {
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		go func() {
			time.Sleep(450 * time.Millisecond)
			restartHook()
		}()
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
