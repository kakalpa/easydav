package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

// User represents a WebDAV user account stored in config.
type User struct {
	Username     string `json:"username"`
	PasswordHash string `json:"password_hash"`
	ReadOnly     bool   `json:"read_only"`
	SubPath      string `json:"sub_path"`
}

// PublicUser is the safe API representation of User without password hashes.
type PublicUser struct {
	Username    string `json:"username"`
	HasPassword bool   `json:"has_password"`
	ReadOnly    bool   `json:"read_only"`
	SubPath     string `json:"sub_path"`
}

// ShareMount maps a virtual top-level folder name to a local directory.
type ShareMount struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	ReadOnly bool   `json:"read_only"`
}

// Config holds all persistent EasyDAV settings.
type Config struct {
	SharedDir            string       `json:"shared_dir"`
	Shares               []ShareMount `json:"shares"`
	Host                 string       `json:"host"`
	Port                 int          `json:"port"`
	Prefix               string       `json:"prefix"`
	AuthEnabled          bool         `json:"auth_enabled"`
	ReadOnly             bool         `json:"read_only"`
	ShowHidden           bool         `json:"show_hidden"`
	TrashEnabled         bool         `json:"trash_enabled"`
	EnableWebBrowser     bool         `json:"enable_web_browser"`
	EnableCORS           bool         `json:"enable_cors"`
	MaxUploadMB          int64        `json:"max_upload_mb"`
	AutoStart            bool         `json:"auto_start"`
	CheckUpdates         bool         `json:"check_updates"`
	AutoUpdate           bool         `json:"auto_update"`
	RateLimitEnabled     bool         `json:"rate_limit_enabled"`
	RateLimitMaxAttempts int          `json:"rate_limit_max_attempts"`
	RateLimitWindowMin   int          `json:"rate_limit_window_min"`
	TLSEnabled           bool         `json:"tls_enabled"`
	TLSCertFile          string       `json:"tls_cert_file"`
	TLSKeyFile           string       `json:"tls_key_file"`
	UIMode               string       `json:"ui_mode"`
	Users                []User       `json:"users"`
}

// PublicConfig is returned by the Control Panel API without exposing password hashes.
type PublicConfig struct {
	SharedDir            string       `json:"shared_dir"`
	Shares               []ShareMount `json:"shares"`
	Host                 string       `json:"host"`
	Port                 int          `json:"port"`
	Prefix               string       `json:"prefix"`
	AuthEnabled          bool         `json:"auth_enabled"`
	ReadOnly             bool         `json:"read_only"`
	ShowHidden           bool         `json:"show_hidden"`
	TrashEnabled         bool         `json:"trash_enabled"`
	EnableWebBrowser     bool         `json:"enable_web_browser"`
	EnableCORS           bool         `json:"enable_cors"`
	MaxUploadMB          int64        `json:"max_upload_mb"`
	AutoStart            bool         `json:"auto_start"`
	CheckUpdates         bool         `json:"check_updates"`
	AutoUpdate           bool         `json:"auto_update"`
	RateLimitEnabled     bool         `json:"rate_limit_enabled"`
	RateLimitMaxAttempts int          `json:"rate_limit_max_attempts"`
	RateLimitWindowMin   int          `json:"rate_limit_window_min"`
	TLSEnabled           bool         `json:"tls_enabled"`
	TLSCertFile          string       `json:"tls_cert_file"`
	TLSKeyFile           string       `json:"tls_key_file"`
	UIMode               string       `json:"ui_mode"`
	Users                []PublicUser `json:"users"`
}

// DefaultConfigDir returns the OS-appropriate config directory for EasyDAV.
func DefaultConfigDir() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		home, _ := os.UserHomeDir()
		if home == "" {
			return ".easydav"
		}
		return filepath.Join(home, ".easydav")
	}
	return filepath.Join(dir, "easydav")
}

// DefaultConfigPath returns the default path to config.json.
func DefaultConfigPath() string {
	return filepath.Join(DefaultConfigDir(), "config.json")
}

// DefaultSharedDir returns a friendly default folder to share.
func DefaultSharedDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		wd, _ := os.Getwd()
		return filepath.Join(wd, "EasyDAV-Shared")
	}
	return filepath.Join(home, "EasyDAV-Shared")
}

// Default returns a beginner-friendly initial configuration.
func Default() *Config {
	return &Config{
		SharedDir:            DefaultSharedDir(),
		Shares:               []ShareMount{},
		Host:                 "0.0.0.0",
		Port:                 8081,
		Prefix:               "/dav",
		AuthEnabled:          false,
		ReadOnly:             false,
		ShowHidden:           false,
		TrashEnabled:         true,
		EnableWebBrowser:     true,
		EnableCORS:           false,
		MaxUploadMB:          512,
		AutoStart:            false,
		CheckUpdates:         true,
		AutoUpdate:           false,
		RateLimitEnabled:     true,
		RateLimitMaxAttempts: 10,
		RateLimitWindowMin:   5,
		TLSEnabled:           false,
		UIMode:               "simple",
		Users:                []User{},
	}
}

// Normalize cleans and validates configuration fields.
func (c *Config) Normalize() {
	if strings.TrimSpace(c.SharedDir) == "" {
		c.SharedDir = DefaultSharedDir()
	} else {
		c.SharedDir = filepath.Clean(c.SharedDir)
	}
	if strings.TrimSpace(c.Host) == "" {
		c.Host = "0.0.0.0"
	}
	if c.Port < 1 || c.Port > 65535 {
		c.Port = 8081
	}
	c.Prefix = NormalizePrefix(c.Prefix)
	if c.MaxUploadMB < 0 {
		c.MaxUploadMB = 0
	}
	if c.RateLimitMaxAttempts < 1 {
		c.RateLimitMaxAttempts = 10
	}
	if c.RateLimitWindowMin < 1 {
		c.RateLimitWindowMin = 5
	}
	if c.UIMode != "simple" && c.UIMode != "advanced" {
		c.UIMode = "simple"
	}
	if c.Shares == nil {
		c.Shares = []ShareMount{}
	}
	cleanShares := make([]ShareMount, 0, len(c.Shares))
	seenNames := map[string]struct{}{}
	for _, s := range c.Shares {
		name := strings.TrimSpace(s.Name)
		name = strings.Trim(name, `/\`)
		dir := strings.TrimSpace(s.Path)
		if name == "" || dir == "" || strings.ContainsAny(name, `/\:*?"<>|`+"\x00") || name == "." || name == ".." {
			continue
		}
		key := strings.ToLower(name)
		if _, dup := seenNames[key]; dup {
			continue
		}
		seenNames[key] = struct{}{}
		cleanShares = append(cleanShares, ShareMount{
			Name:     name,
			Path:     filepath.Clean(dir),
			ReadOnly: s.ReadOnly,
		})
	}
	c.Shares = cleanShares
	if c.Users == nil {
		c.Users = []User{}
	}
	for i := range c.Users {
		c.Users[i].Username = strings.TrimSpace(c.Users[i].Username)
		c.Users[i].SubPath = NormalizeSubPath(c.Users[i].SubPath)
	}
}

// NormalizePrefix normalizes a WebDAV URL path prefix (e.g. "/dav" or "/").
func NormalizePrefix(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || p == "/" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	cleaned := path.Clean(p)
	if cleaned == "." {
		return "/"
	}
	return cleaned
}

// NormalizeSubPath normalizes a user's virtual root subpath inside SharedDir.
func NormalizeSubPath(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if p == "" || p == "/" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	cleaned := path.Clean(p)
	if cleaned == "." || strings.HasPrefix(cleaned, "/..") {
		return "/"
	}
	return cleaned
}

// ToPublic converts Config to a safe API payload without password hashes.
func (c *Config) ToPublic() PublicConfig {
	users := make([]PublicUser, len(c.Users))
	for i, u := range c.Users {
		users[i] = PublicUser{
			Username:    u.Username,
			HasPassword: u.PasswordHash != "",
			ReadOnly:    u.ReadOnly,
			SubPath:     NormalizeSubPath(u.SubPath),
		}
	}
	shares := make([]ShareMount, len(c.Shares))
	copy(shares, c.Shares)
	return PublicConfig{
		SharedDir:            c.SharedDir,
		Shares:               shares,
		Host:                 c.Host,
		Port:                 c.Port,
		Prefix:               c.Prefix,
		AuthEnabled:          c.AuthEnabled,
		ReadOnly:             c.ReadOnly,
		ShowHidden:           c.ShowHidden,
		TrashEnabled:         c.TrashEnabled,
		EnableWebBrowser:     c.EnableWebBrowser,
		EnableCORS:           c.EnableCORS,
		MaxUploadMB:          c.MaxUploadMB,
		AutoStart:            c.AutoStart,
		CheckUpdates:         c.CheckUpdates,
		AutoUpdate:           c.AutoUpdate,
		RateLimitEnabled:     c.RateLimitEnabled,
		RateLimitMaxAttempts: c.RateLimitMaxAttempts,
		RateLimitWindowMin:   c.RateLimitWindowMin,
		TLSEnabled:           c.TLSEnabled,
		TLSCertFile:          c.TLSCertFile,
		TLSKeyFile:           c.TLSKeyFile,
		UIMode:               c.UIMode,
		Users:                users,
	}
}

// Clone makes a deep copy of Config.
func (c *Config) Clone() *Config {
	cp := *c
	cp.Users = make([]User, len(c.Users))
	copy(cp.Users, c.Users)
	cp.Shares = make([]ShareMount, len(c.Shares))
	copy(cp.Shares, c.Shares)
	return &cp
}

// HashPassword hashes a plaintext password with bcrypt.
func HashPassword(plain string) (string, error) {
	if plain == "" {
		return "", errors.New("password cannot be empty")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// CheckPassword compares a bcrypt password hash with a candidate plaintext password.
func CheckPassword(hash, plain string) bool {
	if hash == "" || plain == "" {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain)) == nil
}

// Authenticate verifies username & password against configured users.
func (c *Config) Authenticate(username, password string) (*User, bool) {
	for i := range c.Users {
		if c.Users[i].Username == username {
			if CheckPassword(c.Users[i].PasswordHash, password) {
				u := c.Users[i]
				return &u, true
			}
			return nil, false
		}
	}
	return nil, false
}

// Load reads config from disk, returning Default() if the file does not exist.
func Load(cfgPath string) (*Config, error) {
	cfg := Default()
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			cfg.Normalize()
			return cfg, nil
		}
		return nil, fmt.Errorf("read config: %w", err)
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	cfg.Normalize()
	return cfg, nil
}

// Save writes config atomically to disk with restrictive permissions (0600).
func Save(cfgPath string, cfg *Config) error {
	cfg.Normalize()
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	tmpPath := cfgPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := os.Rename(tmpPath, cfgPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("commit config: %w", err)
	}
	return nil
}
