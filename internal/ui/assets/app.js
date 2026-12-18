(function () {
  "use strict";

  const state = {
    mode: "simple",
    activeTab: "setup",
    activeGuide: "windows",
    qrMode: "browser",
    status: null,
    config: null,
    service: null,
    update: null,
    updateDismissed: false,
    interfaces: [],
    platform: null,
    simpleAuthEnabled: false,
    simpleReadOnly: false,
    fbPath: "/",
    fbEntries: [],
    fbIsVirtualRoot: false,
    fbViewMode: localStorage.getItem("easydav-fb-view") || "list",
    fbSubTab: "browser",
    fbSelected: new Set(),
    galleryItems: [],
    galleryIdx: -1,
    trashCount: 0,
    shareLinkCount: 0,
    pickerPath: "",
    pickerParent: "",
    pickerTarget: "primary",
    creatingLinkPath: "",
    logs: [],
    logStream: null,
    editingUser: null,
  };

  const $ = (id) => document.getElementById(id);

  function esc(str) {
    return String(str ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  function toast(msg, type) {
    const container = $("toastContainer");
    const el = document.createElement("div");
    el.className = "toast" + (type ? " " + type : "");
    el.textContent = msg;
    container.appendChild(el);
    setTimeout(() => {
      el.style.opacity = "0";
      el.style.transition = "opacity 0.25s";
      setTimeout(() => el.remove(), 260);
    }, 3200);
  }

  async function api(url, opts) {
    const res = await fetch(url, opts);
    let data = null;
    try {
      data = await res.json();
    } catch {
      data = null;
    }
    if (!res.ok) {
      const errMsg = (data && data.error) || `Request failed (${res.status})`;
      throw new Error(errMsg);
    }
    return data;
  }

  function formatBytes(n) {
    if (!n || n <= 0) return "0 B";
    const units = ["B", "KB", "MB", "GB", "TB"];
    let i = 0;
    let val = n;
    while (val >= 1024 && i < units.length - 1) {
      val /= 1024;
      i++;
    }
    return (i === 0 ? val : val.toFixed(1)) + " " + units[i];
  }

  function formatUptime(sec) {
    if (!sec || sec < 0) return "0s";
    const h = Math.floor(sec / 3600);
    const m = Math.floor((sec % 3600) / 60);
    const s = sec % 60;
    if (h > 0) return `${h}h ${m}m`;
    if (m > 0) return `${m}m ${s}s`;
    return `${s}s`;
  }

  function formatDate(iso) {
    if (!iso) return "—";
    const d = new Date(iso);
    if (isNaN(d.getTime())) return "—";
    return d.toLocaleString(undefined, {
      month: "short",
      day: "numeric",
      hour: "2-digit",
      minute: "2-digit",
    });
  }

  function formatTimeOnly(iso) {
    if (!iso) return "—";
    const d = new Date(iso);
    if (isNaN(d.getTime())) return "—";
    return d.toLocaleTimeString(undefined, { hour12: false });
  }

  function fileIcon(entry) {
    if (entry.is_dir) return "📁";
    switch (entry.preview_kind) {
      case "image": return "🖼️";
      case "pdf": return "📕";
      case "video": return "🎬";
      case "audio": return "🎵";
      case "text": return "📄";
      default: return "📦";
    }
  }

  async function copyText(text, label) {
    try {
      await navigator.clipboard.writeText(text);
      toast(`${label || "Copied"} to clipboard`, "success");
    } catch {
      const ta = document.createElement("textarea");
      ta.value = text;
      ta.style.position = "fixed";
      ta.style.opacity = "0";
      document.body.appendChild(ta);
      ta.select();
      document.execCommand("copy");
      ta.remove();
      toast(`${label || "Copied"} to clipboard`, "success");
    }
  }

  function generatePassword(len) {
    // URL-safe character set (avoids @, #, %, :, / which break http://user:pass@host URLs in MX Player & Kodi).
    const chars = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789-_";
    const arr = new Uint32Array(len || 14);
    crypto.getRandomValues(arr);
    let out = "";
    for (let i = 0; i < arr.length; i++) out += chars[arr[i] % chars.length];
    return out;
  }

  // Theme handling
  function initTheme() {
    const saved = localStorage.getItem("easydav-theme");
    const prefersDark = window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches;
    applyTheme(saved || (prefersDark ? "dark" : "light"));
  }

  function applyTheme(theme) {
    document.documentElement.setAttribute("data-theme", theme);
    localStorage.setItem("easydav-theme", theme);
    $("themeIcon").textContent = theme === "dark" ? "☀️" : "🌙";
  }

  // Mode handling (Simple vs Advanced)
  function applyMode(mode, persist) {
    state.mode = mode === "advanced" ? "advanced" : "simple";
    $("btnModeSimple").classList.toggle("active", state.mode === "simple");
    $("btnModeAdvanced").classList.toggle("active", state.mode === "advanced");

    document.querySelectorAll(".simple-only").forEach((el) => {
      el.classList.toggle("hidden", state.mode !== "simple");
    });
    document.querySelectorAll(".advanced-only").forEach((el) => {
      el.classList.toggle("hidden", state.mode !== "advanced");
    });

    // If user switched to Simple mode while on an Advanced-only tab, return to Setup tab.
    if (state.mode === "simple" && (state.activeTab === "settings" || state.activeTab === "logs")) {
      switchTab("setup");
    }
    if (state.mode === "simple" && state.activeGuide === "cli") {
      state.activeGuide = "windows";
      renderGuides();
    }

    if (persist) {
      api("/api/config", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ ui_mode: state.mode }),
      }).catch(() => {});
    }
  }

  function switchTab(tab) {
    state.activeTab = tab;
    document.querySelectorAll(".nav-tab").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.tab === tab);
    });
    document.querySelectorAll(".tab-panel").forEach((panel) => {
      panel.classList.toggle("hidden", panel.id !== "tab-" + tab);
    });
    if (tab === "files") {
      switchFilesSubTab(state.fbSubTab);
    }
    if (tab === "settings") {
      loadRateLimitStatus();
    }
    if (tab === "logs") {
      loadLogs();
    }
  }

  function switchFilesSubTab(sub) {
    state.fbSubTab = sub;
    document.querySelectorAll("[data-subtab]").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.subtab === sub);
    });
    ["browser", "links", "trash"].forEach((id) => {
      $("filesView-" + id).classList.toggle("hidden", id !== sub);
    });
    if (sub === "browser") loadFiles(state.fbPath);
    if (sub === "links") loadShareLinks();
    if (sub === "trash") loadTrash();
  }

  // Status & Config rendering
  async function refreshStatus() {
    try {
      const data = await api("/api/status");
      state.status = data.status;
      state.config = data.config;
      state.service = data.service || null;
      state.update = data.update || null;
      state.trashCount = data.trash_count || 0;
      state.shareLinkCount = data.share_link_count || 0;
      state.interfaces = data.interfaces || [];
      state.platform = data.platform;
      renderAll();
    } catch (err) {
      toast("Unable to reach EasyDAV backend: " + err.message, "error");
    }
  }

  function renderAll() {
    const st = state.status;
    const cfg = state.config;
    if (!st || !cfg) return;

    // Platform subtitle
    if (state.platform) {
      const osLabel =
        state.platform.os === "darwin" ? "macOS" :
        state.platform.os === "windows" ? "Windows" : "Linux";
      $("platformBadge").textContent = `v${state.platform.version} · ${osLabel} (${state.platform.arch})`;
      $("configPathHint").innerHTML = `Config file: <code>${esc(state.platform.config_path)}</code>`;
    }

    // Hero card
    const hero = $("heroCard");
    hero.classList.toggle("running", st.running);
    const toggleBtn = $("btnToggleServer");
    const restartBtn = $("btnRestartServer");
    if (st.running) {
      $("heroTitle").textContent = "Sharing is Active";
      const accessLabel = st.auth_enabled ? "Password protected" : "Open on local network";
      const permLabel = st.read_only ? "Read-only" : "Read & write";
      $("heroSub").textContent = `${st.urls.primary_dav} · ${accessLabel} · ${permLabel}`;
      toggleBtn.textContent = "Stop Sharing";
      toggleBtn.className = "btn btn-lg btn-danger";
      restartBtn.classList.remove("hidden");
    } else {
      $("heroTitle").textContent = "Sharing is Off";
      $("heroSub").textContent = "Choose a folder below and press Start Sharing to access your files from any device.";
      toggleBtn.textContent = "Start Sharing";
      toggleBtn.className = "btn btn-lg btn-success";
      restartBtn.classList.add("hidden");
    }

    const errBanner = $("serverErrorBanner");
    if (st.last_error) {
      errBanner.textContent = "Server error: " + st.last_error;
      errBanner.classList.remove("hidden");
    } else {
      errBanner.classList.add("hidden");
    }

    // Stats strip
    $("statState").textContent = st.running ? "Running" : "Stopped";
    $("statUptime").textContent = st.running ? formatUptime(st.uptime_sec) : "—";
    $("statRequests").textContent = String(st.request_count || 0);
    $("statBytes").textContent = formatBytes(st.bytes_out || 0);

    // Folder(s) to share
    if (document.activeElement !== $("inputSharedDir")) {
      $("inputSharedDir").value = cfg.shared_dir || "";
    }
    renderShareMountsUI();

    $("trashCountPill").textContent = `(${state.trashCount})`;
    $("linksCountPill").textContent = `(${state.shareLinkCount})`;

    // Simple Access choices
    state.simpleAuthEnabled = !!cfg.auth_enabled;
    state.simpleReadOnly = !!cfg.read_only;
    renderSimpleAccessUI();

    // Advanced users & toggles
    $("chkAdvAuth").checked = !!cfg.auth_enabled;
    $("chkAdvReadOnly").checked = !!cfg.read_only;
    renderUsersTable();

    // Advanced network settings (don't overwrite active inputs)
    populateHostDropdown(cfg.host);
    if (document.activeElement !== $("advPort")) $("advPort").value = cfg.port;
    if (document.activeElement !== $("advPrefix")) $("advPrefix").value = cfg.prefix;
    if (document.activeElement !== $("advMaxUpload")) $("advMaxUpload").value = cfg.max_upload_mb;
    $("chkAdvWebBrowser").checked = !!cfg.enable_web_browser;
    $("chkAdvShowHidden").checked = !!cfg.show_hidden;
    $("chkAdvTrash").checked = !!cfg.trash_enabled;
    $("chkAdvCORS").checked = !!cfg.enable_cors;
    $("chkAdvAutoStart").checked = !!cfg.auto_start;
    $("chkAdvCheckUpdates").checked = !!cfg.check_updates;
    $("chkAdvAutoUpdate").checked = !!cfg.auto_update;
    $("chkAdvRateLimit").checked = !!cfg.rate_limit_enabled;
    if (document.activeElement !== $("advRateMax")) $("advRateMax").value = cfg.rate_limit_max_attempts || 10;
    if (document.activeElement !== $("advRateWindow")) $("advRateWindow").value = cfg.rate_limit_window_min || 5;
    $("advRateBadge").textContent = cfg.rate_limit_enabled ? "Active" : "Disabled";
    $("advRateBadge").className = "badge " + (cfg.rate_limit_enabled ? "badge-ok" : "badge-neutral");

    // TLS & Local CA settings
    $("chkAdvTLS").checked = !!cfg.tls_enabled;
    if (document.activeElement !== $("advCertFile")) $("advCertFile").value = cfg.tls_cert_file || "";
    if (document.activeElement !== $("advKeyFile")) $("advKeyFile").value = cfg.tls_key_file || "";
    $("btnDownloadCA").classList.toggle("hidden", !cfg.tls_ca_cert_file);
    $("httpsNote").style.display = cfg.tls_enabled ? "block" : "none";

    // IP Access Control & Bandwidth Throttling
    if (document.activeElement !== $("advIPAllowlist")) {
      $("advIPAllowlist").value = (cfg.ip_allowlist || []).join("\n");
    }
    if (document.activeElement !== $("advIPDenylist")) {
      $("advIPDenylist").value = (cfg.ip_denylist || []).join("\n");
    }
    if (document.activeElement !== $("advBandwidthLimit")) {
      $("advBandwidthLimit").value = cfg.bandwidth_limit_kbps || 0;
    }

    // URLs & QR
    $("davUrlText").textContent = st.urls.primary_dav;
    renderServiceUI();
    renderUpdateUI();
    renderQR();
    renderGuides();
  }

  function renderUpdateUI() {
    const upd = state.update;
    if (!upd) return;

    const headerBtn = $("btnHeaderUpdate");
    const banner = $("updateBanner");
    const advBadge = $("advUpdateBadge");
    const advApplyBtn = $("btnAdvApplyUpdate");

    $("advUpdateCurrent").textContent = "v" + (upd.current_version || "—");
    $("advUpdateLatest").textContent = upd.latest_version ? "v" + upd.latest_version : "—";

    if (upd.updating) {
      headerBtn.textContent = "Updating…";
      headerBtn.disabled = true;
      advBadge.textContent = "Updating…";
      advBadge.className = "badge badge-info";
      return;
    }

    headerBtn.disabled = false;
    if (upd.update_available) {
      headerBtn.textContent = `⬆ Update v${upd.latest_version}`;
      headerBtn.className = "btn btn-sm btn-primary";

      advBadge.textContent = `v${upd.latest_version} available`;
      advBadge.className = "badge badge-info";
      advApplyBtn.classList.remove("hidden");
      advApplyBtn.textContent = `Update to v${upd.latest_version} & Restart`;

      $("updateBannerTitle").textContent = `EasyDAV v${upd.latest_version} is available!`;
      const sizeStr = upd.asset_size ? ` · ${formatBytes(upd.asset_size)}` : "";
      $("updateBannerSub").textContent = `You are running v${upd.current_version}${sizeStr}. Downloads are SHA-256 verified before updating.`;
      if (upd.release_url) {
        $("updateBannerLink").href = upd.release_url;
        $("updateBannerLink").classList.remove("hidden");
      } else {
        $("updateBannerLink").classList.add("hidden");
      }
      banner.classList.toggle("hidden", state.updateDismissed);
    } else {
      headerBtn.textContent = "Check Updates";
      headerBtn.className = "btn btn-sm";
      banner.classList.add("hidden");
      advApplyBtn.classList.add("hidden");

      if (upd.last_error) {
        advBadge.textContent = "Check failed";
        advBadge.className = "badge badge-warn";
      } else if (upd.checked_at) {
        advBadge.textContent = "Up to date";
        advBadge.className = "badge badge-ok";
      } else {
        advBadge.textContent = "Not checked";
        advBadge.className = "badge badge-neutral";
      }
    }

    if (upd.last_error) {
      $("advUpdateMeta").textContent = "Last check error: " + upd.last_error;
    } else if (upd.checked_at) {
      $("advUpdateMeta").textContent = `Last checked: ${formatDate(upd.checked_at)}`;
    } else {
      $("advUpdateMeta").textContent = "Not checked yet.";
    }
  }

  async function checkForUpdates(silent) {
    const headerBtn = $("btnHeaderUpdate");
    const advBtn = $("btnAdvCheckUpdate");
    headerBtn.disabled = true;
    advBtn.disabled = true;
    headerBtn.textContent = "Checking…";
    try {
      const data = await api("/api/update/check", { method: "POST" });
      state.update = data.update;
      state.updateDismissed = false;
      renderUpdateUI();
      if (!silent) {
        if (state.update.update_available) {
          toast(`EasyDAV v${state.update.latest_version} is available!`, "success");
        } else {
          toast(`You are already on the latest version (v${state.update.current_version}).`, "success");
        }
      }
    } catch (err) {
      if (!silent) toast("Update check failed: " + err.message, "error");
      await refreshStatus();
    } finally {
      headerBtn.disabled = false;
      advBtn.disabled = false;
      renderUpdateUI();
    }
  }

  async function applyUpdate() {
    const targetVer = state.update && state.update.latest_version ? `v${state.update.latest_version}` : "the latest version";
    if (!confirm(`Download, SHA-256 verify, and install EasyDAV ${targetVer}? EasyDAV will restart automatically.`)) {
      return;
    }

    const bannerBtn = $("btnBannerUpdateNow");
    const advBtn = $("btnAdvApplyUpdate");
    const headerBtn = $("btnHeaderUpdate");
    bannerBtn.disabled = true;
    advBtn.disabled = true;
    headerBtn.disabled = true;
    bannerBtn.textContent = "Downloading & verifying…";
    advBtn.textContent = "Downloading & verifying…";
    toast(`Downloading EasyDAV ${targetVer} and verifying checksum…`);

    try {
      const data = await api("/api/update/apply", { method: "POST" });
      if (data.result && data.result.updated) {
        toast(`Updated to v${data.result.to_version}! Restarting EasyDAV…`, "success");
        bannerBtn.textContent = "Restarting…";
        advBtn.textContent = "Restarting…";
        waitForReconnectAndReload(data.result.to_version);
      } else {
        toast("Already up to date!", "success");
        await refreshStatus();
      }
    } catch (err) {
      toast("Update failed: " + err.message, "error");
      bannerBtn.disabled = false;
      advBtn.disabled = false;
      headerBtn.disabled = false;
      bannerBtn.textContent = "Update & Restart";
      renderUpdateUI();
    }
  }

  function waitForReconnectAndReload(expectedVersion) {
    let attempts = 0;
    const poll = setInterval(async () => {
      attempts++;
      try {
        const res = await fetch("/api/status", { cache: "no-store" });
        if (res.ok) {
          const data = await res.json();
          const runningVer = data && data.platform && data.platform.version;
          if (!expectedVersion || runningVer === expectedVersion || attempts >= 6) {
            clearInterval(poll);
            window.location.reload();
          }
        }
      } catch {
        // Server is restarting; keep waiting.
      }
      if (attempts >= 35) {
        clearInterval(poll);
        toast("Update applied. Please refresh this page once EasyDAV restarts.", "success");
      }
    }, 800);
  }

  function renderServiceUI() {
    const svc = state.service;
    if (!svc) return;

    const badgeText = !svc.supported
      ? "Unsupported"
      : svc.running
      ? "Running in Background"
      : svc.installed
      ? "Installed · Starts at Login"
      : "Not Installed";
    const badgeClass = !svc.supported
      ? "badge badge-neutral"
      : svc.running
      ? "badge badge-ok"
      : svc.installed
      ? "badge badge-info"
      : "badge badge-neutral";

    // Simple Mode card
    const sBadge = $("simpleServiceBadge");
    sBadge.textContent = badgeText;
    sBadge.className = badgeClass;
    $("simpleServiceMeta").textContent = svc.installed
      ? `${svc.backend} · ${svc.detail}`
      : `Uses ${svc.backend} — no administrator password required.`;
    $("btnSimpleInstallService").textContent = svc.installed ? "Reinstall Service" : "Install as Service";
    $("btnSimpleInstallService").disabled = !svc.supported;
    $("btnSimpleUninstallService").classList.toggle("hidden", !svc.installed);

    // Advanced Mode card
    const aBadge = $("advServiceBadge");
    aBadge.textContent = badgeText;
    aBadge.className = badgeClass;
    $("advServiceBackend").textContent = svc.backend || "—";
    $("advServiceFile").textContent = svc.config_file || "—";
    $("advServiceDetail").textContent = svc.detail || "";
    $("btnAdvInstallService").disabled = !svc.supported;
    $("btnAdvUninstallService").classList.toggle("hidden", !svc.installed);
    $("advServiceCliCmd").textContent = svc.installed
      ? "easydav service status"
      : "easydav service install";
  }

  async function installBackgroundService() {
    try {
      const data = await api("/api/service/install", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ start_now: false }),
      });
      state.service = data.service;
      if (data.config) state.config = data.config;
      renderAll();
      toast("Background service installed! EasyDAV will now start automatically at login.", "success");
    } catch (err) {
      toast("Service install failed: " + err.message, "error");
    }
  }

  async function uninstallBackgroundService() {
    if (!confirm("Remove the EasyDAV background service? Your shared files and settings will not be deleted.")) {
      return;
    }
    try {
      const data = await api("/api/service/uninstall", { method: "POST" });
      state.service = data.service;
      renderAll();
      toast("Background service uninstalled.", "success");
    } catch (err) {
      toast("Service uninstall failed: " + err.message, "error");
    }
  }

  function populateHostDropdown(currentHost) {
    const sel = $("advHost");
    if (document.activeElement === sel) return;
    const opts = [
      { value: "0.0.0.0", label: "All network interfaces (0.0.0.0 — LAN & Wi-Fi)" },
      { value: "127.0.0.1", label: "This computer only (127.0.0.1 — Localhost)" },
    ];
    for (const iface of state.interfaces) {
      if (iface.is_loopback) continue;
      opts.push({
        value: iface.ip,
        label: `${iface.ip} (${iface.name}${iface.preferred ? " · Recommended" : ""})`,
      });
    }
    if (currentHost && !opts.some((o) => o.value === currentHost)) {
      opts.push({ value: currentHost, label: currentHost });
    }
    sel.innerHTML = opts
      .map((o) => `<option value="${esc(o.value)}">${esc(o.label)}</option>`)
      .join("");
    sel.value = currentHost || "0.0.0.0";
  }

  function renderSimpleAccessUI() {
    $("choiceOpen").classList.toggle("selected", !state.simpleAuthEnabled);
    $("choiceProtected").classList.toggle("selected", state.simpleAuthEnabled);
    $("simpleCredsBox").classList.toggle("hidden", !state.simpleAuthEnabled);

    $("choiceReadWrite").classList.toggle("selected", !state.simpleReadOnly);
    $("choiceReadOnly").classList.toggle("selected", state.simpleReadOnly);

    const users = (state.config && state.config.users) || [];
    if (document.activeElement !== $("simpleUsername")) {
      if (users.length > 0 && !$("simpleUsername").value) {
        $("simpleUsername").value = users[0].username;
      }
    }
    if (users.length > 0) {
      $("simplePwHint").textContent = `Account "${users[0].username}" has a password saved. Leave blank to keep it.`;
    } else {
      $("simplePwHint").textContent = "Choose a username and password for connecting devices.";
    }

    const summary = state.simpleAuthEnabled
      ? (state.simpleReadOnly ? "Password required · View only" : "Password required · Full access")
      : (state.simpleReadOnly ? "Open Wi-Fi · View only" : "Open Wi-Fi · Full access");
    $("simpleAccessSummary").textContent = summary;
  }

  function renderUsersTable() {
    const tbody = $("usersTableBody");
    const users = (state.config && state.config.users) || [];
    if (users.length === 0) {
      tbody.innerHTML = `<tr><td colspan="5" class="muted" style="text-align:center;">No user accounts configured yet. Click "+ Add User" to create one.</td></tr>`;
      return;
    }
    const permBadge = (u) => {
      const p = u.permission || (u.read_only ? "readonly" : "readwrite");
      if (p === "uploadonly") return '<span class="badge badge-info">📥 Drop Box</span>';
      if (p === "readonly") return '<span class="badge badge-warn">Read-Only</span>';
      return '<span class="badge badge-ok">Read &amp; Write</span>';
    };
    tbody.innerHTML = users
      .map(
        (u) => `
      <tr>
        <td><strong>${esc(u.username)}</strong></td>
        <td>${permBadge(u)}</td>
        <td class="small muted">${u.quota_mb > 0 ? `${u.quota_mb} MB` : "Unlimited"}</td>
        <td class="mono small">${esc(u.sub_path || "/")}</td>
        <td style="text-align:right;">
          <div class="row-actions">
            <button type="button" class="btn btn-sm" data-edit-user="${esc(u.username)}">Edit</button>
            <button type="button" class="btn btn-sm btn-danger" data-del-user="${esc(u.username)}">Remove</button>
          </div>
        </td>
      </tr>`
      )
      .join("");

    tbody.querySelectorAll("[data-edit-user]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const u = users.find((x) => x.username === btn.dataset.editUser);
        if (u) openUserModal(u);
      });
    });
    tbody.querySelectorAll("[data-del-user]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const name = btn.dataset.delUser;
        if (!confirm(`Remove user "${name}"?`)) return;
        try {
          const data = await api(`/api/users/${encodeURIComponent(name)}`, { method: "DELETE" });
          state.config = data.config;
          state.status = data.status;
          renderAll();
          toast(`Removed user "${name}"`, "success");
        } catch (err) {
          toast(err.message, "error");
        }
      });
    });
  }

  function renderQR() {
    if (!state.status) return;
    const url = state.qrMode === "dav" ? state.status.urls.primary_dav : state.status.urls.primary_browser;
    $("qrContainer").innerHTML = window.EasyQR.renderSVG(url, 152);
    $("qrCaption").textContent =
      state.qrMode === "dav"
        ? `WebDAV URL: ${url}`
        : `Scan with your phone camera to open ${url} in any browser.`;
  }

  function renderGuides() {
    if (!state.status) return;
    const davURL = state.status.urls.primary_dav;
    const webURL = state.status.urls.primary_browser;
    const authNote = state.status.auth_enabled
      ? "Enter the username and password you configured when prompted."
      : "No password is required (Guest / Anonymous access).";

    document.querySelectorAll("#guideTabs .pill-tab").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.guide === state.activeGuide);
    });

    const container = $("guideContent");
    let html = "";

    if (state.activeGuide === "windows") {
      html = `
        <ol class="guide-steps">
          <li>Open <strong>File Explorer</strong> and click <strong>This PC</strong>.</li>
          <li>Click the <strong>…</strong> menu (or Computer tab) and choose <strong>Map network drive…</strong></li>
          <li>Paste this address into the <strong>Folder</strong> field and click <strong>Finish</strong>:</li>
        </ol>
        <div class="code-block"><code>${esc(davURL)}</code><button type="button" class="btn btn-sm" data-copy="${esc(davURL)}">Copy</button></div>
        <div class="callout">${esc(authNote)} Tip: On Windows 10/11 over plain HTTP, Windows prefers HTTPS or you can open <strong>${esc(webURL)}</strong> right in Edge/Chrome for instant drag-and-drop without changing Windows settings.</div>
      `;
    } else if (state.activeGuide === "macos") {
      html = `
        <ol class="guide-steps">
          <li>Open <strong>Finder</strong>.</li>
          <li>In the top menu bar, click <strong>Go → Connect to Server…</strong> (or press <strong>⌘ + K</strong>).</li>
          <li>Paste this address and click <strong>Connect</strong>:</li>
        </ol>
        <div class="code-block"><code>${esc(davURL)}</code><button type="button" class="btn btn-sm" data-copy="${esc(davURL)}">Copy</button></div>
        <div class="callout">${esc(authNote)}</div>
      `;
    } else if (state.activeGuide === "linux") {
      const davScheme = davURL.replace(/^https:\/\//, "davs://").replace(/^http:\/\//, "dav://");
      html = `
        <ol class="guide-steps">
          <li>Open your file manager (<strong>Files / Nautilus</strong> or <strong>Dolphin</strong>).</li>
          <li>Select <strong>Other Locations</strong> (GNOME) or press <strong>Ctrl + L</strong> to type a location.</li>
          <li>Enter this address and press <strong>Enter</strong>:</li>
        </ol>
        <div class="code-block"><code>${esc(davScheme)}</code><button type="button" class="btn btn-sm" data-copy="${esc(davScheme)}">Copy</button></div>
        <div class="callout">${esc(authNote)}</div>
      `;
    } else if (state.activeGuide === "mobile") {
      html = `
        <ol class="guide-steps">
          <li>Make sure your phone or tablet is connected to the <strong>same Wi-Fi</strong> as this computer.</li>
          <li><strong>Easiest way:</strong> Scan the QR code above or open <strong>${esc(webURL)}</strong> in Safari/Chrome to view and upload files immediately.</li>
          <li><strong>Native Files app (iOS/Android):</strong> Use a WebDAV-capable app (like Owlfiles, Solid Explorer, or Cx File Explorer) with:</li>
        </ol>
        <div class="code-block"><code>${esc(davURL)}</code><button type="button" class="btn btn-sm" data-copy="${esc(davURL)}">Copy</button></div>
      `;
    } else if (state.activeGuide === "cli") {
      const userFlag = state.status.auth_enabled ? "-u USERNAME:PASSWORD " : "";
      const tlsFlag = state.status.tls_enabled ? "-k " : "";
      const curlCmd = `curl ${tlsFlag}${userFlag}-X PROPFIND -H "Depth: 1" ${davURL}/`;
      const rcloneCmd = `rclone lsd :webdav,url=${davURL},vendor=other:`;
      html = `
        <div class="field-label">Test with curl (PROPFIND)</div>
        <div class="code-block"><code>${esc(curlCmd)}</code><button type="button" class="btn btn-sm" data-copy="${esc(curlCmd)}">Copy</button></div>
        <div class="field-label" style="margin-top: 12px;">List with rclone</div>
        <div class="code-block"><code>${esc(rcloneCmd)}</code><button type="button" class="btn btn-sm" data-copy="${esc(rcloneCmd)}">Copy</button></div>
      `;
    }

    container.innerHTML = html;
    container.querySelectorAll("[data-copy]").forEach((btn) => {
      btn.addEventListener("click", () => copyText(btn.dataset.copy, "Copied"));
    });
  }

  // Server start/stop/restart
  async function toggleServer() {
    if (!state.status) return;
    const btn = $("btnToggleServer");
    btn.disabled = true;
    try {
      const endpoint = state.status.running ? "/api/server/stop" : "/api/server/start";
      const data = await api(endpoint, { method: "POST" });
      state.status = data.status;
      renderAll();
      toast(state.status.running ? "WebDAV server started!" : "WebDAV server stopped", "success");
    } catch (err) {
      toast(err.message, "error");
      await refreshStatus();
    } finally {
      btn.disabled = false;
    }
  }

  async function restartServer() {
    const btn = $("btnRestartServer");
    btn.disabled = true;
    try {
      const data = await api("/api/server/restart", { method: "POST" });
      state.status = data.status;
      renderAll();
      toast("WebDAV server restarted", "success");
    } catch (err) {
      toast(err.message, "error");
      await refreshStatus();
    } finally {
      btn.disabled = false;
    }
  }

  // Multi-Share Virtual Mounts UI
  function renderShareMountsUI() {
    const shares = (state.config && state.config.shares) || [];
    const multi = shares.length > 0;
    $("singleFolderBox").classList.toggle("hidden", multi);
    $("multiSharesBox").classList.toggle("hidden", !multi);
    if (!multi) return;

    const listEl = $("shareMountsList");
    listEl.innerHTML = shares
      .map(
        (s, idx) => `
      <div class="share-mount-row">
        <div style="min-width: 0; flex: 1;">
          <div><strong>📁 /${esc(s.name)}</strong> ${s.read_only ? '<span class="badge badge-warn">Read-Only</span>' : '<span class="badge badge-ok">Read &amp; Write</span>'}</div>
          <div class="mono small muted" style="word-break: break-all;">${esc(s.path)}</div>
        </div>
        <div style="display: flex; gap: 6px;">
          <button type="button" class="btn btn-sm" data-toggle-mount-ro="${idx}">${s.read_only ? "Make Writable" : "Read-Only"}</button>
          <button type="button" class="btn btn-sm btn-danger" data-remove-mount="${idx}">Remove</button>
        </div>
      </div>`
      )
      .join("");

    listEl.querySelectorAll("[data-toggle-mount-ro]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const idx = parseInt(btn.dataset.toggleMountRo, 10);
        const next = shares.map((m, i) => (i === idx ? { ...m, read_only: !m.read_only } : m));
        await saveSharesList(next, "Updated folder permission");
      });
    });

    listEl.querySelectorAll("[data-remove-mount]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const idx = parseInt(btn.dataset.removeMount, 10);
        const next = shares.filter((_, i) => i !== idx);
        await saveSharesList(next, next.length === 0 ? "Switched back to single shared folder" : "Removed shared folder");
      });
    });
  }

  async function saveSharesList(shares, successMsg) {
    try {
      const data = await api("/api/config", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ shares, apply_now: true }),
      });
      state.config = data.config;
      state.status = data.status;
      state.fbPath = "/";
      renderAll();
      toast(successMsg, "success");
    } catch (err) {
      toast(err.message, "error");
    }
  }

  // Folder Picker Modal
  async function openFolderPicker(initialPath, target) {
    state.pickerTarget = target || "primary";
    $("modalFolderPicker").classList.remove("hidden");
    await browseLocalFolder(initialPath || $("inputSharedDir").value || "");
  }

  async function browseLocalFolder(dirPath) {
    try {
      const data = await api(`/api/fs/browse?path=${encodeURIComponent(dirPath || "")}`);
      state.pickerPath = data.path;
      state.pickerParent = data.parent || "";
      $("pickerPathInput").value = data.path;
      $("btnPickerUp").disabled = !state.pickerParent;

      $("pickerShortcuts").innerHTML = (data.shortcuts || [])
        .map(
          (s) => `
          <button type="button" class="picker-item" data-jump="${esc(s.path)}">
            <span>${s.kind === "home" ? "🏠" : s.kind === "drive" ? "💾" : "📁"}</span>
            <span>${esc(s.label)}</span>
          </button>`
        )
        .join("");

      $("pickerShortcuts").querySelectorAll("[data-jump]").forEach((btn) => {
        btn.addEventListener("click", () => browseLocalFolder(btn.dataset.jump));
      });

      const listEl = $("pickerDirList");
      const dirs = data.dirs || [];
      if (dirs.length === 0) {
        listEl.innerHTML = `<div class="empty-state" style="padding: 20px;">No subfolders here.</div>`;
      } else {
        listEl.innerHTML = dirs
          .map(
            (d) => `
            <button type="button" class="picker-item" data-dir="${esc(d.path)}">
              <span>📁</span>
              <span>${esc(d.name)}</span>
            </button>`
          )
          .join("");
        listEl.querySelectorAll("[data-dir]").forEach((btn) => {
          btn.addEventListener("click", () => browseLocalFolder(btn.dataset.dir));
        });
      }
    } catch (err) {
      toast(err.message, "error");
    }
  }

  // User Modal (Advanced)
  function openUserModal(existing) {
    state.editingUser = existing ? existing.username : null;
    $("modalUserTitle").textContent = existing ? `Edit User: ${existing.username}` : "Add User Account";
    $("userModalName").value = existing ? existing.username : "";
    $("userModalName").disabled = !!existing;
    $("userModalPass").value = "";
    $("userModalPassHint").textContent = existing
      ? "Leave password blank to keep current password."
      : "Password will be securely hashed with bcrypt.";
    $("userModalSubPath").value = existing ? existing.sub_path || "/" : "/";
    const perm = existing ? existing.permission || (existing.read_only ? "readonly" : "readwrite") : "readwrite";
    $("userModalPermission").value = perm;
    $("userModalQuota").value = existing ? existing.quota_mb || 0 : 0;
    $("modalUser").classList.remove("hidden");
    setTimeout(() => (existing ? $("userModalPass") : $("userModalName")).focus(), 40);
  }

  // Built-in File Browser (Control Panel) — List, Photo Grid, ZIP, Folder Upload, Share Links & Trash
  function setFbViewMode(mode) {
    state.fbViewMode = mode === "grid" ? "grid" : "list";
    localStorage.setItem("easydav-fb-view", state.fbViewMode);
    $("btnFbViewList").classList.toggle("active", state.fbViewMode === "list");
    $("btnFbViewGrid").classList.toggle("active", state.fbViewMode === "grid");
    $("fbListWrap").classList.toggle("hidden", state.fbViewMode !== "list");
    $("fbGridWrap").classList.toggle("hidden", state.fbViewMode !== "grid");
    renderFileTable();
  }

  function updateFbBulkBar() {
    const count = state.fbSelected.size;
    $("fbBulkBar").classList.toggle("hidden", count === 0);
    $("fbBulkCount").textContent = `${count} item${count === 1 ? "" : "s"} selected`;
    $("btnFbBulkDelete").classList.toggle("hidden", state.fbIsVirtualRoot);
  }

  function triggerAdminZip(paths) {
    if (!paths || paths.length === 0) return;
    const form = document.createElement("form");
    form.method = "POST";
    form.action = "/api/files/zip";
    form.style.display = "none";
    for (const p of paths) {
      const inp = document.createElement("input");
      inp.type = "hidden";
      inp.name = "path";
      inp.value = p;
      form.appendChild(inp);
    }
    document.body.appendChild(form);
    form.submit();
    setTimeout(() => form.remove(), 1000);
  }

  async function loadFiles(relPath) {
    try {
      const data = await api(`/api/files/list?path=${encodeURIComponent(relPath || "/")}`);
      state.fbPath = data.path || "/";
      state.fbEntries = data.entries || [];
      state.fbIsVirtualRoot = !!data.is_virtual_root;
      state.fbSelected.clear();
      $("fbSelectAll").checked = false;
      $("btnFbNewFolder").disabled = state.fbIsVirtualRoot;
      $("btnFbUpload").disabled = state.fbIsVirtualRoot;
      $("btnFbUploadFolder").disabled = state.fbIsVirtualRoot;
      $("fbDropzone").classList.toggle("hidden", state.fbIsVirtualRoot);
      updateFbBulkBar();
      renderBreadcrumbs();
      renderFileTable();
    } catch (err) {
      $("fbTableBody").innerHTML = `<tr><td colspan="5" class="empty-state">${esc(err.message)}</td></tr>`;
    }
  }

  function renderBreadcrumbs() {
    const parts = state.fbPath.split("/").filter(Boolean);
    let html = `<button type="button" class="crumb-btn" data-path="/">Shared Folders</button>`;
    let acc = "";
    for (const p of parts) {
      acc += "/" + p;
      html += `<span class="muted">/</span><button type="button" class="crumb-btn" data-path="${esc(acc)}">${esc(p)}</button>`;
    }
    const el = $("fbBreadcrumbs");
    el.innerHTML = html;
    el.querySelectorAll("[data-path]").forEach((btn) => {
      btn.addEventListener("click", () => loadFiles(btn.dataset.path));
    });
  }

  function filteredFbEntries() {
    const query = ($("fbSearch").value || "").trim().toLowerCase();
    return state.fbEntries.filter((e) => !query || e.name.toLowerCase().includes(query));
  }

  function renderFileTable() {
    const entries = filteredFbEntries();

    if (state.fbViewMode === "grid") {
      const wrap = $("fbGridWrap");
      if (entries.length === 0) {
        wrap.innerHTML = `<div class="empty-state" style="grid-column: 1 / -1;">This folder is empty.</div>`;
        return;
      }
      wrap.innerHTML = entries
        .map((e) => {
          const checked = state.fbSelected.has(e.path);
          const thumb =
            e.preview_kind === "image"
              ? `<img src="/api/files/download?path=${encodeURIComponent(e.path)}" alt="${esc(e.name)}" loading="lazy">`
              : `<span>${fileIcon(e)}</span>`;
          return `
          <div class="grid-card ${checked ? "selected" : ""}">
            <input type="checkbox" class="grid-check" data-fb-select="${esc(e.path)}" ${checked ? "checked" : ""}>
            <div class="grid-thumb" data-open="${esc(e.path)}" data-dir="${e.is_dir ? "1" : "0"}">${thumb}</div>
            <div class="grid-meta">
              <div class="grid-name" data-open="${esc(e.path)}" data-dir="${e.is_dir ? "1" : "0"}" title="${esc(e.name)}">${esc(e.name)}</div>
              <div class="grid-sub">
                <span>${e.is_dir ? "Folder" : formatBytes(e.size)}</span>
                <span>${formatDate(e.mod_time)}</span>
              </div>
              <div class="grid-actions">
                <button type="button" class="btn btn-sm" data-share-link="${esc(e.path)}">Share</button>
                ${
                  e.is_dir
                    ? `<a class="btn btn-sm" href="/api/files/zip?path=${encodeURIComponent(e.path)}">ZIP</a>`
                    : `<a class="btn btn-sm" href="/api/files/download?path=${encodeURIComponent(e.path)}&dl=1" download>Download</a>`
                }
                ${!state.fbIsVirtualRoot ? `<button type="button" class="btn btn-sm btn-danger" data-delete="${esc(e.path)}" data-name="${esc(e.name)}">Delete</button>` : ""}
              </div>
            </div>
          </div>`;
        })
        .join("");
      bindFbEntryActions(wrap);
      return;
    }

    const tbody = $("fbTableBody");
    if (entries.length === 0) {
      tbody.innerHTML = `<tr><td colspan="5" class="empty-state">${$("fbSearch").value ? "No matching files." : "This folder is empty. Drag & drop files or folders above, or create a new folder."}</td></tr>`;
      return;
    }
    tbody.innerHTML = entries
      .map(
        (e) => `
      <tr>
        <td class="checkbox-cell"><input type="checkbox" data-fb-select="${esc(e.path)}" ${state.fbSelected.has(e.path) ? "checked" : ""}></td>
        <td>
          <button type="button" class="file-link" data-open="${esc(e.path)}" data-dir="${e.is_dir ? "1" : "0"}">
            <span>${fileIcon(e)}</span>
            <span>${esc(e.name)}</span>
          </button>
        </td>
        <td class="muted small">${e.is_dir ? "Folder" : formatBytes(e.size)}</td>
        <td class="muted small">${formatDate(e.mod_time)}</td>
        <td style="text-align:right;">
          <div class="row-actions">
            <button type="button" class="btn btn-sm" data-share-link="${esc(e.path)}" title="Create temporary share link">Share</button>
            ${
              e.is_dir
                ? `<a class="btn btn-sm" href="/api/files/zip?path=${encodeURIComponent(e.path)}">ZIP</a>`
                : `<a class="btn btn-sm" href="/api/files/download?path=${encodeURIComponent(e.path)}&dl=1" download>Download</a>`
            }
            ${!state.fbIsVirtualRoot ? `<button type="button" class="btn btn-sm" data-rename="${esc(e.path)}" data-name="${esc(e.name)}">Rename</button>` : ""}
            ${!state.fbIsVirtualRoot ? `<button type="button" class="btn btn-sm btn-danger" data-delete="${esc(e.path)}" data-name="${esc(e.name)}">Delete</button>` : ""}
          </div>
        </td>
      </tr>`
      )
      .join("");
    bindFbEntryActions(tbody);
  }

  function bindFbEntryActions(root) {
    root.querySelectorAll("[data-fb-select]").forEach((cb) => {
      cb.addEventListener("change", () => {
        if (cb.checked) state.fbSelected.add(cb.dataset.fbSelect);
        else state.fbSelected.delete(cb.dataset.fbSelect);
        if (cb.closest(".grid-card")) cb.closest(".grid-card").classList.toggle("selected", cb.checked);
        updateFbBulkBar();
      });
    });

    root.querySelectorAll("[data-open]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const p = btn.dataset.open;
        if (btn.dataset.dir === "1") {
          loadFiles(p);
        } else {
          const entry = state.fbEntries.find((x) => x.path === p);
          if (entry) openPreview(entry, "/api/files/download");
        }
      });
    });

    root.querySelectorAll("[data-share-link]").forEach((btn) => {
      btn.addEventListener("click", () => openCreateLinkModal(btn.dataset.shareLink));
    });

    root.querySelectorAll("[data-rename]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const nextName = prompt("Rename to:", btn.dataset.name);
        if (!nextName || nextName.trim() === btn.dataset.name) return;
        try {
          await api("/api/files/rename", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ path: btn.dataset.rename, new_name: nextName.trim() }),
          });
          toast("Renamed successfully", "success");
          loadFiles(state.fbPath);
        } catch (err) {
          toast(err.message, "error");
        }
      });
    });

    root.querySelectorAll("[data-delete]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const useTrash = state.config && state.config.trash_enabled;
        const msg = useTrash
          ? `Move "${btn.dataset.name}" to the Recycle Bin?`
          : `Permanently delete "${btn.dataset.name}"?`;
        if (!confirm(msg)) return;
        try {
          const data = await api("/api/files/delete", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ path: btn.dataset.delete }),
          });
          state.trashCount = data.trash_count ?? state.trashCount;
          $("trashCountPill").textContent = `(${state.trashCount})`;
          toast(data.trashed ? `Moved "${btn.dataset.name}" to Recycle Bin` : `Deleted "${btn.dataset.name}"`, "success");
          loadFiles(state.fbPath);
        } catch (err) {
          toast(err.message, "error");
        }
      });
    });
  }

  let activeFbUploadAbort = null;

  function formatETA(sec) {
    if (!isFinite(sec) || sec <= 0) return "—";
    sec = Math.round(sec);
    const h = Math.floor(sec / 3600);
    const m = Math.floor((sec % 3600) / 60);
    const s = sec % 60;
    if (h > 0) return `${h}h ${m}m`;
    if (m > 0) return `${m}m ${s}s`;
    return `${s}s`;
  }

  async function uploadFileItems(items) {
    if (!items || items.length === 0 || state.fbIsVirtualRoot) return;
    const totalBytes = items.reduce((sum, it) => sum + (it.file ? it.file.size : 0), 0);
    const wrap = $("fbProgressWrap");
    const bar = $("fbProgressBar");
    const statusRow = $("fbUploadStatusRow");
    const statusText = $("fbUploadStatusText");

    wrap.classList.remove("hidden");
    statusRow.classList.remove("hidden");
    bar.style.width = "0%";

    let cancelled = false;
    const activeXHRs = new Set();
    activeFbUploadAbort = () => {
      cancelled = true;
      for (const x of activeXHRs) {
        try { x.abort(); } catch {}
      }
    };

    const startTime = performance.now();
    const inFlightLoaded = new Map();
    let completedBytes = 0;
    let completedCount = 0;
    let failedMsg = "";

    const updateProgress = (label) => {
      let inflight = 0;
      for (const v of inFlightLoaded.values()) inflight += v;
      const done = Math.min(totalBytes, completedBytes + inflight);
      const pct = totalBytes > 0 ? Math.round((done / totalBytes) * 100) : Math.round((completedCount / items.length) * 100);
      bar.style.width = pct + "%";
      const elapsedSec = Math.max(0.1, (performance.now() - startTime) / 1000);
      const bps = done / elapsedSec;
      const speedStr = formatBytes(bps) + "/s";
      const etaStr = bps > 0 && totalBytes > done ? formatETA((totalBytes - done) / bps) : "0s";
      statusText.textContent = `${label} (${completedCount}/${items.length}) · ${pct}% · ${speedStr} · ETA ${etaStr}`;
    };

    const sendOne = (item) =>
      new Promise((resolve) => {
        if (cancelled) return resolve();
        const relName = item.relPath || item.file.name;
        const xhr = new XMLHttpRequest();
        activeXHRs.add(xhr);
        xhr.open(
          "PUT",
          `/api/files/raw?path=${encodeURIComponent(state.fbPath)}&name=${encodeURIComponent(relName)}`
        );
        xhr.setRequestHeader("Content-Type", "application/octet-stream");
        xhr.upload.onprogress = (ev) => {
          inFlightLoaded.set(xhr, ev.loaded);
          updateProgress(`Uploading ${item.file.name}`);
        };
        xhr.onload = () => {
          activeXHRs.delete(xhr);
          inFlightLoaded.delete(xhr);
          if (xhr.status >= 200 && xhr.status < 300) {
            completedBytes += item.file.size;
            completedCount++;
            updateProgress(`Uploaded ${item.file.name}`);
          } else if (!cancelled) {
            try {
              failedMsg = JSON.parse(xhr.responseText).error || `Upload failed (${xhr.status})`;
            } catch {
              failedMsg = `Upload failed (${xhr.status})`;
            }
          }
          resolve();
        };
        xhr.onerror = () => {
          activeXHRs.delete(xhr);
          inFlightLoaded.delete(xhr);
          if (!cancelled) failedMsg = "Network error while uploading";
          resolve();
        };
        xhr.onabort = () => {
          activeXHRs.delete(xhr);
          inFlightLoaded.delete(xhr);
          resolve();
        };
        xhr.send(item.file);
      });

    // Stream large files (>= 32 MB) sequentially for peak disk/LAN speed; upload small files up to 3 in parallel.
    const large = items.filter((it) => it.file.size >= 32 * 1024 * 1024);
    const small = items.filter((it) => it.file.size < 32 * 1024 * 1024);

    for (const it of large) {
      if (cancelled || failedMsg) break;
      await sendOne(it);
    }

    if (small.length > 0 && !cancelled && !failedMsg) {
      let idx = 0;
      const workers = Array.from({ length: Math.min(3, small.length) }, async () => {
        while (idx < small.length && !cancelled && !failedMsg) {
          const next = small[idx++];
          await sendOne(next);
        }
      });
      await Promise.all(workers);
    }

    activeFbUploadAbort = null;
    wrap.classList.add("hidden");
    statusRow.classList.add("hidden");

    if (cancelled) {
      toast("Upload cancelled");
    } else if (failedMsg) {
      toast(failedMsg, "error");
    } else {
      const elapsedSec = Math.max(0.1, (performance.now() - startTime) / 1000);
      const avgSpeed = formatBytes(totalBytes / elapsedSec) + "/s";
      toast(`Uploaded ${completedCount} file${completedCount > 1 ? "s" : ""} (${avgSpeed})`, "success");
    }
    loadFiles(state.fbPath);
  }

  async function collectDroppedItems(dataTransfer) {
    const items = [];
    if (!dataTransfer) return items;
    if (dataTransfer.items && dataTransfer.items.length > 0 && typeof dataTransfer.items[0].webkitGetAsEntry === "function") {
      const readEntry = (entry, prefix) =>
        new Promise((resolve) => {
          if (!entry) return resolve();
          if (entry.isFile) {
            entry.file(
              (f) => {
                items.push({ file: f, relPath: prefix ? `${prefix}/${f.name}` : f.name });
                resolve();
              },
              () => resolve()
            );
          } else if (entry.isDirectory) {
            const reader = entry.createReader();
            const dirPrefix = prefix ? `${prefix}/${entry.name}` : entry.name;
            const readBatch = () => {
              reader.readEntries(
                async (entries) => {
                  if (!entries || entries.length === 0) return resolve();
                  for (const child of entries) await readEntry(child, dirPrefix);
                  readBatch();
                },
                () => resolve()
              );
            };
            readBatch();
          } else {
            resolve();
          }
        });
      const entries = [];
      for (const it of dataTransfer.items) {
        if (it.kind === "file") entries.push(it.webkitGetAsEntry());
      }
      for (const e of entries) await readEntry(e, "");
      return items;
    }
    for (const f of dataTransfer.files || []) {
      items.push({ file: f, relPath: f.webkitRelativePath || f.name });
    }
    return items;
  }

  // Share Links Management
  function openCreateLinkModal(relPath) {
    state.creatingLinkPath = relPath;
    $("linkTargetPath").textContent = relPath;
    $("linkPasswordInput").value = "";
    $("linkMaxDownloads").value = "0";
    $("linkExpiresSelect").value = "24";
    $("linkFormStep").classList.remove("hidden");
    $("linkResultStep").classList.add("hidden");
    $("btnConfirmCreateLink").classList.remove("hidden");
    $("modalCreateLink").classList.remove("hidden");
  }

  async function loadShareLinks() {
    try {
      const data = await api("/api/shares");
      const links = data.links || [];
      state.shareLinkCount = links.length;
      $("linksCountPill").textContent = `(${links.length})`;
      const tbody = $("linksTableBody");
      if (links.length === 0) {
        tbody.innerHTML = `<tr><td colspan="5" class="empty-state">No temporary share links yet. Click <strong>Share</strong> on any file or folder to create one.</td></tr>`;
        return;
      }
      tbody.innerHTML = links
        .map(
          (l) => `
        <tr>
          <td>
            <div><strong>${l.is_dir ? "📁" : "📄"} ${esc(l.label)}</strong></div>
            <div class="mono small muted">${esc(l.path)}</div>
          </td>
          <td class="small">
            ${
              l.expired
                ? '<span class="badge badge-err">Expired</span>'
                : l.expires_at
                ? esc(formatDate(l.expires_at))
                : '<span class="muted">Never</span>'
            }
          </td>
          <td class="small">${l.download_count} / ${l.max_downloads > 0 ? l.max_downloads : "∞"}</td>
          <td class="small">${l.has_password ? '<span class="badge badge-info">🔒 Password</span>' : '<span class="muted">Open</span>'}</td>
          <td style="text-align:right;">
            <div class="row-actions">
              <button type="button" class="btn btn-sm btn-primary" data-copy-link="${esc(l.url)}">Copy URL</button>
              <button type="button" class="btn btn-sm" data-qr-link="${esc(l.url)}">QR</button>
              <button type="button" class="btn btn-sm btn-danger" data-revoke-link="${esc(l.token)}">Revoke</button>
            </div>
          </td>
        </tr>`
        )
        .join("");

      tbody.querySelectorAll("[data-copy-link]").forEach((btn) => {
        btn.addEventListener("click", () => copyText(btn.dataset.copyLink, "Share link copied"));
      });
      tbody.querySelectorAll("[data-qr-link]").forEach((btn) => {
        btn.addEventListener("click", () => {
          $("linkFormStep").classList.add("hidden");
          $("linkResultStep").classList.remove("hidden");
          $("btnConfirmCreateLink").classList.add("hidden");
          $("createdLinkUrl").textContent = btn.dataset.qrLink;
          $("btnOpenCreatedLink").href = btn.dataset.qrLink;
          $("createdLinkQR").innerHTML = window.EasyQR.renderSVG(btn.dataset.qrLink, 160);
          $("modalCreateLink").classList.remove("hidden");
        });
      });
      tbody.querySelectorAll("[data-revoke-link]").forEach((btn) => {
        btn.addEventListener("click", async () => {
          if (!confirm("Revoke this share link immediately?")) return;
          try {
            await api(`/api/shares/${encodeURIComponent(btn.dataset.revokeLink)}`, { method: "DELETE" });
            toast("Share link revoked", "success");
            loadShareLinks();
          } catch (err) {
            toast(err.message, "error");
          }
        });
      });
    } catch (err) {
      toast(err.message, "error");
    }
  }

  // Recycle Bin (Trash) Management
  async function loadTrash() {
    try {
      const data = await api("/api/trash");
      const items = data.items || [];
      state.trashCount = items.length;
      $("trashCountPill").textContent = `(${items.length})`;
      $("trashSummaryText").textContent =
        items.length > 0
          ? `${items.length} item${items.length === 1 ? "" : "s"} in Recycle Bin (${formatBytes(data.total_size)} total).`
          : "Deleted files from WebDAV and the Web Browser are held safely here until you restore or permanently delete them.";
      const tbody = $("trashTableBody");
      if (items.length === 0) {
        tbody.innerHTML = `<tr><td colspan="5" class="empty-state">Recycle Bin is empty.</td></tr>`;
        return;
      }
      tbody.innerHTML = items
        .map(
          (it) => `
        <tr>
          <td><strong>${it.is_dir ? "📁" : "📄"} ${esc(it.name)}</strong></td>
          <td class="mono small muted">${esc(it.original_rel)}</td>
          <td class="small muted">${formatBytes(it.size)}</td>
          <td class="small muted">${formatDate(it.deleted_at)} · ${esc(it.deleted_by)}</td>
          <td style="text-align:right;">
            <div class="row-actions">
              <button type="button" class="btn btn-sm btn-primary" data-restore-trash="${esc(it.id)}">Restore</button>
              <button type="button" class="btn btn-sm btn-danger" data-purge-trash="${esc(it.id)}" data-name="${esc(it.name)}">Delete Forever</button>
            </div>
          </td>
        </tr>`
        )
        .join("");

      tbody.querySelectorAll("[data-restore-trash]").forEach((btn) => {
        btn.addEventListener("click", async () => {
          try {
            await api("/api/trash/restore", {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({ id: btn.dataset.restoreTrash }),
            });
            toast("Restored from Recycle Bin!", "success");
            loadTrash();
          } catch (err) {
            toast(err.message, "error");
          }
        });
      });

      tbody.querySelectorAll("[data-purge-trash]").forEach((btn) => {
        btn.addEventListener("click", async () => {
          if (!confirm(`Permanently delete "${btn.dataset.name}"? This cannot be undone.`)) return;
          try {
            await api("/api/trash/delete", {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({ id: btn.dataset.purgeTrash }),
            });
            toast("Permanently deleted", "success");
            loadTrash();
          } catch (err) {
            toast(err.message, "error");
          }
        });
      });
    } catch (err) {
      toast(err.message, "error");
    }
  }

  // Rate Limit Security Status
  async function loadRateLimitStatus() {
    try {
      const data = await api("/api/security/ratelimit");
      const blocked = data.blocked || [];
      const box = $("blockedIPsBox");
      if (blocked.length === 0) {
        box.textContent = "No blocked IPs right now.";
      } else {
        box.innerHTML = blocked
          .map(
            (b) =>
              `<div style="display:flex;justify-content:space-between;align-items:center;margin-top:4px;">` +
              `<span class="mono">${esc(b.ip)} (${b.failures} failed · ${b.retry_after_sec}s left)</span>` +
              `<button type="button" class="btn btn-sm" data-unblock-ip="${esc(b.ip)}">Unlock</button></div>`
          )
          .join("");
        box.querySelectorAll("[data-unblock-ip]").forEach((btn) => {
          btn.addEventListener("click", async () => {
            await api("/api/security/ratelimit/clear", {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({ ip: btn.dataset.unblockIp }),
            });
            toast(`Unlocked ${btn.dataset.unblockIp}`, "success");
            loadRateLimitStatus();
          });
        });
      }
    } catch {}
  }

  async function openPreview(entry, downloadBase) {
    state.galleryItems = filteredFbEntries().filter((e) => !e.is_dir);
    state.galleryIdx = state.galleryItems.findIndex((e) => e.path === entry.path);
    renderPreviewAt(state.galleryIdx, downloadBase);
    $("modalPreview").classList.remove("hidden");
  }

  async function renderPreviewAt(idx, downloadBase) {
    if (idx < 0 || idx >= state.galleryItems.length) return;
    state.galleryIdx = idx;
    const entry = state.galleryItems[idx];

    const nav = $("previewNav");
    if (state.galleryItems.length > 1) {
      nav.classList.remove("hidden");
      $("previewCounter").textContent = `${idx + 1} / ${state.galleryItems.length}`;
      $("btnPreviewPrev").disabled = idx === 0;
      $("btnPreviewNext").disabled = idx === state.galleryItems.length - 1;
    } else {
      nav.classList.add("hidden");
    }

    const base = downloadBase || "/api/files/download";
    const rawUrl = `${base}?path=${encodeURIComponent(entry.path)}`;
    const dlUrl = `${rawUrl}&dl=1`;
    $("previewTitle").textContent = entry.name;
    $("previewDownloadBtn").href = dlUrl;
    const box = $("previewBox");
    box.innerHTML = `<div class="muted" style="padding:24px;">Loading preview…</div>`;

    if (entry.preview_kind === "image") {
      box.innerHTML = `<img src="${esc(rawUrl)}" alt="${esc(entry.name)}">`;
    } else if (entry.preview_kind === "pdf") {
      box.innerHTML = `<iframe src="${esc(rawUrl)}"></iframe>`;
    } else if (entry.preview_kind === "video") {
      box.innerHTML = `<video src="${esc(rawUrl)}" controls></video>`;
    } else if (entry.preview_kind === "audio") {
      box.innerHTML = `<audio src="${esc(rawUrl)}" controls style="width:90%;margin:24px;"></audio>`;
    } else if (entry.preview_kind === "text") {
      try {
        const res = await fetch(rawUrl);
        const text = await res.text();
        const truncated = text.length > 200000 ? text.slice(0, 200000) + "\n\n… (truncated for preview)" : text;
        const pre = document.createElement("pre");
        pre.textContent = truncated;
        box.innerHTML = "";
        box.appendChild(pre);
      } catch {
        box.innerHTML = `<div class="muted" style="padding:24px;">Could not load text preview.</div>`;
      }
    } else {
      box.innerHTML = `<div class="empty-state">Preview isn't available for this file type (${formatBytes(entry.size)}).<br><br>Click <strong>Download</strong> above to save it.</div>`;
    }
  }

  // Live Activity Logs & SSE
  async function loadLogs() {
    try {
      const data = await api("/api/logs");
      state.logs = (data.logs || []).slice().reverse();
      renderLogs();
    } catch {}
  }

  function connectLogStream() {
    if (state.logStream) return;
    const es = new EventSource("/api/logs/stream");
    es.onmessage = (ev) => {
      try {
        const entry = JSON.parse(ev.data);
        state.logs.unshift(entry);
        if (state.logs.length > 200) state.logs.pop();
        renderLogs();
      } catch {}
    };
    es.onerror = () => {
      // Browser auto-reconnects SSE cleanly.
    };
    state.logStream = es;
  }

  function methodBadgeClass(m) {
    if (m === "GET" || m === "HEAD" || m === "PROPFIND" || m === "OPTIONS") return "badge-info";
    if (m === "PUT" || m === "POST" || m === "MKCOL" || m === "MOVE" || m === "COPY") return "badge-ok";
    if (m === "DELETE") return "badge-err";
    return "badge-neutral";
  }

  function statusBadgeClass(code) {
    if (code >= 200 && code < 300) return "badge-ok";
    if (code >= 300 && code < 400) return "badge-info";
    if (code >= 400 && code < 500) return "badge-warn";
    return "badge-err";
  }

  function renderLogs() {
    $("logCountBadge").textContent = String(state.logs.length);
    const filter = ($("logFilter").value || "").trim().toLowerCase();
    const list = state.logs.filter((l) => {
      if (!filter) return true;
      return (
        l.method.toLowerCase().includes(filter) ||
        l.path.toLowerCase().includes(filter) ||
        l.client_ip.toLowerCase().includes(filter) ||
        l.user.toLowerCase().includes(filter) ||
        String(l.status).includes(filter)
      );
    });

    const tbody = $("logsTableBody");
    if (list.length === 0) {
      tbody.innerHTML = `<tr><td colspan="7" class="empty-state">${filter ? "No log entries match your filter." : "No requests recorded yet. Start sharing and connect a device to see live activity."}</td></tr>`;
      return;
    }

    tbody.innerHTML = list
      .map(
        (l) => `
      <tr>
        <td class="mono small muted">${esc(formatTimeOnly(l.time))}</td>
        <td><span class="badge ${methodBadgeClass(l.method)}">${esc(l.method)}</span></td>
        <td class="mono small" style="word-break:break-all;">${esc(l.path)}</td>
        <td><span class="badge ${statusBadgeClass(l.status)}">${esc(l.status)}</span></td>
        <td class="small">${esc(l.user)}</td>
        <td class="mono small muted">${esc(l.client_ip)}</td>
        <td class="small muted">${esc(l.duration_ms)}ms</td>
      </tr>`
      )
      .join("");
  }

  // Event Wiring
  function wireEvents() {
    $("btnTheme").addEventListener("click", () => {
      const cur = document.documentElement.getAttribute("data-theme");
      applyTheme(cur === "dark" ? "light" : "dark");
    });

    $("btnModeSimple").addEventListener("click", () => applyMode("simple", true));
    $("btnModeAdvanced").addEventListener("click", () => applyMode("advanced", true));

    document.querySelectorAll(".nav-tab").forEach((btn) => {
      btn.addEventListener("click", () => switchTab(btn.dataset.tab));
    });

    $("btnToggleServer").addEventListener("click", toggleServer);
    $("btnRestartServer").addEventListener("click", restartServer);

    // Step 1: Folder(s)
    $("btnBrowseFolder").addEventListener("click", () => openFolderPicker($("inputSharedDir").value, "primary"));
    $("btnAddShareMount").addEventListener("click", () => {
      $("mountModalName").value = "";
      $("mountModalPath").value = "";
      $("mountModalReadOnly").checked = false;
      $("modalShareMount").classList.remove("hidden");
      setTimeout(() => $("mountModalName").focus(), 40);
    });
    $("btnMountModalBrowse").addEventListener("click", () => openFolderPicker($("mountModalPath").value, "mount"));
    $("btnSaveMountModal").addEventListener("click", async () => {
      const name = $("mountModalName").value.trim();
      const dir = $("mountModalPath").value.trim();
      const ro = $("mountModalReadOnly").checked;
      if (!name || !dir) return toast("Please enter both a display name and folder path", "error");
      const current = (state.config && state.config.shares) || [];
      let next = current.slice();
      if (next.length === 0 && state.config && state.config.shared_dir) {
        // Preserve existing primary shared folder as the first mount so users don't lose access to it!
        const primaryName = state.config.shared_dir.replace(/[\\/]+$/, "").split(/[\\/]/).pop() || "Shared";
        if (primaryName.toLowerCase() !== name.toLowerCase()) {
          next.push({ name: primaryName, path: state.config.shared_dir, read_only: false });
        }
      }
      next.push({ name, path: dir, read_only: ro });
      $("modalShareMount").classList.add("hidden");
      await saveSharesList(next, `Added shared folder /${name}`);
    });
    $("btnSaveFolder").addEventListener("click", async () => {
      const dir = $("inputSharedDir").value.trim();
      if (!dir) return toast("Please choose a folder path", "error");
      try {
        const data = await api("/api/config", {
          method: "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ shared_dir: dir, apply_now: true }),
        });
        state.config = data.config;
        state.status = data.status;
        renderAll();
        toast(data.restarted ? "Folder updated and server restarted" : "Shared folder saved", "success");
      } catch (err) {
        toast(err.message, "error");
      }
    });

    // Step 2: Simple Mode Access
    $("choiceOpen").addEventListener("click", () => {
      state.simpleAuthEnabled = false;
      renderSimpleAccessUI();
    });
    $("choiceProtected").addEventListener("click", () => {
      state.simpleAuthEnabled = true;
      renderSimpleAccessUI();
    });
    $("choiceReadWrite").addEventListener("click", () => {
      state.simpleReadOnly = false;
      renderSimpleAccessUI();
    });
    $("choiceReadOnly").addEventListener("click", () => {
      state.simpleReadOnly = true;
      renderSimpleAccessUI();
    });
    $("btnToggleSimplePw").addEventListener("click", () => {
      const inp = $("simplePassword");
      const show = inp.type === "password";
      inp.type = show ? "text" : "password";
      $("btnToggleSimplePw").textContent = show ? "Hide" : "Show";
    });
    $("btnGenSimplePw").addEventListener("click", () => {
      const pw = generatePassword(14);
      const inp = $("simplePassword");
      inp.value = pw;
      inp.type = "text";
      $("btnToggleSimplePw").textContent = "Hide";
      toast("Generated a strong password — copy it before saving if needed", "success");
    });

    $("btnSaveSimpleAccess").addEventListener("click", async () => {
      try {
        const data = await api("/api/simple-auth", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            auth_enabled: state.simpleAuthEnabled,
            read_only: state.simpleReadOnly,
            username: $("simpleUsername").value.trim(),
            password: $("simplePassword").value,
            apply_now: true,
          }),
        });
        state.config = data.config;
        state.status = data.status;
        $("simplePassword").value = "";
        renderAll();
        if (data.restart_error) {
          toast("Saved, but restart failed: " + data.restart_error, "error");
        } else {
          toast("Access settings applied!", "success");
        }
      } catch (err) {
        toast(err.message, "error");
      }
    });

    // Step 3: URLs, QR & Guides
    $("btnCopyDavUrl").addEventListener("click", () => {
      if (state.status) copyText(state.status.urls.primary_dav, "WebDAV URL copied");
    });
    $("btnOpenWebShare").addEventListener("click", () => {
      if (!state.status) return;
      if (!state.status.running) {
        toast("Press Start Sharing first to open the Web File Browser", "error");
        return;
      }
      const isLocal = window.location.hostname === "127.0.0.1" || window.location.hostname === "localhost";
      window.open(isLocal ? state.status.urls.local_browser : state.status.urls.primary_browser, "_blank", "noopener");
    });

    document.querySelectorAll("[data-qr]").forEach((btn) => {
      btn.addEventListener("click", () => {
        state.qrMode = btn.dataset.qr;
        document.querySelectorAll("[data-qr]").forEach((b) => b.classList.toggle("active", b === btn));
        renderQR();
      });
    });

    document.querySelectorAll("#guideTabs .pill-tab").forEach((btn) => {
      btn.addEventListener("click", () => {
        state.activeGuide = btn.dataset.guide;
        renderGuides();
      });
    });

    // Advanced Users & Auth Toggles
    $("chkAdvAuth").addEventListener("change", async () => {
      try {
        const data = await api("/api/config", {
          method: "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ auth_enabled: $("chkAdvAuth").checked, apply_now: true }),
        });
        state.config = data.config;
        state.status = data.status;
        renderAll();
        toast(data.restart_error || "Authentication setting updated", data.restart_error ? "error" : "success");
      } catch (err) {
        toast(err.message, "error");
      }
    });

    $("chkAdvReadOnly").addEventListener("change", async () => {
      try {
        const data = await api("/api/config", {
          method: "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ read_only: $("chkAdvReadOnly").checked, apply_now: true }),
        });
        state.config = data.config;
        state.status = data.status;
        renderAll();
        toast("Read-only setting updated", "success");
      } catch (err) {
        toast(err.message, "error");
      }
    });

    $("btnAddUser").addEventListener("click", () => openUserModal(null));
    $("btnGenUserPw").addEventListener("click", () => {
      const inp = $("userModalPass");
      inp.value = generatePassword(14);
      inp.type = "text";
    });
    $("btnSaveUserModal").addEventListener("click", async () => {
      const perm = $("userModalPermission").value;
      const quotaMB = parseInt($("userModalQuota").value, 10) || 0;
      try {
        const data = await api("/api/users", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            username: $("userModalName").value.trim(),
            password: $("userModalPass").value,
            permission: perm,
            read_only: perm === "readonly",
            quota_mb: quotaMB,
            sub_path: $("userModalSubPath").value.trim() || "/",
            apply_now: true,
          }),
        });
        state.config = data.config;
        state.status = data.status;
        $("modalUser").classList.add("hidden");
        renderAll();
        toast("User account saved", "success");
      } catch (err) {
        toast(err.message, "error");
      }
    });

    // Advanced Network & TLS
    $("btnSaveAdvNetwork").addEventListener("click", async () => {
      const port = parseInt($("advPort").value, 10);
      const maxUpload = parseInt($("advMaxUpload").value, 10) || 0;
      try {
        const data = await api("/api/config", {
          method: "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            host: $("advHost").value,
            port,
            prefix: $("advPrefix").value.trim() || "/dav",
            max_upload_mb: maxUpload,
            enable_web_browser: $("chkAdvWebBrowser").checked,
            show_hidden: $("chkAdvShowHidden").checked,
            trash_enabled: $("chkAdvTrash").checked,
            enable_cors: $("chkAdvCORS").checked,
            auto_start: $("chkAdvAutoStart").checked,
            apply_now: true,
          }),
        });
        state.config = data.config;
        state.status = data.status;
        renderAll();
        if (data.restart_error) {
          toast("Saved, but restart failed: " + data.restart_error, "error");
        } else {
          toast(data.restarted ? "Settings saved & server restarted" : "Network settings saved", "success");
        }
      } catch (err) {
        toast(err.message, "error");
      }
    });

    $("btnGenTLS").addEventListener("click", async () => {
      const btn = $("btnGenTLS");
      btn.disabled = true;
      try {
        const data = await api("/api/tls/generate", { method: "POST" });
        state.config = data.config;
        state.status = data.status;
        renderAll();
        toast("Self-signed HTTPS certificate generated and enabled!", "success");
      } catch (err) {
        toast(err.message, "error");
      } finally {
        btn.disabled = false;
      }
    });

    $("btnSaveTLS").addEventListener("click", async () => {
      try {
        const data = await api("/api/config", {
          method: "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            tls_enabled: $("chkAdvTLS").checked,
            tls_cert_file: $("advCertFile").value.trim(),
            tls_key_file: $("advKeyFile").value.trim(),
            apply_now: true,
          }),
        });
        state.config = data.config;
        state.status = data.status;
        renderAll();
        toast(data.restart_error || "TLS settings saved", data.restart_error ? "error" : "success");
      } catch (err) {
        toast(err.message, "error");
      }
    });

    // IP Access Control & Bandwidth Throttling
    const parseRuleLines = (raw) =>
      String(raw || "")
        .split(/[\n,;]+/)
        .map((s) => s.trim())
        .filter(Boolean);

    $("btnPresetLANOnly").addEventListener("click", () => {
      $("advIPAllowlist").value = [
        "127.0.0.0/8",
        "10.0.0.0/8",
        "172.16.0.0/12",
        "192.168.0.0/16",
        "::1/128",
        "fc00::/7",
      ].join("\n");
      toast("Filled private LAN subnets — click Save & Apply Rules to activate");
    });

    $("btnSaveAccessControl").addEventListener("click", async () => {
      try {
        const data = await api("/api/config", {
          method: "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            ip_allowlist: parseRuleLines($("advIPAllowlist").value),
            ip_denylist: parseRuleLines($("advIPDenylist").value),
            bandwidth_limit_kbps: parseInt($("advBandwidthLimit").value, 10) || 0,
            apply_now: true,
          }),
        });
        state.config = data.config;
        state.status = data.status;
        renderAll();
        toast(data.restart_error || "IP access & bandwidth rules saved!", data.restart_error ? "error" : "success");
      } catch (err) {
        toast(err.message, "error");
      }
    });

    // Brute-force rate limiting controls
    $("btnSaveRateLimit").addEventListener("click", async () => {
      try {
        const data = await api("/api/config", {
          method: "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            rate_limit_enabled: $("chkAdvRateLimit").checked,
            rate_limit_max_attempts: parseInt($("advRateMax").value, 10) || 10,
            rate_limit_window_min: parseInt($("advRateWindow").value, 10) || 5,
            apply_now: false,
          }),
        });
        state.config = data.config;
        renderAll();
        loadRateLimitStatus();
        toast("Brute-force protection settings saved", "success");
      } catch (err) {
        toast(err.message, "error");
      }
    });
    $("btnClearBlockedIPs").addEventListener("click", async () => {
      try {
        await api("/api/security/ratelimit/clear", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ ip: "" }),
        });
        toast("Cleared all blocked IPs", "success");
        loadRateLimitStatus();
      } catch (err) {
        toast(err.message, "error");
      }
    });

    // Software Update controls
    $("btnHeaderUpdate").addEventListener("click", () => {
      if (state.update && state.update.update_available) {
        state.updateDismissed = false;
        renderUpdateUI();
        applyUpdate();
      } else {
        checkForUpdates(false);
      }
    });
    $("btnBannerUpdateNow").addEventListener("click", applyUpdate);
    $("btnDismissUpdate").addEventListener("click", () => {
      state.updateDismissed = true;
      renderUpdateUI();
    });
    $("btnAdvCheckUpdate").addEventListener("click", () => checkForUpdates(false));
    $("btnAdvApplyUpdate").addEventListener("click", applyUpdate);

    $("chkAdvCheckUpdates").addEventListener("change", async () => {
      try {
        const data = await api("/api/config", {
          method: "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ check_updates: $("chkAdvCheckUpdates").checked }),
        });
        state.config = data.config;
        toast("Update check preference saved", "success");
      } catch (err) {
        toast(err.message, "error");
      }
    });

    $("chkAdvAutoUpdate").addEventListener("change", async () => {
      const enabled = $("chkAdvAutoUpdate").checked;
      try {
        const data = await api("/api/config", {
          method: "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            auto_update: enabled,
            check_updates: enabled ? true : $("chkAdvCheckUpdates").checked,
          }),
        });
        state.config = data.config;
        renderAll();
        toast(enabled ? "Automatic updates enabled" : "Automatic updates disabled", "success");
      } catch (err) {
        toast(err.message, "error");
      }
    });

    // Background Service controls (Simple + Advanced)
    $("btnSimpleInstallService").addEventListener("click", installBackgroundService);
    $("btnSimpleUninstallService").addEventListener("click", uninstallBackgroundService);
    $("btnAdvInstallService").addEventListener("click", installBackgroundService);
    $("btnAdvUninstallService").addEventListener("click", uninstallBackgroundService);
    $("btnAdvRefreshService").addEventListener("click", async () => {
      try {
        const data = await api("/api/service/status");
        state.service = data.service;
        renderServiceUI();
        toast("Service status refreshed", "success");
      } catch (err) {
        toast(err.message, "error");
      }
    });
    $("btnCopyServiceCli").addEventListener("click", () => {
      copyText($("advServiceCliCmd").textContent, "CLI command copied");
    });

    // Import config
    $("btnImportConfig").addEventListener("click", () => $("importConfigInput").click());
    $("importConfigInput").addEventListener("change", async (e) => {
      const file = e.target.files[0];
      if (!file) return;
      try {
        const text = await file.text();
        const data = await api("/api/config/import", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: text,
        });
        state.config = data.config;
        state.status = data.status;
        renderAll();
        toast("Configuration imported successfully", "success");
      } catch (err) {
        toast("Import failed: " + err.message, "error");
      } finally {
        e.target.value = "";
      }
    });

    // Folder Picker controls
    $("btnPickerUp").addEventListener("click", () => {
      if (state.pickerParent) browseLocalFolder(state.pickerParent);
    });
    $("btnPickerGo").addEventListener("click", () => browseLocalFolder($("pickerPathInput").value));
    $("pickerPathInput").addEventListener("keydown", (e) => {
      if (e.key === "Enter") browseLocalFolder($("pickerPathInput").value);
    });
    $("btnPickerNewFolder").addEventListener("click", async () => {
      const name = prompt("New folder name:");
      if (!name || !name.trim()) return;
      try {
        const data = await api("/api/fs/mkdir", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ parent: state.pickerPath, name: name.trim() }),
        });
        toast("Folder created", "success");
        browseLocalFolder(data.path);
      } catch (err) {
        toast(err.message, "error");
      }
    });
    $("btnPickerSelect").addEventListener("click", async () => {
      $("modalFolderPicker").classList.add("hidden");
      if (state.pickerTarget === "mount") {
        $("mountModalPath").value = state.pickerPath;
        if (!$("mountModalName").value.trim()) {
          const base = state.pickerPath.replace(/[\\/]+$/, "").split(/[\\/]/).pop() || "Shared";
          $("mountModalName").value = base;
        }
        return;
      }
      $("inputSharedDir").value = state.pickerPath;
      try {
        const data = await api("/api/config", {
          method: "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ shared_dir: state.pickerPath, apply_now: true }),
        });
        state.config = data.config;
        state.status = data.status;
        renderAll();
        toast("Shared folder updated!", "success");
      } catch (err) {
        toast(err.message, "error");
      }
    });

    // Files sub-tabs (Files, Share Links, Recycle Bin)
    document.querySelectorAll("[data-subtab]").forEach((btn) => {
      btn.addEventListener("click", () => switchFilesSubTab(btn.dataset.subtab));
    });

    // File Browser controls
    $("btnFbViewList").addEventListener("click", () => setFbViewMode("list"));
    $("btnFbViewGrid").addEventListener("click", () => setFbViewMode("grid"));
    $("fbSearch").addEventListener("input", renderFileTable);
    $("btnFbRefresh").addEventListener("click", () => loadFiles(state.fbPath));
    $("btnFbUpload").addEventListener("click", () => $("fbFileInput").click());
    $("btnFbUploadFolder").addEventListener("click", () => $("fbFolderInput").click());
    $("fbFileInput").addEventListener("change", (e) => {
      uploadFileItems(Array.from(e.target.files || []).map((f) => ({ file: f, relPath: f.name })));
      e.target.value = "";
    });
    $("fbFolderInput").addEventListener("change", (e) => {
      uploadFileItems(Array.from(e.target.files || []).map((f) => ({ file: f, relPath: f.webkitRelativePath || f.name })));
      e.target.value = "";
    });
    $("btnFbNewFolder").addEventListener("click", async () => {
      const name = prompt("New folder name:");
      if (!name || !name.trim()) return;
      try {
        await api("/api/files/mkdir", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ path: state.fbPath, name: name.trim() }),
        });
        toast("Folder created", "success");
        loadFiles(state.fbPath);
      } catch (err) {
        toast(err.message, "error");
      }
    });

    $("fbSelectAll").addEventListener("change", (e) => {
      state.fbSelected.clear();
      if (e.target.checked) {
        for (const item of filteredFbEntries()) state.fbSelected.add(item.path);
      }
      renderFileTable();
      updateFbBulkBar();
    });
    $("btnFbBulkZip").addEventListener("click", () => triggerAdminZip(Array.from(state.fbSelected)));
    $("btnFbBulkClear").addEventListener("click", () => {
      state.fbSelected.clear();
      $("fbSelectAll").checked = false;
      renderFileTable();
      updateFbBulkBar();
    });
    $("btnFbBulkDelete").addEventListener("click", async () => {
      const paths = Array.from(state.fbSelected);
      if (paths.length === 0) return;
      const useTrash = state.config && state.config.trash_enabled;
      if (!confirm(`${useTrash ? "Move" : "Permanently delete"} ${paths.length} selected item(s)?`)) return;
      try {
        const data = await api("/api/files/delete", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ paths }),
        });
        state.trashCount = data.trash_count ?? state.trashCount;
        $("trashCountPill").textContent = `(${state.trashCount})`;
        toast(data.trashed ? `Moved ${paths.length} item(s) to Recycle Bin` : `Deleted ${paths.length} item(s)`, "success");
        loadFiles(state.fbPath);
      } catch (err) {
        toast(err.message, "error");
      }
    });

    const dz = $("fbDropzone");
    dz.addEventListener("click", (e) => {
      if (e.target && e.target.id === "btnFbCancelUpload") return;
      $("fbFileInput").click();
    });
    $("btnFbCancelUpload").addEventListener("click", (e) => {
      e.stopPropagation();
      if (activeFbUploadAbort) activeFbUploadAbort();
    });
    dz.addEventListener("dragover", (e) => {
      e.preventDefault();
      dz.classList.add("dragover");
    });
    dz.addEventListener("dragleave", () => dz.classList.remove("dragover"));
    dz.addEventListener("drop", async (e) => {
      e.preventDefault();
      dz.classList.remove("dragover");
      const items = await collectDroppedItems(e.dataTransfer);
      uploadFileItems(items);
    });

    // Share Links modal & view controls
    $("btnRefreshLinks").addEventListener("click", loadShareLinks);
    $("btnConfirmCreateLink").addEventListener("click", async () => {
      try {
        const data = await api("/api/shares", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            path: state.creatingLinkPath,
            expires_in_hours: parseInt($("linkExpiresSelect").value, 10) || 0,
            max_downloads: parseInt($("linkMaxDownloads").value, 10) || 0,
            password: $("linkPasswordInput").value,
          }),
        });
        $("linkFormStep").classList.add("hidden");
        $("linkResultStep").classList.remove("hidden");
        $("btnConfirmCreateLink").classList.add("hidden");
        $("createdLinkUrl").textContent = data.url;
        $("btnOpenCreatedLink").href = data.url;
        $("createdLinkQR").innerHTML = window.EasyQR.renderSVG(data.url, 160);
        state.shareLinkCount++;
        $("linksCountPill").textContent = `(${state.shareLinkCount})`;
        toast("Temporary share link created!", "success");
      } catch (err) {
        toast(err.message, "error");
      }
    });
    $("btnCopyCreatedLink").addEventListener("click", () => {
      copyText($("createdLinkUrl").textContent, "Share link copied");
    });

    // Trash controls
    $("btnRefreshTrash").addEventListener("click", loadTrash);
    $("btnEmptyTrash").addEventListener("click", async () => {
      if (!confirm("Permanently empty the Recycle Bin? All trashed items will be lost forever.")) return;
      try {
        await api("/api/trash/empty", { method: "POST" });
        state.trashCount = 0;
        $("trashCountPill").textContent = "(0)";
        toast("Recycle Bin emptied", "success");
        loadTrash();
      } catch (err) {
        toast(err.message, "error");
      }
    });

    // Preview gallery keyboard & button nav
    $("btnPreviewPrev").addEventListener("click", () => renderPreviewAt(state.galleryIdx - 1, "/api/files/download"));
    $("btnPreviewNext").addEventListener("click", () => renderPreviewAt(state.galleryIdx + 1, "/api/files/download"));

    // Logs controls
    $("logFilter").addEventListener("input", renderLogs);
    $("btnClearLogs").addEventListener("click", async () => {
      try {
        await api("/api/logs", { method: "DELETE" });
        state.logs = [];
        renderLogs();
        toast("Activity log cleared", "success");
      } catch (err) {
        toast(err.message, "error");
      }
    });

    // Modal closing
    document.querySelectorAll("[data-close]").forEach((btn) => {
      btn.addEventListener("click", () => $(btn.dataset.close).classList.add("hidden"));
    });
    document.querySelectorAll(".modal-backdrop").forEach((bg) => {
      bg.addEventListener("click", (e) => {
        if (e.target === bg) bg.classList.add("hidden");
      });
    });
    document.addEventListener("keydown", (e) => {
      if (e.key === "Escape") {
        document.querySelectorAll(".modal-backdrop").forEach((bg) => bg.classList.add("hidden"));
      } else if (!$("modalPreview").classList.contains("hidden")) {
        if (e.key === "ArrowLeft") renderPreviewAt(state.galleryIdx - 1, "/api/files/download");
        if (e.key === "ArrowRight") renderPreviewAt(state.galleryIdx + 1, "/api/files/download");
      }
    });
  }

  async function init() {
    initTheme();
    wireEvents();
    setFbViewMode(state.fbViewMode);
    await refreshStatus();
    if (state.config && state.config.ui_mode) {
      applyMode(state.config.ui_mode, false);
    }
    await loadLogs();
    connectLogStream();
    // Refresh uptime and stats every 5 seconds while running.
    setInterval(() => {
      if (state.status && state.status.running) refreshStatus();
    }, 5000);
  }

  init();
})();
