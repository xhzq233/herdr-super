(() => {
  "use strict";

  // Temporary evidence for PWA resume clipping. Observe only; never fit,
  // resize, change rendering options or inspect terminal contents.
  const client = Date.now().toString(36) + "-" + Math.random().toString(36).slice(2, 10);
  const events = [];
  let flushTimer = 0;
  let settleTimer = 0;
  const round = (value) => Math.round((Number(value) || 0) * 100) / 100;
  function rect(element) {
    const bounds = element?.getBoundingClientRect();
    return bounds ? [bounds.x, bounds.y, bounds.width, bounds.height].map(round) : [0, 0, 0, 0];
  }
  function flush() {
    clearTimeout(flushTimer);
    flushTimer = 0;
    if (!events.length) return;
    const body = JSON.stringify({ client, events: events.splice(0, 24) });
    try {
      const blob = new Blob([body], { type: "application/json" });
      if (navigator.sendBeacon?.("/_herdr/geometry", blob)) return;
      window.fetch("/_herdr/geometry", {
        method: "POST", body, headers: { "Content-Type": "application/json" },
        credentials: "same-origin", keepalive: true,
      }).catch(() => {});
    } catch { /* Diagnostics must not affect the terminal. */ }
  }
  function sample(event) {
    const viewport = window.visualViewport;
    const screen = document.querySelector(".xterm-screen");
    const canvas = screen?.querySelector("canvas:last-of-type");
    events.push({
      at: Date.now(), event, hidden: document.hidden,
      dpr: round(window.devicePixelRatio),
      viewport: [viewport?.width, viewport?.height, viewport?.offsetLeft, viewport?.offsetTop, viewport?.scale].map(round),
      window: [window.innerWidth, window.innerHeight],
      grid: [window.term?.cols || 0, window.term?.rows || 0],
      font: round(window.term?.options?.fontSize),
      container: rect(document.querySelector("#terminal-container")),
      screen: rect(screen).slice(2),
      canvas: [...rect(canvas).slice(2), canvas?.width || 0, canvas?.height || 0],
    });
    if (events.length >= 24 || document.hidden) flush();
    else if (!flushTimer) flushTimer = window.setTimeout(flush, 300);
  }
  function observe(event) {
    sample(event);
    clearTimeout(settleTimer);
    if (!document.hidden) {
      settleTimer = window.setTimeout(() => sample("settled"), 1000);
    }
  }
  for (const event of ["resize", "pageshow", "pagehide", "focus", "blur"]) {
    window.addEventListener(event, () => observe(event), { capture: true, passive: true });
  }
  document.addEventListener("visibilitychange", () => observe("visibility"));
  window.visualViewport?.addEventListener("resize", () => observe("viewport"), { passive: true });
  window.visualViewport?.addEventListener("scroll", () => observe("scroll"), { passive: true });
  function attach() {
    if (!window.term?.onResize) return false;
    window.term.onResize(() => sample("grid"));
    return true;
  }
  if (!attach()) {
    const observer = new MutationObserver(() => { if (attach()) observer.disconnect(); });
    observer.observe(document.documentElement, { childList: true, subtree: true });
  }
  observe("load");
})();
