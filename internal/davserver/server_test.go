package davserver_test

import (
	"bytes"
	"crypto/tls"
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
	"testing"
	"time"

	"easydav/internal/admin"
	"easydav/internal/config"
	"easydav/internal/davserver"
	"easydav/internal/ratelimit"
	"easydav/internal/sharelinks"
	"easydav/internal/tlsgen"
	"easydav/internal/trash"
	"easydav/internal/ui"
)

func getFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestWebDAVEndToEndAndWebBrowser(t *testing.T) {
	sharedDir := t.TempDir()
	assets, err := ui.Assets()
	if err != nil {
		t.Fatal(err)
	}

	port := getFreePort(t)
	cfg := config.Default()
	cfg.SharedDir = sharedDir
	cfg.Host = "127.0.0.1"
	cfg.Port = port
	cfg.Prefix = "/dav"
	cfg.AuthEnabled = false
	cfg.EnableWebBrowser = true

	mgr := davserver.NewManager(assets)
	if err := mgr.Start(cfg); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer mgr.Stop()

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{}

	// 1. OPTIONS check (Windows/macOS WebDAV headers)
	req, _ := http.NewRequest(http.MethodOptions, base+"/dav/", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("OPTIONS: %v", err)
	}
	resp.Body.Close()
	if resp.Header.Get("DAV") == "" || resp.Header.Get("MS-Author-Via") != "DAV" {
		t.Fatalf("missing DAV headers: DAV=%q MS-Author-Via=%q", resp.Header.Get("DAV"), resp.Header.Get("MS-Author-Via"))
	}

	// 2. MKCOL & PUT & GET via /dav
	req, _ = http.NewRequest("MKCOL", base+"/dav/notes", nil)
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("MKCOL failed: err=%v status=%v", err, resp)
	}
	resp.Body.Close()

	req, _ = http.NewRequest(http.MethodPut, base+"/dav/notes/test.txt", strings.NewReader("hello webdav"))
	resp, err = client.Do(req)
	if err != nil || (resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent) {
		t.Fatalf("PUT failed: err=%v status=%v", err, resp)
	}
	resp.Body.Close()

	resp, err = client.Get(base + "/dav/notes/test.txt")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET failed: err=%v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "hello webdav" {
		t.Fatalf("unexpected file content: %q", string(body))
	}

	// 3. PROPFIND on root "/" should ALSO speak WebDAV for beginner compatibility
	req, _ = http.NewRequest("PROPFIND", base+"/", nil)
	req.Header.Set("Depth", "1")
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusMultiStatus {
		t.Fatalf("root PROPFIND failed: err=%v status=%d", err, resp.StatusCode)
	}
	propBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(propBody), "notes") {
		t.Fatalf("PROPFIND response missing notes folder: %s", string(propBody))
	}

	// 4. Browser GET "/" should serve the Shared Web File Browser HTML
	req, _ = http.NewRequest(http.MethodGet, base+"/", nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("browser GET / failed: err=%v", err)
	}
	htmlBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(htmlBytes), "EasyDAV Shared Files") {
		t.Fatalf("expected shared web browser HTML")
	}

	// 5. Activity log should have recorded requests
	if len(mgr.Logs()) == 0 {
		t.Fatal("expected activity logs to be recorded")
	}
}

func TestAuthSubpathIsolationAndReadOnly(t *testing.T) {
	sharedDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(sharedDir, "alice"), 0o755)
	_ = os.MkdirAll(filepath.Join(sharedDir, "bob"), 0o755)
	_ = os.WriteFile(filepath.Join(sharedDir, "alice", "a.txt"), []byte("alice-data"), 0o644)
	_ = os.WriteFile(filepath.Join(sharedDir, "bob", "b.txt"), []byte("bob-data"), 0o644)
	_ = os.WriteFile(filepath.Join(sharedDir, "alice", ".hidden"), []byte("secret"), 0o644)

	assets, err := ui.Assets()
	if err != nil {
		t.Fatal(err)
	}
	hash, _ := config.HashPassword("pass123")

	port := getFreePort(t)
	cfg := config.Default()
	cfg.SharedDir = sharedDir
	cfg.Host = "127.0.0.1"
	cfg.Port = port
	cfg.AuthEnabled = true
	cfg.ShowHidden = false
	cfg.Users = []config.User{
		{Username: "alice", PasswordHash: hash, ReadOnly: true, SubPath: "/alice"},
	}

	mgr := davserver.NewManager(assets)
	if err := mgr.Start(cfg); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer mgr.Stop()

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{}

	// Unauthenticated request -> 401
	resp, err := client.Get(base + "/dav/a.txt")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got err=%v status=%v", err, resp)
	}
	resp.Body.Close()

	// Alice can read her own file
	req, _ := http.NewRequest(http.MethodGet, base+"/dav/a.txt", nil)
	req.SetBasicAuth("alice", "pass123")
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("alice GET a.txt failed: err=%v status=%v", err, resp)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "alice-data" {
		t.Fatalf("expected alice-data, got %q", string(b))
	}

	// Alice cannot read hidden dotfiles
	req, _ = http.NewRequest(http.MethodGet, base+"/dav/.hidden", nil)
	req.SetBasicAuth("alice", "pass123")
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for hidden file, got err=%v status=%d", err, resp.StatusCode)
	}
	resp.Body.Close()

	// Alice is read-only -> PUT must return 403
	req, _ = http.NewRequest(http.MethodPut, base+"/dav/new.txt", strings.NewReader("nope"))
	req.SetBasicAuth("alice", "pass123")
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for read-only PUT, got err=%v status=%d", err, resp.StatusCode)
	}
	resp.Body.Close()
}

func TestSelfSignedTLSAndAdminAPI(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")
	if err := tlsgen.GenerateSelfSigned(certPath, keyPath); err != nil {
		t.Fatalf("GenerateSelfSigned: %v", err)
	}

	assets, err := ui.Assets()
	if err != nil {
		t.Fatal(err)
	}

	port := getFreePort(t)
	cfg := config.Default()
	cfg.SharedDir = filepath.Join(dir, "shared")
	cfg.Host = "127.0.0.1"
	cfg.Port = port
	cfg.TLSEnabled = true
	cfg.TLSCertFile = certPath
	cfg.TLSKeyFile = keyPath

	mgr := davserver.NewManager(assets)
	if err := mgr.Start(cfg); err != nil {
		t.Fatalf("HTTPS Start: %v", err)
	}
	defer mgr.Stop()

	httpsClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
	req, _ := http.NewRequest(http.MethodOptions, fmt.Sprintf("https://127.0.0.1:%d/dav/", port), nil)
	resp, err := httpsClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTPS OPTIONS failed: err=%v status=%v", err, resp)
	}
	resp.Body.Close()

	// Verify Control Panel Admin API works cleanly
	adminSrv := admin.NewServer(cfg, filepath.Join(dir, "config.json"), mgr, assets, "1.0.0-test")
	ts := httptest.NewServer(adminSrv)
	defer ts.Close()

	resp, err = http.Get(ts.URL + "/api/status")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/status failed: err=%v", err)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode status json: %v", err)
	}
	resp.Body.Close()
	if payload["status"] == nil || payload["config"] == nil {
		t.Fatalf("missing status or config in /api/status response")
	}
}

func TestSharedBrowserAPICORSAndLogSubscription(t *testing.T) {
	sharedDir := t.TempDir()
	assets, err := ui.Assets()
	if err != nil {
		t.Fatal(err)
	}

	port := getFreePort(t)
	cfg := config.Default()
	cfg.SharedDir = sharedDir
	cfg.Host = "127.0.0.1"
	cfg.Port = port
	cfg.EnableWebBrowser = true
	cfg.EnableCORS = true

	mgr := davserver.NewManager(assets)
	if err := mgr.Start(cfg); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer mgr.Stop()

	logCh, unsub := mgr.SubscribeLogs()
	defer unsub()

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{}

	// CORS preflight
	preReq, _ := http.NewRequest(http.MethodOptions, base+"/dav/", nil)
	preReq.Header.Set("Access-Control-Request-Method", "PROPFIND")
	preResp, err := client.Do(preReq)
	if err != nil || preResp.StatusCode != http.StatusNoContent {
		t.Fatalf("CORS preflight failed: err=%v resp=%v", err, preResp)
	}
	if preResp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("expected CORS allow origin *, got %q", preResp.Header.Get("Access-Control-Allow-Origin"))
	}
	preResp.Body.Close()

	// Share API info
	resp, err := client.Get(base + "/_ui/api/info")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("_ui/api/info failed: err=%v", err)
	}
	resp.Body.Close()

	// Verify live log arrived on subscription channel
	select {
	case entry := <-logCh:
		if entry.Path != "/_ui/api/info" {
			t.Fatalf("unexpected log entry path: %q", entry.Path)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for live log entry")
	}

	// Share API mkdir -> upload -> list -> rename -> download -> delete
	resp, err = client.Post(base+"/_ui/api/mkdir", "application/json", strings.NewReader(`{"path":"/","name":"inbox"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("_ui/api/mkdir failed: err=%v", err)
	}
	resp.Body.Close()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "note.txt")
	_, _ = fw.Write([]byte("shared upload ok"))
	_ = mw.Close()

	upReq, _ := http.NewRequest(http.MethodPost, base+"/_ui/api/upload?path=/inbox", &buf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err = client.Do(upReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("_ui/api/upload failed: err=%v", err)
	}
	resp.Body.Close()

	resp, err = client.Post(base+"/_ui/api/rename", "application/json", strings.NewReader(`{"path":"/inbox/note.txt","new_name":"renamed.txt"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("_ui/api/rename failed: err=%v", err)
	}
	resp.Body.Close()

	resp, err = client.Get(base + "/_ui/api/download?path=/inbox/renamed.txt&dl=1")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("_ui/api/download failed: err=%v", err)
	}
	dl, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(dl) != "shared upload ok" {
		t.Fatalf("unexpected download body: %q", string(dl))
	}

	resp, err = client.Post(base+"/_ui/api/delete", "application/json", strings.NewReader(`{"path":"/inbox/renamed.txt"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("_ui/api/delete failed: err=%v", err)
	}
	resp.Body.Close()

	mgr.ClearLogs()
	if len(mgr.Logs()) != 0 {
		t.Fatalf("expected 0 logs after ClearLogs, got %d", len(mgr.Logs()))
	}
}

func TestMultiMountTrashShareLinksZIPAndRateLimit(t *testing.T) {
	root := t.TempDir()
	photosDir := filepath.Join(root, "photos")
	docsDir := filepath.Join(root, "docs")
	_ = os.MkdirAll(photosDir, 0o755)
	_ = os.MkdirAll(docsDir, 0o755)
	_ = os.WriteFile(filepath.Join(photosDir, "sunset.txt"), []byte("golden-hour"), 0o644)
	_ = os.WriteFile(filepath.Join(docsDir, "readme.txt"), []byte("read-only-doc"), 0o644)

	assets, err := ui.Assets()
	if err != nil {
		t.Fatal(err)
	}

	hash, _ := config.HashPassword("correctpw")
	port := getFreePort(t)
	cfg := config.Default()
	cfg.Host = "127.0.0.1"
	cfg.Port = port
	cfg.AuthEnabled = true
	cfg.TrashEnabled = true
	cfg.RateLimitEnabled = true
	cfg.RateLimitMaxAttempts = 2
	cfg.RateLimitWindowMin = 5
	cfg.Shares = []config.ShareMount{
		{Name: "Photos", Path: photosDir, ReadOnly: false},
		{Name: "Docs", Path: docsDir, ReadOnly: true},
	}
	cfg.Users = []config.User{
		{Username: "owner", PasswordHash: hash, ReadOnly: false, SubPath: "/"},
	}

	trashMgr := trash.NewManager(filepath.Join(root, "trash"))
	linkStore := sharelinks.NewStore(filepath.Join(root, "links.json"))
	limiter := ratelimit.New(true, 2, 5*time.Minute)

	mgr := davserver.NewManager(assets)
	mgr.SetExtras(trashMgr, linkStore, limiter)
	if err := mgr.Start(cfg); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer mgr.Stop()

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{}

	// 1. Multi-mount PROPFIND lists Photos & Docs
	req, _ := http.NewRequest("PROPFIND", base+"/dav/", nil)
	req.Header.Set("Depth", "1")
	req.SetBasicAuth("owner", "correctpw")
	resp, err := client.Do(req)
	if err != nil || resp.StatusCode != http.StatusMultiStatus {
		t.Fatalf("multi-mount PROPFIND failed: err=%v status=%v", err, resp)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Photos") || !strings.Contains(string(body), "Docs") {
		t.Fatalf("expected both Photos and Docs in PROPFIND, got: %s", string(body))
	}

	// 2. WebDAV DELETE moves file to Trash instead of permanent delete
	req, _ = http.NewRequest(http.MethodDelete, base+"/dav/Photos/sunset.txt", nil)
	req.SetBasicAuth("owner", "correctpw")
	resp, err = client.Do(req)
	if err != nil || (resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK) {
		t.Fatalf("WebDAV DELETE failed: err=%v status=%v", err, resp)
	}
	resp.Body.Close()
	trashed, _ := trashMgr.List()
	if len(trashed) != 1 || trashed[0].Name != "sunset.txt" {
		t.Fatalf("expected sunset.txt in Recycle Bin, got %+v", trashed)
	}
	if _, err := trashMgr.Restore(trashed[0].ID); err != nil {
		t.Fatalf("Restore from trash failed: %v", err)
	}

	// 3. Temporary Share Link works WITHOUT Basic Auth (including max_downloads=1 expiry)
	link, err := linkStore.Create(sharelinks.CreateOptions{
		Path:         "/Photos/sunset.txt",
		MaxDownloads: 1,
	})
	if err != nil {
		t.Fatalf("Create share link: %v", err)
	}
	resp, err = client.Get(base + "/s/" + link.Token + "?dl=1")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("share link download failed: err=%v status=%v", err, resp)
	}
	dlBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(dlBytes) != "golden-hour" {
		t.Fatalf("unexpected share link content: %q", string(dlBytes))
	}
	// Second download exceeds MaxDownloads=1 -> 410 Gone
	resp, err = client.Get(base + "/s/" + link.Token + "?dl=1")
	if err != nil || resp.StatusCode != http.StatusGone {
		t.Fatalf("expected 410 Gone after max downloads, got err=%v status=%v", err, resp)
	}
	resp.Body.Close()

	// 4. Folder share link ZIP download
	folderLink, err := linkStore.Create(sharelinks.CreateOptions{Path: "/Docs", IsDir: true})
	if err != nil {
		t.Fatal(err)
	}
	resp, err = client.Get(base + "/s/" + folderLink.Token + "?zip=1")
	if err != nil || resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("folder share ZIP failed: err=%v status=%v ct=%q", err, resp, resp.Header.Get("Content-Type"))
	}
	resp.Body.Close()

	// 5. Brute-force rate limiter blocks after 2 failed logins with HTTP 429
	badReq1, _ := http.NewRequest(http.MethodGet, base+"/dav/Docs/readme.txt", nil)
	badReq1.SetBasicAuth("owner", "wrong1")
	resp, _ = client.Do(badReq1)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on 1st failure, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	badReq2, _ := http.NewRequest(http.MethodGet, base+"/dav/Docs/readme.txt", nil)
	badReq2.SetBasicAuth("owner", "wrong2")
	resp, _ = client.Do(badReq2)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 Too Many Requests on 2nd failure, got %d", resp.StatusCode)
	}
	resp.Body.Close()
}
