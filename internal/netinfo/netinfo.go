package netinfo

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// InterfaceInfo describes an available local IPv4 address.
type InterfaceInfo struct {
	Name       string `json:"name"`
	IP         string `json:"ip"`
	IsLoopback bool   `json:"is_loopback"`
	Preferred  bool   `json:"preferred"`
}

// Shortcut represents a quick-access folder location for the cross-platform folder picker.
type Shortcut struct {
	Label string `json:"label"`
	Path  string `json:"path"`
	Kind  string `json:"kind"`
}

// ListLocalIPs discovers local IPv4 network interfaces and marks the best LAN IP as preferred.
func ListLocalIPs() []InterfaceInfo {
	var result []InterfaceInfo

	preferredIP := detectOutboundIP()

	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, addr := range addrs {
				var ip net.IP
				switch v := addr.(type) {
				case *net.IPNet:
					ip = v.IP
				case *net.IPAddr:
					ip = v.IP
				}
				if ip == nil {
					continue
				}
				ip4 := ip.To4()
				if ip4 == nil {
					continue
				}
				ipStr := ip4.String()
				isLoop := ip4.IsLoopback()
				result = append(result, InterfaceInfo{
					Name:       iface.Name,
					IP:         ipStr,
					IsLoopback: isLoop,
					Preferred:  !isLoop && ipStr == preferredIP,
				})
			}
		}
	}

	// If no interface matched outbound IP, pick the first private non-docker/virtual LAN IP.
	hasPreferred := false
	for _, item := range result {
		if item.Preferred {
			hasPreferred = true
			break
		}
	}
	if !hasPreferred {
		bestIdx := -1
		bestScore := -1
		for i, item := range result {
			if item.IsLoopback {
				continue
			}
			score := scoreInterface(item.Name, item.IP)
			if score > bestScore {
				bestScore = score
				bestIdx = i
			}
		}
		if bestIdx >= 0 {
			result[bestIdx].Preferred = true
		}
	}

	sort.SliceStable(result, func(i, j int) bool {
		if result[i].Preferred != result[j].Preferred {
			return result[i].Preferred
		}
		if result[i].IsLoopback != result[j].IsLoopback {
			return !result[i].IsLoopback
		}
		return result[i].IP < result[j].IP
	})

	return result
}

func scoreInterface(name, ip string) int {
	lower := strings.ToLower(name)
	score := 50
	if strings.HasPrefix(ip, "192.168.") || strings.HasPrefix(ip, "10.") || strings.HasPrefix(ip, "172.") {
		score += 30
	}
	if strings.HasPrefix(lower, "en") || strings.HasPrefix(lower, "eth") ||
		strings.HasPrefix(lower, "wlan") || strings.HasPrefix(lower, "wl") ||
		strings.Contains(lower, "wi-fi") || strings.Contains(lower, "ethernet") {
		score += 20
	}
	if strings.Contains(lower, "docker") || strings.Contains(lower, "veth") ||
		strings.Contains(lower, "br-") || strings.Contains(lower, "virbr") ||
		strings.Contains(lower, "vbox") || strings.Contains(lower, "vmnet") {
		score -= 40
	}
	return score
}

func detectOutboundIP() string {
	// UDP dial does not send packets; it simply queries the OS routing table.
	conn, err := net.Dial("udp4", "1.1.1.1:80")
	if err != nil {
		return ""
	}
	defer conn.Close()
	if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok && addr.IP != nil {
		if ip4 := addr.IP.To4(); ip4 != nil && !ip4.IsLoopback() {
			return ip4.String()
		}
	}
	return ""
}

// PreferredLANIP returns the best local network IP, falling back to 127.0.0.1.
func PreferredLANIP() string {
	for _, info := range ListLocalIPs() {
		if info.Preferred {
			return info.IP
		}
	}
	for _, info := range ListLocalIPs() {
		if !info.IsLoopback {
			return info.IP
		}
	}
	return "127.0.0.1"
}

// OpenBrowser opens a URL in the user's default browser on Linux, macOS, or Windows.
func OpenBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}

// FolderShortcuts returns beginner-friendly quick locations (Home, Desktop, Documents, Downloads, and Drives on Windows).
func FolderShortcuts() []Shortcut {
	var shortcuts []Shortcut
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		shortcuts = append(shortcuts, Shortcut{Label: "Home", Path: home, Kind: "home"})
		for _, name := range []string{"Desktop", "Documents", "Downloads", "Pictures", "Music", "Videos"} {
			p := filepath.Join(home, name)
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				shortcuts = append(shortcuts, Shortcut{Label: name, Path: p, Kind: "folder"})
			}
		}
	}

	if runtime.GOOS == "windows" {
		for letter := 'A'; letter <= 'Z'; letter++ {
			drive := fmt.Sprintf("%c:\\", letter)
			if _, err := os.Stat(drive); err == nil {
				shortcuts = append(shortcuts, Shortcut{
					Label: fmt.Sprintf("Drive (%c:)", letter),
					Path:  drive,
					Kind:  "drive",
				})
			}
		}
	} else {
		shortcuts = append(shortcuts, Shortcut{Label: "Root (/)", Path: "/", Kind: "drive"})
	}
	return shortcuts
}

// FindAvailableListener tries to bind host:preferredPort and falls back to an OS-assigned port if busy.
func FindAvailableListener(host string, preferredPort int) (net.Listener, int, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", host, preferredPort))
	if err == nil {
		return ln, preferredPort, nil
	}
	ln, err = net.Listen("tcp", fmt.Sprintf("%s:0", host))
	if err != nil {
		return nil, 0, err
	}
	addr := ln.Addr().(*net.TCPAddr)
	return ln, addr.Port, nil
}
