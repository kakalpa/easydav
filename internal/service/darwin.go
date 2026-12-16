package service

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const darwinServiceLabel = "io.easydav.agent"

func (m *Manager) darwinPlistPath() string {
	return filepath.Join(m.homeDir, "Library", "LaunchAgents", darwinServiceLabel+".plist")
}

func (m *Manager) darwinLogPath() string {
	return filepath.Join(m.homeDir, "Library", "Logs", "easydav.log")
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// RenderLaunchdPlist generates a macOS LaunchAgent property list for EasyDAV.
func RenderLaunchdPlist(opts Options, logPath string) string {
	var argLines strings.Builder
	argLines.WriteString("        <string>" + xmlEscape(opts.ExecPath) + "</string>\n")
	for _, a := range ServiceArgs(opts) {
		argLines.WriteString("        <string>" + xmlEscape(a) + "</string>\n")
	}

	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>%s</string>
    <key>ProgramArguments</key>
    <array>
%s    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <dict>
        <key>SuccessfulExit</key>
        <false/>
    </dict>
    <key>StandardOutPath</key>
    <string>%s</string>
    <key>StandardErrorPath</key>
    <string>%s</string>
</dict>
</plist>
`, darwinServiceLabel, argLines.String(), xmlEscape(logPath), xmlEscape(logPath))
}

func (m *Manager) darwinDomain() string {
	return fmt.Sprintf("gui/%d", os.Getuid())
}

func (m *Manager) statusDarwin(ctx context.Context) Status {
	plistPath := m.darwinPlistPath()
	st := Status{
		Supported:   true,
		Backend:     "macOS LaunchAgent (launchd)",
		ServiceName: darwinServiceLabel,
		ConfigFile:  plistPath,
	}
	if _, err := os.Stat(plistPath); err == nil {
		st.Installed = true
		out, err := m.runner.Run(ctx, "launchctl", "list", darwinServiceLabel)
		if err == nil && strings.Contains(out, `"PID"`) {
			st.Running = true
			st.Detail = "LaunchAgent is installed and running in the background."
		} else {
			st.Detail = "LaunchAgent is installed and configured to start at login."
		}
	} else {
		st.Detail = "Not installed. Install to start EasyDAV automatically at login."
	}
	return st
}

func (m *Manager) installDarwin(ctx context.Context, opts Options) error {
	plistPath := m.darwinPlistPath()
	logPath := m.darwinLogPath()

	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		return fmt.Errorf("create LaunchAgents dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return fmt.Errorf("create Logs dir: %w", err)
	}

	if err := os.WriteFile(plistPath, []byte(RenderLaunchdPlist(opts, logPath)), 0o644); err != nil {
		return fmt.Errorf("write LaunchAgent plist: %w", err)
	}

	if opts.StartNow {
		domain := m.darwinDomain()
		// Unload any previous version cleanly before bootstrapping.
		_, _ = m.runner.Run(ctx, "launchctl", "bootout", domain, plistPath)
		if out, err := m.runner.Run(ctx, "launchctl", "bootstrap", domain, plistPath); err != nil {
			// Fallback to legacy launchctl load if bootstrap fails on older macOS.
			if out2, err2 := m.runner.Run(ctx, "launchctl", "load", "-w", plistPath); err2 != nil {
				return fmt.Errorf("launchctl load failed: %s / %s (%w)", out, out2, err2)
			}
		}
	}
	return nil
}

func (m *Manager) uninstallDarwin(ctx context.Context) error {
	plistPath := m.darwinPlistPath()
	domain := m.darwinDomain()
	_, _ = m.runner.Run(ctx, "launchctl", "bootout", domain, plistPath)
	_, _ = m.runner.Run(ctx, "launchctl", "unload", "-w", plistPath)
	if err := os.Remove(plistPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove plist: %w", err)
	}
	return nil
}

func (m *Manager) startDarwin(ctx context.Context) error {
	plistPath := m.darwinPlistPath()
	domain := m.darwinDomain()
	if out, err := m.runner.Run(ctx, "launchctl", "bootstrap", domain, plistPath); err != nil {
		if out2, err2 := m.runner.Run(ctx, "launchctl", "load", "-w", plistPath); err2 != nil {
			return fmt.Errorf("launchctl start failed: %s / %s (%w)", out, out2, err2)
		}
	}
	return nil
}

func (m *Manager) stopDarwin(ctx context.Context) error {
	plistPath := m.darwinPlistPath()
	domain := m.darwinDomain()
	_, err := m.runner.Run(ctx, "launchctl", "bootout", domain, plistPath)
	if err != nil {
		_, err = m.runner.Run(ctx, "launchctl", "unload", plistPath)
	}
	return err
}
