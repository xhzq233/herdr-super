"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const test = require("node:test");

test("geometry diagnostics capture clipping without changing terminal geometry", () => {
  const windowListeners = new Map();
  const documentListeners = new Map();
  const reports = [];
  const timers = new Map();
  let timer = 0;
  let onResize;
  const bounds = { x: 0, y: 0, width: 1366, height: 1024 };
  const canvas = {width: 2732, height: 2048, getBoundingClientRect: () => bounds};
  const screen = {getBoundingClientRect: () => bounds, querySelector: () => canvas};
  const term = Object.freeze({
    cols: 168, rows: 57, options: Object.freeze({fontSize: 13}),
    onResize(callback) { onResize = callback; },
    fit() { throw Error("diagnostics must not fit"); },
    resize() { throw Error("diagnostics must not resize"); },
  });
  const document = {
    hidden: false,
    querySelector: (selector) => selector === ".xterm-screen" ? screen : {getBoundingClientRect: () => bounds},
    addEventListener: (name, callback) => documentListeners.set(name, callback),
  };
  const window = {
    term, innerWidth: 1366, innerHeight: 1024, devicePixelRatio: 2,
    visualViewport: {width:1366, height:1024, scale:1, offsetLeft:0, offsetTop:0, addEventListener() {}},
    addEventListener: (name, callback) => windowListeners.set(name, callback),
    setTimeout: (callback) => { timers.set(++timer, callback); return timer; },
  };
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "geometry.js"), "utf8"), {
    window, document, Blob, clearTimeout: (id) => timers.delete(id),
    navigator: {sendBeacon(url, body) { reports.push({url, body}); return true; }},
  });
  document.hidden = true;
  documentListeners.get("visibilitychange")();
  assert.equal(reports.length, 1);
  document.hidden = false;
  window.innerWidth = 1024;
  window.visualViewport.width = 1024;
  windowListeners.get("pageshow")();
  onResize();
  document.hidden = true;
  documentListeners.get("visibilitychange")();
  return Promise.all(reports.map(async ({url, body}) => {
    assert.equal(url, "/_herdr/geometry");
    return JSON.parse(await body.text());
  })).then((batches) => {
    const events = batches.flatMap(batch => batch.events);
    assert.deepEqual(events.map(event => event.event), ["load", "visibility", "pageshow", "grid", "visibility"]);
    const clipped = events.find(event => event.event === "pageshow");
    assert.equal(clipped.viewport[0], 1024);
    assert.equal(clipped.screen[0], 1366);
    assert.deepEqual(clipped.grid, [168,57]);
  });
});
