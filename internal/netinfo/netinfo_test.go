package netinfo

import (
	"net"
	"testing"
)

func TestListLocalIPsAndPreferredLANIP(t *testing.T) {
	ips := ListLocalIPs()
	// At minimum on Linux/macOS/Windows loopback or an interface should exist, and PreferredLANIP never returns empty.
	pref := PreferredLANIP()
	if pref == "" {
		t.Fatal("PreferredLANIP returned empty string")
	}
	if net.ParseIP(pref) == nil {
		t.Fatalf("PreferredLANIP returned invalid IP: %q", pref)
	}
	for _, info := range ips {
		if net.ParseIP(info.IP) == nil {
			t.Fatalf("invalid IP in ListLocalIPs: %+v", info)
		}
	}
}

func TestFolderShortcuts(t *testing.T) {
	shortcuts := FolderShortcuts()
	if len(shortcuts) == 0 {
		t.Fatal("expected at least one folder shortcut")
	}
	for _, s := range shortcuts {
		if s.Label == "" || s.Path == "" {
			t.Fatalf("incomplete shortcut: %+v", s)
		}
	}
}

func TestFindAvailableListenerFallback(t *testing.T) {
	// Occupy a port first, then verify FindAvailableListener falls back cleanly to another port.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	busyPort := busy.Addr().(*net.TCPAddr).Port

	ln, actualPort, err := FindAvailableListener("127.0.0.1", busyPort)
	if err != nil {
		t.Fatalf("FindAvailableListener fallback failed: %v", err)
	}
	defer ln.Close()
	if actualPort == busyPort || actualPort <= 0 {
		t.Fatalf("expected fallback port different from busyPort %d, got %d", busyPort, actualPort)
	}
}
