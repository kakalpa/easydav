(function () {
  "use strict";

  const state = {
    path: "/",
    entries: [],
    readOnly: true,
    uploadOnly: false,
    dirReadOnly: true,
    isVirtualRoot: false,
    trashEnabled: true,
    quotaMB: 0,
    usedBytes: 0,
    davPrefix: "/dav",
    dropBoxUploaded: [],
    user: "guest",
    viewMode: localStorage.getItem("easydav-share-view") || "list",
    selected: new Set(),
    galleryItems: [],
    galleryIdx: -1,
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
    const el = document.createElement("div");
    el.className = "toast" + (type ? " " + type : "");
    el.textContent = msg;
    $("toastContainer").appendChild(el);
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
    } catch {}
    if (!res.ok) {
      throw new Error((data && data.error) || `Request failed (${res.status})`);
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

  function setViewMode(mode) {
    state.viewMode = mode === "grid" ? "grid" : "list";
    localStorage.setItem("easydav-share-view", state.viewMode);
    $("btnShareViewList").classList.toggle("active", state.viewMode === "list");
    $("btnShareViewGrid").classList.toggle("active", state.viewMode === "grid");
    $("shareListWrap").classList.toggle("hidden", state.viewMode !== "list");
    $("shareGridWrap").classList.toggle("hidden", state.viewMode !== "grid");
    renderEntries();
  }

  function updateWriteControls() {
    const ro = state.readOnly || state.dirReadOnly || state.isVirtualRoot;
    document.querySelectorAll(".write-only").forEach((el) => {
      el.classList.toggle("hidden", ro);
    });
  }

  function updateBulkBar() {
    const count = state.selected.size;
    $("shareBulkBar").classList.toggle("hidden", count === 0);
    $("shareBulkCount").textContent = `${count} item${count === 1 ? "" : "s"} selected`;
    const canDelete = !(state.readOnly || state.dirReadOnly || state.isVirtualRoot);
    $("btnShareBulkDelete").classList.toggle("hidden", !canDelete);
  }

  function triggerZipDownload(paths) {
    if (!paths || paths.length === 0) return;
    const form = document.createElement("form");
    form.method = "POST";
    form.action = "/_ui/api/zip";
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

  async function loadInfo() {
    const info = await api("/_ui/api/info");
    state.readOnly = !!info.read_only;
    state.uploadOnly = !!info.upload_only;
    state.trashEnabled = !!info.trash_enabled;
    state.quotaMB = info.quota_mb || 0;
    state.usedBytes = info.used_bytes || 0;
    state.davPrefix = info.dav_prefix || "/dav";
    state.user = info.user || "guest";
    $("shareSubtitle").textContent = info.auth_enabled
      ? `Signed in as ${state.user}`
      : "Open local network share";
    const badge = $("shareRoleBadge");
    if (state.uploadOnly) {
      badge.textContent = "📥 Drop Box (Upload-Only)";
      badge.className = "badge badge-info";
    } else if (state.readOnly) {
      badge.textContent = "Read-Only";
      badge.className = "badge badge-warn";
    } else {
      badge.textContent = "Read & Write";
      badge.className = "badge badge-ok";
    }
    const qBadge = $("shareQuotaBadge");
    if (state.quotaMB > 0) {
      qBadge.textContent = `${formatBytes(state.usedBytes)} / ${state.quotaMB} MB`;
      qBadge.classList.remove("hidden");
    } else {
      qBadge.classList.add("hidden");
    }
    $("dropBoxBanner").classList.toggle("hidden", !state.uploadOnly);
    if (state.uploadOnly) {
      $("shareListWrap").classList.add("hidden");
      $("shareGridWrap").classList.add("hidden");
      $("shareSearch").classList.add("hidden");
      $("btnShareViewList").parentElement.classList.add("hidden");
      $("btnShareNewFolder").classList.add("hidden");
      $("shareBreadcrumbs").innerHTML = `<span class="crumb-btn">📥 Drop Box Inbox</span>`;
    }
    updateWriteControls();
  }

  async function loadDir(relPath) {
    if (state.uploadOnly) {
      state.dirReadOnly = false;
      state.isVirtualRoot = false;
      updateWriteControls();
      return;
    }
    try {
      const data = await api(`/_ui/api/list?path=${encodeURIComponent(relPath || "/")}`);
      state.path = data.path || "/";
      state.entries = data.entries || [];
      state.dirReadOnly = !!data.read_only;
      state.isVirtualRoot = !!data.is_virtual_root;
      state.selected.clear();
      $("shareSelectAll").checked = false;
      updateWriteControls();
      updateBulkBar();
      renderBreadcrumbs();
      renderEntries();
    } catch (err) {
      $("shareTableBody").innerHTML = `<tr><td colspan="5" class="empty-state">${esc(err.message)}</td></tr>`;
    }
  }

  function renderBreadcrumbs() {
    const parts = state.path.split("/").filter(Boolean);
    let html = `<button type="button" class="crumb-btn" data-path="/">Home</button>`;
    let acc = "";
    for (const p of parts) {
      acc += "/" + p;
      html += `<span class="muted">/</span><button type="button" class="crumb-btn" data-path="${esc(acc)}">${esc(p)}</button>`;
    }
    const el = $("shareBreadcrumbs");
    el.innerHTML = html;
    el.querySelectorAll("[data-path]").forEach((btn) => {
      btn.addEventListener("click", () => loadDir(btn.dataset.path));
    });
  }

  function filteredEntries() {
    const q = ($("shareSearch").value || "").trim().toLowerCase();
    return state.entries.filter((e) => !q || e.name.toLowerCase().includes(q));
  }

  function directStreamURL(relPath) {
    const base = state.davPrefix === "/" ? "" : state.davPrefix;
    const encoded = String(relPath || "/")
      .split("/")
      .map((seg) => encodeURIComponent(seg))
      .join("/");
    return base + encoded;
  }

  function renderEntries() {
    const list = filteredEntries();
    const canWrite = !(state.readOnly || state.dirReadOnly || state.isVirtualRoot);

    if (state.viewMode === "grid") {
      const wrap = $("shareGridWrap");
      if (list.length === 0) {
        wrap.innerHTML = `<div class="empty-state" style="grid-column: 1 / -1;">This folder is empty.</div>`;
        return;
      }
      wrap.innerHTML = list
        .map((e) => {
          const checked = state.selected.has(e.path);
          const thumb =
            e.preview_kind === "image"
              ? `<img src="/_ui/api/download?path=${encodeURIComponent(e.path)}" alt="${esc(e.name)}" loading="lazy">`
              : `<span>${fileIcon(e)}</span>`;
          return `
          <div class="grid-card ${checked ? "selected" : ""}">
            <input type="checkbox" class="grid-check" data-select="${esc(e.path)}" ${checked ? "checked" : ""}>
            <div class="grid-thumb" data-open="${esc(e.path)}" data-dir="${e.is_dir ? "1" : "0"}">${thumb}</div>
            <div class="grid-meta">
              <div class="grid-name" data-open="${esc(e.path)}" data-dir="${e.is_dir ? "1" : "0"}" title="${esc(e.name)}">${esc(e.name)}</div>
              <div class="grid-sub">
                <span>${e.is_dir ? "Folder" : formatBytes(e.size)}</span>
                <span>${formatDate(e.mod_time)}</span>
              </div>
              <div class="grid-actions">
                ${
                  e.is_dir
                    ? `<a class="btn btn-sm" href="/_ui/api/zip?path=${encodeURIComponent(e.path)}">ZIP</a>`
                    : `${e.preview_kind === "video" || e.preview_kind === "audio" ? `<a class="btn btn-sm btn-primary" href="${esc(directStreamURL(e.path))}">Stream</a>` : ""}<a class="btn btn-sm" href="/_ui/api/download?path=${encodeURIComponent(e.path)}&dl=1" download>Download</a>`
                }
                ${canWrite ? `<button type="button" class="btn btn-sm btn-danger" data-delete="${esc(e.path)}" data-name="${esc(e.name)}">Delete</button>` : ""}
              </div>
            </div>
          </div>`;
        })
        .join("");
      bindEntryActions(wrap);
      return;
    }

    const tbody = $("shareTableBody");
    if (list.length === 0) {
      tbody.innerHTML = `<tr><td colspan="5" class="empty-state">This folder is empty.</td></tr>`;
      return;
    }

    tbody.innerHTML = list
      .map(
        (e) => `
      <tr>
        <td class="checkbox-cell"><input type="checkbox" data-select="${esc(e.path)}" ${state.selected.has(e.path) ? "checked" : ""}></td>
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
            ${
              e.is_dir
                ? `<a class="btn btn-sm" href="/_ui/api/zip?path=${encodeURIComponent(e.path)}">ZIP</a>`
                : `${e.preview_kind === "video" || e.preview_kind === "audio" ? `<a class="btn btn-sm btn-primary" href="${esc(directStreamURL(e.path))}">Stream</a>` : ""}<a class="btn btn-sm" href="/_ui/api/download?path=${encodeURIComponent(e.path)}&dl=1" download>Download</a>`
            }
            ${canWrite ? `<button type="button" class="btn btn-sm" data-rename="${esc(e.path)}" data-name="${esc(e.name)}">Rename</button>` : ""}
            ${canWrite ? `<button type="button" class="btn btn-sm btn-danger" data-delete="${esc(e.path)}" data-name="${esc(e.name)}">Delete</button>` : ""}
          </div>
        </td>
      </tr>`
      )
      .join("");
    bindEntryActions(tbody);
  }

  function bindEntryActions(root) {
    root.querySelectorAll("[data-select]").forEach((cb) => {
      cb.addEventListener("change", () => {
        if (cb.checked) state.selected.add(cb.dataset.select);
        else state.selected.delete(cb.dataset.select);
        if (cb.closest(".grid-card")) cb.closest(".grid-card").classList.toggle("selected", cb.checked);
        updateBulkBar();
      });
    });

    root.querySelectorAll("[data-open]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const p = btn.dataset.open;
        if (btn.dataset.dir === "1") {
          loadDir(p);
        } else {
          const entry = state.entries.find((x) => x.path === p);
          if (entry) openPreview(entry);
        }
      });
    });

    root.querySelectorAll("[data-rename]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const nextName = prompt("Rename to:", btn.dataset.name);
        if (!nextName || nextName.trim() === btn.dataset.name) return;
        try {
          await api("/_ui/api/rename", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ path: btn.dataset.rename, new_name: nextName.trim() }),
          });
          toast("Renamed", "success");
          loadDir(state.path);
        } catch (err) {
          toast(err.message, "error");
        }
      });
    });

    root.querySelectorAll("[data-delete]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const verb = state.trashEnabled ? "Move to Trash" : "Permanently delete";
        if (!confirm(`${verb}: "${btn.dataset.name}"?`)) return;
        try {
          await api("/_ui/api/delete", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ path: btn.dataset.delete }),
          });
          toast(state.trashEnabled ? `Moved "${btn.dataset.name}" to Trash` : `Deleted "${btn.dataset.name}"`, "success");
          loadDir(state.path);
        } catch (err) {
          toast(err.message, "error");
        }
      });
    });
  }

  let activeShareUploadAbort = null;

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

  // Raw binary streaming PUT upload (zero multipart framing overhead) with live speed & ETA
  async function uploadItems(items) {
    if (!items || items.length === 0 || state.readOnly || state.dirReadOnly || state.isVirtualRoot) return;
    const totalBytes = items.reduce((sum, it) => sum + (it.file ? it.file.size : 0), 0);
    const wrap = $("shareProgressWrap");
    const bar = $("shareProgressBar");
    const statusRow = $("shareUploadStatusRow");
    const statusText = $("shareUploadStatusText");

    wrap.classList.remove("hidden");
    statusRow.classList.remove("hidden");
    bar.style.width = "0%";

    let cancelled = false;
    const activeXHRs = new Set();
    activeShareUploadAbort = () => {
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
    const uploadedNames = [];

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
          `/_ui/api/raw?path=${encodeURIComponent(state.path)}&name=${encodeURIComponent(relName)}`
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
            try {
              const parsed = JSON.parse(xhr.responseText);
              if (parsed && Array.isArray(parsed.uploaded)) uploadedNames.push(...parsed.uploaded);
              else uploadedNames.push(relName);
            } catch {
              uploadedNames.push(relName);
            }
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

    activeShareUploadAbort = null;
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

    if (state.uploadOnly) {
      if (uploadedNames.length > 0) {
        state.dropBoxUploaded.push(...uploadedNames);
        $("dropBoxLogWrap").classList.remove("hidden");
        $("dropBoxUploadedList").innerHTML = state.dropBoxUploaded
          .map((n) => `<li>✅ <code>${esc(n)}</code></li>`)
          .join("");
      }
      loadInfo();
    } else {
      loadInfo();
      loadDir(state.path);
    }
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

  async function openPreview(entry) {
    state.galleryItems = filteredEntries().filter((e) => !e.is_dir);
    state.galleryIdx = state.galleryItems.findIndex((e) => e.path === entry.path);
    renderPreviewAt(state.galleryIdx);
    $("modalPreview").classList.remove("hidden");
  }

  async function renderPreviewAt(idx) {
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

    const rawUrl = `/_ui/api/download?path=${encodeURIComponent(entry.path)}`;
    $("previewTitle").textContent = entry.name;
    $("previewDownloadBtn").href = `${rawUrl}&dl=1`;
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
        const pre = document.createElement("pre");
        pre.textContent = text.length > 200000 ? text.slice(0, 200000) + "\n\n… (truncated)" : text;
        box.innerHTML = "";
        box.appendChild(pre);
      } catch {
        box.innerHTML = `<div class="muted" style="padding:24px;">Could not load preview.</div>`;
      }
    } else {
      box.innerHTML = `<div class="empty-state">Preview isn't available for this file type (${formatBytes(entry.size)}).<br><br>Click <strong>Download</strong> above to save it.</div>`;
    }
  }

  function wireEvents() {
    $("btnTheme").addEventListener("click", () => {
      const cur = document.documentElement.getAttribute("data-theme");
      applyTheme(cur === "dark" ? "light" : "dark");
    });
    $("btnShareViewList").addEventListener("click", () => setViewMode("list"));
    $("btnShareViewGrid").addEventListener("click", () => setViewMode("grid"));
    $("shareSearch").addEventListener("input", renderEntries);
    $("btnShareRefresh").addEventListener("click", () => loadDir(state.path));
    $("btnShareUpload").addEventListener("click", () => $("shareFileInput").click());
    $("btnShareUploadFolder").addEventListener("click", () => $("shareFolderInput").click());

    $("shareFileInput").addEventListener("change", (e) => {
      uploadItems(Array.from(e.target.files || []).map((f) => ({ file: f, relPath: f.name })));
      e.target.value = "";
    });
    $("shareFolderInput").addEventListener("change", (e) => {
      uploadItems(Array.from(e.target.files || []).map((f) => ({ file: f, relPath: f.webkitRelativePath || f.name })));
      e.target.value = "";
    });

    $("btnShareNewFolder").addEventListener("click", async () => {
      const name = prompt("New folder name:");
      if (!name || !name.trim()) return;
      try {
        await api("/_ui/api/mkdir", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ path: state.path, name: name.trim() }),
        });
        toast("Folder created", "success");
        loadDir(state.path);
      } catch (err) {
        toast(err.message, "error");
      }
    });

    $("shareSelectAll").addEventListener("change", (e) => {
      state.selected.clear();
      if (e.target.checked) {
        for (const item of filteredEntries()) state.selected.add(item.path);
      }
      renderEntries();
      updateBulkBar();
    });
    $("btnShareBulkZip").addEventListener("click", () => triggerZipDownload(Array.from(state.selected)));
    $("btnShareBulkClear").addEventListener("click", () => {
      state.selected.clear();
      $("shareSelectAll").checked = false;
      renderEntries();
      updateBulkBar();
    });
    $("btnShareBulkDelete").addEventListener("click", async () => {
      const paths = Array.from(state.selected);
      if (paths.length === 0) return;
      const verb = state.trashEnabled ? "Move" : "Permanently delete";
      if (!confirm(`${verb} ${paths.length} selected item(s)?`)) return;
      try {
        await api("/_ui/api/delete", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ paths }),
        });
        toast(state.trashEnabled ? `Moved ${paths.length} item(s) to Trash` : `Deleted ${paths.length} item(s)`, "success");
        loadDir(state.path);
      } catch (err) {
        toast(err.message, "error");
      }
    });

    const dz = $("shareDropzone");
    dz.addEventListener("click", (e) => {
      if (e.target && e.target.id === "btnShareCancelUpload") return;
      $("shareFileInput").click();
    });
    $("btnShareCancelUpload").addEventListener("click", (e) => {
      e.stopPropagation();
      if (activeShareUploadAbort) activeShareUploadAbort();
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
      uploadItems(items);
    });

    $("btnPreviewPrev").addEventListener("click", () => renderPreviewAt(state.galleryIdx - 1));
    $("btnPreviewNext").addEventListener("click", () => renderPreviewAt(state.galleryIdx + 1));
    $("btnClosePreview").addEventListener("click", () => $("modalPreview").classList.add("hidden"));
    $("modalPreview").addEventListener("click", (e) => {
      if (e.target === $("modalPreview")) $("modalPreview").classList.add("hidden");
    });
    document.addEventListener("keydown", (e) => {
      if ($("modalPreview").classList.contains("hidden")) return;
      if (e.key === "Escape") $("modalPreview").classList.add("hidden");
      if (e.key === "ArrowLeft") renderPreviewAt(state.galleryIdx - 1);
      if (e.key === "ArrowRight") renderPreviewAt(state.galleryIdx + 1);
    });
  }

  async function init() {
    initTheme();
    wireEvents();
    setViewMode(state.viewMode);
    try {
      await loadInfo();
      await loadDir("/");
    } catch (err) {
      toast(err.message, "error");
    }
  }

  init();
})();
