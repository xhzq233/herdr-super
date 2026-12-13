(() => {
  "use strict";

  const viewport = window.visualViewport;
  const isIOS =
    /\b(iPad|iPhone|iPod)\b/.test(navigator.userAgent) ||
    (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
  // One line in the gateway log (journalctl) for a page reload and why, so
  // a terminal that came back fresh can be traced afterwards.
  function logClientEvent(event, detail) {
    const body = JSON.stringify({ event, detail });
    try {
      if (navigator.sendBeacon?.("/_herdr/client-event", new Blob([body], { type: "application/json" }))) return;
    } catch { /* Fall through to fetch. */ }
    window.fetch?.("/_herdr/client-event", {
      method: "POST", body, headers: { "Content-Type": "application/json" },
      credentials: "same-origin", keepalive: true,
    })?.catch?.(() => {});
  }
  let viewportFrame = 0;
  let viewportTimer = 0;
  let fittedGeometry = "";
  let layoutWidth = 0;
  let layoutHeight = 0;
  let fontRefreshPending = false;
  let restoreEdge = false;
  let deeperEdge = false;
  function terminalGeometry() {
    const container = document.querySelector("#terminal-container");
    return container
      ? `${container.clientWidth}:${container.clientHeight}:${window.term?.options?.fontSize}:${window.term?.options?.fontFamily || ""}`
      : "";
  }
  function updateVisibleViewport() {
    if (document.hidden) return;
    const root = document.documentElement;
    const width = Math.ceil(viewport?.width ?? window.innerWidth);
    const offsetTop = Math.max(0, viewport?.offsetTop ?? 0);
    root.style.setProperty("--herdr-tty-viewport-height", `${Math.ceil(viewport?.height ?? window.innerHeight)}px`);
    root.style.setProperty("--herdr-tty-viewport-width", `${width}px`);
    root.style.setProperty("--herdr-tty-viewport-top", `${Math.round(viewport?.offsetTop ?? 0)}px`);
    root.style.setProperty("--herdr-tty-viewport-left", `${Math.round(viewport?.offsetLeft ?? 0)}px`);
    // iPad changes dvh to portrait BEFORE visibilitychange, and can keep that
    // value briefly after resuming in landscape. Commit both layout axes
    // together using innerHeight, except while iOS pans the visual viewport
    // for the keyboard (offsetTop > 0), which shrinks innerHeight by offsetTop.
    if (isIOS) {
      if (offsetTop === 0) {
        layoutWidth = width;
        layoutHeight = window.innerHeight;
        if (window.scrollY || window.scrollX) window.scrollTo?.(0, 0);
      } else if (!layoutHeight || width !== layoutWidth) {
        layoutWidth = width;
        layoutHeight = Math.round(window.innerHeight + offsetTop);
      }
      root.style.setProperty("--herdr-tty-terminal-height", `${layoutHeight}px`);
    }
    // Re-layout the invisible edge once after the existing iPad settle delay.
    if (restoreEdge) {
      restoreEdge = false;
      deeperEdge = !deeperEdge;
      root.style.setProperty("--pwa-edge-depth", deeperEdge ? "13px" : "12px");
    }
    let fontRefreshed = false;
    if (fontRefreshPending && window.term?.options) {
      fontRefreshPending = false;
      const family = window.term.options.fontFamily;
      if (typeof family === "string" && family) {
        // Re-assigning an identical fontFamily is a no-op in xterm.js; toggling
        // leading whitespace triggers CharSizeService.measure() and atlas rebuild.
        window.term.options.fontFamily = family.startsWith(" ") ? family.slice(1) : ` ${family}`;
        window.term.options.fontFamily = family;
      }
      window.term.clearTextureAtlas?.();
      if (typeof window.term.rows === "number" && window.term.rows > 0) {
        window.term.refresh?.(0, window.term.rows - 1);
      }
      fontRefreshed = true;
    }
    const geometry = `${width}:${terminalGeometry()}`;
    if ((fontRefreshed || geometry !== fittedGeometry) && window.term?.fit) {
      window.term.fit();
      fittedGeometry = geometry;
    }
    window.dispatchEvent(new Event("herdr-panel-resize"));
  }
  function cancelViewportUpdate() {
    clearTimeout(viewportTimer);
    cancelAnimationFrame(viewportFrame);
  }
  function scheduleViewportUpdate() {
    cancelViewportUpdate();
    if (document.hidden) return;
    const apply = () => { viewportFrame = requestAnimationFrame(updateVisibleViewport); };
    // The captured iPad trace changes orientation 97ms before becoming hidden.
    // Wait out the transition so this temporary geometry never reaches the PTY.
    if (isIOS) viewportTimer = window.setTimeout(apply, 200);
    else apply();
  }
  function requestFontRefresh() {
    fontRefreshPending = true;
    scheduleViewportUpdate();
  }
  document.fonts?.ready?.then?.(requestFontRefresh, () => {});
  document.fonts?.addEventListener?.("loadingdone", requestFontRefresh);
  viewport?.addEventListener("resize", scheduleViewportUpdate, { passive: true });
  viewport?.addEventListener("scroll", scheduleViewportUpdate, { passive: true });
  window.addEventListener("resize", scheduleViewportUpdate, { passive: true });
  window.addEventListener("orientationchange", restoreTerminalGeometry, { passive: true });
  window.addEventListener("resize", (event) => {
    if (isIOS || document.hidden) {
      // ttyd otherwise fits synchronously, before our stable CSS is committed.
      scheduleViewportUpdate();
      event.stopImmediatePropagation();
    }
  }, { capture: true });
  function restoreTerminalGeometry(event) {
    if (document.hidden) return cancelViewportUpdate();
    if (isIOS && navigator.standalone && (event?.type !== "pageshow" || event.persisted)) restoreEdge = true;
    scheduleViewportUpdate();
  }
  window.addEventListener("pageshow", restoreTerminalGeometry);
  window.addEventListener("pagehide", cancelViewportUpdate);
  document.addEventListener("visibilitychange", restoreTerminalGeometry);
  updateVisibleViewport();

  // iOS home-screen apps open links in an in-app browser that has no access
  // to Safari's cookies. Terminal link handlers call window.open() and then
  // assign location.href, so hand http(s) targets to Safari instead.
  if (isIOS && navigator.standalone === true) {
    const nativeOpen = window.open.bind(window);
    const openInSafari = (url) => {
      const target = String(url);
      if (!/^https?:\/\//i.test(target)) return false;
      window.location.href = "x-safari-" + target;
      return true;
    };
    window.open = function (url, ...rest) {
      if (url !== undefined && url !== "") {
        return openInSafari(new URL(String(url), window.location.href).href) ? null : nativeOpen(url, ...rest);
      }
      const pending = { opener: null, closed: false, close() {}, focus() {} };
      pending.location = {
        set href(value) {
          if (!openInSafari(value)) nativeOpen(value, "_blank");
        },
        get href() { return "about:blank"; },
        assign(value) { this.href = value; },
        replace(value) { this.href = value; },
      };
      return pending;
    };
  }

  const nativeMacPunctuation = !isIOS &&
    (/Mac/.test(navigator.platform) || /Macintosh/.test(navigator.userAgent));
  let nativePunctuationTarget = null;
  document.addEventListener("keydown", (event) => {
    nativePunctuationTarget = null;
    if (
      nativeMacPunctuation && !event.defaultPrevented && !event.isComposing &&
      event.keyCode !== 229 && !event.altKey && !event.ctrlKey && !event.metaKey &&
      event.key?.length === 1 && /^[\p{P}\p{S}]$/u.test(event.key) &&
      event.target?.classList?.contains("xterm-helper-textarea") &&
      typeof window.term?.input === "function"
    ) {
      // Third-party Mac IMEs can expose an ASCII key before committing Chinese
      // punctuation. Let the textarea receive the IME's actual text instead.
      nativePunctuationTarget = event.target;
      event.stopImmediatePropagation();
      return;
    }
    if (
      event.defaultPrevented || event.isComposing || event.keyCode === 229 ||
      event.key !== "Enter" || !event.shiftKey ||
      event.altKey || event.ctrlKey || event.metaKey ||
      !event.target?.classList?.contains("xterm-helper-textarea") ||
      typeof window.term?.input !== "function"
    ) return;
    // xterm.js otherwise encodes Shift+Enter as an ordinary Enter. Preserve
    // the modifier so Claude/Codex can distinguish a newline from submission.
    event.preventDefault();
    event.stopImmediatePropagation();
    window.term.input("\x1b[13;2u", true);
  }, { capture: true });

  document.addEventListener("keypress", (event) => {
    if (nativePunctuationTarget === event.target) event.stopImmediatePropagation();
  }, { capture: true });
  document.addEventListener("keyup", () => { nativePunctuationTarget = null; }, { capture: true });
  document.addEventListener("compositionstart", () => { nativePunctuationTarget = null; }, { capture: true });

  let pendingIOSPunctuation = null;

  function isIOSVirtualPunctuation(event) {
    return (
      (isIOS || nativePunctuationTarget === event.target) &&
      !event.defaultPrevented &&
      !event.isComposing &&
      event.inputType === "insertText" &&
      !!event.data &&
      /^[\p{P}\p{S}]+$/u.test(event.data) &&
      event.target?.classList?.contains("xterm-helper-textarea") &&
      typeof window.term?.input === "function"
    );
  }

  function sendIOSPunctuation(data) {
    window.term.input(data, true);
  }

  document.addEventListener(
    "beforeinput",
    (event) => {
      // Forward committed punctuation once, before xterm's key/composition
      // bookkeeping can discard or replace the IME's text.
      if (!isIOSVirtualPunctuation(event)) return;

      const target = event.target;
      pendingIOSPunctuation = {
        data: event.data,
        selectionEnd: target.selectionEnd,
        selectionStart: target.selectionStart,
        target,
        value: target.value,
      };
      event.stopImmediatePropagation();
      if (event.cancelable) {
        event.preventDefault();
        pendingIOSPunctuation = null;
        sendIOSPunctuation(event.data);
      }
    },
    { capture: true, passive: false },
  );

  document.addEventListener(
    "input",
    (event) => {
      const pending = pendingIOSPunctuation;
      if (
        !pending ||
        event.target !== pending.target ||
        event.inputType !== "insertText" ||
        event.data !== pending.data
      ) {
        return;
      }

      pendingIOSPunctuation = null;
      event.stopImmediatePropagation();
      pending.target.value = pending.value;
      if (typeof pending.target.setSelectionRange === "function") {
        pending.target.setSelectionRange(pending.selectionStart, pending.selectionEnd);
      }
      sendIOSPunctuation(pending.data);
    },
    { capture: true },
  );

  document.addEventListener("contextmenu", (event) => {
    // Keep the terminal's own menu suppressed (two-finger tap is right-click),
    // but allow the native long-press menu on the bottom paste input: on LAN
    // HTTP origins the Clipboard API is unavailable, so the system menu is the
    // only way to paste on phones.
    const target = event.target;
    if (
      typeof target?.closest === "function" &&
      (target.closest(".herdr-tty-paste-input") || target.closest(".herdr-tty-files") || target.closest(".herdr-tty-link-url"))
    ) {
      return;
    }
    event.preventDefault();
  });

  const touchEnabled = navigator.maxTouchPoints > 0 || window.matchMedia("(pointer: coarse)").matches;

  const holdDelay = 450;
  const compatibilityMouseDelay = 500;
  const dragThreshold = 6;
  const twoFingerTapDelay = 400;
  const twoFingerTapDistance = 12;

  function selectedTerminalText() {
    if (typeof window.term?.getSelection === "function") {
      const selection = window.term.getSelection();
      if (selection) return selection;
    }
    return document.getSelection?.()?.toString() || "";
  }

  function legacyCopyText(text) {
    const previousFocus = document.activeElement;
    const textarea = document.createElement("textarea");
    textarea.value = text;
    textarea.readOnly = true;
    textarea.setAttribute("aria-hidden", "true");
    textarea.style.position = "fixed";
    textarea.style.top = "0";
    textarea.style.left = "0";
    textarea.style.width = "1px";
    textarea.style.height = "1px";
    textarea.style.padding = "0";
    textarea.style.border = "0";
    textarea.style.opacity = "0";
    document.body.appendChild(textarea);
    textarea.addEventListener("copy", (event) => {
      if (!event.clipboardData) return;
      event.clipboardData.setData("text/plain", text);
      event.preventDefault();
    });
    let copied = false;
    try {
      textarea.focus({ preventScroll: true });
      textarea.setSelectionRange(0, textarea.value.length);
      copied = document.execCommand("copy");
    } catch {
      copied = false;
    } finally {
      textarea.remove();
      if (!isIOS && previousFocus?.classList?.contains("xterm-helper-textarea")) {
        previousFocus.focus({ preventScroll: true });
      }
    }
    return copied;
  }

  function offerManualCopy(text) {
    if (typeof window.prompt !== "function") return false;
    window.prompt("Copy selected text", text);
    return false;
  }

  async function copyText(text, manual = true) {
    if (!text) return false;
    if (window.isSecureContext && typeof navigator.clipboard?.writeText === "function") {
      try {
        await navigator.clipboard.writeText(text);
        return true;
      } catch {
        // LAN HTTP and browser permission policies can reject Clipboard API.
      }
    }
    return legacyCopyText(text) || (manual && offerManualCopy(text));
  }

  const fontSizeKey = "herdr-tty-font-size";
  const minFontSize = 8;
  const maxFontSize = 28;
  let savedFontSize = 0;
  try { savedFontSize = Number(window.localStorage.getItem(fontSizeKey)) || 0; } catch { /* Use ttyd's size. */ }
  function applyFontSize(size) {
    if (!size) return false;
    const clamped = Math.max(minFontSize, Math.min(maxFontSize, size));
    if (!window.term?.options || window.term.options.fontSize === clamped) return false;
    window.term.options.fontSize = clamped;
    return true;
  }

  function createInputToolbar(terminal) {
    const toolbar = document.createElement("div");
    toolbar.className = "herdr-tty-input-toolbar";
    toolbar.hidden = false;
    toolbar.id = "touch-toolbar";
    toolbar.setAttribute("role", "toolbar");
    toolbar.setAttribute("aria-label", "Terminal input controls");

    let suppressClickUntil = 0;
    let composing = false;
    const content = document.createElement("div");
    content.id = "panel-content";
    toolbar.appendChild(content);
    const composer = document.createElement("div");
    composer.id = "panel-composer";

    const reconnectIcon =
      '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M20 6v5h-5"/><path d="M19 11a8 8 0 1 0 .4 5"/></svg>';

    function appendButton(parent, action, name) {
      const button = document.createElement("button");
      button.type = "button";
      button.dataset.action = name;
      button.addEventListener("pointerdown", (event) => {
        event.preventDefault();
      });
      button.addEventListener("click", (event) => {
        event.preventDefault();
        event.stopPropagation();
        if (performance.now() >= suppressClickUntil) void action();
      });
      parent.appendChild(button);
      return button;
    }

    const pasteInput = document.createElement("textarea");
    pasteInput.rows = 3;
    pasteInput.id = "panel-input";
    pasteInput.className = "herdr-tty-paste-input";
    pasteInput.placeholder = "输入…";
    pasteInput.setAttribute("aria-label", "Draft input");
    pasteInput.setAttribute("enterkeyhint", "enter");
    pasteInput.setAttribute("autocomplete", "off");
    pasteInput.setAttribute("autocapitalize", "off");
    pasteInput.setAttribute("autocorrect", "off");
    pasteInput.setAttribute("spellcheck", "false");
    const inputField = document.createElement("div");
    inputField.id = "panel-input-field";
    inputField.appendChild(pasteInput);
    composer.appendChild(inputField);
    const draftStorageKey = "herdr-tty-draft";
    try {
      pasteInput.value = window.sessionStorage.getItem(draftStorageKey) || "";
    } catch { /* Storage can be unavailable in a restricted browser context. */ }
    function saveDraft() {
      try { window.sessionStorage.setItem(draftStorageKey, pasteInput.value); } catch { /* Keep the in-page draft. */ }
    }
    pasteInput.addEventListener("input", saveDraft);
    window.addEventListener("pagehide", saveDraft);
    pasteInput.addEventListener("compositionstart", () => { composing = true; });
    pasteInput.addEventListener("compositionend", () => { composing = false; });
    pasteInput.addEventListener("blur", () => { composing = false; });

    const attachments = [];
    const previews = document.createElement("div");
    previews.id = "panel-images";
    content.appendChild(previews);
    const imageStatus = document.createElement("div");
    imageStatus.id = "panel-image-status";
    imageStatus.setAttribute("role", "status");
    content.appendChild(imageStatus);
    function addImages(files) {
      if (sending) return;
      for (const file of files) {
        if (file.size > 20 * 1024 * 1024) {
          imageStatus.textContent = "文件不能超过 20 MB";
          continue;
        }
        const item = { file, url: URL.createObjectURL(file), path: "" };
        const card = document.createElement("button");
        card.type = "button";
        card.title = "删除附件";
        if (file.type.startsWith("image/")) {
          const image = document.createElement("img");
          image.src = item.url;
          image.alt = file.name || "粘贴的图片";
          card.appendChild(image);
        } else {
          card.className = "panel-file-attachment";
          card.textContent = file.name || "附件";
        }
        card.addEventListener("click", () => {
          if (sending) return;
          attachments.splice(attachments.indexOf(item), 1);
          URL.revokeObjectURL(item.url);
          card.remove();
        });
        item.card = card;
        attachments.push(item);
        previews.appendChild(card);
      }
    }
    pasteInput.addEventListener("paste", (event) => {
      const files = Array.from(event.clipboardData?.files || []);
      if (!files.length) return;
      event.preventDefault();
      addImages(files);
      const text = event.clipboardData.getData("text/plain");
      if (text) pasteInput.setRangeText(text, pasteInput.selectionStart, pasteInput.selectionEnd, "end");
    });
    const imagePicker = document.createElement("input");
    imagePicker.type = "file";
    imagePicker.multiple = true;
    imagePicker.hidden = true;
    imagePicker.addEventListener("change", () => {
      addImages(Array.from(imagePicker.files || []));
      imagePicker.value = "";
    });
    composer.appendChild(imagePicker);
    let sending = false;
    async function sendDraft() {
      if (sending || composing || updateConnectionState() !== "connected") return false;
      if (!pasteInput.value && !attachments.length) return true;
      sending = true;
      imageStatus.textContent = attachments.length ? "正在上传文件…" : "";
      try {
        for (const item of attachments) {
          if (item.path) continue;
          const response = await fetch("/_herdr/file?name=" + encodeURIComponent(item.file.name || "attachment"), {
            method: "POST", body: item.file, credentials: "same-origin",
          });
          if (!response.ok || !response.headers.get("content-type")?.includes("application/json")) {
            throw new Error("文件上传失败，请检查连接或重新登录");
          }
          item.path = (await response.json()).path;
        }
        if (updateConnectionState() !== "connected") throw new Error("连接已断开，请重连后发送");
        const paths = attachments.map((item) => "'" + item.path.replaceAll("'", "'\\''") + "'");
        window.term.paste([pasteInput.value, ...paths].filter(Boolean).join(" "));
        pasteInput.value = "";
        saveDraft();
        for (const item of attachments) { URL.revokeObjectURL(item.url); item.card.remove(); }
        attachments.length = 0;
        imageStatus.textContent = "";
        return true;
      } catch (error) {
        imageStatus.textContent = error.message;
        return false;
      } finally { sending = false; }
    }

    async function pressEnter() {
      if (composing || sending) return;
      const state = updateConnectionState();
      if (state === "reconnect-required") reconnectTerminal();
      else if (state === "connected" && await sendDraft()) window.term.input("\r", true);
    }

    const actions = document.createElement("div");
    actions.className = "herdr-tty-toolbar-actions";
    actions.id = "panel-actions";
    function sendPanelInput(data) {
      window.term.input(data, true);
    }
    function sendCommand(command) {
      window.term.paste(command);
      window.term.input("\r", true);
    }
    const arrow = (direction) => sendPanelInput(
      "\x1b" + (window.term.modes.applicationCursorKeysMode ? "O" : "[") + direction,
    );
    const shortcuts = [
      ["left", "←", "Arrow Left", () => arrow("D")],
      ["up", "↑", "Arrow Up", () => arrow("A")],
      ["down", "↓", "Arrow Down", () => arrow("B")],
      ["right", "→", "Arrow Right", () => arrow("C")],
      ["tab", "Tab", "Tab", () => sendPanelInput("\t")],
      ["interrupt", "^C", "Ctrl+C", () => sendPanelInput("\x03")],
      ["delete", "Del", "Delete", () => sendPanelInput("\x7f")],
      ["space", "Space", "Space", () => sendPanelInput(" ")],
      ["model", "/model", "/model", () => sendCommand("/model")],
      ["usage", "/usage", "/usage", () => sendCommand("/usage")],
    ];
    const shortcutButtons = shortcuts.map(([name, label, title, action]) => {
      const button = appendButton(actions, () => {
        if (updateConnectionState() === "connected") action();
      }, name);
      button.id = `${name}-button`;
      button.textContent = label;
      button.setAttribute("aria-label", title);
      button.setAttribute("title", title);
      return button;
    });
    const escapeButton = appendButton(
      actions,
      () => {
        if (updateConnectionState() === "connected") sendPanelInput("\x1b");
      },
      "escape",
    );
    const submitActions = document.createElement("div");
    submitActions.id = "panel-submit-actions";
    const sendButton = appendButton(actions, sendDraft, "send");
    sendButton.id = "send-button";
    sendButton.textContent = "Send";
    sendButton.setAttribute("aria-label", "Send");
    sendButton.setAttribute("title", "Paste draft without pressing Enter");
    const inputButton = appendButton(submitActions, pressEnter, "input");
    inputButton.id = "enter-button";
    const filesButton = appendButton(inputField, () => window.dispatchEvent(new Event("herdr-open-files")), "files");
    filesButton.id = "panel-files-button";
    filesButton.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8Z" stroke-linejoin="round"/><path d="M14 2v6h6M8 13h8M8 17h5" stroke-linecap="round" stroke-linejoin="round"/></svg>';
    filesButton.setAttribute("title", "浏览远端文件");
    filesButton.setAttribute("aria-label", "浏览远端文件");
    filesButton.setAttribute("aria-expanded", "false");
    const superButton = appendButton(inputField, () => window.dispatchEvent(new Event("herdr-open-super")), "super");
    superButton.id = "panel-super-button";
    superButton.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="4" width="18" height="16" rx="2" stroke-linejoin="round"/><path d="M8 9h8M8 13h6M8 17h4" stroke-linecap="round"/></svg><span class="super-unread-badge" hidden></span>';
    superButton.setAttribute("title", "Super Agent");
    superButton.setAttribute("aria-label", "Super Agent");
    const imageButton = appendButton(inputField, () => imagePicker.click(), "image");
    imageButton.id = "panel-attach-button";
    imageButton.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="m21 11-8.5 8.5a6 6 0 0 1-8.5-8.5l9-9a4 4 0 0 1 5.7 5.7l-9 9a2 2 0 0 1-2.8-2.8L15 5.5" stroke-linecap="round" stroke-linejoin="round"/></svg>';
    imageButton.setAttribute("title", "添加文件");
    imageButton.setAttribute("aria-label", "添加文件");

    // Home-screen web apps have no browser reload control.
    if (window.navigator?.standalone || window.matchMedia?.("(display-mode: standalone)")?.matches) {
      const reloadButton = appendButton(inputField, () => {
        saveDraft();
        logClientEvent("terminal-reload", "button");
        window.location.reload();
      }, "reload");
      reloadButton.id = "panel-reload-button";
      reloadButton.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M20 6v5h-5" stroke-linecap="round" stroke-linejoin="round"/><path d="M19 11a8 8 0 1 0 .4 5" stroke-linecap="round"/></svg>';
      reloadButton.setAttribute("title", "刷新页面");
      reloadButton.setAttribute("aria-label", "刷新页面");
    }
    composer.appendChild(submitActions);
    content.appendChild(actions);
    content.appendChild(composer);
    document.body.appendChild(toolbar);

    let x, y, drag = null;
    const dockOvershoot = 48;
    function viewBounds() {
      return {
        left: viewport?.offsetLeft ?? 0, top: viewport?.offsetTop ?? 0,
        width: viewport?.width ?? window.innerWidth,
        height: viewport?.height ?? window.innerHeight,
      };
    }
    function placePanel() {
      const view = viewBounds();
      const width = drag ? drag.width : toolbar.offsetWidth;
      const height = drag ? drag.height : toolbar.offsetHeight;
      const right = view.left + view.width - width;
      // Keep the terminal's last input/status rows clear of the floating panel.
      const bottom = view.top + view.height - height - 72;
      // A collapsed panel is a tab docked flush against the left or right edge.
      if (toolbar.dataset.collapsed === "true") x = toolbar.dataset.dock === "left" ? view.left : right;
      x = Math.max(view.left, Math.min(x ?? right - 12, right));
      y = Math.max(view.top + 12, Math.min(y ?? view.top + 12, bottom));
      toolbar.style.transform = `translate3d(${x}px, ${y}px, 0)`;
    }
    toolbar.addEventListener("pointerdown", (event) => {
      if (event.target === pasteInput || event.target.closest?.(".herdr-tty-files") || event.button !== 0) return;
      event.preventDefault();
      drag = { id: event.pointerId, startX: event.clientX, startY: event.clientY,
        x, y, width: toolbar.offsetWidth, height: toolbar.offsetHeight, moved: false };
    });
    toolbar.addEventListener("pointermove", (event) => {
      if (!drag || event.pointerId !== drag.id) return;
      const dx = event.clientX - drag.startX;
      const dy = event.clientY - drag.startY;
      if (!drag.moved && Math.hypot(dx, dy) < 6) return;
      if (!drag.moved) {
        drag.moved = true;
        toolbar.setPointerCapture(event.pointerId);
        suppressClickUntil = Infinity;
      }
      x = drag.x + dx;
      y = drag.y + dy;
      const view = viewBounds();
      if (toolbar.dataset.collapsed === "true") {
        const side = event.clientX < view.left + view.width / 2 ? "left" : "right";
        if (toolbar.dataset.dock !== side) toolbar.dataset.dock = side;
      } else {
        const overshoot = Math.max(view.left - x, x - (view.left + view.width - drag.width));
        drag.dock = overshoot >= dockOvershoot ? (x < view.left ? "left" : "right") : "";
        const hint = String(!!drag.dock);
        if (toolbar.dataset.dockHint !== hint) toolbar.dataset.dockHint = hint;
      }
      placePanel();
    });
    function finishDrag(event) {
      if (!drag || event.pointerId !== drag.id) return;
      if (drag.moved) {
        suppressClickUntil = performance.now() + 300;
      }
      const finished = drag;
      drag = null;
      toolbar.dataset.dockHint = "false";
      if (finished.moved && finished.dock && toolbar.dataset.collapsed !== "true") {
        setCollapsed(true, finished.dock, { x: finished.x, y: finished.y });
      }
    }
    toolbar.addEventListener("pointerup", finishDrag);
    toolbar.addEventListener("pointercancel", finishDrag);
    toolbar.addEventListener("lostpointercapture", (event) => {
      // Touch starts with implicit capture on the button. Moving capture to
      // the toolbar must not end the drag when that button releases it.
      if (event.target === toolbar) finishDrag(event);
    });
    viewport?.addEventListener("resize", placePanel, { passive: true });
    viewport?.addEventListener("scroll", placePanel, { passive: true });
    window.addEventListener("resize", placePanel, { passive: true });
    window.addEventListener("herdr-panel-resize", placePanel);

    // Dragging the panel past a side edge docks it there as a slim tab that
    // slides along that edge; tapping the tab returns it to where it was.
    const collapsedKey = "herdr-tty-panel-collapsed";
    let expandedPosition = null;
    function setCollapsed(collapsed, side = "right", returnTo = null) {
      if (collapsed && toolbar.dataset.collapsed !== "true") {
        expandedPosition = returnTo || (x === undefined ? null : { x, y });
        toolbar.dataset.dock = side;
      } else if (!collapsed && toolbar.dataset.collapsed === "true" && expandedPosition) {
        ({ x } = expandedPosition);
        expandedPosition = null;
      }
      toolbar.dataset.collapsed = String(collapsed);
      content.hidden = collapsed;
      expandButton.hidden = !collapsed;
      try { window.localStorage.setItem(collapsedKey, collapsed ? "1" : ""); } catch { /* Keep the state for this page. */ }
      placePanel();
    }
    const expandButton = appendButton(toolbar, () => setCollapsed(false), "expand");
    expandButton.id = "panel-expand-button";
    expandButton.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="m14 6-6 6 6 6" stroke-linecap="round" stroke-linejoin="round"/></svg><span class="super-unread-badge" hidden></span>';
    expandButton.setAttribute("title", "展开面板");
    expandButton.setAttribute("aria-label", "展开面板");
    let startCollapsed = false;
    try { startCollapsed = window.localStorage.getItem(collapsedKey) === "1"; } catch { /* Default to expanded. */ }
    setCollapsed(startCollapsed);
    placePanel();
    window.dispatchEvent(new Event("herdr-panel-ready"));

    let connectionState = "connected";
    // ttyd focuses xterm when its socket reopens and a reload starts unfocused.
    // On iOS, keep the terminal textarea blurred so returning to the app never
    // hands focus to xterm or raises the virtual keyboard until the user taps
    // the panel input. Elsewhere, restore draft focus if that is where the user
    // left it.
    const composerFocusStorageKey = "herdr-tty-composer-focus";
    let keepComposerFocus = false;
    let keepComposerFocusUntil = 0;
    try {
      keepComposerFocus = !isIOS && window.sessionStorage.getItem(composerFocusStorageKey) === "1";
      window.sessionStorage.setItem(composerFocusStorageKey, "");
    } catch { /* Storage can be unavailable in a restricted browser context. */ }
    if (keepComposerFocus) keepComposerFocusUntil = performance.now() + 15000;
    function saveComposerFocus() {
      if (isIOS) return;
      try { window.sessionStorage.setItem(composerFocusStorageKey, keepComposerFocus ? "1" : ""); } catch { /* Best effort. */ }
    }
    function focusComposerAfterReconnect() {
      if (isIOS) return;
      window.setTimeout(() => {
        if (keepComposerFocus && connectionState === "connected") pasteInput.focus({ preventScroll: true });
      }, 0);
    }
    function blurIOSFocusOnSuspend() {
      if (!isIOS) return;
      const active = document.activeElement;
      if (active && (active.tagName === "TEXTAREA" || active.tagName === "INPUT")) {
        active.blur?.();
      }
    }
    function blurIOSTerminalFocus() {
      if (!isIOS) return;
      const active = document.activeElement;
      if (active?.classList?.contains("xterm-helper-textarea")) {
        active.readOnly = true;
        active.blur?.();
      }
    }
    document.addEventListener("focusin", (event) => {
      if (isIOS && event?.target?.classList?.contains("xterm-helper-textarea")) {
        event.target.readOnly = true;
        event.target.blur?.();
        return;
      }
      if (!keepComposerFocus || connectionState !== "connected") return;
      if (performance.now() > keepComposerFocusUntil) {
        keepComposerFocus = false;
        return;
      }
      if (event?.target?.classList?.contains("xterm-helper-textarea")) focusComposerAfterReconnect();
    });
    document.addEventListener(
      "pointerdown",
      (event) => { if (!toolbar.contains(event.target)) keepComposerFocus = false; },
      { capture: true },
    );
    window.addEventListener("pagehide", blurIOSFocusOnSuspend);
    window.addEventListener("pageshow", blurIOSTerminalFocus);
    let reconnectTimer = 0;
    let reconnectStartedAt = 0;
    let checkingConnection = false;

    function scheduleReconnect() {
      clearTimeout(reconnectTimer);
      if (connectionState !== "connected") {
        reconnectTimer = window.setTimeout(recoverConnection, 2000);
      }
    }

    async function recoverConnection() {
      if (checkingConnection || document.hidden || connectionState === "connected") return;
      checkingConnection = true;
      try {
        // A socket retry cannot renew an expired login. Check the gateway first.
        const tokenPath = /^\/terminal(?:\/|$)/.test(window.location?.pathname || "") ? "/terminal/token" : "/token";
        const response = await fetch(tokenPath, { cache: "no-store", signal: AbortSignal.timeout(5000) });
        if (response.redirected) {
          const redirectedPath = new URL(response.url).pathname;
          if (redirectedPath === "/login" || redirectedPath === "/_herdr/login") {
            saveDraft();
            window.location.assign(redirectedPath);
            return;
          }
        }
        if (!response.ok) return;
        if (connectionState === "reconnect-required") reconnectTerminal();
        else if (performance.now() - reconnectStartedAt > 8000) {
          // ttyd can stall mid-reconnect after a suspended mobile tab resumes.
          saveDraft();
          saveComposerFocus();
          logClientEvent("terminal-reload", `stalled-${Math.round((performance.now() - reconnectStartedAt) / 1000)}s`);
          window.location.reload();
        }
      } catch { /* Stay on the terminal while the network is unavailable. */ }
      finally {
        checkingConnection = false;
        scheduleReconnect();
      }
    }
    window.addEventListener("online", () => { void recoverConnection(); });
    document.addEventListener("visibilitychange", () => {
      if (document.hidden) blurIOSFocusOnSuspend();
      else {
        blurIOSTerminalFocus();
        void recoverConnection();
      }
    });

    function isXtermChild(child) {
      return typeof child?.className === "string" && /(?:^|\s)xterm-/.test(child.className);
    }

    function overlayConnectionState() {
      for (const child of terminal.children) {
        if (isXtermChild(child)) continue;
        const message = child.textContent?.trim() || "";
        if (/^Reconnecting(?:\.\.\.)?$/i.test(message)) return "reconnecting";
        if (
          message === "Connection Closed" ||
          /^Press\s+.+\s+to\s+Reconnect$/i.test(message)
        ) {
          return "reconnect-required";
        }
      }
      return "connected";
    }

    function renderConnectionState(state) {
      if (state === "reconnecting" && connectionState !== state) reconnectStartedAt = performance.now();
      if (state !== "connected" && connectionState === "connected") {
        keepComposerFocus = !isIOS && document.activeElement === pasteInput;
      }
      const reconnected = state === "connected" && connectionState !== "connected";
      connectionState = state;
      if (reconnected && keepComposerFocus) {
        // ttyd may focus xterm again after the overlay clears; keep guarding briefly.
        keepComposerFocusUntil = performance.now() + 3000;
        focusComposerAfterReconnect();
      }
      scheduleReconnect();
      toolbar.dataset.connectionState = state;
      for (const button of [...shortcutButtons, escapeButton, sendButton]) button.disabled = state !== "connected";
      inputButton.disabled = state === "reconnecting";

      escapeButton.innerHTML = "";
      escapeButton.textContent = "Esc";
      escapeButton.setAttribute("aria-label", "Escape");
      escapeButton.setAttribute("title", "Escape");
      if (state === "reconnect-required" || state === "reconnecting") {
        inputButton.innerHTML = reconnectIcon;
        inputButton.setAttribute(
          "aria-label",
          state === "reconnecting" ? "Reconnecting" : "Reconnect",
        );
        inputButton.setAttribute(
          "title",
          state === "reconnecting" ? "Reconnecting" : "Reconnect",
        );
      } else {
        inputButton.innerHTML = "";
        inputButton.textContent = "Enter ↵";
        inputButton.setAttribute("aria-label", "Enter");
        inputButton.setAttribute("title", "Enter");
      }
      placePanel();
    }

    function updateConnectionState() {
      const state = overlayConnectionState();
      if (state !== connectionState) renderConnectionState(state);
      return state;
    }

    function reconnectTerminal() {
      const helper = terminal.querySelector?.(".xterm-helper-textarea");
      if (!helper) return;
      renderConnectionState("reconnecting");
      const wasReadOnly = helper.readOnly;
      if (isIOS) helper.readOnly = true;
      try {
        helper.focus({ preventScroll: true });
        helper.dispatchEvent(
          new KeyboardEvent("keydown", {
            bubbles: true,
            cancelable: true,
            code: "Enter",
            key: "Enter",
            keyCode: 13,
            which: 13,
          }),
        );
      } finally {
        if (isIOS) {
          helper.blur?.();
          helper.readOnly = true;
        } else {
          helper.readOnly = wasReadOnly;
        }
      }
    }

    document.addEventListener(
      "click",
      (event) => {
        if (
          toolbar.contains(event.target) ||
          event.target?.closest?.("#desktop-panel-button") ||
          connectionState === "reconnecting"
        ) return;
        if (updateConnectionState() !== "reconnect-required") return;
        event.preventDefault();
        event.stopImmediatePropagation();
        reconnectTerminal();
      },
      { capture: true },
    );

    renderConnectionState(overlayConnectionState());
    // Avoid observing xterm's internal DOM/accessibility subtree on every frame.
    // Watch direct children of .xterm, and only observe text inside overlay nodes.
    const overlayObserver = new MutationObserver(updateConnectionState);
    function syncOverlayObserver() {
      overlayObserver.disconnect();
      for (const child of terminal.children) {
        if (!isXtermChild(child)) {
          overlayObserver.observe(child, { characterData: true, childList: true, subtree: true });
        }
      }
    }
    syncOverlayObserver();
    new MutationObserver(() => {
      syncOverlayObserver();
      updateConnectionState();
    }).observe(terminal, { childList: true });

    function herdrTextDialogVisible() {
      const activeBuffer = window.term?.buffer?.active;
      if (!activeBuffer || activeBuffer.type !== "alternate") return false;

      let titleRow = -1;
      let actionRow = -1;
      let paintedCaretRow = -1;
      const firstRow = activeBuffer.viewportY || 0;
      const rowCount = Number(window.term?.rows) || activeBuffer.length || 0;
      const lastRow = Math.min(activeBuffer.length || 0, firstRow + rowCount);
      const cursorRow = (activeBuffer.baseY || 0) + (activeBuffer.cursorY || 0);
      for (let row = firstRow; row < lastRow; row += 1) {
        const text = activeBuffer.getLine(row)?.translateToString(true) || "";
        const modalRow = text.indexOf("│") !== text.lastIndexOf("│");
        if (!modalRow) continue;
        if (
          /\b(?:new workspace|rename workspace|new tab|rename tab|rename pane|new worktree)\b/i.test(
            text,
          )
        ) {
          titleRow = row;
        }
        if (text.includes("█")) paintedCaretRow = row;
        if (
          /\bsave\b.*\bclear\b.*\bcancel\b/i.test(text) ||
          /\bcreate and open\b.*\bcancel\b/i.test(text)
        ) {
          actionRow = row;
        }
      }
      if (titleRow < firstRow || actionRow <= titleRow) return false;

      // Herdr 0.8.0 paints a block caret into the input field. Newer builds
      // expose a real terminal cursor there for IME anchoring. Support both.
      return (
        (paintedCaretRow > titleRow && paintedCaretRow < actionRow) ||
        (cursorRow > titleRow && cursorRow < actionRow)
      );
    }

    let textDialogVisible = false;
    let dialogCheckPending = false;
    function focusComposerForHerdrDialog() {
      dialogCheckPending = false;
      if (document.hidden) return;
      const visible = herdrTextDialogVisible();
      if (visible && !textDialogVisible && document.activeElement !== pasteInput) {
        if (toolbar.dataset.collapsed === "true") setCollapsed(false);
        placePanel();
        if (!isIOS) pasteInput.focus({ preventScroll: true });
      }
      textDialogVisible = visible;
    }
    function scheduleDialogCheck() {
      if (dialogCheckPending || document.hidden) return;
      dialogCheckPending = true;
      window.setTimeout(focusComposerForHerdrDialog, 150);
    }

    if (typeof window.term?.onWriteParsed === "function") {
      window.term.onWriteParsed(scheduleDialogCheck);
    } else if (typeof window.term?.onRender === "function") {
      window.term.onRender(scheduleDialogCheck);
    }
    window.setTimeout(focusComposerForHerdrDialog, 0);

  }

  function attachTouchControls(terminal) {
    if (terminal.dataset.herdrWebTouch === "ready") return;
    terminal.dataset.herdrWebTouch = "ready";
    if (fontRefreshPending) scheduleViewportUpdate();
    // ttyd applies its font preferences after opening the terminal. Settle the
    // initial grid after those preferences arrive.
    for (const delay of [80, 250, 500]) {
      window.setTimeout(() => {
        if (document.hidden) return;
        applyFontSize(savedFontSize);
        window.term?.fit?.();
      }, delay);
    }

    const copyButton = document.createElement("button");
    copyButton.type = "button";
    copyButton.className = "herdr-tty-copy-button";
    copyButton.textContent = "Copy";
    copyButton.hidden = true;
    copyButton.setAttribute("aria-label", "Copy terminal selection");
    document.body.appendChild(copyButton);

    let copySelectionText = "";
    function captureCopySelection() {
      const text = selectedTerminalText();
      if (text) {
        copySelectionText = text;
      }
      return text;
    }

    async function autoCopy(text) {
      if (!text) return;
      copySelectionText = text;
      copyButton.hidden = true;
      const copied = await copyText(text, false);
      if (copySelectionText !== text) return;
      copyButton.textContent = "Copy";
      copyButton.hidden = copied;
      if (copied) copySelectionText = "";
    }

    // Herdr sends the selected text directly to this browser via OSC 52.
    // Try automatic clipboard access; show Copy only if the browser refuses.
    window.term?.parser?.registerOscHandler(52, (data) => {
      const separator = data.indexOf(";");
      if (separator < 0 || data.slice(separator + 1) === "?") return true;
      try {
        const bytes = Uint8Array.from(atob(data.slice(separator + 1)), (character) => character.charCodeAt(0));
        const text = new TextDecoder().decode(bytes);
        if (text) {
          void autoCopy(text);
        }
      } catch { /* Ignore malformed terminal clipboard payloads. */ }
      return true;
    });

    for (const eventName of ["touchstart", "touchmove", "touchend", "touchcancel", "pointerdown", "mousedown"]) {
      copyButton.addEventListener(eventName, (event) => {
        if (eventName === "touchstart" || eventName === "pointerdown" || eventName === "mousedown") {
          captureCopySelection();
        }
        event.stopPropagation();
      });
    }
    copyButton.addEventListener("click", (event) => {
      event.preventDefault();
      event.stopPropagation();
      const text = copySelectionText || captureCopySelection();
      if (!text) {
        copyButton.textContent = "No selection";
        return;
      }
      copyButton.disabled = true;
      void copyText(text).then((copied) => {
        copyButton.disabled = false;
        copyButton.textContent = copied ? "Copy" : "Copy unavailable";
        copyButton.hidden = copied;
        if (copied) copySelectionText = "";
      });
    });
    window.term?.onSelectionChange?.(captureCopySelection);

    // Replace xterm's native confirm() popup for OSC 8 links with a dialog
    // that also lets the user copy the link URL.
    if (window.term?.options && !window.term.options.linkHandler) {
      const linkBackdrop = document.createElement("div");
      linkBackdrop.className = "herdr-tty-link-backdrop";
      linkBackdrop.hidden = true;

      const linkDialog = document.createElement("div");
      linkDialog.className = "herdr-tty-link-dialog";
      linkDialog.setAttribute("role", "dialog");
      linkDialog.setAttribute("aria-modal", "true");
      linkDialog.setAttribute("aria-label", "Open link");

      const linkTitle = document.createElement("div");
      linkTitle.className = "herdr-tty-link-title";
      linkTitle.textContent = "Open link";

      const linkUrl = document.createElement("div");
      linkUrl.className = "herdr-tty-link-url";

      const linkActions = document.createElement("div");
      linkActions.className = "herdr-tty-link-actions";

      const linkCancel = document.createElement("button");
      linkCancel.type = "button";
      linkCancel.className = "herdr-tty-link-cancel";
      linkCancel.textContent = "Cancel";

      const linkCopy = document.createElement("button");
      linkCopy.type = "button";
      linkCopy.className = "herdr-tty-link-copy";
      linkCopy.textContent = "Copy";

      const linkOpen = document.createElement("button");
      linkOpen.type = "button";
      linkOpen.className = "herdr-tty-link-open";
      linkOpen.textContent = "Open";

      linkActions.appendChild(linkCancel);
      linkActions.appendChild(linkCopy);
      linkActions.appendChild(linkOpen);
      linkDialog.appendChild(linkTitle);
      linkDialog.appendChild(linkUrl);
      linkDialog.appendChild(linkActions);
      linkBackdrop.appendChild(linkDialog);
      document.body.appendChild(linkBackdrop);

      let activeLinkUri = "";
      let linkCloseTimer = 0;

      function closeLinkDialog() {
        clearTimeout(linkCloseTimer);
        linkCloseTimer = 0;
        activeLinkUri = "";
        linkBackdrop.hidden = true;
        linkCopy.disabled = false;
        linkCopy.textContent = "Copy";
      }

      function showLinkDialog(uri) {
        clearTimeout(linkCloseTimer);
        linkCloseTimer = 0;
        activeLinkUri = String(uri);
        linkUrl.textContent = activeLinkUri;
        linkCopy.disabled = false;
        linkCopy.textContent = "Copy";
        linkBackdrop.hidden = false;
      }

      function openTerminalLink(uri) {
        const opened = window.open(uri, "_blank", "noopener,noreferrer");
        if (opened) {
          try { opened.opener = null; } catch {}
        }
      }

      linkCancel.addEventListener("click", (event) => {
        event.preventDefault();
        event.stopPropagation();
        closeLinkDialog();
      });

      linkCopy.addEventListener("click", (event) => {
        event.preventDefault();
        event.stopPropagation();
        const uri = activeLinkUri;
        if (!uri) return;
        clearTimeout(linkCloseTimer);
        linkCloseTimer = 0;
        linkCopy.disabled = true;
        void copyText(uri).then((copied) => {
          if (activeLinkUri !== uri || linkBackdrop.hidden) return;
          linkCopy.disabled = false;
          linkCopy.textContent = copied ? "Copied" : "Copy unavailable";
          if (copied) {
            linkCloseTimer = window.setTimeout(closeLinkDialog, 600);
          }
        });
      });

      linkOpen.addEventListener("click", (event) => {
        event.preventDefault();
        event.stopPropagation();
        const uri = activeLinkUri;
        closeLinkDialog();
        if (uri) openTerminalLink(uri);
      });

      linkBackdrop.addEventListener("click", (event) => {
        if (event.target !== linkBackdrop) return;
        event.preventDefault();
        event.stopPropagation();
        closeLinkDialog();
      });

      document.addEventListener(
        "keydown",
        (event) => {
          if (linkBackdrop.hidden || event.key !== "Escape") return;
          event.preventDefault();
          event.stopImmediatePropagation();
          closeLinkDialog();
        },
        { capture: true },
      );

      window.term.options.linkHandler = {
        activate(event, uri) {
          if (!uri) return;
          event?.preventDefault?.();
          showLinkDialog(uri);
        },
      };
    }

    if (!touchEnabled) {
      const panelButton = document.createElement("button");
      panelButton.id = "desktop-panel-button";
      panelButton.type = "button";
      panelButton.innerHTML = '<span>Panel</span><span class="super-unread-badge" hidden></span>';
      panelButton.setAttribute("aria-expanded", "false");
      const desktopPosKey = "herdr-tty-desktop-panel-pos";
      let btnX = null;
      let btnY = null;
      let btnDrag = null;
      let suppressBtnClickUntil = 0;
      try {
        const saved = JSON.parse(window.localStorage.getItem(desktopPosKey) || "null");
        if (saved && Number.isFinite(saved.x) && Number.isFinite(saved.y)) {
          btnX = saved.x;
          btnY = saved.y;
        }
      } catch { /* Default to bottom-right. */ }
      function placeDesktopButton() {
        if (btnX === null || btnY === null) return;
        const maxX = Math.max(8, window.innerWidth - (panelButton.offsetWidth || 68) - 8);
        const maxY = Math.max(8, window.innerHeight - (panelButton.offsetHeight || 36) - 8);
        btnX = Math.max(8, Math.min(btnX, maxX));
        btnY = Math.max(8, Math.min(btnY, maxY));
        panelButton.style.right = "auto";
        panelButton.style.bottom = "auto";
        panelButton.style.left = `${btnX}px`;
        panelButton.style.top = `${btnY}px`;
      }
      panelButton.addEventListener("pointerdown", (event) => {
        if (event.button !== 0) return;
        const rect = panelButton.getBoundingClientRect?.();
        const startLeft = rect ? rect.left : (btnX ?? Math.max(8, window.innerWidth - 82));
        const startTop = rect ? rect.top : (btnY ?? Math.max(8, window.innerHeight - 50));
        btnDrag = {
          id: event.pointerId,
          startX: event.clientX,
          startY: event.clientY,
          x: startLeft,
          y: startTop,
          moved: false,
        };
      });
      panelButton.addEventListener("pointermove", (event) => {
        if (!btnDrag || event.pointerId !== btnDrag.id) return;
        const dx = event.clientX - btnDrag.startX;
        const dy = event.clientY - btnDrag.startY;
        if (!btnDrag.moved && Math.hypot(dx, dy) < 6) return;
        if (!btnDrag.moved) {
          btnDrag.moved = true;
          panelButton.setPointerCapture?.(event.pointerId);
          suppressBtnClickUntil = Infinity;
        }
        btnX = btnDrag.x + dx;
        btnY = btnDrag.y + dy;
        placeDesktopButton();
      });
      function finishBtnDrag(event) {
        if (!btnDrag || (event?.pointerId !== undefined && event.pointerId !== btnDrag.id)) return;
        const moved = btnDrag.moved;
        btnDrag = null;
        if (moved) {
          suppressBtnClickUntil = performance.now() + 250;
          try { window.localStorage.setItem(desktopPosKey, JSON.stringify({ x: btnX, y: btnY })); } catch { /* Ignore storage error. */ }
        }
      }
      panelButton.addEventListener("pointerup", finishBtnDrag);
      panelButton.addEventListener("pointercancel", finishBtnDrag);
      panelButton.addEventListener("lostpointercapture", finishBtnDrag);
      window.addEventListener("resize", placeDesktopButton, { passive: true });
      panelButton.addEventListener("click", () => {
        if (performance.now() < suppressBtnClickUntil) return;
        let panel = document.getElementById("touch-toolbar");
        if (!panel) {
          createInputToolbar(terminal);
          panel = document.getElementById("touch-toolbar");
        } else panel.hidden = !panel.hidden;
        panelButton.setAttribute("aria-expanded", String(!panel.hidden));
      });
      document.body.appendChild(panelButton);
      placeDesktopButton();
      window.dispatchEvent(new Event("herdr-panel-ready"));
      return;
    }
    createInputToolbar(terminal);

    let startX = 0;
    let startY = 0;
    let lastY = 0;
    let lastX = 0;
    let lastTime = 0;
    let velocity = 0;
    let dragging = false;
    let animation = 0;
    let holdTimer = 0;
    let activeTouches = 0;
    let selecting = false;
    let selectionMoved = false;
    let twoFinger = false;
    let twoFingerEligible = false;
    let twoFingerSent = false;
    let twoFingerStartTime = 0;
    let twoFingerStartX = 0;
    let twoFingerStartY = 0;
    let twoFingerX = 0;
    let twoFingerY = 0;
    let twoFingerMovement = 0;
    const terminalInput = terminal.querySelector?.(".xterm-helper-textarea");
    let savedTerminalReadOnly = null;
    let terminalInputRestoreTimer = 0;
    if (isIOS && terminalInput) {
      // On iOS, all typing goes through the floating panel input. Keeping
      // xterm's hidden textarea read-only and blurred stops ttyd reconnects,
      // terminal taps, and app resumes from stealing focus or raising the
      // virtual keyboard.
      terminalInput.readOnly = true;
      if (document.activeElement === terminalInput) terminalInput.blur?.();
    }

    function guardTerminalInputFromMouseTap() {
      if (!terminalInput) return;
      if (isIOS) {
        terminalInput.readOnly = true;
        return;
      }
      if (terminalInputRestoreTimer) clearTimeout(terminalInputRestoreTimer);
      terminalInputRestoreTimer = 0;
      if (savedTerminalReadOnly === null) {
        savedTerminalReadOnly = terminalInput.readOnly;
      }
      // xterm focuses this textarea before forwarding a mouse report. Keeping
      // it read-only for the touch gesture prevents a TUI click from opening
      // the virtual keyboard without interfering with the mouse report.
      terminalInput.readOnly = true;
    }

    function releaseTerminalInputGuard(delay) {
      if (savedTerminalReadOnly === null) return;
      if (terminalInputRestoreTimer) clearTimeout(terminalInputRestoreTimer);
      terminalInputRestoreTimer = window.setTimeout(() => {
        terminalInputRestoreTimer = 0;
        if (activeTouches !== 0 || savedTerminalReadOnly === null) return;
        terminalInput.readOnly = savedTerminalReadOnly;
        savedTerminalReadOnly = null;
      }, delay);
    }

    document.addEventListener(
      "mousedown",
      (event) => {
        if (
          savedTerminalReadOnly === null ||
          !terminal.contains(event.target)
        ) {
          return;
        }
        // Compatibility mouse events may arrive in a later task than
        // touchend. Keep the input guarded through xterm's mousedown handler,
        // then restore it after the mouse report has been forwarded.
        guardTerminalInputFromMouseTap();
        releaseTerminalInputGuard(0);
      },
      { capture: true },
    );

    function stopInertia() {
      if (animation) cancelAnimationFrame(animation);
      animation = 0;
      velocity = 0;
    }

    function cancelHold() {
      if (holdTimer) clearTimeout(holdTimer);
      holdTimer = 0;
    }

    function mouseTarget(clientX, clientY) {
      const target = document.elementFromPoint(clientX, clientY);
      return target && terminal.contains(target) ? target : terminal;
    }

    function sendMouse(type, clientX, clientY, button, buttons, forceSelection = false) {
      mouseTarget(clientX, clientY).dispatchEvent(
        new MouseEvent(type, {
          bubbles: true,
          cancelable: true,
          clientX,
          clientY,
          button,
          buttons,
          detail: type === "mousedown" ? 1 : 0,
          shiftKey: forceSelection,
          view: window,
        }),
      );
    }

    function beginSelection() {
      holdTimer = 0;
      if (activeTouches !== 1 || dragging || twoFinger) return;
      copySelectionText = "";
      selecting = true;
      selectionMoved = false;
      sendMouse("mousedown", startX, startY, 0, 1, true);
    }

    function finishSelection(clientX, clientY) {
      sendMouse("mouseup", clientX, clientY, 0, 0, true);
      selecting = false;
      const text = captureCopySelection();
      if (selectionMoved) void autoCopy(text);
    }

    function touchCenter(touches) {
      return {
        x: (touches[0].clientX + touches[1].clientX) / 2,
        y: (touches[0].clientY + touches[1].clientY) / 2,
      };
    }

    function startTwoFingerTap(event) {
      cancelHold();
      stopInertia();
      if (selecting) finishSelection(lastX, lastY);
      dragging = false;
      copyButton.hidden = true;
      const center = touchCenter(event.touches);
      twoFinger = true;
      twoFingerEligible = true;
      twoFingerSent = false;
      twoFingerStartTime = performance.now();
      twoFingerStartX = twoFingerX = center.x;
      twoFingerStartY = twoFingerY = center.y;
      twoFingerMovement = 0;
    }

    function sendRightClick() {
      sendMouse("mousedown", twoFingerX, twoFingerY, 2, 2);
      sendMouse("mouseup", twoFingerX, twoFingerY, 2, 0);
    }

    function sendWheel(deltaY, clientX, clientY) {
      terminal.dispatchEvent(
        new WheelEvent("wheel", {
          bubbles: true,
          cancelable: true,
          clientX,
          clientY,
          deltaMode: 0,
          deltaY,
          view: window,
        }),
      );
    }

    terminal.addEventListener(
      "touchstart",
      (event) => {
        if (event.target === copyButton) return;
        activeTouches = event.touches.length;
        guardTerminalInputFromMouseTap();
        copyButton.hidden = true;
        if (event.touches.length === 2) {
          startTwoFingerTap(event);
          event.preventDefault();
          event.stopImmediatePropagation();
          return;
        }
        if (event.touches.length !== 1) {
          cancelHold();
          twoFingerEligible = false;
          return;
        }
        stopInertia();
        const touch = event.touches[0];
        startX = lastX = touch.clientX;
        startY = lastY = touch.clientY;
        lastTime = performance.now();
        dragging = false;
        selectionMoved = false;
        cancelHold();
        holdTimer = window.setTimeout(beginSelection, holdDelay);
      },
      { capture: true, passive: false },
    );

    terminal.addEventListener(
      "touchmove",
      (event) => {
        if (event.target === copyButton) return;
        activeTouches = event.touches.length;
        if (twoFinger) {
          event.preventDefault();
          event.stopImmediatePropagation();
          if (event.touches.length !== 2) {
            twoFingerEligible = false;
            return;
          }
          const center = touchCenter(event.touches);
          twoFingerX = center.x;
          twoFingerY = center.y;
          twoFingerMovement = Math.max(
            twoFingerMovement,
            Math.hypot(center.x - twoFingerStartX, center.y - twoFingerStartY),
          );
          return;
        }
        if (event.touches.length !== 1) return;
        const touch = event.touches[0];
        if (selecting) {
          event.preventDefault();
          event.stopImmediatePropagation();
          if (Math.hypot(touch.clientX - startX, touch.clientY - startY) >= dragThreshold) {
            selectionMoved = true;
          }
          lastX = touch.clientX;
          lastY = touch.clientY;
          sendMouse("mousemove", lastX, lastY, 0, 1, true);
          captureCopySelection();
          return;
        }
        const now = performance.now();
        const deltaY = lastY - touch.clientY;
        if (!dragging && Math.hypot(touch.clientX - startX, touch.clientY - startY) < dragThreshold) {
          return;
        }

        dragging = true;
        cancelHold();
        event.preventDefault();
        event.stopImmediatePropagation();
        sendWheel(deltaY, touch.clientX, touch.clientY);

        const elapsed = Math.max(1, now - lastTime);
        const frameVelocity = (deltaY / elapsed) * 16.67;
        velocity = velocity * 0.65 + frameVelocity * 0.35;
        lastY = touch.clientY;
        lastX = touch.clientX;
        lastTime = now;
      },
      { capture: true, passive: false },
    );

    terminal.addEventListener(
      "touchend",
      (event) => {
        if (event.target === copyButton) return;
        activeTouches = event.touches.length;
        if (activeTouches === 0) releaseTerminalInputGuard(compatibilityMouseDelay);
        if (twoFinger) {
          event.preventDefault();
          event.stopImmediatePropagation();
          if (!twoFingerSent && event.touches.length < 2) {
            const elapsed = performance.now() - twoFingerStartTime;
            if (twoFingerEligible && elapsed <= twoFingerTapDelay && twoFingerMovement <= twoFingerTapDistance) {
              sendRightClick();
            }
            twoFingerSent = true;
          }
          if (event.touches.length === 0) {
            twoFinger = false;
            twoFingerEligible = false;
          }
          return;
        }
        cancelHold();
        if (selecting) {
          event.preventDefault();
          event.stopImmediatePropagation();
          const touch = event.changedTouches[0];
          finishSelection(touch ? touch.clientX : lastX, touch ? touch.clientY : lastY);
          return;
        }
        if (!dragging || Math.abs(velocity) < 0.35) return;
        const glide = () => {
          velocity *= 0.92;
          if (Math.abs(velocity) < 0.35) {
            animation = 0;
            return;
          }
          sendWheel(velocity, lastX, lastY);
          animation = requestAnimationFrame(glide);
        };
        animation = requestAnimationFrame(glide);
      },
      { capture: true, passive: false },
    );

    terminal.addEventListener(
      "touchcancel",
      (event) => {
        if (event.target === copyButton) return;
        cancelHold();
        stopInertia();
        activeTouches = 0;
        releaseTerminalInputGuard(0);
        twoFinger = false;
        twoFingerEligible = false;
        if (selecting) {
          const touch = event.changedTouches[0];
          finishSelection(touch ? touch.clientX : lastX, touch ? touch.clientY : lastY);
        }
      },
      { capture: true, passive: true },
    );
  }

  function findTerminal() {
    const terminal = document.querySelector(".xterm");
    if (!terminal) return false;
    attachTouchControls(terminal);
    return true;
  }

  if (!findTerminal()) {
    const observer = new MutationObserver(() => {
      if (findTerminal()) observer.disconnect();
    });
    observer.observe(document.body, { childList: true, subtree: true });
  }
})();
