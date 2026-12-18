package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Options configures how EasyDAV is registered as a background service.
type Options struct {
	ExecPath   string
	ConfigPath string
	UIHost     string
	UIPort     int
	StartNow   bool
}

// Status describes the current state of the EasyDAV background service.
type Status struct {
	Supported   bool   `json:"supported"`
	Backend     string `json:"backend"`
	ServiceName string `json:"service_name"`
	Installed   bool   `json:"installed"`
	Running     bool   `json:"running"`
	ConfigFile  string `json:"config_file,omitempty"`
	ExecPath    string `json:"exec_path,omitempty"`
	Detail      string `json:"detail,omitempty"`
}

// Runner abstracts external command execution so all OS backends can be unit-tested cleanly.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (string, error)
	LookPath(file string) (string, error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return strings.TrimSpace(buf.String()), err
}

func (execRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

// Manager manages installing, uninstalling, starting, stopping, and querying the OS user service.
type Manager struct {
	goos    string
	homeDir string
	runner  Runner
}

// NewManager creates a service Manager for the current host OS.
func NewManager() *Manager {
	home, _ := os.UserHomeDir()
	return &Manager{
		goos:    runtime.GOOS,
		homeDir: home,
		runner:  execRunner{},
	}
}

// NewManagerWithDeps creates a Manager with custom OS, home directory, and command runner (for testing).
func NewManagerWithDeps(goos, homeDir string, runner Runner) *Manager {
	if runner == nil {
		runner = execRunner{}
	}
	return &Manager{
		goos:    goos,
		homeDir: homeDir,
		runner:  runner,
	}
}

func (m *Manager) normalizeOptions(opts Options) (Options, error) {
	if strings.TrimSpace(opts.ExecPath) == "" {
		exe, err := os.Executable()
		if err != nil {
			return opts, fmt.Errorf("detect executable path: %w", err)
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		opts.ExecPath = exe
	}
	if opts.UIPort < 1 || opts.UIPort > 65535 {
		opts.UIPort = 8080
	}
	return opts, nil
}

// ServiceArgs returns the CLI arguments used when EasyDAV runs as a background service.
func ServiceArgs(opts Options) []string {
	args := []string{"--no-browser", "--autostart"}
	if h := strings.TrimSpace(opts.UIHost); h != "" && h != "127.0.0.1" {
		args = append(args, "--ui-host", h)
	}
	if opts.UIPort > 0 && opts.UIPort != 8080 {
		args = append(args, "--ui-port", fmt.Sprintf("%d", opts.UIPort))
	}
	if strings.TrimSpace(opts.ConfigPath) != "" {
		args = append(args, "--config", opts.ConfigPath)
	}
	return args
}

// Status reports whether EasyDAV is installed and running as a user background service.
func (m *Manager) Status() Status {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	switch m.goos {
	case "linux":
		return m.statusLinux(ctx)
	case "darwin":
		return m.statusDarwin(ctx)
	case "windows":
		return m.statusWindows(ctx)
	default:
		return Status{
			Supported: false,
			Backend:   m.goos,
			Detail:    fmt.Sprintf("Background service installation is not supported on %s", m.goos),
		}
	}
}

// Install registers EasyDAV as a user-level background service (no admin/sudo required).
func (m *Manager) Install(opts Options) (Status, error) {
	norm, err := m.normalizeOptions(opts)
	if err != nil {
		return m.Status(), err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	switch m.goos {
	case "linux":
		err = m.installLinux(ctx, norm)
	case "darwin":
		err = m.installDarwin(ctx, norm)
	case "windows":
		err = m.installWindows(ctx, norm)
	default:
		err = fmt.Errorf("background service installation is not supported on %s", m.goos)
	}
	return m.Status(), err
}

// Uninstall stops and removes the EasyDAV user background service.
func (m *Manager) Uninstall() (Status, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var err error
	switch m.goos {
	case "linux":
		err = m.uninstallLinux(ctx)
	case "darwin":
		err = m.uninstallDarwin(ctx)
	case "windows":
		err = m.uninstallWindows(ctx)
	default:
		err = fmt.Errorf("background service management is not supported on %s", m.goos)
	}
	return m.Status(), err
}

// Start starts the installed background service.
func (m *Manager) Start() (Status, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var err error
	switch m.goos {
	case "linux":
		err = m.startLinux(ctx)
	case "darwin":
		err = m.startDarwin(ctx)
	case "windows":
		err = m.startWindows(ctx)
	default:
		err = errors.New("unsupported platform")
	}
	return m.Status(), err
}

// Stop stops the running background service without uninstalling it.
func (m *Manager) Stop() (Status, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var err error
	switch m.goos {
	case "linux":
		err = m.stopLinux(ctx)
	case "darwin":
		err = m.stopDarwin(ctx)
	case "windows":
		err = m.stopWindows(ctx)
	default:
		err = errors.New("unsupported platform")
	}
	return m.Status(), err
}

// Restart restarts the installed background service.
func (m *Manager) Restart() (Status, error) {
	if _, err := m.Stop(); err != nil {
		// Continue to Start even if service was already stopped.
	}
	return m.Start()
}
