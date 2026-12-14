// Standalone /_super/ page. Rendering primitives come from super-core.js,
// which the gateway prepends to this bundle.
(() => {
  "use strict";

  const core = typeof window !== "undefined" ? window.HerdrSuperCore : null;
  if (!core || typeof document === "undefined" || !document.getElementById) return;

  const DRAFT_STORAGE_KEY = "herdr-super-reply-drafts";
  const VIEW_STORAGE_KEY = "herdr-super-view";
  const OPEN_STORAGE_KEY = "herdr-super-open";
  const VIEW_TTL_MS = 12 * 60 * 60 * 1000;
  const FILTERS = ["active", "working", "done"];
  const POLL_INTERVAL_MS = 3500;
  const POLL_IDLE_MS = 12000;
  const POLL_UNFOCUSED_MS = 30000;
  const POLL_MAX_BACKOFF_MS = 30000;
  const POLL_SSE_SAFETY_MS = 45000;
  const QUOTA_POLL_INTERVAL_MS = 15000;
  const QUOTA_SSE_SAFETY_MS = 60000;
  const SSE_QUOTA_THROTTLE_MS = 2000;
  const SSE_RECONNECT_DELAYS_MS = [3000, 6000, 15000, 30000, 60000];
  const FETCH_TIMEOUT_MS = 10000;
  const DONE_PAGE_SIZE = 20;
  const MSG_PAGE_SIZE = 40;
  const DETAIL_CACHE_LIMIT = 20;
  const DETAIL_TRIM_THRESHOLD = 80;
  const DRAFT_PERSIST_DEBOUNCE_MS = 250;
  // A thread that is already open is marked read once the end of its stream
  // has been in front of the reader this long; opening it marks it at once.
  const READ_DWELL_MS = 1200;
  // An automatic read the server refused is not retried sooner than this.
  const READ_RETRY_MS = 15000;
  // Mobile swipe-back thresholds & animation timings.
  const SWIPE_LOCK_DX = 12;
  const SWIPE_ABORT_DY = 10;
  const SWIPE_MAX_DY = 20;
  const SWIPE_MAX_DIST = 96;
  const SWIPE_WIDTH_RATIO = 0.28;
  const SWIPE_FLICK_DX = 48;
  const SWIPE_FLICK_VX = 0.45;
  const SWIPE_OUT_MS = 160;
  const SWIPE_BACK_MS = 180;
  const SWIPE_TRANSITION_GRACE_MS = 30;
  const SCROLL_BOTTOM_SHOW_PX = 280;
  const SMOOTH_SCROLL_SETTLE_MS = 900;

  const $ = (id) => document.getElementById(id);
  const els = {
    body: document.body,
    brandName: $("brand-name"),
    syncStatus: $("sync-status"),
    syncText: $("sync-text"),
    statusline: $("super-statusline"),
    themeBtn: $("theme-toggle-btn"),
    threadSearch: $("thread-search"),
    threadSearchKbd: $("thread-search-kbd"),
    threadSearchClear: $("thread-search-clear"),
    filterBar: $("filter-bar"),
    threadList: $("thread-list"),
    detailPane: $("detail-pane"),
    detailEmpty: $("detail-empty"),
    emptyComposeForm: $("empty-compose-form"),
    emptyTitleInput: $("empty-title-input"),
    emptyBodyInput: $("empty-body-input"),
    emptyAttachBtn: $("empty-attach-btn"),
    emptySendBtn: $("empty-send-btn"),
    emptyComposeFeedback: $("empty-compose-feedback"),
    detailView: $("detail-view"),
    backBtn: $("mobile-back-btn"),
    detailTitle: $("detail-title"),
    detailStatus: $("detail-status"),
    detailRuntime: $("detail-runtime"),
    workerMenu: $("worker-menu"),
    workerToggle: $("worker-toggle"),
    workerCount: $("worker-count"),
    workerSummary: $("worker-summary"),
    workerRows: $("worker-rows"),
    detailWorkers: $("detail-workers"),
    detailId: $("detail-id"),
    detailSuperWrap: $("detail-super-wrap"),
    detailSuperSelect: $("detail-super-select"),
    detailFilesBtn: $("detail-files-btn"),
    filesPane: $("files-pane"),
    filesBackdrop: $("files-backdrop"),
    detailScroll: $("detail-scroll"),
    detailMessages: $("detail-messages"),
    scrollBottomBtn: $("scroll-bottom-btn"),
    replyForm: $("reply-form"),
    replyInput: $("reply-input"),
    replySendBtn: $("reply-send-btn"),
    replyFeedback: $("reply-feedback"),
    newBtn: $("new-thread-btn"),
    emptyNewBtn: $("empty-new-btn"),
    composeView: $("compose-view"),
    composeHost: $("compose-host"),
    composeBack: $("compose-back-btn"),
    terminalLink: $("terminal-link"),
  };
  if (!els.threadList || !els.replyInput) return;

  // iPadOS in desktop mode identifies itself as a touch Mac.
  const nav = window.navigator;
  const ipadPwa = (/iPad/i.test(nav.userAgent + " " + nav.platform) ||
    (/^Mac/i.test(nav.platform) && nav.maxTouchPoints > 1)) && core.isStandaloneApp();
  if (ipadPwa) els.body.dataset.ipadPwa = "true";

  if (core.isIOSDevice?.()) {
    els.replyInput.setAttribute("enterkeyhint", "enter");
    els.emptyBodyInput?.setAttribute("enterkeyhint", "enter");
  }

  const SUPER_CONFIG = (typeof window !== "undefined" && window.__SUPER_CONFIG__) || {};
  const BOARD_TITLE = (typeof SUPER_CONFIG.title === "string" && SUPER_CONFIG.title.trim()) || "Herdr Super";
  const BASE_PATH = typeof core.BASE_PATH === "string"
    ? core.BASE_PATH
    : (typeof SUPER_CONFIG.base_path === "string" && SUPER_CONFIG.base_path !== "/" ? SUPER_CONFIG.base_path.replace(/\/+$/, "") : "");
  const API_BASE = typeof core.API_BASE === "string" && core.API_BASE ? core.API_BASE : `${BASE_PATH}/api`;
  const THREADS_API = `${API_BASE}/threads`;
  const QUOTA_API = `${API_BASE}/quota`;
  const EVENTS_API = `${API_BASE}/events`;
  const AGY_ACCOUNTS_API = `${API_BASE}/agy/accounts`;
  const AGY_USAGE_REFRESH_API = `${API_BASE}/agy/usage/refresh`;
  const AGY_SWITCH_API = `${API_BASE}/agy/switch`;
  const AGY_SAVE_API = `${API_BASE}/agy/save`;
  const AGY_REMOVE_API = `${API_BASE}/agy/remove`;
  const AGY_SLOT_NAME_RE = /^[A-Za-z0-9._-]{1,64}$/;
  const LOGIN_PATH = `${BASE_PATH}/login`;

  if (Array.isArray(SUPER_CONFIG.report_roots) && SUPER_CONFIG.report_roots.length) {
    core.setReportRoots?.(SUPER_CONFIG.report_roots);
  }
  if (els.brandName) {
    els.brandName.textContent = BOARD_TITLE;
  }

  if (els.terminalLink) {
    const termUrl = typeof SUPER_CONFIG.terminal_url === "string" ? SUPER_CONFIG.terminal_url.trim() : "";
    if (termUrl) {
      els.terminalLink.setAttribute("href", termUrl);
      els.terminalLink.hidden = false;
    } else {
      els.terminalLink.hidden = true;
    }
  }

  let localStore = null;
  try { localStore = window.localStorage; } catch { localStore = null; }

  let themePref = core.readThemePreference ? core.readThemePreference(localStore) : "system";

  function syncTheme(pref = themePref) {
    themePref = core.normalizeThemePreference ? core.normalizeThemePreference(pref) : pref;
    const applied = core.applyTheme
      ? core.applyTheme(themePref, { window, document })
      : { pref: themePref, resolved: "dark", meta: { icon: "monitor", title: "切换主题" } };
    if (els.themeBtn) {
      els.themeBtn.dataset.themePref = applied.pref;
      els.themeBtn.dataset.themeResolved = applied.resolved;
      els.themeBtn.title = applied.meta.title;
      els.themeBtn.setAttribute("aria-label", applied.meta.title);
      els.themeBtn.innerHTML = core.icon(applied.meta.icon);
    }
    return applied;
  }

  syncTheme(themePref);
  els.themeBtn?.addEventListener("click", () => {
    const next = core.nextThemePreference ? core.nextThemePreference(themePref) : "system";
    core.writeThemePreference?.(localStore, next);
    syncTheme(next);
  });
  const themeMedia = typeof window.matchMedia === "function" ? window.matchMedia("(prefers-color-scheme: light)") : null;
  const onSystemThemeChange = () => {
    if (themePref === "system") syncTheme("system");
  };
  if (themeMedia?.addEventListener) themeMedia.addEventListener("change", onSystemThemeChange);
  else if (themeMedia?.addListener) themeMedia.addListener(onSystemThemeChange);
  window.addEventListener("storage", (event) => {
    if (event?.key === core.THEME_STORAGE_KEY) {
      syncTheme(core.readThemePreference ? core.readThemePreference(localStore) : "system");
    }
  });

  const IS_MAC = core.isMacPlatform ? core.isMacPlatform(window.navigator) : false;
  const SHORTCUT_PREFIX = IS_MAC ? "⌘" : "Alt ";
  let searchQuery = "";
  if (els.threadSearchKbd) {
    els.threadSearchKbd.textContent = IS_MAC ? "⌘K" : "Ctrl K";
  }

  // Set when the user clicks "终端" so visibilitychange/pagehide during top-level
  // navigation back to "/" does not re-record the standalone auto-restore mark.
  let leavingToTerminal = false;
  const BACK_GUARD_KEY = "__svBackGuard";
  let backGuardArmed = false;

  function hasBackHistory() {
    return typeof window.history?.length === "number" && window.history.length > 1;
  }

  function isBackGuardActive() {
    return Boolean(window.history?.state && window.history.state[BACK_GUARD_KEY]);
  }

  // Only arm a sentinel history entry when the tab already has a back stack;
  // keeping history.length === 1 in fresh tabs / PWAs prevents iOS Safari's
  // native edge-swipe gesture from activating at all.
  function armBackGuard() {
    if (leavingToTerminal) return;
    if (typeof window.history?.pushState !== "function") return;
    if (!hasBackHistory() && !backGuardArmed) return;
    if (isBackGuardActive()) {
      backGuardArmed = true;
      return;
    }
    try {
      const base = window.history.state && typeof window.history.state === "object" ? window.history.state : {};
      window.history.pushState({ ...base, [BACK_GUARD_KEY]: true }, "");
      backGuardArmed = true;
    } catch { /* ignore history API restrictions */ }
  }

  // A view saved before a reload; applied once the first poll answers.
  let restoreView = null;

  els.filterBar.innerHTML = core.segmentsHTML();
  const segments = Array.from(els.filterBar.querySelectorAll(".sv-seg-btn"));
  core.bindExternalLinks?.(els.detailMessages);

  let threads = [];
  let counts = { active: 0, working: 0, done: 0, total: 0, unread: 0 };
  let serverCounts = { active: 0, working: 0, done: 0, total: 0, unread: 0 };
  const serverDoneById = new Map();
  let summaryMode = false;
  let doneLimit = DONE_PAGE_SIZE;
  let doneMeta = { total: 0, hasMore: false, remaining: 0, loading: false };
  let listEtag = "";
  let listEtagUrl = "";
  const detailCache = new Map();
  let pendingReadOnLoadId = "";
  let suppressAutoScrollOnce = false;
  let activeFilter = "active";
  let doneExpanded = false;
  let selectedId = "";
  // Thread just replied to or filed under a filter: keep it listed (and its
  // detail open) even though its flags moved, until selection changes.
  let keepId = "";
  let lastListSig = "";
  let lastDetailHeaderSig = "";
  let lastDetailStreamSig = "";
  let renderedThreadId = "";
  let renderedCount = 0;
  let sendingReply = false;
  let polling = false;
  let pollGen = 0;
  let activePollController = null;
  let pollTimer = 0;
  let pollErrorCount = 0;
  let currentPollDelay = 0;
  let lastSyncAt = 0;
  let latestQuota = { statusline: null, claude: null, cache: null };
  // Native AGY slot directory + local popover UI state (busy/confirm/feedback).
  let latestAGYAccounts = null;
  let agyAccountsFetchInFlight = false;
  let quotaEndpointActive = false;
  let quotaFromThreads = false;
  let quotaEtag = "";
  let quotaInFlight = false;
  let quotaGen = 0;
  let quotaLastFetchedAt = 0;
  let quotaTimer = 0;
  let activeQuotaController = null;
  let eventSource = null;
  let sseConnected = false;
  let sseHasConnectedOnce = false;
  let sseErrorCount = 0;
  let sseReconnectTimer = 0;
  let lastSseThreadsRev = "";
  let lastSseQuotaRev = "";
  let lastSseQuotaFetchAt = 0;
  let sseQuotaTimer = 0;
  let sseThreadsPending = false;
  let sseQuotaPending = false;
  let latestSuperProfile = null;
  let latestSuperProfiles = [];
  let latestDefaultSuper = "";
  let latestSuperRoutes = {};
  let latestSuperStatuses = null;
  let currentSuperStatus = null;
  const superAssignPending = new Map();
  const detailControllers = new Map();
  const detailGenById = new Map();
  let feedbackTimer = 0;

  function resetDetailSigs() {
    lastDetailHeaderSig = "";
    lastDetailStreamSig = "";
  }

  function createAbortController() {
    const AC = typeof window !== "undefined" && typeof window.AbortController === "function"
      ? window.AbortController
      : (typeof AbortController === "function" ? AbortController : null);
    return AC ? new AC() : null;
  }

  function makeAbortError(reason = "aborted") {
    const err = new Error(reason);
    err.name = "AbortError";
    return err;
  }

  function fetchReadWithTimeout(url, opts = {}, { timeoutMs = FETCH_TIMEOUT_MS, externalController = null } = {}) {
    const ctrl = externalController || createAbortController();
    const reqOpts = ctrl ? { ...opts, signal: ctrl.signal } : { ...opts };
    let timer = 0;
    let settled = false;
    let onAbort = null;
    const cleanup = () => {
      if (timer) {
        window.clearTimeout(timer);
        timer = 0;
      }
      if (ctrl?.signal && onAbort) {
        ctrl.signal.removeEventListener?.("abort", onAbort);
        onAbort = null;
      }
    };
    return new Promise((resolve, reject) => {
      const finishReject = (err) => {
        if (settled) return;
        settled = true;
        cleanup();
        reject(err);
      };
      const finishResolve = (resp) => {
        if (settled) return;
        settled = true;
        cleanup();
        resolve(resp);
      };
      if (ctrl?.signal) {
        if (ctrl.signal.aborted) {
          finishReject(makeAbortError("aborted"));
          return;
        }
        onAbort = () => finishReject(makeAbortError("aborted"));
        ctrl.signal.addEventListener?.("abort", onAbort, { once: true });
      }
      if (timeoutMs > 0 && typeof window.setTimeout === "function") {
        timer = window.setTimeout(() => {
          timer = 0;
          ctrl?.abort?.();
          finishReject(makeAbortError("timeout"));
        }, timeoutMs);
      }
      let req;
      try {
        req = fetch(url, reqOpts);
      } catch (err) {
        finishReject(err);
        return;
      }
      Promise.resolve(req).then(finishResolve, finishReject);
    });
  }

  function hasActiveWork() {
    if ((Number(counts?.working) || 0) > 0) return true;
    for (let i = 0; i < threads.length; i += 1) {
      const th = threads[i];
      if (Number(th?.pending_count) > 0 || (core.pendingReplyCount?.(th) || 0) > 0) return true;
    }
    return false;
  }

  function isDesktopUnfocused() {
    if (core.prefersTouch()) return false;
    try {
      return typeof document.hasFocus === "function" && !document.hasFocus();
    } catch {
      return false;
    }
  }

  function nextPollDelay() {
    if (pollErrorCount > 0) {
      return Math.min(POLL_MAX_BACKOFF_MS, POLL_INTERVAL_MS * Math.pow(2, Math.min(pollErrorCount - 1, 3)));
    }
    if (sseConnected) return POLL_SSE_SAFETY_MS;
    if (hasActiveWork()) return POLL_INTERVAL_MS;
    if (isDesktopUnfocused()) return POLL_UNFOCUSED_MS;
    return POLL_IDLE_MS;
  }

  function clearPollTimer() {
    currentPollDelay = 0;
    if (!pollTimer) return;
    window.clearTimeout(pollTimer);
    pollTimer = 0;
  }

  function scheduleNextPoll() {
    clearPollTimer();
    if (document.hidden) return;
    const delay = nextPollDelay();
    currentPollDelay = delay;
    pollTimer = window.setTimeout(function onPollTick() {
      pollTimer = 0;
      currentPollDelay = 0;
      if (!document.hidden) void fetchThreads(false);
    }, delay);
  }

  function reschedulePollIfFaster() {
    if (document.hidden || polling || !pollTimer) return;
    const want = nextPollDelay();
    if (currentPollDelay > want) scheduleNextPoll();
  }

  function clearQuotaTimer() {
    if (!quotaTimer) return;
    window.clearTimeout(quotaTimer);
    quotaTimer = 0;
  }

  function nextQuotaPollDelay() {
    return sseConnected && currentSuperStatus?.profile?.kind !== "codex" ? QUOTA_SSE_SAFETY_MS : QUOTA_POLL_INTERVAL_MS;
  }

  function scheduleNextQuotaPoll() {
    clearQuotaTimer();
    if (document.hidden) return;
    quotaTimer = window.setTimeout(function onQuotaPollTick() {
      quotaTimer = 0;
      if (!document.hidden) void fetchQuota(false);
    }, nextQuotaPollDelay());
  }

  function clearSseQuotaTimer() {
    if (!sseQuotaTimer) return;
    window.clearTimeout(sseQuotaTimer);
    sseQuotaTimer = 0;
  }

  function clearSseReconnectTimer() {
    if (!sseReconnectTimer) return;
    window.clearTimeout(sseReconnectTimer);
    sseReconnectTimer = 0;
  }

  function closeEventStream({ cancelReconnect = true } = {}) {
    const es = eventSource;
    eventSource = null;
    sseConnected = false;
    sseThreadsPending = false;
    sseQuotaPending = false;
    clearSseQuotaTimer();
    if (cancelReconnect) clearSseReconnectTimer();
    if (es) {
      try { es.close?.(); } catch { /* ignore */ }
    }
  }

  function parseSseData(event) {
    if (!event || typeof event.data !== "string" || !event.data) return {};
    try {
      const parsed = JSON.parse(event.data);
      return parsed && typeof parsed === "object" ? parsed : {};
    } catch {
      return null;
    }
  }

  function triggerSseThreadsFetch() {
    if (document.hidden) return;
    if (polling) {
      sseThreadsPending = true;
      return;
    }
    void fetchThreads(false);
  }

  function triggerSseQuotaFetch() {
    if (document.hidden) return;
    if (quotaInFlight) {
      sseQuotaPending = true;
      return;
    }
    const now = Date.now();
    const elapsed = lastSseQuotaFetchAt > 0 ? now - lastSseQuotaFetchAt : SSE_QUOTA_THROTTLE_MS;
    if (elapsed >= SSE_QUOTA_THROTTLE_MS) {
      clearSseQuotaTimer();
      lastSseQuotaFetchAt = now;
      void fetchQuota(false);
      return;
    }
    if (sseQuotaTimer) return;
    const wait = Math.max(0, SSE_QUOTA_THROTTLE_MS - elapsed);
    sseQuotaTimer = window.setTimeout(function onSseQuotaTick() {
      sseQuotaTimer = 0;
      if (document.hidden) return;
      if (quotaInFlight) {
        sseQuotaPending = true;
        return;
      }
      lastSseQuotaFetchAt = Date.now();
      void fetchQuota(false);
    }, wait);
  }

  function scheduleSseReconnect() {
    if (document.hidden || typeof window.EventSource !== "function" || sseReconnectTimer) return;
    const idx = Math.min(Math.max(0, sseErrorCount - 1), SSE_RECONNECT_DELAYS_MS.length - 1);
    const delay = SSE_RECONNECT_DELAYS_MS[idx];
    sseReconnectTimer = window.setTimeout(function onSseReconnect() {
      sseReconnectTimer = 0;
      connectEventStream();
    }, delay);
  }

  function connectEventStream() {
    if (document.hidden || typeof window.EventSource !== "function" || eventSource) return;
    clearSseReconnectTimer();
    let es = null;
    try {
      es = new window.EventSource(EVENTS_API, { withCredentials: true });
    } catch {
      sseErrorCount += 1;
      if (!polling) scheduleNextPoll();
      if (!quotaInFlight) scheduleNextQuotaPoll();
      scheduleSseReconnect();
      return;
    }
    eventSource = es;

    es.addEventListener("hello", (event) => {
      if (eventSource !== es) return;
      const data = parseSseData(event);
      if (!data) return;
      const threadsRev = typeof data.threads_rev === "string" ? data.threads_rev : "";
      const quotaRev = typeof data.quota_rev === "string" ? data.quota_rev : "";
      const reconnecting = sseHasConnectedOnce;
      sseConnected = true;
      sseHasConnectedOnce = true;
      sseErrorCount = 0;
      const threadsChanged = Boolean(reconnecting && lastSseThreadsRev && threadsRev && threadsRev !== lastSseThreadsRev);
      const quotaChanged = Boolean(reconnecting && lastSseQuotaRev && quotaRev && quotaRev !== lastSseQuotaRev);
      if (threadsRev) lastSseThreadsRev = threadsRev;
      if (quotaRev) lastSseQuotaRev = quotaRev;
      if (threadsChanged) triggerSseThreadsFetch();
      if (!polling) scheduleNextPoll();
      if (quotaChanged) triggerSseQuotaFetch();
      if (!quotaInFlight) scheduleNextQuotaPoll();
    });

    es.addEventListener("threads", (event) => {
      if (eventSource !== es) return;
      const data = parseSseData(event);
      if (!data) return;
      const rev = typeof data.rev === "string" ? data.rev : "";
      if (rev && rev === lastSseThreadsRev) return;
      if (rev) lastSseThreadsRev = rev;
      triggerSseThreadsFetch();
    });

    es.addEventListener("quota", (event) => {
      if (eventSource !== es) return;
      const data = parseSseData(event);
      if (!data) return;
      const rev = typeof data.rev === "string" ? data.rev : "";
      if (rev && rev === lastSseQuotaRev) return;
      if (rev) lastSseQuotaRev = rev;
      triggerSseQuotaFetch();
    });

    es.addEventListener("error", () => {
      if (eventSource !== es) return;
      closeEventStream({ cancelReconnect: false });
      sseErrorCount += 1;
      if (!polling) scheduleNextPoll();
      if (!quotaInFlight) scheduleNextQuotaPoll();
      scheduleSseReconnect();
    });
  }

  function applyServerSuperProfile(data) {
    if (!data || typeof data !== "object") return false;
    if (data.super_profile && typeof data.super_profile === "object") {
      latestSuperProfile = data.super_profile;
    } else if ("super_profile" in data) {
      latestSuperProfile = null;
    }
    let dirTouched = false;
    if (Array.isArray(data.super_profiles)) {
      latestSuperProfiles = data.super_profiles;
      dirTouched = true;
    } else if ("super_profile" in data && !("super_profiles" in data)) {
      latestSuperProfiles = [];
      dirTouched = true;
    }
    if (typeof data.default_super === "string") {
      latestDefaultSuper = data.default_super.trim();
      dirTouched = true;
    } else if ("super_profile" in data && !("default_super" in data)) {
      latestDefaultSuper = "";
      dirTouched = true;
    }
    if (data.super_routes && typeof data.super_routes === "object") {
      latestSuperRoutes = data.super_routes;
      dirTouched = true;
    } else if ("super_profile" in data && !("super_routes" in data)) {
      latestSuperRoutes = {};
      dirTouched = true;
    }
    if (data.super_statuses && typeof data.super_statuses === "object") {
      latestSuperStatuses = data.super_statuses;
    } else if ("active_status" in data && !("super_statuses" in data)) {
      latestSuperStatuses = null;
    }
    if (dirTouched && typeof core.setSuperDirectory === "function") {
      return core.setSuperDirectory({
        profiles: latestSuperProfiles,
        defaultSuper: latestDefaultSuper,
        routes: latestSuperRoutes,
      });
    }
    return false;
  }

  async function fetchQuota(force = false, { respectCooldown = false } = {}) {
    if (typeof fetch !== "function") return;
    if (!force && respectCooldown && quotaLastFetchedAt > 0 && Date.now() - quotaLastFetchedAt < QUOTA_POLL_INTERVAL_MS) {
      scheduleNextQuotaPoll();
      return;
    }
    if (quotaInFlight) {
      if (!force) return;
      activeQuotaController?.abort?.();
      activeQuotaController = null;
    }
    clearQuotaTimer();
    const gen = ++quotaGen;
    const controller = createAbortController();
    activeQuotaController = controller;
    quotaInFlight = true;
    try {
      const opts = { cache: "no-store", credentials: "same-origin" };
      if (!force && quotaEtag) opts.headers = { "If-None-Match": quotaEtag };
      const resp = await fetchReadWithTimeout(QUOTA_API, opts, {
        timeoutMs: FETCH_TIMEOUT_MS,
        externalController: controller,
      });
      if (gen !== quotaGen) return;
      if (resp.status === 401 || (resp.redirected && new URL(resp.url, window.location.origin).pathname === LOGIN_PATH)) {
        loginRedirect();
        return;
      }
      if (resp.status === 304) {
        quotaEndpointActive = true;
        quotaLastFetchedAt = Date.now();
        return;
      }
      if (resp.status === 404 || resp.status === 405) {
        quotaLastFetchedAt = Date.now();
        return;
      }
      if (!resp.ok) return;
      const etag = resp.headers?.get?.("etag") || "";
      const data = await resp.json();
      if (gen !== quotaGen || !data || typeof data !== "object") return;
      if (etag) quotaEtag = etag;
      quotaLastFetchedAt = Date.now();
      if (!("threads" in data)) {
        quotaEndpointActive = true;
        quotaFromThreads = false;
        currentSuperStatus = "active_status" in data
          ? { profile: data.super_profile, snapshot: data.active_status }
          : null;
        latestQuota = {
          statusline: data.statusline && typeof data.statusline === "object" ? data.statusline : null,
          claude: data.claude_statusline && typeof data.claude_statusline === "object" ? data.claude_statusline : null,
          cache: data.quota_cache && typeof data.quota_cache === "object" ? data.quota_cache : null,
        };
        const superDirChanged = applyServerSuperProfile(data);
        renderStatusline();
        if (superDirChanged) {
          renderList();
          renderDetail();
        }
      }
    } catch {
      // Transient quota fetch error or timeout: keep last known snapshot.
    } finally {
      if (gen === quotaGen) {
        if (activeQuotaController === controller) activeQuotaController = null;
        quotaInFlight = false;
        if (sseQuotaPending && !document.hidden) {
          sseQuotaPending = false;
          triggerSseQuotaFetch();
          if (!quotaInFlight) scheduleNextQuotaPoll();
        } else {
          sseQuotaPending = false;
          scheduleNextQuotaPoll();
        }
      }
    }
  }

  function currentQuotaBundle() {
    return {
      ...latestQuota,
      superProfile: latestSuperProfile,
      superProfiles: latestSuperProfiles,
      defaultSuper: latestDefaultSuper,
      superStatuses: latestSuperStatuses,
      currentSuperStatus,
      agyAccounts: latestAGYAccounts,
    };
  }

  // ---------------------------------------------------------------------------
  // Native AGY account slots + live usage (list / refresh / switch / save / rm)
  // ---------------------------------------------------------------------------

  function setAGYUi(patch) {
    const prev = latestAGYAccounts && typeof latestAGYAccounts === "object" ? latestAGYAccounts : { slots: [] };
    const ui = { ...(prev.ui || {}), ...patch };
    latestAGYAccounts = { ...prev, ui };
    renderStatusline();
  }

  async function fetchAGYAccounts() {
    if (agyAccountsFetchInFlight) return;
    agyAccountsFetchInFlight = true;
    try {
      const resp = await fetchReadWithTimeout(AGY_ACCOUNTS_API, {
        cache: "no-store",
        credentials: "same-origin",
      }, { timeoutMs: FETCH_TIMEOUT_MS });
      if (resp.status === 401 || (resp.redirected && new URL(resp.url, window.location.origin).pathname === LOGIN_PATH)) {
        loginRedirect();
        return;
      }
      if (!resp.ok) return;
      const data = await resp.json();
      if (!data || typeof data !== "object") return;
      const ui = latestAGYAccounts?.ui || null;
      latestAGYAccounts = { ...data, ui };
      renderStatusline();
    } catch {
      // Keep last known slot directory.
    } finally {
      agyAccountsFetchInFlight = false;
    }
  }

  async function agyPostJSON(url, body) {
    let resp;
    try {
      resp = await fetch(url, {
        method: "POST",
        credentials: "same-origin",
        cache: "no-store",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body || {}),
      });
    } catch {
      return { ok: false, error: "网络请求失败，请重试" };
    }
    if (resp.status === 401 || (resp.redirected && new URL(resp.url, window.location.origin).pathname === LOGIN_PATH)) {
      loginRedirect();
      return { ok: false, error: "需要重新登录" };
    }
    let data = null;
    try { data = await resp.json(); } catch { data = null; }
    if (!resp.ok || (data && data.ok === false)) {
      return {
        ok: false,
        status: resp.status,
        data,
        code: data?.code || "",
        error: (data && typeof data.error === "string" && data.error.trim()) ? data.error.trim() : `操作失败 (${resp.status})`,
      };
    }
    return { ok: true, status: resp.status, data };
  }

  async function agyRefreshUsage(slot) {
    setAGYUi({ busy: slot ? `refresh:${slot}` : "refresh-all", feedback: null });
    const res = await agyPostJSON(AGY_USAGE_REFRESH_API, slot ? { slot } : {});
    if (!res.ok) {
      setAGYUi({ busy: null, feedback: { tone: "error", text: res.error } });
      return;
    }
    if (res.data?.cache && typeof res.data.cache === "object") {
      latestQuota = { ...latestQuota, cache: res.data.cache };
    }
    if (res.data?.refresh && typeof res.data.refresh === "object") {
      latestAGYAccounts = { ...(latestAGYAccounts || {}), refresh: res.data.refresh };
    }
    const results = Array.isArray(res.data?.results) ? res.data.results : [];
    const failed = results.filter((r) => r && r.ok === false);
    if (failed.length) {
      const names = failed.map((f) => String(f.slot || "?")).join("、");
      setAGYUi({
        busy: null,
        feedback: { tone: "warn", text: `部分槽位刷新失败：${names}（已保留上次额度）` },
      });
    } else {
      setAGYUi({
        busy: null,
        feedback: { tone: "success", text: slot ? `槽位 ${slot} 额度已刷新` : "所有槽位额度已实时刷新" },
      });
    }
    void fetchQuota(true);
  }

  async function agySwitchSlot(slot, force) {
    const name = String(slot || "").trim();
    if (!AGY_SLOT_NAME_RE.test(name)) {
      setAGYUi({ feedback: { tone: "error", text: "槽位名称不合法（1-64 位字母/数字/._-）" } });
      return;
    }
    setAGYUi({ busy: `switch:${name}`, forceSlot: null, feedback: null });
    const res = await agyPostJSON(AGY_SWITCH_API, { slot: name, force: Boolean(force) });
    if (!res.ok) {
      if (res.code === "agy_running") {
        setAGYUi({ busy: null, forceSlot: name, feedback: { tone: "error", text: res.error || "agy 正在运行，需强制切换" } });
      } else {
        setAGYUi({ busy: null, feedback: { tone: "error", text: res.error } });
      }
      return;
    }
    const d = res.data || {};
    latestAGYAccounts = {
      ...(latestAGYAccounts || {}),
      current: typeof d.current === "string" ? d.current : name,
      slots: Array.isArray(d.slots) ? d.slots : (latestAGYAccounts?.slots || []),
      ui: {
        ...(latestAGYAccounts?.ui || {}),
        busy: null,
        forceSlot: null,
        confirmRemove: null,
        feedback: { tone: "success", text: d.result?.message || `已切换到槽位 ${name}` },
      },
    };
    renderStatusline();
    void fetchAGYAccounts();
    // Closed loop: immediately re-collect quotas for the new active slot set.
    void agyRefreshUsage("");
  }

  function agyRequestRemove(slot) {
    setAGYUi({ confirmRemove: slot, forceSlot: null, feedback: null });
  }

  function agyCancelRemove() {
    setAGYUi({ confirmRemove: null });
  }

  async function agyRemoveSlot(slot) {
    const name = String(slot || "").trim();
    setAGYUi({ busy: `remove:${name}`, feedback: null });
    const res = await agyPostJSON(AGY_REMOVE_API, { slot: name });
    if (!res.ok) {
      setAGYUi({ busy: null, confirmRemove: null, feedback: { tone: "error", text: res.error } });
      return;
    }
    latestAGYAccounts = {
      ...(latestAGYAccounts || {}),
      slots: Array.isArray(res.data?.slots) ? res.data.slots : (latestAGYAccounts?.slots || []),
      ui: { ...(latestAGYAccounts?.ui || {}), busy: null, confirmRemove: null, feedback: { tone: "success", text: `已移除槽位 ${name}` } },
    };
    renderStatusline();
    void fetchAGYAccounts();
    void fetchQuota(true);
  }

  async function agySaveSlot(rawName) {
    const name = String(rawName || "").trim();
    if (!AGY_SLOT_NAME_RE.test(name)) {
      setAGYUi({ feedback: { tone: "error", text: "槽位名需为 1-64 位字母、数字、点、下划线或连字符" } });
      return;
    }
    setAGYUi({ busy: "save", saveDraft: name, feedback: null });
    const res = await agyPostJSON(AGY_SAVE_API, { slot: name });
    if (!res.ok) {
      setAGYUi({ busy: null, feedback: { tone: "error", text: res.error } });
      return;
    }
    const d = res.data || {};
    latestAGYAccounts = {
      ...(latestAGYAccounts || {}),
      current: typeof d.current === "string" ? d.current : name,
      slots: Array.isArray(d.slots) ? d.slots : (latestAGYAccounts?.slots || []),
      ui: { ...(latestAGYAccounts?.ui || {}), busy: null, saveDraft: "", feedback: { tone: "success", text: `已保存当前登录为槽位 ${name}` } },
    };
    renderStatusline();
    void fetchAGYAccounts();
  }

  core.bindQuotaPopover?.(els.statusline, currentQuotaBundle, {
    onOpen: () => {
      void fetchQuota(false, { respectCooldown: true });
      void fetchAGYAccounts();
    },
    agyAccounts: {
      onRefreshAll: () => void agyRefreshUsage(""),
      onRefreshSlot: (name) => void agyRefreshUsage(name),
      onSwitch: (name, force) => void agySwitchSlot(name, force),
      onSwitchCancel: () => setAGYUi({ forceSlot: null }),
      onRequestRemove: (name) => agyRequestRemove(name),
      onRemove: (name) => void agyRemoveSlot(name),
      onRemoveCancel: () => agyCancelRemove(),
      onSave: (name) => void agySaveSlot(name),
    },
  });
  function createMediaWatcher(query, onChange) {
    let boundFn = null;
    let mql = null;
    let matched = false;
    let subscribable = false;
    const handleChange = (ev) => {
      const next = typeof ev?.matches === "boolean" ? ev.matches : Boolean(mql?.matches);
      if (next !== matched) {
        matched = next;
        onChange?.(matched);
      }
    };
    const sync = () => {
      const fn = typeof window.matchMedia === "function" ? window.matchMedia : null;
      if (fn !== boundFn) {
        if (mql) {
          if (mql.removeEventListener) mql.removeEventListener("change", handleChange);
          else if (mql.removeListener) mql.removeListener(handleChange);
        }
        boundFn = fn;
        mql = null;
        subscribable = false;
        matched = false;
        if (fn) {
          mql = fn(query);
          matched = Boolean(mql?.matches);
          if (mql?.addEventListener) {
            mql.addEventListener("change", handleChange);
            subscribable = true;
          } else if (mql?.addListener) {
            mql.addListener(handleChange);
            subscribable = true;
          }
        }
      } else if (!subscribable && fn) {
        matched = Boolean(fn(query)?.matches);
      }
      return matched;
    };
    sync();
    return () => {
      const fn = typeof window.matchMedia === "function" ? window.matchMedia : null;
      if (fn !== boundFn || !subscribable) return sync();
      return matched;
    };
  }

  const isNarrowScreen = createMediaWatcher("(max-width: 820px)", () => syncDetailSwipeListeners());
  const isNarrowFiles = createMediaWatcher("(max-width: 1100px)");
  const prefersReducedMotion = createMediaWatcher("(prefers-reduced-motion: reduce)");

  const fileBrowser = core.createFileBrowser ? core.createFileBrowser({
    pane: els.filesPane,
    backdrop: els.filesBackdrop,
    toggleBtn: els.detailFilesBtn,
    apiBase: API_BASE,
    fetch,
    storage: localStore,
    onUnauthorized: () => window.location.assign(LOGIN_PATH),
    isNarrow: isNarrowFiles,
  }) : null;
  // The detail pane shows the new-thread composer instead of a thread.
  let composing = false;
  // Bumped by every write the page applies locally (reply, new thread, pin,
  // Done, retry, read):
  // a poll that was already in flight carries older data and is dropped.
  let mutationSeq = 0;
  // Pin flags sent but not yet confirmed, by thread id; polls keep them.
  const pinPending = new Map();
  // Done flags set from the header (标为 Done / 重新打开) and not yet
  // confirmed, by thread id; polls keep them.
  const donePending = new Map();
  // Retries sent but not yet confirmed, one per message: "thread\nmessage" ->
  // [thread id, message id]. While one is out the message shows 投递中 again,
  // whatever a poll says.
  const retryPending = new Map();
  // Read marks sent but not yet confirmed, by thread id; polls keep them.
  const readPending = new Map();
  // When an automatic read may be tried again after the server refused one.
  const readRetryAt = new Map();
  // The thread the reader really opened: clicked or tapped its card, touched
  // its detail pane, replied. A thread the board picked by itself (the top
  // card on a wide screen, the one a reload put back on a desk) is shown but
  // never marked read until then.
  let engagedId = "";
  let readTimer = 0;
  let readTimerFor = "";
  // The reader was away from the open thread (board hidden, window in the
  // background, a phone on the list, the composer open): what came in
  // meanwhile gets the 新消息 line once they are back.
  let missed = false;
  // Done threads shown in Done · 未读 during this sitting. Once read they
  // stay where they are, so nothing jumps under the reader, until the board
  // lets go: another filter, folding Done, leaving the board.
  const heldDone = new Set();
  // The 新消息 line: before the first message that was unread when the open
  // thread came into view.
  let unreadFrom = { threadId: "", msgId: "" };

  const loginRedirect = () => {
    closeEventStream({ cancelReconnect: true });
    window.location.assign(LOGIN_PATH);
  };
  // Whether the reader sits at the end of the stream: async images, polls,
  // viewport resizes and background restores keep it pinned instead of
  // stalling mid-stream, unless the reader intentionally scrolled up.
  let pinnedToBottom = true;
  let needsBottomPin = false;
  let bottomPinRaf = 0;
  let viewportRaf = 0;
  let viewportSettleTimer = 0;
  let viewportTimers = [];
  let viewportBaseWidth = 0;
  let viewportBaseHeight = 0;
  let scrollingToBottom = false;
  let smoothScrollTimer = 0;
  const scrollTracker = { top: 0, height: 0, client: 0 };

  function readScrollMetrics(scroller = els.detailScroll) {
    if (!scroller) return { top: 0, height: 0, client: 0 };
    return {
      top: Number(scroller.scrollTop) || 0,
      height: Number(scroller.scrollHeight) || 0,
      client: Number(scroller.clientHeight) || 0,
    };
  }

  function isNearBottomMetrics(metrics, threshold = 48) {
    if (!metrics || metrics.height <= metrics.client) return true;
    return metrics.height - metrics.top - metrics.client <= threshold;
  }

  function isDetailVisible(metrics = null) {
    const scroller = els.detailScroll;
    if (!scroller || composing || els.detailView.hidden) return false;
    if (isNarrowScreen() && els.body.dataset.mobileView !== "detail") return false;
    const client = metrics ? metrics.client : scroller.clientHeight;
    return client > 0;
  }

  function distanceFromBottom(scroller = els.detailScroll, metrics = null) {
    if (!scroller) return 0;
    const top = metrics ? metrics.top : scroller.scrollTop;
    const height = metrics ? metrics.height : scroller.scrollHeight;
    const client = metrics ? metrics.client : scroller.clientHeight;
    return Math.max(0, height - top - client);
  }

  function clearSmoothScroll() {
    scrollingToBottom = false;
    if (!smoothScrollTimer) return;
    window.clearTimeout(smoothScrollTimer);
    smoothScrollTimer = 0;
  }

  function syncScrollBottomButton(metrics = null) {
    const btn = els.scrollBottomBtn;
    if (!btn) return;
    const scroller = els.detailScroll;
    const show = Boolean(scroller && isDetailVisible(metrics) && !pinnedToBottom && distanceFromBottom(scroller, metrics) > SCROLL_BOTTOM_SHOW_PX);
    if (btn.hidden !== !show) btn.hidden = !show;
  }

  function cancelBottomPinRaf() {
    if (!bottomPinRaf) return;
    window.cancelAnimationFrame?.(bottomPinRaf);
    bottomPinRaf = 0;
  }

  function syncScrollTracker(scroller = els.detailScroll, metrics = null) {
    if (!scroller) return;
    scrollTracker.top = metrics ? metrics.top : scroller.scrollTop;
    scrollTracker.height = metrics ? metrics.height : scroller.scrollHeight;
    scrollTracker.client = metrics ? metrics.client : scroller.clientHeight;
  }

  function setPinned(on, metrics = null) {
    pinnedToBottom = Boolean(on);
    if (els.detailScroll?.dataset) {
      const val = pinnedToBottom ? "true" : "false";
      if (els.detailScroll.dataset.pinned !== val) els.detailScroll.dataset.pinned = val;
    }
    if (!pinnedToBottom) {
      clearSmoothScroll();
      needsBottomPin = false;
      cancelBottomPinRaf();
    }
    syncScrollBottomButton(metrics);
  }

  function applyBottomScroll() {
    const scroller = els.detailScroll;
    if (!scroller || !pinnedToBottom || scrollingToBottom) return;
    if (!isDetailVisible()) {
      needsBottomPin = true;
      return;
    }
    needsBottomPin = false;
    scroller.scrollTop = scroller.scrollHeight;
    const metrics = readScrollMetrics(scroller);
    syncScrollTracker(scroller, metrics);
    syncScrollBottomButton(metrics);
  }

  function scheduleBottomPin() {
    if (bottomPinRaf || typeof window.requestAnimationFrame !== "function") return;
    bottomPinRaf = window.requestAnimationFrame(() => {
      bottomPinRaf = 0;
      if (!pinnedToBottom) return;
      applyBottomScroll();
    });
  }

  function pinScrollToBottom() {
    clearSmoothScroll();
    setPinned(true);
    applyBottomScroll();
    if (pinnedToBottom) scheduleBottomPin();
  }

  function scrollToBottomSmooth() {
    const scroller = els.detailScroll;
    if (!scroller || !isDetailVisible()) return;
    const reduceMotion = prefersReducedMotion();
    if (typeof scroller.scrollTo === "function" && !reduceMotion) {
      clearSmoothScroll();
      scrollingToBottom = true;
      setPinned(true);
      syncScrollTracker(scroller);
      scroller.scrollTo({ top: scroller.scrollHeight, behavior: "smooth" });
      smoothScrollTimer = window.setTimeout(() => {
        smoothScrollTimer = 0;
        if (!scrollingToBottom) return;
        scrollingToBottom = false;
        if (pinnedToBottom) {
          applyBottomScroll();
          considerRead(false);
        }
        syncScrollBottomButton();
      }, SMOOTH_SCROLL_SETTLE_MS);
      return;
    }
    pinScrollToBottom();
    considerRead(false);
  }

  function maintainBottomPin() {
    if (!isDetailVisible()) {
      if (pinnedToBottom) needsBottomPin = true;
      syncScrollBottomButton();
      return;
    }
    if (pinnedToBottom || needsBottomPin) {
      applyBottomScroll();
      if (pinnedToBottom) scheduleBottomPin();
    }
    syncScrollBottomButton();
  }

  const streamCtx = {
    openReports: new Set(),
    loadReport: core.createReportLoader(loginRedirect),
    getScroller: () => els.detailScroll,
    isPinned: () => pinnedToBottom,
    onReportToggle: (open) => {
      if (open) {
        setPinned(false);
        syncScrollTracker(els.detailScroll);
      }
    },
    onLayout: (opts) => {
      const scroller = els.detailScroll;
      if (!isDetailVisible() || scrollingToBottom) return;
      if (opts?.reportOpen) {
        setPinned(false);
        syncScrollTracker(scroller);
        return;
      }
      setPinned(core.isNearBottom(scroller));
      syncScrollTracker(scroller);
    },
    onMediaLoad: () => {
      if (pinnedToBottom) pinScrollToBottom();
      else syncScrollTracker(els.detailScroll);
    },
    onRetry: (threadId, msgId) => void retryDelivery(threadId, msgId),
  };

  let draftsByThread = {};
  try {
    draftsByThread = JSON.parse(window.sessionStorage.getItem(DRAFT_STORAGE_KEY) || "{}") || {};
  } catch {
    draftsByThread = {};
  }
  let sessionStore = null;
  try { sessionStore = window.sessionStorage; } catch { sessionStore = null; }

  // Images for the reply box, kept per thread like the text drafts.
  const replyTray = core.createFileTray({
    storage: sessionStore,
    onChange: () => syncComposerState(true),
    onFeedback: (msg, tone) => setFeedback(msg, tone, 3200),
    onUnauthorized: loginRedirect,
  });
  const replyBox = els.replyForm.querySelector(".sv-composer-box");
  replyBox?.addEventListener("click", (event) => {
    if (event.target === replyBox) els.replyInput.focus?.({ preventScroll: true });
  });
  els.replyForm.querySelector(".sv-composer-inner").insertBefore(replyTray.strip, replyBox);
  els.replySendBtn.parentNode.insertBefore(replyTray.pick, els.replySendBtn);
  els.replyForm.appendChild(replyTray.input);
  replyTray.bindPaste(els.replyInput);
  replyTray.bindDrop(els.replyForm);

  let draftPersistTimer = 0;
  let draftPersistDirty = false;

  function flushDraftsNow() {
    if (draftPersistTimer) {
      window.clearTimeout(draftPersistTimer);
      draftPersistTimer = 0;
    }
    if (!draftPersistDirty) return;
    draftPersistDirty = false;
    try { window.sessionStorage.setItem(DRAFT_STORAGE_KEY, JSON.stringify(draftsByThread)); } catch { /* ignore */ }
  }

  function persistDrafts(immediate = false) {
    draftPersistDirty = true;
    if (immediate || typeof window.setTimeout !== "function") {
      flushDraftsNow();
      return;
    }
    if (draftPersistTimer) window.clearTimeout(draftPersistTimer);
    draftPersistTimer = window.setTimeout(() => {
      draftPersistTimer = 0;
      flushDraftsNow();
    }, DRAFT_PERSIST_DEBOUNCE_MS);
  }

  // Which thread is open, whether a phone shows its detail, and the filter,
  // so a reload (such as iOS relaunching the Home Screen app) lands where the
  // reader was. Local storage in the Home Screen app, whose session storage
  // does not outlive a relaunch.
  function viewStore() {
    try {
      return core.isStandaloneApp() ? window.localStorage : window.sessionStorage;
    } catch {
      return null;
    }
  }

  // In a Home Screen standalone app (start_url: "/"), remember that /_super/
  // is the active page so an iOS background reclaim resumes straight back here,
  // and clear the mark as soon as the user navigates back to the terminal.
  function rememberStandaloneBoard(open) {
    if (!open) {
      try { window.localStorage?.removeItem?.(OPEN_STORAGE_KEY); } catch { /* ignore */ }
      try { window.sessionStorage?.removeItem?.(OPEN_STORAGE_KEY); } catch { /* ignore */ }
      return;
    }
    if (!core.isStandaloneApp()) return;
    try {
      window.localStorage?.setItem?.(OPEN_STORAGE_KEY, JSON.stringify({ at: Date.now() }));
    } catch { /* ignore */ }
  }

  function saveView() {
    try {
      viewStore()?.setItem(VIEW_STORAGE_KEY, JSON.stringify({
        id: selectedId,
        view: els.body.dataset.mobileView === "detail" ? "detail" : "list",
        filter: activeFilter,
        at: Date.now(),
      }));
    } catch { /* storage blocked: a reload starts from the top */ }
  }

  function readView() {
    try {
      const saved = JSON.parse(viewStore()?.getItem(VIEW_STORAGE_KEY) || "null");
      const age = Date.now() - Number(saved?.at);
      if (!(age >= 0 && age < VIEW_TTL_MS)) return null;
      const savedFilter = saved.filter === "all" ? "active" : saved.filter;
      return {
        id: typeof saved.id === "string" ? saved.id : "",
        view: saved.view === "detail" ? "detail" : "list",
        filter: FILTERS.includes(savedFilter) ? savedFilter : "active",
      };
    } catch {
      return null;
    }
  }

  function syncComposerState(layoutChanged = false) {
    const resized = core.autosize(els.replyInput, 5);
    els.replySendBtn.classList.toggle("is-ready", Boolean(els.replyInput.value.trim() || replyTray.count()) && !sendingReply);
    if ((resized || layoutChanged) && pinnedToBottom && isDetailVisible() && !core.isReportEditorOpen?.(els.detailMessages)) {
      applyBottomScroll();
    }
  }

  function setFeedback(text, tone = "", ttl = 0) {
    window.clearTimeout(feedbackTimer);
    els.replyFeedback.textContent = text;
    if (tone) els.replyFeedback.dataset.tone = tone;
    else delete els.replyFeedback.dataset.tone;
    if (ttl) feedbackTimer = window.setTimeout(() => setFeedback(""), ttl);
  }

  function setSyncState(state, text) {
    if (els.syncStatus.dataset.state !== state) els.syncStatus.dataset.state = state;
    const label = state === "ok" ? (text || "已实时同步") : text;
    if (els.syncText.textContent !== label) els.syncText.textContent = label;
    const tip = state === "ok"
      ? (lastSyncAt ? `已实时同步 · 上次同步：${core.formatFullTime(lastSyncAt)} (北京时间)` : "已实时同步")
      : (text || "");
    if (els.syncStatus.title !== tip) els.syncStatus.title = tip;
    if (els.syncStatus.getAttribute?.("aria-label") !== tip) els.syncStatus.setAttribute?.("aria-label", tip);
  }

  function renderStatusline() {
    if (els.statusline) core.renderStatusline(els.statusline, currentQuotaBundle());
  }

  function refreshSyncLabel() {
    if (document.hidden) return;
    renderStatusline();
    if (!els.detailWorkers?.hidden) core.refreshProgressTimes(els.workerRows);
    core.refreshListTimes?.(els.threadList, threads);
    if (els.syncStatus.dataset.state !== "ok" || !lastSyncAt) return;
    setSyncState("ok", "已实时同步");
  }

  function installEdgeDiagnostics() {
    const mark = $("brand-mark");
    const feedback = $("edge-feedback");
    const edge = document.querySelector(".sv-edge");
    const header = document.querySelector(".sv-topbar");
    const shell = $("super-shell");
    const build = document.documentElement.dataset.boardBuild;
    if (!core.isStandaloneApp() || !mark || !feedback || !edge || !header || !build) return;

    // Current document only. Neither storage nor network is touched by sampling.
    const samples = [];
    const windowMs = 120000;
    let expiry = 0;
    function prune(now) {
      if (samples.length && samples[samples.length - 1].at > now) samples.length = 0;
      while (samples.length && samples[0].at < now - windowMs) samples.shift();
      if (samples.length && !expiry) {
        expiry = window.setTimeout(() => {
          expiry = 0;
          prune(Date.now());
        }, samples[0].at + windowMs + 1 - now);
      }
    }
    const round = n => Math.round((Number(n) || 0) * 100) / 100;
    function box(node) {
      const r = node.getBoundingClientRect();
      return [r.left, r.top, r.width, r.height].map(round);
    }
    function record(event) {
      const at = Date.now();
      const vv = window.visualViewport;
      const style = window.getComputedStyle(edge);
      const w = window.innerWidth;
      const h = window.innerHeight;
      prune(at);
      samples.push({
        at, event,
        viewport: [w, h],
        visual: [vv?.width ?? w, vv?.height ?? h, vv?.offsetLeft, vv?.offsetTop, vv?.scale ?? 1].map(round),
        scroll: [window.scrollX, window.scrollY, els.threadList.scrollTop, els.detailScroll.scrollTop].map(round),
        shell: box(shell), header: box(header), edge: box(edge),
        color: style.backgroundColor, opacity: round(style.opacity), clip: style.backgroundClip || style.webkitBackgroundClip,
        keyboard: els.body.dataset.keyboardOpen === "true", editing: isEditableFocused(),
        hidden: document.hidden, portrait: window.matchMedia("(orientation: portrait)").matches,
      });
      if (samples.length > 640) samples.shift();
      if (!expiry) prune(at);
    }

    // Throttle continuous geometry events. A final read follows viewport settling.
    let pending = 0;
    function queue(event) {
      if (pending || document.hidden) return;
      pending = window.setTimeout(() => {
        pending = 0;
        if (!document.hidden) record(event);
      }, 250);
    }
    for (const target of [window, els.threadList, els.detailScroll]) {
      target.addEventListener("scroll", () => queue("scroll"), { passive: true });
    }
    window.visualViewport?.addEventListener("scroll", () => queue("pan"), { passive: true });
    window.visualViewport?.addEventListener("resize", () => queue("resize"));
    window.addEventListener("resize", () => queue("resize"));
    window.addEventListener("orientationchange", () => { record("rotate"); queue("layout"); });
    for (const type of ["focusin", "focusout"]) {
      document.addEventListener(type, e => {
        if (isEditableNode(e.target)) {
          record(type === "focusin" ? "focus" : "blur");
          queue("layout");
        }
      });
    }
    els.themeBtn?.addEventListener("click", () => record("theme"));
    themeMedia?.addEventListener?.("change", () => record("theme"));

    let press = null;
    let sending = false;
    let dismiss = 0;
    function cancel() {
      if (press) window.clearTimeout(press.timer);
      press = null;
    }
    function notify(text, duration) {
      window.clearTimeout(dismiss);
      feedback.textContent = text;
      feedback.hidden = false;
      if (duration) dismiss = window.setTimeout(() => { feedback.hidden = true; }, duration);
    }
    async function submit() {
      if (!press || sending || document.hidden) return;
      press = null;
      sending = true;
      try {
        record("submit");
        notify("正在提交顶栏诊断…");
        const res = await core.fetchWithTimeout(fetch, API_BASE + "/diagnostics/top-edge", {
          method: "POST", credentials: "same-origin", redirect: "error", referrerPolicy: "origin",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ build, samples }),
        }, 10000);
        if (!res.ok) throw new Error();
        const { id } = await res.json();
        if (!/^[a-f0-9]{8}$/.test(id)) throw new Error();
        notify("顶栏诊断已提交 · " + id, 8000);
      } catch {
        notify("顶栏诊断提交失败，请检查登录和网络后长按重试", 6000);
      } finally {
        sending = false;
      }
    }
    // Leave short presses, click propagation and keyboard focus untouched.
    document.addEventListener("pointerdown", cancel, true);
    mark.addEventListener("pointerdown", e => {
      if (!e.isTrusted || !e.isPrimary || e.button !== 0 || sending || document.hidden) return;
      record("press");
      press = { id: e.pointerId, x: e.clientX, y: e.clientY, timer: window.setTimeout(submit, 1200) };
    });
    document.addEventListener("pointermove", e => {
      if (press && e.pointerId === press.id && Math.hypot(e.clientX - press.x, e.clientY - press.y) > 10) cancel();
    }, { passive: true, capture: true });
    for (const type of ["pointerup", "pointercancel", "lostpointercapture"]) {
      document.addEventListener(type, cancel, true);
    }
    window.addEventListener("blur", cancel);
    function lifecycle(event) {
      cancel();
      window.clearTimeout(pending);
      pending = 0;
      record(event);
    }
    document.addEventListener("visibilitychange", () => lifecycle(document.hidden ? "hidden" : "visible"));
    window.addEventListener("pagehide", () => lifecycle("hide"));
    window.addEventListener("pageshow", e => lifecycle(e.persisted ? "restore" : "show"));
    // Keep a baseline even when the device is idle. No polling in background.
    window.setInterval(() => {
      if (!document.hidden) record("layout");
    }, 10000);
    record("load");
  }

  // A restored document can have identical viewport metrics. Give the fixed
  // edge a fresh layout without detaching it or moving any visible content.
  let edgeTimer = 0;
  let deeperEdge = false;
  function restoreTopEdge() {
    if (!core.isIOSDevice() || !core.isStandaloneApp()) return;
    window.clearTimeout(edgeTimer);
    if (document.hidden) return;
    edgeTimer = window.setTimeout(() => {
      if (document.hidden) return;
      syncViewportAndPin();
      if (themePref === "system") syncTheme();
      deeperEdge = !deeperEdge;
      document.documentElement.style.setProperty("--pwa-edge-depth", deeperEdge ? "13px" : "12px");
    }, 360);
  }

  function suspendViewport() {
    window.clearTimeout(viewportSettleTimer);
    window.clearTimeout(edgeTimer);
    if (viewportRaf) window.cancelAnimationFrame?.(viewportRaf);
    viewportRaf = 0;
    clearViewportTimers();
  }

  function clearViewportTimers() {
    for (const id of viewportTimers) window.clearTimeout(id);
    viewportTimers = [];
  }

  function isEditableNode(node) {
    if (!node || node === document.body) return false;
    const tag = node.tagName;
    return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || Boolean(node.isContentEditable);
  }

  function isEditableFocused() {
    return isEditableNode(document.activeElement);
  }

  function clearViewportVars(rootStyle) {
    rootStyle?.removeProperty?.("--sv-vh");
    rootStyle?.removeProperty?.("--sv-vw");
    rootStyle?.removeProperty?.("--sv-vt");
    rootStyle?.removeProperty?.("--sv-vl");
  }

  function resetViewportScroll() {
    const vv = window.visualViewport;
    if (typeof vv?.scale === "number" && vv.scale > 1.05) return;
    // Match mobile.js: only reset layout scroll when iOS is not panning the
    // visual viewport for the soft keyboard (offsetTop === 0); while offsetTop
    // is non-zero, .sv-shell tracks top: var(--sv-vt) directly.
    if ((vv?.offsetTop || 0) === 0 && (window.scrollY || window.scrollX)) {
      window.scrollTo?.(0, 0);
    }
  }

  let lastViewportState = null;

  function sameViewportState(a, b) {
    if (!a || !b) return false;
    return (
      a.idleFull === b.idleFull &&
      a.vt === b.vt &&
      a.vl === b.vl &&
      a.vw === b.vw &&
      a.vh === b.vh &&
      a.keyboardOpen === b.keyboardOpen &&
      a.viewportShort === b.viewportShort
    );
  }

  function syncViewport() {
    const rootStyle = document.documentElement?.style;
    const vv = window.visualViewport;
    if (!vv || !(vv.height > 0)) {
      const nextState = {
        idleFull: true,
        vt: "",
        vl: "",
        vw: "",
        vh: "",
        keyboardOpen: false,
        viewportShort: false,
      };
      resetViewportScroll();
      if (sameViewportState(lastViewportState, nextState)) return false;
      lastViewportState = nextState;
      if (els.body?.dataset) {
        delete els.body.dataset.keyboardOpen;
        delete els.body.dataset.viewportShort;
      }
      clearViewportVars(rootStyle);
      return true;
    }
    if (typeof vv.scale === "number" && vv.scale > 1.05) return false;
    const innerH = Number(window.innerHeight) || 0;
    const innerW = Number(window.innerWidth) || 0;
    const vvH = Number(vv.height) || 0;
    const vvW = Number(vv.width) || innerW;
    const offsetTop = Math.max(0, Number(vv.offsetTop) || 0);
    const offsetLeft = Math.max(0, Number(vv.offsetLeft) || 0);
    const editing = isEditableFocused();
    const fullCandidate = Math.max(innerH, vvH + offsetTop);

    if (vvW > 0 && Math.abs(vvW - viewportBaseWidth) > 2) {
      viewportBaseWidth = vvW;
      viewportBaseHeight = fullCandidate;
    } else if (!editing && offsetTop === 0 && innerH > 0 && Math.abs(innerH - vvH) <= 2) {
      viewportBaseHeight = fullCandidate;
    } else if (fullCandidate > viewportBaseHeight) {
      viewportBaseHeight = fullCandidate;
    }

    const shrunkFromInner = innerH > 0 && innerH - vvH > 100;
    const shrunkFromBase = core.prefersTouch() && editing && viewportBaseHeight > 0 && viewportBaseHeight - vvH > 100;
    const keyboardOpen = shrunkFromInner || shrunkFromBase || offsetTop > 40;
    const viewportShort = vvH > 0 && vvH <= 360;
    const idleFull = !keyboardOpen && offsetTop === 0 && offsetLeft === 0 && innerH > 0 && Math.abs(innerH - vvH) <= 2;

    const nextState = idleFull
      ? {
          idleFull: true,
          vt: "",
          vl: "",
          vw: "",
          vh: "",
          keyboardOpen,
          viewportShort,
        }
      : {
          idleFull: false,
          vt: `${Math.round(offsetTop)}px`,
          vl: `${Math.round(offsetLeft)}px`,
          vw: vvW > 0 ? `${Math.ceil(vvW)}px` : "",
          vh: `${Math.floor(vvH)}px`,
          keyboardOpen,
          viewportShort,
        };

    if (idleFull && (window.scrollY || window.scrollX)) {
      window.scrollTo?.(0, 0);
    }

    const prev = lastViewportState;
    if (sameViewportState(prev, nextState)) return false;

    if (els.body?.dataset) {
      if (!prev || prev.keyboardOpen !== nextState.keyboardOpen) {
        if (nextState.keyboardOpen) els.body.dataset.keyboardOpen = "true";
        else delete els.body.dataset.keyboardOpen;
      }
      if (!prev || prev.viewportShort !== nextState.viewportShort) {
        if (nextState.viewportShort) els.body.dataset.viewportShort = "true";
        else delete els.body.dataset.viewportShort;
      }
    }

    if (nextState.idleFull) {
      if (!prev || !prev.idleFull) clearViewportVars(rootStyle);
    } else {
      if (!prev || prev.vt !== nextState.vt) rootStyle?.setProperty?.("--sv-vt", nextState.vt);
      if (!prev || prev.vl !== nextState.vl) rootStyle?.setProperty?.("--sv-vl", nextState.vl);
      if (!prev || prev.vw !== nextState.vw) {
        if (nextState.vw) rootStyle?.setProperty?.("--sv-vw", nextState.vw);
        else rootStyle?.removeProperty?.("--sv-vw");
      }
      if (!prev || prev.vh !== nextState.vh) rootStyle?.setProperty?.("--sv-vh", nextState.vh);
    }

    lastViewportState = nextState;
    return true;
  }

  function syncViewportAndPin(forcePin = false) {
    const changed = syncViewport();
    if ((changed || forcePin) && !core.isReportEditorOpen?.(els.detailMessages)) maintainBottomPin();
  }

  function scheduleViewportRaf() {
    if (document.hidden) return;
    // The final visualViewport values can arrive after the last frame without
    // another event. Keep this trailing read independent of focus settle timers.
    if (ipadPwa) {
      window.clearTimeout(viewportSettleTimer);
      viewportSettleTimer = window.setTimeout(() => {
        viewportSettleTimer = 0;
        if (!document.hidden) syncViewportAndPin();
      }, 160);
    }
    if (viewportRaf) return;
    if (typeof window.requestAnimationFrame === "function") {
      viewportRaf = window.requestAnimationFrame(() => {
        viewportRaf = 0;
        if (!document.hidden) syncViewportAndPin(false);
      });
      return;
    }
    syncViewportAndPin(false);
  }

  function scheduleViewportSync(delays = [80, 240, 420], { forcePin = false } = {}) {
    syncViewportAndPin(forcePin);
    if (!viewportRaf && typeof window.requestAnimationFrame === "function") {
      viewportRaf = window.requestAnimationFrame(() => {
        viewportRaf = 0;
        syncViewportAndPin(forcePin);
      });
    }
    clearViewportTimers();
    if (!Array.isArray(delays) || !delays.length) return;
    for (const ms of delays) {
      viewportTimers.push(window.setTimeout(() => {
        if (!document.hidden) syncViewportAndPin(false);
      }, ms));
    }
  }

  function setMobileView(view) {
    resetSwipe();
    els.body.dataset.mobileView = view;
    if (view === "detail") {
      delete els.body.dataset.swipeBack;
      delete els.body.dataset.swipeCancelled;
      if (isNarrowScreen()) core.closeQuotaPopover?.(false);
    }
    saveView();
  }

  function summaryFingerprint(th) {
    if (!th) return "";
    return [
      th.msg_count ?? "",
      th.latest_msg_id || "",
      th.pending_count || 0,
      th.failed_count || 0,
      th.has_draft ? 1 : 0,
      th.summary || "",
    ].join("|");
  }

  function trimDetailEntry(id) {
    if (!id || id === selectedId) return;
    const entry = detailCache.get(id);
    const msgs = entry?.thread?.messages;
    if (!entry || !Array.isArray(msgs) || msgs.length <= DETAIL_TRIM_THRESHOLD) return;
    const trimmed = msgs.slice(-MSG_PAGE_SIZE);
    const msgTotal = Math.max(Number(entry.msgTotal) || 0, msgs.length);
    entry.thread = { ...entry.thread, messages: trimmed };
    entry.hasMore = true;
    entry.remaining = Math.max(0, msgTotal - trimmed.length);
    entry.nextBefore = trimmed[0]?.id || "";
    entry.msgTotal = msgTotal;
    entry.etag = "";
  }

  function rememberDetailEntry(id, entry) {
    if (detailCache.has(id)) detailCache.delete(id);
    while (detailCache.size >= DETAIL_CACHE_LIMIT) {
      let evict = "";
      for (const k of detailCache.keys()) {
        if (k !== selectedId) {
          evict = k;
          break;
        }
      }
      if (!evict) break;
      detailCache.delete(evict);
    }
    detailCache.set(id, entry);
  }

  const DETAIL_OVERLAY_FIELDS = [
    "working",
    "done",
    "pinned",
    "read_msg_id",
    "updated_at",
    "title",
    "runtime",
    "summary",
    "super",
    "super_explicit",
    "unread_count",
    "first_unread_id",
    "latest_msg_id",
    "pending_count",
    "failed_count",
    "has_draft",
    "msg_count",
    "total_msg_count",
  ];

  // Patches cached detail entries after /read, /reply, /retry, /pin, /done, or
  // thread creation WITHOUT collapsing 40-message pagination or wiping loaded pages.
  // Must be called AFTER apply*Result + withPending so summarySig matches threads[].
  function patchDetailFromMutation(data, fallbackId, { isNew = false, messagesMutated = false } = {}) {
    const th = data?.thread && typeof data.thread === "object" ? data.thread : null;
    const msg = data?.message && typeof data.message === "object" ? data.message : null;
    const id = th?.id || fallbackId;
    if (!id) return;

    const listTh = threads.find((t) => t.id === id) || th;

    if (isNew && th && Array.isArray(th.messages)) {
      const msgs = th.messages.slice();
      const nextThread = { ...th, messages: msgs };
      rememberDetailEntry(id, {
        thread: nextThread,
        hasMore: false,
        remaining: 0,
        nextBefore: "",
        msgTotal: Math.max(msgs.length, Number(data?.msg_total) || Number(th?.msg_count) || 0),
        firstUnreadId: core.firstUnreadId({ ...th, messages: msgs, has_more_messages: false }),
        latestMsgId: core.latestMessageId(th),
        etag: "",
        summarySig: summaryFingerprint(listTh),
        pendingCount: Math.max(
          Number(listTh?.pending_count) || 0,
          core.pendingReplyCount ? core.pendingReplyCount(nextThread) : 0
        ),
        loading: false,
        loadingMore: false,
        needsRefresh: false,
      });
      return;
    }

    const prev = detailCache.get(id);
    if (!prev || !prev.thread) return;

    const nextThread = { ...prev.thread };
    if (th) {
      for (const field of DETAIL_OVERLAY_FIELDS) {
        if (field in th && th[field] !== undefined) nextThread[field] = th[field];
      }
      if (!th.pinned) delete nextThread.pinned;
      if ("read_msg_id" in th && !th.read_msg_id) delete nextThread.read_msg_id;
      if (!th.super) delete nextThread.super;
      if (!th.super_explicit) delete nextThread.super_explicit;
    } else {
      if (typeof data?.read_msg_id === "string" && data.read_msg_id) nextThread.read_msg_id = data.read_msg_id;
      if (typeof data?.pinned === "boolean") {
        if (data.pinned) nextThread.pinned = true;
        else delete nextThread.pinned;
      }
      if (typeof data?.done === "boolean") nextThread.done = data.done;
    }

    let msgs = Array.isArray(prev.thread.messages) ? prev.thread.messages.slice() : [];
    let changedMessages = Boolean(messagesMutated);
    let msgTotal = Number(prev.msgTotal) || msgs.length;
    let latestMsgId = prev.latestMsgId || "";

    if (msg?.id) {
      const mIdx = msgs.findIndex((m) => m?.id === msg.id);
      if (mIdx >= 0) {
        msgs[mIdx] = { ...msg };
      } else {
        msgs.push({ ...msg });
      }
      changedMessages = true;
      latestMsgId = core.latestMessageId({ messages: msgs }) || msg.id || latestMsgId;
      const reportedTotal = Number(data?.msg_total) || Number(th?.msg_count) || 0;
      const grownTotal = mIdx < 0 ? (Number(prev.msgTotal) || msgs.length - 1) + 1 : 0;
      msgTotal = Math.max(Number(prev.msgTotal) || 0, reportedTotal, msgs.length, grownTotal);
    } else if (!prev.hasMore && Array.isArray(th?.messages) && th.messages.length <= MSG_PAGE_SIZE) {
      if (messagesMutated || th.messages.length !== msgs.length) {
        msgs = th.messages.slice();
        changedMessages = true;
        latestMsgId = core.latestMessageId(th) || latestMsgId;
        msgTotal = Math.max(Number(data?.msg_total) || Number(th?.msg_count) || 0, msgs.length);
      }
    }

    nextThread.messages = msgs;

    let firstUnreadId = prev.firstUnreadId || "";
    if (typeof th?.first_unread_id === "string") {
      firstUnreadId = th.first_unread_id;
    } else if (th?.unread_count === 0 || (nextThread.read_msg_id && latestMsgId && nextThread.read_msg_id === latestMsgId)) {
      firstUnreadId = "";
    } else if (!prev.hasMore) {
      firstUnreadId = core.firstUnreadId({ ...nextThread, messages: msgs, has_more_messages: false });
    }

    rememberDetailEntry(id, {
      ...prev,
      thread: nextThread,
      hasMore: Boolean(prev.hasMore),
      remaining: Number(prev.remaining) || 0,
      nextBefore: prev.nextBefore || "",
      msgTotal,
      firstUnreadId,
      latestMsgId: latestMsgId || (typeof th?.latest_msg_id === "string" ? th.latest_msg_id : ""),
      etag: changedMessages ? "" : (prev.etag || ""),
      summarySig: summaryFingerprint(listTh),
      pendingCount: Math.max(
        Number(listTh?.pending_count) || 0,
        core.pendingReplyCount ? core.pendingReplyCount(nextThread) : 0
      ),
      loading: false,
      loadingMore: Boolean(prev.loadingMore),
      needsRefresh: false,
    });
  }

  function invalidateListCache() {
    listEtag = "";
    listEtagUrl = "";
  }

  function findSelectedThread() {
    const listTh = threads.find((t) => t.id === selectedId) || null;
    if (!listTh) return null;
    if (!summaryMode || Array.isArray(listTh.messages)) return listTh;
    const cached = detailCache.get(listTh.id);
    if (!cached || !cached.thread) {
      return { ...listTh, _detailLoading: true };
    }
    let merged = {
      ...cached.thread,
      title: listTh.title,
      working: listTh.working,
      done: listTh.done,
      source: listTh.source,
      updated_at: listTh.updated_at,
      pinned: listTh.pinned,
      read_msg_id: listTh.read_msg_id,
      super: listTh.super,
      super_explicit: listTh.super_explicit,
      runtime: listTh.runtime,
      unread_count: listTh.unread_count,
      has_more_messages: Boolean(cached.hasMore),
      remaining_messages: Number(cached.remaining) || 0,
      next_before: cached.nextBefore || "",
      msg_total: Number(cached.msgTotal) || cached.thread.messages.length,
      first_unread_id: cached.firstUnreadId || "",
      latest_msg_id: cached.latestMsgId || listTh.latest_msg_id || "",
    };
    if (!merged.pinned) delete merged.pinned;
    if (!merged.read_msg_id) delete merged.read_msg_id;
    if (!merged.super) delete merged.super;
    if (!merged.super_explicit) delete merged.super_explicit;
    if (retryPending.size) {
      merged = core.overlayRetries([merged], retryPending.values())[0];
    }
    if (readPending.has(listTh.id)) {
      merged = core.overlayReads([merged], [[listTh.id, readPending.get(listTh.id)]])[0];
    }
    return merged;
  }

  // Server data with what this page has sent but not heard back about.
  function withPending(list) {
    const placed = core.overlayDone(core.overlayPins(list, pinPending), donePending);
    const out = core.overlayRetries(core.overlayReads(placed, readPending), retryPending.values());
    if (!superAssignPending.size) return out;
    return out.map((t) => {
      const pend = superAssignPending.get(t.id);
      if (!pend) return t;
      const next = { ...t };
      if (pend.super) next.super = pend.super;
      else delete next.super;
      if (pend.explicit) next.super_explicit = true;
      else delete next.super_explicit;
      return next;
    });
  }

  // The server's counts, adjusted for in-flight Done toggles so paginated lists
  // keep accurate totals without flicking back while a toggle is out.
  function pendingCounts(fromServer) {
    if (!summaryMode) return core.computeCounts(threads);
    const base = { ...(fromServer || serverCounts) };
    if (base.total === undefined) base.total = threads.length;
    if (base.active === undefined) base.active = Math.max(0, (Number(base.total) || 0) - (Number(base.done) || 0));
    if (!donePending.size) return base;
    let doneDelta = 0;
    for (const [id, wantDone] of donePending) {
      const orig = serverDoneById.get(id);
      if (typeof orig === "boolean" && orig !== wantDone) {
        doneDelta += wantDone ? 1 : -1;
      }
    }
    base.done = Math.max(0, (Number(base.done) || 0) + doneDelta);
    base.active = Math.max(0, (Number(base.active) || 0) - doneDelta);
    base.unread = core.computeCounts(threads).unread;
    return base;
  }

  function saveCurrentDraft(immediate = false) {
    if (!selectedId) return;
    const val = els.replyInput.value;
    if (val) draftsByThread[selectedId] = val;
    else delete draftsByThread[selectedId];
    persistDrafts(immediate);
  }

  function loadDraftForSelected() {
    const nextVal = selectedId ? draftsByThread[selectedId] || "" : "";
    if (els.replyInput.value !== nextVal) els.replyInput.value = nextVal;
    if (replyTray.key() !== (selectedId || "")) replyTray.setKey(selectedId || "");
    syncComposerState();
  }

  function hasAnyUnsavedEdits() {
    return Boolean(core.hasUnsavedReportEdits?.(els.detailMessages) || fileBrowser?.hasUnsavedEdits?.());
  }

  function confirmDiscardAllEdits() {
    if (!core.confirmDiscardReportEdits?.(els.detailMessages)) return false;
    if (fileBrowser && !fileBrowser.confirmDiscardEdits()) return false;
    return true;
  }

  // The reader picked this thread: it opens at the newest message and is marked read at once.
  function selectThread(id, openDetailOnMobile = false) {
    const prevSelectedId = selectedId;
    const switching = prevSelectedId !== id;
    if (switching && !composing && !confirmDiscardAllEdits()) return;
    if (switching && core.isImageViewerOpen?.()) core.closeImageViewer?.({ immediate: true });
    resetSwipe();
    cancelActiveCardSwipe();
    closeOpenCardSwipe();
    closeCardContextMenu();
    leaveCompose();
    const reopened = selectedId === id && isNarrowScreen() && openDetailOnMobile && els.body.dataset.mobileView !== "detail";
    if (switching) {
      saveCurrentDraft(true);
      selectedId = id;
      trimDetailEntry(prevSelectedId);
      keepId = "";
      resetDetailSigs();
      loadDraftForSelected();
      setFeedback("");
    }
    engagedId = id;
    if (openDetailOnMobile) setMobileView("detail");
    else saveView();
    const cur = findSelectedThread();
    const needsDetail = Boolean(summaryMode && cur?._detailLoading);
    // A phone opening the same thread again: the line moves to what is new now.
    if (reopened && !needsDetail) noteUnreadFrom(cur);
    if (switching || reopened) {
      clearSmoothScroll();
      setPinned(true);
    }
    renderList(true);
    renderDetail(true);
    if (needsDetail) {
      pendingReadOnLoadId = id;
      void fetchThreadDetail(id, { force: true });
    } else {
      pendingReadOnLoadId = "";
      considerRead(true);
      if (summaryMode) void maybeRefreshSelectedDetail(false);
    }
    syncScrollBottomButton();
  }

  // The page title counts threads with unread messages.
  function updateTitle() {
    const unread = Number(counts.unread) || 0;
    document.title = unread > 0 ? `(${unread > 99 ? "99+" : unread}) ${BOARD_TITLE}` : BOARD_TITLE;
  }

  function syncSearchChrome() {
    const hasQuery = Boolean(searchQuery.trim());
    if (els.threadSearchClear) els.threadSearchClear.hidden = !hasQuery;
    if (els.threadSearchKbd) els.threadSearchKbd.hidden = hasQuery;
  }

  function clearSearch(refocus = false) {
    searchQuery = "";
    if (els.threadSearch) els.threadSearch.value = "";
    syncSearchChrome();
    if (doneLimit !== DONE_PAGE_SIZE) {
      doneLimit = DONE_PAGE_SIZE;
      invalidateListCache();
    }
    renderList(true);
    if (refocus) els.threadSearch?.focus?.({ preventScroll: true });
  }

  function currentVisibleThreads() {
    const trimmed = searchQuery.trim();
    const base = trimmed && core.filterThreadsByQuery ? core.filterThreadsByQuery(threads, trimmed) : threads;
    return core.visibleThreads(base, activeFilter, Boolean(trimmed), trimmed ? "" : keepId, heldDone);
  }

  function scrollSelectedCardIntoView() {
    if (!selectedId || !els.threadList) return;
    const card = Array.from(els.threadList.children || []).find((c) => c.dataset?.id === selectedId);
    card?.scrollIntoView?.({ block: "nearest" });
  }

  // The board lets go of Done threads it kept in Done · 未读 after they
  // were read; the open one stays until another is opened.
  function releaseHeld() {
    const keep = heldDone.has(selectedId) ? selectedId : "";
    heldDone.clear();
    if (keep) heldDone.add(keep);
  }

  function renderList(force = false) {
    if (cardCtxMenu && !cardCtxMenu.hidden) {
      const th = threads.find((t) => t.id === cardCtxTargetId);
      if (th) updateCardContextDone(cardCtxMenu, th);
      else closeCardContextMenu();
    }
    if (cardSwipe?.state === "locked") {
      deferredListRender = true;
      if (force) deferredListRenderForce = true;
      return;
    }
    counts.unread = core.computeCounts(threads).unread;
    core.syncSegments(segments, activeFilter, counts, core.unreadByFilter(threads));
    updateTitle();
    syncSearchChrome();
    const shownId = composing ? "" : selectedId;
    const trimmedQuery = searchQuery.trim();
    const listExtra = {
      activeFilter,
      doneExpanded,
      selectedId: shownId,
      keepId,
      held: [...heldDone].sort(),
      searchQuery: trimmedQuery,
      doneTotal: summaryMode ? doneMeta.total : undefined,
      doneHasMore: summaryMode && doneMeta.hasMore,
      doneRemaining: summaryMode ? doneMeta.remaining : 0,
      doneLoading: doneMeta.loading,
    };
    let sig = "";
    if (!force) {
      sig = core.listSignature(threads, listExtra);
      if (sig === lastListSig) {
        core.refreshListTimes?.(els.threadList, threads);
        syncOpenCardSwipe();
        return;
      }
    }
    const view = core.renderThreadList(els.threadList, threads, {
      filter: activeFilter,
      doneExpanded,
      selectedId: shownId,
      keepId,
      held: heldDone,
      searchQuery: trimmedQuery,
      shortcutPrefix: SHORTCUT_PREFIX,
      doneTotal: summaryMode ? doneMeta.total : undefined,
      doneHasMore: summaryMode && doneMeta.hasMore,
      doneRemaining: doneMeta.remaining,
      doneLoading: doneMeta.loading,
      emptyText: "看板为空，点右上角「新建」把事情交给 Super",
      onSelect: (id) => selectThread(id, true),
      onToggleCardPin: (id) => {
        closeOpenCardSwipe();
        void togglePinById(id);
      },
      onToggleCardDone: (id) => {
        closeOpenCardSwipe();
        void toggleDoneById(id, { keepInList: false });
      },
      onCloseCardSwipe: () => closeOpenCardSwipe(),
      onClearSearch: () => clearSearch(true),
      onSwitchFilter: (targetFilter) => {
        closeOpenCardSwipe();
        activeFilter = FILTERS.includes(targetFilter) ? targetFilter : "active";
        keepId = "";
        releaseHeld();
        saveView();
        renderList(true);
      },
      onToggleDone: () => {
        closeOpenCardSwipe();
        doneExpanded = !doneExpanded;
        releaseHeld();
        renderList(true);
      },
      onLoadMoreDone: () => void loadMoreDone(),
    });
    let heldChanged = false;
    for (const th of view?.fresh || []) {
      if (!heldDone.has(th.id)) {
        heldDone.add(th.id);
        heldChanged = true;
      }
    }
    syncOpenCardSwipe();
    lastListSig = (!sig || heldChanged)
      ? core.listSignature(threads, heldChanged ? { ...listExtra, held: [...heldDone].sort() } : listExtra)
      : sig;
  }

  // Marks the open thread read when the reader is in front of it: at once
  // when they just opened it (immediate), else once the end of its stream
  // has been on screen for READ_DWELL_MS. Never for a thread the board picked
  // by itself, never while the page is hidden or, on a desk, while the window
  // has no focus: what came in meanwhile waits for the reader. fresh: called
  // with a poll's answer.
  function considerRead(immediate = false, fresh = false) {
    const th = findSelectedThread();
    if (!th || th._detailLoading || !threadInView()) {
      missed = true;
      cancelReadTimer();
      return;
    }
    const first = core.firstUnreadId(th);
    // Back in front of a thread that got news meanwhile: the line moves to
    // the first of it while staying anchored where the reader was.
    if (missed && first && !(unreadFrom.threadId === th.id && unreadFrom.msgId === first)) {
      const atEnd = pinnedToBottom || core.isNearBottom(els.detailScroll);
      noteUnreadFrom(th);
      renderDetail();
      if (atEnd) pinScrollToBottom();
    }
    const hasUnread = core.unreadCount(th) > 0;
    // Until a poll answers, the news may still be on its way.
    if (first || hasUnread || fresh) missed = false;
    if (th.id !== engagedId || (!first && !hasUnread)) {
      cancelReadTimer();
      return;
    }
    if (immediate) {
      cancelReadTimer();
      void markRead(th);
      return;
    }
    // Scrolled up, reading older messages: what came in below is not seen yet.
    if (!core.isNearBottom(els.detailScroll)) {
      cancelReadTimer();
      return;
    }
    // Already counting for this thread: a poll does not restart the clock.
    if (readTimer && readTimerFor === th.id) return;
    cancelReadTimer();
    const nowMs = Date.now();
    pruneReadRetryAt(nowMs);
    if (nowMs < (readRetryAt.get(th.id) || 0)) return;
    readTimerFor = th.id;
    readTimer = window.setTimeout(() => {
      readTimer = 0;
      readTimerFor = "";
      const now = findSelectedThread();
      if (now && now.id === engagedId && threadInView() && core.isNearBottom(els.detailScroll) && core.unreadCount(now)) void markRead(now);
    }, READ_DWELL_MS);
  }

  function pruneReadRetryAt(now = Date.now()) {
    if (!readRetryAt.size) return;
    for (const [id, until] of readRetryAt) {
      if (!(until > now)) readRetryAt.delete(id);
    }
  }

  function cancelReadTimer() {
    window.clearTimeout(readTimer);
    readTimer = 0;
    readTimerFor = "";
  }

  function threadInView() {
    if (composing || !selectedId || document.hidden) return false;
    if (isNarrowScreen() && els.body.dataset.mobileView !== "detail") return false;
    if (core.prefersTouch()) return true;
    try {
      return typeof document.hasFocus === "function" ? document.hasFocus() : true;
    } catch {
      return true;
    }
  }

  function noteUnreadFrom(th) {
    unreadFrom = { threadId: th?.id || "", msgId: th ? core.firstUnreadId(th) : "" };
  }

  // Optimistic like a pin: the badge goes at once; polls in flight are
  // dropped (mutationSeq), polls during the request keep the mark
  // (readPending), and a refusal puts the old mark back.
  async function markRead(th) {
    const id = th.id;
    const msgId = core.latestMessageId(th);
    if (!msgId || readPending.get(id) === msgId) return;
    const before = th.read_msg_id;
    const beforeUnread = th.unread_count;
    const beforeFirstUnread = th.first_unread_id;
    readPending.set(id, msgId);
    mutationSeq += 1;
    threads = core.withReadMark(threads, id, msgId);
    renderList();
    renderDetail();
    let ok = false;
    try {
      const resp = await fetch(`${THREADS_API}/${encodeURIComponent(id)}/read`, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ message_id: msgId }),
      });
      if (resp.status === 401) {
        readPending.delete(id);
        loginRedirect();
        return;
      }
      if (resp.ok) {
        const data = await resp.json();
        if (readPending.get(id) === msgId) readPending.delete(id);
        mutationSeq += 1;
        invalidateListCache();
        ({ threads, counts } = core.applyReadResult(threads, id, data));
        if (data?.counts) serverCounts = { ...data.counts };
        threads = withPending(threads);
        counts = pendingCounts(counts);
        if (summaryMode) patchDetailFromMutation(data, id);
        readRetryAt.delete(id);
        ok = true;
      }
    } catch {
      // Network: handled below like a refusal.
    }
    if (!ok) {
      if (readPending.get(id) === msgId) {
        readPending.delete(id);
        threads = threads.map((t) => {
          if (t.id !== id || t.read_msg_id !== msgId) return t;
          const next = { ...t };
          if (before) next.read_msg_id = before;
          else delete next.read_msg_id;
          if (typeof beforeUnread === "number") next.unread_count = beforeUnread;
          if (typeof beforeFirstUnread === "string") next.first_unread_id = beforeFirstUnread;
          return next;
        });
      }
      mutationSeq += 1;
      const nowMs = Date.now();
      pruneReadRetryAt(nowMs);
      readRetryAt.set(id, nowMs + READ_RETRY_MS);
    }
    renderList();
    renderDetail();
  }

  function detailHeaderSignature(th) {
    if (!th) return "";
    return [
      th.id || "",
      th.title || "",
      core.isWorking(th) ? 1 : 0,
      core.isDone(th) ? 1 : 0,
      th.source || "",
      th.super || "",
      th.super_explicit ? 1 : 0,
      superAssignPending.has(th.id) ? 1 : 0,
      typeof core.superDirectorySignature === "function" ? core.superDirectorySignature() : "",
      th.runtime ? JSON.stringify(th.runtime) : "",
    ].join("|");
  }

  function renderDetailSuper(th) {
    const wrap = els.detailSuperWrap;
    const sel = els.detailSuperSelect;
    if (!wrap || !sel) return;
    const dir = typeof core.getSuperDirectory === "function" ? core.getSuperDirectory() : { profiles: [], defaultSuper: "", multi: false };
    const info = typeof core.resolveThreadSuperInfo === "function" ? core.resolveThreadSuperInfo(th) : null;
    if (!dir.multi && !info) {
      wrap.hidden = true;
      sel.textContent = "";
      return;
    }
    wrap.hidden = false;
    wrap.dataset.kind = info?.kind || "";
    if (info?.isolated) wrap.dataset.isolated = "true";
    else delete wrap.dataset.isolated;
    if (info?.explicit) wrap.dataset.explicit = "true";
    else delete wrap.dataset.explicit;

    const kindShort = (k) => ({ agy: "AGY", claude: "Claude", codex: "Codex" }[k] || k || "");
    const opts = [];
    if (dir.multi) {
      const defProf = dir.profiles.find((p) => p.name === dir.defaultSuper);
      const defLabel = defProf && defProf.kind
        ? `默认 (${defProf.name} · ${kindShort(defProf.kind)})`
        : `默认 (${dir.defaultSuper || "super"})`;
      opts.push({ value: "", label: defLabel });
      for (const p of dir.profiles) {
        const kl = kindShort(p.kind);
        opts.push({
          value: p.name,
          label: `${p.name}${kl ? ` · ${kl}` : ""}`,
        });
      }
      if (info?.name && !dir.profiles.some((p) => p.name === info.name)) {
        opts.push({ value: info.name, label: info.name });
      }
      sel.disabled = superAssignPending.has(th.id);
    } else {
      opts.push({ value: info?.name || "", label: info?.label || "" });
      sel.disabled = true;
    }

    const wantedValue = info?.explicit ? info.name : "";
    const optSig = opts.map((o) => `${o.value}=${o.label}`).join("\n");
    if (sel.dataset.optsSig !== optSig) {
      sel.dataset.optsSig = optSig;
      sel.textContent = "";
      for (const o of opts) {
        const opt = document.createElement("option");
        opt.value = o.value;
        opt.textContent = o.label;
        sel.appendChild(opt);
      }
    }
    if (sel.value !== wantedValue) sel.value = wantedValue;
    sel.dataset.threadId = th.id;
    sel.title = info?.title || "切换归属 Super";
  }

  async function assignSuperById(targetId, rawSuper) {
    const th = threads.find((t) => t.id === targetId);
    if (!th || superAssignPending.has(th.id)) return;
    const id = th.id;
    const target = String(rawSuper ?? "").trim();
    const prevSuper = th.super || "";
    const prevExplicit = Boolean(th.super_explicit);
    const dir = typeof core.getSuperDirectory === "function" ? core.getSuperDirectory() : { defaultSuper: "" };
    const optimisticSuper = target || dir.defaultSuper || prevSuper;
    const optimisticExplicit = Boolean(target);

    superAssignPending.set(id, { super: optimisticSuper, explicit: optimisticExplicit });
    mutationSeq += 1;
    threads = threads.map((t) => (t.id === id ? { ...t, super: optimisticSuper, super_explicit: optimisticExplicit } : t));
    renderList();
    renderDetail(true);

    let failure = "";
    try {
      const resp = await fetch(`${THREADS_API}/${encodeURIComponent(id)}/super`, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ super: target }),
      });
      if (resp.status === 401) {
        superAssignPending.delete(id);
        loginRedirect();
        return;
      }
      if (!resp.ok) {
        failure = (await resp.text().catch(() => "")).trim() || `服务器返回 ${resp.status}`;
        throw new Error(failure);
      }
      const data = await resp.json();
      superAssignPending.delete(id);
      mutationSeq += 1;
      invalidateListCache();
      const updated = data?.thread && typeof data.thread === "object" ? data.thread : null;
      threads = threads.map((t) => {
        if (t.id !== id) return t;
        const next = updated ? { ...t, ...updated } : { ...t, super: data?.super || "", super_explicit: Boolean(data?.super_explicit) };
        if (!next.super) delete next.super;
        if (!next.super_explicit) delete next.super_explicit;
        return next;
      });
      if (summaryMode) patchDetailFromMutation(data, id);
      const label = data?.super ? (data.super_explicit ? `已固定交给 ${data.super}` : `已恢复默认 (${data.super})`) : "已更新 Super 归属";
      setFeedback(label, "ok", 2200);
    } catch {
      superAssignPending.delete(id);
      mutationSeq += 1;
      threads = threads.map((t) => {
        if (t.id !== id) return t;
        const next = { ...t };
        if (prevSuper) next.super = prevSuper;
        else delete next.super;
        if (prevExplicit) next.super_explicit = true;
        else delete next.super_explicit;
        return next;
      });
      setFeedback(`切换 Super 失败：${failure || "网络异常"}，已恢复`, "error", 3200);
    }
    renderList();
    renderDetail(true);
  }

  els.detailSuperSelect?.addEventListener("change", () => {
    const id = els.detailSuperSelect.dataset.threadId || selectedId;
    if (!id) return;
    void assignSuperById(id, els.detailSuperSelect.value);
  });

  function detailStreamSignature(th, lineAt, loadingMore, dayKeyStr) {
    if (!th) return "";
    const loadingDetail = Boolean(th._detailLoading);
    const msgs = Array.isArray(th.messages) ? th.messages : [];
    const firstId = msgs.length ? (msgs[0]?.id || "") : "";
    const lastId = msgs.length ? (msgs[msgs.length - 1]?.id || "") : "";
    let deliverySig = "";
    if (!loadingDetail) {
      if (msgs.length) {
        let h = 0x811c9dc5;
        for (let i = 0; i < msgs.length; i += 1) {
          const fp = core.fastMessageFingerprint
            ? core.fastMessageFingerprint(msgs[i])
            : `${msgs[i]?.id || ""}:${msgs[i]?.delivered ?? ""}:${msgs[i]?.delivery_error || ""}:${msgs[i]?.retried_at || ""}`;
          for (let j = 0; j < fp.length; j += 1) {
            h ^= fp.charCodeAt(j);
            h = Math.imul(h, 0x01000193) >>> 0;
          }
          h ^= 10;
          h = Math.imul(h, 0x01000193) >>> 0;
        }
        deliverySig = h.toString(36);
      } else if (th.summary) {
        deliverySig = `s:${String(th.summary).length}:${String(th.summary)}`;
      }
    }
    return [
      th.id || "",
      loadingDetail ? 1 : 0,
      lineAt || "",
      th.has_more_messages ? 1 : 0,
      Number(th.remaining_messages) || 0,
      loadingMore ? 1 : 0,
      dayKeyStr || "",
      th.source || "",
      msgs.length,
      firstId,
      lastId,
      deliverySig,
    ].join("|");
  }

  function showWorkers(open) {
    if (!els.detailWorkers) return;
    els.detailWorkers.hidden = !open;
    if (!open) els.detailWorkers.scrollTop = 0;
    else core.refreshProgressTimes(els.workerRows);
    els.workerToggle.setAttribute("aria-expanded", String(open));
  }

  els.workerToggle?.addEventListener("click", () => showWorkers(els.detailWorkers.hidden));
  function dismissWorkers(event) {
    if (els.detailWorkers && !els.detailWorkers.hidden && !els.workerMenu?.contains(event.target)) showWorkers(false);
  }
  document.addEventListener("pointerdown", dismissWorkers, true);
  document.addEventListener("focusin", dismissWorkers);

  function renderWorkerMenu(th) {
    const menu = els.workerMenu;
    if (!menu) return;
    const stats = core.workerSummary(th.runtime);
    if (!stats || menu.dataset.thread !== th.id) showWorkers(false);
    menu.dataset.thread = th.id;
    menu.hidden = !stats;
    core.renderWorkers(els.workerRows, th.runtime);
    els.workerCount.textContent = stats?.count || "";
    els.workerCount.hidden = !stats?.count;
    els.workerSummary.textContent = stats?.label || "";
    if (!stats) {
      els.workerToggle.removeAttribute("title");
      els.workerToggle.removeAttribute("aria-label");
      delete els.workerToggle.dataset.state;
      return;
    }
    els.workerToggle.dataset.state = stats.state;
    els.workerToggle.title = "Worker · " + stats.label;
    els.workerToggle.setAttribute("aria-label", els.workerToggle.title);
  }

  function renderDetail(force = false) {
    // The composer owns the pane; the thread view catches up when it closes.
    if (composing) return;
    const th = findSelectedThread();
    if (!th) {
      els.detailEmpty.hidden = false;
      showWorkers(false);
      els.detailView.hidden = true;
      renderedThreadId = "";
      renderedCount = 0;
      resetDetailSigs();
      fileBrowser?.setThread(null);
      clearSmoothScroll();
      syncScrollBottomButton();
      return;
    }
    fileBrowser?.setThread(th);
    const loadingDetail = Boolean(th._detailLoading);
    const switching = !loadingDetail && renderedThreadId !== th.id;
    // A thread coming into the pane keeps the 新消息 line where its unread
    // messages began.
    if (switching) {
      noteUnreadFrom(th);
    }
    const lineAt = unreadFrom.threadId === th.id ? unreadFrom.msgId : "";
    const loadingMore = Boolean(detailCache.get(th.id)?.loadingMore);
    const day = core.dayKey ? core.dayKey(Date.now()) : "";
    const headerSig = detailHeaderSignature(th);
    const streamSig = detailStreamSignature(th, lineAt, loadingMore, day);
    const wasDetailHidden = Boolean(els.detailView.hidden);
    const needHeader = force || headerSig !== lastDetailHeaderSig || wasDetailHidden;
    const needStream = force || streamSig !== lastDetailStreamSig;
    if (!needHeader && !needStream) return;

    if (els.detailEmpty.hidden !== true) els.detailEmpty.hidden = true;
    if (els.detailView.hidden !== false) els.detailView.hidden = false;

    if (needHeader) {
      lastDetailHeaderSig = headerSig;
      if (wasDetailHidden) syncComposerState();
      els.detailTitle.textContent = th.title;
      els.detailTitle.title = th.title;
      // 进行中 while Super or a pane is on it, else Done when filed there;
      // nothing for the rest.
      const state = core.isWorking(th) ? "working" : core.isDone(th) ? "done" : "";
      els.detailStatus.dataset.state = state;
      els.detailStatus.hidden = !state;
      els.detailStatus.querySelector(".sv-status-label").textContent = state ? core.FILTER_LABELS[state] : "";
      core.renderRuntimeTags(els.detailRuntime, th.runtime);
      renderDetailSuper(th);
      renderWorkerMenu(th);
      if (els.detailId.dataset.id !== th.id) {
        els.detailId.dataset.id = th.id;
        els.detailId.textContent = th.id;
        els.detailId.classList.remove("is-done");
      }
      els.detailId.title = th.source ? `复制 Thread ID · 来源：${th.source}` : "复制 Thread ID";
    }

    if (!needStream) return;
    lastDetailStreamSig = streamSig;

    const scroller = els.detailScroll;
    const nearBottom = core.isNearBottom(scroller);
    const prevTop = scroller.scrollTop;

    streamCtx.unreadFrom = lineAt;
    streamCtx.hasMoreMessages = Boolean(th.has_more_messages);
    streamCtx.remainingMessages = Number(th.remaining_messages) || 0;
    streamCtx.loadingMore = loadingMore;
    streamCtx.onLoadMore = () => void loadEarlierMessages(th.id);
    const count = core.renderStream(els.detailMessages, th, streamCtx);
    if (loadingDetail) {
      renderedThreadId = "";
      renderedCount = 0;
      return;
    }
    const grew = count > renderedCount;
    renderedThreadId = th.id;
    renderedCount = count;

    if (suppressAutoScrollOnce) {
      suppressAutoScrollOnce = false;
      syncScrollBottomButton();
      return;
    }

    if (switching) {
      pinScrollToBottom();
    } else if (pinnedToBottom || (grew && nearBottom)) {
      pinScrollToBottom();
    } else {
      if (Math.abs((Number(scroller.scrollTop) || 0) - prevTop) > 1) {
        scroller.scrollTop = prevTop;
      }
      syncScrollTracker(scroller);
      syncScrollBottomButton();
    }
  }

  // Optimistic: the card moves and the toggle flips at once. A poll already
  // in flight is dropped (mutationSeq), polls answered while the request is
  // out keep the new flag (pinPending), and a failure puts the old one back.
  async function togglePinById(targetId) {
    const th = threads.find((t) => t.id === targetId);
    if (!th || pinPending.has(th.id)) return;
    const id = th.id;
    const want = !core.isPinned(th);
    const action = want ? "置顶" : "取消置顶";
    pinPending.set(id, want);
    mutationSeq += 1;
    threads = core.withPinned(threads, id, want);
    renderList();
    renderDetail();
    let failure = "";
    try {
      const resp = await fetch(`${THREADS_API}/${encodeURIComponent(id)}/pin`, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ pinned: want }),
      });
      if (resp.status === 401) {
        pinPending.delete(id);
        loginRedirect();
        return;
      }
      if (!resp.ok) {
        failure = (await resp.text().catch(() => "")).trim() || `服务器返回 ${resp.status}`;
        throw new Error(failure);
      }
      const data = await resp.json();
      pinPending.delete(id);
      // Polls sent before the write landed carry the old flag.
      mutationSeq += 1;
      invalidateListCache();
      ({ threads, counts } = core.applyPinResult(threads, id, data));
      if (data?.counts) serverCounts = { ...data.counts };
      threads = withPending(threads);
      counts = pendingCounts(counts);
      if (summaryMode) patchDetailFromMutation(data, id);
    } catch {
      pinPending.delete(id);
      mutationSeq += 1;
      threads = core.withPinned(threads, id, !want);
      setFeedback(`${action}失败：${failure || "网络异常"}，已恢复`, "error", 3200);
    }
    // By signature: a confirmed pin usually changes nothing on screen.
    renderList();
    renderDetail();
  }

  // Optimistic like a pin, and the counts (segments, title) move with it.
  // Done is the user's own archive: nothing is delivered and Super never
  // sees it.
  async function toggleDoneById(targetId, { keepInList = false } = {}) {
    const th = threads.find((t) => t.id === targetId);
    if (!th || donePending.has(th.id) || !core.canToggleDone(th)) return;
    const id = th.id;
    const before = core.isDone(th);
    const want = !before;
    const failed = want ? "标为 Done 失败" : "重新打开失败";
    donePending.set(id, want);
    mutationSeq += 1;
    threads = core.withDone(threads, id, want);
    counts = pendingCounts(serverCounts);
    if (keepInList) keepId = id;
    else if (keepId === id) keepId = "";
    renderList();
    renderDetail();
    let failure = "";
    try {
      const resp = await fetch(`${THREADS_API}/${encodeURIComponent(id)}/done`, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ done: want }),
      });
      if (resp.status === 401) {
        donePending.delete(id);
        loginRedirect();
        return;
      }
      if (!resp.ok) {
        failure = (await resp.text().catch(() => "")).trim() || `服务器返回 ${resp.status}`;
        throw new Error(failure);
      }
      const data = await resp.json();
      donePending.delete(id);
      serverDoneById.set(id, want);
      mutationSeq += 1;
      invalidateListCache();
      ({ threads, counts } = core.applyDoneResult(threads, id, data));
      if (data?.counts) serverCounts = { ...data.counts };
      threads = withPending(threads);
      counts = pendingCounts(counts);
      if (summaryMode) patchDetailFromMutation(data, id);
      setFeedback(want ? "已标为 Done，空闲工作窗口将自动关闭" : "已重新打开", "ok", 2400);
    } catch {
      donePending.delete(id);
      mutationSeq += 1;
      threads = core.withDone(threads, id, before);
      counts = pendingCounts(serverCounts);
      setFeedback(`${failed}：${failure || "网络异常"}，已恢复`, "error", 3200);
    }
    renderList();
    renderDetail();
  }

  // 未送达 · 点此重试: the message shows 投递中 at once; a refusal puts the
  // failure back and says why. A 409 means it is already on its way again
  // (retried from another page), so it stays 投递中.
  async function retryDelivery(threadId, msgId) {
    const key = `${threadId}\n${msgId}`;
    if (!threadId || !msgId || retryPending.has(key)) return;
    const before = threads;
    retryPending.set(key, [threadId, msgId]);
    mutationSeq += 1;
    threads = core.withRetrying(threads, threadId, msgId);
    lastDetailStreamSig = "";
    renderList();
    renderDetail();
    let failure = "";
    let underway = false;
    try {
      const resp = await fetch(`${THREADS_API}/${encodeURIComponent(threadId)}/retry`, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ message_id: msgId }),
      });
      if (resp.status === 401) {
        retryPending.delete(key);
        loginRedirect();
        return;
      }
      if (!resp.ok) {
        underway = resp.status === 409;
        failure = (await resp.text().catch(() => "")).trim() || `服务器返回 ${resp.status}`;
        throw new Error(failure);
      }
      const data = await resp.json();
      retryPending.delete(key);
      mutationSeq += 1;
      invalidateListCache();
      ({ threads, counts } = core.applyRetryResult(threads, threadId, data));
      if (data?.counts) serverCounts = { ...data.counts };
      if (data?.thread) serverDoneById.set(threadId, Boolean(data.thread.done));
      threads = withPending(threads);
      counts = pendingCounts(counts);
      if (summaryMode) patchDetailFromMutation(data, threadId, { messagesMutated: true });
      reschedulePollIfFaster();
      setFeedback(data?.retried === false ? "这条已经送达 Super" : "已重新投递给 Super", "ok", 2400);
    } catch {
      retryPending.delete(key);
      mutationSeq += 1;
      if (underway) {
        setFeedback("这条消息已经在重新投递了", "ok", 2400);
      } else {
        // Put the failure back on that message only; anything else the page
        // learned meanwhile stays.
        const oldTh = before.find((t) => t.id === threadId);
        const old = oldTh?.messages?.find((m) => m?.id === msgId);
        threads = threads.map((t) => {
          if (t.id !== threadId) return t;
          if (Array.isArray(t.messages) && old) {
            return { ...t, messages: t.messages.map((m) => (m?.id === msgId && core.deliveryState(m) === "queued" ? { ...m, delivery_error: old.delivery_error } : m)) };
          }
          if (!Array.isArray(t.messages) && oldTh) {
            return { ...t, failed_count: oldTh.failed_count, pending_count: oldTh.pending_count };
          }
          return t;
        });
        setFeedback(`重试失败：${failure || "网络异常"}`, "error", 3200);
      }
    }
    lastDetailStreamSig = "";
    renderList();
    renderDetail();
  }

  function threadsListURL(extraIncludeId = "") {
    const params = ["quota=0"];
    if (doneLimit !== DONE_PAGE_SIZE) params.push(`done_limit=${doneLimit}`);
    const includeId = extraIncludeId || (summaryMode && selectedId && !threads.some((t) => t.id === selectedId) ? selectedId : "");
    if (includeId) params.push(`include=${encodeURIComponent(includeId)}`);
    return `${THREADS_API}?${params.join("&")}`;
  }

  async function fetchThreadDetail(id, { force = false, reloadLimit = 0 } = {}) {
    if (!summaryMode || !id) return;
    const prev = detailCache.get(id);
    if (prev?.loading) {
      if (!force) {
        prev.needsRefresh = true;
        return;
      }
      const existingCtrl = detailControllers.get(id);
      if (existingCtrl) {
        existingCtrl.abort();
        detailControllers.delete(id);
      }
    }
    const listTh = threads.find((t) => t.id === id) || null;
    const targetSig = summaryFingerprint(listTh);
    const useIncremental = Boolean(
      !force &&
      prev?.thread &&
      prev.latestMsgId &&
      !(Number(listTh?.pending_count) > 0) &&
      !(Number(prev.pendingCount) > 0)
    );
    const entry = prev
      ? { ...prev, loading: true, needsRefresh: false }
      : { thread: null, hasMore: false, remaining: 0, nextBefore: "", msgTotal: 0, firstUnreadId: "", latestMsgId: "", etag: "", summarySig: "", pendingCount: 0, loading: true, loadingMore: false, needsRefresh: false };
    rememberDetailEntry(id, entry);
    if (selectedId === id && !entry.thread) renderDetail(true);

    const seq = mutationSeq;
    const gen = (detailGenById.get(id) || 0) + 1;
    detailGenById.set(id, gen);
    const controller = createAbortController();
    if (controller) detailControllers.set(id, controller);
    const url = useIncremental
      ? `${THREADS_API}/${encodeURIComponent(id)}?after=${encodeURIComponent(prev.latestMsgId)}&limit=${MSG_PAGE_SIZE}`
      : `${THREADS_API}/${encodeURIComponent(id)}?limit=${reloadLimit || MSG_PAGE_SIZE}`;
    const opts = { cache: "no-store", credentials: "same-origin" };
    if (!force && !useIncremental && entry.etag) opts.headers = { "If-None-Match": entry.etag };
    let rerun = false;
    let reloadWindow = 0;
    try {
      const resp = await fetchReadWithTimeout(url, opts, {
        timeoutMs: FETCH_TIMEOUT_MS,
        externalController: controller,
      });
      if (gen !== detailGenById.get(id)) return;
      if (resp.status === 401 || (resp.redirected && new URL(resp.url).pathname === LOGIN_PATH)) {
        loginRedirect();
        return;
      }
      if (resp.status === 304) {
        const cur = detailCache.get(id) || entry;
        cur.summarySig = targetSig;
        cur.pendingCount = Number(listTh?.pending_count) || 0;
        return;
      }
      if (!resp.ok) return;
      const data = await resp.json();
      if (gen !== detailGenById.get(id)) return;
      if (seq !== mutationSeq) {
        rerun = true;
        return;
      }
      const fresh = data?.thread;
      if (!fresh || fresh.id !== id) return;
      if (Array.isArray(data?.super_profiles)) {
        applyServerSuperProfile(data);
      }
      const freshMsgs = Array.isArray(fresh.messages) ? fresh.messages : [];
      const etag = resp.headers?.get?.("etag") || "";

      // Re-read LIVE detailCache entry right before merging so concurrent
      // loadEarlierMessages() prepends and loadingMore state are never lost.
      const cur = detailCache.get(id) || entry;
      const liveLoadingMore = Boolean(cur?.loadingMore);
      const curMsgs = Array.isArray(cur?.thread?.messages) ? cur.thread.messages : [];
      const curListTh = threads.find((t) => t.id === id) || listTh;

      if (data.incremental === true && cur?.thread) {
        const nextThread = { ...cur.thread };
        for (const field of DETAIL_OVERLAY_FIELDS) {
          if (field in fresh && fresh[field] !== undefined) nextThread[field] = fresh[field];
        }
        if (!fresh.pinned) delete nextThread.pinned;
        if ("read_msg_id" in fresh && !fresh.read_msg_id) delete nextThread.read_msg_id;

        const existingIds = new Set(curMsgs.map((m) => m?.id).filter(Boolean));
        const appended = freshMsgs.filter((m) => !m?.id || !existingIds.has(m.id));
        // An after-cursor response cannot contain historical inserts. Re-read the
        // loaded window, including the missing rows, before accepting its revision.
        if (Number.isInteger(data.msg_total) && data.msg_total !== cur.msgTotal + appended.length) {
          reloadWindow = Math.min(500, Math.max(MSG_PAGE_SIZE, curMsgs.length + data.msg_total - cur.msgTotal));
          rerun = true;
          return;
        }
        const mergedMsgs = appended.length ? [...curMsgs, ...appended] : curMsgs.slice();
        nextThread.messages = mergedMsgs;

        const msgTotal = Math.max(Number(data.msg_total) || 0, Number(cur.msgTotal) || 0, mergedMsgs.length);
        const latestMsgId = typeof data.latest_msg_id === "string" && data.latest_msg_id
          ? data.latest_msg_id
          : (core.latestMessageId(nextThread) || cur.latestMsgId || "");
        const firstUnreadId = typeof data.first_unread_id === "string"
          ? data.first_unread_id
          : (cur.firstUnreadId || "");
        const nextPendingCount = Math.max(
          Number(curListTh?.pending_count) || 0,
          core.pendingReplyCount ? core.pendingReplyCount(nextThread) : 0
        );

        rememberDetailEntry(id, {
          ...cur,
          thread: nextThread,
          hasMore: Boolean(cur.hasMore),
          remaining: Number(cur.remaining) || 0,
          nextBefore: cur.nextBefore || "",
          msgTotal,
          firstUnreadId,
          latestMsgId,
          etag,
          summarySig: targetSig,
          pendingCount: nextPendingCount,
          loading: false,
          loadingMore: liveLoadingMore,
          needsRefresh: false,
        });
      } else {
        let mergedMsgs = freshMsgs;
        let hasMore = Boolean(data.has_more);
        let remaining = Number(data.remaining) || 0;
        let nextBefore = typeof data.next_before === "string" ? data.next_before : "";

        // Preserve any older message pages the reader already loaded before this refresh.
        if (!reloadLimit && curMsgs.length && freshMsgs.length) {
          const freshIds = new Set(freshMsgs.map((m) => m?.id).filter(Boolean));
          const firstFreshIdx = curMsgs.findIndex((m) => m?.id && freshIds.has(m.id));
          if (firstFreshIdx > 0) {
            const olderKept = curMsgs.slice(0, firstFreshIdx).filter((m) => !m?.id || !freshIds.has(m.id));
            if (olderKept.length) {
              mergedMsgs = [...olderKept, ...freshMsgs];
              hasMore = Boolean(cur.hasMore);
              remaining = Number(cur.remaining) || 0;
              nextBefore = cur.nextBefore || olderKept[0]?.id || "";
            }
          }
        }

        const nextThread = { ...fresh, messages: mergedMsgs };
        const nextPendingCount = Math.max(
          Number(curListTh?.pending_count) || 0,
          core.pendingReplyCount ? core.pendingReplyCount(nextThread) : 0
        );
        rememberDetailEntry(id, {
          thread: nextThread,
          hasMore,
          remaining,
          nextBefore,
          msgTotal: Number(data.msg_total) || mergedMsgs.length,
          firstUnreadId: typeof data.first_unread_id === "string" ? data.first_unread_id : "",
          latestMsgId: typeof data.latest_msg_id === "string" ? data.latest_msg_id : core.latestMessageId(fresh),
          etag,
          summarySig: targetSig,
          pendingCount: nextPendingCount,
          loading: false,
          loadingMore: liveLoadingMore,
          needsRefresh: false,
        });
      }

      if (selectedId === id) {
        if (pendingReadOnLoadId === id) {
          pendingReadOnLoadId = "";
          renderDetail(true);
          considerRead(true);
        } else {
          renderDetail(false);
          considerRead(false, true);
        }
      }
    } catch {
      // Keep previous cached detail on transient network errors.
    } finally {
      if (detailControllers.get(id) === controller) detailControllers.delete(id);
      if (gen === detailGenById.get(id)) {
        const cur = detailCache.get(id);
        if (cur) {
          cur.loading = false;
          if (cur.needsRefresh) {
            cur.needsRefresh = false;
            rerun = true;
          }
        }
        if (rerun && selectedId === id) void fetchThreadDetail(id, { force: true, reloadLimit: reloadWindow });
      }
    }
  }

  function maybeRefreshSelectedDetail(force = false, { from304 = false } = {}) {
    if (!summaryMode || !selectedId || composing) return;
    const listTh = threads.find((t) => t.id === selectedId);
    if (!listTh || Array.isArray(listTh.messages)) return;
    const cached = detailCache.get(selectedId);
    if (!cached || !cached.thread) {
      void fetchThreadDetail(selectedId, { force });
      return;
    }
    if (from304 && cached.loading) return;
    const sig = summaryFingerprint(listTh);
    if (force || cached.summarySig !== sig) {
      void fetchThreadDetail(selectedId, { force });
    }
  }

  async function loadEarlierMessages(id) {
    if (!summaryMode || !id) return;
    const cached = detailCache.get(id);
    if (!cached || !cached.thread || !cached.hasMore || !cached.nextBefore || cached.loadingMore) return;
    cached.loadingMore = true;
    lastDetailStreamSig = "";
    renderDetail(true);
    try {
      const url = `${THREADS_API}/${encodeURIComponent(id)}?limit=${MSG_PAGE_SIZE}&before=${encodeURIComponent(cached.nextBefore)}`;
      const resp = await fetchReadWithTimeout(url, { cache: "no-store", credentials: "same-origin" }, {
        timeoutMs: FETCH_TIMEOUT_MS,
      });
      if (resp.status === 401 || (resp.redirected && new URL(resp.url).pathname === LOGIN_PATH)) {
        loginRedirect();
        return;
      }
      if (!resp.ok) {
        setFeedback(`加载更早消息失败 (${resp.status})`, "error", 2800);
        return;
      }
      const data = await resp.json();
      const older = Array.isArray(data?.thread?.messages) ? data.thread.messages : [];
      const cur = detailCache.get(id);
      if (!cur || !cur.thread) return;
      const existingIds = new Set(cur.thread.messages.map((m) => m?.id).filter(Boolean));
      const prepend = older.filter((m) => !m?.id || !existingIds.has(m.id));
      cur.thread = { ...cur.thread, messages: [...prepend, ...cur.thread.messages] };
      cur.hasMore = Boolean(data.has_more);
      cur.remaining = Number(data.remaining) || 0;
      cur.nextBefore = typeof data.next_before === "string" ? data.next_before : "";
      cur.msgTotal = Number(data.msg_total) || cur.thread.messages.length;
      cur.loadingMore = false;

      if (selectedId === id && els.detailScroll) {
        const scroller = els.detailScroll;
        const prevHeight = scroller.scrollHeight;
        const prevTop = scroller.scrollTop;
        setPinned(false);
        suppressAutoScrollOnce = true;
        lastDetailStreamSig = "";
        renderDetail(true);
        const delta = scroller.scrollHeight - prevHeight;
        if (delta > 0) scroller.scrollTop = Math.max(0, prevTop + delta);
        syncScrollTracker(scroller);
        syncScrollBottomButton();
      }
    } catch {
      setFeedback("网络异常，加载更早消息失败", "error", 2800);
    } finally {
      const cur = detailCache.get(id);
      if (cur && cur.loadingMore) {
        cur.loadingMore = false;
        if (selectedId === id) {
          lastDetailStreamSig = "";
          renderDetail(true);
        }
      }
    }
  }

  async function loadMoreDone() {
    if (!summaryMode || !doneMeta.hasMore || doneMeta.loading) return;
    doneMeta.loading = true;
    doneLimit += DONE_PAGE_SIZE;
    invalidateListCache();
    renderList(true);
    try {
      await fetchThreads(false);
    } finally {
      doneMeta.loading = false;
      renderList(true);
    }
  }

  async function fetchThreads(manual = false, extraIncludeId = "") {
    if (polling) {
      if (!manual) return;
      activePollController?.abort?.();
      activePollController = null;
    }
    clearPollTimer();
    const gen = ++pollGen;
    const controller = createAbortController();
    activePollController = controller;
    polling = true;
    if (manual) {
      setSyncState("busy", "刷新中…");
      invalidateListCache();
    }
    const seq = mutationSeq;
    let stale = false;
    let refetchIncludeId = "";
    try {
      const url = threadsListURL(extraIncludeId);
      const opts = { cache: "no-store", credentials: "same-origin" };
      if (!manual && listEtag && listEtagUrl === url) {
        opts.headers = { "If-None-Match": listEtag };
      }
      const resp = await fetchReadWithTimeout(url, opts, {
        timeoutMs: FETCH_TIMEOUT_MS,
        externalController: controller,
      });
      if (gen !== pollGen) return;
      if (resp.status === 401 || (resp.redirected && new URL(resp.url).pathname === LOGIN_PATH)) {
        loginRedirect();
        return;
      }
      if (resp.status === 304) {
        pollErrorCount = 0;
        if (seq !== mutationSeq) {
          stale = true;
          return;
        }
        lastSyncAt = Date.now();
        setSyncState("ok", "已实时同步");
        core.refreshListTimes?.(els.threadList, threads);
        maybeRefreshSelectedDetail(false, { from304: true });
        return;
      }
      if (!resp.ok) {
        pollErrorCount += 1;
        setSyncState("error", `同步失败 (${resp.status})`);
        return;
      }
      pollErrorCount = 0;
      const etag = resp.headers?.get?.("etag") || "";
      const data = await resp.json();
      if (gen !== pollGen) return;
      if (seq !== mutationSeq) {
        stale = true;
        return;
      }
      if (etag) {
        listEtag = etag;
        listEtagUrl = url;
      }
      core.setImageRoots(data.image_roots);
      applyServerSuperProfile(data);
      if ("statusline" in data || "claude_statusline" in data || "quota_cache" in data) {
        quotaFromThreads = true;
        latestQuota = {
          statusline: "statusline" in data
            ? (data.statusline && typeof data.statusline === "object" ? data.statusline : null)
            : latestQuota.statusline,
          claude: "claude_statusline" in data
            ? (data.claude_statusline && typeof data.claude_statusline === "object" ? data.claude_statusline : null)
            : latestQuota.claude,
          cache: "quota_cache" in data
            ? (data.quota_cache && typeof data.quota_cache === "object" ? data.quota_cache : null)
            : latestQuota.cache,
        };
      } else if (!quotaEndpointActive && quotaFromThreads) {
        quotaFromThreads = false;
        latestQuota = { statusline: null, claude: null, cache: null };
      }
      renderStatusline();

      summaryMode = data.summary === true;
      const rawThreads = Array.isArray(data.threads) ? data.threads : [];
      serverDoneById.clear();
      for (const t of rawThreads) {
        if (t?.id) serverDoneById.set(t.id, Boolean(t.done));
      }
      if (summaryMode) {
        doneMeta = {
          total: Number(data.done_total) || 0,
          hasMore: Boolean(data.has_more),
          remaining: Number(data.done_remaining) || 0,
          loading: false,
        };
      } else {
        doneMeta = { total: 0, hasMore: false, remaining: 0, loading: false };
      }

      threads = withPending(rawThreads);
      serverCounts = data.counts || { active: 0, working: 0, done: 0, total: threads.length, unread: 0 };
      if (serverCounts.total === undefined) serverCounts.total = threads.length;
      if (serverCounts.active === undefined) {
        serverCounts.active = Math.max(0, (Number(serverCounts.total) || 0) - (Number(serverCounts.done) || 0));
      }
      counts = pendingCounts(serverCounts);
      if (counts.total === undefined) counts.total = threads.length;
      if (counts.active === undefined) {
        counts.active = Math.max(0, (Number(counts.total) || 0) - (Number(counts.done) || 0));
      }

      if (restoreView) {
        // First answer after a reload: reopen the thread that was being read.
        const want = restoreView;
        if (summaryMode && want.id && !selectedId && !composing && !threads.some((t) => t.id === want.id) && !extraIncludeId) {
          // The restored Done thread lies beyond the first Done page: ask the server to include it once.
          refetchIncludeId = want.id;
        } else {
          restoreView = null;
          if (want.id && !selectedId && !composing && threads.some((t) => t.id === want.id)) {
            selectedId = want.id;
            loadDraftForSelected();
            // A phone put back in the thread's detail is reading it again; a
            // desk only shows it until the reader touches it.
            if (want.view === "detail" && isNarrowScreen()) {
              setMobileView("detail");
              engagedId = want.id;
            }
          }
        }
      }
      if (selectedId && !threads.some((t) => t.id === selectedId)) {
        const prevId = selectedId;
        selectedId = "";
        trimDetailEntry(prevId);
        resetDetailSigs();
        if (isNarrowScreen() && !composing) setMobileView("list");
      }
      if (!selectedId && !refetchIncludeId && threads.length && !isNarrowScreen()) {
        // The top card: pinned threads lead the list. Shown, not read.
        selectedId = (currentVisibleThreads()[0] || threads[0]).id;
        loadDraftForSelected();
      }
      renderList(false);
      renderDetail(false);
      maybeRefreshSelectedDetail(manual);
      considerRead(false, true);
      lastSyncAt = Date.now();
      setSyncState("ok", "已实时同步");
    } catch (err) {
      if (gen !== pollGen) return;
      if (err?.name === "AbortError" && document.hidden) return;
      pollErrorCount += 1;
      setSyncState("error", "网络断开，重试中…");
    } finally {
      if (gen === pollGen) {
        if (activePollController === controller) activePollController = null;
        polling = false;
        if (refetchIncludeId) {
          sseThreadsPending = false;
          invalidateListCache();
          void fetchThreads(false, refetchIncludeId);
        } else if (stale) {
          sseThreadsPending = false;
          void fetchThreads(manual);
        } else if (sseThreadsPending && !document.hidden) {
          sseThreadsPending = false;
          void fetchThreads(false);
        } else {
          sseThreadsPending = false;
          scheduleNextPoll();
        }
      }
    }
  }

  async function submitReply(event) {
    if (event) event.preventDefault();
    if (sendingReply || !selectedId) return;
    let text = els.replyInput.value.trim();
    const targetId = selectedId;
    if (!text && !replyTray.count(targetId)) {
      setFeedback("请输入回复内容，或者添加文件", "error", 2400);
      return;
    }
    if (replyTray.failed(targetId)) {
      setFeedback(core.TRAY_FAILED, "error", 3600);
      return;
    }
    sendingReply = true;
    els.replySendBtn.disabled = true;
    els.replySendBtn.innerHTML = '<span class="sv-spinner" aria-hidden="true"></span>';
    syncComposerState();

    try {
      // Pasted a moment ago: the reply waits for its attachments.
      if (replyTray.uploading(targetId)) {
        setFeedback("等文件传完…");
        await replyTray.settle(targetId);
        if (replyTray.failed(targetId)) {
          setFeedback(core.TRAY_FAILED, "error", 3600);
          return;
        }
        // Whatever was typed while waiting goes too: the box is cleared on success.
        if (selectedId === targetId) text = els.replyInput.value.trim();
      }
      const images = replyTray.paths(targetId);
      if (!text && !images.length) {
        setFeedback("请输入回复内容，或者添加文件", "error", 2400);
        return;
      }
      setFeedback("正在提交…");
      const reqFetch = core.fetchWithTimeout
        ? (u, o) => core.fetchWithTimeout(fetch, u, o, 30000)
        : fetch;
      const resp = await reqFetch(`${THREADS_API}/${encodeURIComponent(targetId)}/reply`, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(images.length ? { text, images } : { text }),
      });
      if (resp.status === 401) {
        loginRedirect();
        return;
      }
      if (!resp.ok) {
        setFeedback((await resp.text()).trim() || `发送失败 (${resp.status})`, "error");
        return;
      }
      const data = await resp.json();
      mutationSeq += 1;
      invalidateListCache();
      delete draftsByThread[targetId];
      persistDrafts(true);
      replyTray.clear(targetId);
      if (selectedId === targetId) els.replyInput.value = "";
      // The gateway marks the thread read up to the reply.
      ({ threads, counts } = core.applyReplyResult(threads, targetId, data));
      if (data?.counts) serverCounts = { ...data.counts };
      serverDoneById.set(targetId, false);
      threads = withPending(threads);
      counts = pendingCounts(counts);
      if (summaryMode) patchDetailFromMutation(data, targetId, { messagesMutated: true });
      reschedulePollIfFaster();
      engagedId = targetId;
      if (selectedId === targetId) keepId = targetId;
      renderList(true);
      renderDetail(true);
      pinScrollToBottom();
      setFeedback("已记录，正在投递给 Super", "ok", 3200);
    } catch {
      setFeedback("网络异常，发送失败（草稿已保留）", "error");
    } finally {
      sendingReply = false;
      els.replySendBtn.disabled = false;
      els.replySendBtn.innerHTML = core.icon("send");
      syncComposerState();
    }
  }

  // ---------------- New thread ----------------

  const composer = core.createNewThreadComposer({
    storage: sessionStore,
    onCreated: handleCreated,
    onCancel: () => closeCompose(),
    onUnauthorized: loginRedirect,
    onDraftChange: syncNewButton,
  });
  els.composeHost.appendChild(composer.form);

  function syncNewButton(hasDraft = composer.hasDraft()) {
    els.newBtn.dataset.draft = String(Boolean(hasDraft));
    els.newBtn.title = hasDraft ? "新建 Thread（有未发送的草稿）" : "新建 Thread";
    els.newBtn.setAttribute("aria-expanded", String(composing));
  }

  // Flips the pane back to thread mode without re-rendering; callers render.
  function leaveCompose() {
    if (!composing) return;
    composer.flushDraft?.();
    composing = false;
    els.composeView.hidden = true;
    composer.clearFeedback();
    syncNewButton();
  }

  function openCompose() {
    if (!composing) {
      if (!confirmDiscardAllEdits()) return;
      resetSwipe();
      closeOpenCardSwipe();
      fileBrowser?.closeExpanded?.();
      if (isNarrowScreen()) fileBrowser?.close?.(false);
      saveCurrentDraft(true);
      clearSmoothScroll();
      composing = true;
      els.detailEmpty.hidden = true;
      showWorkers(false);
      els.detailView.hidden = true;
      els.composeView.hidden = false;
      setMobileView("detail");
      syncNewButton();
      syncScrollBottomButton();
      renderList(true);
      composer.sync();
    }
    composer.focus();
  }

  // Cancel keeps the draft: reopening brings it back.
  function closeCompose() {
    if (!composing) return;
    leaveCompose();
    if (isNarrowScreen()) {
      blurDetailFocus();
      setMobileView("list");
    }
    renderList(true);
    renderDetail(true);
    syncScrollBottomButton();
    if (!isNarrowScreen()) els.newBtn.focus({ preventScroll: true });
    considerRead(false);
  }

  function handleCreated(data) {
    mutationSeq += 1;
    invalidateListCache();
    const result = core.applyCreateResult(threads, data);
    if (data?.counts) serverCounts = { ...data.counts };
    if (result.thread) serverDoneById.set(result.thread.id, Boolean(result.thread.done));
    let nextThreads = result.threads;
    if (summaryMode && result.thread && Array.isArray(result.thread.messages) && core.toSummaryThread) {
      nextThreads = nextThreads.map((t) => (t.id === result.thread.id ? core.toSummaryThread(t) : t));
    }
    threads = withPending(nextThreads);
    counts = pendingCounts(result.counts);
    if (summaryMode && data?.thread) patchDetailFromMutation(data, result.thread?.id || "", { isNew: true });
    reschedulePollIfFaster();
    if (!result.thread) {
      closeCompose();
      void fetchThreads(true);
      return;
    }
    const id = result.thread.id;
    selectThread(id, true);
    // Stay listed under the filter in use, even one that does not cover it.
    keepId = id;
    renderList(true);
    pinScrollToBottom();
    setFeedback(`已新建 ${id}，正在投递给 Super`, "ok", 3600);
    if (core.prefersTouch()) document.activeElement?.blur?.();
    else els.replyInput.focus({ preventScroll: true });
  }

  els.newBtn.addEventListener("click", openCompose);
  els.emptyNewBtn?.addEventListener("click", openCompose);
  els.composeBack.addEventListener("click", () => closeCompose());
  syncNewButton();

  // ---------------- Empty-state direct-compose hub ----------------

  if (els.emptyComposeForm && els.emptyBodyInput && els.emptySendBtn) {
    let sendingEmpty = false;
    let emptyFeedbackTimer = 0;

    function setEmptyFeedback(msg, tone = "", ttl = 0) {
      if (!els.emptyComposeFeedback) return;
      window.clearTimeout(emptyFeedbackTimer);
      els.emptyComposeFeedback.textContent = msg;
      if (tone) els.emptyComposeFeedback.dataset.tone = tone;
      else delete els.emptyComposeFeedback.dataset.tone;
      if (ttl) emptyFeedbackTimer = window.setTimeout(() => setEmptyFeedback(""), ttl);
    }

    const emptyTray = core.createFileTray({
      storage: sessionStore,
      key: "empty-new",
      onChange: () => syncEmptyComposer(),
      onFeedback: (msg, tone) => setEmptyFeedback(msg, tone, 3200),
      onUnauthorized: loginRedirect,
    });
    const emptyCard = els.emptyComposeForm.querySelector(".sv-empty-card");
    if (emptyCard) {
      emptyCard.insertBefore(emptyTray.strip, els.emptyBodyInput);
      emptyCard.addEventListener("click", (event) => {
        if (event.target === emptyCard) els.emptyBodyInput.focus?.({ preventScroll: true });
      });
    }
    els.emptyComposeForm.appendChild(emptyTray.input);
    els.emptyAttachBtn?.addEventListener("click", () => emptyTray.pick.click());
    emptyTray.bindPaste(els.emptyBodyInput);
    if (els.emptyTitleInput) emptyTray.bindPaste(els.emptyTitleInput);
    emptyTray.bindDrop(els.emptyComposeForm);

    function syncEmptyComposer() {
      core.autosize(els.emptyBodyInput, 6);
      const ready = Boolean(els.emptyBodyInput.value.trim() || emptyTray.count()) && !sendingEmpty;
      els.emptySendBtn.classList.toggle("is-ready", ready);
    }

    function setEmptySending(on) {
      sendingEmpty = on;
      els.emptySendBtn.disabled = on;
      if (els.emptyAttachBtn) els.emptyAttachBtn.disabled = on;
      els.emptySendBtn.innerHTML = on ? '<span class="sv-spinner" aria-hidden="true"></span>' : core.icon("send");
      syncEmptyComposer();
    }

    async function submitEmptyCompose(event) {
      event?.preventDefault?.();
      if (sendingEmpty) return;
      let text = els.emptyBodyInput.value.trim();
      if (!text && !emptyTray.count()) {
        setEmptyFeedback("先写下要交给 Super 的事，或者添加文件", "error", 2400);
        els.emptyBodyInput.focus?.({ preventScroll: true });
        return;
      }
      if (emptyTray.failed()) {
        setEmptyFeedback(core.TRAY_FAILED, "error", 3600);
        return;
      }
      let title = els.emptyTitleInput ? els.emptyTitleInput.value.trim() : "";
      setEmptySending(true);
      try {
        if (emptyTray.uploading()) {
          setEmptyFeedback("等文件传完…");
          await emptyTray.settle();
          if (emptyTray.failed()) {
            setEmptyFeedback(core.TRAY_FAILED, "error", 3600);
            return;
          }
          text = els.emptyBodyInput.value.trim();
          title = els.emptyTitleInput ? els.emptyTitleInput.value.trim() : "";
        }
        const images = emptyTray.paths();
        const payload = core.buildCreateThreadPayload
          ? core.buildCreateThreadPayload({ title, text, images, autoTitle: true })
          : (text || images.length ? { text, ...(title ? { title } : {}), ...(images.length ? { images } : {}) } : null);
        if (!payload) {
          setEmptyFeedback("先写下要交给 Super 的事，或者添加文件", "error", 2400);
          return;
        }
        setEmptyFeedback("正在新建…");
        const reqFetch = core.fetchWithTimeout
          ? (u, o) => core.fetchWithTimeout(fetch, u, o, 30000)
          : fetch;
        const resp = await reqFetch(THREADS_API, {
          method: "POST",
          credentials: "same-origin",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(payload),
        });
        if (resp.status === 401) {
          setEmptyFeedback("");
          loginRedirect();
          return;
        }
        if (!resp.ok) {
          setEmptyFeedback((await resp.text()).trim() || `新建失败 (${resp.status})`, "error");
          return;
        }
        let data = null;
        try { data = await resp.json(); } catch { data = null; }
        if (els.emptyTitleInput) els.emptyTitleInput.value = "";
        els.emptyBodyInput.value = "";
        emptyTray.clear();
        setEmptyFeedback("");
        setEmptySending(false);
        handleCreated(data);
      } catch {
        setEmptyFeedback("网络异常，草稿已保留", "error");
      } finally {
        if (sendingEmpty) setEmptySending(false);
      }
    }

    els.emptyComposeForm.addEventListener("submit", (event) => void submitEmptyCompose(event));
    els.emptyComposeForm.addEventListener("input", () => {
      syncEmptyComposer();
      if (els.emptyComposeFeedback?.dataset?.tone === "error") setEmptyFeedback("");
    });
    els.emptyTitleInput?.addEventListener("keydown", (event) => {
      if (event.isComposing || event.keyCode === 229) return;
      if (event.key === "Enter" && (event.metaKey || event.ctrlKey) && !event.shiftKey && !event.altKey) {
        event.preventDefault();
        void submitEmptyCompose();
      } else if (event.key === "Enter" && !event.shiftKey && !event.altKey) {
        event.preventDefault();
        els.emptyBodyInput.focus?.({ preventScroll: true });
      }
    });
    els.emptyBodyInput.addEventListener("keydown", (event) => {
      if (core.isSubmitKey(event)) {
        event.preventDefault();
        void submitEmptyCompose();
      }
    });
    syncEmptyComposer();
  }

  // ---------------- Sidebar search ----------------

  if (els.threadSearch) {
    els.threadSearch.addEventListener("input", () => {
      searchQuery = els.threadSearch.value;
      syncSearchChrome();
      const trimmed = searchQuery.trim();
      if (trimmed && summaryMode && doneMeta.hasMore && doneLimit < 500) {
        doneLimit = 500;
        invalidateListCache();
        void fetchThreads(false);
      } else if (!trimmed && doneLimit !== DONE_PAGE_SIZE) {
        doneLimit = DONE_PAGE_SIZE;
        invalidateListCache();
      }
      renderList(true);
    });
    els.threadSearch.addEventListener("keydown", (event) => {
      if (event.isComposing || event.keyCode === 229) return;
      if (event.key === "Enter") {
        const visible = currentVisibleThreads();
        if (!visible.length) return;
        event.preventDefault();
        const pick = visible.find((t) => t.id === selectedId) || visible[0];
        if (pick) {
          selectThread(pick.id, true);
          scrollSelectedCardIntoView();
        }
      }
    });
  }
  els.threadSearchClear?.addEventListener("click", () => clearSearch(true));
  syncSearchChrome();

  for (const seg of segments) {
    seg.addEventListener("click", () => {
      const target = seg.dataset.filter;
      activeFilter = target === activeFilter && target !== "active" ? "active" : target;
      keepId = "";
      releaseHeld();
      saveView();
      renderList(true);
    });
  }

  // Touching the open thread's pane counts as opening it: a thread the board
  // picked by itself is marked read from here on.
  function engage() {
    if (!selectedId || composing || engagedId === selectedId) return;
    engagedId = selectedId;
    considerRead(true);
  }
  for (const type of ["pointerdown", "touchstart", "wheel", "keydown", "focusin"]) {
    els.detailView.addEventListener(type, engage, { passive: true });
  }
  window.addEventListener("focus", () => {
    syncViewportAndPin(false);
    considerRead(false);
    reschedulePollIfFaster();
  });
  window.addEventListener("online", () => {
    if (!document.hidden) {
      sseErrorCount = 0;
      if (eventSource && !sseConnected) closeEventStream({ cancelReconnect: true });
      void fetchThreads(false);
      void fetchQuota(false, { respectCooldown: true });
      connectEventStream();
    }
  });
  window.addEventListener("pageshow", (event) => {
    leavingToTerminal = false;
    rememberStandaloneBoard(true);
    armBackGuard();
    resetSwipe();
    scheduleViewportSync([160], { forcePin: true });
    if (event?.persisted) restoreTopEdge();
    if (event?.persisted && !document.hidden) {
      sseErrorCount = 0;
      void fetchThreads(false);
      void fetchQuota(false, { respectCooldown: true });
      connectEventStream();
    }
  });
  window.addEventListener("popstate", (event) => {
    if (leavingToTerminal) return;
    if (!hasBackHistory() && !backGuardArmed) return;
    if (!event?.state?.[BACK_GUARD_KEY]) {
      armBackGuard();
    }
  });
  window.addEventListener("pagehide", () => {
    flushDraftsNow();
    suspendViewport();
    closeEventStream({ cancelReconnect: true });
    resetSwipe();
    if (!leavingToTerminal) rememberStandaloneBoard(true);
  });
  window.addEventListener("resize", () => {
    closeCardContextMenu();
    syncDetailSwipeListeners();
    if (!isNarrowScreen()) resetSwipe();
    else if (els.body.dataset.mobileView === "detail") core.closeQuotaPopover?.(false);
    fileBrowser?.syncLayout?.();
    scheduleViewportSync([160]);
  });
  window.addEventListener("orientationchange", () => {
    scheduleViewportSync([160, 360]);
    restoreTopEdge();
  });
  window.addEventListener("scroll", () => {
    syncViewport();
  }, { passive: true });
  window.visualViewport?.addEventListener?.("resize", scheduleViewportRaf);
  window.visualViewport?.addEventListener?.("scroll", scheduleViewportRaf);
  document.addEventListener("focusin", (e) => {
    if (isEditableNode(e?.target)) scheduleViewportSync([80, 240, 420]);
  });
  document.addEventListener("focusout", (e) => {
    if (isEditableNode(e?.target)) scheduleViewportSync([80, 240, 420]);
  });
  if (typeof window.ResizeObserver === "function") {
    const scrollObserver = new window.ResizeObserver(() => {
      if (core.isReportEditorOpen?.(els.detailMessages)) return;
      maintainBottomPin();
    });
    scrollObserver.observe(els.detailScroll);
    scrollObserver.observe(els.detailMessages);
  }
  window.addEventListener("blur", () => {
    flushDraftsNow();
    resetSwipe();
    closeCardContextMenu();
    considerRead(false);
  });

  els.detailId.addEventListener("click", async () => {
    const id = els.detailId.dataset.id;
    if (!id) return;
    const ok = await core.copyText(id);
    els.detailId.classList.toggle("is-done", ok);
    els.detailId.textContent = ok ? "已复制" : id;
    window.setTimeout(() => {
      els.detailId.classList.remove("is-done");
      els.detailId.textContent = els.detailId.dataset.id || "";
    }, 1400);
  });

  els.scrollBottomBtn?.addEventListener("click", scrollToBottomSmooth);
  function cancelSmoothScrollOnUserInput() {
    if (!scrollingToBottom) return;
    clearSmoothScroll();
    const scroller = els.detailScroll;
    if (!scroller) return;
    const metrics = readScrollMetrics(scroller);
    if (!isNearBottomMetrics(metrics)) {
      setPinned(false, metrics);
    }
    syncScrollTracker(scroller, metrics);
    syncScrollBottomButton(metrics);
  }
  for (const type of ["touchstart", "pointerdown", "wheel"]) {
    els.detailScroll.addEventListener(type, cancelSmoothScrollOnUserInput, { passive: true });
  }
  els.detailScroll.addEventListener("scroll", () => {
    const scroller = els.detailScroll;
    if (document.hidden) return;
    const metrics = readScrollMetrics(scroller);
    if (!isDetailVisible(metrics)) return;
    const { top, height, client } = metrics;
    const near = isNearBottomMetrics(metrics);
    const dimChanged = height !== scrollTracker.height || client !== scrollTracker.client;
    const movedUp = top < scrollTracker.top - 2;

    if (scrollingToBottom) {
      if (near) {
        clearSmoothScroll();
        syncScrollTracker(scroller, metrics);
        applyBottomScroll();
        considerRead(false);
      } else if (movedUp) {
        clearSmoothScroll();
        setPinned(false, metrics);
        syncScrollTracker(scroller, metrics);
      } else {
        syncScrollTracker(scroller, metrics);
      }
      syncScrollBottomButton(metrics);
      return;
    }

    if (pinnedToBottom) {
      if (!near) {
        if (movedUp || !dimChanged) {
          setPinned(false, metrics);
          syncScrollTracker(scroller, metrics);
        } else {
          // Layout grew (async image, message expansion) or viewport shrank
          // (keyboard, toolbar): stay pinned to bottom instead of stranding mid-stream.
          applyBottomScroll();
          scheduleBottomPin();
          return;
        }
      } else {
        syncScrollTracker(scroller, metrics);
      }
    } else if (near) {
      setPinned(true, metrics);
      syncScrollTracker(scroller, metrics);
    } else {
      syncScrollTracker(scroller, metrics);
    }
    syncScrollBottomButton(metrics);
    // Down at the end, where news comes in: now it is in front of the reader.
    if (pinnedToBottom) {
      const cur = findSelectedThread();
      if (cur && !cur._detailLoading && (missed || core.unreadCount(cur) > 0)) {
        considerRead(false);
      }
    }
  }, { passive: true });
  let swipe = null;
  let swipeAnimating = false;
  let swipeTimer = 0;
  let swipeTransitionCleanup = null;

  function clearSwipeAnimation() {
    window.clearTimeout(swipeTimer);
    swipeTimer = 0;
    if (swipeTransitionCleanup) {
      swipeTransitionCleanup();
      swipeTransitionCleanup = null;
    }
    swipeAnimating = false;
  }

  function resetSwipe() {
    clearSwipeAnimation();
    swipe = null;
    if (els.detailPane) {
      els.detailPane.style.transform = "";
      els.detailPane.style.transition = "";
    }
    if (els.body?.dataset) delete els.body.dataset.swiping;
  }

  function isSwipeEligible() {
    if (!els.detailPane || !isNarrowScreen()) return false;
    if (els.body.dataset.mobileView !== "detail") return false;
    if (core.isImageViewerOpen?.() || core.isLinkDialogOpen?.() || core.isQuotaPopoverOpen?.() || core.isReportEditorOpen?.(els.detailMessages) || fileBrowser?.isDrawerOpen?.() || fileBrowser?.isExpanded?.()) return false;
    return true;
  }

  function hasHorizontalScrollAncestor(target, boundary) {
    let node = target?.nodeType === 3 ? target.parentNode : target;
    while (node && node !== boundary && node.nodeType === 1) {
      const tag = node.tagName;
      if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || node.isContentEditable) return true;
      if (node.classList?.contains?.("sv-composer") || node.classList?.contains?.("sv-tray")) return true;
      const clientW = Number(node.clientWidth) || 0;
      const scrollW = Number(node.scrollWidth) || 0;
      if (scrollW > clientW + 2) {
        const ox = window.getComputedStyle?.(node)?.overflowX;
        if (ox === "auto" || ox === "scroll" || ox === "overlay") return true;
        if (ox === undefined) return true;
      }
      node = node.parentNode;
    }
    return false;
  }

  function blurDetailFocus() {
    const active = document.activeElement;
    if (active && active !== document.body && els.detailPane?.contains?.(active)) {
      active.blur?.();
    }
  }

  function runSwipeTransition(targetTransform, durationMs, timing, onDone) {
    const pane = els.detailPane;
    if (!pane || prefersReducedMotion()) {
      clearSwipeAnimation();
      onDone();
      return;
    }
    clearSwipeAnimation();
    swipeAnimating = true;
    void pane.offsetWidth;
    pane.style.transition = `transform ${durationMs}ms ${timing}`;
    pane.style.transform = targetTransform;

    let finished = false;
    const finish = () => {
      if (finished) return;
      finished = true;
      clearSwipeAnimation();
      onDone();
    };
    const onEnd = (ev) => {
      if (ev?.target !== pane) return;
      if (ev.propertyName && ev.propertyName !== "transform") return;
      finish();
    };
    pane.addEventListener("transitionend", onEnd);
    swipeTransitionCleanup = () => pane.removeEventListener("transitionend", onEnd);
    swipeTimer = window.setTimeout(finish, durationMs + SWIPE_TRANSITION_GRACE_MS);
  }

  function commitSwipeOut(width) {
    blurDetailFocus();
    runSwipeTransition(`translateX(${width}px)`, SWIPE_OUT_MS, "cubic-bezier(.22, .85, .36, 1)", () => {
      resetSwipe();
      els.body.dataset.swipeBack = "true";
      backToList();
    });
  }

  function snapSwipeBack() {
    runSwipeTransition("translateX(0)", SWIPE_BACK_MS, "cubic-bezier(.2, .8, .2, 1)", () => {
      if (els.body.dataset.mobileView === "detail") {
        els.body.dataset.swipeCancelled = "true";
      }
      resetSwipe();
    });
  }

  function recordSwipeSample(state, x, now) {
    state.lastX = x;
    state.samples.push({ x, t: now });
    const cutoff = now - 120;
    while (state.samples.length > 2 && state.samples[0].t < cutoff) {
      state.samples.shift();
    }
  }

  function swipeVelocity(state, now) {
    const cutoff = now - 120;
    let ref = state.samples[0];
    for (let i = 0; i < state.samples.length - 1; i += 1) {
      if (state.samples[i].t >= cutoff) {
        ref = state.samples[i];
        break;
      }
    }
    if (!ref) return 0;
    const dt = Math.max(1, now - ref.t);
    return (state.lastX - ref.x) / dt;
  }

  function onDetailTouchStart(e) {
    if (swipeAnimating) return;
    if (!e.touches || e.touches.length !== 1) {
      if (swipe) {
        const wasLocked = swipe.state === "locked";
        swipe = null;
        if (wasLocked) snapSwipeBack();
      }
      return;
    }
    // Self-heal if an earlier gesture lost its touchend/touchcancel (iOS system gesture / app switch).
    if (els.body?.dataset?.swiping === "true" || swipe?.state === "locked") {
      resetSwipe();
    }
    if (!isSwipeEligible()) return;
    if (hasHorizontalScrollAncestor(e.target, els.detailPane)) return;
    const t = e.touches[0];
    const now = Date.now();
    swipe = {
      state: "pending",
      startX: t.clientX,
      startY: t.clientY,
      lastX: t.clientX,
      lastDx: 0,
      samples: [{ x: t.clientX, t: now }],
    };
  }

  function onDetailTouchMove(e) {
    if (swipeAnimating || !swipe || swipe.state === "aborted") return;
    if (!e.touches || e.touches.length !== 1 || !isSwipeEligible()) {
      const wasLocked = swipe.state === "locked";
      swipe = null;
      if (wasLocked) snapSwipeBack();
      return;
    }
    const t = e.touches[0];
    const dx = t.clientX - swipe.startX;
    const dy = t.clientY - swipe.startY;
    const now = Date.now();

    if (swipe.state === "pending") {
      if (dx > SWIPE_LOCK_DX && dx > Math.abs(dy) * 1.5) {
        swipe.state = "locked";
        delete els.body.dataset.swipeCancelled;
        els.body.dataset.swiping = "true";
        els.detailPane.style.transition = "none";
      } else if ((Math.abs(dy) > SWIPE_ABORT_DY && Math.abs(dy) > Math.abs(dx)) || Math.abs(dy) > SWIPE_MAX_DY || dx < -SWIPE_ABORT_DY) {
        swipe.state = "aborted";
        return;
      } else {
        return;
      }
    }

    e.preventDefault?.();
    const clampedDx = Math.max(0, dx);
    swipe.lastDx = clampedDx;
    recordSwipeSample(swipe, t.clientX, now);
    els.detailPane.style.transform = `translateX(${clampedDx}px)`;
  }

  function onDetailTouchEnd(e) {
    if (!swipe) return;
    const cur = swipe;
    if (e.touches && e.touches.length > 0) {
      if (cur.state === "locked") snapSwipeBack();
      swipe = null;
      return;
    }
    swipe = null;
    if (cur.state !== "locked") return;
    const width = Number(els.detailPane.clientWidth) || Number(window.innerWidth) || 390;
    const now = Date.now();
    const dx = cur.lastDx;
    const vx = swipeVelocity(cur, now);
    const threshold = Math.min(SWIPE_MAX_DIST, width * SWIPE_WIDTH_RATIO);
    if (dx >= threshold || (dx >= SWIPE_FLICK_DX && vx >= SWIPE_FLICK_VX)) {
      commitSwipeOut(width);
    } else {
      snapSwipeBack();
    }
  }

  function onDetailTouchCancel() {
    if (!swipe) return;
    const cur = swipe;
    swipe = null;
    if (cur.state === "locked") snapSwipeBack();
  }

  // Immediately self-heal any stuck swipe state on the next tap if iOS dropped
  // touchend/touchcancel during a system gesture or app switch.
  document.addEventListener("touchstart", () => {
    if (els.body?.dataset?.swiping === "true" && !swipe && !swipeAnimating) {
      resetSwipe();
    }
  }, { passive: true });

  let detailSwipeBound = false;

  function syncDetailSwipeListeners() {
    if (!els.detailPane) return;
    const want = isNarrowScreen();
    if (want === detailSwipeBound) return;
    if (want) {
      els.detailPane.addEventListener("touchstart", onDetailTouchStart, { passive: true });
      els.detailPane.addEventListener("touchmove", onDetailTouchMove, { passive: false });
      els.detailPane.addEventListener("touchend", onDetailTouchEnd, { passive: true });
      els.detailPane.addEventListener("touchcancel", onDetailTouchCancel, { passive: true });
      detailSwipeBound = true;
    } else {
      resetSwipe();
      els.detailPane.removeEventListener("touchstart", onDetailTouchStart);
      els.detailPane.removeEventListener("touchmove", onDetailTouchMove);
      els.detailPane.removeEventListener("touchend", onDetailTouchEnd);
      els.detailPane.removeEventListener("touchcancel", onDetailTouchCancel);
      detailSwipeBound = false;
    }
  }
  syncDetailSwipeListeners();

  // ---------------- Lark-style list card left-swipe (Pin + Done, full-swipe Done) ----------------

  const CARD_SWIPE_ACTION_WIDTH = core.CARD_SWIPE_ACTION_WIDTH || 144;
  const CARD_SWIPE_LOCK_DX = core.CARD_SWIPE_LOCK_DX || 10;
  const CARD_SWIPE_ABORT_DY = core.CARD_SWIPE_ABORT_DY || 10;
  let cardSwipe = null;
  let cardSwipeRaf = 0;
  let deferredListRender = false;
  let deferredListRenderForce = false;
  let openedCardSwipeId = "";
  let cardSwipeSuppressTimer = 0;

  function cancelCardSwipeRaf() {
    if (!cardSwipeRaf) return;
    window.cancelAnimationFrame?.(cardSwipeRaf);
    cardSwipeRaf = 0;
  }

  function cancelActiveCardSwipe() {
    if (!cardSwipe) return;
    const cur = cardSwipe;
    cancelCardSwipeRaf();
    cardSwipe = null;
    cur.card.classList?.remove?.("is-swiping");
    if (cur.state === "locked") {
      applyCardSwipeVisual(cur.card, openedCardSwipeId === cur.id ? -CARD_SWIPE_ACTION_WIDTH : 0, false, false, cur.cachedEls);
    }
    deferredListRender = false;
    deferredListRenderForce = false;
  }

  function flushDeferredListRender() {
    if (!deferredListRender) return;
    const force = deferredListRenderForce;
    deferredListRender = false;
    deferredListRenderForce = false;
    renderList(force);
  }

  function findCardElById(id) {
    if (!id || !els.threadList) return null;
    for (const child of Array.from(els.threadList.children || [])) {
      if (child.dataset?.id === id && child.classList?.contains?.("sv-card")) return child;
    }
    return null;
  }

  function readCardSwipeEls(card) {
    const body = card?.querySelector?.(".sv-card-body") || null;
    const tray = card?.querySelector?.(".sv-card-swipe-actions") || null;
    const doneBtn = tray?.querySelector?.(".sv-swipe-done") || null;
    const doneLabel = doneBtn?.querySelector?.(".sv-swipe-done-label") || null;
    return {
      body,
      tray,
      doneLabel,
      canToggleDone: !doneBtn?.disabled,
      isDoneCard: card?.dataset?.done === "true",
    };
  }

  function lockCardSwipe(state) {
    state.state = "locked";
    state.card.classList?.add?.("is-swiping");
    state.cardWidth = Math.max(
      240,
      Number(state.card.clientWidth) || Number(els.threadList?.clientWidth) || Number(window.innerWidth) || 360
    );
    state.metrics = core.cardSwipeMetrics(state.cardWidth);
    state.cachedEls = readCardSwipeEls(state.card);
  }

  function applyCardSwipeVisual(card, offset, isFull = false, animate = false, cachedEls = null) {
    if (!card) return;
    const { body, tray, doneLabel, isDoneCard } = cachedEls || readCardSwipeEls(card);

    if (body) {
      const nextTransition = animate ? "transform .2s cubic-bezier(.22, .85, .36, 1)" : (offset === 0 ? "" : "none");
      if (body.style.transition !== nextTransition) body.style.transition = nextTransition;
      const nextTransform = offset ? `translateX(${offset}px)` : "";
      if (body.style.transform !== nextTransform) body.style.transform = nextTransform;
    }
    if (tray) {
      const nextWidth = offset < 0 ? `${Math.max(CARD_SWIPE_ACTION_WIDTH, Math.round(-offset))}px` : "";
      if (tray.style.width !== nextWidth) tray.style.width = nextWidth;
      const nextHidden = offset === 0 ? "true" : "false";
      if (tray.getAttribute?.("aria-hidden") !== nextHidden) tray.setAttribute("aria-hidden", nextHidden);
    }
    if (isFull) {
      if (card.dataset.swipeFull !== "true") card.dataset.swipeFull = "true";
    } else if ("swipeFull" in card.dataset) {
      delete card.dataset.swipeFull;
    }
    if (doneLabel) {
      const nextLabel = isFull
        ? (isDoneCard ? "松手重开" : "松手 Done")
        : (isDoneCard ? "重开" : "Done");
      if (doneLabel.textContent !== nextLabel) doneLabel.textContent = nextLabel;
    }
  }

  function closeOpenCardSwipe(exceptId = "") {
    if (openedCardSwipeId && openedCardSwipeId !== exceptId) {
      const prev = findCardElById(openedCardSwipeId);
      if (prev) {
        prev.classList?.remove?.("is-swiping");
        delete prev.dataset.swipeOpen;
        delete prev.dataset.swipeFull;
        applyCardSwipeVisual(prev, 0, false, true);
      }
      openedCardSwipeId = "";
    }
  }

  function syncOpenCardSwipe() {
    if (!openedCardSwipeId) return;
    const card = findCardElById(openedCardSwipeId);
    if (!card) {
      openedCardSwipeId = "";
      return;
    }
    card.dataset.swipeOpen = "true";
    applyCardSwipeVisual(card, -CARD_SWIPE_ACTION_WIDTH, false, false);
  }

  function isCardSwipeEligible() {
    if (!els.threadList) return false;
    if (core.isImageViewerOpen?.() || core.isLinkDialogOpen?.() || core.isQuotaPopoverOpen?.() || fileBrowser?.isExpanded?.()) return false;
    return true;
  }

  function armSwipeSuppressClick(card) {
    if (!card?.dataset) return;
    window.clearTimeout(cardSwipeSuppressTimer);
    card.dataset.swipeSuppressClick = "true";
    cardSwipeSuppressTimer = window.setTimeout(() => {
      if (card.dataset) delete card.dataset.swipeSuppressClick;
    }, 320);
  }

  function onListTouchStart(e) {
    if (!e.touches || e.touches.length !== 1) {
      if (cardSwipe) {
        const cur = cardSwipe;
        cancelCardSwipeRaf();
        cardSwipe = null;
        if (cur.state === "locked") {
          cur.card.classList?.remove?.("is-swiping");
          const settleOpen = openedCardSwipeId === cur.id;
          applyCardSwipeVisual(cur.card, settleOpen ? -CARD_SWIPE_ACTION_WIDTH : 0, false, true, cur.cachedEls);
          flushDeferredListRender();
        }
      }
      return;
    }
    if (!isCardSwipeEligible()) {
      closeOpenCardSwipe();
      return;
    }
    const target = e.target;
    const card = target?.closest?.(".sv-card");
    if (!card || !card.dataset?.id) {
      closeOpenCardSwipe();
      return;
    }
    const id = card.dataset.id;
    closeOpenCardSwipe(id);
    if (target?.closest?.(".sv-card-swipe-btn")) return;
    const t = e.touches[0];
    const now = Date.now();
    const startOffset = openedCardSwipeId === id ? -CARD_SWIPE_ACTION_WIDTH : 0;
    cardSwipe = {
      id,
      card,
      state: "pending",
      startX: t.clientX,
      startY: t.clientY,
      lastX: t.clientX,
      startOffset,
      currentOffset: startOffset,
      isFull: false,
      cardWidth: 0,
      metrics: null,
      cachedEls: null,
      samples: [{ x: t.clientX, t: now }],
    };
  }

  function onListTouchMove(e) {
    if (!cardSwipe || cardSwipe.state === "aborted") return;
    if (!e.touches || e.touches.length !== 1 || !isCardSwipeEligible()) {
      const cur = cardSwipe;
      cancelCardSwipeRaf();
      cardSwipe = null;
      cur.card.classList?.remove?.("is-swiping");
      applyCardSwipeVisual(cur.card, openedCardSwipeId === cur.id ? -CARD_SWIPE_ACTION_WIDTH : 0, false, true, cur.cachedEls);
      flushDeferredListRender();
      return;
    }
    const t = e.touches[0];
    const dx = t.clientX - cardSwipe.startX;
    const dy = t.clientY - cardSwipe.startY;
    const now = Date.now();

    if (cardSwipe.state === "pending") {
      if ((Math.abs(dy) > CARD_SWIPE_ABORT_DY && Math.abs(dy) > Math.abs(dx)) || Math.abs(dy) > 22) {
        cardSwipe.state = "aborted";
        return;
      }
      if (cardSwipe.startOffset === 0) {
        if (dx > CARD_SWIPE_LOCK_DX) {
          cardSwipe.state = "aborted";
          return;
        }
        if (dx < -CARD_SWIPE_LOCK_DX && Math.abs(dx) > Math.abs(dy) * 1.5) {
          lockCardSwipe(cardSwipe);
        } else {
          return;
        }
      } else if (Math.abs(dx) > CARD_SWIPE_LOCK_DX && Math.abs(dx) > Math.abs(dy) * 1.5) {
        lockCardSwipe(cardSwipe);
      } else {
        return;
      }
    }

    e.preventDefault?.();
    const metrics = cardSwipe.metrics;
    const maxPull = cardSwipe.cachedEls.canToggleDone ? metrics.maxPull : CARD_SWIPE_ACTION_WIDTH;
    const offset = core.clampCardSwipeOffset(cardSwipe.startOffset, dx, maxPull);
    const isFull = cardSwipe.cachedEls.canToggleDone && offset <= -metrics.fullThreshold;
    cardSwipe.currentOffset = offset;
    cardSwipe.isFull = isFull;
    recordSwipeSample(cardSwipe, t.clientX, now);
    if (typeof window.requestAnimationFrame === "function") {
      if (!cardSwipeRaf) {
        cardSwipeRaf = window.requestAnimationFrame(() => {
          cardSwipeRaf = 0;
          if (!cardSwipe || cardSwipe.state !== "locked") return;
          applyCardSwipeVisual(cardSwipe.card, cardSwipe.currentOffset, cardSwipe.isFull, false, cardSwipe.cachedEls);
        });
      }
    } else {
      applyCardSwipeVisual(cardSwipe.card, offset, isFull, false, cardSwipe.cachedEls);
    }
  }

  function finishListTouch(e, cancelled = false) {
    if (!cardSwipe) return;
    const cur = cardSwipe;
    if (!cancelled && e?.touches && e.touches.length > 0) return;
    cancelCardSwipeRaf();
    cardSwipe = null;
    cur.card.classList?.remove?.("is-swiping");
    if (cur.state !== "locked") {
      flushDeferredListRender();
      return;
    }

    armSwipeSuppressClick(cur.card);
    if (cancelled) {
      delete cur.card.dataset.swipeOpen;
      if (openedCardSwipeId === cur.id) openedCardSwipeId = "";
      applyCardSwipeVisual(cur.card, 0, false, true, cur.cachedEls);
      flushDeferredListRender();
      return;
    }

    const width = cur.cardWidth || Math.max(240, Number(cur.card.clientWidth) || Number(els.threadList?.clientWidth) || Number(window.innerWidth) || 360);
    const vx = swipeVelocity(cur, Date.now());
    const outcome = core.resolveCardSwipeEnd({
      startOffset: cur.startOffset,
      endOffset: cur.currentOffset,
      dx: cur.currentOffset - cur.startOffset,
      vx,
      width,
    });

    const allowDone = core.canToggleDone(threads.find((t) => t.id === cur.id));
    if (outcome === "full_done" && allowDone) {
      delete cur.card.dataset.swipeOpen;
      if (openedCardSwipeId === cur.id) openedCardSwipeId = "";
      applyCardSwipeVisual(cur.card, 0, false, true, cur.cachedEls);
      flushDeferredListRender();
      void toggleDoneById(cur.id, { keepInList: false });
    } else if (outcome === "open" || outcome === "full_done") {
      openedCardSwipeId = cur.id;
      cur.card.dataset.swipeOpen = "true";
      applyCardSwipeVisual(cur.card, -CARD_SWIPE_ACTION_WIDTH, false, true, cur.cachedEls);
      flushDeferredListRender();
    } else {
      delete cur.card.dataset.swipeOpen;
      if (openedCardSwipeId === cur.id) openedCardSwipeId = "";
      applyCardSwipeVisual(cur.card, 0, false, true, cur.cachedEls);
      flushDeferredListRender();
    }
  }

  // ---------------- Desktop card context menu (Pin + Done) ----------------

  let cardCtxMenu = null;
  let cardCtxTargetId = "";

  function closeCardContextMenu() {
    if (cardCtxMenu) cardCtxMenu.hidden = true;
    cardCtxTargetId = "";
  }

  function ensureCardContextMenu() {
    if (cardCtxMenu) return cardCtxMenu;
    const menu = document.createElement("div");
    menu.setAttribute("id", "card-context-menu");
    menu.className = "sv-card-ctx-menu";
    menu.setAttribute("role", "menu");
    menu.hidden = true;

    const pinBtn = document.createElement("button");
    pinBtn.type = "button";
    pinBtn.className = "sv-card-ctx-item";
    pinBtn.dataset.action = "pin";
    pinBtn.setAttribute("role", "menuitem");
    pinBtn.addEventListener("click", () => {
      const id = cardCtxTargetId;
      closeCardContextMenu();
      if (id) void togglePinById(id);
    });

    const doneBtn = document.createElement("button");
    doneBtn.type = "button";
    doneBtn.className = "sv-card-ctx-item";
    doneBtn.dataset.action = "done";
    doneBtn.setAttribute("role", "menuitem");
    doneBtn.addEventListener("click", () => {
      const id = cardCtxTargetId;
      closeCardContextMenu();
      if (id) void toggleDoneById(id, { keepInList: false });
    });

    menu.appendChild(pinBtn);
    menu.appendChild(doneBtn);
    document.body.appendChild(menu);
    cardCtxMenu = menu;
    return menu;
  }

  function updateCardContextDone(menu, th) {
    const done = core.isDone(th);
    const doneBtn = menu.querySelector('[data-action="done"]');
    if (doneBtn) {
      if (doneBtn.dataset.done !== String(done)) {
        doneBtn.dataset.done = String(done);
        doneBtn.innerHTML = `${core.icon(done ? "reopen" : "done")}<span>${done ? "重新打开" : "标为 Done"}</span>`;
      }
      doneBtn.disabled = !core.canToggleDone(th);
      doneBtn.title = doneBtn.disabled ? "进行中，暂不能标为 Done" : "";
    }
  }

  function openCardContextMenu(th, clientX, clientY) {
    const menu = ensureCardContextMenu();
    cardCtxTargetId = th.id;
    const pinned = core.isPinned(th);
    const pinBtn = menu.querySelector('[data-action="pin"]');
    if (pinBtn) {
      pinBtn.setAttribute("aria-pressed", String(pinned));
      pinBtn.innerHTML = `${core.icon("pin")}<span>${pinned ? "取消置顶" : "置顶"}</span>`;
    }
    updateCardContextDone(menu, th);
    const rawX = Number(clientX) || 16;
    const rawY = Number(clientY) || 16;
    menu.style.left = `${rawX}px`;
    menu.style.top = `${rawY}px`;
    menu.hidden = false;
    const vw = Number(window.innerWidth) || 1280;
    const vh = Number(window.innerHeight) || 800;
    const rect = menu.getBoundingClientRect?.();
    const mw = Math.max(156, Math.ceil(rect?.width || 160));
    const mh = Math.max(82, Math.ceil(rect?.height || 88));
    menu.style.left = `${Math.max(8, Math.min(vw - mw - 8, rawX))}px`;
    menu.style.top = `${Math.max(8, Math.min(vh - mh - 8, rawY))}px`;
  }

  if (els.threadList) {
    els.threadList.addEventListener("touchstart", onListTouchStart, { passive: true });
    els.threadList.addEventListener("touchmove", onListTouchMove, { passive: false });
    els.threadList.addEventListener("touchend", (e) => finishListTouch(e, false), { passive: true });
    els.threadList.addEventListener("touchcancel", (e) => finishListTouch(e, true), { passive: true });
    els.threadList.addEventListener("scroll", () => closeCardContextMenu(), { passive: true });
    els.threadList.addEventListener("contextmenu", (event) => {
      if (core.prefersTouch?.() || isNarrowScreen()) return;
      const card = event?.target?.closest?.(".sv-card");
      const id = card?.dataset?.id;
      if (!id) return;
      const th = threads.find((t) => t.id === id);
      if (!th) return;
      event.preventDefault?.();
      closeOpenCardSwipe();
      openCardContextMenu(th, event.clientX, event.clientY);
    });
  }
  document.addEventListener("contextmenu", (event) => {
    if (!cardCtxMenu || cardCtxMenu.hidden) return;
    if (els.threadList?.contains?.(event?.target) && event?.target?.closest?.(".sv-card")) return;
    if (cardCtxMenu.contains?.(event?.target)) {
      event.preventDefault?.();
      return;
    }
    closeCardContextMenu();
  });
  document.addEventListener("click", (event) => {
    if (cardCtxMenu && !cardCtxMenu.hidden && !cardCtxMenu.contains?.(event?.target)) {
      closeCardContextMenu();
    }
    if (!openedCardSwipeId) return;
    const openCard = findCardElById(openedCardSwipeId);
    if (openCard && openCard.contains?.(event?.target)) return;
    closeOpenCardSwipe();
  });

  function backToList() {
    if (composing) {
      closeCompose();
      return;
    }
    if (!confirmDiscardAllEdits()) return;
    if (core.isImageViewerOpen?.()) core.closeImageViewer?.({ immediate: true });
    fileBrowser?.closeExpanded?.();
    if (isNarrowScreen()) fileBrowser?.close?.(false);
    saveCurrentDraft(true);
    showWorkers(false);
    if (isNarrowScreen()) blurDetailFocus();
    setMobileView("list");
    setPinned(true);
    if (keepId) {
      keepId = "";
      renderList(true);
    }
    considerRead(false);
  }

  els.backBtn.addEventListener("click", backToList);
  els.replyForm.addEventListener("submit", (e) => void submitReply(e));

  els.replyInput.addEventListener("input", () => {
    syncComposerState();
    saveCurrentDraft(false);
    if (els.replyFeedback.dataset.tone === "error") setFeedback("");
  });
  els.replyInput.addEventListener("blur", () => {
    saveCurrentDraft(true);
  });

  els.replyInput.addEventListener("keydown", (event) => {
    if (core.isSubmitKey(event)) {
      event.preventDefault();
      void submitReply();
    }
  });

  document.addEventListener("keydown", (event) => {
    if (!event || event.isComposing || event.keyCode === 229) return;
    const key = String(event.key || "");
    const lower = key.toLowerCase();

    // ⌘K / Ctrl+K focuses and selects the sidebar search input (even from textareas).
    if ((event.metaKey || event.ctrlKey) && !event.altKey && !event.shiftKey && lower === "k") {
      if (core.isImageViewerOpen?.() || core.isLinkDialogOpen?.() || core.isQuotaPopoverOpen?.() || fileBrowser?.isExpanded?.()) return;
      if (!els.threadSearch) return;
      event.preventDefault?.();
      if (isNarrowScreen() && els.body.dataset.mobileView === "detail") backToList();
      els.threadSearch.focus?.({ preventScroll: true });
      els.threadSearch.select?.();
      return;
    }

    // ⌘1-⌘9 (Mac) / Alt+1-Alt+9 (non-Mac) jumps directly to visible sidebar threads.
    const quickMod = IS_MAC
      ? (event.metaKey && !event.ctrlKey && !event.altKey && !event.shiftKey)
      : (event.altKey && !event.metaKey && !event.ctrlKey && !event.shiftKey);
    const digit = /^[1-9]$/.test(key)
      ? Number(key)
      : (/^Digit([1-9])$/.test(String(event.code || "")) ? Number(String(event.code).slice(5)) : 0);
    if (quickMod && digit >= 1 && digit <= 9) {
      if (core.isImageViewerOpen?.() || core.isLinkDialogOpen?.() || core.isQuotaPopoverOpen?.() || fileBrowser?.isExpanded?.()) return;
      const visible = currentVisibleThreads();
      const target = visible[digit - 1];
      if (target) {
        event.preventDefault?.();
        selectThread(target.id, isNarrowScreen());
        scrollSelectedCardIntoView();
      }
      return;
    }

    // ArrowDown / ArrowUp steps cleanly through visible threads when search is
    // focused or focus is not inside another editable field.
    if (!event.metaKey && !event.ctrlKey && !event.altKey && !event.shiftKey && (key === "ArrowDown" || key === "ArrowUp")) {
      if (core.isImageViewerOpen?.() || core.isLinkDialogOpen?.() || core.isQuotaPopoverOpen?.() || fileBrowser?.isExpanded?.()) return;
      const inSearch = Boolean(els.threadSearch && document.activeElement === els.threadSearch);
      if (inSearch || !isEditableFocused()) {
        const visible = currentVisibleThreads();
        if (!visible.length) return;
        event.preventDefault?.();
        const curIdx = visible.findIndex((t) => t.id === selectedId);
        const nextIdx = key === "ArrowDown"
          ? (curIdx < 0 ? 0 : Math.min(visible.length - 1, curIdx + 1))
          : (curIdx < 0 ? visible.length - 1 : Math.max(0, curIdx - 1));
        if (visible[nextIdx]) {
          selectThread(visible[nextIdx].id, false);
          scrollSelectedCardIntoView();
        }
      }
      return;
    }

    if (key !== "Escape") return;
    if (els.detailWorkers && !els.detailWorkers.hidden) {
      event.preventDefault();
      showWorkers(false);
      els.workerToggle.focus({ preventScroll: true });
      return;
    }
    if (core.isImageViewerOpen?.() || core.isLinkDialogOpen?.() || core.isQuotaPopoverOpen?.()) return;
    if (cardCtxMenu && !cardCtxMenu.hidden) {
      event.preventDefault?.();
      closeCardContextMenu();
      return;
    }
    if (openedCardSwipeId) {
      event.preventDefault?.();
      closeOpenCardSwipe();
      return;
    }
    if (core.isReportEditorOpen?.(els.detailMessages)) {
      event.preventDefault?.();
      core.cancelActiveReportEditor?.(els.detailMessages);
      return;
    }
    if (core.closeActiveReportDrawer?.(els.detailMessages)) {
      event.preventDefault?.();
      return;
    }
    if (fileBrowser?.handleEscape?.()) {
      event.preventDefault?.();
      return;
    }
    if (els.threadSearch && document.activeElement === els.threadSearch) {
      event.preventDefault?.();
      if (searchQuery) clearSearch(true);
      else els.threadSearch.blur?.();
      return;
    }
    if (composing) {
      closeCompose();
      return;
    }
    if (searchQuery && !isEditableFocused()) {
      event.preventDefault?.();
      clearSearch(false);
      return;
    }
    if (isNarrowScreen() && els.body.dataset.mobileView === "detail") backToList();
  });

  window.addEventListener("beforeunload", (event) => {
    if (hasAnyUnsavedEdits()) {
      event.preventDefault?.();
      event.returnValue = "";
      return;
    }
    closeEventStream({ cancelReconnect: true });
  });

  els.terminalLink?.addEventListener("click", (event) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || (typeof event.button === "number" && event.button !== 0)) return;
    if (!confirmDiscardAllEdits()) {
      event.preventDefault?.();
      return;
    }
    leavingToTerminal = true;
    saveCurrentDraft(true);
    saveView();
    rememberStandaloneBoard(false);
    const active = document.activeElement;
    if (active && active !== document.body) active.blur?.();
    const targetUrl = els.terminalLink.getAttribute?.("href") || els.terminalLink.href;
    if (targetUrl && typeof window.location?.replace === "function") {
      event.preventDefault?.();
      window.location.replace(targetUrl);
    }
  });

  document.addEventListener("visibilitychange", () => {
    restoreTopEdge();
    // Leaving the app: what is on screen now is what a relaunch reopens,
    // and read closed threads go back into the fold.
    resetSwipe();
    cancelActiveCardSwipe();
    closeOpenCardSwipe();
    closeCardContextMenu();
    if (document.hidden) {
      flushDraftsNow();
      suspendViewport();
      clearPollTimer();
      clearQuotaTimer();
      closeEventStream({ cancelReconnect: true });
      if (activePollController) {
        pollGen += 1;
        activePollController.abort();
        activePollController = null;
        polling = false;
      }
      if (activeQuotaController) {
        quotaGen += 1;
        activeQuotaController.abort();
        activeQuotaController = null;
        quotaInFlight = false;
      }
      for (const [id, ctrl] of detailControllers) {
        detailGenById.set(id, (detailGenById.get(id) || 0) + 1);
        ctrl.abort();
        const entry = detailCache.get(id);
        if (entry) entry.loading = false;
      }
      detailControllers.clear();
      saveView();
      if (!leavingToTerminal) rememberStandaloneBoard(true);
      releaseHeld();
      renderList();
    } else {
      leavingToTerminal = false;
      rememberStandaloneBoard(true);
      scheduleViewportSync([160], { forcePin: true });
      sseErrorCount = 0;
      void fetchThreads(false);
      void fetchQuota(false, { respectCooldown: true });
      connectEventStream();
    }
    considerRead(false);
  });

  rememberStandaloneBoard(true);
  armBackGuard();
  syncViewport();
  installEdgeDiagnostics();
  restoreView = readView();
  if (restoreView) activeFilter = restoreView.filter;
  syncComposerState();
  void fetchThreads(false);
  void fetchQuota(false);
  void fetchAGYAccounts().catch(() => null);
  connectEventStream();
  window.setInterval(() => {
    if (document.hidden) return;
    refreshSyncLabel();
  }, 15000);
})();
