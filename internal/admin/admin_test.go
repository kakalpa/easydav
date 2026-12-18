package admin_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"easydav/internal/admin"
	"easydav/internal/config"
	"easydav/internal/davserver"
	"easydav/internal/service"
	"easydav/internal/ui"
	"easydav/internal/updater"
)

func setupAdminTest(t *testing.T) (*httptest.Server, *davserver.Manager, string) {
	t.Helper()
	dir := t.TempDir()
	sharedDir := filepath.Join(dir, "shared")
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freePort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	cfg := config.Default()
	cfg.SharedDir = sharedDir
	cfg.Host = "127.0.0.1"
	cfg.Port = freePort

	assets, err := ui.Assets()
	if err != nil {
		t.Fatal(err)
	}
	mgr := davserver.NewManager(assets)
	t.Cleanup(func() { _ = mgr.Stop() })

	srv := admin.NewServer(cfg, filepath.Join(dir, "config.json"), mgr, assets, "1.0.0-test")
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts, mgr, sharedDir
}

func doJSON(t *testing.T, method, url string, body any) (*http.Response, map[string]any) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func TestAdminUIAndSecurityHeaders(t *testing.T) {
	ts, _, _ := setupAdminTest(t)

	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for /, got %d", resp.StatusCode)
	}
	if resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("expected X-Frame-Options DENY, got %q", resp.Header.Get("X-Frame-Options"))
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options nosniff")
	}
	html, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(html), "EasyDAV") {
		t.Fatal("expected EasyDAV title in index.html")
	}
}

func TestAdminServerLifecycleAndSimpleAuth(t *testing.T) {
	ts, mgr, _ := setupAdminTest(t)

	// Start server
	resp, data := doJSON(t, http.MethodPost, ts.URL+"/api/server/start", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("start failed: %d %+v", resp.StatusCode, data)
	}
	if !mgr.IsRunning() {
		t.Fatal("expected manager to be running")
	}

	// Enable password protection via Simple Auth endpoint
	resp, data = doJSON(t, http.MethodPost, ts.URL+"/api/simple-auth", map[string]any{
		"auth_enabled": true,
		"read_only":    true,
		"username":     "demo",
		"password":     "s3cr3t!",
		"apply_now":    true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("simple-auth failed: %d %+v", resp.StatusCode, data)
	}
	cfgMap := data["config"].(map[string]any)
	if cfgMap["auth_enabled"] != true || cfgMap["read_only"] != true {
		t.Fatalf("unexpected config after simple-auth: %+v", cfgMap)
	}

	// Restart server
	resp, _ = doJSON(t, http.MethodPost, ts.URL+"/api/server/restart", nil)
	if resp.StatusCode != http.StatusOK || !mgr.IsRunning() {
		t.Fatal("expected restart to succeed")
	}

	// Stop server
	resp, _ = doJSON(t, http.MethodPost, ts.URL+"/api/server/stop", nil)
	if resp.StatusCode != http.StatusOK || mgr.IsRunning() {
		t.Fatal("expected server to stop")
	}
}

func TestAdminUserManagementAndValidation(t *testing.T) {
	ts, _, _ := setupAdminTest(t)

	// Reject invalid username containing colon
	resp, _ := doJSON(t, http.MethodPost, ts.URL+"/api/users", map[string]any{
		"username": "bad:user",
		"password": "pw",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for username with colon, got %d", resp.StatusCode)
	}

	// Create user
	resp, data := doJSON(t, http.MethodPost, ts.URL+"/api/users", map[string]any{
		"username":  "alice",
		"password":  "pass1234",
		"read_only": false,
		"sub_path":  "/docs",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create user failed: %d %+v", resp.StatusCode, data)
	}

	// Update user without providing password (keeps existing hash)
	resp, data = doJSON(t, http.MethodPost, ts.URL+"/api/users", map[string]any{
		"username":  "alice",
		"password":  "",
		"read_only": true,
		"sub_path":  "/photos",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update user failed: %d %+v", resp.StatusCode, data)
	}

	// Delete user
	resp, _ = doJSON(t, http.MethodDelete, ts.URL+"/api/users/alice", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete user failed: %d", resp.StatusCode)
	}

	// Delete missing user -> 404
	resp, _ = doJSON(t, http.MethodDelete, ts.URL+"/api/users/alice", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 deleting missing user, got %d", resp.StatusCode)
	}
}

func TestAdminFileOperationsAndFSBrowse(t *testing.T) {
	ts, _, sharedDir := setupAdminTest(t)

	// Browse local folder picker
	resp, data := doJSON(t, http.MethodGet, ts.URL+"/api/fs/browse?path="+sharedDir, nil)
	if resp.StatusCode != http.StatusOK || data["path"] != sharedDir {
		t.Fatalf("fs/browse failed: %d %+v", resp.StatusCode, data)
	}

	// Create folder in shared files
	resp, _ = doJSON(t, http.MethodPost, ts.URL+"/api/files/mkdir", map[string]any{
		"path": "/",
		"name": "reports",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("files/mkdir failed: %d", resp.StatusCode)
	}

	// Multipart upload
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "q1.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("quarterly numbers"))
	_ = mw.Close()

	upReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/files/upload?path=/reports", &buf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upResp, err := http.DefaultClient.Do(upReq)
	if err != nil || upResp.StatusCode != http.StatusOK {
		t.Fatalf("files/upload failed: err=%v resp=%v", err, upResp)
	}
	upResp.Body.Close()

	// List files
	resp, listData := doJSON(t, http.MethodGet, ts.URL+"/api/files/list?path=/reports", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("files/list failed: %d", resp.StatusCode)
	}
	entries := listData["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("expected 1 uploaded file, got %d", len(entries))
	}

	// Download file
	dlResp, err := http.Get(ts.URL + "/api/files/download?path=/reports/q1.txt&dl=1")
	if err != nil || dlResp.StatusCode != http.StatusOK {
		t.Fatalf("files/download failed: err=%v", err)
	}
	dlBody, _ := io.ReadAll(dlResp.Body)
	dlResp.Body.Close()
	if string(dlBody) != "quarterly numbers" {
		t.Fatalf("unexpected downloaded content: %q", string(dlBody))
	}

	// Rename file
	resp, _ = doJSON(t, http.MethodPost, ts.URL+"/api/files/rename", map[string]any{
		"path":     "/reports/q1.txt",
		"new_name": "q1-final.txt",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("files/rename failed: %d", resp.StatusCode)
	}

	// Delete file
	resp, _ = doJSON(t, http.MethodPost, ts.URL+"/api/files/delete", map[string]any{
		"path": "/reports/q1-final.txt",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("files/delete failed: %d", resp.StatusCode)
	}

	// Raw streaming PUT upload (zero multipart overhead, supports nested folder paths)
	rawReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/files/raw?path=/reports&name=4k/clip.bin", bytes.NewReader(bytes.Repeat([]byte("V"), 256*1024)))
	rawResp, err := http.DefaultClient.Do(rawReq)
	if err != nil || rawResp.StatusCode != http.StatusOK {
		t.Fatalf("files/raw PUT failed: err=%v status=%v", err, rawResp)
	}
	rawResp.Body.Close()
	if st, err := os.Stat(filepath.Join(sharedDir, "reports", "4k", "clip.bin")); err != nil || st.Size() != 256*1024 {
		t.Fatalf("expected 256KB uploaded file, err=%v st=%v", err, st)
	}
}

func TestAdminTLSGenerateAndConfigExportImport(t *testing.T) {
	ts, _, _ := setupAdminTest(t)

	// Generate TLS cert
	resp, data := doJSON(t, http.MethodPost, ts.URL+"/api/tls/generate", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tls/generate failed: %d %+v", resp.StatusCode, data)
	}
	certFile := data["cert_file"].(string)
	keyFile := data["key_file"].(string)
	if _, err := os.Stat(certFile); err != nil {
		t.Fatalf("cert file missing: %v", err)
	}
	if _, err := os.Stat(keyFile); err != nil {
		t.Fatalf("key file missing: %v", err)
	}

	// Export config
	expResp, err := http.Get(ts.URL + "/api/config/export")
	if err != nil || expResp.StatusCode != http.StatusOK {
		t.Fatalf("config/export failed: err=%v", err)
	}
	expBytes, _ := io.ReadAll(expResp.Body)
	expResp.Body.Close()

	// Import config
	impReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/config/import", bytes.NewReader(expBytes))
	impReq.Header.Set("Content-Type", "application/json")
	impResp, err := http.DefaultClient.Do(impReq)
	if err != nil || impResp.StatusCode != http.StatusOK {
		t.Fatalf("config/import failed: err=%v status=%v", err, impResp)
	}
	impResp.Body.Close()

	// Update config with invalid port -> 400
	resp, _ = doJSON(t, http.MethodPut, ts.URL+"/api/config", map[string]any{"port": 99999})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid port, got %d", resp.StatusCode)
	}

	// Logs GET & DELETE
	resp, _ = doJSON(t, http.MethodGet, ts.URL+"/api/logs", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/logs failed: %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, http.MethodDelete, ts.URL+"/api/logs", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/logs failed: %d", resp.StatusCode)
	}
}

type noopRunner struct{}

func (noopRunner) Run(_ context.Context, _ string, _ ...string) (string, error) { return "", nil }
func (noopRunner) LookPath(_ string) (string, error)                             { return "", os.ErrNotExist }

func TestAdminServiceEndpoints(t *testing.T) {
	dir := t.TempDir()
	sharedDir := filepath.Join(dir, "shared")
	_ = os.MkdirAll(sharedDir, 0o755)
	cfg := config.Default()
	cfg.SharedDir = sharedDir
	assets, err := ui.Assets()
	if err != nil {
		t.Fatal(err)
	}
	mgr := davserver.NewManager(assets)
	srv := admin.NewServer(cfg, filepath.Join(dir, "config.json"), mgr, assets, "1.0.0-test")
	// Inject isolated fake home + noopRunner so tests never touch host OS services.
	svcMgr := service.NewManagerWithDeps("linux", t.TempDir(), noopRunner{})
	srv.SetServiceManager(svcMgr, 8080)

	ts := httptest.NewServer(srv)
	defer ts.Close()

	resp, data := doJSON(t, http.MethodGet, ts.URL+"/api/service/status", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/service/status failed: %d", resp.StatusCode)
	}
	svcMap := data["service"].(map[string]any)
	if svcMap["installed"] != false {
		t.Fatalf("expected installed=false initially, got %+v", svcMap)
	}

	resp, data = doJSON(t, http.MethodPost, ts.URL+"/api/service/install", map[string]any{"start_now": false})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/service/install failed: %d %+v", resp.StatusCode, data)
	}
	svcMap = data["service"].(map[string]any)
	if svcMap["installed"] != true {
		t.Fatalf("expected installed=true after install, got %+v", svcMap)
	}
	cfgMap := data["config"].(map[string]any)
	if cfgMap["auto_start"] != true {
		t.Fatalf("expected auto_start=true after service install, got %+v", cfgMap)
	}

	resp, data = doJSON(t, http.MethodPost, ts.URL+"/api/service/uninstall", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/service/uninstall failed: %d %+v", resp.StatusCode, data)
	}
	svcMap = data["service"].(map[string]any)
	if svcMap["installed"] != false {
		t.Fatalf("expected installed=false after uninstall, got %+v", svcMap)
	}
}

func TestAdminUpdateEndpoints(t *testing.T) {
	dir := t.TempDir()
	sharedDir := filepath.Join(dir, "shared")
	_ = os.MkdirAll(sharedDir, 0o755)
	cfg := config.Default()
	cfg.SharedDir = sharedDir
	assets, err := ui.Assets()
	if err != nil {
		t.Fatal(err)
	}

	assetName := updater.ExpectedAssetName("linux", "amd64")
	payload := []byte("updated-v1.2.0-bytes")
	sum := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])

	var ghSrv *httptest.Server
	ghSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/test/easydav/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1.2.0",
				"html_url": "https://github.com/test/easydav/releases/tag/v1.2.0",
				"assets": []map[string]any{
					{"name": assetName, "size": len(payload), "browser_download_url": ghSrv.URL + "/dl/" + assetName},
					{"name": "checksums.txt", "browser_download_url": ghSrv.URL + "/dl/checksums.txt"},
				},
			})
		case "/dl/checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", sumHex, assetName)
		case "/dl/" + assetName:
			_, _ = w.Write(payload)
		}
	}))
	defer ghSrv.Close()

	exePath := filepath.Join(dir, assetName)
	_ = os.WriteFile(exePath, []byte("old-v1.1.0"), 0o755)

	mgr := davserver.NewManager(assets)
	srv := admin.NewServer(cfg, filepath.Join(dir, "config.json"), mgr, assets, "1.1.0")
	var restarted atomic.Bool
	updMgr := updater.NewManagerForTest("1.1.0", "test/easydav", ghSrv.URL, "linux", "amd64", exePath, ghSrv.Client())
	srv.SetUpdater(updMgr, func() { restarted.Store(true) })

	ts := httptest.NewServer(srv)
	defer ts.Close()

	resp, data := doJSON(t, http.MethodPost, ts.URL+"/api/update/check", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/update/check failed: %d %+v", resp.StatusCode, data)
	}
	updMap := data["update"].(map[string]any)
	if updMap["update_available"] != true || updMap["latest_version"] != "1.2.0" {
		t.Fatalf("expected v1.2.0 available, got %+v", updMap)
	}

	resp, data = doJSON(t, http.MethodPost, ts.URL+"/api/update/apply", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/update/apply failed: %d %+v", resp.StatusCode, data)
	}
	if data["restarting"] != true {
		t.Fatalf("expected restarting=true, got %+v", data)
	}
	time.Sleep(600 * time.Millisecond)
	if !restarted.Load() {
		t.Fatal("expected restart hook to be invoked after update")
	}
	got, _ := os.ReadFile(exePath)
	if string(got) != string(payload) {
		t.Fatalf("expected updated binary bytes, got %q", string(got))
	}
}

func TestAdminSecurityGuardsAndCADownload(t *testing.T) {
	ts, _, _ := setupAdminTest(t)

	// 1. Cross-origin CSRF POST rejected with 403
	csrfReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/server/start", nil)
	csrfReq.Header.Set("Origin", "https://evil.example")
	csrfResp, err := http.DefaultClient.Do(csrfReq)
	if err != nil || csrfResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST, got err=%v status=%v", err, csrfResp)
	}
	csrfResp.Body.Close()

	// 2. Non-localhost Host header (DNS rebinding) rejected with 403
	rebindReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/status", nil)
	rebindReq.Host = "attacker.example:8080"
	rebindResp, err := http.DefaultClient.Do(rebindReq)
	if err != nil || rebindResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-localhost Host header, got err=%v status=%v", err, rebindResp)
	}
	rebindResp.Body.Close()

	// 3. Invalid IP allowlist CIDR rejected with 400
	resp, _ := doJSON(t, http.MethodPut, ts.URL+"/api/config", map[string]any{
		"ip_allowlist": []string{"999.999.999.999"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid IP allowlist, got %d", resp.StatusCode)
	}

	// 4. Generate Local Root CA + download /api/tls/ca.crt
	resp, _ = doJSON(t, http.MethodPost, ts.URL+"/api/tls/generate", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/tls/generate failed: %d", resp.StatusCode)
	}
	caResp, err := http.Get(ts.URL + "/api/tls/ca.crt")
	if err != nil || caResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/tls/ca.crt failed: err=%v status=%v", err, caResp)
	}
	caData, _ := io.ReadAll(caResp.Body)
	caResp.Body.Close()
	if !strings.Contains(string(caData), "BEGIN CERTIFICATE") {
		t.Fatal("expected PEM certificate from /api/tls/ca.crt")
	}
}

func TestAdminRemoteHeadlessAccessAndUIAuth(t *testing.T) {
	dir := t.TempDir()
	sharedDir := filepath.Join(dir, "shared")
	_ = os.MkdirAll(sharedDir, 0o755)
	cfg := config.Default()
	cfg.SharedDir = sharedDir
	assets, err := ui.Assets()
	if err != nil {
		t.Fatal(err)
	}
	mgr := davserver.NewManager(assets)
	srv := admin.NewServer(cfg, filepath.Join(dir, "config.json"), mgr, assets, "1.5.0-test")
	if err := srv.SetUIAccess("0.0.0.0", "media", "panel-secret"); err != nil {
		t.Fatal(err)
	}

	// Unauthenticated request -> 401
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://192.168.1.200:8090/api/status", nil)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without UI auth, got %d", rec.Code)
	}

	// Authenticated remote LAN host -> 200
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://192.168.1.200:8090/api/status", nil)
	req.SetBasicAuth("media", "panel-secret")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid UI auth on LAN host, got %d", rec.Code)
	}

	// Cross-origin CSRF still rejected -> 403
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "http://192.168.1.200:8090/api/server/stop", nil)
	req.Header.Set("Origin", "https://evil.example")
	req.SetBasicAuth("media", "panel-secret")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST in remote mode, got %d", rec.Code)
	}

	// Same-origin LAN POST -> 200
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "http://192.168.1.200:8090/api/server/stop", nil)
	req.Header.Set("Origin", "http://192.168.1.200:8090")
	req.SetBasicAuth("media", "panel-secret")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for same-origin LAN POST, got %d", rec.Code)
	}
}
