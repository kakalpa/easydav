package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsNewerVersion(t *testing.T) {
	cases := []struct {
		cur, cand string
		want      bool
	}{
		{"1.0.0", "1.1.0", true},
		{"1.1.0", "1.10.0", true},
		{"v1.1.0", "v1.2.0", true},
		{"1.2.0", "1.2.0", false},
		{"1.2.0", "1.1.9", false},
		{"1.2.0-rc.1", "1.2.0", true},
		{"1.2.0", "1.2.0-rc.1", false},
		{"ci-abcdef1", "1.2.0", false},
		{"1.2.0", "not-a-ver", false},
	}
	for _, tc := range cases {
		if got := IsNewerVersion(tc.cur, tc.cand); got != tc.want {
			t.Errorf("IsNewerVersion(%q, %q) = %v, want %v", tc.cur, tc.cand, got, tc.want)
		}
	}
}

func TestExpectedAssetNameAndParseChecksum(t *testing.T) {
	if got := ExpectedAssetName("linux", "amd64"); got != "easydav-linux-amd64" {
		t.Fatalf("unexpected linux asset: %q", got)
	}
	if got := ExpectedAssetName("windows", "amd64"); got != "easydav-windows-amd64.exe" {
		t.Fatalf("unexpected windows asset: %q", got)
	}

	validHash := strings.Repeat("a", 64)
	content := fmt.Sprintf("%s  easydav-linux-amd64\n%s  easydav-windows-amd64.exe\n", validHash, strings.Repeat("b", 64))
	got, err := ParseChecksum(content, "easydav-linux-amd64")
	if err != nil || got != validHash {
		t.Fatalf("ParseChecksum failed: got=%q err=%v", got, err)
	}
	if _, err := ParseChecksum(content, "missing-file"); err == nil {
		t.Fatal("expected error for missing file checksum")
	}
}

func TestCheckAndApplyUpdateLinuxAndWindows(t *testing.T) {
	for _, tc := range []struct {
		goos, goarch string
	}{
		{"linux", "amd64"},
		{"windows", "amd64"},
	} {
		t.Run(tc.goos, func(t *testing.T) {
			assetName := ExpectedAssetName(tc.goos, tc.goarch)
			newPayload := []byte("new-easydav-binary-v1.2.0-" + tc.goos)
			sum := sha256.Sum256(newPayload)
			sumHex := hex.EncodeToString(sum[:])

			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/test/easydav/releases/latest":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"tag_name":     "v1.2.0",
						"html_url":     "https://github.com/test/easydav/releases/tag/v1.2.0",
						"body":         "Added auto-updater",
						"published_at": "2026-12-16T22:00:00Z",
						"assets": []map[string]any{
							{
								"name":                 assetName,
								"size":                 len(newPayload),
								"browser_download_url": srv.URL + "/dl/" + assetName,
							},
							{
								"name":                 "checksums.txt",
								"size":                 128,
								"browser_download_url": srv.URL + "/dl/checksums.txt",
							},
						},
					})
				case "/dl/checksums.txt":
					_, _ = fmt.Fprintf(w, "%s  %s\n", sumHex, assetName)
				case "/dl/" + assetName:
					_, _ = w.Write(newPayload)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			dir := t.TempDir()
			exePath := filepath.Join(dir, assetName)
			if err := os.WriteFile(exePath, []byte("old-binary-v1.1.0"), 0o755); err != nil {
				t.Fatal(err)
			}

			mgr := NewManagerForTest("1.1.0", "test/easydav", srv.URL, tc.goos, tc.goarch, exePath, srv.Client())
			st, err := mgr.Check(context.Background())
			if err != nil {
				t.Fatalf("Check: %v", err)
			}
			if !st.UpdateAvailable || st.LatestVersion != "1.2.0" {
				t.Fatalf("expected update v1.2.0 available, got %+v", st)
			}

			res, err := mgr.Apply(context.Background())
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if !res.Updated || res.ToVersion != "1.2.0" {
				t.Fatalf("unexpected apply result: %+v", res)
			}

			gotBytes, err := os.ReadFile(exePath)
			if err != nil {
				t.Fatal(err)
			}
			if string(gotBytes) != string(newPayload) {
				t.Fatalf("binary was not replaced: got %q", string(gotBytes))
			}

			if tc.goos == "windows" {
				oldBytes, err := os.ReadFile(exePath + ".old")
				if err != nil || string(oldBytes) != "old-binary-v1.1.0" {
					t.Fatalf("expected .old backup on windows, err=%v content=%q", err, string(oldBytes))
				}
			}
		})
	}
}

func TestApplyRejectsTamperedChecksum(t *testing.T) {
	assetName := ExpectedAssetName("linux", "amd64")
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/test/easydav/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v2.0.0",
				"assets": []map[string]any{
					{"name": assetName, "browser_download_url": srv.URL + "/dl/" + assetName},
					{"name": "checksums.txt", "browser_download_url": srv.URL + "/dl/checksums.txt"},
				},
			})
		case "/dl/checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", strings.Repeat("0", 64), assetName)
		case "/dl/" + assetName:
			_, _ = w.Write([]byte("tampered-binary"))
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	exePath := filepath.Join(dir, assetName)
	if err := os.WriteFile(exePath, []byte("original-good-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := NewManagerForTest("1.1.0", "test/easydav", srv.URL, "linux", "amd64", exePath, srv.Client())
	if _, err := mgr.Apply(context.Background()); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got %v", err)
	}

	// Verify original binary was NOT touched.
	got, _ := os.ReadFile(exePath)
	if string(got) != "original-good-binary" {
		t.Fatalf("original binary was unexpectedly modified: %q", string(got))
	}
}
