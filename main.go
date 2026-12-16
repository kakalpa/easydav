package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"easydav/internal/admin"
	"easydav/internal/config"
	"easydav/internal/davserver"
	"easydav/internal/netinfo"
	"easydav/internal/service"
	"easydav/internal/ui"
)

// Version is set at build time via -ldflags "-X main.Version=..."
var Version = "1.0.0"

func main() {
	uiPortFlag := flag.Int("ui-port", 8080, "Local port for the EasyDAV Control Panel UI (bound to 127.0.0.1)")
	dirFlag := flag.String("dir", "", "Override shared folder path")
	portFlag := flag.Int("port", 0, "Override WebDAV server port")
	hostFlag := flag.String("host", "", "Override WebDAV bind address (e.g. 0.0.0.0 or 127.0.0.1)")
	autoStartFlag := flag.Bool("autostart", false, "Immediately start the WebDAV server on launch")
	noBrowserFlag := flag.Bool("no-browser", false, "Do not automatically open the Control Panel in a browser")
	configFlag := flag.String("config", "", "Custom path to config.json")
	serviceFlag := flag.String("service", "", "Manage background service: install, uninstall, status, start, stop, restart")
	versionFlag := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *versionFlag {
		fmt.Printf("EasyDAV %s\n", Version)
		return
	}

	// Support both `easydav service <action>` and `easydav --service <action>` (and flags after `service <action>`).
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
		runServiceCommand(svcMgr, serviceAction, cfg, cfgPath, *uiPortFlag)
		return
	}

	uiAssets, err := ui.Assets()
	if err != nil {
		log.Fatalf("EasyDAV: embedded UI assets error: %v", err)
	}

	davMgr := davserver.NewManager(uiAssets)

	if *autoStartFlag || cfg.AutoStart {
		if err := davMgr.Start(cfg); err != nil {
			log.Printf("EasyDAV: auto-start skipped: %v", err)
		} else {
			urls := davserver.BuildURLs(cfg)
			log.Printf("EasyDAV: WebDAV server running at %s", urls.PrimaryDAV)
		}
	}

	adminSrv := admin.NewServer(cfg, cfgPath, davMgr, uiAssets, Version)
	ln, actualPort, err := netinfo.FindAvailableListener("127.0.0.1", *uiPortFlag)
	if err != nil {
		log.Fatalf("EasyDAV: failed to start Control Panel listener: %v", err)
	}
	adminSrv.SetServiceManager(svcMgr, *uiPortFlag)

	uiURL := fmt.Sprintf("http://127.0.0.1:%d", actualPort)
	httpSrv := &http.Server{
		Handler:           adminSrv,
		ReadHeaderTimeout: 30 * time.Second,
	}

	fmt.Println("==========================================")
	fmt.Printf("  EasyDAV %s — Cross-Platform WebDAV UI\n", Version)
	fmt.Println("==========================================")
	fmt.Printf("  Control Panel: %s\n", uiURL)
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

	fmt.Println("\nShutting down EasyDAV...")
	_ = davMgr.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
}

func printServiceUsage() {
	fmt.Println("Usage: easydav [flags] service <install|uninstall|status|start|stop|restart>")
	fmt.Println("   or: easydav --service <install|uninstall|status|start|stop|restart>")
}

func runServiceCommand(mgr *service.Manager, action string, cfg *config.Config, cfgPath string, uiPort int) {
	switch strings.ToLower(action) {
	case "install":
		cfg.AutoStart = true
		_ = config.Save(cfgPath, cfg)
		st, err := mgr.Install(service.Options{
			ConfigPath: cfgPath,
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
		fmt.Printf("  Control Panel: http://127.0.0.1:%d\n", uiPort)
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
