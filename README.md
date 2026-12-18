# EasyDAV

**EasyDAV** is a single-binary, cross-platform WebDAV server with an approachable built-in Control Panel and Web File Browser — designed so both complete beginners and power users can share files effortlessly on Windows, macOS, and Linux.

## Key Features

- **True Single Binary per Platform** — Zero runtime dependencies, zero installation, works 100% offline. Just double-click or run the binary and your browser opens straight to the Control Panel.
- **Simple / Advanced Mode Toggle**
  - **Simple Mode (Default):** Guided 3-step setup (Pick Folder → Open or Password-Protected + Read-Only/Read-Write → Copy URL, Scan QR Code, or follow step-by-step OS connect guides).
  - **Advanced Mode:** Multi-user accounts with bcrypt password hashing, per-user subfolder isolation & read-only controls, bind interface/port/prefix customization, 1-click self-signed HTTPS/TLS certificate generation, CORS, max upload size limits, hidden dotfile filtering, live SSE request log, CLI helpers (`curl`, `rclone`), and JSON config export/import.
- **Built-in Web File Browser & Photo Gallery**
  - Manage files directly from the Control Panel (even before starting the server) or from any browser on your network.
  - **List & Photo Grid views** with lazy image thumbnails and a keyboard-navigable lightbox gallery (images, text/code, PDF, audio, video).
  - **Download as ZIP** (streamed on the fly for any folder or multi-selected items) and **whole-folder drag-and-drop uploads**.
- **Multiple Shared Folders & Safe Recycle Bin**
  - Mount multiple local folders simultaneously under clean virtual names (e.g. `/Photos`, `/Documents`) with per-folder Read-Only controls.
  - Built-in **Recycle Bin** intercepts deletes from both WebDAV clients and the Web File Browser so files can be restored with one click.
- **Comprehensive Security Suite**
  - **Trusted Local Root CA:** One-click Root CA + CA-signed server TLS certificate generation (`EasyDAV-Root-CA.crt`) for zero-warning HTTPS on browsers and Windows File Explorer.
  - **IP Allowlist & Denylist:** Restrict access by IP or CIDR subnet (including a 1-click **LAN Only** preset).
  - **Upload-Only "Drop Box" Accounts:** Let guests submit files without viewing, downloading, overwriting, or deleting existing files.
  - **Per-User Disk Quotas & Bandwidth Throttling:** Cap per-user storage (returning HTTP `507 Insufficient Storage`) and smoothly throttle upload/download speed in KB/s.
  - **Brute-Force Rate Limiting & CSRF/DNS-Rebinding Protection:** Per-IP HTTP `429` lockouts, timing-safe unknown-user bcrypt checks, strict localhost Host/Origin guards, and CSP headers on the Control Panel.
- **Broad WebDAV Compatibility** — Full RFC 4918 WebDAV (`PROPFIND`, `MKCOL`, `PUT`, `DELETE`, `MOVE`, `COPY`, `LOCK`, `UNLOCK`, `OPTIONS`) with `DAV: 1, 2` and `MS-Author-Via: DAV` headers for Windows File Explorer, macOS Finder, Linux GNOME/KDE, rclone, Cyberduck, and mobile WebDAV apps.
- **Secure by Default** — The Control Panel binds exclusively to `127.0.0.1` so visitors on your network cannot modify server settings or browse outside the shared folder.

## Prebuilt Single Binaries (`dist/`)

| Platform | Binary |
| --- | --- |
| Linux (x86_64) | `dist/easydav-linux-amd64` |
| Linux (ARM64) | `dist/easydav-linux-arm64` |
| macOS (Intel) | `dist/easydav-darwin-amd64` |
| macOS (Apple Silicon) | `dist/easydav-darwin-arm64` |
| Windows (x86_64) | `dist/easydav-windows-amd64.exe` |
| Windows (ARM64) | `dist/easydav-windows-arm64.exe` |

## Quick Start

Run the binary for your platform:

```bash
# Linux / macOS
./dist/easydav-linux-amd64

# Windows (double-click or PowerShell)
.\dist\easydav-windows-amd64.exe
```

EasyDAV starts the local Control Panel (default `http://127.0.0.1:8080`, automatically picking a free port if busy) and opens your default web browser.

### Optional CLI Flags (Power Users & Headless Servers)

```text
--ui-host <addr>    Bind address for Control Panel UI (default 127.0.0.1; use 0.0.0.0 on headless servers)
--ui-port <int>     Port for Control Panel UI (default 8080)
--ui-user <name>    Control Panel Basic Auth username (default admin)
--ui-password <pw>  Optional Control Panel password (or set EASYDAV_UI_PASSWORD env var)
--dir <path>        Override shared folder path
--port <int>        Override WebDAV server port (default 8081)
--host <addr>       Override bind address (default 0.0.0.0)
--autostart         Immediately start the WebDAV server on launch
--no-browser        Do not automatically open a browser window
--config <path>     Custom path to config.json
--service <action>  Manage background service: install, uninstall, status, start, stop, restart
--check-update      Check if a newer EasyDAV release is available and exit
--update            Download, SHA-256 verify, and install the latest release and exit
--version           Print version and exit
```

### Automatic Updates & One-Click Update Button

EasyDAV checks GitHub Releases for newer versions automatically (configurable in **Advanced → Network & Security → Software Updates**) and displays an **Update** button in the top bar whenever a newer release is available:

- **One-click in the UI:** Downloads the matching platform binary, verifies its SHA-256 digest against `checksums.txt`, atomically replaces the executable, and seamlessly restarts EasyDAV.
- **Optional full auto-update:** Enable *Install updates automatically* in Advanced Mode to update without manual clicks.
- **From the CLI:**

```bash
./easydav update --check   # Check for a newer version
./easydav update           # Download, SHA-256 verify, and replace binary
```

### Install as a Background Service (Optional)

You can install EasyDAV as a user-level background service (no `sudo` or Administrator privileges needed) either with **one click in the Control Panel UI** (*Run in Background* card) or from the command line:

```bash
# Install and start in the background (auto-starts on login)
./easydav service install

# Check status, start/stop, or uninstall
./easydav service status
./easydav service stop
./easydav service start
./easydav service uninstall
```

| OS | Native Service Backend |
| --- | --- |
| **Linux** | `systemd --user` (`~/.config/systemd/user/easydav.service`) with automatic fallback to XDG Autostart (`~/.config/autostart/easydav.desktop`) |
| **macOS** | `launchd` LaunchAgent (`~/Library/LaunchAgents/io.easydav.agent.plist`) |
| **Windows** | Windows Task Scheduler user logon task (`\EasyDAV`, limited user privileges) |

## Building from Source

Requires Go 1.24+:

```bash
# Run vet and full test suite with race detector
go vet ./...
go test -race -cover ./...

# Build all 6 cross-platform single binaries into dist/
./build.sh
```

## GitHub Actions CI & Releases

- **CI (`.github/workflows/ci.yml`):** Automatically runs `go vet`, `go test -race -cover`, and native binary checks on Linux, macOS, and Windows on every push and pull request, plus cross-compiles all 6 binaries as downloadable workflow artifacts.
- **Release (`.github/workflows/release.yml`):** Push a version tag (for example `git tag v1.0.0 && git push origin v1.0.0`) or run the workflow manually to test, cross-compile all 6 binaries + `checksums.txt`, and publish a GitHub Release automatically.
