package config

import (
	"path/filepath"
	"testing"
)

func TestConfigSaveLoadAndAuth(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")

	cfg := Default()
	cfg.SharedDir = filepath.Join(dir, "shared")
	cfg.Port = 9091
	cfg.Prefix = "custom/"
	cfg.AuthEnabled = true

	hash, err := HashPassword("supersecret123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	cfg.Users = []User{
		{
			Username:     "alice",
			PasswordHash: hash,
			ReadOnly:     false,
			SubPath:      "../../escape/docs",
		},
	}

	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Port != 9091 {
		t.Fatalf("expected port 9091, got %d", loaded.Port)
	}
	if loaded.Prefix != "/custom" {
		t.Fatalf("expected normalized prefix /custom, got %q", loaded.Prefix)
	}
	if len(loaded.Users) != 1 {
		t.Fatalf("expected 1 user, got %d", len(loaded.Users))
	}
	if loaded.Users[0].SubPath != "/escape/docs" {
		t.Fatalf("expected normalized subpath /escape/docs, got %q", loaded.Users[0].SubPath)
	}

	if u, ok := loaded.Authenticate("alice", "supersecret123"); !ok || u == nil {
		t.Fatal("expected alice authentication to succeed")
	}
	if _, ok := loaded.Authenticate("alice", "wrong"); ok {
		t.Fatal("expected wrong password to fail")
	}

	pub := loaded.ToPublic()
	if !pub.Users[0].HasPassword {
		t.Fatal("expected HasPassword=true in PublicConfig")
	}
}
