package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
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
	"easydav/internal/service"
	"easydav/internal/tlsgen"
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
	restartHook func()
	uiPort      int
	uiFS        fs.FS
	version     string
	mux         *http.ServeMux
}

// NewServer constructs a Control Panel HTTP server.
func NewServer(cfg *config.Config, cfgPath string, dav *davserver.Manager, uiFS fs.FS, version string) *Server {
	s := &Server{
		cfg:     cfg,
		cfgPath: cfgPath,
		dav:     dav,
		svc:     service.NewManager(),
		upd:     updater.NewManager(version),
		uiPort:  8080,
		uiFS:    uiFS,
		version: version,
		mux:     http.NewServeMux(),
	}
	s.registerRoutes()
	return s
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

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Prevent DNS rebinding or cross-origin attacks against localhost control panel.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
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
	s.mux.HandleFunc("/api/files/upload", s.handleFilesUpload)
	s.mux.HandleFunc("/api/files/mkdir", s.handleFilesMkdir)
	s.mux.HandleFunc("/api/files/rename", s.handleFilesRename)
	s.mux.HandleFunc("/api/files/delete", s.handleFilesDelete)
	s.mux.HandleFunc("/api/tls/generate", s.handleTLSGenerate)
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
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     s.dav.Status(cfg),
		"config":     cfg.ToPublic(),
		"service":    s.serviceManager().Status(),
		"update":     s.updaterManager().Status(),
		"interfaces": netinfo.ListLocalIPs(),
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
	SharedDir        *string `json:"shared_dir"`
	Host             *string `json:"host"`
	Port             *int    `json:"port"`
	Prefix           *string `json:"prefix"`
	AuthEnabled      *bool   `json:"auth_enabled"`
	ReadOnly         *bool   `json:"read_only"`
	ShowHidden       *bool   `json:"show_hidden"`
	EnableWebBrowser *bool   `json:"enable_web_browser"`
	EnableCORS       *bool   `json:"enable_cors"`
	MaxUploadMB      *int64  `json:"max_upload_mb"`
	AutoStart        *bool   `json:"auto_start"`
	CheckUpdates     *bool   `json:"check_updates"`
	AutoUpdate       *bool   `json:"auto_update"`
	TLSEnabled       *bool   `json:"tls_enabled"`
	TLSCertFile      *string `json:"tls_cert_file"`
	TLSKeyFile       *string `json:"tls_key_file"`
	UIMode           *string `json:"ui_mode"`
	ApplyNow         bool    `json:"apply_now"`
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
		Username string `json:"username"`
		Password string `json:"password"`
		ReadOnly bool   `json:"read_only"`
		SubPath  string `json:"sub_path"`
		ApplyNow bool   `json:"apply_now"`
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

	user := config.User{
		Username:     uname,
		PasswordHash: hash,
		ReadOnly:     req.ReadOnly,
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

func (s *Server) handleFilesList(w http.ResponseWriter, r *http.Request) {
	cfg := s.snapshotConfig()
	if err := os.MkdirAll(cfg.SharedDir, 0o755); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Cannot access shared folder: %v", err))
		return
	}
	rel := r.URL.Query().Get("path")
	entries, err := filesvc.List(cfg.SharedDir, rel, cfg.ShowHidden)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":       filesvc.CleanRel(rel),
		"shared_dir": cfg.SharedDir,
		"entries":    entries,
	})
}

func (s *Server) handleFilesDownload(w http.ResponseWriter, r *http.Request) {
	cfg := s.snapshotConfig()
	rel := r.URL.Query().Get("path")
	full, info, err := filesvc.ResolveFile(cfg.SharedDir, rel, cfg.ShowHidden)
	if err != nil || info.IsDir() {
		http.Error(w, "File not found", http.StatusNotFound)
		return
	}
	if r.URL.Query().Get("dl") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", info.Name()))
	}
	http.ServeFile(w, r, full)
}

func (s *Server) handleFilesUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	cfg := s.snapshotConfig()
	if err := os.MkdirAll(cfg.SharedDir, 0o755); err != nil {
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
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if part.FileName() == "" {
			_ = part.Close()
			continue
		}
		_, err = filesvc.SaveUpload(cfg.SharedDir, dirRel, part.FileName(), part, maxBytes)
		_ = part.Close()
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		uploaded = append(uploaded, part.FileName())
	}
	writeJSON(w, http.StatusOK, map[string]any{"uploaded": uploaded})
}

func (s *Server) handleFilesMkdir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	cfg := s.snapshotConfig()
	var req struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	created, err := filesvc.CreateDir(cfg.SharedDir, req.Path, req.Name)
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
	var req struct {
		Path    string `json:"path"`
		NewName string `json:"new_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	newRel, err := filesvc.Rename(cfg.SharedDir, req.Path, req.NewName)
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
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	if err := filesvc.Delete(cfg.SharedDir, req.Path); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTLSGenerate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	certDir := filepath.Join(filepath.Dir(s.cfgPath), "certs")
	certPath := filepath.Join(certDir, "easydav-cert.pem")
	keyPath := filepath.Join(certDir, "easydav-key.pem")
	if err := tlsgen.GenerateSelfSigned(certPath, keyPath); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to generate certificate: %v", err))
		return
	}

	s.mu.Lock()
	next := s.cfg.Clone()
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
		"cert_file": certPath,
		"key_file":  keyPath,
		"config":    snap.ToPublic(),
		"status":    s.dav.Status(snap),
	})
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
	next.EnableWebBrowser = incoming.EnableWebBrowser
	next.EnableCORS = incoming.EnableCORS
	next.MaxUploadMB = incoming.MaxUploadMB
	next.AutoStart = incoming.AutoStart
	next.CheckUpdates = incoming.CheckUpdates
	next.AutoUpdate = incoming.AutoUpdate
	next.TLSEnabled = incoming.TLSEnabled
	next.TLSCertFile = incoming.TLSCertFile
	next.TLSKeyFile = incoming.TLSKeyFile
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
	uiPort := s.uiPort
	svcMgr := s.svc
	snap := s.cfg.Clone()
	s.mu.Unlock()

	st, err := svcMgr.Install(service.Options{
		ConfigPath: s.cfgPath,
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
