(() => {
  "use strict";
  let browserPanel, titleLabel, pathForm, pathInput, listing, status, download, preview;
  let cwdButton, homeButton, parentButton, refreshButton, editButton, saveButton, cancelButton;
  let currentPath = "", parentPath = "", imageURL = "", requestNumber = 0;
  let currentFile = null, editing = false, saving = false, editor = null;
  // A home-screen app has no back button, so following a download link
  // strands it on the file. There the file is handed to the share sheet.
  let shareFile = null, shareInfo = null, sharePending = null;
  const shareLimit = 25 * 1024 * 1024;
  const standalone = () => Boolean(window.navigator?.standalone || window.matchMedia?.("(display-mode: standalone)")?.matches);
  const lastDirectoryKey = "herdr-tty-last-directory";
  let lastDirectory = "";
  try { lastDirectory = window.localStorage.getItem(lastDirectoryKey) || ""; } catch { /* Keep memory for this page if storage is unavailable. */ }
  const fileURL = (path) => "/_herdr/download?" + new URLSearchParams({ path });
  function sizeText(size) {
    if (size < 1024) return size + " B";
    if (size < 1024 * 1024) return (size / 1024).toFixed(1) + " KB";
    return (size / 1024 / 1024).toFixed(1) + " MB";
  }
  function setStatus(message, tone = "") {
    status.textContent = message;
    if (status.dataset) {
      if (tone) status.dataset.tone = tone;
      else delete status.dataset.tone;
    }
  }
  function hasUnsavedChanges() {
    return Boolean(editing && editor && currentFile && editor.value !== currentFile.text);
  }
  function confirmDiscardChanges() {
    if (saving) return false;
    if (!hasUnsavedChanges()) return true;
    return typeof window.confirm === "function"
      ? window.confirm("当前文件有未保存的修改，确定放弃修改吗？")
      : true;
  }
  function syncEditChrome() {
    if (!browserPanel) return;
    if (editing && currentFile) {
      browserPanel.dataset.editing = "true";
      if (pathForm) pathForm.hidden = true;
      if (cwdButton) cwdButton.hidden = true;
      if (homeButton) homeButton.hidden = true;
      if (parentButton) parentButton.hidden = true;
      if (refreshButton) refreshButton.hidden = true;
      if (download) download.hidden = true;
      if (editButton) editButton.hidden = true;
      if (saveButton) {
        saveButton.hidden = false;
        saveButton.disabled = saving;
      }
      if (cancelButton) {
        cancelButton.hidden = false;
        cancelButton.disabled = saving;
      }
      if (titleLabel) {
        titleLabel.textContent = (hasUnsavedChanges() ? "编辑 · " + currentFile.name + " *" : "编辑 · " + currentFile.name);
      }
    } else {
      delete browserPanel.dataset.editing;
      if (pathForm) pathForm.hidden = false;
      if (cwdButton) cwdButton.hidden = false;
      if (homeButton) homeButton.hidden = false;
      if (parentButton) parentButton.hidden = false;
      if (refreshButton) refreshButton.hidden = false;
      if (saveButton) saveButton.hidden = true;
      if (cancelButton) cancelButton.hidden = true;
      if (editButton) {
        editButton.hidden = !Boolean(currentFile && currentFile.editable && !currentFile.truncated && Object.hasOwn(currentFile, "text"));
        editButton.disabled = false;
      }
      if (download) download.hidden = !currentFile;
      if (titleLabel) titleLabel.textContent = "远端文件";
    }
  }
  function blurEditor() {
    if (editor) {
      editor.blur?.();
      editor = null;
    }
  }
  function clearPreview() {
    blurEditor();
    editing = false;
    currentFile = null;
    preview.replaceChildren();
    if (imageURL) URL.revokeObjectURL(imageURL);
    imageURL = "";
    shareFile = shareInfo = sharePending = null;
    if (download) download.textContent = "下载文件";
    syncEditChrome();
  }
  function renderTextPreview(data, customStatus = "", tone = "") {
    blurEditor();
    editing = false;
    preview.replaceChildren();
    const text = document.createElement("pre");
    text.textContent = data.text;
    preview.appendChild(text);
    syncEditChrome();
    if (customStatus) {
      setStatus(customStatus, tone);
    } else {
      let info = sizeText(data.size);
      if (data.truncated) info += " · 仅预览前 256 KB，下载可获取完整文件";
      else if (!data.editable && data.editReason) info += " · " + data.editReason;
      else if (!data.text) info += " · 空文件";
      setStatus(info);
    }
    window.dispatchEvent(new Event("herdr-panel-resize"));
  }
  function enterEditMode() {
    if (!currentFile || !currentFile.editable || editing || saving) return;
    editing = true;
    preview.replaceChildren();
    editor = document.createElement("textarea");
    editor.className = "file-editor";
    editor.value = currentFile.text;
    editor.setAttribute("aria-label", "编辑文件内容");
    editor.setAttribute("autocomplete", "off");
    editor.setAttribute("autocapitalize", "off");
    editor.setAttribute("autocorrect", "off");
    editor.setAttribute("spellcheck", "false");
    editor.addEventListener("input", () => {
      if (!editing || saving) return;
      syncEditChrome();
      if (hasUnsavedChanges()) setStatus("有未保存修改", "warn");
      else setStatus("编辑中 · " + sizeText(currentFile.size));
    });
    preview.appendChild(editor);
    syncEditChrome();
    setStatus("编辑中 · " + sizeText(currentFile.size));
    editor.focus?.({ preventScroll: true });
    window.dispatchEvent(new Event("herdr-panel-resize"));
  }
  function cancelEdit() {
    if (!editing || saving) return;
    if (!confirmDiscardChanges()) return;
    renderTextPreview(currentFile);
  }
  async function saveFile({ exitAfterSave = true } = {}) {
    if (!editing || !editor || !currentFile || saving) return;
    if (!hasUnsavedChanges()) {
      if (exitAfterSave) renderTextPreview(currentFile, "内容未修改");
      else setStatus("内容未修改");
      return;
    }
    const targetPath = currentFile.path;
    const content = editor.value;
    const version = currentFile.version || "";
    const number = ++requestNumber;
    saving = true;
    editor.readOnly = true;
    syncEditChrome();
    setStatus("保存中…");
    let saveTimer = 0;
    const ctrl = typeof AbortController === "function" ? new AbortController() : null;
    try {
      const saveReq = fetch("/_herdr/files", {
        method: "PUT",
        credentials: "same-origin",
        cache: "no-store",
        headers: { "Content-Type": "application/json; charset=utf-8" },
        body: JSON.stringify({ path: targetPath, content, version }),
        ...(ctrl ? { signal: ctrl.signal } : {}),
      });
      const response = typeof window.setTimeout === "function"
        ? await new Promise((resolve, reject) => {
            saveTimer = window.setTimeout(() => {
              saveTimer = 0;
              ctrl?.abort?.();
              reject(new Error("保存超时，请重试"));
            }, 30000);
            Promise.resolve(saveReq).then(resolve, reject);
          })
        : await saveReq;
      if (number !== requestNumber || browserPanel.hidden) return;
      if (response.redirected || response.status === 401) {
        throw new Error("登录已过期，请刷新网页重新登录");
      }
      if (!response.ok) {
        throw new Error((await response.text()).trim() || "保存失败");
      }
      const data = await response.json();
      if (number !== requestNumber || browserPanel.hidden) return;
      currentFile = data;
      currentPath = data.path;
      parentPath = data.parent;
      shareFile = sharePending = null;
      shareInfo = { path: currentPath, name: data.name, type: data.contentType };
      if (download) {
        download.href = fileURL(currentPath);
        download.download = data.name;
        download.textContent = "下载文件";
      }
      if (standalone() && data.size <= shareLimit) void prepareShare(number);
      const savedMessage = "已保存 · " + sizeText(data.size);
      if (exitAfterSave) {
        saving = false;
        renderTextPreview(data, savedMessage, "success");
        return;
      }
      if (editor) {
        editor.value = data.text;
        editor.readOnly = false;
      }
      saving = false;
      syncEditChrome();
      setStatus(savedMessage, "success");
    } catch (error) {
      saving = false;
      if (number === requestNumber && !browserPanel.hidden) {
        if (editor) editor.readOnly = false;
        syncEditChrome();
        setStatus("保存失败：" + (error.message || "无法连接文件服务"), "error");
      }
    } finally {
      if (saveTimer) window.clearTimeout?.(saveTimer);
      if (saving) {
        saving = false;
        if (editor && editing) editor.readOnly = false;
        syncEditChrome();
      }
    }
  }
  async function fetchShareFile(number) {
    const info = shareInfo;
    const response = await fetch(fileURL(info.path), { cache: "no-store" });
    if (response.redirected || !response.ok) throw new Error("文件读取失败，请检查登录状态");
    const blob = await response.blob();
    if (number !== requestNumber || shareInfo !== info) return null;
    shareFile = new File([blob], info.name, { type: info.type || "application/octet-stream" });
    return shareFile;
  }
  function prepareShare(number) {
    sharePending = fetchShareFile(number).catch((error) => {
      if (number === requestNumber) setStatus(error.message || "文件读取失败", "error");
      return null;
    }).finally(() => { if (number === requestNumber) sharePending = null; });
    return sharePending;
  }
  async function shareDownload(event) {
    if (!standalone()) return;
    event.preventDefault();
    if (!shareInfo) return;
    if (typeof window.navigator?.share !== "function") {
      setStatus("此处无法下载，请在 Safari 中打开网页下载");
      return;
    }
    if (!shareFile) {
      // Sharing needs a fresh tap, so a large file is fetched first and the
      // next tap opens the sheet.
      const number = requestNumber;
      download.textContent = "准备中…";
      const file = await (sharePending || prepareShare(number));
      if (number === requestNumber && file) download.textContent = "保存文件";
      return;
    }
    if (window.navigator.canShare && !window.navigator.canShare({ files: [shareFile] })) {
      setStatus("此文件无法分享，请在 Safari 中打开网页下载");
      return;
    }
    try { await window.navigator.share({ files: [shareFile] }); } catch (error) {
      if (error?.name !== "AbortError") setStatus("分享失败：" + (error?.message || error), "error");
    }
  }
  async function openTabDirectory() {
    if (!confirmDiscardChanges()) return;
    const number = ++requestNumber;
    const inputAtStart = pathInput.value;
    setStatus("正在读取当前 Tab 的目录…");
    listing.replaceChildren();
    clearPreview();
    download.hidden = true;
    try {
      const response = await fetch("/_herdr/cwd", { cache: "no-store" });
      if (number !== requestNumber || browserPanel.hidden) return;
      if (response.redirected) throw new Error("登录已过期，请刷新网页重新登录");
      if (!response.ok) throw new Error((await response.text()).trim() || "无法读取当前目录");
      const data = await response.json();
      if (number !== requestNumber || browserPanel.hidden) return;
      if (pathInput.value !== inputAtStart) {
        setStatus("输入路径后点打开");
        return;
      }
      pathInput.value = data.path;
      void openPath(data.path);
    } catch (error) {
      if (number === requestNumber && !browserPanel.hidden) setStatus(error.message || "无法读取当前目录，请手动输入路径", "error");
    }
  }
  async function openPath(path = "") {
    if (!confirmDiscardChanges()) return;
    const number = ++requestNumber;
    const inputAtStart = pathInput.value;
    setStatus("读取中…");
    listing.replaceChildren();
    clearPreview();
    download.hidden = true;
    try {
      const response = await fetch("/_herdr/files?" + new URLSearchParams({ path }), { cache: "no-store" });
      if (number !== requestNumber || browserPanel.hidden) return;
      if (response.redirected) throw new Error("登录已过期，请刷新网页重新登录");
      if (!response.ok) throw new Error((await response.text()).trim() || "读取失败");
      const data = await response.json();
      if (number !== requestNumber || browserPanel.hidden) return;
      currentPath = data.path;
      parentPath = data.parent;
      lastDirectory = data.directory ? data.path : data.parent;
      try { window.localStorage.setItem(lastDirectoryKey, lastDirectory); } catch { /* In-page memory still works. */ }
      if (pathInput.value === inputAtStart) pathInput.value = currentPath;
      parentButton.disabled = currentPath === parentPath;
      if (data.directory) {
        currentFile = null;
        syncEditChrome();
        setStatus(data.entries.length ? data.entries.length + " 项" : "空目录");
        for (const file of data.entries) {
          const row = document.createElement("button");
          row.type = "button";
          row.className = file.directory ? "file-entry file-directory" : "file-entry";
          const name = document.createElement("span");
          name.className = "file-name";
          name.textContent = file.name;
          const detail = document.createElement("span");
          detail.className = "file-detail";
          detail.textContent = file.directory ? "目录" : sizeText(file.size);
          row.append(name, detail);
          row.addEventListener("click", () => { void openPath(file.path); });
          listing.appendChild(row);
        }
      } else {
        currentFile = data;
        download.href = fileURL(currentPath);
        download.download = data.name;
        download.hidden = false;
        setStatus(sizeText(data.size));
        shareInfo = { path: currentPath, name: data.name, type: data.contentType };
        const isImage = data.size <= 20 * 1024 * 1024 && /^image\/(png|jpeg|gif|webp|bmp|avif)$/.test(data.contentType);
        if (standalone() && !isImage && data.size <= shareLimit) void prepareShare(number);
        if (isImage) {
          syncEditChrome();
          const imageResponse = await fetch(fileURL(currentPath), { cache: "no-store" });
          if (imageResponse.redirected || !imageResponse.ok) throw new Error("图片读取失败，请检查登录状态");
          const blob = await imageResponse.blob();
          if (number !== requestNumber || browserPanel.hidden) return;
          shareFile = new File([blob], data.name, { type: data.contentType });
          imageURL = URL.createObjectURL(new Blob([blob], { type: data.contentType }));
          const image = document.createElement("img");
          image.src = imageURL;
          image.alt = data.name;
          preview.appendChild(image);
        } else if (Object.hasOwn(data, "text")) {
          renderTextPreview(data);
        } else {
          syncEditChrome();
          setStatus(sizeText(data.size) + " · 此类型请下载后查看");
        }
      }
    } catch (error) {
      if (number === requestNumber && !browserPanel.hidden) setStatus(error.message || "无法连接文件服务", "error");
    }
  }
  function createBrowser() {
    browserPanel = document.createElement("section");
    browserPanel.hidden = true;
    browserPanel.className = "herdr-tty-files";
    browserPanel.setAttribute("aria-label", "远端文件");
    browserPanel.innerHTML = '<header><strong data-file-title>远端文件</strong><button type="button" data-file-action="close" aria-label="关闭文件浏览器">✕</button></header>' +
      '<form><input aria-label="文件路径" placeholder="输入路径，例如 ~/ 或 /home/…" autocomplete="off" autocapitalize="off" spellcheck="false"><button type="submit">打开</button></form>' +
      '<nav><button type="button" data-file-action="cwd">当前 Tab</button><button type="button" data-file-action="home">主目录</button><button type="button" data-file-action="parent">上一级</button><button type="button" data-file-action="refresh">刷新</button><button type="button" hidden data-file-action="edit">编辑</button><button type="button" hidden data-file-action="save">保存</button><button type="button" hidden data-file-action="cancel">取消</button><a hidden data-file-action="download">下载文件</a></nav>' +
      '<p role="status"></p><section class="file-list" aria-label="目录内容"></section><section class="file-preview" aria-label="文件预览"></section>';
    document.getElementById("panel-content").appendChild(browserPanel);
    titleLabel = browserPanel.querySelector("[data-file-title]");
    pathForm = browserPanel.querySelector("form");
    pathInput = browserPanel.querySelector("input");
    listing = browserPanel.querySelector(".file-list");
    preview = browserPanel.querySelector(".file-preview");
    status = browserPanel.querySelector('[role="status"]');
    download = browserPanel.querySelector('[data-file-action="download"]');
    cwdButton = browserPanel.querySelector('[data-file-action="cwd"]');
    homeButton = browserPanel.querySelector('[data-file-action="home"]');
    parentButton = browserPanel.querySelector('[data-file-action="parent"]');
    refreshButton = browserPanel.querySelector('[data-file-action="refresh"]');
    editButton = browserPanel.querySelector('[data-file-action="edit"]');
    saveButton = browserPanel.querySelector('[data-file-action="save"]');
    cancelButton = browserPanel.querySelector('[data-file-action="cancel"]');
    download.addEventListener("click", (event) => { void shareDownload(event); });
    pathForm.addEventListener("submit", (event) => {
      event.preventDefault();
      pathInput.blur();
      void openPath(pathInput.value.trim());
    });
    browserPanel.querySelector('[data-file-action="close"]').addEventListener("click", closeBrowser);
    homeButton.addEventListener("click", () => { void openPath("~"); });
    cwdButton.addEventListener("click", () => { void openTabDirectory(); });
    parentButton.addEventListener("click", () => { void openPath(parentPath); });
    refreshButton.addEventListener("click", () => { void openPath(currentPath); });
    editButton.addEventListener("click", enterEditMode);
    saveButton.addEventListener("click", () => { void saveFile({ exitAfterSave: true }); });
    cancelButton.addEventListener("click", cancelEdit);
    browserPanel.addEventListener("keydown", (event) => {
      event.stopPropagation();
      if (!editing || event.isComposing || event.keyCode === 229) return;
      const key = String(event.key || "").toLowerCase();
      if ((event.metaKey || event.ctrlKey) && !event.altKey && !event.shiftKey && key === "s") {
        event.preventDefault?.();
        void saveFile({ exitAfterSave: false });
        return;
      }
      if (key === "escape") {
        event.preventDefault?.();
        cancelEdit();
      }
    });
    browserPanel.addEventListener("keyup", (event) => event.stopPropagation());
    browserPanel.addEventListener("keypress", (event) => event.stopPropagation());
    // Content height changes after directory reads and image previews load.
    if (typeof ResizeObserver === "function") {
      new ResizeObserver(() => window.dispatchEvent(new Event("herdr-panel-resize"))).observe(browserPanel);
    }
  }
  function closeBrowser() {
    if (!confirmDiscardChanges()) return;
    browserPanel.hidden = true;
    ++requestNumber;
    clearPreview();
    document.getElementById("panel-files-button").setAttribute("aria-expanded", "false");
    window.dispatchEvent(new Event("herdr-panel-resize"));
  }
  window.addEventListener("beforeunload", (event) => {
    if (!hasUnsavedChanges()) return;
    event.preventDefault?.();
    event.returnValue = "";
  });
  window.addEventListener("herdr-open-files", () => {
    if (!browserPanel) createBrowser();
    if (!browserPanel.hidden) { closeBrowser(); return; }
    browserPanel.hidden = false;
    document.getElementById("panel-files-button").setAttribute("aria-expanded", "true");
    window.dispatchEvent(new Event("herdr-panel-resize"));
    void openPath(lastDirectory);
  });
})();
