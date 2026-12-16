package security

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestIPFilterAllowlistDenylistAndValidation(t *testing.T) {
	if err := ValidateRules([]string{"192.168.1.0/24", "127.0.0.1", "::1"}); err != nil {
		t.Fatalf("expected valid rules, got %v", err)
	}
	if err := ValidateRules([]string{"not-an-ip"}); err == nil {
		t.Fatal("expected invalid IP error")
	}

	f, err := NewIPFilter(
		[]string{"192.168.1.0/24", "127.0.0.1"},
		[]string{"192.168.1.50"},
	)
	if err != nil {
		t.Fatalf("NewIPFilter: %v", err)
	}

	if ok, _ := f.Allowed("192.168.1.25:54321"); !ok {
		t.Fatal("expected 192.168.1.25 to be allowed")
	}
	if ok, _ := f.Allowed("127.0.0.1"); !ok {
		t.Fatal("expected 127.0.0.1 to be allowed")
	}
	if ok, _ := f.Allowed("192.168.1.50"); ok {
		t.Fatal("denylist should override allowlist for 192.168.1.50")
	}
	if ok, _ := f.Allowed("8.8.8.8"); ok {
		t.Fatal("expected 8.8.8.8 to be blocked by allowlist")
	}
}

func TestDirUsageBytesAndByteLimiter(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "a.bin"), make([]byte, 1024), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "sub", "b.bin"), make([]byte, 2048), 0o644)

	got := DirUsageBytes(dir, dir) // duplicate path should not double-count
	if got != 3072 {
		t.Fatalf("expected 3072 bytes, got %d", got)
	}

	// Verify throttled reader transfers all bytes intact and respects context.
	lim := NewByteLimiter(2048) // 2 MB/s (fast enough for instant test)
	payload := bytes.Repeat([]byte("x"), 64*1024)
	tr := NewThrottledReadCloser(context.Background(), io.NopCloser(bytes.NewReader(payload)), lim)
	out, err := io.ReadAll(tr)
	if err != nil {
		t.Fatalf("throttled read: %v", err)
	}
	if len(out) != len(payload) {
		t.Fatalf("expected %d bytes, got %d", len(payload), len(out))
	}

	// Context cancellation should abort wait promptly.
	slow := NewByteLimiter(1) // 1 KB/s
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_ = slow.Wait(ctx, 32*1024) // consume initial burst
	if err := slow.Wait(ctx, 16*1024); err == nil {
		t.Fatal("expected context deadline exceeded from slow limiter")
	}
}
