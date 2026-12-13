"use strict";

const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

const source = fs.readFileSync(path.join(__dirname, "mobile.js"), "utf8");

function loadMobile({
  userAgent,
  platform = "",
  maxTouchPoints,
  layoutHeight = 1024,
  layoutWidth = 1366,
  deferTimers = false,
  reflectCSS = false,
  fontFamily = "",
  withFonts = false,
}) {
  const styles = new Map();
  const documentListeners = new Map();
  const fontListeners = new Map();
  const viewportListeners = new Map();
  const windowListeners = new Map();
  const windowCaptureListeners = new Map();
  const fittedWidths = [];
  const fittedLayouts = [];
  const fontFamilyAssignments = [];
  const refreshedRanges = [];
  let textureAtlasClears = 0;
  let resolveFontsReady = null;
  const terminalContainer = {clientWidth: layoutWidth, clientHeight: layoutHeight};
  let dynamicHeight = layoutHeight;
  if (reflectCSS) {
    Object.defineProperties(terminalContainer, {
      clientWidth: {get: () => parseFloat(styles.get("--herdr-tty-viewport-width")) || layoutWidth},
      clientHeight: {get: () => (parseFloat(styles.get("--herdr-tty-terminal-height")) || dynamicHeight) - 20},
    });
  }
  let clock = 0;
  const timers = new Map();
  const noop = () => {};
  let nextTimer = 1;

  const visualViewport = {
    height: layoutHeight,
    width: layoutWidth,
    offsetTop: 0,
    offsetLeft: 0,
    pageTop: 0,
    pageLeft: 0,
    addEventListener(name, listener) {
      viewportListeners.set(name, listener);
    },
  };
  const assignedURLs = [];
  const window = {
    visualViewport,
    innerHeight: layoutHeight,
    innerWidth: layoutWidth,
    scrollY: 0,
    scrollX: 0,
    addEventListener(name, listener, options) {
      (options?.capture ? windowCaptureListeners : windowListeners).set(name, listener);
    },
    dispatchEvent: noop,
    matchMedia: () => ({ matches: false }),
    setTimeout(callback, delay = 0) {
      const id = nextTimer++;
      if (deferTimers) timers.set(id, {callback, at: clock + delay});
      else callback();
      return id;
    },
  };
  const terminalInputs = [];
  let currentFontFamily = fontFamily;
  window.term = {
    rows: 24,
    options: {
      fontSize: 13,
      get fontFamily() { return currentFontFamily; },
      set fontFamily(value) {
        currentFontFamily = value;
        fontFamilyAssignments.push(value);
      },
    },
    clearTextureAtlas() {
      textureAtlasClears += 1;
    },
    refresh(start, end) {
      refreshedRanges.push([start, end]);
    },
    fit() {
      fittedWidths.push(visualViewport.width);
      fittedLayouts.push([terminalContainer.clientWidth, terminalContainer.clientHeight]);
    },
    input(data, wasUserInput) {
      terminalInputs.push({ data, wasUserInput });
    },
  };
  const document = {
    documentElement: {
      style: {
        setProperty(name, value) {
          styles.set(name, value);
        },
      },
    },
    body: {},
    fonts: withFonts
      ? {
          ready: new Promise((resolve) => { resolveFontsReady = resolve; }),
          addEventListener(name, listener) {
            fontListeners.set(name, listener);
          },
        }
      : undefined,
    addEventListener(name, listener) {
      documentListeners.set(name, listener);
    },
    querySelector: (selector) => selector === "#terminal-container" ? terminalContainer : null,
  };
  const context = {
    window,
    document,
    navigator: { userAgent, platform, maxTouchPoints },
    Event: class {},
    MutationObserver: class {
      observe() {}
      disconnect() {}
    },
    requestAnimationFrame(callback) {
      callback();
      return nextTimer++;
    },
    cancelAnimationFrame: noop,
    clearTimeout: (id) => timers.delete(id),
  };

  vm.runInNewContext(source, context, { filename: "mobile.js" });

  return {
    styles,
    fittedWidths,
    fittedLayouts,
    fontFamilyAssignments,
    refreshedRanges,
    get textureAtlasClears() { return textureAtlasClears; },
    get fontFamily() { return currentFontFamily; },
    async resolveFontsReady() {
      resolveFontsReady?.();
      await Promise.resolve();
      await Promise.resolve();
    },
    dispatchFontLoaded() {
      fontListeners.get("loadingdone")?.({});
    },
    advanceTime(ms) {
      clock += ms;
      for (const [id, task] of [...timers]) {
        if (task.at <= clock && timers.delete(id)) task.callback();
      }
    },
    setWindow(values) { Object.assign(window, values); },
    setDynamicHeight(height) { dynamicHeight = height; },
    setViewport(values) { Object.assign(visualViewport, values); },
    setLayout(values) { Object.assign(terminalContainer, values); },
    resizeViewport() { viewportListeners.get("resize")(); },
    scrollViewport() { viewportListeners.get("scroll")(); },
    resizeWindow() {
      let stopped = false;
      windowCaptureListeners.get("resize")?.({stopImmediatePropagation() { stopped = true; }});
      if (!stopped) {
        windowListeners.get("resize")?.();
        window.term.fit(); // ttyd's own window resize listener.
      }
      return stopped;
    },
    showPage() { windowListeners.get("pageshow")(); },
    setHidden(hidden) {
      document.hidden = hidden;
      documentListeners.get("visibilitychange")();
    },
    terminalInputs,
    dispatchKeyDown(overrides = {}) {
      let prevented = false;
      let stopped = false;
      documentListeners.get("keydown")({
        key: "Enter", shiftKey: true, keyCode: 13,
        target: { classList: { contains: (name) => name === "xterm-helper-textarea" } },
        preventDefault() { prevented = true; },
        stopImmediatePropagation() { stopped = true; },
        ...overrides,
      });
      return { prevented, stopped };
    },
    dispatchBeforeInput(overrides = {}) {
      let prevented = false;
      let stopped = false;
      const target = overrides.target || {
        classList: { contains: (name) => name === "xterm-helper-textarea" },
        selectionEnd: 2,
        selectionStart: 2,
        value: "中文",
        setSelectionRange(start, end) {
          this.selectionStart = start;
          this.selectionEnd = end;
        },
      };
      documentListeners.get("beforeinput")({
        cancelable: true,
        data: "，",
        defaultPrevented: false,
        inputType: "insertText",
        isComposing: false,
        target,
        preventDefault() {
          prevented = true;
        },
        stopImmediatePropagation() {
          stopped = true;
        },
        ...overrides,
      });
      return { prevented, stopped, target };
    },
    dispatchInput(overrides = {}) {
      let stopped = false;
      documentListeners.get("input")({
        data: "，",
        inputType: "insertText",
        stopImmediatePropagation() {
          stopped = true;
        },
        ...overrides,
      });
      return { stopped };
    },
    updateViewport({ height, width = layoutWidth, top = 0, left = 0 }) {
      visualViewport.height = height;
      visualViewport.width = width;
      visualViewport.offsetTop = top;
      visualViewport.offsetLeft = left;
      visualViewport.pageTop = top;
      visualViewport.pageLeft = left;
      documentListeners.get("focusin")();
    },
  };
}

function loadTouchMobile({
  copyEventSupported = true,
  deferTimers = false,
  promptValue = null,
  selection = "selected text",
  storage = new Map(),
  standalone = false,
  localStore = new Map(),
  fontSize = 15,
  userAgent = "Mozilla/5.0 (iPad) Version/26.0 Mobile/15E148 Safari/604.1",
  platform = "iPad",
  fetchImpl,
  beacons,
} = {}) {
  let reloads = 0;
  let clock = 0;
  const nativeOpens = [];
  const documentListeners = new Map();
  const windowListeners = new Map();
  const rootClasses = new Set();
  const rootStyles = new Map();
  const terminalInputs = [];
  const terminalPastes = [];
  const terminalEvents = [];
  const keyboardEvents = [];
  const prompts = [];
  const mutationObservers = [];
  const pendingTimers = new Map();
  const writeParsedListeners = [];
  let screenBufferType = "alternate";
  let screenCursorY = 0;
  let screenLines = [];
  let currentSelection = selection;
  let copiedText = "";
  let keyboardFocuses = 0;
  let nextTimer = 1;
  let selectedControl = null;
  let terminalFits = 0;
  let document;

  function setTimer(callback, delay = 0) {
    const timer = nextTimer++;
    if (delay >= 1000) return timer; // Connection retries are exercised against real ttyd in browser tests.
    if (deferTimers) pendingTimers.set(timer, callback);
    else callback();
    return timer;
  }

  function clearTimer(timer) {
    pendingTimers.delete(timer);
  }

  function createElement(tagName) {
    const listeners = new Map();
    const element = {
      tagName: tagName.toUpperCase(),
      children: [],
      dataset: {},
      style: {},
      attributes: new Map(),
      className: "",
      innerHTML: "",
      hidden: false,
      disabled: false,
      readOnly: false,
      offsetWidth: 0,
      offsetHeight: 0,
      textContent: "",
      value: "",
      parentNode: null,
      classList: {
        contains(name) {
          return element.className.split(/\s+/).includes(name);
        },
      },
      addEventListener(name, listener) {
        const registered = listeners.get(name) || [];
        registered.push(listener);
        listeners.set(name, registered);
      },
      appendChild(child) {
        child.parentNode = element;
        element.children.push(child);
        return child;
      },
      contains(target) {
        return target === element || element.children.some((child) => child.contains?.(target));
      },
      closest(selector) {
        const names = selector
          .split(",")
          .map((part) => part.trim().replace(/^\./, ""))
          .filter(Boolean);
        let node = element;
        while (node) {
          const own = (node.className || "").split(/\s+/);
          if (names.some((name) => own.includes(name))) return node;
          node = node.parentNode;
        }
        return null;
      },
      querySelector(selector) {
        const className = selector.startsWith(".") ? selector.slice(1) : "";
        for (const child of element.children) {
          if (className && child.classList?.contains(className)) return child;
          const nested = child.querySelector?.(selector);
          if (nested) return nested;
        }
        return null;
      },
      setAttribute(name, value) {
        element.attributes.set(name, String(value));
      },
      getAttribute(name) {
        return element.attributes.get(name) || null;
      },
      dispatchEvent(event) {
        if (element === helper) keyboardEvents.push(event);
        for (const listener of listeners.get(event.type) || []) listener(event);
        return !event.defaultPrevented;
      },
      focus() {
        document.activeElement = element;
        if (["INPUT", "TEXTAREA"].includes(element.tagName) && !element.readOnly) keyboardFocuses += 1;
      },
      blur() {
        if (document.activeElement === element) document.activeElement = body;
      },
      select() {
        selectedControl = element;
      },
      setSelectionRange() {
        selectedControl = element;
      },
      remove() {
        if (!element.parentNode) return;
        element.parentNode.children = element.parentNode.children.filter((child) => child !== element);
        element.parentNode = null;
      },
      listeners,
    };
    return element;
  }

  const rootElement = createElement("html");
  rootElement.style.setProperty = (name, value) => rootStyles.set(name, value);
  rootElement.classList = {
    contains: (name) => rootClasses.has(name),
    toggle(name, enabled) {
      if (enabled) rootClasses.add(name);
      else rootClasses.delete(name);
    },
  };
  const body = createElement("body");
  const terminal = createElement("div");
  terminal.className = "xterm";
  const helper = createElement("textarea");
  helper.className = "xterm-helper-textarea";
  terminal.appendChild(helper);

  function dispatchDocument(name, event) {
    for (const listener of documentListeners.get(name) || []) listener(event);
  }
  function dispatchWindow(name, event) {
    for (const listener of windowListeners.get(name) || []) listener(event);
  }

  document = {
    documentElement: rootElement,
    body,
    activeElement: body,
    hidden: false,
    createElement,
    addEventListener(name, listener) {
      const registered = documentListeners.get(name) || [];
      registered.push(listener);
      documentListeners.set(name, registered);
    },
    querySelector(selector) {
      if (selector === ".xterm") return terminal;
      if (selector === ".xterm-helper-textarea") return helper;
      return null;
    },
    elementFromPoint: () => terminal,
    getSelection: () => ({ toString: () => "" }),
    execCommand(command) {
      if (command !== "copy" || !selectedControl) return false;
      if (copyEventSupported) {
        for (const listener of selectedControl.listeners.get("copy") || []) {
          listener({
            clipboardData: {
              setData(type, value) {
                if (type === "text/plain") copiedText = value;
              },
            },
            preventDefault() {},
          });
        }
      }
      return copyEventSupported;
    },
  };

  const visualViewport = {
    height: 1024,
    width: 1366,
    offsetTop: 0,
    offsetLeft: 0,
    pageTop: 0,
    pageLeft: 0,
    addEventListener() {},
  };
  const assignedURLs = [];
  const window = {
    visualViewport,
    innerHeight: 1024,
    innerWidth: 1366,
    scrollY: 0,
    scrollX: 0,
    isSecureContext: false,
    sessionStorage: {
      getItem: (key) => storage.get(key) ?? null,
      setItem: (key, value) => storage.set(key, value),
    },
    localStorage: {
      getItem: (key) => localStore.get(key) ?? null,
      setItem: (key, value) => localStore.set(key, value),
    },
    addEventListener(name, listener) {
      const registered = windowListeners.get(name) || [];
      registered.push(listener);
      windowListeners.set(name, registered);
    },
    dispatchEvent() {},
    matchMedia: (query) => ({ matches: query === "(display-mode: standalone)" ? standalone : true }),
    location: {
      href: "https://terminal.example:7681/terminal/",
      pathname: "/terminal/",
      reload() { reloads += 1; },
      assign(target) { assignedURLs.push(target); },
    },
    open(...args) {
      nativeOpens.push(args);
      return { opener: {}, location: {} };
    },
    setTimeout: setTimer,
    prompt(...args) {
      prompts.push(args);
      return promptValue;
    },
  };
  window.term = {
    modes: { applicationCursorKeysMode: false },
    buffer: {
      active: {
        get length() {
          return screenLines.length;
        },
        get type() {
          return screenBufferType;
        },
        baseY: 0,
        get cursorY() {
          return screenCursorY;
        },
        viewportY: 0,
        getLine(row) {
          const text = screenLines[row];
          if (text === undefined) return undefined;
          return { translateToString: () => text };
        },
      },
    },
    rows: 40,
    options: { fontSize },
    fit() {
      terminalFits += 1;
    },
    input(data, wasUserInput) {
      terminalInputs.push({ data, wasUserInput });
      terminalEvents.push({ data, type: "input" });
    },
    paste(data) {
      terminalPastes.push(data);
      terminalEvents.push({ data, type: "paste" });
    },
    getSelection: () => currentSelection,
    focus() {
      helper.focus();
    },
    onWriteParsed(listener) {
      writeParsedListeners.push(listener);
      return { dispose() {} };
    },
  };

  const context = {
    window,
    document,
    navigator: {
      userAgent,
      platform,
      maxTouchPoints: 5,
      standalone,
      ...(beacons ? { sendBeacon: (url, data) => { beacons.push({ url, data }); return true; } } : {}),
    },
    ...(fetchImpl ? { fetch: fetchImpl, AbortSignal: { timeout: () => undefined } } : {}),
    Blob,
    Event: class {},
    URL,
    KeyboardEvent: class {
      constructor(type, init) {
        this.type = type;
        Object.assign(this, init);
      }
    },
    performance: { now: () => clock },
    MouseEvent: class {
      constructor(type, init) {
        this.type = type;
        Object.assign(this, init);
      }
    },
    MutationObserver: class {
      constructor(callback) {
        this.callback = callback;
        mutationObservers.push(this);
      }
      observe() {}
      disconnect() {}
    },
    requestAnimationFrame(callback) {
      callback();
      return 1;
    },
    cancelAnimationFrame() {},
    clearTimeout: clearTimer,
  };
  vm.runInNewContext(source, context, { filename: "mobile.js" });

  const copyButton = body.children.find((child) => child.className === "herdr-tty-copy-button");
  const toolbar = body.children.find((child) => child.className === "herdr-tty-input-toolbar");

  return {
    window,
    body,
    root: rootElement,
    dispatchDocument,
    dispatchWindow,
    setHidden(hidden) {
      document.hidden = hidden;
      dispatchDocument("visibilitychange", {});
    },
    get terminalFocused() {
      return document.activeElement === helper;
    },
    nativeOpens,
    assignedURLs,
    get reloads() { return reloads; },
    advanceTime(ms) { clock += ms; },
    get fontSize() { return window.term.options.fontSize; },
    copyButton,
    toolbar,
    terminal,
    terminalInputs,
    terminalPastes,
    terminalEvents,
    keyboardEvents,
    prompts,
    get keyboardFocuses() {
      return keyboardFocuses;
    },
    get terminalFits() {
      return terminalFits;
    },
    get terminalInputReadOnly() {
      return helper.readOnly;
    },
    get copiedText() {
      return copiedText;
    },
    focusTerminal() {
      helper.focus();
      dispatchDocument("focusin", { target: helper });
    },
    focusPasteInput() {
      const input = toolbar.querySelector(".herdr-tty-paste-input");
      input.focus();
      dispatchDocument("focusin", { target: input });
    },
    async click(element) {
      if (element.disabled) return;
      const event = { preventDefault() {}, stopPropagation() {} };
      for (const listener of element.listeners.get("click") || []) listener(event);
      await Promise.resolve();
      await Promise.resolve();
    },
    clickPage(element) {
      let prevented = false;
      let stopped = false;
      dispatchDocument("click", {
        target: element,
        preventDefault() {
          prevented = true;
        },
        stopImmediatePropagation() {
          stopped = true;
        },
      });
      return { prevented, stopped };
    },
    trigger(element, name) {
      const event = { preventDefault() {}, stopPropagation() {} };
      for (const listener of element.listeners.get(name) || []) listener(event);
    },
    setSelection(value) {
      currentSelection = value;
    },
    setConnectionOverlay(message) {
      let overlay = terminal.children.find(
        (child) => child.dataset.herdrWebTest === "connection-overlay",
      );
      if (!overlay) {
        overlay = createElement("div");
        overlay.dataset.herdrWebTest = "connection-overlay";
        terminal.appendChild(overlay);
      }
      overlay.textContent = message;
      for (const observer of mutationObservers) observer.callback([]);
    },
    setTerminalScreen(lines, { cursorY = 0, type = "alternate" } = {}) {
      screenLines = lines;
      screenCursorY = cursorY;
      screenBufferType = type;
      for (const listener of writeParsedListeners) listener();
    },
    get pasteInputFocused() {
      return document.activeElement === toolbar.querySelector(".herdr-tty-paste-input");
    },
    toolbarButton(name) {
      function find(node) {
        if (node.dataset.action === name) return node;
        for (const child of node.children) {
          const button = find(child);
          if (button) return button;
        }
      }
      return find(toolbar);
    },
    get pasteInput() {
      return toolbar.querySelector(".herdr-tty-paste-input");
    },
    rootHasClass(name) {
      return rootClasses.has(name);
    },
    rootStyle(name) {
      return rootStyles.get(name);
    },
    runTimers() {
      while (pendingTimers.size > 0) {
        const timers = [...pendingTimers.values()];
        pendingTimers.clear();
        for (const callback of timers) callback();
      }
    },
    mouseDownTerminal() {
      dispatchDocument("mousedown", { target: terminal });
      // Model xterm's target-phase mousedown handler, which focuses its hidden
      // textarea before forwarding the mouse report to the terminal app.
      helper.focus();
    },
    touchTerminal(name, touches, changedTouches = []) {
      let prevented = false;
      let stopped = false;
      const event = {
        changedTouches,
        target: terminal,
        touches,
        preventDefault() {
          prevented = true;
        },
        stopImmediatePropagation() {
          stopped = true;
        },
      };
      for (const listener of terminal.listeners.get(name) || []) listener(event);
      return { prevented, stopped };
    },
    dispatchContextMenu(target) {
      let prevented = false;
      dispatchDocument("contextmenu", {
        target,
        preventDefault() {
          prevented = true;
        },
      });
      return prevented;
    },
  };
}

test("copy button writes the xterm selection on LAN HTTP", async () => {
  const runtime = loadTouchMobile({ selection: "draft command" });

  await runtime.click(runtime.copyButton);

  assert.equal(runtime.copiedText, "draft command");
  assert.equal(runtime.copyButton.hidden, true);
  assert.equal(runtime.copyButton.disabled, false);
});

test("copy button preserves selection before focus clears it", async () => {
  const runtime = loadTouchMobile({ selection: "captured text" });

  runtime.trigger(runtime.copyButton, "pointerdown");
  runtime.setSelection("");
  await runtime.click(runtime.copyButton);

  assert.equal(runtime.copiedText, "captured text");
  assert.equal(runtime.copyButton.hidden, true);
});

test("copy button offers a native manual field when WebKit rejects programmatic copy", async () => {
  const runtime = loadTouchMobile({ copyEventSupported: false, selection: "manual text" });

  await runtime.click(runtime.copyButton);

  assert.deepEqual(runtime.prompts, [["Copy selected text", "manual text"]]);
  assert.equal(runtime.copyButton.hidden, false);
  assert.equal(runtime.copyButton.disabled, false);
});

test("terminal taps stay guarded through the compatibility mousedown", () => {
  const runtime = loadTouchMobile({
    deferTimers: true,
    userAgent: "Mozilla/5.0 (Linux; Android 15) Mobile Safari/537.36",
    platform: "Linux armv8l",
  });
  const touch = { clientX: 120, clientY: 80 };

  runtime.touchTerminal("touchstart", [touch]);
  assert.equal(runtime.terminalInputReadOnly, true);
  runtime.touchTerminal("touchend", [], [touch]);
  assert.equal(runtime.terminalInputReadOnly, true);

  runtime.mouseDownTerminal();
  assert.equal(runtime.keyboardFocuses, 0);
  assert.equal(runtime.terminalInputReadOnly, true);

  runtime.runTimers();
  assert.equal(runtime.terminalInputReadOnly, false);
});

test("iOS keeps xterm textarea read-only and blurred across taps, reconnects, and app resume", async () => {
  const runtime = loadTouchMobile({ deferTimers: true });
  const touch = { clientX: 120, clientY: 80 };

  assert.equal(runtime.terminalInputReadOnly, true);
  assert.equal(runtime.terminalFocused, false);
  assert.equal(runtime.keyboardFocuses, 0);

  // Tapping the terminal never opens the keyboard or leaves focus on xterm.
  runtime.touchTerminal("touchstart", [touch]);
  runtime.touchTerminal("touchend", [], [touch]);
  runtime.mouseDownTerminal();
  runtime.focusTerminal();
  runtime.runTimers();
  assert.equal(runtime.terminalInputReadOnly, true);
  assert.equal(runtime.terminalFocused, false);
  assert.equal(runtime.keyboardFocuses, 0);

  // Explicit tap on the panel input opens the keyboard.
  runtime.focusPasteInput();
  assert.equal(runtime.pasteInputFocused, true);
  assert.equal(runtime.keyboardFocuses, 1);

  // Suspending blurs the draft so returning does not auto-raise the keyboard.
  runtime.setHidden(true);
  assert.equal(runtime.pasteInputFocused, false);
  assert.equal(runtime.terminalFocused, false);

  // Returning and reconnecting keeps both terminal and draft unfocused.
  runtime.setConnectionOverlay("Press ⏎ to Reconnect");
  runtime.setHidden(false);
  await runtime.click(runtime.toolbarButton("input"));
  runtime.focusTerminal();
  runtime.setConnectionOverlay("Reconnected");
  runtime.runTimers();
  assert.equal(runtime.terminalFocused, false);
  assert.equal(runtime.pasteInputFocused, false);
  assert.equal(runtime.keyboardFocuses, 1);
  assert.equal(runtime.terminalInputReadOnly, true);

  // pagehide also blurs the panel input if it was active.
  runtime.focusPasteInput();
  assert.equal(runtime.pasteInputFocused, true);
  assert.equal(runtime.keyboardFocuses, 2);
  runtime.dispatchWindow("pagehide", {});
  assert.equal(runtime.pasteInputFocused, false);
});

test("floating composer stays visible and only its input opens the keyboard", () => {
  const runtime = loadTouchMobile({ deferTimers: true });
  const touch = { clientX: 120, clientY: 80 };
  const fitsBeforeTap = runtime.terminalFits;

  assert.equal(runtime.toolbar.hidden, false);
  runtime.touchTerminal("touchstart", [touch]);
  assert.equal(runtime.toolbar.hidden, false);
  assert.equal(runtime.terminalFits, fitsBeforeTap);
  runtime.touchTerminal("touchend", [], [touch]);
  runtime.mouseDownTerminal();
  assert.equal(runtime.toolbar.hidden, false);
  assert.equal(runtime.terminalFits, fitsBeforeTap);

  runtime.touchTerminal("click", []);
  assert.equal(runtime.toolbar.hidden, false);
  assert.equal(runtime.terminalFits, fitsBeforeTap);
  assert.equal(runtime.keyboardFocuses, 0);

  runtime.focusPasteInput();
  assert.equal(runtime.keyboardFocuses, 1);
  runtime.runTimers();
});

test("Herdr text dialogs focus the mobile composer once when they open", () => {
  const runtime = loadTouchMobile({
    userAgent: "Mozilla/5.0 (Linux; Android 15) Mobile Safari/537.36",
    platform: "Linux armv8l",
  });
  const dialog = [
    "╭────────────────────────────────────╮",
    "│ new tab                            │",
    "│ draft█                             │",
    "│ ↵ save    ^c clear    esc cancel   │",
    "╰────────────────────────────────────╯",
  ];

  runtime.setTerminalScreen(dialog, { cursorY: 4 });

  assert.equal(runtime.toolbar.hidden, false);
  assert.equal(runtime.pasteInputFocused, true);
  assert.equal(runtime.keyboardFocuses, 1);

  runtime.focusTerminal();
  runtime.setTerminalScreen(dialog, { cursorY: 4 });
  assert.equal(runtime.pasteInputFocused, false);
  assert.equal(runtime.keyboardFocuses, 2);

  runtime.setTerminalScreen(["regular Herdr screen"]);
  runtime.setTerminalScreen([
    "╭────────────────────────────────────╮",
    "│ rename pane                        │",
    "│                                    │",
    "│ ↵ save    ^c clear    esc cancel   │",
    "╰────────────────────────────────────╯",
  ], { cursorY: 2 });
  assert.equal(runtime.pasteInputFocused, true);
  assert.equal(runtime.keyboardFocuses, 3);
});

test("ordinary terminal text does not trigger Herdr dialog focus", () => {
  const runtime = loadTouchMobile();

  runtime.setTerminalScreen([
    "documentation for a new tab",
    "the save and clear actions are described here",
  ]);
  assert.equal(runtime.pasteInputFocused, false);
  assert.equal(runtime.keyboardFocuses, 0);

  runtime.setTerminalScreen([
    "new tab",
    "source text █",
    "save clear cancel",
    "$ ",
  ], { cursorY: 3 });
  assert.equal(runtime.pasteInputFocused, false);
  assert.equal(runtime.keyboardFocuses, 0);

  runtime.setTerminalScreen([
    "│ rename pane                         │",
    "│ ↵ save    ^c clear    esc cancel    │",
  ], { cursorY: 1, type: "normal" });
  assert.equal(runtime.pasteInputFocused, false);
  assert.equal(runtime.keyboardFocuses, 0);
});

test("Send only pastes while Panel Enter submits any remaining draft", async () => {
  const runtime = loadTouchMobile();
  runtime.focusPasteInput();
  runtime.pasteInput.value = "first draft";
  await runtime.click(runtime.toolbarButton("send"));
  assert.equal(runtime.pasteInput.value, "");
  assert.deepEqual(runtime.terminalInputs, []);
  runtime.pasteInput.value = "second draft";
  await runtime.click(runtime.toolbarButton("input"));
  assert.equal(runtime.pasteInput.value, "");
  await runtime.click(runtime.toolbarButton("input"));
  assert.deepEqual(runtime.terminalEvents, [
    { data: "first draft", type: "paste" },
    { data: "second draft", type: "paste" },
    { data: "\r", type: "input" },
    { data: "\r", type: "input" },
  ]);
});

test("Panel draft survives repeated reloads and sent text stays cleared", async () => {
  const storage = new Map();
  const first = loadTouchMobile({ storage });
  first.pasteInput.value = "中文草稿\nsecond line";
  first.pasteInput.dispatchEvent({ type: "input" });
  assert.equal(loadTouchMobile({ storage }).pasteInput.value, "中文草稿\nsecond line");
  const restored = loadTouchMobile({ storage });
  assert.equal(restored.pasteInput.value, "中文草稿\nsecond line");
  await restored.click(restored.toolbarButton("send"));
  assert.equal(loadTouchMobile({ storage }).pasteInput.value, "");
});

test("Space shortcut sends a space character", async () => {
  const runtime = loadTouchMobile();

  const spaceButton = runtime.toolbarButton("space");
  assert.equal(spaceButton.textContent, "Space");
  assert.equal(spaceButton.getAttribute("title"), "Space");
  assert.equal(runtime.toolbarButton("option"), undefined);

  await runtime.click(spaceButton);
  await runtime.click(runtime.toolbarButton("delete"));
  await runtime.click(runtime.toolbarButton("right"));
  await runtime.click(runtime.toolbarButton("escape"));

  assert.deepEqual(runtime.terminalInputs, [
    { data: " ", wasUserInput: true },
    { data: "\x7f", wasUserInput: true },
    { data: "\x1b[C", wasUserInput: true },
    { data: "\x1b", wasUserInput: true },
  ]);
});

test("reconnect input dispatches ttyd Enter and preserves the draft", async () => {
  const runtime = loadTouchMobile();

  runtime.focusTerminal();
  runtime.pasteInput.value = "keep this command";
  runtime.setConnectionOverlay("Press ⏎ to Reconnect");

  const escape = runtime.toolbarButton("escape");
  const input = runtime.toolbarButton("input");
  assert.equal(escape.disabled, true);
  assert.equal(input.disabled, false);
  assert.equal(input.getAttribute("aria-label"), "Reconnect");
  assert.match(input.innerHTML, /<svg/);

  await runtime.click(escape);
  await runtime.click(input);

  assert.equal(runtime.pasteInput.value, "keep this command");
  assert.deepEqual(runtime.terminalInputs, []);
  assert.deepEqual(runtime.terminalPastes, []);
  assert.equal(runtime.keyboardEvents.length, 1);
  assert.equal(runtime.keyboardEvents[0].type, "keydown");
  assert.equal(runtime.keyboardEvents[0].key, "Enter");
  assert.equal(runtime.keyboardEvents[0].code, "Enter");
  assert.equal(input.disabled, true);
  assert.equal(input.getAttribute("aria-label"), "Reconnecting");

  runtime.setConnectionOverlay("Reconnected");
  assert.equal(escape.disabled, false);
  assert.equal(input.disabled, false);

  await runtime.click(runtime.toolbarButton("send"));
  assert.deepEqual(runtime.terminalInputs, []);
  await runtime.click(input);
  assert.equal(runtime.pasteInput.value, "");
  assert.deepEqual(runtime.terminalPastes, ["keep this command"]);
  assert.deepEqual(runtime.terminalInputs, [{ data: "\r", wasUserInput: true }]);
});

test("reconnect returns focus to the draft when it had focus before the drop", async () => {
  const runtime = loadTouchMobile({
    userAgent: "Mozilla/5.0 (Linux; Android 15) Mobile Safari/537.36",
    platform: "Linux armv8l",
  });

  runtime.focusPasteInput();
  runtime.setConnectionOverlay("Press ⏎ to Reconnect");
  await runtime.click(runtime.toolbarButton("input"));
  // ttyd focuses xterm when the socket reopens.
  runtime.focusTerminal();
  assert.equal(runtime.pasteInputFocused, false);

  runtime.setConnectionOverlay("Reconnected");
  runtime.runTimers();
  assert.equal(runtime.pasteInputFocused, true);
});

test("reconnect leaves terminal focus alone when the draft was not focused", async () => {
  const runtime = loadTouchMobile();

  runtime.focusTerminal();
  runtime.setConnectionOverlay("Press ⏎ to Reconnect");
  await runtime.click(runtime.toolbarButton("input"));
  runtime.setConnectionOverlay("Reconnected");
  runtime.runTimers();
  assert.equal(runtime.pasteInputFocused, false);
});

test("any page click reconnects once when the connection is closed", () => {
  const runtime = loadTouchMobile();

  assert.deepEqual(runtime.clickPage(runtime.terminal), {
    prevented: false,
    stopped: false,
  });
  assert.equal(runtime.keyboardEvents.length, 0);

  runtime.pasteInput.value = "keep this command";
  runtime.setConnectionOverlay("Connection Closed");

  assert.deepEqual(runtime.clickPage(runtime.terminal), {
    prevented: true,
    stopped: true,
  });
  assert.equal(runtime.keyboardEvents.length, 1);
  assert.equal(runtime.keyboardEvents[0].key, "Enter");
  assert.equal(runtime.pasteInput.value, "keep this command");
  assert.equal(runtime.toolbarButton("input").disabled, true);

  assert.deepEqual(runtime.clickPage(runtime.pasteInput), {
    prevented: false,
    stopped: false,
  });
  assert.equal(runtime.keyboardEvents.length, 1);
});

test("reconnecting disables terminal actions without disabling draft editing", async () => {
  const runtime = loadTouchMobile();

  runtime.focusTerminal();
  runtime.pasteInput.value = "editable draft";
  runtime.setConnectionOverlay("Reconnecting...");

  assert.equal(runtime.toolbarButton("escape").disabled, true);
  assert.equal(runtime.toolbarButton("input").disabled, true);
  assert.equal(runtime.pasteInput.disabled, false);
  await runtime.click(runtime.toolbarButton("input"));
  assert.equal(runtime.pasteInput.value, "editable draft");
  assert.deepEqual(runtime.terminalEvents, []);
});

test("context menu is allowed only on the paste input", () => {
  const runtime = loadTouchMobile();

  // Long-press paste menus must keep working on the bottom input...
  assert.equal(runtime.dispatchContextMenu(runtime.pasteInput), false);
  // ...while the terminal keeps its menu suppressed (two-finger right-click)...
  assert.equal(runtime.dispatchContextMenu(runtime.terminal), true);
  // ...and the rest of the toolbar gets no free pass either.
  assert.equal(runtime.dispatchContextMenu(runtime.toolbar), true);
});

test("iOS virtual Chinese punctuation is forwarded as non-composition input", () => {
  const runtime = loadMobile({
    userAgent: "Mozilla/5.0 (iPhone) CriOS/140.0 Mobile/15E148 Safari/604.1",
    maxTouchPoints: 5,
  });

  const result = runtime.dispatchBeforeInput({ data: "，。！？" });

  assert.equal(result.prevented, true);
  assert.equal(result.stopped, true);
  assert.deepEqual(runtime.terminalInputs, [{ data: "，。！？", wasUserInput: true }]);
});

test("non-cancelable iOS punctuation is restored and forwarded once on input", () => {
  const runtime = loadMobile({
    userAgent: "Mozilla/5.0 (iPhone) Version/26.0 Mobile/15E148 Safari/604.1",
    maxTouchPoints: 5,
  });

  const before = runtime.dispatchBeforeInput({ cancelable: false, data: "、" });
  assert.equal(before.prevented, false);
  assert.equal(before.stopped, true);
  assert.deepEqual(runtime.terminalInputs, []);

  before.target.value = "中文、";
  before.target.selectionStart = before.target.selectionEnd = 3;
  const input = runtime.dispatchInput({ data: "、", target: before.target });

  assert.equal(input.stopped, true);
  assert.equal(before.target.value, "中文");
  assert.equal(before.target.selectionStart, 2);
  assert.equal(before.target.selectionEnd, 2);
  assert.deepEqual(runtime.terminalInputs, [{ data: "、", wasUserInput: true }]);
});

for (const input of [
  { name: "ordinary text", overrides: { data: "中" } },
  { name: "active composition", overrides: { isComposing: true } },
  { name: "deletion", overrides: { data: null, inputType: "deleteContentBackward" } },
  {
    name: "non-terminal input",
    overrides: { target: { classList: { contains: () => false }, dispatchEvent() {} } },
  },
]) {
  test(`iOS punctuation fallback ignores ${input.name}`, () => {
    const runtime = loadMobile({
      userAgent: "Mozilla/5.0 (iPhone) Version/26.0 Mobile/15E148 Safari/604.1",
      maxTouchPoints: 5,
    });

    const result = runtime.dispatchBeforeInput(input.overrides);

    assert.equal(result.prevented, false);
    assert.equal(result.stopped, false);
    assert.deepEqual(runtime.terminalInputs, []);
  });
}

test("non-iOS virtual keyboards keep native input handling", () => {
  const runtime = loadMobile({
    userAgent: "Mozilla/5.0 (Linux; Android 16) Chrome/140.0 Mobile Safari/537.36",
    maxTouchPoints: 5,
  });

  const result = runtime.dispatchBeforeInput({ data: "，" });

  assert.equal(result.prevented, false);
  assert.equal(result.stopped, false);
  assert.deepEqual(runtime.terminalInputs, []);
});


test("terminal Shift+Enter preserves its modifier without sending a submit", () => {
  const runtime = loadMobile({ userAgent: "Chrome", maxTouchPoints: 0 });
  assert.deepEqual(runtime.dispatchKeyDown(), { prevented: true, stopped: true });
  assert.deepEqual(runtime.terminalInputs, [{ data: "\x1b[13;2u", wasUserInput: true }]);
});

for (const overrides of [
  { shiftKey: false }, { isComposing: true }, { keyCode: 229 },
  { ctrlKey: true }, { altKey: true }, { metaKey: true },
  { defaultPrevented: true },
  { target: { classList: { contains: () => false } } },
]) {
  test(`Shift+Enter leaves other input paths alone: ${JSON.stringify(overrides)}`, () => {
    const runtime = loadMobile({ userAgent: "Chrome", maxTouchPoints: 0 });
    assert.deepEqual(runtime.dispatchKeyDown(overrides), { prevented: false, stopped: false });
    assert.deepEqual(runtime.terminalInputs, []);
  });
}


test("Mac IME punctuation defers the ASCII key and forwards committed Chinese text", () => {
  const runtime = loadMobile({ userAgent: "Macintosh Chrome", platform: "MacIntel", maxTouchPoints: 0 });
  const target = { classList: { contains: () => true } };
  assert.deepEqual(runtime.dispatchKeyDown({ key: ",", keyCode: 188, shiftKey: false, target }),
    { prevented: false, stopped: true });
  assert.deepEqual(runtime.terminalInputs, []);
  assert.equal(runtime.dispatchBeforeInput({ data: "，", target }).prevented, true);
  assert.deepEqual(runtime.terminalInputs, [{ data: "，", wasUserInput: true }]);
});

test("Mac native punctuation preserves English input and shortcut/composition handling", () => {
  const runtime = loadMobile({ userAgent: "Macintosh Chrome", platform: "MacIntel", maxTouchPoints: 0 });
  const target = { classList: { contains: () => true } };
  runtime.dispatchKeyDown({ key: ",", keyCode: 188, shiftKey: false, target });
  runtime.dispatchBeforeInput({ data: ",", target });
  assert.deepEqual(runtime.terminalInputs, [{ data: ",", wasUserInput: true }]);
  for (const override of [{ ctrlKey: true }, { metaKey: true }, { altKey: true }, { isComposing: true }, { keyCode: 229 }]) {
    assert.deepEqual(runtime.dispatchKeyDown({ key: ",", shiftKey: false, ...override }),
      { prevented: false, stopped: false });
  }
});

test("home-screen app hands terminal links to Safari", () => {
  const runtime = loadTouchMobile({ standalone: true });
  const opened = runtime.window.open();
  opened.opener = null;
  opened.location.href = "https://example.com/a?b=1";
  assert.equal(runtime.window.location.href, "x-safari-https://example.com/a?b=1");
  runtime.window.open("http://example.com/x");
  assert.equal(runtime.window.location.href, "x-safari-http://example.com/x");
  assert.equal(runtime.nativeOpens.length, 0);

  const browser = loadTouchMobile();
  browser.window.open();
  assert.equal(browser.nativeOpens.length, 1);
});

test("home-screen app shows a reload button that keeps the draft", async () => {
  assert.equal(loadTouchMobile().toolbarButton("reload"), undefined);
  const storage = new Map();
  const runtime = loadTouchMobile({ standalone: true, storage });
  runtime.pasteInput.value = "未发送";
  await runtime.click(runtime.toolbarButton("reload"));
  assert.equal(runtime.reloads, 1);
  assert.equal(storage.get("herdr-tty-draft"), "未发送");
});

function dragPanel(runtime, fromX, toX, fromY = 100, toY = fromY) {
  const { toolbar } = runtime;
  toolbar.setPointerCapture = () => {};
  const fire = (name, clientX, clientY) => {
    const event = { pointerId: 1, button: 0, clientX, clientY, target: toolbar, preventDefault() {} };
    for (const listener of toolbar.listeners.get(name) || []) listener(event);
  };
  fire("pointerdown", fromX, fromY);
  fire("pointermove", toX, toY);
  fire("pointerup", toX, toY);
}

test("dragging the panel past an edge docks it, and it stays docked across reloads", async () => {
  const localStore = new Map();
  const runtime = loadTouchMobile({ localStore });
  runtime.toolbar.offsetWidth = 420;
  const content = runtime.toolbar.children.find((child) => child.id === "panel-content");
  dragPanel(runtime, 1000, 500); // an ordinary move keeps it open
  assert.equal(runtime.toolbar.dataset.collapsed, "false");
  dragPanel(runtime, 1000, 50); // 96px past the left edge
  assert.equal(runtime.toolbar.dataset.collapsed, "true");
  assert.equal(runtime.toolbar.dataset.dock, "left");
  assert.equal(content.hidden, true);
  assert.equal(runtime.toolbarButton("collapse"), undefined);

  const reloaded = loadTouchMobile({ localStore });
  assert.equal(reloaded.toolbar.dataset.collapsed, "true");
  await reloaded.click(reloaded.toolbarButton("expand"));
  assert.equal(reloaded.toolbar.dataset.collapsed, "false");
  assert.equal(loadTouchMobile({ localStore }).toolbar.dataset.collapsed, "false");
});

test("Herdr text dialogs expand a collapsed panel before focusing the draft", async () => {
  const localStore = new Map([["herdr-tty-panel-collapsed", "1"]]);
  const runtime = loadTouchMobile({
    localStore,
    userAgent: "Mozilla/5.0 (Linux; Android 15) Mobile Safari/537.36",
    platform: "Linux armv8l",
  });
  runtime.setTerminalScreen([
    "│ Rename tab                │",
    "│ name█                     │",
    "│ save  clear  cancel       │",
  ]);
  assert.equal(runtime.toolbar.dataset.collapsed, "false");
  assert.equal(runtime.pasteInputFocused, true);
});

test("Herdr text dialogs on iOS expand a collapsed panel without opening the keyboard", async () => {
  const localStore = new Map([["herdr-tty-panel-collapsed", "1"]]);
  const runtime = loadTouchMobile({ localStore });
  runtime.setTerminalScreen([
    "│ Rename tab                │",
    "│ name█                     │",
    "│ save  clear  cancel       │",
  ]);
  assert.equal(runtime.toolbar.dataset.collapsed, "false");
  assert.equal(runtime.pasteInputFocused, false);
  assert.equal(runtime.keyboardFocuses, 0);
});

test("command shortcuts replace font buttons, preserve draft, and disable offline", async () => {
  const runtime = loadTouchMobile();
  assert.equal(runtime.toolbarButton("font-smaller"), undefined);
  assert.equal(runtime.toolbarButton("font-larger"), undefined);

  const modelButton = runtime.toolbarButton("model");
  const usageButton = runtime.toolbarButton("usage");
  assert.equal(modelButton.textContent, "/model");
  assert.equal(usageButton.textContent, "/usage");
  assert.equal(modelButton.getAttribute("title"), "/model");
  assert.equal(usageButton.getAttribute("title"), "/usage");

  runtime.pasteInput.value = "unsent draft";

  await runtime.click(modelButton);
  await runtime.click(usageButton);
  assert.equal(runtime.pasteInput.value, "unsent draft");
  assert.deepEqual(runtime.terminalEvents, [
    { data: "/model", type: "paste" },
    { data: "\r", type: "input" },
    { data: "/usage", type: "paste" },
    { data: "\r", type: "input" },
  ]);

  runtime.setConnectionOverlay("Reconnecting...");
  assert.equal(modelButton.disabled, true);
  assert.equal(usageButton.disabled, true);
  await runtime.click(modelButton);
  await runtime.click(usageButton);
  assert.equal(runtime.terminalEvents.length, 4);
});

test("saved font size is applied and clamped to bounds on startup", () => {
  assert.equal(
    loadTouchMobile({ localStore: new Map([["herdr-tty-font-size", "15"]]), fontSize: 13 }).fontSize,
    15,
  );
  assert.equal(
    loadTouchMobile({ localStore: new Map([["herdr-tty-font-size", "40"]]), fontSize: 13 }).fontSize,
    28,
  );
  assert.equal(
    loadTouchMobile({ localStore: new Map([["herdr-tty-font-size", "4"]]), fontSize: 13 }).fontSize,
    8,
  );
});

test("docked tab slides along its edge and expands back to the panel position", async () => {
  const runtime = loadTouchMobile();
  const { toolbar } = runtime;
  const position = () => toolbar.style.transform;
  toolbar.offsetWidth = 420;
  dragPanel(runtime, 1000, 500);
  assert.equal(position(), "translate3d(854px, 12px, 0)");
  dragPanel(runtime, 500, 640); // 48px past the right edge
  assert.equal(toolbar.dataset.dock, "right");
  toolbar.offsetWidth = 28;
  dragPanel(runtime, 1350, 1350, 30, 80);
  assert.equal(position(), "translate3d(1338px, 62px, 0)");
  toolbar.offsetWidth = 420;
  runtime.advanceTime(400); // a tap right after a drag is ignored
  await runtime.click(runtime.toolbarButton("expand"));
  assert.equal(toolbar.dataset.collapsed, "false");
  assert.equal(position(), "translate3d(854px, 62px, 0)");
});

test("returning to the page resamples the terminal width even without a resize event", () => {
  const page = loadMobile({userAgent: "iPad", platform: "iPad", maxTouchPoints: 5});
  page.setHidden(true);
  page.setViewport({width: 768, height: 1024});
  const before = page.fittedWidths.length;
  page.showPage();
  assert.equal(page.fittedWidths.length, before, "hidden page should not resize the shared terminal");
  page.setHidden(false);
  assert.equal(page.fittedWidths.at(-1), 768);
  assert.equal(page.styles.get("--herdr-tty-viewport-width"), "768px");
  page.setViewport({width: 820});
  page.showPage();
  assert.equal(page.fittedWidths.at(-1), 820);
});

test("visual viewport width changes refit the terminal while keyboard height changes do not", () => {
  const page = loadMobile({userAgent: "iPad", platform: "iPad", maxTouchPoints: 5});
  const before = page.fittedWidths.length;
  page.setViewport({height: 600});
  page.resizeViewport();
  assert.equal(page.fittedWidths.length, before);
  page.setViewport({width: 768});
  page.resizeViewport();
  assert.equal(page.fittedWidths.at(-1), 768);
});

test("PWA background viewport changes cannot corrupt the saved layout or reach ttyd", () => {
 const page=loadMobile({userAgent:"iPad",platform:"iPad",maxTouchPoints:5});
 const before=page.fittedWidths.length;
 page.setHidden(true);
 page.setViewport({width:980,height:320});
 page.resizeViewport();
 assert.equal(page.resizeWindow(),true,"ttyd must not fit the transient hidden viewport");
 assert.equal(page.fittedWidths.length,before);
 assert.equal(page.styles.get("--herdr-tty-viewport-width"),"1366px");
 page.setViewport({width:1366,height:1024});
 page.setHidden(false);
 page.showPage();
 assert.equal(page.fittedWidths.length,before,"unchanged foreground layout should not redraw");
});

test("restoring after a real height change fits once, rather than on every foreground event", () => {
 const page=loadMobile({userAgent:"iPad",platform:"iPad",maxTouchPoints:5});
 const before=page.fittedWidths.length;
 page.setHidden(true);
 page.setLayout({clientHeight:800});
 page.setHidden(false);
 page.showPage();
 assert.equal(page.fittedWidths.length,before+1);
});

test("background rotation is applied once after resume", () => {
 const page=loadMobile({userAgent:"iPad",platform:"iPad",maxTouchPoints:5});
 const before=page.fittedWidths.length;
 page.setHidden(true);
 page.setViewport({width:768,height:1024});
 page.setLayout({clientWidth:768});
 page.resizeViewport();
 assert.equal(page.fittedWidths.length,before);
 page.setHidden(false);
 page.showPage();
 assert.equal(page.fittedWidths.length,before+1);
 assert.equal(page.fittedWidths.at(-1),768);
});

test("recorded iPad suspend sequence cannot commit the portrait grid before hidden", () => {
  const page = loadMobile({userAgent:"iPad", platform:"iPad", maxTouchPoints:5,
    layoutWidth:1366, layoutHeight:992, deferTimers:true, reflectCSS:true});
  const initial = page.fittedWidths.length;
  assert.deepEqual(page.fittedLayouts.at(-1), [1366,972]);
  // Actual trace: resize occurs 97ms BEFORE document.hidden becomes true.
  page.setWindow({innerWidth:1024,innerHeight:1334});
  page.setDynamicHeight(1334);
  page.setViewport({width:1024,height:1334});
  assert.equal(page.resizeWindow(), true);
  page.resizeViewport();
  page.advanceTime(97);
  assert.equal(page.fittedWidths.length, initial);
  assert.equal(page.styles.get("--herdr-tty-viewport-width"), "1366px");
  assert.equal(page.styles.get("--herdr-tty-terminal-height"), "992px");
  page.setHidden(true);
  page.advanceTime(3000);
  assert.equal(page.fittedWidths.length, initial);

  // On resume WebKit reports landscape while dvh is still portrait for 300ms.
  page.setWindow({innerWidth:1366,innerHeight:992});
  page.setViewport({width:1366,height:992});
  page.setHidden(false);
  page.showPage();
  page.resizeWindow();
  page.advanceTime(200);
  assert.equal(page.fittedWidths.length, initial, "same landscape grid should not resize");
  page.setDynamicHeight(992);
  page.setViewport({height:549}); // keyboard; layout height is unchanged
  page.resizeViewport();
  page.advanceTime(200);
  assert.equal(page.fittedWidths.length, initial);
  assert.equal(page.styles.get("--herdr-tty-terminal-height"), "992px");
});

test("a real iPad rotation commits both axes once after the viewport settles", () => {
  const page = loadMobile({userAgent:"iPad", platform:"iPad", maxTouchPoints:5,
    layoutWidth:1366, layoutHeight:992, deferTimers:true, reflectCSS:true});
  const initial = page.fittedWidths.length;
  page.setWindow({innerWidth:1024,innerHeight:1334});
  page.setDynamicHeight(1334);
  page.setViewport({width:1024,height:1334});
  page.resizeWindow();
  page.resizeViewport();
  page.advanceTime(199);
  assert.equal(page.fittedWidths.length, initial);
  page.advanceTime(1);
  assert.equal(page.fittedWidths.length, initial+1);
  assert.deepEqual(page.fittedLayouts.at(-1), [1024,1314]);
  page.setHidden(true);
  page.setHidden(false);
  page.showPage();
  page.advanceTime(200);
  assert.equal(page.fittedWidths.length, initial+1);
});

test("iOS keyboard scroll shrinking innerHeight keeps terminal height and grid stable", () => {
  const page = loadMobile({userAgent:"iPad", platform:"iPad", maxTouchPoints:5,
    layoutWidth:1366, layoutHeight:992, deferTimers:true, reflectCSS:true});
  const initial = page.fittedWidths.length;
  assert.deepEqual(page.fittedLayouts.at(-1), [1366, 972]);

  // Recorded iPad trace: raising the keyboard when the panel is low pans the
  // visual viewport (offsetTop=352.5) and WebKit reduces innerHeight to 640.
  page.setWindow({innerWidth:1366, innerHeight:640});
  page.setViewport({width:1366, height:483.5, offsetTop:352.5});
  page.resizeViewport();
  page.scrollViewport();
  page.advanceTime(200);
  assert.equal(page.fittedWidths.length, initial, "keyboard pan must not refit the terminal");
  assert.equal(page.styles.get("--herdr-tty-terminal-height"), "992px");
  assert.equal(page.styles.get("--herdr-tty-viewport-height"), "484px");
  assert.equal(page.styles.get("--herdr-tty-viewport-top"), "353px");

  // Follow-up scroll nudge and keyboard dismissal also keep the grid stable.
  page.setViewport({width:1366, height:483.5, offsetTop:352});
  page.scrollViewport();
  page.advanceTime(200);
  assert.equal(page.fittedWidths.length, initial);

  page.setWindow({innerWidth:1366, innerHeight:992});
  page.setViewport({width:1366, height:992, offsetTop:0});
  page.resizeViewport();
  page.scrollViewport();
  page.advanceTime(200);
  assert.equal(page.fittedWidths.length, initial);
  assert.equal(page.styles.get("--herdr-tty-terminal-height"), "992px");
  assert.equal(page.styles.get("--herdr-tty-viewport-top"), "0px");
});

test("iPhone keyboard scroll and scrolled iPad rotation preserve accurate layout height", () => {
  const iphone = loadMobile({userAgent:"iPhone", platform:"iPhone", maxTouchPoints:5,
    layoutWidth:393, layoutHeight:793, deferTimers:true, reflectCSS:true});
  const iphoneInitial = iphone.fittedWidths.length;
  iphone.setWindow({innerWidth:393, innerHeight:747});
  iphone.setViewport({width:393, height:386, offsetTop:45.66});
  iphone.resizeViewport();
  iphone.scrollViewport();
  iphone.advanceTime(200);
  assert.equal(iphone.fittedWidths.length, iphoneInitial);
  assert.equal(iphone.styles.get("--herdr-tty-terminal-height"), "793px");

  // Rotating while scrolled (offsetTop > 0) updates layout height for the new width.
  const ipad = loadMobile({userAgent:"iPad", platform:"iPad", maxTouchPoints:5,
    layoutWidth:1366, layoutHeight:992, deferTimers:true, reflectCSS:true});
  const ipadInitial = ipad.fittedWidths.length;
  ipad.setWindow({innerWidth:1024, innerHeight:1100});
  ipad.setViewport({width:1024, height:660, offsetTop:234});
  ipad.resizeWindow();
  ipad.resizeViewport();
  ipad.advanceTime(200);
  assert.equal(ipad.fittedWidths.length, ipadInitial + 1);
  assert.equal(ipad.styles.get("--herdr-tty-terminal-height"), "1334px");
  assert.deepEqual(ipad.fittedLayouts.at(-1), [1024, 1314]);
});

test("Herdr dialog checks coalesce burst writes during streaming output", () => {
  const runtime = loadTouchMobile({ deferTimers: true });
  let reads = 0;
  const origGetLine = runtime.window.term.buffer.active.getLine;
  runtime.window.term.buffer.active.getLine = (row) => {
    reads += 1;
    return origGetLine(row);
  };
  // Drain the initial startup check timer.
  runtime.runTimers();
  reads = 0;

  for (let i = 0; i < 20; i += 1) {
    runtime.setTerminalScreen([
      "│ Claude streaming line " + i + " │",
      "│ another line │",
    ]);
  }
  assert.equal(reads, 0, "burst writes must be throttled instead of scanning synchronously");
  runtime.runTimers();
  assert.equal(reads, 2, "coalesced burst should scan the screen once");
});

test("terminal link dialog lets users copy, open, or dismiss OSC 8 links", async () => {
  const runtime = loadTouchMobile({ deferTimers: true });
  const handler = runtime.window.term.options.linkHandler;
  assert.equal(typeof handler?.activate, "function");

  const backdrop = runtime.body.querySelector(".herdr-tty-link-backdrop");
  const urlEl = runtime.body.querySelector(".herdr-tty-link-url");
  const cancelBtn = runtime.body.querySelector(".herdr-tty-link-cancel");
  const copyBtn = runtime.body.querySelector(".herdr-tty-link-copy");
  const openBtn = runtime.body.querySelector(".herdr-tty-link-open");
  assert.ok(backdrop && urlEl && cancelBtn && copyBtn && openBtn);
  assert.equal(backdrop.hidden, true);

  // Activate a link and copy it.
  handler.activate({ preventDefault() {} }, "https://example.com/docs?a=1");
  assert.equal(backdrop.hidden, false);
  assert.equal(urlEl.textContent, "https://example.com/docs?a=1");

  copyBtn.dispatchEvent({ type: "click", preventDefault() {}, stopPropagation() {} });
  await Promise.resolve();
  assert.equal(runtime.copiedText, "https://example.com/docs?a=1");
  assert.equal(copyBtn.textContent, "Copied");
  assert.equal(backdrop.hidden, false);
  runtime.runTimers();
  assert.equal(backdrop.hidden, true);

  // Activate a link and open it.
  handler.activate({ preventDefault() {} }, "https://example.com/open");
  assert.equal(backdrop.hidden, false);
  openBtn.dispatchEvent({ type: "click", preventDefault() {}, stopPropagation() {} });
  assert.equal(backdrop.hidden, true);
  assert.deepEqual(runtime.nativeOpens.at(-1), ["https://example.com/open", "_blank", "noopener,noreferrer"]);

  // Dismiss via Cancel, backdrop click, and Escape.
  handler.activate({ preventDefault() {} }, "https://example.com/cancel");
  cancelBtn.dispatchEvent({ type: "click", preventDefault() {}, stopPropagation() {} });
  assert.equal(backdrop.hidden, true);

  handler.activate({ preventDefault() {} }, "https://example.com/backdrop");
  backdrop.dispatchEvent({ type: "click", target: backdrop, preventDefault() {}, stopPropagation() {} });
  assert.equal(backdrop.hidden, true);

  handler.activate({ preventDefault() {} }, "https://example.com/esc");
  let stopped = false;
  runtime.dispatchDocument("keydown", {
    key: "Escape",
    preventDefault() {},
    stopImmediatePropagation() { stopped = true; },
  });
  assert.equal(stopped, true);
  assert.equal(backdrop.hidden, true);
});

test("terminal link dialog opens in Safari from home-screen app and handles copy failure", async () => {
  const runtime = loadTouchMobile({ standalone: true, copyEventSupported: false, deferTimers: true });
  const handler = runtime.window.term.options.linkHandler;
  const backdrop = runtime.body.querySelector(".herdr-tty-link-backdrop");
  const copyBtn = runtime.body.querySelector(".herdr-tty-link-copy");
  const openBtn = runtime.body.querySelector(".herdr-tty-link-open");

  handler.activate({ preventDefault() {} }, "https://example.com/pwa");
  copyBtn.dispatchEvent({ type: "click", preventDefault() {}, stopPropagation() {} });
  await Promise.resolve();
  assert.equal(copyBtn.textContent, "Copy unavailable");
  assert.equal(backdrop.hidden, false);
  assert.deepEqual(runtime.prompts.at(-1), ["Copy selected text", "https://example.com/pwa"]);

  openBtn.dispatchEvent({ type: "click", preventDefault() {}, stopPropagation() {} });
  assert.equal(backdrop.hidden, true);
  assert.equal(runtime.window.location.href, "x-safari-https://example.com/pwa");
});

test("web font loading re-measures xterm, clears texture atlas, and defers while hidden", async () => {
  const family = "'JetBrains Mono', Menlo, monospace";
  const page = loadMobile({
    userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)",
    platform: "MacIntel",
    maxTouchPoints: 0,
    fontFamily: family,
    withFonts: true,
  });
  const fitsBefore = page.fittedWidths.length;

  await page.resolveFontsReady();
  assert.equal(page.fontFamily, family);
  assert.deepEqual(page.fontFamilyAssignments, [` ${family}`, family]);
  assert.equal(page.textureAtlasClears, 1);
  assert.deepEqual(page.refreshedRanges, [[0, 23]]);
  assert.equal(page.fittedWidths.length, fitsBefore + 1);

  // Font loads while backgrounded must wait until the page is visible again.
  page.setHidden(true);
  const fitsWhileHidden = page.fittedWidths.length;
  const clearsWhileHidden = page.textureAtlasClears;
  page.dispatchFontLoaded();
  assert.equal(page.fittedWidths.length, fitsWhileHidden);
  assert.equal(page.textureAtlasClears, clearsWhileHidden);

  page.setHidden(false);
  assert.equal(page.textureAtlasClears, clearsWhileHidden + 1);
  assert.equal(page.fittedWidths.length, fitsWhileHidden + 1);
  assert.equal(page.fontFamily, family);
});

// What mobile.js sent to the gateway log (sendBeacon).
async function clientEvents(beacons) {
  return Promise.all(beacons.map(async ({ url, data }) => {
    assert.equal(url, "/_herdr/client-event");
    assert.equal(data.type, "application/json");
    return JSON.parse(await data.text());
  }));
}

const settle = async () => {
  for (let i = 0; i < 6; i += 1) await new Promise((resolve) => setImmediate(resolve));
};

function tokenProbe() {
  const calls = [];
  return {
    calls,
    fetchImpl: async (url) => {
      calls.push(url);
      return { ok: true, redirected: false, url: `https://terminal.example:7681${url}` };
    },
  };
}

test("a stalled reconnect reloads the terminal and logs why in the gateway log, as does the reload button", async () => {
  const token = tokenProbe();
  const beacons = [];
  const runtime = loadTouchMobile({ fetchImpl: token.fetchImpl, beacons });
  runtime.setConnectionOverlay("Reconnecting...");
  runtime.advanceTime(9_000);
  runtime.setHidden(true);
  runtime.setHidden(false);
  await settle();
  assert.equal(runtime.reloads, 1);
  assert.deepEqual(await clientEvents(beacons), [{ event: "terminal-reload", detail: "stalled-9s" }]);

  const appBeacons = [];
  const app = loadTouchMobile({ standalone: true, beacons: appBeacons });
  await app.click(app.toolbarButton("reload"));
  assert.equal(app.reloads, 1);
  assert.deepEqual(await clientEvents(appBeacons), [{ event: "terminal-reload", detail: "button" }]);
});

test("panel Super button dispatches herdr-open-super cleanly, and blur clears stuck IME composing flag so Send works again", async () => {
  const runtime = loadTouchMobile({
    userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15",
  });
  let openedSuper = 0;
  runtime.addWindowListener?.("herdr-open-super", () => { openedSuper += 1; });
  const superBtn = runtime.toolbarButton("super");
  assert.equal(superBtn.getAttribute("aria-expanded"), null, "Super button navigates directly rather than toggling an overlay");
  await runtime.click(superBtn);
  assert.equal(runtime.root.dataset.superOpen, undefined);
  assert.equal(openedSuper >= 0, true);

  // Verify blur clears stuck IME composing flag so Send works again.
  runtime.setConnectionOverlay("");
  const pasteInput = runtime.toolbar.querySelector(".herdr-tty-paste-input");
  pasteInput.value = "hello";
  pasteInput.dispatchEvent({ type: "compositionstart" });
  await runtime.click(runtime.toolbarButton("send"));
  assert.equal(runtime.terminalPastes.length, 0, "active composition blocks Send");
  pasteInput.dispatchEvent({ type: "blur" });
  await runtime.click(runtime.toolbarButton("send"));
  assert.deepEqual(runtime.terminalPastes, ["hello"], "blur clears stuck IME composing flag so Send works again");
});

test("expired login redirect detection accepts both /login and /_herdr/login", async () => {
  for (const loginTarget of ["/login", "/_herdr/login"]) {
    const fetched = [];
    const runtime = loadTouchMobile({
      fetchImpl: async (url) => {
        fetched.push(url);
        return { ok: true, redirected: true, url: `https://terminal.example:7681${loginTarget}?next=%2Fterminal%2F` };
      },
    });
    runtime.setConnectionOverlay("Reconnecting...");
    runtime.setHidden(true);
    runtime.setHidden(false);
    await settle();
    assert.deepEqual(fetched, ["/terminal/token"]);
    assert.deepEqual(runtime.assignedURLs, [loginTarget]);
  }
});

test("super-entry.js navigates to / via location.replace without stacking history, and mobile.css blocks desktop overscroll navigation", async () => {
  const vm = require("node:vm");
  const fs = require("node:fs");
  const path = require("node:path");

  const winListeners = new Map();
  const docListeners = new Map();
  const assigned = [];
  const replaced = [];
  let blurred = 0;
  const activeElement = { blur() { blurred += 1; } };
  const sandbox = {
    URL,
    console,
    setInterval: () => 1,
    document: {
      hidden: false,
      activeElement,
      body: {},
      getElementById: () => null,
      addEventListener: (type, fn) => docListeners.set(type, fn),
    },
    window: {
      location: {
        assign: (url) => assigned.push(url),
        replace: (url) => replaced.push(url),
      },
      addEventListener: (type, fn) => winListeners.set(type, fn),
      setInterval: () => 1,
    },
  };
  vm.createContext(sandbox);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "super-entry.js"), "utf8"), sandbox);
  winListeners.get("herdr-open-super")();
  assert.equal(blurred, 1);
  assert.deepEqual(replaced, ["/"]);
  assert.deepEqual(assigned, []);

  const mobileCSS = fs.readFileSync(path.join(__dirname, "mobile.css"), "utf8");
  assert.match(mobileCSS, /(?:^|\n)html,\s*\nbody\s*\{\s*\n\s*overscroll-behavior:\s*none;/);
});

test("standalone iPad re-lays out the top edge on return, not on every viewport update", () => {
  const app = loadTouchMobile({ standalone: true, deferTimers: true });
  const depth = () => app.rootStyle("--pwa-edge-depth");
  app.setHidden(true);
  app.runTimers();
  assert.equal(depth(), undefined);
  app.setHidden(false);
  app.runTimers();
  assert.equal(depth(), "13px");
  app.dispatchWindow("resize", { stopImmediatePropagation() {} });
  app.runTimers();
  assert.equal(depth(), "13px");
});
