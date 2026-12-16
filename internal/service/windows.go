package service

import (
	"context"
	"fmt"
	"strings"
)

const windowsTaskName = "EasyDAV"

// BuildWindowsTaskCommand formats the /TR command line passed to schtasks.exe.
func BuildWindowsTaskCommand(opts Options) string {
	parts := make([]string, 0, 1+len(ServiceArgs(opts)))
	parts = append(parts, `"`+opts.ExecPath+`"`)
	for _, a := range ServiceArgs(opts) {
		if strings.ContainsAny(a, " \t\"") {
			parts = append(parts, `"`+strings.ReplaceAll(a, `"`, `\"`)+`"`)
		} else {
			parts = append(parts, a)
		}
	}
	return strings.Join(parts, " ")
}

func (m *Manager) statusWindows(ctx context.Context) Status {
	st := Status{
		Supported:   true,
		Backend:     "Windows Task Scheduler (User Logon)",
		ServiceName: windowsTaskName,
		ConfigFile:  `Task Scheduler \EasyDAV`,
	}

	out, err := m.runner.Run(ctx, "schtasks", "/Query", "/TN", windowsTaskName, "/FO", "LIST")
	if err != nil {
		st.Detail = "Not installed. Install to start EasyDAV automatically when you sign in to Windows."
		return st
	}

	st.Installed = true
	lower := strings.ToLower(out)
	if strings.Contains(lower, "running") {
		st.Running = true
		st.Detail = "Scheduled task is installed and running in the background."
	} else {
		st.Detail = "Scheduled task is installed and configured to start at Windows sign-in."
	}
	return st
}

func (m *Manager) installWindows(ctx context.Context, opts Options) error {
	cmdLine := BuildWindowsTaskCommand(opts)
	out, err := m.runner.Run(
		ctx,
		"schtasks",
		"/Create",
		"/TN", windowsTaskName,
		"/TR", cmdLine,
		"/SC", "ONLOGON",
		"/RL", "LIMITED",
		"/F",
	)
	if err != nil {
		return fmt.Errorf("schtasks create failed: %s (%w)", out, err)
	}
	if opts.StartNow {
		if out, err := m.runner.Run(ctx, "schtasks", "/Run", "/TN", windowsTaskName); err != nil {
			return fmt.Errorf("schtasks run failed: %s (%w)", out, err)
		}
	}
	return nil
}

func (m *Manager) uninstallWindows(ctx context.Context) error {
	_, _ = m.runner.Run(ctx, "schtasks", "/End", "/TN", windowsTaskName)
	out, err := m.runner.Run(ctx, "schtasks", "/Delete", "/TN", windowsTaskName, "/F")
	if err != nil && !strings.Contains(strings.ToLower(out), "cannot find") {
		return fmt.Errorf("schtasks delete failed: %s (%w)", out, err)
	}
	return nil
}

func (m *Manager) startWindows(ctx context.Context) error {
	out, err := m.runner.Run(ctx, "schtasks", "/Run", "/TN", windowsTaskName)
	if err != nil {
		return fmt.Errorf("schtasks run failed: %s (%w)", out, err)
	}
	return nil
}

func (m *Manager) stopWindows(ctx context.Context) error {
	out, err := m.runner.Run(ctx, "schtasks", "/End", "/TN", windowsTaskName)
	if err != nil {
		return fmt.Errorf("schtasks end failed: %s (%w)", out, err)
	}
	return nil
}
