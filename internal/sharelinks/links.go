package sharelinks

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Link represents a temporary public share link for a file or folder.
type Link struct {
	Token         string     `json:"token"`
	Path          string     `json:"path"`
	Label         string     `json:"label"`
	IsDir         bool       `json:"is_dir"`
	PasswordHash  string     `json:"password_hash,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	MaxDownloads  int        `json:"max_downloads"`
	DownloadCount int        `json:"download_count"`
	CreatedAt     time.Time  `json:"created_at"`
}

// PublicLink is the safe API view of Link without PasswordHash.
type PublicLink struct {
	Token         string     `json:"token"`
	Path          string     `json:"path"`
	Label         string     `json:"label"`
	IsDir         bool       `json:"is_dir"`
	HasPassword   bool       `json:"has_password"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	Expired       bool       `json:"expired"`
	MaxDownloads  int        `json:"max_downloads"`
	DownloadCount int        `json:"download_count"`
	CreatedAt     time.Time  `json:"created_at"`
}

// CreateOptions configures a newly created temporary share link.
type CreateOptions struct {
	Path          string
	Label         string
	IsDir         bool
	Password      string
	ExpiresInHour int // 0 = never
	MaxDownloads  int // 0 = unlimited
}

// Store manages persistent temporary share links.
type Store struct {
	mu       sync.RWMutex
	filePath string
	links    map[string]*Link
}

// NewStore loads or initializes a ShareLink store at filePath.
func NewStore(filePath string) *Store {
	s := &Store{
		filePath: filePath,
		links:    make(map[string]*Link),
	}
	s.load()
	return s
}

func (s *Store) load() {
	data, err := os.ReadFile(s.filePath)
	if err != nil {
		return
	}
	var list []*Link
	if err := json.Unmarshal(data, &list); err != nil {
		return
	}
	for _, l := range list {
		if l != nil && l.Token != "" {
			s.links[l.Token] = l
		}
	}
}

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.filePath), 0o700); err != nil {
		return err
	}
	list := make([]*Link, 0, len(s.links))
	for _, l := range s.links {
		list = append(list, l)
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.filePath)
}

func randomToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// IsExpired reports whether a link has passed its expiry time or download limit.
func (l *Link) IsExpired() bool {
	if l.ExpiresAt != nil && time.Now().After(*l.ExpiresAt) {
		return true
	}
	if l.MaxDownloads > 0 && l.DownloadCount >= l.MaxDownloads {
		return true
	}
	return false
}

// CheckPassword verifies a password against the link's bcrypt hash.
func (l *Link) CheckPassword(pw string) bool {
	if l.PasswordHash == "" {
		return true
	}
	return bcrypt.CompareHashAndPassword([]byte(l.PasswordHash), []byte(pw)) == nil
}

// ToPublic converts Link to PublicLink without password hashes.
func (l *Link) ToPublic() PublicLink {
	return PublicLink{
		Token:         l.Token,
		Path:          l.Path,
		Label:         l.Label,
		IsDir:         l.IsDir,
		HasPassword:   l.PasswordHash != "",
		ExpiresAt:     l.ExpiresAt,
		Expired:       l.IsExpired(),
		MaxDownloads:  l.MaxDownloads,
		DownloadCount: l.DownloadCount,
		CreatedAt:     l.CreatedAt,
	}
}

// Create generates and persists a new temporary share link.
func (s *Store) Create(opts CreateOptions) (PublicLink, error) {
	if strings.TrimSpace(opts.Path) == "" {
		return PublicLink{}, errors.New("path is required")
	}

	var hash string
	if opts.Password != "" {
		h, err := bcrypt.GenerateFromPassword([]byte(opts.Password), bcrypt.DefaultCost)
		if err != nil {
			return PublicLink{}, err
		}
		hash = string(h)
	}

	var exp *time.Time
	if opts.ExpiresInHour > 0 {
		t := time.Now().UTC().Add(time.Duration(opts.ExpiresInHour) * time.Hour)
		exp = &t
	}

	label := strings.TrimSpace(opts.Label)
	if label == "" {
		label = filepath.Base(opts.Path)
		if label == "" || label == "/" || label == "." {
			label = "Shared Folder"
		}
	}

	link := &Link{
		Token:        randomToken(),
		Path:         opts.Path,
		Label:        label,
		IsDir:        opts.IsDir,
		PasswordHash: hash,
		ExpiresAt:    exp,
		MaxDownloads: opts.MaxDownloads,
		CreatedAt:    time.Now().UTC(),
	}

	s.mu.Lock()
	s.links[link.Token] = link
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return PublicLink{}, err
	}
	return link.ToPublic(), nil
}

// Get retrieves a copy of Link by token.
func (s *Store) Get(token string) (*Link, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	l, ok := s.links[token]
	if !ok {
		return nil, false
	}
	cp := *l
	return &cp, true
}

// RecordDownload increments a link's download counter and persists it.
func (s *Store) RecordDownload(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l, ok := s.links[token]; ok {
		l.DownloadCount++
		_ = s.saveLocked()
	}
}

// Delete revokes a share link by token.
func (s *Store) Delete(token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.links[token]; !ok {
		return errors.New("share link not found")
	}
	delete(s.links, token)
	return s.saveLocked()
}

// List returns all share links sorted newest first.
func (s *Store) List() []PublicLink {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]PublicLink, 0, len(s.links))
	for _, l := range s.links {
		out = append(out, l.ToPublic())
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}
