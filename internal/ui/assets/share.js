(function () {
  "use strict";

  const state = {
    path: "/",
    entries: [],
    readOnly: true,
    user: "guest",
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

  async function loadInfo() {
    const info = await api("/_ui/api/info");
    state.readOnly = !!info.read_only;
    state.user = info.user || "guest";
    $("shareSubtitle").textContent = info.auth_enabled
      ? `Signed in as ${state.user}`
      : "Open local network share";
    const badge = $("shareRoleBadge");
    badge.textContent = state.readOnly ? "Read-Only" : "Read & Write";
    badge.className = "badge " + (state.readOnly ? "badge-warn" : "badge-ok");
    document.querySelectorAll(".write-only").forEach((el) => {
      el.classList.toggle("hidden", state.readOnly);
    });
  }

  async function loadDir(relPath) {
    try {
      const data = await api(`/_ui/api/list?path=${encodeURIComponent(relPath || "/")}`);
      state.path = data.path || "/";
      state.entries = data.entries || [];
      renderBreadcrumbs();
      renderTable();
    } catch (err) {
      $("shareTableBody").innerHTML = `<tr><td colspan="4" class="empty-state">${esc(err.message)}</td></tr>`;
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

  function renderTable() {
    const q = ($("shareSearch").value || "").trim().toLowerCase();
    const list = state.entries.filter((e) => !q || e.name.toLowerCase().includes(q));
    const tbody = $("shareTableBody");
    if (list.length === 0) {
      tbody.innerHTML = `<tr><td colspan="4" class="empty-state">${q ? "No matching files." : "This folder is empty."}</td></tr>`;
      return;
    }

    tbody.innerHTML = list
      .map(
        (e) => `
      <tr>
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
            ${!e.is_dir ? `<a class="btn btn-sm" href="/_ui/api/download?path=${encodeURIComponent(e.path)}&dl=1" download>Download</a>` : ""}
            ${!state.readOnly ? `<button type="button" class="btn btn-sm" data-rename="${esc(e.path)}" data-name="${esc(e.name)}">Rename</button>` : ""}
            ${!state.readOnly ? `<button type="button" class="btn btn-sm btn-danger" data-delete="${esc(e.path)}" data-name="${esc(e.name)}">Delete</button>` : ""}
          </div>
        </td>
      </tr>`
      )
      .join("");

    tbody.querySelectorAll("[data-open]").forEach((btn) => {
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

    tbody.querySelectorAll("[data-rename]").forEach((btn) => {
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

    tbody.querySelectorAll("[data-delete]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        if (!confirm(`Delete "${btn.dataset.name}"?`)) return;
        try {
          await api("/_ui/api/delete", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ path: btn.dataset.delete }),
          });
          toast(`Deleted "${btn.dataset.name}"`, "success");
          loadDir(state.path);
        } catch (err) {
          toast(err.message, "error");
        }
      });
    });
  }

  function uploadFiles(files) {
    if (!files || files.length === 0 || state.readOnly) return;
    const fd = new FormData();
    for (const f of files) fd.append("file", f, f.name);

    const wrap = $("shareProgressWrap");
    const bar = $("shareProgressBar");
    wrap.classList.remove("hidden");
    bar.style.width = "0%";

    const xhr = new XMLHttpRequest();
    xhr.open("POST", `/_ui/api/upload?path=${encodeURIComponent(state.path)}`);
    xhr.upload.onprogress = (ev) => {
      if (ev.lengthComputable) bar.style.width = Math.round((ev.loaded / ev.total) * 100) + "%";
    };
    xhr.onload = () => {
      wrap.classList.add("hidden");
      if (xhr.status >= 200 && xhr.status < 300) {
        toast(`Uploaded ${files.length} file${files.length > 1 ? "s" : ""}`, "success");
        loadDir(state.path);
      } else {
        let msg = "Upload failed";
        try {
          msg = JSON.parse(xhr.responseText).error || msg;
        } catch {}
        toast(msg, "error");
      }
    };
    xhr.onerror = () => {
      wrap.classList.add("hidden");
      toast("Network error while uploading", "error");
    };
    xhr.send(fd);
  }

  async function openPreview(entry) {
    const rawUrl = `/_ui/api/download?path=${encodeURIComponent(entry.path)}`;
    $("previewTitle").textContent = entry.name;
    $("previewDownloadBtn").href = `${rawUrl}&dl=1`;
    const box = $("previewBox");
    box.innerHTML = `<div class="muted" style="padding:24px;">Loading preview…</div>`;
    $("modalPreview").classList.remove("hidden");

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
    $("shareSearch").addEventListener("input", renderTable);
    $("btnShareRefresh").addEventListener("click", () => loadDir(state.path));
    $("btnShareUpload").addEventListener("click", () => $("shareFileInput").click());
    $("shareFileInput").addEventListener("change", (e) => {
      uploadFiles(e.target.files);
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

    const dz = $("shareDropzone");
    dz.addEventListener("click", () => $("shareFileInput").click());
    dz.addEventListener("dragover", (e) => {
      e.preventDefault();
      dz.classList.add("dragover");
    });
    dz.addEventListener("dragleave", () => dz.classList.remove("dragover"));
    dz.addEventListener("drop", (e) => {
      e.preventDefault();
      dz.classList.remove("dragover");
      if (e.dataTransfer && e.dataTransfer.files) uploadFiles(e.dataTransfer.files);
    });

    $("btnClosePreview").addEventListener("click", () => $("modalPreview").classList.add("hidden"));
    $("modalPreview").addEventListener("click", (e) => {
      if (e.target === $("modalPreview")) $("modalPreview").classList.add("hidden");
    });
    document.addEventListener("keydown", (e) => {
      if (e.key === "Escape") $("modalPreview").classList.add("hidden");
    });
  }

  async function init() {
    initTheme();
    wireEvents();
    try {
      await loadInfo();
      await loadDir("/");
    } catch (err) {
      toast(err.message, "error");
    }
  }

  init();
})();
