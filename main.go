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
	"syscall"
	"time"

	"easydav/internal/admin"
	"easydav/internal/config"
	"easydav/internal/davserver"
	"easydav/internal/netinfo"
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
	versionFlag := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *versionFlag {
		fmt.Printf("EasyDAV %s\n", Version)
		return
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
