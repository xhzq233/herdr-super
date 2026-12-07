// Super board entry on the terminal page (/terminal/). Keeps the Panel's unread
// badges current via /api/counts and navigates straight to the root board (/).
(() => {
  "use strict";

  if (typeof document === "undefined" || typeof window === "undefined") return;

  const BOARD_URL = "/";
  const COUNTS_URL = "/api/counts";
  const POLL_MS = 15000;
  const FETCH_TIMEOUT_MS = 10000;
  const BADGE_HOSTS = ["desktop-panel-button", "panel-expand-button", "panel-super-button"];
  const LEGACY_OPEN_KEY = "herdr-super-open";

  let unreadCount = 0;
  let lastEtag = "";
  let inflight = false;
  let activeController = null;
  let pollGen = 0;

  function createAbortController() {
    const AC = typeof window.AbortController === "function"
      ? window.AbortController
      : (typeof AbortController === "function" ? AbortController : null);
    return AC ? new AC() : null;
  }

  function fetchWithTimeout(url, opts, controller, timeoutMs = FETCH_TIMEOUT_MS) {
    const reqOpts = controller ? { ...opts, signal: controller.signal } : { ...opts };
    let timer = 0;
    let settled = false;
    let onAbort = null;
    const cleanup = () => {
      if (timer) {
        window.clearTimeout?.(timer);
        timer = 0;
      }
      if (controller?.signal && onAbort) {
        controller.signal.removeEventListener?.("abort", onAbort);
        onAbort = null;
      }
    };
    return new Promise((resolve, reject) => {
      const rejectOnce = (err) => {
        if (settled) return;
        settled = true;
        cleanup();
        reject(err);
      };
      const resolveOnce = (resp) => {
        if (settled) return;
        settled = true;
        cleanup();
        resolve(resp);
      };
      if (controller?.signal) {
        if (controller.signal.aborted) {
          rejectOnce(new Error("aborted"));
          return;
        }
        onAbort = () => rejectOnce(new Error("aborted"));
        controller.signal.addEventListener?.("abort", onAbort, { once: true });
      }
      if (timeoutMs > 0 && typeof window.setTimeout === "function") {
        timer = window.setTimeout(() => {
          timer = 0;
          controller?.abort?.();
          rejectOnce(new Error("timeout"));
        }, timeoutMs);
      }
      let req;
      try {
        req = fetch(url, reqOpts);
      } catch (err) {
        rejectOnce(err);
        return;
      }
      Promise.resolve(req).then(resolveOnce, rejectOnce);
    });
  }

  function abortInFlight() {
    if (!activeController && !inflight) return;
    pollGen += 1;
    const ctrl = activeController;
    activeController = null;
    inflight = false;
    ctrl?.abort?.();
  }

  function clearLegacyOpenMark() {
    try { window.localStorage?.removeItem?.(LEGACY_OPEN_KEY); } catch { /* ignore */ }
    try { window.sessionStorage?.removeItem?.(LEGACY_OPEN_KEY); } catch { /* ignore */ }
  }

  function syncBadges() {
    const text = unreadCount > 99 ? "99+" : String(unreadCount);
    for (const id of BADGE_HOSTS) {
      const host = document.getElementById(id);
      if (!host) continue;
      if (unreadCount > 0) host.dataset.hasUnread = "true";
      else delete host.dataset.hasUnread;
      const badge = host.querySelector(".super-unread-badge");
      if (!badge) continue;
      badge.textContent = unreadCount > 0 ? text : "";
      badge.hidden = unreadCount === 0;
    }
  }

  function setCounts(counts) {
    unreadCount = Math.max(0, Math.floor(Number(counts?.unread) || 0));
    syncBadges();
  }

  async function pollCounts() {
    if (inflight || document.hidden || typeof fetch !== "function") return;
    const gen = ++pollGen;
    const controller = createAbortController();
    activeController = controller;
    inflight = true;
    try {
      const opts = { cache: "no-store", credentials: "same-origin" };
      if (lastEtag) opts.headers = { "If-None-Match": lastEtag };
      const resp = await fetchWithTimeout(COUNTS_URL, opts, controller, FETCH_TIMEOUT_MS);
      if (gen !== pollGen) return;
      if (resp.status === 304) return;
      if (!resp.ok || !(resp.headers?.get("content-type") || "").includes("application/json")) return;
      const etag = resp.headers?.get?.("etag");
      if (etag) lastEtag = etag;
      const data = await resp.json();
      if (gen !== pollGen) return;
      setCounts(data.counts);
    } catch {
      // Keep the last badge until the next poll.
    } finally {
      if (gen === pollGen) {
        if (activeController === controller) activeController = null;
        inflight = false;
      }
    }
  }

  function openBoard() {
    const active = document.activeElement;
    if (active && active !== document.body) active.blur?.();
    if (typeof window.location?.replace === "function") {
      window.location.replace(BOARD_URL);
    } else {
      window.location?.assign?.(BOARD_URL);
    }
  }

  clearLegacyOpenMark();

  window.addEventListener("herdr-open-super", openBoard);
  window.addEventListener("herdr-panel-ready", () => syncBadges());
  window.addEventListener("online", () => {
    if (!document.hidden) void pollCounts();
  });
  window.addEventListener("pageshow", () => {
    clearLegacyOpenMark();
    syncBadges();
    void pollCounts();
  });
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) abortInFlight();
    else void pollCounts();
  });

  syncBadges();
  void pollCounts();
  window.setInterval(() => void pollCounts(), POLL_MS);
})();
