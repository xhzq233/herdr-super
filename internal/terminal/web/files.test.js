"use strict";

const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

const source = fs.readFileSync(path.join(__dirname, "files.js"), "utf8");

function element(tagName = "div") {
  const listeners = new Map();
  const node = {
    tagName: tagName.toUpperCase(),
    hidden: false, disabled: false, readOnly: false, textContent: "", value: "", href: "", download: "", children: [],
    dataset: {}, attributes: {}, focused: false, blurred: 0,
    addEventListener(name, listener) { listeners.set(name, listener); },
    setAttribute(name, value) { node.attributes[name] = value; },
    appendChild(child) { node.children.push(child); return child; },
    append(...children) { node.children.push(...children); },
    replaceChildren() { node.children = []; },
    focus() { node.focused = true; },
    blur() { node.focused = false; node.blurred += 1; },
    querySelector(selector) {
      node.queried ??= new Map();
      if (!node.queried.has(selector)) node.queried.set(selector, element());
      return node.queried.get(selector);
    },
    fire(name, event = {}) { return listeners.get(name)?.(event); },
  };
  return node;
}

function loadFiles({ standalone = true, share = true, files = {}, confirmResult = true, onPut = null } = {}) {
  const windowListeners = new Map();
  const shared = [];
  const fetched = [];
  const puts = [];
  const confirmCalls = [];
  const content = element();
  const filesButton = element();
  const navigator = { standalone };
  if (share) {
    navigator.canShare = () => true;
    navigator.share = async (data) => { shared.push(data); };
  }
  let confirmAnswer = confirmResult;
  const window = {
    navigator,
    matchMedia: () => ({ matches: false }),
    localStorage: { getItem: () => "", setItem() {} },
    confirm: (msg) => { confirmCalls.push(msg); return confirmAnswer; },
    addEventListener(name, listener) { windowListeners.set(name, listener); },
    dispatchEvent() {},
  };
  class Blob { constructor(parts, options = {}) { this.parts = parts; this.type = options.type || ""; } }
  class File extends Blob { constructor(parts, name, options) { super(parts, options); this.name = name; } }
  const fetch = async (url, options = {}) => {
    fetched.push(url);
    if (options.method === "PUT") {
      const payload = JSON.parse(options.body);
      puts.push({ url, options, payload });
      if (onPut) return onPut(payload);
      const existing = files[payload.path];
      if (!existing) return { ok: false, status: 404, redirected: false, text: async () => "文件不存在" };
      if (existing.version && payload.version !== existing.version) {
        return { ok: false, status: 409, redirected: false, text: async () => "文件已被其他进程修改，请刷新后重试" };
      }
      const nextVersion = (existing.version || "v0") + "-next";
      const updated = {
        ...existing,
        text: payload.content,
        body: payload.content,
        size: Buffer.byteLength(payload.content, "utf8"),
        version: nextVersion,
        editable: true,
        truncated: false,
      };
      files[payload.path] = updated;
      return {
        ok: true, status: 200, redirected: false,
        json: async () => ({ path: payload.path, parent: "/", directory: false, ...updated }),
      };
    }
    const query = new URLSearchParams(url.split("?")[1]);
    const file = files[query.get("path")];
    if (url.startsWith("/_herdr/download")) return { ok: true, redirected: false, blob: async () => new Blob([file.body]) };
    return { ok: true, redirected: false, json: async () => ({ path: query.get("path"), parent: "/", directory: false, ...file }) };
  };
  const context = {
    window, fetch, Blob, File, URLSearchParams, Event: class { constructor(type) { this.type = type; } },
    URL: { createObjectURL: () => "blob:x", revokeObjectURL() {} },
    document: {
      createElement: (tag) => element(tag),
      getElementById: (id) => (id === "panel-content" ? content : filesButton),
    },
  };
  vm.runInNewContext(source, context);
  windowListeners.get("herdr-open-files")();
  const browser = content.children[0];
  return {
    browser, shared, fetched, puts, confirmCalls, windowListeners,
    setConfirm(val) { confirmAnswer = val; },
    title: browser.querySelector("[data-file-title]"),
    form: browser.querySelector("form"),
    preview: browser.querySelector(".file-preview"),
    download: browser.querySelector('[data-file-action="download"]'),
    edit: browser.querySelector('[data-file-action="edit"]'),
    save: browser.querySelector('[data-file-action="save"]'),
    cancel: browser.querySelector('[data-file-action="cancel"]'),
    close: browser.querySelector('[data-file-action="close"]'),
    status: browser.querySelector('[role="status"]'),
    async open(filePath) {
      browser.querySelector("input").value = filePath;
      browser.querySelector("form").fire("submit", { preventDefault() {} });
      await settle();
    },
  };
}

const settle = () => new Promise((resolve) => setImmediate(resolve));

test("home-screen download shares the prefetched file instead of navigating", async () => {
  const runtime = loadFiles({ files: { "/notes.txt": { name: "notes.txt", size: 5, contentType: "text/plain", text: "hello", body: "hello" } } });
  await runtime.open("/notes.txt");
  let prevented = false;
  runtime.download.fire("click", { preventDefault() { prevented = true; } }); await settle();
  assert.equal(prevented, true);
  assert.equal(runtime.shared.length, 1);
  assert.equal(runtime.shared[0].files[0].name, "notes.txt");
  assert.equal(runtime.shared[0].files[0].type, "text/plain");
});

test("a large file is fetched on the first tap and shared on the next", async () => {
  const runtime = loadFiles({ files: { "/big.bin": { name: "big.bin", size: 30 * 1024 * 1024, contentType: "application/octet-stream", body: "x" } } });
  await runtime.open("/big.bin");
  assert.equal(runtime.fetched.some((url) => url.startsWith("/_herdr/download")), false);
  runtime.download.fire("click", { preventDefault() {} }); await settle();
  assert.equal(runtime.shared.length, 0);
  assert.equal(runtime.download.textContent, "保存文件");
  runtime.download.fire("click", { preventDefault() {} }); await settle();
  assert.equal(runtime.shared.length, 1);
});

test("Safari keeps the normal download link", async () => {
  const runtime = loadFiles({ standalone: false, files: { "/notes.txt": { name: "notes.txt", size: 5, contentType: "text/plain", text: "hello", body: "hello" } } });
  await runtime.open("/notes.txt");
  let prevented = false;
  runtime.download.fire("click", { preventDefault() { prevented = true; } }); await settle();
  assert.equal(prevented, false);
  assert.equal(runtime.shared.length, 0);
  assert.equal(runtime.fetched.filter((url) => url.startsWith("/_herdr/download")).length, 0);
});

test("without the share sheet the app stays put and explains why", async () => {
  const runtime = loadFiles({ share: false, files: { "/notes.txt": { name: "notes.txt", size: 5, contentType: "text/plain", text: "hello", body: "hello" } } });
  await runtime.open("/notes.txt");
  let prevented = false;
  runtime.download.fire("click", { preventDefault() { prevented = true; } }); await settle();
  assert.equal(prevented, true);
  assert.match(runtime.status.textContent, /Safari/);
});

test("editable text file supports edit, save, and returns to updated preview", async () => {
  const runtime = loadFiles({
    standalone: false,
    files: {
      "/context/lark-super.md": {
        name: "lark-super.md", size: 5, contentType: "text/plain; charset=utf-8",
        text: "hello", body: "hello", editable: true, truncated: false, version: "v1",
      },
    },
  });
  await runtime.open("/context/lark-super.md");
  assert.equal(runtime.edit.hidden, false);
  assert.equal(runtime.save.hidden, true);
  assert.equal(runtime.cancel.hidden, true);
  assert.equal(runtime.preview.children[0].tagName, "PRE");

  runtime.edit.fire("click");
  assert.equal(runtime.browser.dataset.editing, "true");
  assert.equal(runtime.form.hidden, true);
  assert.equal(runtime.save.hidden, false);
  assert.equal(runtime.cancel.hidden, false);
  assert.equal(runtime.edit.hidden, true);
  const editor = runtime.preview.children[0];
  assert.equal(editor.tagName, "TEXTAREA");
  assert.equal(editor.value, "hello");
  assert.equal(editor.focused, true);

  editor.value = "hello world";
  editor.fire("input");
  assert.match(runtime.title.textContent, /\*/);
  assert.equal(runtime.status.dataset.tone, "warn");

  runtime.save.fire("click");
  await settle();
  assert.equal(runtime.puts.length, 1);
  assert.deepEqual(runtime.puts[0].payload, { path: "/context/lark-super.md", content: "hello world", version: "v1" });
  assert.equal(runtime.browser.dataset.editing, undefined);
  assert.equal(editor.blurred >= 1, true);
  assert.equal(runtime.preview.children[0].tagName, "PRE");
  assert.equal(runtime.preview.children[0].textContent, "hello world");
  assert.equal(runtime.status.dataset.tone, "success");
  assert.match(runtime.status.textContent, /已保存/);
});

test("Cmd/Ctrl+S saves in-place and updates version for subsequent saves", async () => {
  const runtime = loadFiles({
    standalone: false,
    files: {
      "/doc.md": {
        name: "doc.md", size: 2, contentType: "text/plain",
        text: "v1", body: "v1", editable: true, truncated: false, version: "ver-1",
      },
    },
  });
  await runtime.open("/doc.md");
  runtime.edit.fire("click");
  const editor = runtime.preview.children[0];
  editor.value = "v2";
  editor.fire("input");

  let stopped = false, prevented = false;
  runtime.browser.fire("keydown", {
    key: "s", metaKey: true, ctrlKey: false, altKey: false, shiftKey: false, isComposing: false,
    stopPropagation() { stopped = true; },
    preventDefault() { prevented = true; },
  });
  await settle();
  assert.equal(stopped, true);
  assert.equal(prevented, true);
  assert.equal(runtime.puts.length, 1);
  assert.equal(runtime.puts[0].payload.version, "ver-1");
  assert.equal(runtime.browser.dataset.editing, "true");
  assert.equal(runtime.status.dataset.tone, "success");

  // Edit again and Ctrl+S uses updated version.
  editor.value = "v3";
  editor.fire("input");
  runtime.browser.fire("keydown", {
    key: "S", metaKey: false, ctrlKey: true, altKey: false, shiftKey: false, isComposing: false,
    stopPropagation() {}, preventDefault() {},
  });
  await settle();
  assert.equal(runtime.puts.length, 2);
  assert.equal(runtime.puts[1].payload.version, "ver-1-next");
  assert.equal(runtime.puts[1].payload.content, "v3");
});

test("non-text, image, truncated, and read-only files do not enable editing", async () => {
  const runtime = loadFiles({
    standalone: false,
    files: {
      "/pic.png": { name: "pic.png", size: 100, contentType: "image/png", body: "img", editable: false },
      "/doc.pdf": { name: "doc.pdf", size: 200, contentType: "application/pdf", body: "%PDF", editable: false },
      "/huge.txt": { name: "huge.txt", size: 300000, contentType: "text/plain", text: "abc", truncated: true, editable: false },
      "/ro.txt": { name: "ro.txt", size: 4, contentType: "text/plain", text: "lock", truncated: false, editable: false, editReason: "只读，不可编辑" },
    },
  });
  for (const p of ["/pic.png", "/doc.pdf", "/huge.txt", "/ro.txt"]) {
    await runtime.open(p);
    assert.equal(runtime.edit.hidden, true, `${p} should not show edit button`);
    assert.equal(runtime.save.hidden, true, `${p} should not show save button`);
  }
  assert.match(runtime.status.textContent, /只读/);
});

test("unsaved changes prompt before cancel, close, and page unload", async () => {
  const runtime = loadFiles({
    standalone: false,
    confirmResult: false,
    files: {
      "/note.md": {
        name: "note.md", size: 3, contentType: "text/plain",
        text: "abc", body: "abc", editable: true, truncated: false, version: "v1",
      },
    },
  });
  await runtime.open("/note.md");
  runtime.edit.fire("click");
  const editor = runtime.preview.children[0];
  editor.value = "modified";
  editor.fire("input");

  // beforeunload warns when dirty.
  const unloadEvent = { prevented: false, returnValue: undefined, preventDefault() { this.prevented = true; } };
  runtime.windowListeners.get("beforeunload")(unloadEvent);
  assert.equal(unloadEvent.prevented, true);
  assert.equal(unloadEvent.returnValue, "");

  // Rejecting confirm keeps edit mode and browser open.
  runtime.cancel.fire("click");
  assert.equal(runtime.confirmCalls.length, 1);
  assert.equal(runtime.browser.dataset.editing, "true");
  runtime.close.fire("click");
  assert.equal(runtime.confirmCalls.length, 2);
  assert.equal(runtime.browser.hidden, false);

  // Accepting confirm discards changes and exits edit mode.
  runtime.setConfirm(true);
  runtime.cancel.fire("click");
  assert.equal(runtime.browser.dataset.editing, undefined);
  assert.equal(runtime.preview.children[0].tagName, "PRE");
  assert.equal(runtime.preview.children[0].textContent, "abc");

  // beforeunload does not warn when clean.
  const cleanUnload = { prevented: false, returnValue: undefined, preventDefault() { this.prevented = true; } };
  runtime.windowListeners.get("beforeunload")(cleanUnload);
  assert.equal(cleanUnload.prevented, false);
});

test("save conflict keeps editor open with unsaved draft and shows error", async () => {
  const runtime = loadFiles({
    standalone: false,
    files: {
      "/conflict.md": {
        name: "conflict.md", size: 3, contentType: "text/plain",
        text: "old", body: "old", editable: true, truncated: false, version: "v1",
      },
    },
    onPut: async () => ({
      ok: false, status: 409, redirected: false,
      text: async () => "文件已被其他进程修改，请刷新后重试",
    }),
  });
  await runtime.open("/conflict.md");
  runtime.edit.fire("click");
  const editor = runtime.preview.children[0];
  editor.value = "my important edits";
  editor.fire("input");

  runtime.save.fire("click");
  await settle();
  assert.equal(runtime.browser.dataset.editing, "true");
  assert.equal(editor.value, "my important edits");
  assert.equal(editor.readOnly, false);
  assert.equal(runtime.save.disabled, false);
  assert.equal(runtime.status.dataset.tone, "error");
  assert.match(runtime.status.textContent, /已被其他进程修改/);
});

test("saveFile resets saving and readOnly via finally if panel closes mid-PUT", async () => {
  let resolvePut;
  const runtime = loadFiles({
    standalone: false,
    confirmResult: true,
    files: {
      "/mid.md": {
        name: "mid.md", size: 3, contentType: "text/plain",
        text: "old", body: "old", editable: true, truncated: false, version: "v1",
      },
    },
    onPut: () => new Promise((resolve) => { resolvePut = resolve; }),
  });
  await runtime.open("/mid.md");
  runtime.edit.fire("click");
  const editor = runtime.preview.children[0];
  editor.value = "changed";
  editor.fire("input");

  runtime.save.fire("click");
  assert.equal(editor.readOnly, true);
  // Hide panel before PUT resolves so saveFile hits its early return.
  runtime.browser.hidden = true;
  resolvePut({
    ok: true, status: 200, redirected: false,
    json: async () => ({
      path: "/mid.md", name: "mid.md", parent: "/", size: 7,
      contentType: "text/plain", text: "changed", editable: true, truncated: false, version: "v2",
    }),
  });
  await settle();

  // Reopen panel: editor must NOT remain permanently stuck readOnly or saving=true.
  runtime.browser.hidden = false;
  assert.equal(editor.readOnly, false, "finally clears editor.readOnly after early return");
  assert.equal(runtime.save.disabled, false, "finally clears saving state so save button works again");
});
