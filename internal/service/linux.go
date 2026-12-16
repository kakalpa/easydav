package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"easydav/internal/ui"
)

const linuxServiceName = "easydav.service"

func (m *Manager) linuxUnitPath() string {
	return filepath.Join(m.homeDir, ".config", "systemd", "user", linuxServiceName)
}

func (m *Manager) linuxAutostartPath() string {
	return filepath.Join(m.homeDir, ".config", "autostart", "easydav.desktop")
}

func quoteSystemdArg(arg string) string {
	escaped := strings.ReplaceAll(arg, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

// RenderSystemdUnit returns the systemd --user unit file contents for EasyDAV.
func RenderSystemdUnit(opts Options) string {
	parts := make([]string, 0, 1+len(ServiceArgs(opts)))
	parts = append(parts, quoteSystemdArg(opts.ExecPath))
	for _, a := range ServiceArgs(opts) {
		parts = append(parts, quoteSystemdArg(a))
	}
	execStart := strings.Join(parts, " ")
	workDir := filepath.Dir(opts.ExecPath)

	return fmt.Sprintf(`[Unit]
Description=EasyDAV Cross-Platform WebDAV Server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=%s
ExecStart=%s
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
`, workDir, execStart)
}

// RenderXDGDesktopEntry renders a fallback XDG autostart desktop entry for non-systemd Linux desktops.
func RenderXDGDesktopEntry(opts Options) string {
	parts := []string{quoteSystemdArg(opts.ExecPath)}
	for _, a := range ServiceArgs(opts) {
		parts = append(parts, quoteSystemdArg(a))
	}
	return fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=EasyDAV
Comment=Cross-Platform WebDAV Server
Icon=easydav
Exec=%s
Terminal=false
X-GNOME-Autostart-enabled=true
`, strings.Join(parts, " "))
}

func (m *Manager) installLinuxIcon() {
	assets, err := ui.Assets()
	if err != nil {
		return
	}
	data, err := fs.ReadFile(assets, "icon-256.png")
	if err != nil || len(data) == 0 {
		return
	}
	iconPath := filepath.Join(m.homeDir, ".local", "share", "icons", "hicolor", "256x256", "apps", "easydav.png")
	if err := os.MkdirAll(filepath.Dir(iconPath), 0o755); err == nil {
		_ = os.WriteFile(iconPath, data, 0o644)
	}
}

func (m *Manager) hasSystemdUser(ctx context.Context) bool {
	if _, err := m.runner.LookPath("systemctl"); err != nil {
		return false
	}
	// Verify systemd --user daemon is reachable in this session.
	out, err := m.runner.Run(ctx, "systemctl", "--user", "show-environment")
	if err != nil && strings.Contains(strings.ToLower(out), "failed to connect") {
		return false
	}
	return err == nil
}

func (m *Manager) statusLinux(ctx context.Context) Status {
	unitPath := m.linuxUnitPath()
	autostartPath := m.linuxAutostartPath()

	if m.hasSystemdUser(ctx) {
		st := Status{
			Supported:   true,
			Backend:     "systemd --user",
			ServiceName: linuxServiceName,
			ConfigFile:  unitPath,
		}
		if data, err := os.ReadFile(unitPath); err == nil {
			st.Installed = true
			st.ExecPath = extractExecPathFromUnit(string(data))
		}
		if st.Installed {
			activeOut, err := m.runner.Run(ctx, "systemctl", "--user", "is-active", linuxServiceName)
			if err == nil && strings.TrimSpace(activeOut) == "active" {
				st.Running = true
				st.Detail = "Service is installed and running in the background."
			} else {
				st.Detail = "Service is installed and enabled to start at login."
			}
		} else {
			st.Detail = "Not installed. Install to start EasyDAV automatically at login."
		}
		return st
	}

	// Fallback: XDG Autostart desktop file when systemd --user is unavailable (e.g. non-systemd distro or container).
	st := Status{
		Supported:   true,
		Backend:     "XDG Autostart (~/.config/autostart)",
		ServiceName: "easydav.desktop",
		ConfigFile:  autostartPath,
	}
	if _, err := os.Stat(autostartPath); err == nil {
		st.Installed = true
		st.Detail = "Autostart entry is installed (systemd user session unavailable; will launch on desktop login)."
	} else {
		st.Detail = "Not installed (systemd user session unavailable; will use XDG desktop autostart)."
	}
	return st
}

func extractExecPathFromUnit(unit string) string {
	for _, line := range strings.Split(unit, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "ExecStart=") {
			val := strings.TrimPrefix(line, "ExecStart=")
			if strings.HasPrefix(val, `"`) {
				if end := strings.Index(val[1:], `"`); end >= 0 {
					return val[1 : 1+end]
				}
			}
			fields := strings.Fields(val)
			if len(fields) > 0 {
				return fields[0]
			}
		}
	}
	return ""
}

func (m *Manager) installLinux(ctx context.Context, opts Options) error {
	m.installLinuxIcon()
	if m.hasSystemdUser(ctx) {
		unitPath := m.linuxUnitPath()
		if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
			return fmt.Errorf("create systemd user dir: %w", err)
		}
		if err := os.WriteFile(unitPath, []byte(RenderSystemdUnit(opts)), 0o644); err != nil {
			return fmt.Errorf("write systemd unit: %w", err)
		}
		if out, err := m.runner.Run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
			return fmt.Errorf("systemctl daemon-reload failed: %s (%w)", out, err)
		}
		args := []string{"--user", "enable"}
		if opts.StartNow {
			args = append(args, "--now")
		}
		args = append(args, linuxServiceName)
		if out, err := m.runner.Run(ctx, "systemctl", args...); err != nil {
			return fmt.Errorf("systemctl enable failed: %s (%w)", out, err)
		}
		return nil
	}

	// Fallback to XDG autostart desktop entry.
	desktopPath := m.linuxAutostartPath()
	if err := os.MkdirAll(filepath.Dir(desktopPath), 0o755); err != nil {
		return fmt.Errorf("create autostart dir: %w", err)
	}
	if err := os.WriteFile(desktopPath, []byte(RenderXDGDesktopEntry(opts)), 0o644); err != nil {
		return fmt.Errorf("write autostart entry: %w", err)
	}
	return nil
}

func (m *Manager) uninstallLinux(ctx context.Context) error {
	if m.hasSystemdUser(ctx) {
		_, _ = m.runner.Run(ctx, "systemctl", "--user", "disable", "--now", linuxServiceName)
		if err := os.Remove(m.linuxUnitPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove unit file: %w", err)
		}
		_, _ = m.runner.Run(ctx, "systemctl", "--user", "daemon-reload")
	}
	_ = os.Remove(m.linuxAutostartPath())
	return nil
}

func (m *Manager) startLinux(ctx context.Context) error {
	if !m.hasSystemdUser(ctx) {
		return errors.New("systemd --user is not available in this session")
	}
	out, err := m.runner.Run(ctx, "systemctl", "--user", "start", linuxServiceName)
	if err != nil {
		return fmt.Errorf("systemctl start failed: %s (%w)", out, err)
	}
	return nil
}

func (m *Manager) stopLinux(ctx context.Context) error {
	if !m.hasSystemdUser(ctx) {
		return errors.New("systemd --user is not available in this session")
	}
	out, err := m.runner.Run(ctx, "systemctl", "--user", "stop", linuxServiceName)
	if err != nil {
		return fmt.Errorf("systemctl stop failed: %s (%w)", out, err)
	}
	return nil
}
