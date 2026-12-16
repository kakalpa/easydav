package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeRunner struct {
	calls     []string
	lookErr   error
	runFn     func(name string, args ...string) (string, error)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if f.runFn != nil {
		return f.runFn(name, args...)
	}
	return "", nil
}

func (f *fakeRunner) LookPath(file string) (string, error) {
	if f.lookErr != nil {
		return "", f.lookErr
	}
	return "/usr/bin/" + file, nil
}

func TestLinuxSystemdInstallStatusUninstall(t *testing.T) {
	home := t.TempDir()
	active := false
	runner := &fakeRunner{
		runFn: func(name string, args ...string) (string, error) {
			joined := strings.Join(args, " ")
			switch {
			case joined == "--user show-environment":
				return "PATH=/usr/bin", nil
			case strings.Contains(joined, "enable --now"):
				active = true
				return "", nil
			case strings.Contains(joined, "disable --now"):
				active = false
				return "", nil
			case strings.Contains(joined, "is-active"):
				if active {
					return "active", nil
				}
				return "inactive", errors.New("inactive")
			default:
				return "", nil
			}
		},
	}

	mgr := NewManagerWithDeps("linux", home, runner)

	st := mgr.Status()
	if !st.Supported || st.Installed || st.Running {
		t.Fatalf("expected initially not installed, got %+v", st)
	}

	opts := Options{
		ExecPath:   "/opt/easydav/easydav",
		ConfigPath: "/home/u/.config/easydav/config.json",
		UIPort:     9090,
		StartNow:   true,
	}
	st, err := mgr.Install(opts)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if !st.Installed || !st.Running {
		t.Fatalf("expected installed & running, got %+v", st)
	}

	unitBytes, err := os.ReadFile(filepath.Join(home, ".config", "systemd", "user", "easydav.service"))
	if err != nil {
		t.Fatalf("expected unit file to exist: %v", err)
	}
	unitStr := string(unitBytes)
	if !strings.Contains(unitStr, `"--no-browser" "--autostart" "--ui-port" "9090"`) {
		t.Fatalf("unexpected ExecStart in unit:\n%s", unitStr)
	}
	if st.ExecPath != "/opt/easydav/easydav" {
		t.Fatalf("expected ExecPath extracted from unit, got %q", st.ExecPath)
	}

	st, err = mgr.Uninstall()
	if err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if st.Installed || st.Running {
		t.Fatalf("expected uninstalled, got %+v", st)
	}
}

func TestLinuxXDGAutostartFallback(t *testing.T) {
	home := t.TempDir()
	runner := &fakeRunner{lookErr: errors.New("systemctl not found")}
	mgr := NewManagerWithDeps("linux", home, runner)

	st, err := mgr.Install(Options{ExecPath: "/usr/local/bin/easydav"})
	if err != nil {
		t.Fatalf("Install fallback: %v", err)
	}
	if !st.Installed || !strings.Contains(st.Backend, "XDG") {
		t.Fatalf("expected XDG fallback installed, got %+v", st)
	}

	st, err = mgr.Uninstall()
	if err != nil {
		t.Fatalf("Uninstall fallback: %v", err)
	}
	if st.Installed {
		t.Fatalf("expected XDG fallback uninstalled, got %+v", st)
	}
}

func TestDarwinLaunchAgentLifecycleAndXMLEscape(t *testing.T) {
	home := t.TempDir()
	running := false
	runner := &fakeRunner{
		runFn: func(name string, args ...string) (string, error) {
			if len(args) >= 1 && args[0] == "bootstrap" {
				running = true
			}
			if len(args) >= 1 && args[0] == "bootout" {
				running = false
			}
			if len(args) >= 2 && args[0] == "list" {
				if running {
					return `{ "PID" = 12345; }`, nil
				}
				return "", errors.New("not loaded")
			}
			return "", nil
		},
	}

	mgr := NewManagerWithDeps("darwin", home, runner)
	st, err := mgr.Install(Options{
		ExecPath:   "/Applications/Easy & DAV/easydav",
		ConfigPath: "/Users/test/config.json",
		UIPort:     8080,
		StartNow:   true,
	})
	if err != nil {
		t.Fatalf("darwin Install: %v", err)
	}
	if !st.Installed || !st.Running {
		t.Fatalf("expected darwin installed & running, got %+v", st)
	}

	plistBytes, err := os.ReadFile(filepath.Join(home, "Library", "LaunchAgents", "io.easydav.agent.plist"))
	if err != nil {
		t.Fatalf("read plist: %v", err)
	}
	if !strings.Contains(string(plistBytes), "Easy &amp; DAV") {
		t.Fatalf("expected XML-escaped path in plist:\n%s", string(plistBytes))
	}

	st, err = mgr.Uninstall()
	if err != nil {
		t.Fatalf("darwin Uninstall: %v", err)
	}
	if st.Installed {
		t.Fatalf("expected darwin uninstalled, got %+v", st)
	}
}

func TestWindowsTaskSchedulerLifecycle(t *testing.T) {
	home := t.TempDir()
	installed := false
	running := false
	runner := &fakeRunner{
		runFn: func(name string, args ...string) (string, error) {
			if len(args) == 0 {
				return "", nil
			}
			switch args[0] {
			case "/Create":
				installed = true
				return "SUCCESS", nil
			case "/Run":
				running = true
				return "SUCCESS", nil
			case "/End":
				running = false
				return "SUCCESS", nil
			case "/Delete":
				installed = false
				running = false
				return "SUCCESS", nil
			case "/Query":
				if !installed {
					return "ERROR: The system cannot find the file specified.", errors.New("not found")
				}
				if running {
					return "TaskName: \\EasyDAV\nStatus: Running", nil
				}
				return "TaskName: \\EasyDAV\nStatus: Ready", nil
			}
			return "", nil
		},
	}

	cmd := BuildWindowsTaskCommand(Options{
		ExecPath:   `C:\Program Files\EasyDAV\easydav.exe`,
		ConfigPath: `C:\Users\Alex\AppData\Roaming\easydav\config.json`,
		UIPort:     8080,
	})
	if !strings.Contains(cmd, `"C:\Program Files\EasyDAV\easydav.exe" --no-browser --autostart`) {
		t.Fatalf("unexpected Windows task command: %s", cmd)
	}

	mgr := NewManagerWithDeps("windows", home, runner)
	st, err := mgr.Install(Options{
		ExecPath: `C:\Tools\easydav.exe`,
		StartNow: true,
	})
	if err != nil {
		t.Fatalf("windows Install: %v", err)
	}
	if !st.Installed || !st.Running {
		t.Fatalf("expected windows installed & running, got %+v", st)
	}

	st, err = mgr.Stop()
	if err != nil || st.Running {
		t.Fatalf("expected windows stopped, err=%v st=%+v", err, st)
	}

	st, err = mgr.Uninstall()
	if err != nil || st.Installed {
		t.Fatalf("expected windows uninstalled, err=%v st=%+v", err, st)
	}
}

func TestUnsupportedPlatform(t *testing.T) {
	mgr := NewManagerWithDeps("plan9", t.TempDir(), &fakeRunner{})
	st := mgr.Status()
	if st.Supported {
		t.Fatalf("expected Supported=false on plan9")
	}
	if _, err := mgr.Install(Options{ExecPath: "/bin/easydav"}); err == nil {
		t.Fatal("expected error installing on unsupported platform")
	}
}
