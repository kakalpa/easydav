package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"easydav/internal/admin"
	"easydav/internal/config"
	"easydav/internal/davserver"
	"easydav/internal/netinfo"
	"easydav/internal/service"
	"easydav/internal/ui"
	"easydav/internal/updater"
)

// Version is set at build time via -ldflags "-X main.Version=..."
var Version = "1.0.0"

func main() {
	updater.CleanupOldBinary()

	uiHostFlag := flag.String("ui-host", "127.0.0.1", "Bind address for the EasyDAV Control Panel UI (use 0.0.0.0 for headless LAN servers)")
	uiPortFlag := flag.Int("ui-port", 8080, "Port for the EasyDAV Control Panel UI")
	uiUserFlag := flag.String("ui-user", "admin", "Username for Control Panel Basic Auth (when --ui-password or EASYDAV_UI_PASSWORD is set)")
	uiPassFlag := flag.String("ui-password", "", "Optional password protecting the Control Panel UI (or set EASYDAV_UI_PASSWORD env var)")
	dirFlag := flag.String("dir", "", "Override shared folder path")
	portFlag := flag.Int("port", 0, "Override WebDAV server port")
	hostFlag := flag.String("host", "", "Override WebDAV bind address (e.g. 0.0.0.0 or 127.0.0.1)")
	autoStartFlag := flag.Bool("autostart", false, "Immediately start the WebDAV server on launch")
	noBrowserFlag := flag.Bool("no-browser", false, "Do not automatically open the Control Panel in a browser")
	configFlag := flag.String("config", "", "Custom path to config.json")
	serviceFlag := flag.String("service", "", "Manage background service: install, uninstall, status, start, stop, restart")
	checkUpdateFlag := flag.Bool("check-update", false, "Check if a newer EasyDAV release is available and exit")
	updateFlag := flag.Bool("update", false, "Download and install the latest EasyDAV release and exit")
	versionFlag := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *versionFlag {
		fmt.Printf("EasyDAV %s\n", Version)
		return
	}

	updMgr := updater.NewManager(Version)

	// Support `easydav update [--check]` as well as `--update` / `--check-update`.
	if *checkUpdateFlag || *updateFlag || (flag.NArg() >= 1 && flag.Arg(0) == "update") {
		checkOnly := *checkUpdateFlag
		if flag.NArg() >= 2 && (flag.Arg(1) == "--check" || flag.Arg(1) == "check") {
			checkOnly = true
		}
		runUpdateCommand(updMgr, checkOnly)
		return
	}

	// Support both `easydav service <action>` and `easydav --service <action>`.
	serviceAction := strings.TrimSpace(*serviceFlag)
	if serviceAction == "" && flag.NArg() >= 1 && flag.Arg(0) == "service" {
		if flag.NArg() < 2 {
			printServiceUsage()
			os.Exit(1)
		}
		serviceAction = strings.TrimSpace(flag.Arg(1))
	}

	cfgPath := *configFlag
	if cfgPath == "" {
		cfgPath = config.DefaultConfigPath()
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Fatalf("EasyDAV: failed to load config (%s): %v", cfgPath, err)
	}

	// Apply any CLI overrides.
	dirty := false
	if *dirFlag != "" {
		abs, err := filepath.Abs(*dirFlag)
		if err == nil {
			cfg.SharedDir = abs
		} else {
			cfg.SharedDir = *dirFlag
		}
		dirty = true
	}
	if *portFlag > 0 && *portFlag <= 65535 {
		cfg.Port = *portFlag
		dirty = true
	}
	if *hostFlag != "" {
		cfg.Host = *hostFlag
		dirty = true
	}
	cfg.Normalize()
	if dirty {
		_ = config.Save(cfgPath, cfg)
	}

	svcMgr := service.NewManager()
	if serviceAction != "" {
		runServiceCommand(svcMgr, serviceAction, cfg, cfgPath, *uiHostFlag, *uiPortFlag)
		return
	}

	uiAssets, err := ui.Assets()
	if err != nil {
		log.Fatalf("EasyDAV: embedded UI assets error: %v", err)
	}

	davMgr := davserver.NewManager(uiAssets)
	adminSrv := admin.NewServer(cfg, cfgPath, davMgr, uiAssets, Version)

	if *autoStartFlag || cfg.AutoStart {
		if err := davMgr.Start(cfg); err != nil {
			log.Printf("EasyDAV: auto-start skipped: %v", err)
		} else {
			urls := davserver.BuildURLs(cfg)
			log.Printf("EasyDAV: WebDAV server running at %s", urls.PrimaryDAV)
		}
	}

	uiHost := strings.TrimSpace(*uiHostFlag)
	if uiHost == "" {
		uiHost = "127.0.0.1"
	}
	uiPass := *uiPassFlag
	if uiPass == "" {
		uiPass = os.Getenv("EASYDAV_UI_PASSWORD")
	}
	if err := adminSrv.SetUIAccess(uiHost, *uiUserFlag, uiPass); err != nil {
		log.Fatalf("EasyDAV: failed to configure Control Panel access: %v", err)
	}

	ln, actualPort, err := netinfo.FindAvailableListener(uiHost, *uiPortFlag)
	if err != nil {
		log.Fatalf("EasyDAV: failed to start Control Panel listener: %v", err)
	}
	adminSrv.SetServiceManager(svcMgr, *uiPortFlag)

	uiURL := fmt.Sprintf("http://127.0.0.1:%d", actualPort)
	lanUIURL := ""
	if uiHost == "0.0.0.0" || uiHost == "::" {
		lanUIURL = fmt.Sprintf("http://%s:%d", netinfo.PreferredLANIP(), actualPort)
	} else if uiHost != "127.0.0.1" && uiHost != "localhost" {
		uiURL = fmt.Sprintf("http://%s:%d", uiHost, actualPort)
	}
	httpSrv := &http.Server{
		Handler:           adminSrv,
		ReadHeaderTimeout: 30 * time.Second,
	}

	var restartOnce sync.Once
	restartSelf := func() {
		restartOnce.Do(func() {
			wasRunning := davMgr.IsRunning()
			_ = davMgr.Stop()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = httpSrv.Shutdown(ctx)
			cancel()

			exe, err := os.Executable()
			if err != nil {
				log.Printf("EasyDAV: update applied; please restart EasyDAV manually: %v", err)
				os.Exit(0)
			}
			if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
				exe = resolved
			}

			args := []string{
				"--no-browser",
				"--ui-host", uiHost,
				"--ui-port", fmt.Sprintf("%d", actualPort),
				"--config", cfgPath,
			}
			if *uiUserFlag != "" && *uiUserFlag != "admin" {
				args = append(args, "--ui-user", *uiUserFlag)
			}
			if *uiPassFlag != "" {
				args = append(args, "--ui-password", *uiPassFlag)
			}
			if wasRunning {
				args = append(args, "--autostart")
			}
			cmd := exec.Command(exe, args...)
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				log.Printf("EasyDAV: update applied; failed to relaunch automatically: %v", err)
			}
			os.Exit(0)
		})
	}
	adminSrv.SetUpdater(updMgr, restartSelf)

	// Background update checker (and optional automatic installer).
	stopUpdater := make(chan struct{})
	go runBackgroundUpdateLoop(stopUpdater, updMgr, cfgPath, restartSelf)

	fmt.Println("==========================================")
	fmt.Printf("  EasyDAV %s — Cross-Platform WebDAV UI\n", Version)
	fmt.Println("==========================================")
	fmt.Printf("  Control Panel: %s\n", uiURL)
	if lanUIURL != "" {
		fmt.Printf("  LAN Panel:     %s\n", lanUIURL)
	}
	fmt.Printf("  Config File:   %s\n", cfgPath)
	fmt.Println("  Press Ctrl+C to stop EasyDAV.")
	fmt.Println("==========================================")

	go func() {
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Fatalf("EasyDAV: control panel error: %v", err)
		}
	}()

	if !*noBrowserFlag {
		go func() {
			time.Sleep(250 * time.Millisecond)
			_ = netinfo.OpenBrowser(uiURL)
		}()
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh

	close(stopUpdater)
	fmt.Println("\nShutting down EasyDAV...")
	_ = davMgr.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
}

func runBackgroundUpdateLoop(stop <-chan struct{}, updMgr *updater.Manager, cfgPath string, restartSelf func()) {
	checkOnce := func() {
		cfg, err := config.Load(cfgPath)
		if err != nil || !cfg.CheckUpdates {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		st, err := updMgr.Check(ctx)
		if err != nil || !st.UpdateAvailable {
			return
		}
		log.Printf("EasyDAV: update available: v%s (current v%s)", st.LatestVersion, st.CurrentVersion)
		if cfg.AutoUpdate {
			log.Printf("EasyDAV: auto-update enabled — downloading v%s...", st.LatestVersion)
			applyCtx, applyCancel := context.WithTimeout(context.Background(), 3*time.Minute)
			res, err := updMgr.Apply(applyCtx)
			applyCancel()
			if err != nil {
				log.Printf("EasyDAV: auto-update failed: %v", err)
				return
			}
			if res.Updated {
				log.Printf("EasyDAV: updated to v%s — restarting...", res.ToVersion)
				restartSelf()
			}
		}
	}

	select {
	case <-time.After(2 * time.Second):
		checkOnce()
	case <-stop:
		return
	}

	ticker := time.NewTicker(12 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			checkOnce()
		case <-stop:
			return
		}
	}
}

func runUpdateCommand(updMgr *updater.Manager, checkOnly bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	fmt.Printf("EasyDAV %s — checking for updates...\n", Version)
	st, err := updMgr.Check(ctx)
	if err != nil {
		log.Fatalf("Update check failed: %v", err)
	}
	if !st.UpdateAvailable {
		fmt.Printf("You are already on the latest version (v%s).\n", st.CurrentVersion)
		return
	}

	fmt.Printf("New version available: v%s (current: v%s)\n", st.LatestVersion, st.CurrentVersion)
	if st.ReleaseURL != "" {
		fmt.Printf("Release notes: %s\n", st.ReleaseURL)
	}
	if checkOnly {
		return
	}

	fmt.Printf("Downloading %s and verifying SHA-256 checksum...\n", st.AssetName)
	res, err := updMgr.Apply(ctx)
	if err != nil {
		log.Fatalf("Update failed: %v", err)
	}
	if res.Updated {
		fmt.Printf("Updated EasyDAV from v%s to v%s (%s).\n", res.FromVersion, res.ToVersion, res.ExecPath)
		svcMgr := service.NewManager()
		if svcSt := svcMgr.Status(); svcSt.Installed && svcSt.Running {
			fmt.Println("Restarting EasyDAV background service...")
			if _, err := svcMgr.Restart(); err != nil {
				fmt.Printf("Note: restart your background service manually (%v).\n", err)
			} else {
				fmt.Println("Background service restarted with the new version.")
			}
		}
	}
}

func printServiceUsage() {
	fmt.Println("Usage: easydav [flags] service <install|uninstall|status|start|stop|restart>")
	fmt.Println("   or: easydav --service <install|uninstall|status|start|stop|restart>")
}

func runServiceCommand(mgr *service.Manager, action string, cfg *config.Config, cfgPath, uiHost string, uiPort int) {
	switch strings.ToLower(action) {
	case "install":
		cfg.AutoStart = true
		_ = config.Save(cfgPath, cfg)
		st, err := mgr.Install(service.Options{
			ConfigPath: cfgPath,
			UIHost:     uiHost,
			UIPort:     uiPort,
			StartNow:   true,
		})
		if err != nil {
			log.Fatalf("EasyDAV service install failed: %v", err)
		}
		fmt.Printf("EasyDAV background service installed (%s)\n", st.Backend)
		if st.ConfigFile != "" {
			fmt.Printf("  Service file:  %s\n", st.ConfigFile)
		}
		if uiHost == "0.0.0.0" || uiHost == "::" {
			fmt.Printf("  Control Panel: http://%s:%d\n", netinfo.PreferredLANIP(), uiPort)
		} else {
			fmt.Printf("  Control Panel: http://%s:%d\n", uiHost, uiPort)
		}
		fmt.Printf("  Status:        %s\n", st.Detail)

	case "uninstall", "remove":
		st, err := mgr.Uninstall()
		if err != nil {
			log.Fatalf("EasyDAV service uninstall failed: %v", err)
		}
		fmt.Printf("EasyDAV background service uninstalled (%s)\n", st.Backend)

	case "status":
		st := mgr.Status()
		fmt.Printf("Backend:      %s\n", st.Backend)
		fmt.Printf("Installed:    %v\n", st.Installed)
		fmt.Printf("Running:      %v\n", st.Running)
		if st.ConfigFile != "" {
			fmt.Printf("Service file: %s\n", st.ConfigFile)
		}
		if st.Detail != "" {
			fmt.Printf("Detail:       %s\n", st.Detail)
		}

	case "start":
		st, err := mgr.Start()
		if err != nil {
			log.Fatalf("EasyDAV service start failed: %v", err)
		}
		fmt.Printf("EasyDAV service started (%s): %s\n", st.Backend, st.Detail)

	case "stop":
		st, err := mgr.Stop()
		if err != nil {
			log.Fatalf("EasyDAV service stop failed: %v", err)
		}
		fmt.Printf("EasyDAV service stopped (%s): %s\n", st.Backend, st.Detail)

	case "restart":
		st, err := mgr.Restart()
		if err != nil {
			log.Fatalf("EasyDAV service restart failed: %v", err)
		}
		fmt.Printf("EasyDAV service restarted (%s): %s\n", st.Backend, st.Detail)

	default:
		printServiceUsage()
		os.Exit(1)
	}
}
