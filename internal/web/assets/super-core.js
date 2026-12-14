// Super board core: pure formatting/rendering helpers plus DOM builders for
// the /_super/ page (super.js), which the terminal also shows in its Super
// overlay. The Go gateway prepends this file to super.js, so it must stay a
// self-contained classic script.
(function (root) {
  "use strict";

  // A thread carries two independent flags: working (Super or a thread pane
  // is on it; the system sets and clears it) and done (the user's own
  // archive, set on the board only). The list filters by either.
  const FILTER_LABELS = { active: "活跃", working: "进行中", done: "Done" };
  const WORKING_LABEL = FILTER_LABELS.working;
  const URL_SOURCE = "https?:\\/\\/[^\\s<>\"'`\\u0000\\u007f-\\uffff]+";
  const URL_RE = new RegExp(URL_SOURCE, "gi");
  const TRAILING_PUNCT_RE = /[.,;:!?\]】）》」』”’"'。，；：！？、…*_~]$/;
  const WEEKDAYS = ["周日", "周一", "周二", "周三", "周四", "周五", "周六"];
  const AVATAR_TONES = 6;

  // ---------------------------------------------------------------------------
  // Escaping and inline rendering. Every rendered string is built from escaped
  // text; only fixed tags and http(s) hrefs are ever emitted.
  // ---------------------------------------------------------------------------

  function escapeHTML(value) {
    return String(value ?? "")
      .replaceAll("&", "&amp;")
      .replaceAll("<", "&lt;")
      .replaceAll(">", "&gt;")
      .replaceAll('"', "&quot;")
      .replaceAll("'", "&#39;");
  }

  function splitTrailingPunct(url) {
    let end = url.length;
    let parensCounted = false;
    let opens = 0;
    let closes = 0;
    while (end > 0) {
      const ch = url[end - 1];
      if (ch === ")") {
        if (!parensCounted) {
          parensCounted = true;
          for (let i = 0; i < end; i += 1) {
            const c = url[i];
            if (c === "(") opens += 1;
            else if (c === ")") closes += 1;
          }
        }
        if (closes > opens) {
          closes -= 1;
          end -= 1;
          continue;
        }
        break;
      }
      if (TRAILING_PUNCT_RE.test(ch)) { end -= 1; continue; }
      break;
    }
    return [url.slice(0, end), url.slice(end)];
  }

  function isWhitespaceAt(str, idx) {
    const code = str.charCodeAt(idx);
    if (code === 32 || code === 9 || code === 10 || code === 13 || code === 12 || code === 11) return true;
    return code >= 160 && /\s/.test(str[idx]);
  }

  // Strictly O(N) replacement for /\[([^\]\n]+)\]\(([^)\s]+)\)/g so adversarial
  // unclosed bracket / paren sequences cannot trigger quadratic regex scans.
  function replaceMarkdownLinks(text, replacer) {
    const s = String(text ?? "");
    const len = s.length;
    if (len < 5 || !s.includes("[")) return s;
    let out = "";
    let outPos = 0;
    let scan = 0;
    let scannedUrlStop = -1;
    while (scan < len) {
      const open = s.indexOf("[", scan);
      if (open < 0) break;
      let closeBracket = open + 1;
      while (closeBracket < len) {
        const ch = s[closeBracket];
        if (ch === "]" || ch === "\n") break;
        closeBracket += 1;
      }
      if (closeBracket >= len) break;
      if (s[closeBracket] === "\n" || closeBracket === open + 1 || s[closeBracket + 1] !== "(") {
        scan = closeBracket + 1;
        continue;
      }
      const urlStart = closeBracket + 2;
      if (urlStart >= len) break;
      let urlEnd;
      if (urlStart < scannedUrlStop) {
        // Already proved every char in [urlStart, scannedUrlStop) is non-')' and non-\s,
        // and scannedUrlStop is either EOF or whitespace -> cannot form a valid URL.
        urlEnd = scannedUrlStop;
      } else {
        urlEnd = urlStart;
        while (urlEnd < len && s[urlEnd] !== ")" && !isWhitespaceAt(s, urlEnd)) {
          urlEnd += 1;
        }
      }
      if (urlEnd < len && s[urlEnd] === ")" && urlEnd > urlStart) {
        const whole = s.slice(open, urlEnd + 1);
        const label = s.slice(open + 1, closeBracket);
        const url = s.slice(urlStart, urlEnd);
        out += s.slice(outPos, open) + replacer(whole, label, url);
        outPos = urlEnd + 1;
        scan = urlEnd + 1;
      } else {
        if (urlEnd >= len || isWhitespaceAt(s, urlEnd)) {
          if (urlEnd > scannedUrlStop) scannedUrlStop = urlEnd;
        }
        scan = urlStart;
      }
    }
    if (outPos === 0) return s;
    return out + s.slice(outPos);
  }

  function isSafeHref(url) {
    return /^https?:\/\/[^\s<>"'`]+$/i.test(url);
  }

  function linkHTML(url, labelHTML) {
    return `<a href="${escapeHTML(url)}" target="_blank" rel="noopener noreferrer">${labelHTML}</a>`;
  }

  // ---------------------------------------------------------------------------
  // Local files, media, images and reports. Any readable local absolute path
  // (excluding sensitive credential/system paths) renders as a thumbnail,
  // native player, report drawer, or download chip via <api_base>/{image,file,report}.
  // Remote, data:, blob: and javascript: references never become local media
  // sources, so a message can neither make the board fetch elsewhere nor run script.
  // ---------------------------------------------------------------------------

  const SUPER_CONFIG = (typeof root !== "undefined" && root && root.__SUPER_CONFIG__) || {};
  const BASE_PATH = typeof SUPER_CONFIG.base_path === "string" && SUPER_CONFIG.base_path && SUPER_CONFIG.base_path !== "/"
    ? SUPER_CONFIG.base_path.replace(/\/+$/, "")
    : "";
  const API_BASE = typeof SUPER_CONFIG.api_base === "string" && SUPER_CONFIG.api_base
    ? SUPER_CONFIG.api_base.replace(/\/+$/, "")
    : `${BASE_PATH}/api`;
  const IMAGE_API = `${API_BASE}/image`;
  const FILE_API = `${API_BASE}/file`;
  const REPORT_API = `${API_BASE}/report`;
  const IMAGE_EXT_RE = /\.(?:png|jpe?g|webp|gif)$/i;
  const VIDEO_EXT_RE = /\.(?:mp4|webm|mov|m4v|ogv)$/i;
  const AUDIO_EXT_RE = /\.(?:mp3|wav|ogg|oga|m4a|flac|aac|opus)$/i;
  const SENSITIVE_PATH_SEG_RE = /(?:^|\/)\.(?:ssh|gnupg|aws|kube|netrc|git-credentials|npmrc|pypirc|pgpass)(?:\/|$)/i;
  const SENSITIVE_SYS_PATH_RE = /^\/(?:(?:private\/)?etc|proc|sys|dev)(?:\/|$)/i;
  const APP_ROUTE_PREFIX_RE = /^\/(?:api|_herdr|assets)(?:\/|$)/i;
  const DEFAULT_IMAGE_ROOTS = Object.freeze(
    Array.isArray(SUPER_CONFIG.image_roots) && SUPER_CONFIG.image_roots.length
      ? SUPER_CONFIG.image_roots.slice()
      : [
          "/home/alice/super/threads",
          "/home/alice/super/context",
          "/home/alice/super/state/media",
        ]
  );
  const DEFAULT_REPORT_ROOTS = Object.freeze(
    Array.isArray(SUPER_CONFIG.report_roots) && SUPER_CONFIG.report_roots.length
      ? SUPER_CONFIG.report_roots.slice()
      : []
  );
  const IMAGE_ICON = '<svg class="sv-ico sv-imgref-ico" viewBox="0 0 24 24" aria-hidden="true" focusable="false"><rect x="3.5" y="4.5" width="17" height="15" rx="2.5"/><circle cx="9" cy="10" r="1.6"/><path d="m20.5 15.5-4.6-4.6a1.5 1.5 0 0 0-2.1 0L5.5 19.3"/></svg>';
  const VIDEO_ICON = '<svg class="sv-ico sv-fileref-ico" viewBox="0 0 24 24" aria-hidden="true" focusable="false"><rect x="3" y="5" width="14" height="14" rx="2.2"/><path d="m17 10 4-2.5v9L17 14"/></svg>';
  const AUDIO_ICON = '<svg class="sv-ico sv-fileref-ico" viewBox="0 0 24 24" aria-hidden="true" focusable="false"><path d="M9 18V6l11-2v12"/><circle cx="6.5" cy="18" r="2.5"/><circle cx="17.5" cy="16" r="2.5"/></svg>';
  const DOWNLOAD_ICON = '<svg class="sv-ico sv-fileref-ico" viewBox="0 0 24 24" aria-hidden="true" focusable="false"><path d="M12 4v11m0 0-4-4m4 4 4-4M5 19h14"/></svg>';
  // ![alt](dest "title"), dest optionally in <angle brackets>.
  const MD_IMAGE_RE = /!\[([^\]\n]{0,300})\]\(\s*(<[^<>\n]{1,1024}>|[^\s()<>]{1,1024})(?:\s+(?:"[^"\n]*"|'[^'\n]*'))?\s*\)/g;
  // Local references in prose (images, video/audio media, and .md reports): a token
  // that starts with a path marker (file://, /, ~/, ./, ../ or a dir/) and ends in a
  // supported extension at a word boundary. Bounded and anchored so long lines stay linear.
  const BARE_LOCAL_RE = /(^|[^A-Za-z0-9_.~/\\%+@-])((?:file:\/\/|~\/|\.{1,2}\/|\/|[A-Za-z0-9_.-]{1,64}\/)[^\s<>"'`\u0000()（）[\]【】「」『』《》，。；：！？、|*]{0,400}?\.(?:png|jpe?g|webp|gif|mp4|webm|mov|m4v|ogv|mp3|wav|ogg|oga|m4a|flac|aac|opus|md))(?=$|[^A-Za-z0-9_.~/\\%+@-]|\.(?![A-Za-z0-9_]))/gi;
  // Explicit bare file:/// URIs inside allowed roots (e.g. .glb, .zip, .pdf).
  const BARE_FILE_URI_RE = /(^|[^A-Za-z0-9_.~/\\%+@-])(file:\/\/(?:localhost)?\/[^\s<>"'`\u0000()（）[\]【】「」『』《》，。；：！？、|*]{1,400})(?=$|[^A-Za-z0-9_.~/\\%+@-]|\.(?![A-Za-z0-9_]))/gi;
  const PATH_MARKER_RE = /^(?:file:\/\/|~\/|\.{1,2}\/|\/)/i;
  // A whole token shaped like a relative dir/… path (as BARE_LOCAL_RE reads one).
  const REL_PATH_RE = /^[A-Za-z0-9_.-]{1,64}\/[^\s<>"'`\u0000()（）[\]【】「」『』《》，。；：！？、|*]{0,400}$/;
  // Markdown reports in the same roots open in a drawer (<api_base>/report).
  const REPORT_EXT_RE = /\.md$/i;
  // Explicit standalone "report: <path>" lines may also point to plain-text,
  // JSON, YAML, log, or code artifacts allowed by /api/report.
  const EXPLICIT_REPORT_EXT_RE = /\.(?:md|markdown|txt|log|json|ya?ml|toml|csv|tsv|ini|conf|cfg|sh|py|go|js|ts|sql|xml|html|css)$/i;
  const REPORT_ICON = '<svg class="sv-ico sv-mdref-ico" viewBox="0 0 24 24" aria-hidden="true" focusable="false"><path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8Z"/><path d="M14 3v5h5M9 13h6M9 17h4"/></svg>';
  const REPORT_CARD_ICON = '<svg class="sv-ico sv-report-card-svg" viewBox="0 0 24 24" aria-hidden="true" focusable="false"><path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8Z"/><path d="M14 3v5h5M9 13h6M9 17h4"/></svg>';
  const STANDALONE_REPORT_RE = /^\s*(?:[-*+]\s+)?(?:report|报告)\s*[:：]\s*(.+?)\s*$/i;

  let imageRoots = DEFAULT_IMAGE_ROOTS.slice();
  let reportRoots = DEFAULT_REPORT_ROOTS.length ? DEFAULT_REPORT_ROOTS.map(normalizeAbsPath).filter(Boolean) : null;

  // Normalizes an absolute POSIX path ("." and ".." folded); "" when it is
  // relative, escapes "/" or carries control characters.
  function normalizeAbsPath(path) {
    const raw = String(path ?? "");
    if (!raw.startsWith("/") || raw.length > 4096 || /[\u0000-\u001f\u007f]/.test(raw)) return "";
    const out = [];
    for (const seg of raw.split("/")) {
      if (!seg || seg === ".") continue;
      if (seg === "..") {
        if (!out.length) return "";
        out.pop();
        continue;
      }
      out.push(seg);
    }
    return out.length ? `/${out.join("/")}` : "";
  }

  // Roots come from the gateway (`image_roots` in the threads response).
  function setImageRoots(roots) {
    if (!Array.isArray(roots)) return false;
    const clean = [];
    for (const root of roots) {
      const abs = typeof root === "string" ? normalizeAbsPath(root) : "";
      if (abs && !clean.includes(abs)) clean.push(abs);
    }
    if (!clean.length) return false;
    imageRoots = clean;
    return true;
  }

  function getImageRoots() {
    return imageRoots.slice();
  }

  function setReportRoots(roots) {
    if (roots === null) {
      reportRoots = null;
      return true;
    }
    if (!Array.isArray(roots)) return false;
    const clean = [];
    for (const root of roots) {
      const abs = typeof root === "string" ? normalizeAbsPath(root) : "";
      if (abs && !clean.includes(abs)) clean.push(abs);
    }
    if (!clean.length) return false;
    reportRoots = clean;
    return true;
  }

  function activeReportRoots() {
    return reportRoots && reportRoots.length ? reportRoots : imageRoots;
  }

  function getReportRoots() {
    return activeReportRoots().slice();
  }

  const rootName = (root) => root.slice(root.lastIndexOf("/") + 1);
  const parentDir = (path) => path.slice(0, path.lastIndexOf("/"));

  function baseName(path) {
    const s = String(path ?? "");
    return s.slice(s.lastIndexOf("/") + 1) || s;
  }

  function imageHome(roots = imageRoots) {
    for (const root of roots) {
      const home = root.match(HOME_RE);
      if (home) return home[0];
    }
    return "";
  }

  // Maps a written reference to a local absolute path whose name matches extRe,
  // or "". Accepted: file:///abs, /abs, ~/rel, a shorthand path whose first
  // segment names a known root (threads/…, context/…), and, given a report's
  // folder as baseDir, paths relative to that report. Sensitive credential and
  // system paths are always rejected.
  function resolveRootPath(ref, baseDir, extRe, roots = imageRoots) {
    let raw = String(ref ?? "").trim();
    if (raw.startsWith("<") && raw.endsWith(">")) raw = raw.slice(1, -1).trim();
    if (!raw || raw.length > 4096) return "";
    let path = "";
    let isFileURI = false;
    if (/^file:/i.test(raw)) {
      const m = raw.match(/^file:\/\/(?:localhost)?(\/[^?#]*)(?:#[^?\s]*)?$/i);
      if (!m) return "";
      try {
        path = decodeURIComponent(m[1]);
      } catch {
        return "";
      }
      isFileURI = true;
    } else if (/^[a-z][a-z0-9+.-]*:/i.test(raw) || raw.startsWith("//") || raw.includes("\\")) {
      return "";
    } else if (raw.startsWith("/")) {
      path = raw;
    } else if (raw.startsWith("~/")) {
      const home = imageHome(roots);
      if (!home) return "";
      path = home + raw.slice(1);
    } else {
      const first = raw.split("/", 1)[0];
      const root = raw.includes("/") ? roots.find((r) => rootName(r) === first) : "";
      if (root) path = `${parentDir(root)}/${raw}`;
      else if (baseDir) path = `${baseDir}/${raw}`;
      else return "";
    }
    if (!path || path.endsWith("/")) return "";
    const abs = normalizeAbsPath(path);
    if (!abs || abs.indexOf("/", 1) < 0) return "";
    if (SENSITIVE_PATH_SEG_RE.test(abs) || SENSITIVE_SYS_PATH_RE.test(abs)) return "";
    if (!extRe && !isFileURI && APP_ROUTE_PREFIX_RE.test(abs)) return "";
    if (extRe && !extRe.test(abs)) return "";
    return abs;
  }

  // A previewable local image, or "".
  function resolveImagePath(ref, baseDir = "") {
    return resolveRootPath(ref, baseDir, IMAGE_EXT_RE, imageRoots);
  }

  // A playable local video, or "".
  function resolveVideoPath(ref, baseDir = "") {
    return resolveRootPath(ref, baseDir, VIDEO_EXT_RE, imageRoots);
  }

  // A playable local audio file, or "".
  function resolveAudioPath(ref, baseDir = "") {
    return resolveRootPath(ref, baseDir, AUDIO_EXT_RE, imageRoots);
  }

  // Any non-sensitive local file path (for clickable download links), or "".
  function resolveLocalFilePath(ref, baseDir = "") {
    return resolveRootPath(ref, baseDir, null, imageRoots);
  }

  // A Markdown report the drawer can open, or "".
  function resolveReportPath(ref, baseDir = "") {
    return resolveRootPath(ref, baseDir, REPORT_EXT_RE, activeReportRoots());
  }

  // Prose and code spans need a path marker or a root's name up front, or a
  // plain dir/… path, which only a report's folder (baseDir) can anchor. A
  // bare file name only counts when written as Markdown ![](name) or
  // [label](name).
  function resolveBareRef(token, baseDir, resolve, roots = imageRoots) {
    const raw = String(token ?? "").trim();
    const marked = PATH_MARKER_RE.test(raw) || roots.some((r) => raw.startsWith(`${rootName(r)}/`));
    if (!marked && !REL_PATH_RE.test(raw)) return "";
    return resolve(raw, baseDir);
  }

  function resolveBareImageRef(token, baseDir = "") {
    return resolveBareRef(token, baseDir, resolveImagePath, imageRoots);
  }

  function resolveBareVideoRef(token, baseDir = "") {
    return resolveBareRef(token, baseDir, resolveVideoPath, imageRoots);
  }

  function resolveBareAudioRef(token, baseDir = "") {
    return resolveBareRef(token, baseDir, resolveAudioPath, imageRoots);
  }

  function resolveBareReportRef(token, baseDir = "") {
    return resolveBareRef(token, baseDir, resolveReportPath, activeReportRoots());
  }

  // "t008 / report.md": the report's folder (minus .d) and file name.
  function reportLabel(path) {
    const parts = String(path ?? "").split("/");
    const base = parts.pop() || String(path ?? "");
    const parent = parts.pop() || "";
    return parent ? `${parent.replace(/\.d$/, "")} / ${base}` : base;
  }

  // Formats an absolute report path relative to its allowed root (e.g.
  // "threads/t001.d/herdr-super-plan.md"), falling back to shortCwd / raw path.
  function reportRelativePath(path) {
    const raw = String(path ?? "").trim();
    if (!raw) return "";
    const abs = normalizeAbsPath(raw) || raw;
    const candidates = [...new Set([...activeReportRoots(), ...imageRoots])].sort((a, b) => b.length - a.length);
    for (const r of candidates) {
      if (abs.startsWith(`${r}/`)) {
        const name = rootName(r);
        return name ? `${name}/${abs.slice(r.length + 1)}` : abs.slice(r.length + 1);
      }
    }
    return shortCwd(raw) || raw;
  }

  function reportFileMeta(path) {
    const raw = String(path ?? "").trim();
    const name = baseName(raw);
    const relPath = reportRelativePath(raw);
    const dot = name.lastIndexOf(".");
    const ext = dot > 0 && dot < name.length - 1 ? name.slice(dot + 1).toLowerCase() : "";
    const extBadge = ext ? ext.slice(0, 4).toUpperCase() : "FILE";
    let extTone = "text";
    if (ext === "md" || ext === "markdown") extTone = "md";
    else if (ext === "json" || ext === "yaml" || ext === "yml" || ext === "toml") extTone = "json";
    else if (/^(?:js|mjs|cjs|ts|tsx|jsx|go|py|sh|bash|zsh|css|html|sql|rs|c|h|cc|cpp|swift|kt|java)$/.test(ext)) extTone = "code";
    return { path: raw, name, relPath, ext, extBadge, extTone };
  }

  // Parses standalone "report: /abs/path/foo.md" (or markdown link / backticked
  // path) lines into a resolved report path, or "".
  function parseStandaloneReportLine(line, baseDir = "") {
    const m = String(line ?? "").match(STANDALONE_REPORT_RE);
    if (!m) return "";
    let rhs = m[1].trim().replace(/[。，；！]+$/, "").trim();
    if (!rhs) return "";
    let ref = rhs;
    const coded = rhs.match(/^`([^`\n]+)`$/);
    if (coded) ref = coded[1];
    else {
      const linked = rhs.match(/^\[([^\]\n]+)\]\(([^)\s]+)\)$/);
      if (linked) ref = linked[2];
    }
    return resolveReportPath(ref, baseDir) || resolveRootPath(ref, baseDir, EXPLICIT_REPORT_EXT_RE, activeReportRoots());
  }

  // Extracts unique viewable report paths referenced by a message object or
  // raw Markdown/text string, respecting fenced code blocks and allowed roots.
  function extractReportPaths(input, opts = {}) {
    const extraReports = Array.isArray(opts) ? opts : (Array.isArray(opts?.reports) ? opts.reports : []);
    const baseDir = normalizeAbsPath(!Array.isArray(opts) ? (opts?.baseDir || "") : "");
    const out = [];
    const seen = new Set();
    const push = (p) => {
      const s = String(p ?? "").trim();
      if (s && !seen.has(s)) {
        seen.add(s);
        out.push(s);
      }
    };
    if (input && typeof input === "object" && Array.isArray(input.reports)) {
      for (const r of input.reports) push(r);
    }
    for (const r of extraReports) push(r);
    const rawText = typeof input === "string" ? input : String(input?.text ?? "");
    if (!rawText) return out;
    const lines = rawText.replace(/\r\n?/g, "\n").split("\n");
    let i = 0;
    while (i < lines.length) {
      const line = lines[i];
      const fence = matchFenceStart(line);
      if (fence) {
        i += 1;
        while (i < lines.length && lines[i].trim() !== fence.marker) i += 1;
        if (i < lines.length) i += 1;
        continue;
      }
      const standalone = parseStandaloneReportLine(line, baseDir);
      if (standalone) {
        push(standalone);
        i += 1;
        continue;
      }
      const slots = [];
      const slotReports = new Map();
      const hold = (val, report) => {
        const idx = slots.push(val) - 1;
        if (report) slotReports.set(idx, report);
        return `\u0000${idx}\u0000`;
      };
      const keepCode = (label) => {
        for (const sm of label.matchAll(/\u0000(\d+)\u0000/g)) slotReports.delete(Number(sm[1]));
      };
      let text = line.replace(/\u0000/g, "");
      text = text.replace(/`([^`\n]+)`/g, (_, code) => hold("", resolveBareReportRef(code, baseDir)));
      text = text.replace(MD_IMAGE_RE, (_, alt) => {
        keepCode(alt);
        return hold("");
      });
      text = replaceMarkdownLinks(text, (_, label, url) => {
        keepCode(label);
        if (resolveImagePath(url, baseDir)) return hold("");
        const report = resolveReportPath(url, baseDir);
        return hold("", report);
      });
      URL_RE.lastIndex = 0;
      text = text.replace(URL_RE, () => hold(""));
      text = text.replace(BARE_LOCAL_RE, (whole, lead, token) => {
        if (resolveBareImageRef(token, baseDir)) return lead + hold("");
        const report = resolveBareReportRef(token, baseDir);
        return report ? lead + hold("", report) : whole;
      });
      for (const sm of text.matchAll(/\u0000(\d+)\u0000/g)) {
        const rep = slotReports.get(Number(sm[1]));
        if (rep) push(rep);
      }
      i += 1;
    }
    return out;
  }

  function reportCardHTML(path, opts = {}) {
    const meta = reportFileMeta(path);
    const escPath = escapeHTML(meta.path);
    const extraCls = opts?.extraClass ? ` ${escapeHTML(opts.extraClass)}` : "";
    const actionLabel = opts?.expanded ? "收起" : "查看 / 编辑";
    return `<button type="button" class="sv-report-card${extraCls}" data-report-path="${escPath}" data-sv-report="${escPath}" data-ext="${escapeHTML(meta.extTone)}" title="${escPath}">` +
      `<span class="sv-report-card-ico" aria-hidden="true">${REPORT_CARD_ICON}<span class="sv-report-card-ext">${escapeHTML(meta.extBadge)}</span></span>` +
      `<span class="sv-report-card-meta">` +
        `<span class="sv-report-card-name">${escapeHTML(meta.name)}</span>` +
        `<span class="sv-report-card-path">${escapeHTML(meta.relPath)}</span>` +
      `</span>` +
      `<span class="sv-report-card-action">${escapeHTML(actionLabel)}</span>` +
    "</button>";
  }

  // A report reference: a chip the message node wires to a drawer. Never a
  // link, so nothing here can navigate away or nest inside another link.
  function reportRefHTML(abs, labelHTML) {
    const esc = escapeHTML(abs);
    return `<button type="button" class="sv-mdref" data-sv-report="${esc}" title="${esc}">${REPORT_ICON}<span class="sv-mdref-name">${labelHTML}</span></button>`;
  }

  function bareReportHTML(abs) {
    return reportRefHTML(abs, escapeHTML(reportLabel(abs)));
  }

  function imageURL(abs) {
    return `${IMAGE_API}?path=${encodeURIComponent(abs)}`;
  }

  function fileStreamURL(abs) {
    return `${FILE_API}?path=${encodeURIComponent(abs)}`;
  }

  function fileDownloadURL(abs) {
    return `${FILE_API}?path=${encodeURIComponent(abs)}&download=1`;
  }

  function thumbImageURL(abs, width = 640) {
    if (!abs) return "";
    const base = imageURL(abs);
    const w = Math.round(Number(width) || 0);
    if (!base || !(w > 0)) return base;
    return `${base}&w=${w}`;
  }

  // One per rendered document (a message body or a report): images and media
  // players are queued as references are found and flushed after the block
  // that mentions them; `seen` / `seenMedia` show each item once per document.
  function createMediaContext(baseDir = "", opts = {}) {
    return {
      baseDir: normalizeAbsPath(baseDir),
      seen: new Set(),
      pending: [],
      seenMedia: new Set(),
      pendingMedia: [],
      lazy: Boolean(opts?.lazy),
    };
  }

  function queueImage(media, abs, caption) {
    if (!media || media.seen.has(abs)) return;
    media.seen.add(abs);
    media.pending.push({ abs, caption: String(caption ?? "").replace(/\*\*|~~|`/g, "").trim() });
  }

  function queueMedia(media, kind, abs, caption) {
    if (!media || !abs) return;
    if (!media.seenMedia) media.seenMedia = new Set();
    if (!media.pendingMedia) media.pendingMedia = [];
    if (media.seenMedia.has(abs)) return;
    media.seenMedia.add(abs);
    media.pendingMedia.push({
      kind,
      abs,
      caption: String(caption ?? "").replace(/\*\*|~~|`/g, "").trim(),
    });
  }

  function imageLinkAttrs(abs) {
    const esc = escapeHTML(abs);
    return `href="${escapeHTML(imageURL(abs))}" target="_blank" rel="noopener" data-sv-img="${esc}" title="${esc}"`;
  }

  function imageRefHTML(abs, labelHTML) {
    return `<a class="sv-imgref" ${imageLinkAttrs(abs)}>${IMAGE_ICON}${labelHTML}</a>`;
  }

  function fileRefHTML(abs, labelHTML, kind = "file") {
    const esc = escapeHTML(abs);
    const name = escapeHTML(baseName(abs));
    const dlUrl = escapeHTML(fileDownloadURL(abs));
    const ico = kind === "video" ? VIDEO_ICON : kind === "audio" ? AUDIO_ICON : DOWNLOAD_ICON;
    const cls = kind === "video" ? "sv-fileref is-video" : kind === "audio" ? "sv-fileref is-audio" : "sv-fileref";
    return `<a class="${cls}" href="${dlUrl}" download="${name}" data-sv-file="${esc}" title="${esc}">${ico}<span class="sv-fileref-name">${labelHTML}</span></a>`;
  }

  function mediaCardHTML(item, compact = false) {
    const esc = escapeHTML(item.abs);
    const name = baseName(item.abs);
    const escName = escapeHTML(name);
    const caption = escapeHTML(item.caption || name);
    const streamUrl = escapeHTML(fileStreamURL(item.abs));
    const dlUrl = escapeHTML(fileDownloadURL(item.abs));
    const compactCls = compact ? " is-compact" : "";
    if (item.kind === "video") {
      return `<div class="sv-media-card is-video${compactCls}" data-sv-media="${esc}" data-media-kind="video">` +
        `<video class="sv-video-el" controls playsinline preload="metadata" src="${streamUrl}"></video>` +
        `<div class="sv-media-bar">` +
          `<span class="sv-media-name" title="${esc}">${VIDEO_ICON}<span class="sv-media-label">${caption}</span></span>` +
          `<a class="sv-media-dl" href="${dlUrl}" download="${escName}" data-sv-file="${esc}" title="下载 ${escName}">${DOWNLOAD_ICON}<span>下载</span></a>` +
        `</div></div>`;
    }
    return `<div class="sv-media-card is-audio${compactCls}" data-sv-media="${esc}" data-media-kind="audio">` +
      `<div class="sv-media-bar">` +
        `<span class="sv-media-name" title="${esc}">${AUDIO_ICON}<span class="sv-media-label">${caption}</span></span>` +
        `<a class="sv-media-dl" href="${dlUrl}" download="${escName}" data-sv-file="${esc}" title="下载 ${escName}">${DOWNLOAD_ICON}<span>下载</span></a>` +
      `</div>` +
      `<audio class="sv-audio-el" controls preload="metadata" src="${streamUrl}"></audio>` +
    `</div>`;
  }

  // Recent tail messages stay eager so bottom-pinned streams settle cleanly;
  // earlier history messages use loading="lazy" with a fixed-height frame
  // placeholder (.sv-img.is-lazy) to avoid bursts of historical image fetches.
  // Inline thumbnails request a resized ?w=640 copy while href/data-full-src
  // keep the full-resolution imageURL for full-screen lightbox zoom.
  function thumbHTML(item, lazy = false) {
    const caption = escapeHTML(item.caption || baseName(item.abs));
    const lazyCls = lazy ? " is-lazy" : "";
    const lazyAttr = lazy ? ' loading="lazy"' : "";
    const fullUrl = escapeHTML(imageURL(item.abs));
    const thumbUrl = escapeHTML(thumbImageURL(item.abs, 640));
    return `<a class="sv-img${lazyCls}" ${imageLinkAttrs(item.abs)} data-full-src="${fullUrl}">` +
      `<span class="sv-img-frame"><img class="sv-img-el" src="${thumbUrl}" alt="${caption}"${lazyAttr} decoding="async"></span>` +
      `<span class="sv-img-cap">${caption}</span></a>`;
  }

  // The gallery + inline media players queued since the last flush ("" if none).
  function flushGallery(media, compact = false) {
    if (!media) return "";
    let out = "";
    if (media.pending && media.pending.length) {
      const items = media.pending.splice(0);
      const layout = items.length === 1 ? "single" : items.length <= 3 ? "row" : "grid";
      const lazy = Boolean(media.lazy);
      out += `<div class="sv-gallery${compact ? " is-compact" : ""}" data-layout="${layout}">${items.map((it) => thumbHTML(it, lazy)).join("")}</div>`;
    }
    if (media.pendingMedia && media.pendingMedia.length) {
      const mediaItems = media.pendingMedia.splice(0);
      out += `<div class="sv-media-list${compact ? " is-compact" : ""}">${mediaItems.map((it) => mediaCardHTML(it, compact)).join("")}</div>`;
    }
    return out;
  }

  // Escapes plain prose, turning bare image, media, report, and allowed file://
  // paths into interactive references. A Markdown media embed of a local file
  // leaves no text behind: the thumbnail or player goes to the block gallery alone.
  function plainWithImages(text, media) {
    const slots = [];
    const held = String(text ?? "").replace(/\u0000/g, "").replace(MD_IMAGE_RE, (whole, alt, dest) => {
      const abs = resolveImagePath(dest, media.baseDir);
      if (abs) {
        queueImage(media, abs, alt);
        return `\u0000${slots.push("") - 1}\u0000`;
      }
      const video = resolveVideoPath(dest, media.baseDir);
      if (video) {
        queueMedia(media, "video", video, alt);
        return `\u0000${slots.push("") - 1}\u0000`;
      }
      const audio = resolveAudioPath(dest, media.baseDir);
      if (audio) {
        queueMedia(media, "audio", audio, alt);
        return `\u0000${slots.push("") - 1}\u0000`;
      }
      return whole;
    }).replace(BARE_LOCAL_RE, (whole, lead, token) => {
      const abs = resolveBareImageRef(token, media.baseDir);
      if (abs) {
        queueImage(media, abs, "");
        return `${lead}\u0000${slots.push(imageRefHTML(abs, escapeHTML(token))) - 1}\u0000`;
      }
      const video = resolveBareVideoRef(token, media.baseDir);
      if (video) {
        queueMedia(media, "video", video, "");
        return `${lead}\u0000${slots.push(fileRefHTML(video, escapeHTML(token), "video")) - 1}\u0000`;
      }
      const audio = resolveBareAudioRef(token, media.baseDir);
      if (audio) {
        queueMedia(media, "audio", audio, "");
        return `${lead}\u0000${slots.push(fileRefHTML(audio, escapeHTML(token), "audio")) - 1}\u0000`;
      }
      const report = resolveBareReportRef(token, media.baseDir);
      return report ? `${lead}\u0000${slots.push(bareReportHTML(report)) - 1}\u0000` : whole;
    }).replace(BARE_FILE_URI_RE, (whole, lead, token) => {
      const file = resolveLocalFilePath(token, media.baseDir);
      return file ? `${lead}\u0000${slots.push(fileRefHTML(file, escapeHTML(baseName(file)), "file")) - 1}\u0000` : whole;
    });
    return escapeHTML(held).replace(/\u0000(\d+)\u0000/g, (_, idx) => slots[Number(idx)] ?? "");
  }

  // Plain text with auto-linked http(s) URLs; newlines are preserved for
  // `white-space: pre-wrap` containers. Local image paths become references
  // with their thumbnails appended, unless opts.gallery is false or the
  // caller owns opts.media.
  function renderSafeRichText(raw, opts = {}) {
    const media = opts.media || createMediaContext(opts.baseDir, opts);
    const src = String(raw ?? "");
    URL_RE.lastIndex = 0;
    let out = "";
    let last = 0;
    let match;
    while ((match = URL_RE.exec(src)) !== null) {
      out += plainWithImages(src.slice(last, match.index), media);
      const [url, suffix] = splitTrailingPunct(match[0]);
      out += isSafeHref(url) ? linkHTML(url, escapeHTML(url)) : escapeHTML(url);
      out += escapeHTML(suffix);
      last = match.index + match[0].length;
    }
    out += plainWithImages(src.slice(last), media);
    if (opts.media || opts.gallery === false) return out;
    const gallery = flushGallery(media);
    return gallery ? out.replace(/\s+$/, "") + gallery : out;
  }

  function renderEmphasis(escaped) {
    return escaped
      .replace(/\*\*(?=\S)([^*\n]*?\S)\*\*/g, "<strong>$1</strong>")
      .replace(/(^|[^\w_])__(?=\S)([^_\n]*?\S)__(?![\w_])/g, "$1<strong>$2</strong>")
      .replace(/~~([^~\n]+?)~~/g, "<del>$1</del>")
      .replace(/(^|[^\w*])\*([^*\s](?:[^*\n]*?[^*\s])?)\*(?![\w*])/g, "$1<em>$2</em>")
      .replace(/(^|[^\w_])_([^_\s](?:[^_\n]*?[^_\s])?)_(?![\w_])/g, "$1<em>$2</em>");
  }

  // Lightweight inline Markdown: `code`, **bold**, *em*, ~~del~~, [label](https://…),
  // ![alt](local image), bare URLs and bare local image / report paths. Tokens
  // are parked in NUL-delimited slots before escaping so their contents never
  // get re-interpreted. Images go to `media` for the caller to flush after the
  // block; without one they are appended as a gallery here. Report paths
  // become chips (reportRefHTML) for the message node to wire up.
  function renderInline(raw, media) {
    const ctx = media || createMediaContext();
    const slots = [];
    const slotImages = new Map();
    const slotMedia = new Map();
    // Code spans that hold just a report path: chips, unless they end up in
    // a link label (a chip never nests inside a link).
    const slotReports = new Map();
    const hold = (html, image, mediaItem) => {
      const idx = slots.push(html) - 1;
      if (image) slotImages.set(idx, image);
      if (mediaItem) slotMedia.set(idx, mediaItem);
      return `\u0000${idx}\u0000`;
    };
    const keepCode = (label) => {
      for (const m of label.matchAll(/\u0000(\d+)\u0000/g)) slotReports.delete(Number(m[1]));
    };
    const plainCaption = (label) => {
      const s = String(label ?? "");
      return s.includes("\u0000") ? "" : s;
    };
    let text = String(raw ?? "").replace(/\u0000/g, "");
    text = text.replace(/`([^`\n]+)`/g, (_, code) => {
      // A code span holding just an image or media path keeps its text and
      // queues its preview; one holding just a report path becomes its chip;
      // anything else in code stays literal.
      const report = resolveBareReportRef(code, ctx.baseDir);
      if (report) slotReports.set(slots.length, report);
      const abs = resolveBareImageRef(code, ctx.baseDir);
      if (abs) return hold(`<code>${escapeHTML(code)}</code>`, { abs, caption: "" });
      const video = resolveBareVideoRef(code, ctx.baseDir);
      if (video) return hold(`<code>${escapeHTML(code)}</code>`, null, { kind: "video", abs: video, caption: "" });
      const audio = resolveBareAudioRef(code, ctx.baseDir);
      if (audio) return hold(`<code>${escapeHTML(code)}</code>`, null, { kind: "audio", abs: audio, caption: "" });
      return hold(`<code>${escapeHTML(code)}</code>`);
    });
    text = text.replace(MD_IMAGE_RE, (_, alt, dest) => {
      keepCode(alt);
      const abs = resolveImagePath(dest, ctx.baseDir);
      if (abs) return hold("", { abs, caption: alt });
      const video = resolveVideoPath(dest, ctx.baseDir);
      if (video) return hold("", null, { kind: "video", abs: video, caption: alt });
      const audio = resolveAudioPath(dest, ctx.baseDir);
      if (audio) return hold("", null, { kind: "audio", abs: audio, caption: alt });
      // Not local embeddable media: never an <img>. A web image stays a plain link.
      const target = dest.replace(/^<([\s\S]*)>$/, "$1").trim();
      const label = escapeHTML(alt.trim() || target);
      return hold(isSafeHref(target) ? linkHTML(target, label) : label);
    });
    text = replaceMarkdownLinks(text, (_, label, url) => {
      keepCode(label);
      const labelHTML = renderEmphasis(escapeHTML(label));
      const abs = resolveImagePath(url, ctx.baseDir);
      if (abs) return hold(imageRefHTML(abs, labelHTML), { abs, caption: label });
      const report = resolveReportPath(url, ctx.baseDir);
      if (report) return hold(reportRefHTML(report, labelHTML));
      const video = resolveVideoPath(url, ctx.baseDir);
      if (video) return hold(fileRefHTML(video, labelHTML, "video"), null, { kind: "video", abs: video, caption: plainCaption(label) });
      const audio = resolveAudioPath(url, ctx.baseDir);
      if (audio) return hold(fileRefHTML(audio, labelHTML, "audio"), null, { kind: "audio", abs: audio, caption: plainCaption(label) });
      const localFile = resolveLocalFilePath(url, ctx.baseDir);
      if (localFile) return hold(fileRefHTML(localFile, labelHTML, "file"));
      return hold(isSafeHref(url) ? linkHTML(url, labelHTML) : labelHTML);
    });
    URL_RE.lastIndex = 0;
    text = text.replace(URL_RE, (whole) => {
      const [url, suffix] = splitTrailingPunct(whole);
      return (isSafeHref(url) ? hold(linkHTML(url, escapeHTML(url))) : url) + suffix;
    });
    text = text.replace(BARE_LOCAL_RE, (whole, lead, token) => {
      const abs = resolveBareImageRef(token, ctx.baseDir);
      if (abs) return lead + hold(imageRefHTML(abs, escapeHTML(token)), { abs, caption: "" });
      const video = resolveBareVideoRef(token, ctx.baseDir);
      if (video) return lead + hold(fileRefHTML(video, escapeHTML(token), "video"), null, { kind: "video", abs: video, caption: "" });
      const audio = resolveBareAudioRef(token, ctx.baseDir);
      if (audio) return lead + hold(fileRefHTML(audio, escapeHTML(token), "audio"), null, { kind: "audio", abs: audio, caption: "" });
      const report = resolveBareReportRef(token, ctx.baseDir);
      return report ? lead + hold(bareReportHTML(report)) : whole;
    });
    text = text.replace(BARE_FILE_URI_RE, (whole, lead, token) => {
      const localFile = resolveLocalFilePath(token, ctx.baseDir);
      return localFile ? lead + hold(fileRefHTML(localFile, escapeHTML(baseName(localFile)), "file")) : whole;
    });
    for (const [idx, report] of slotReports) slots[idx] = bareReportHTML(report);
    // Queue images & media in reading order (slots nest: a link label may hold code).
    const visit = (str) => {
      for (const m of str.matchAll(/\u0000(\d+)\u0000/g)) {
        const idx = Number(m[1]);
        visit(slots[idx] ?? "");
        const image = slotImages.get(idx);
        if (image) queueImage(ctx, image.abs, image.caption);
        const mediaItem = slotMedia.get(idx);
        if (mediaItem) queueMedia(ctx, mediaItem.kind, mediaItem.abs, mediaItem.caption);
      }
    };
    visit(text);
    let html = renderEmphasis(escapeHTML(text));
    for (let guard = 0; guard < 4 && html.includes("\u0000"); guard += 1) {
      html = html.replace(/\u0000(\d+)\u0000/g, (_, idx) => slots[Number(idx)] ?? "");
    }
    html = html.replace(/\u0000/g, "");
    return media ? html : html + flushGallery(ctx);
  }

  // ---------------------------------------------------------------------------
  // Block Markdown (reports and Super messages).
  // ---------------------------------------------------------------------------

  const HEADING_RE = /^\s{0,3}(#{1,6})[ \t]+(.+)$/;
  const HR_RE = /^\s{0,3}([-*_])(?:\s*\1){2,}\s*$/;
  const LIST_RE = /^(\s*)([-*+]|\d{1,9}[.)])\s+(.*)$/;
  const QUOTE_RE = /^\s{0,3}>\s?/;
  const MAX_QUOTE_DEPTH = 16;

  // Linear, non-backtracking fenced code start matcher (0-3 leading spaces/tabs
  // + ``` or ~~~; backtick fences reject backticks inside the info string).
  function matchFenceStart(line) {
    const s = String(line ?? "");
    let i = 0;
    while (i < 3 && i < s.length && (s[i] === " " || s[i] === "\t")) i += 1;
    const ch = s[i];
    if (ch !== "`" && ch !== "~") return null;
    if (s[i + 1] !== ch || s[i + 2] !== ch) return null;
    const rest = s.slice(i + 3);
    if (ch === "`" && rest.includes("`")) return null;
    return { marker: ch === "`" ? "```" : "~~~", info: rest.trim() };
  }

  function trimHeadingText(raw) {
    const s = String(raw ?? "");
    let end = s.length;
    while (end > 0 && (s[end - 1] === " " || s[end - 1] === "\t")) end -= 1;
    let hashStart = end;
    while (hashStart > 0 && s[hashStart - 1] === "#") hashStart -= 1;
    if (hashStart < end && (hashStart === 0 || s[hashStart - 1] === " " || s[hashStart - 1] === "\t")) {
      end = hashStart;
      while (end > 0 && (s[end - 1] === " " || s[end - 1] === "\t")) end -= 1;
    }
    return s.slice(0, end);
  }

  function splitTableRow(line) {
    const trimmed = line.trim().replace(/^\|/, "").replace(/\|$/, "");
    return trimmed.split("|").map((cell) => cell.trim());
  }

  function isTableDivider(line) {
    const trimmed = line.trim();
    if (!trimmed.includes("|")) return false;
    const cells = splitTableRow(trimmed);
    return cells.length > 0 && cells.every((c) => /^:?-+:?$/.test(c));
  }

  function isBlockStart(line) {
    return Boolean(matchFenceStart(line)) || HEADING_RE.test(line) || HR_RE.test(line) || LIST_RE.test(line) || QUOTE_RE.test(line);
  }

  function indentWidth(ws) {
    return ws.replace(/\t/g, "    ").length;
  }

  function renderListItem(content, media) {
    const task = content.match(/^\[([ xX])\]\s+(.*)$/);
    if (task) {
      const done = task[1] !== " ";
      return `<span class="sv-task${done ? " is-done" : ""}" aria-hidden="true"></span>${renderInline(task[2], media)}`;
    }
    return renderInline(content, media);
  }

  function renderList(lines, start, media) {
    // Collect the contiguous list region: list lines plus indented continuation
    // lines. Blank lines end the list unless the next line continues it.
    const items = [];
    let i = start;
    while (i < lines.length) {
      const line = lines[i];
      const m = line.match(LIST_RE);
      if (m) {
        items.push({ indent: indentWidth(m[1]), ordered: /\d/.test(m[2]), num: parseInt(m[2], 10), parts: [m[3]] });
        i += 1;
        continue;
      }
      if (!line.trim()) {
        const next = lines[i + 1];
        if (next !== undefined && LIST_RE.test(next)) { i += 1; continue; }
        break;
      }
      if (items.length && /^\s+\S/.test(line) && !isBlockStart(line.trimStart())) {
        items[items.length - 1].parts.push(line.trim());
        i += 1;
        continue;
      }
      if (items.length && !isBlockStart(line) && !line.includes("|")) {
        // Lazy continuation of the previous item's paragraph.
        items[items.length - 1].parts.push(line.trim());
        i += 1;
        continue;
      }
      break;
    }

    let html = "";
    const stack = [];
    const openList = (item) => {
      const tag = item.ordered ? "ol" : "ul";
      const startAttr = item.ordered && item.num > 1 ? ` start="${item.num}"` : "";
      html += `<${tag}${startAttr}>`;
      stack.push({ tag, indent: item.indent });
    };
    for (const item of items) {
      while (stack.length && item.indent < stack[stack.length - 1].indent) {
        html += `</li></${stack.pop().tag}>`;
      }
      const top = stack[stack.length - 1];
      if (!top) {
        openList(item);
      } else if (item.indent > top.indent) {
        openList(item);
      } else if ((item.ordered ? "ol" : "ul") !== top.tag) {
        html += `</li></${stack.pop().tag}>`;
        openList(item);
      } else {
        html += "</li>";
      }
      html += `<li>${item.parts.map((part) => renderListItem(part, media)).join("<br>")}${flushGallery(media)}`;
    }
    while (stack.length) html += `</li></${stack.pop().tag}>`;
    return { html, next: i };
  }

  function renderPlainParagraphs(lines, inline, media) {
    const out = [];
    let i = 0;
    while (i < lines.length) {
      if (!lines[i].trim()) { i += 1; continue; }
      const para = [];
      while (i < lines.length && lines[i].trim()) {
        para.push(lines[i]);
        i += 1;
      }
      const body = para.map(inline).join("<br>");
      const gallery = flushGallery(media);
      if (body.replace(/<br>/g, "").trim()) out.push(`<p>${body}</p>${gallery}`);
      else if (gallery) out.push(gallery);
    }
    return out.join("\n");
  }

  // opts.baseDir: folder of the report being rendered, for relative image
  // paths. opts.media: shared media context (nested blocks reuse it).
  function renderSafeMarkdownInternal(raw, opts = {}) {
    const media = opts.media || createMediaContext(opts.baseDir, opts);
    const depth = Number(opts.depth) || 0;
    const inline = (text) => renderInline(text, media);
    const lines = String(raw ?? "").replace(/\r\n?/g, "\n").split("\n");
    const out = [];
    let i = 0;
    while (i < lines.length) {
      const line = lines[i];

      const fence = matchFenceStart(line);
      if (fence) {
        const buf = [];
        i += 1;
        while (i < lines.length && lines[i].trim() !== fence.marker) {
          buf.push(lines[i]);
          i += 1;
        }
        const closed = i < lines.length;
        if (closed) i += 1;
        const language = /^[\w+-]{1,20}$/.test(fence.info) ? fence.info.toLowerCase() : "";
        const lang = language ? ` data-lang="${language}"` : "";
        const code = `<div class="sv-code"${lang}><pre><code>${escapeHTML(buf.join("\n"))}</code></pre></div>`;
        out.push(closed && language === "mermaid" ? `<div class="sv-mermaid">${code}</div>` : code);
        continue;
      }

      if (!line.trim()) { i += 1; continue; }

      if (HR_RE.test(line)) {
        out.push("<hr>");
        i += 1;
        continue;
      }

      const heading = line.match(HEADING_RE);
      if (heading) {
        const level = Math.min(heading[1].length, 4);
        out.push(`<h${level}>${inline(trimHeadingText(heading[2]))}</h${level}>${flushGallery(media)}`);
        i += 1;
        continue;
      }

      if (line.includes("|") && i + 1 < lines.length && isTableDivider(lines[i + 1])) {
        const headers = splitTableRow(line);
        const aligns = splitTableRow(lines[i + 1]).map((c) => (/^:-+:$/.test(c) ? "center" : /-:$/.test(c) ? "right" : ""));
        i += 2;
        const rows = [];
        while (i < lines.length && lines[i].trim() && lines[i].includes("|")) {
          rows.push(splitTableRow(lines[i]));
          i += 1;
        }
        const cell = (tag, value, idx) => {
          const align = aligns[idx] ? ` class="al-${aligns[idx]}"` : "";
          return `<${tag}${align}>${inline(value)}${flushGallery(media, true)}</${tag}>`;
        };
        const thead = `<thead><tr>${headers.map((h, idx) => cell("th", h, idx)).join("")}</tr></thead>`;
        const tbody = `<tbody>${rows.map((r) => `<tr>${headers.map((_, idx) => cell("td", r[idx] ?? "", idx)).join("")}</tr>`).join("")}</tbody>`;
        out.push(`<div class="sv-table"><table>${thead}${tbody}</table></div>`);
        continue;
      }

      if (QUOTE_RE.test(line)) {
        const buf = [];
        while (i < lines.length && QUOTE_RE.test(lines[i])) {
          buf.push(lines[i].replace(QUOTE_RE, ""));
          i += 1;
        }
        if (depth >= MAX_QUOTE_DEPTH) {
          const plain = renderPlainParagraphs(buf, inline, media);
          if (plain) out.push(plain);
        } else {
          out.push(`<blockquote>${renderSafeMarkdownInternal(buf.join("\n"), { media, depth: depth + 1 })}</blockquote>`);
        }
        continue;
      }

      if (LIST_RE.test(line)) {
        const list = renderList(lines, i, media);
        out.push(list.html);
        i = list.next;
        continue;
      }

      const para = [];
      while (i < lines.length && lines[i].trim() && !isBlockStart(lines[i]) &&
        !(lines[i].includes("|") && i + 1 < lines.length && isTableDivider(lines[i + 1]))) {
        para.push(lines[i]);
        i += 1;
      }
      if (!para.length) {
        // Defensive: an unrecognised block start must still advance.
        para.push(lines[i]);
        i += 1;
      }
      const body = para.map(inline).join("<br>");
      const gallery = flushGallery(media);
      // A paragraph of nothing but ![](…) images is just its gallery (or
      // nothing, when each was already shown earlier in the document).
      if (body.replace(/<br>/g, "").trim()) out.push(`<p>${body}</p>${gallery}`);
      else if (gallery) out.push(gallery);
    }
    return out.join("\n");
  }

  function renderSafeMarkdown(raw, opts = {}) {
    try {
      return renderSafeMarkdownInternal(raw, opts);
    } catch {
      const text = String(raw ?? "");
      return text ? `<p>${escapeHTML(text).replace(/\r\n?/g, "\n").replace(/\n/g, "<br>")}</p>` : "";
    }
  }

  // ---------------------------------------------------------------------------
  // Time formatting (always Asia/Shanghai, UTC+8, independent of host/browser TZ).
  // ---------------------------------------------------------------------------

  const BEIJING_OFFSET_MS = 8 * 60 * 60 * 1000;
  const BARE_LOCAL_TS_RE = /^(\d{4})-(\d{2})-(\d{2})[ T](\d{2}):(\d{2})(?::(\d{2})(?:\.(\d{1,3}))?)?$/;
  const SPACE_ISO_TZ_RE = /^(\d{4}-\d{2}-\d{2}) (\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:?\d{2}))$/i;

  function pad2(n) {
    return String(n).padStart(2, "0");
  }

  function parseTime(input) {
    if (input === null || input === undefined || input === "") return null;
    if (input instanceof Date) return Number.isNaN(input.getTime()) ? null : input;
    if (typeof input === "number") return Number.isFinite(input) ? new Date(input) : null;
    const raw = String(input).trim();
    if (!raw) return null;
    // Bare "YYYY-MM-DD HH:MM(:SS)" without offset is interpreted as Beijing time (+08:00).
    const bare = raw.match(BARE_LOCAL_TS_RE);
    if (bare) {
      const y = Number(bare[1]);
      const mo = Number(bare[2]);
      const d = Number(bare[3]);
      const h = Number(bare[4]);
      const mi = Number(bare[5]);
      const s = Number(bare[6] || "0");
      const ms = Number((bare[7] || "").padEnd(3, "0") || "0");
      const utcMs = Date.UTC(y, mo - 1, d, h, mi, s, ms) - BEIJING_OFFSET_MS;
      const shifted = new Date(utcMs + BEIJING_OFFSET_MS);
      if (
        shifted.getUTCFullYear() !== y ||
        shifted.getUTCMonth() !== mo - 1 ||
        shifted.getUTCDate() !== d ||
        shifted.getUTCHours() !== h ||
        shifted.getUTCMinutes() !== mi ||
        shifted.getUTCSeconds() !== s
      ) return null;
      return new Date(utcMs);
    }
    const normalized = raw.replace(SPACE_ISO_TZ_RE, "$1T$2");
    const date = new Date(normalized);
    return Number.isNaN(date.getTime()) ? null : date;
  }

  function beijingParts(input) {
    const date = parseTime(input);
    if (!date) return null;
    const bj = new Date(date.getTime() + BEIJING_OFFSET_MS);
    return {
      ms: date.getTime(),
      year: bj.getUTCFullYear(),
      month: bj.getUTCMonth() + 1,
      day: bj.getUTCDate(),
      hour: bj.getUTCHours(),
      minute: bj.getUTCMinutes(),
      second: bj.getUTCSeconds(),
      weekday: bj.getUTCDay(),
    };
  }

  function beijingDayDiff(p, nowP) {
    const a = Date.UTC(p.year, p.month - 1, p.day);
    const b = Date.UTC(nowP.year, nowP.month - 1, nowP.day);
    return Math.round((b - a) / 86400000);
  }

  function clockParts(p) {
    return `${pad2(p.hour)}:${pad2(p.minute)}`;
  }

  // Compact list time in Beijing Time: 刚刚 / N分钟前 / 02:38 / 昨天 / 11月26日 / 2025/11/26.
  function formatRelativeTime(iso, nowMs = Date.now()) {
    const p = beijingParts(iso);
    if (!p) return iso ? String(iso) : "";
    const nowP = beijingParts(nowMs) || beijingParts(Date.now());
    const diffSec = Math.floor((nowP.ms - p.ms) / 1000);
    if (diffSec < 60 && diffSec > -60) return "刚刚";
    if (diffSec >= 60 && diffSec < 3600) return `${Math.floor(diffSec / 60)}分钟前`;
    const days = beijingDayDiff(p, nowP);
    if (days === 0) return clockParts(p);
    if (days === 1) return "昨天";
    if (p.year === nowP.year) return `${p.month}月${p.day}日`;
    return `${p.year}/${p.month}/${p.day}`;
  }

  function formatClock(iso) {
    const p = beijingParts(iso);
    return p ? clockParts(p) : "";
  }

  function formatFullTime(iso) {
    const p = beijingParts(iso);
    if (!p) return "";
    return `${p.year}-${pad2(p.month)}-${pad2(p.day)} ${clockParts(p)}:${pad2(p.second)}`;
  }

  // Message bubble time in Beijing Time:
  // - Today: HH:MM
  // - Earlier this year: MM-DD HH:MM
  // - Other years: YYYY-MM-DD HH:MM
  function formatMessageTime(iso, nowMs = Date.now()) {
    const p = beijingParts(iso);
    if (!p) return "";
    const nowP = beijingParts(nowMs) || beijingParts(Date.now());
    if (p.year === nowP.year && p.month === nowP.month && p.day === nowP.day) {
      return clockParts(p);
    }
    if (p.year === nowP.year) {
      return `${pad2(p.month)}-${pad2(p.day)} ${clockParts(p)}`;
    }
    return `${p.year}-${pad2(p.month)}-${pad2(p.day)} ${clockParts(p)}`;
  }

  function dayKey(iso) {
    const p = beijingParts(iso);
    return p ? `${p.year}-${pad2(p.month)}-${pad2(p.day)}` : "";
  }

  function formatDayLabel(iso, nowMs = Date.now()) {
    const p = beijingParts(iso);
    if (!p) return "";
    const nowP = beijingParts(nowMs) || beijingParts(Date.now());
    const days = beijingDayDiff(p, nowP);
    if (days === 0) return "今天";
    if (days === 1) return "昨天";
    const base = `${p.month}月${p.day}日 ${WEEKDAYS[p.weekday]}`;
    return p.year === nowP.year ? base : `${p.year}年${base}`;
  }

  // ---------------------------------------------------------------------------
  // Thread data helpers.
  // ---------------------------------------------------------------------------

  const VISIBLE_ROLES = new Set(["user", "incoming", "super"]);

  function isVisibleRole(role) {
    return VISIBLE_ROLES.has(String(role ?? "").trim());
  }

  const CARD_SWIPE_ACTION_WIDTH = 144;
  const CARD_SWIPE_LOCK_DX = 10;
  const CARD_SWIPE_ABORT_DY = 10;
  const CARD_SWIPE_FLICK_VX = 0.38;

  function cardSwipeMetrics(width) {
    const actionWidth = CARD_SWIPE_ACTION_WIDTH;
    const effectiveW = Math.max(240, Number(width) || 360);
    const openSnap = 64;
    const fullThreshold = Math.round(Math.max(actionWidth + 58, Math.min(248, effectiveW * 0.56)));
    const maxPull = Math.round(Math.max(fullThreshold + 44, effectiveW * 0.88));
    return { actionWidth, openSnap, fullThreshold, maxPull };
  }

  function clampCardSwipeOffset(startOffset, dx, maxPull) {
    const raw = (Number(startOffset) || 0) + (Number(dx) || 0);
    if (raw >= 0) return 0;
    const limit = Math.max(CARD_SWIPE_ACTION_WIDTH, Number(maxPull) || 260);
    return raw <= -limit ? -limit : raw;
  }

  function resolveCardSwipeEnd({ startOffset = 0, endOffset = 0, dx = 0, vx = 0, width = 360 } = {}) {
    const { actionWidth, openSnap, fullThreshold } = cardSwipeMetrics(width);
    if (endOffset <= -fullThreshold) return "full_done";
    if (startOffset === 0) {
      if (endOffset <= -openSnap || (endOffset <= -36 && vx <= -CARD_SWIPE_FLICK_VX)) return "open";
      return "close";
    }
    if (dx >= 28 || (dx >= 18 && vx >= 0.3) || endOffset > -(actionWidth - 36)) return "close";
    return "open";
  }

  function buildStreamItems(thread) {
    const rawMsgs = Array.isArray(thread?.messages) ? thread.messages : [];
    const msgs = rawMsgs.filter((m) => m && isVisibleRole(m.role));
    const items = [];
    const topSummary = String(thread?.summary || "").trim();
    const topDraft = String(thread?.draft || "").trim();
    const topReports = Array.isArray(thread?.reports) ? thread.reports.filter(Boolean) : [];

    const msgReportSet = new Set();
    for (const m of msgs) {
      if (Array.isArray(m.reports)) for (const r of m.reports) msgReportSet.add(r);
    }

    const legacySummary = topSummary && !msgs.some((m) => String(m.text || "").trim() === topSummary) ? topSummary : "";
    const legacyDraft = topDraft && !msgs.some((m) => String(m.draft || "").trim() === topDraft) ? topDraft : "";
    const legacyReports = topReports.filter((r) => !msgReportSet.has(r));

    if (!thread?.has_more_messages && (legacySummary || legacyDraft || legacyReports.length)) {
      items.push({
        id: "_legacy",
        role: "super",
        text: legacySummary,
        draft: legacyDraft,
        reports: legacyReports,
        ts: thread?.created_at || thread?.updated_at || "",
        legacy: true,
      });
    }
    for (const m of msgs) items.push(m);
    return items;
  }

  function normalizeRole(role) {
    return role === "incoming" ? "incoming" : role === "user" ? "user" : "super";
  }

  // Flattens Markdown markers for one-line previews.
  function stripMarkdown(text) {
    const cleaned = String(text ?? "")
      .replace(/^\s{0,3}(?:#{1,6}\s+|>\s?|[-*+]\s+(?:\[[ xX]\]\s+)?)/gm, "")
      .replace(/```[\w+-]*|~~~/g, "")
      .replace(/!\[([^\]\n]*)\]\(([^)\n]*)\)/g, (_, alt, dest) => {
        const cleanDest = String(dest ?? "").trim().replace(/^<|>$/g, "").split(/\s+/)[0];
        const tag = VIDEO_EXT_RE.test(cleanDest) ? "[视频]" : AUDIO_EXT_RE.test(cleanDest) ? "[音频]" : "[图片]";
        return alt.trim() ? `${tag} ${alt.trim()}` : tag;
      });
    return replaceMarkdownLinks(cleaned, (_, label) => label).replace(/(\*\*|__|~~|`)/g, "");
  }

  // Images in a user's or an incoming message read as [图片] in previews.
  function stripImageMarkdown(text) {
    return String(text ?? "").replace(/!\[([^\]\n]*)\]\([^)\n]*\)/g, "[图片]");
  }

  function threadPreviewParts(thread) {
    const msgs = Array.isArray(thread?.messages) ? thread.messages.filter((m) => m && isVisibleRole(m.role)) : null;
    if (msgs && msgs.length) {
      for (let i = msgs.length - 1; i >= 0; i -= 1) {
        const m = msgs[i];
        const text = String(m?.text || "").trim();
        if (!text) continue;
        const compact = (m.role === "super" ? stripMarkdown(text) : stripImageMarkdown(text)).replace(/\s+/g, " ").trim();
        if (m.role === "incoming" && m.sender) return { who: String(m.sender), text: compact, role: "incoming" };
        if (m.role === "user") return { who: "我", text: compact, role: "user" };
        return { who: "", text: compact, role: normalizeRole(m.role) };
      }
    }
    if (
      thread?.preview &&
      typeof thread.preview === "object" &&
      String(thread.preview.text || "").trim() &&
      (!thread.preview.role || isVisibleRole(thread.preview.role))
    ) {
      return {
        who: String(thread.preview.who || ""),
        text: String(thread.preview.text || "").trim(),
        role: normalizeRole(thread.preview.role),
      };
    }
    return { who: "", text: String(thread?.summary || "").trim(), role: "super" };
  }

  function threadPreviewText(thread) {
    const parts = threadPreviewParts(thread);
    return parts.who ? `${parts.who}: ${parts.text}` : parts.text;
  }

  // A user message on its way to Super: "sent", "failed" (panel-deliver or
  // the gateway gave up and said why in delivery_error; the board offers a
  // retry), "queued" (still being delivered) — "" for anything else.
  function deliveryState(m) {
    if (m?.role !== "user") return "";
    if (m.delivered === true) return "sent";
    if (m.delivered !== false) return "";
    return String(m.delivery_error || "").trim() ? "failed" : "queued";
  }

  function pendingReplyCount(thread) {
    if (Array.isArray(thread?.messages) && !thread.has_more_messages) {
      return thread.messages.filter((m) => deliveryState(m) === "queued").length;
    }
    if (typeof thread?.pending_count === "number") return Math.max(0, thread.pending_count);
    return (thread?.messages || []).filter((m) => deliveryState(m) === "queued").length;
  }

  function failedReplyCount(thread) {
    if (Array.isArray(thread?.messages) && !thread.has_more_messages) {
      return thread.messages.filter((m) => deliveryState(m) === "failed").length;
    }
    if (typeof thread?.failed_count === "number") return Math.max(0, thread.failed_count);
    return (thread?.messages || []).filter((m) => deliveryState(m) === "failed").length;
  }

  function latestDraft(thread) {
    if (Array.isArray(thread?.messages) && thread.messages.length) {
      const items = buildStreamItems(thread);
      for (let i = items.length - 1; i >= 0; i -= 1) {
        const m = items[i];
        if (m.role === "user") return "";
        if (normalizeRole(m.role) === "super" && String(m.draft || "").trim()) return String(m.draft);
      }
      return "";
    }
    if (thread?.has_draft === true) return "1";
    return String(thread?.draft || "").trim();
  }

  function isWorking(thread) {
    return thread?.working === true;
  }

  function isDone(thread) {
    return thread?.done === true;
  }

  function canToggleDone(thread) {
    return Boolean(thread) && (isDone(thread) || (!isWorking(thread) &&
      !thread.runtime?.running && !visibleWorkers(thread.runtime).some(w => w.state === "working")));
  }

  function computeCounts(threads) {
    const counts = { active: 0, working: 0, done: 0, total: 0, unread: 0 };
    for (const t of Array.isArray(threads) ? threads : []) {
      counts.total += 1;
      if (!isDone(t)) counts.active += 1;
      if (isWorking(t)) counts.working += 1;
      if (isDone(t)) counts.done += 1;
      if (unreadCount(t)) counts.unread += 1;
    }
    return counts;
  }

  function normalizeCounts(counts, fallbackTotal = 0) {
    const out = counts && typeof counts === "object" ? { ...counts } : { active: 0, working: 0, done: 0, total: fallbackTotal, unread: 0 };
    if (out.total === undefined) out.total = fallbackTotal;
    if (out.active === undefined) out.active = Math.max(0, (Number(out.total) || 0) - (Number(out.done) || 0));
    return out;
  }

  function isSummaryThread(th) {
    if (!th || typeof th !== "object" || Array.isArray(th.messages)) return false;
    return (
      typeof th.msg_count === "number" ||
      typeof th.unread_count === "number" ||
      typeof th.latest_msg_id === "string" ||
      Boolean(th.preview && typeof th.preview === "object")
    );
  }

  // Keeps summary thread list entries message-free even when a mutation
  // response includes a messages array, while preserving full-thread behavior
  // for non-summary callers and unit tests.
  function toSummaryThread(incoming, existing = null) {
    if (!incoming || typeof incoming !== "object") return incoming;
    if (!Array.isArray(incoming.messages)) return incoming;
    const next = { ...incoming };
    delete next.messages;
    if (next.msg_count === undefined) next.msg_count = incoming.messages.length;
    if (next.latest_msg_id === undefined) {
      const latest = latestMessageId(incoming);
      if (latest) next.latest_msg_id = latest;
    }
    if (next.unread_count === undefined) {
      next.unread_count = unreadMessages(incoming).length;
    }
    if (next.first_unread_id === undefined) {
      const first = unreadMessages(incoming)[0];
      next.first_unread_id = typeof first?.id === "string" ? first.id : "";
    }
    if (next.preview === undefined) {
      const parts = threadPreviewParts(incoming);
      if (parts.text) next.preview = { text: parts.text, role: parts.role || "", who: parts.who || "" };
      else if (existing?.preview) next.preview = existing.preview;
    }
    if (next.pending_count === undefined) next.pending_count = pendingReplyCount(incoming);
    if (next.failed_count === undefined) next.failed_count = failedReplyCount(incoming);
    if (next.has_draft === undefined) next.has_draft = Boolean(latestDraft(incoming));
    return next;
  }

  function mergeMutationThread(existing, incoming) {
    if (!isSummaryThread(existing) || !Array.isArray(incoming?.messages)) return incoming;
    return toSummaryThread(incoming, existing);
  }

  function fnv1a32(str, seed = 0x811c9dc5) {
    let h = seed >>> 0;
    const s = String(str ?? "");
    for (let i = 0; i < s.length; i += 1) {
      h ^= s.charCodeAt(i);
      h = Math.imul(h, 0x01000193) >>> 0;
    }
    return h;
  }

  function fastMessageFingerprint(msg) {
    if (!msg || typeof msg !== "object") return "";
    const text = typeof msg.text === "string" ? msg.text : String(msg.text ?? "");
    const draft = typeof msg.draft === "string" ? msg.draft : String(msg.draft ?? "");
    const quote = typeof msg.quote === "string" ? msg.quote : String(msg.quote ?? "");
    let h = fnv1a32(text, 0x811c9dc5);
    h = fnv1a32("\u001f", h);
    h = fnv1a32(draft, h);
    h = fnv1a32("\u001f", h);
    h = fnv1a32(quote, h);
    if (Array.isArray(msg.reports) && msg.reports.length) {
      for (let i = 0; i < msg.reports.length; i += 1) {
        h = fnv1a32("\u001f", h);
        h = fnv1a32(String(msg.reports[i] ?? ""), h);
      }
    }
    const delivered = msg.delivered === true ? "1" : msg.delivered === false ? "0" : "";
    const delivErr = typeof msg.delivery_error === "string" ? msg.delivery_error : "";
    const retried = typeof msg.retried_at === "string" ? msg.retried_at : "";
    return `${msg.id || ""}|${msg.role || ""}|${msg.ts || ""}|${msg.sender || ""}|${msg.legacy ? 1 : 0}|${msg.edited ? 1 : 0}|${delivered}|${delivErr}|${retried}|${text.length}:${draft.length}:${quote.length}:${h.toString(36)}`;
  }

  // Applies a reply response: swaps in the updated thread (working, and out
  // of Done) and refreshes counts, so the list, the segments and the badge
  // move without waiting for the next poll.
  function applyReplyResult(threads, threadId, data) {
    const list = Array.isArray(threads) ? threads.slice() : [];
    const idx = list.findIndex((t) => t.id === threadId);
    if (idx >= 0 && data?.thread && data.thread.id === threadId) list[idx] = mergeMutationThread(list[idx], data.thread);
    else if (idx >= 0) list[idx] = { ...list[idx], working: true, done: false };
    const counts = normalizeCounts(data?.counts && typeof data.counts === "object" ? data.counts : computeCounts(list), list.length);
    return { threads: list, counts };
  }

  // Applies a create response: the new thread goes first (it is the newest
  // one), replacing any copy a poll already brought in. `thread` is null when
  // the response carried none.
  function applyCreateResult(threads, data) {
    const list = Array.isArray(threads) ? threads.slice() : [];
    const th = data?.thread && typeof data.thread.id === "string" && data.thread.id ? data.thread : null;
    if (!th) return { threads: list, counts: computeCounts(list), thread: null };
    const next = [th, ...list.filter((t) => t.id !== th.id)];
    const counts = normalizeCounts(data?.counts && typeof data.counts === "object" ? data.counts : computeCounts(next), next.length);
    return { threads: next, counts, thread: th };
  }

  // ---------------------------------------------------------------------------
  // Pins. A pinned thread floats to the top of whatever list shows it; the
  // flag is placement only, so counts and badges never change with it.
  // ---------------------------------------------------------------------------

  function isPinned(thread) {
    return thread?.pinned === true;
  }

  // Newest first by updated_at; equal or unreadable times keep their order.
  // Pre-compute numeric timestamps once per entry before sorting.
  function byNewest(list) {
    return list
      .map((t, i) => [t, parseTime(t.updated_at)?.getTime() ?? -Infinity, i])
      .sort((a, b) => (b[1] === a[1] ? 0 : b[1] - a[1]) || (a[2] - b[2]))
      .map(([t]) => t);
  }

  function pinnedFirst(list) {
    return [...byNewest(list.filter(isPinned)), ...list.filter((t) => !isPinned(t))];
  }

  // A copy of the list with one thread's flag set (absent when unpinned, as
  // the gateway sends it). Missing ids leave the list as it was.
  function withPinned(threads, threadId, pinned) {
    const list = Array.isArray(threads) ? threads : [];
    return list.map((t) => {
      if (t.id !== threadId) return t;
      const next = { ...t };
      if (pinned) next.pinned = true;
      else delete next.pinned;
      return next;
    });
  }

  // Pins still on their way to the server win over whatever a poll says, so
  // an optimistic pin never flickers back while its request is in flight.
  function overlayPins(threads, pending) {
    let list = Array.isArray(threads) ? threads : [];
    for (const [id, pinned] of pending || []) list = withPinned(list, id, pinned);
    return list;
  }

  // Applies a pin response: the server's copy of the thread replaces ours in
  // place; counts come back unchanged but are taken as sent.
  function applyPinResult(threads, threadId, data) {
    let list = Array.isArray(threads) ? threads.slice() : [];
    const idx = list.findIndex((t) => t.id === threadId);
    if (idx >= 0 && data?.thread && data.thread.id === threadId) list[idx] = mergeMutationThread(list[idx], data.thread);
    else if (idx >= 0 && typeof data?.pinned === "boolean") list = withPinned(list, threadId, data.pinned);
    const counts = normalizeCounts(data?.counts && typeof data.counts === "object" ? data.counts : computeCounts(list), list.length);
    return { threads: list, counts };
  }

  // ---------------------------------------------------------------------------
  // Done from the board: 标为 Done / 重新打开. The user's own archive flag;
  // like a pin it is a silent write (nothing is delivered, updated_at and
  // working stay); unlike a pin it moves the counts, so they are recomputed
  // with it.
  // ---------------------------------------------------------------------------

  function withDone(threads, threadId, done) {
    const list = Array.isArray(threads) ? threads : [];
    const want = Boolean(done);
    return list.map((t) => (t.id === threadId && isDone(t) !== want ? { ...t, done: want } : t));
  }

  function overlayDone(threads, pending) {
    let list = Array.isArray(threads) ? threads : [];
    for (const [id, done] of pending || []) list = withDone(list, id, done);
    return list;
  }

  function applyDoneResult(threads, threadId, data) {
    let list = Array.isArray(threads) ? threads.slice() : [];
    const idx = list.findIndex((t) => t.id === threadId);
    if (idx >= 0 && data?.thread && data.thread.id === threadId) list[idx] = mergeMutationThread(list[idx], data.thread);
    else if (idx >= 0 && typeof data?.done === "boolean") list = withDone(list, threadId, data.done);
    const counts = normalizeCounts(data?.counts && typeof data.counts === "object" ? data.counts : computeCounts(list), list.length);
    return { threads: list, counts };
  }

  // ---------------------------------------------------------------------------
  // Retrying an undelivered message: while the request is out the message
  // shows 投递中 again (its delivery_error is dropped locally).
  // ---------------------------------------------------------------------------

  function withRetrying(threads, threadId, msgId) {
    const list = Array.isArray(threads) ? threads : [];
    return list.map((t) => {
      if (t.id !== threadId) return t;
      if (!Array.isArray(t.messages)) {
        if (typeof t.failed_count === "number" && t.failed_count > 0) {
          return { ...t, failed_count: t.failed_count - 1, pending_count: (Number(t.pending_count) || 0) + 1 };
        }
        return t;
      }
      const idx = t.messages.findIndex((m) => m?.id === msgId && deliveryState(m) === "failed");
      if (idx < 0) return t;
      const messages = t.messages.slice();
      const next = { ...messages[idx] };
      delete next.delivery_error;
      messages[idx] = next;
      const out = { ...t, messages };
      if (typeof t.failed_count === "number" && t.failed_count > 0) {
        out.failed_count = t.failed_count - 1;
        out.pending_count = (Number(t.pending_count) || 0) + 1;
      }
      return out;
    });
  }

  // pending: [thread id, message id] pairs (any iterable).
  function overlayRetries(threads, pending) {
    let list = Array.isArray(threads) ? threads : [];
    for (const [id, msgId] of pending || []) list = withRetrying(list, id, msgId);
    return list;
  }

  function applyRetryResult(threads, threadId, data) {
    const list = Array.isArray(threads) ? threads.slice() : [];
    const idx = list.findIndex((t) => t.id === threadId);
    if (idx >= 0 && data?.thread && data.thread.id === threadId) list[idx] = mergeMutationThread(list[idx], data.thread);
    const counts = normalizeCounts(data?.counts && typeof data.counts === "object" ? data.counts : computeCounts(list), list.length);
    return { threads: list, counts };
  }

  // ---------------------------------------------------------------------------
  // Read marks. thread.read_msg_id is the last message the user has seen;
  // what comes after it from anyone but the user is unread — everything, while
  // there is no mark or the mark is no longer in the thread. The gateway
  // (superUnreadCount) and bin/panel (unread_count) count exactly the same.
  // ---------------------------------------------------------------------------

  function messageIndex(thread, id) {
    if (!id || !Array.isArray(thread?.messages)) return -1;
    return thread.messages.findIndex((m) => m?.id === id);
  }

  function unreadMessages(thread) {
    const msgs = Array.isArray(thread?.messages) ? thread.messages : [];
    const mark = typeof thread?.read_msg_id === "string" ? thread.read_msg_id : "";
    return msgs.slice(messageIndex(thread, mark) + 1).filter((m) => m?.role !== "user" && (m?.role === undefined || isVisibleRole(m.role)));
  }

  function unreadCount(thread) {
    if ((!Array.isArray(thread?.messages) || thread?.has_more_messages) && typeof thread?.unread_count === "number") {
      return Math.max(0, Number(thread.unread_count) || 0);
    }
    return unreadMessages(thread).length;
  }

  // Where the 新消息 line goes: the first unread message, or "".
  function firstUnreadId(thread) {
    if (Array.isArray(thread?.messages) && !thread?.has_more_messages) {
      const first = unreadMessages(thread)[0];
      return typeof first?.id === "string" ? first.id : "";
    }
    const count = unreadCount(thread);
    if (!count) return "";
    if (typeof thread?.first_unread_id === "string" && thread.first_unread_id) {
      return thread.first_unread_id;
    }
    if (Array.isArray(thread?.messages)) {
      const mark = typeof thread?.read_msg_id === "string" ? thread.read_msg_id : "";
      if (!thread?.has_more_messages || (mark && messageIndex(thread, mark) >= 0)) {
        const first = unreadMessages(thread)[0];
        if (typeof first?.id === "string" && first.id) return first.id;
      }
      return "";
    }
    return latestMessageId(thread);
  }

  function latestMessageId(thread) {
    const msgs = Array.isArray(thread?.messages) ? thread.messages : [];
    for (let i = msgs.length - 1; i >= 0; i -= 1) {
      const m = msgs[i];
      if (m?.role !== undefined && !isVisibleRole(m.role)) continue;
      if (typeof m?.id === "string" && m.id) return m.id;
    }
    return typeof thread?.latest_msg_id === "string" ? thread.latest_msg_id : "";
  }

  // Unread threads per filter, for the segment dots.
  function unreadByFilter(threads) {
    const out = { active: 0, working: 0, done: 0 };
    for (const t of Array.isArray(threads) ? threads : []) {
      if (!unreadCount(t)) continue;
      if (!isDone(t)) out.active += 1;
      if (isWorking(t)) out.working += 1;
      if (isDone(t)) out.done += 1;
    }
    return out;
  }

  // A copy of the list with one thread's mark moved forward to msgId. Marks
  // never move back, and an unknown thread or message leaves the list (and
  // every thread object in it) exactly as it was.
  function withReadMark(threads, threadId, msgId) {
    const list = Array.isArray(threads) ? threads : [];
    return list.map((t) => {
      if (t.id !== threadId) return t;
      if (Array.isArray(t.messages)) {
        const target = messageIndex(t, msgId);
        if (target < 0 || target <= messageIndex(t, t.read_msg_id)) return t;
        const next = { ...t, read_msg_id: msgId };
        if (typeof t.unread_count === "number") {
          const rest = t.messages.slice(target + 1).filter((m) => m?.role !== "user" && (m?.role === undefined || isVisibleRole(m.role)));
          next.unread_count = rest.length;
          next.first_unread_id = rest[0]?.id || "";
        }
        return next;
      }
      if (!msgId || t.read_msg_id === msgId) return t;
      if (typeof t.latest_msg_id === "string" && t.latest_msg_id && msgId === t.latest_msg_id) {
        return { ...t, read_msg_id: msgId, unread_count: 0, first_unread_id: "" };
      }
      return t;
    });
  }

  // Reads still on their way to the server win over an older poll.
  function overlayReads(threads, pending) {
    let list = Array.isArray(threads) ? threads : [];
    for (const [id, msgId] of pending || []) list = withReadMark(list, id, msgId);
    return list;
  }

  // Applies a read response: the server's copy of the thread (with the mark
  // it keeps, which another device may have moved further) replaces ours.
  function applyReadResult(threads, threadId, data) {
    let list = Array.isArray(threads) ? threads.slice() : [];
    const idx = list.findIndex((t) => t.id === threadId);
    if (idx >= 0 && data?.thread && data.thread.id === threadId) list[idx] = mergeMutationThread(list[idx], data.thread);
    else if (idx >= 0 && typeof data?.read_msg_id === "string") list = withReadMark(list, threadId, data.read_msg_id);
    const counts = normalizeCounts(data?.counts && typeof data.counts === "object" ? data.counts : computeCounts(list), list.length);
    return { threads: list, counts };
  }

  // ---------------------------------------------------------------------------
  // New-thread draft. One fixed sessionStorage key, so polls, view switches
  // and reloads never lose what is being typed; only a confirmed create
  // clears it.
  // ---------------------------------------------------------------------------

  const NEW_THREAD_DRAFT_KEY = "herdr-super-new-thread";
  const NEW_THREAD_TITLE_MAX = 120;

  function readNewThreadDraft(storage) {
    try {
      const raw = JSON.parse(storage?.getItem?.(NEW_THREAD_DRAFT_KEY) || "null");
      return {
        title: typeof raw?.title === "string" ? raw.title : "",
        text: typeof raw?.text === "string" ? raw.text : "",
      };
    } catch {
      return { title: "", text: "" };
    }
  }

  function writeNewThreadDraft(storage, draft) {
    const title = String(draft?.title ?? "");
    const text = String(draft?.text ?? "");
    try {
      if (title || text) storage?.setItem?.(NEW_THREAD_DRAFT_KEY, JSON.stringify({ title, text }));
      else storage?.removeItem?.(NEW_THREAD_DRAFT_KEY);
    } catch { /* storage full or blocked: the fields still hold the text */ }
  }

  // keepId: a thread that stays listed under the active filter even after its
  // flag moved away (the one the user is reading), until selection changes.
  // The default "active" view shows only non-Done threads (pinned first in
  // their own 置顶 group, then 活跃 newest first). Done threads live in the Done
  // tab, and also surface beneath active matches when doneExpanded is true
  // (e.g. during sidebar search).
  function filterAndGroupThreads(threads, activeFilter, doneExpanded, keepId = "", held = null) {
    const list = Array.isArray(threads) ? threads : [];
    const match = activeFilter === "working" ? isWorking : activeFilter === "done" ? isDone : null;
    if (match) {
      return {
        filtered: pinnedFirst(list.filter((t) => match(t) || (keepId && t.id === keepId))),
        doneCount: list.filter(isDone).length,
        grouped: false,
      };
    }
    const activePool = list.filter((t) => !isDone(t));
    const pinned = byNewest(activePool.filter(isPinned));
    const active = byNewest(activePool.filter((t) => !isPinned(t)));
    const done = byNewest(list.filter(isDone));
    return { pinned, active, fresh: [], done, doneVisible: Boolean(doneExpanded), doneCount: done.length, grouped: true };
  }

  // The cards the list shows, top to bottom.
  function visibleThreads(threads, activeFilter, doneExpanded, keepId = "", held = null) {
    const view = filterAndGroupThreads(threads, activeFilter, doneExpanded, keepId, held);
    if (!view.grouped) return view.filtered;
    return [...view.pinned, ...view.active, ...view.fresh, ...(view.doneVisible ? view.done : [])];
  }

  function avatarInitial(name) {
    const clean = String(name || "").replace(/<[^>]*>/g, "").replace(/[\s\p{P}\p{S}]/gu, "");
    const first = Array.from(clean)[0] || "?";
    return first.toUpperCase();
  }

  function avatarTone(name) {
    let hash = 0;
    for (const ch of String(name || "")) hash = (hash * 31 + ch.codePointAt(0)) >>> 0;
    return hash % AVATAR_TONES;
  }

  // ---------------------------------------------------------------------------
  // Runtime tags: where a thread runs, on which level/backend, and whether its
  // execution pane is still open (gateway-whitelisted `thread.runtime`).
  // ---------------------------------------------------------------------------

  // Local machine paths stay home-relative; any other machine collapses to
  // machine:project. Configured via super.json `local_machine` (default "local").
  const LOCAL_MACHINE = (typeof SUPER_CONFIG.local_machine === "string" && SUPER_CONFIG.local_machine.trim().toLowerCase()) || "local";
  const HOME_RE = /^(?:\/home\/[^/]+|\/Users\/[^/]+|\/root)(?=\/|$)/;
  const PANE_LIVE = "执行窗口在线";
  const PANE_CLOSED = "执行窗口已回收";

  function isRemoteMachine(machine) {
    const host = String(machine ?? "").trim().toLowerCase();
    return Boolean(host) && host !== LOCAL_MACHINE;
  }

  // /home/alice/demo-app -> ~/demo-app; mac /Users/bob/dev/x ->
  // mac:x. Deep local paths keep their first and last segment: ~/a/…/d.
  function shortCwd(cwd, machine) {
    const path = String(cwd ?? "").trim().replace(/(.)\/+$/, "$1");
    if (!path) return "";
    const home = path.match(HOME_RE);
    const rel = home ? `~${path.slice(home[0].length)}` : path;
    if (isRemoteMachine(machine)) {
      const base = rel === "~" ? "~" : rel.split("/").filter(Boolean).pop() || rel;
      return `${String(machine).trim()}:${base}`;
    }
    const segs = rel.split("/");
    return segs.length > 4 ? `${segs[0]}/${segs[1]}/…/${segs[segs.length - 1]}` : rel;
  }

  function visibleWorkers(runtime) {
    return Array.isArray(runtime?.workers) ? runtime.workers.filter(w =>
      w.state !== "ended" && (w.state !== "idle" || w.has_pane !== false)
    ) : [];
  }

  // Keep the last live route accessible on a multi-worker thread. Threads
  // with one route only need a menu while there is background progress.
  function workerSummary(runtime, workers = visibleWorkers(runtime)) {
    if (!workers.length || (runtime.workers.length < 2 && !workers[0].progress)) return null;
    const running = workers.filter(w => w.state === "working").length;
    const errors = workers.filter(workerFailed).length;
    const state = errors ? "error" : running ? "working" : "idle";
    const count = workers.length > 1 ? running + "/" + workers.length : "";
    return {
      count,
      label: count
        ? count + " 运行中" + (errors ? " · " + errors + " 异常" : "")
        : { error: "异常", working: "运行中", idle: "已完成" }[state],
      state,
    };
  }

  function workerFailed(worker) {
    return worker.state !== "working" && ["empty", "error"].includes(worker.status);
  }

  // Display model for thread.runtime, or null when there is nothing to show
  // (light threads without a run get no extra elements at all).
  function runtimeView(runtime) {
    if (!runtime || typeof runtime !== "object") return null;
    const text = (v) => (typeof v === "string" ? v.trim() : "");
    const cwd = text(runtime.cwd);
    const machine = text(runtime.machine);
    const workers = visibleWorkers(runtime);
    const noVisibleWorkers = runtime.workers?.length > 0 && !workers.length;
    const model = noVisibleWorkers ? "" : text(runtime.model);
    const active = !noVisibleWorkers && runtime.active === true;
    const dir = shortCwd(cwd, machine);
    const summary = runtime.workers?.length > 1 ? workerSummary(runtime, workers) : null;
    const exec = noVisibleWorkers ? "" : summary
      ? summary.label
      : [workers[0]?.name, text(runtime.level), text(runtime.kind)].filter(Boolean).join(" · ");
    if (!dir && !exec && !active) return null;
    let dirTitle = "";
    if (dir) dirTitle = isRemoteMachine(machine) ? `${machine}:${cwd}` : cwd;
    let paneState = "";
    if (active) paneState = PANE_LIVE;
    else if (exec) paneState = PANE_CLOSED;
    return {
      dir,
      dirTitle,
      exec,
      execTitle: [model, paneState].filter(Boolean).join(" · "),
      active,
    };
  }

  // Annotates the stream with day separators and "continued" flags so that
  // consecutive messages from the same author within 5 minutes collapse their
  // header, like a native chat client. opts.unreadFrom puts the 新消息 line
  // before that message (after its day separator).
  function reportWorker(message) {
    if (message.role !== "super") return "";
    return /^worker:([a-z][a-z0-9_-]{0,23})$/.exec(message.sender || "")?.[1] || "";
  }

  function layoutStream(items, opts = {}) {
    const out = [];
    let prev = null;
    let lastDay = "";
    const unreadFrom = opts?.unreadFrom || "";
    for (const m of items) {
      const role = normalizeRole(m.role);
      const day = dayKey(m.ts);
      if (day && day !== lastDay) {
        out.push({ kind: "day", key: `day:${day}`, ts: m.ts });
        lastDay = day;
        prev = null;
      }
      if (unreadFrom && m.id === unreadFrom) {
        out.push({ kind: "unread", key: "unread", ts: m.ts });
        prev = null;
      }
      const author = role === "incoming" ? `in:${m.sender || ""}` : `${role}:${reportWorker(m)}`;
      const t = parseTime(m.ts)?.getTime() ?? NaN;
      const continued = Boolean(prev && prev.author === author && !Number.isNaN(t) && !Number.isNaN(prev.t) && t - prev.t >= 0 && t - prev.t < 5 * 60 * 1000);
      out.push({ kind: "msg", key: `msg:${m.id || out.length}`, msg: m, role, continued });
      prev = { author, t };
    }
    return out;
  }

  // ---------------------------------------------------------------------------
  // Super live agy + Claude Code + cached AGY slot quota formatting & popover.
  // ---------------------------------------------------------------------------

  const STATUSLINE_STALE_MS = 15 * 60 * 1000;

  function formatTokenCount(value) {
    const n = Number(value);
    if (!Number.isFinite(n) || n < 0) return "";
    if (n >= 1000000) return `${+(n / 1000000).toFixed(1)}M`;
    if (n >= 1000) return `${Math.round(n / 1000)}k`;
    return String(Math.round(n));
  }

  function formatResetCountdown(resetMs, now = Date.now()) {
    const ms = Number(resetMs);
    if (!Number.isFinite(ms) || ms <= 86400000) return "";
    const seconds = Math.ceil((ms - now) / 1000);
    if (seconds <= 0) return "0m";
    const minutes = Math.ceil(seconds / 60);
    if (minutes < 60) return `${minutes}m`;
    const hours = Math.floor(minutes / 60);
    if (hours < 24) return `${hours}h${minutes % 60 ? `${minutes % 60}m` : ""}`;
    const days = Math.floor(hours / 24);
    return `${days}d${hours % 24 ? `${hours % 24}h` : ""}`;
  }

  function finiteInRange(value, min, max) {
    if (value === null || value === undefined || value === "") return null;
    const n = Number(value);
    return Number.isFinite(n) && n >= min && n <= max ? n : null;
  }

  function quotaLevel(pct) {
    return pct <= 10 ? "crit" : pct <= 20 ? "warn" : "normal";
  }

  function worstTone(levels) {
    if (levels.includes("crit")) return "crit";
    if (levels.includes("warn")) return "warn";
    return "normal";
  }

  function quotaBucket(rawPct, resetMs, now) {
    const pct = finiteInRange(rawPct, 0, 100);
    if (pct === null) return null;
    const reset = formatResetCountdown(resetMs, now);
    const expired = reset === "0m";
    return {
      pct: Math.round(pct),
      reset: expired ? "已过重置时间" : reset,
      level: expired ? "normal" : quotaLevel(pct),
      expired,
    };
  }

  function currentQuotaBucket(bucket) {
    return bucket?.expired ? null : bucket;
  }

  function statuslineView(sl, now = Date.now()) {
    if (!sl || typeof sl !== "object") return null;
    const slot = typeof sl.slot === "string" ? sl.slot.trim() : "";
    const model = typeof sl.model === "string" ? sl.model.trim() : "";
    const rawCtx = finiteInRange(sl.ctx_pct, 0, 100);
    const ctxUsed = finiteInRange(sl.ctx_used, 0, 1e12);
    const ctxSize = finiteInRange(sl.ctx_size, 1, 1e12);
    const ctxWindow = typeof sl.ctx_window === "string" && /^\d{1,9}(?:\.\d{1,3})?[KkMmBbTt]?$/.test(sl.ctx_window) ? sl.ctx_window : "";
    const ctx = rawCtx === null ? null : {
      pct: +rawCtx.toFixed(1),
      shortPct: Math.round(rawCtx),
      tokens: ctxUsed !== null && ctxSize !== null ? `${formatTokenCount(ctxUsed)}/${formatTokenCount(ctxSize)}` : "",
      level: rawCtx >= 90 ? "crit" : rawCtx >= 75 ? "warn" : "normal",
    };

    const q5h = quotaBucket(sl.quota_5h_pct, sl.quota_5h_reset_ms, now);
    const qWeek = quotaBucket(sl.quota_week_pct, sl.quota_week_reset_ms, now);
    const q3p5h = quotaBucket(sl.quota_3p_5h_pct, sl.quota_3p_5h_reset_ms, now);
    const q3pWeek = quotaBucket(sl.quota_3p_week_pct, sl.quota_3p_week_reset_ms, now);

    if (!model && !ctx && !ctxWindow && !q5h && !qWeek && !q3p5h && !q3pWeek) return null;

    const updatedAt = typeof sl.updated_at === "string" ? sl.updated_at.trim() : "";
    const updatedMs = updatedAt ? (parseTime(updatedAt)?.getTime() ?? NaN) : NaN;
    const stale = Number.isFinite(updatedMs) && (now - updatedMs > STATUSLINE_STALE_MS);
    const updatedRel = Number.isFinite(updatedMs) ? formatRelativeTime(updatedAt, now) : "";
    const updatedClock = Number.isFinite(updatedMs) ? formatClock(updatedAt) : "";
    const updatedFull = Number.isFinite(updatedMs) ? formatFullTime(updatedAt) : "";

    const tone = stale ? "normal" : worstTone([ctx?.level, q5h?.level, qWeek?.level]);

    const head = slot ? `AGY (${slot})${model ? ` · ${model}` : ""}` : (model ? `Super agy · ${model}` : "Super agy");
    const lines = [head];
    if (ctx) lines.push(`上下文: ${ctx.pct}%${ctx.tokens ? ` (${ctx.tokens})` : ""}`);
    if (currentQuotaBucket(q5h)) lines.push(`Gemini 5h: ${q5h.pct}%${q5h.reset ? ` (${q5h.reset} 后重置)` : ""}`);
    if (currentQuotaBucket(qWeek)) lines.push(`Gemini 周: ${qWeek.pct}%${qWeek.reset ? ` (${qWeek.reset} 后重置)` : ""}`);
    if (currentQuotaBucket(q3p5h) || currentQuotaBucket(q3pWeek)) {
      const p5 = currentQuotaBucket(q3p5h) ? `5h ${q3p5h.pct}%` : "5h --";
      const pw = currentQuotaBucket(q3pWeek) ? `周 ${q3pWeek.pct}%` : "周 --";
      lines.push(`3P (Claude/GPT): ${p5} / ${pw}`);
    }
    if (Number.isFinite(updatedMs)) {
      lines.push(`更新: ${updatedRel}${updatedClock ? ` (${updatedClock})` : ""}${stale ? " · 数据超过 15 分钟未更新" : ""}`);
    }

    return {
      slot,
      model,
      ctx,
      ctxSize,
      ctxWindow,
      q5h,
      qWeek,
      q3p5h,
      q3pWeek,
      updatedAt,
      updatedRel,
      updatedClock,
      updatedFull,
      stale,
      tone,
      tooltip: lines.join("\n"),
    };
  }

  function claudeQuotaView(cl, now = Date.now()) {
    if (!cl || typeof cl !== "object") return null;
    const q5h = quotaBucket(cl.five_hour_pct, cl.five_hour_reset_ms, now);
    const q7d = quotaBucket(cl.seven_day_pct, cl.seven_day_reset_ms, now);
    if (!q5h && !q7d) return null;

    const updatedAt = typeof cl.updated_at === "string" ? cl.updated_at.trim() : "";
    const updatedMs = updatedAt ? (parseTime(updatedAt)?.getTime() ?? NaN) : NaN;
    const stale = Number.isFinite(updatedMs) && (now - updatedMs > STATUSLINE_STALE_MS);
    const updatedRel = Number.isFinite(updatedMs) ? formatRelativeTime(updatedAt, now) : "";
    const updatedClock = Number.isFinite(updatedMs) ? formatClock(updatedAt) : "";
    const updatedFull = Number.isFinite(updatedMs) ? formatFullTime(updatedAt) : "";
    const tone = stale ? "normal" : worstTone([q5h?.level, q7d?.level]);

    return { q5h, q7d, updatedAt, updatedRel, updatedClock, updatedFull, stale, tone };
  }

  function cacheSlotMetric(rawPct, resetText) {
    const pct = finiteInRange(rawPct, 0, 100);
    if (pct === null) return null;
    return {
      pct: Math.round(pct),
      reset: typeof resetText === "string" && resetText.trim() && resetText.trim() !== "-" ? resetText.trim() : "",
      level: quotaLevel(pct),
    };
  }

  function quotaCacheView(qc, currentSlot = "", hasLiveAgy = false, now = Date.now()) {
    if (!qc || typeof qc !== "object" || !Array.isArray(qc.slots)) return null;
    const slots = [];
    for (const raw of qc.slots) {
      if (!raw || typeof raw !== "object") continue;
      const slot = typeof raw.slot === "string" ? raw.slot.trim() : "";
      if (!slot) continue;
      const g5h = cacheSlotMetric(raw.gemini_5h_pct, raw.gemini_5h_reset);
      const gWeek = cacheSlotMetric(raw.gemini_week_pct, raw.gemini_week_reset);
      const tp5h = cacheSlotMetric(raw.tp_5h_pct, "");
      const tpWeek = cacheSlotMetric(raw.tp_week_pct, "");
      if (!g5h && !gWeek && !tp5h && !tpWeek) continue;
      slots.push({ slot, active: Boolean(raw.active), g5h, gWeek, tp5h, tpWeek });
    }
    if (!slots.length) return null;

    const updatedAt = typeof qc.updated_at === "string" ? qc.updated_at.trim() : "";
    const updatedMs = updatedAt ? (parseTime(updatedAt)?.getTime() ?? NaN) : NaN;
    const updatedRel = Number.isFinite(updatedMs) ? formatRelativeTime(updatedAt, now) : "";
    const updatedClock = Number.isFinite(updatedMs) ? formatClock(updatedAt) : "";
    const updatedFull = Number.isFinite(updatedMs) ? formatFullTime(updatedAt) : "";
    const otherSlots = currentSlot
      ? slots.filter((s) => s.slot !== currentSlot)
      : hasLiveAgy
        ? slots.filter((s) => !s.active)
        : slots;
    return { updatedAt, updatedRel, updatedClock, updatedFull, slots, otherSlots };
  }

  function agySlotReadings(cache, sample) {
    const readings = {};
    let usedSample = false;
    for (const [slotKey, sampleKey] of [["g5h", "q5h"], ["gWeek", "qWeek"], ["tp5h", "q3p5h"], ["tpWeek", "q3pWeek"]]) {
      const cached = cache?.[slotKey];
      const fallback = sample?.[sampleKey];
      if (cached) {
        readings[slotKey] = cached;
      } else if (fallback) {
        readings[slotKey] = sample.stale ? { ...fallback, level: "normal" } : fallback;
        usedSample = true;
      }
    }
    if (usedSample) readings.sample = { updatedFull: sample.updatedFull, stale: sample.stale };
    return readings;
  }

  // agyAccountsView merges the live slot directory (GET /api/agy/accounts) with
  // the normalized quota-cache metrics so the management section can render
  // every slot with its latest quotas and action state.
  function agyAccountsView(raw, cacheView, now = Date.now(), sample = null) {
    if (!raw || typeof raw !== "object" || (!Array.isArray(raw.slots) && !raw.current)) return null;
    const rawSlots = Array.isArray(raw.slots) ? raw.slots : [];
    const metricsByName = new Map();
    if (cacheView && Array.isArray(cacheView.slots)) {
      for (const s of cacheView.slots) {
        if (s && s.slot) metricsByName.set(s.slot, s);
      }
    }
    const current = typeof raw.current === "string" ? raw.current.trim() : "";
    const slots = [];
    const seen = new Set();
    for (const rawSlot of rawSlots) {
      if (!rawSlot || typeof rawSlot !== "object") continue;
      const name = String(rawSlot.name ?? "").trim();
      if (!name || seen.has(name)) continue;
      seen.add(name);
      const m = metricsByName.get(name) || null;
      slots.push({
        name,
        active: Boolean(rawSlot.active) || name === current,
        ...agySlotReadings(m, sample?.slot === name ? sample : null),
      });
    }
    const ui = raw.ui && typeof raw.ui === "object" ? raw.ui : null;
    const refresh = raw.refresh && typeof raw.refresh === "object" ? raw.refresh : null;
    const refreshedAt = refresh && refresh.finished_at ? parseTime(refresh.finished_at) : null;
    const refreshedValid = refreshedAt && Number.isFinite(refreshedAt.getTime()) && refreshedAt.getFullYear() > 2000;
    const refreshedRel = refreshedValid ? formatRelativeTime(refresh.finished_at, now) : "";
    return {
      current,
      configured: raw.configured !== false,
      running: Boolean(raw.agy_running),
      pids: Array.isArray(raw.agy_pids) ? raw.agy_pids : [],
      slots,
      ui,
      refresh,
      refreshedRel,
      cacheUpdatedRel: cacheView?.updatedRel,
      cacheUpdatedFull: cacheView?.updatedFull,
    };
  }

  function currentAgyAccountsView(raw, cache, sample, now) {
    const accounts = agyAccountsView(raw, cache, now, sample);
    const slots = accounts?.slots || (cache?.slots || []).map((s) => ({
      name: s.slot, active: s.active, ...agySlotReadings(s, sample?.slot === s.slot ? sample : null),
    }));
    // An old session can have readings without a saved account. Keep them
    // read-only and avoid attributing unnamed readings to a different slot.
    const sampleMatched = sample?.slot && slots.some((s) => s.name === sample.slot);
    const active = slots.find((s) => s.active);
    const activeHasReadings = active?.g5h || active?.gWeek || active?.tp5h || active?.tpWeek;
    const showSample = sample && !sampleMatched && (sample.slot
      ? !accounts || accounts.current === sample.slot || !slots.length
      : !activeHasReadings);
    if (showSample) {
      const readings = agySlotReadings(null, sample);
      if (readings.sample) slots.push({ name: sample.slot || "会话额度", manageable: false, ...readings });
    }
    return accounts || {
      slots, readonly: true, cacheUpdatedRel: cache?.updatedRel, cacheUpdatedFull: cache?.updatedFull,
    };
  }

  function normalizeSuperKind(val) {
    const k = String(val ?? "").trim().toLowerCase();
    return k === "agy" || k === "claude" || k === "codex" ? k : "";
  }

  function normalizeSuperEffort(val) {
    return String(val ?? "").trim().toLowerCase();
  }

  function shortSuperModel(model, kind = "") {
    const raw = String(model ?? "").trim();
    if (!raw) return "";
    if (normalizeSuperKind(kind) === "claude") {
      const stripped = raw.replace(/^claude[-_\s]+/i, "").trim();
      if (stripped) return stripped;
    }
    return raw;
  }

  const SUPER_KIND_LABELS = Object.freeze({ agy: "AGY", claude: "Claude", codex: "Codex" });
  const SUPER_KIND_SHORT = Object.freeze({ agy: "agy", claude: "claude", codex: "codex" });

  let superDirectory = {
    profiles: [],
    byName: new Map(),
    defaultSuper: "",
    routes: {},
    multi: false,
    sig: "",
  };

  function setSuperDirectory(input) {
    const rawProfiles = Array.isArray(input?.profiles) ? input.profiles : [];
    const profiles = [];
    const byName = new Map();
    for (const p of rawProfiles) {
      if (!p || typeof p !== "object") continue;
      const name = String(p.name ?? "").trim();
      if (!name || byName.has(name)) continue;
      const entry = {
        name,
        kind: normalizeSuperKind(p.kind),
        model: String(p.model ?? "").trim(),
        effort: normalizeSuperEffort(p.effort),
        default: p.default === true,
        disabled: p.disabled === true,
      };
      profiles.push(entry);
      byName.set(name, entry);
    }
    const rawDef = String(input?.defaultSuper ?? "").trim();
    const defaultSuper = (rawDef && byName.has(rawDef))
      ? rawDef
      : (profiles.find((p) => p.default)?.name || profiles[0]?.name || "");
    const routes = {};
    if (input?.routes && typeof input.routes === "object") {
      for (const [k, v] of Object.entries(input.routes)) {
        const tid = String(k ?? "").trim();
        const target = String(v ?? "").trim();
        if (tid && target) routes[tid] = target;
      }
    }
    const multi = profiles.length > 1;
    const sig = JSON.stringify({
      defaultSuper,
      profiles: profiles.map((p) => [p.name, p.kind, p.model, p.effort, p.default, p.disabled]),
      routes,
    });
    const changed = sig !== superDirectory.sig;
    superDirectory = { profiles, byName, defaultSuper, routes, multi, sig };
    return changed;
  }

  function getSuperDirectory() {
    return {
      profiles: superDirectory.profiles.slice(),
      defaultSuper: superDirectory.defaultSuper,
      routes: { ...superDirectory.routes },
      multi: superDirectory.multi,
    };
  }

  function superDirectorySignature() {
    return superDirectory.sig;
  }

  function resolveThreadSuperInfo(th) {
    if (!th || typeof th !== "object") return null;
    const explicitName = typeof th.super === "string" ? th.super.trim() : "";
    const routeName = th.id && superDirectory.routes[th.id] ? superDirectory.routes[th.id] : "";
    const hasExplicitFlag = Boolean(th.super_explicit);
    const name = explicitName || routeName || (superDirectory.multi ? superDirectory.defaultSuper : "");
    if (!name) return null;
    const prof = superDirectory.byName.get(name) || null;
    const kind = prof?.kind || "";
    const isDefault = Boolean(superDirectory.defaultSuper && name === superDirectory.defaultSuper);
    const explicit = hasExplicitFlag || Boolean(routeName) || Boolean(explicitName && superDirectory.defaultSuper && explicitName !== superDirectory.defaultSuper);
    if (!superDirectory.multi && !explicit && !explicitName) return null;
    const isolated = Boolean(superDirectory.multi && !isDefault);
    const kindShort = kind ? (SUPER_KIND_SHORT[kind] || kind) : "";
    const label = kindShort ? `${name} · ${kindShort}` : name;
    const kindFull = kind ? (SUPER_KIND_LABELS[kind] || kind) : "";
    const roleHint = explicit ? (isDefault ? "固定绑定默认 Super" : "专属隔离 Super") : "默认 Super";
    const title = `归属 Super：${name}${kindFull ? ` (${kindFull})` : ""} · ${roleHint}`;
    return { name, kind, label, isDefault, explicit, isolated, title };
  }

  function resolveSuperSummary(superProfile, agy) {
    const prof = superProfile && typeof superProfile === "object" ? superProfile : null;
    const profKind = normalizeSuperKind(prof?.kind);
    if (prof && !profKind) return null;
    const kind = profKind || (agy ? "agy" : "");
    if (!kind) return null;

    let model = "";
    let effort = "";
    if (prof && (!profKind || profKind === kind)) {
      model = String(prof.model ?? "").trim();
      if (typeof prof.effort === "string") {
        effort = normalizeSuperEffort(prof.effort);
      }
    }
    if (!model && kind === "agy" && agy?.model) {
      model = agy.model;
    }

    return {
      name: String(prof?.name ?? "").trim(),
      isDefault: prof?.default === true,
      kind,
      model,
      shortModel: shortSuperModel(model, kind),
      effort,
      hasExplicitSuper: Boolean(profKind),
      disabled: prof?.disabled === true,
    };
  }

  function normalizeQuotaBundle(input) {
    if (!input || typeof input !== "object") {
      return { statusline: null, claude: null, cache: null, superProfile: null, superProfiles: null, defaultSuper: "", superStatuses: null, agyAccounts: null };
    }
    const hasBundleKey =
      "statusline" in input ||
      "claude" in input ||
      "claude_statusline" in input ||
      "cache" in input ||
      "quota_cache" in input ||
      "superProfile" in input ||
      "super_profile" in input ||
      "superProfiles" in input ||
      "super_profiles" in input ||
      "agyAccounts" in input;
    if (hasBundleKey) {
      const rawCl = input.claude || input.claude_statusline;
      const rawQc = input.cache || input.quota_cache;
      const rawProf = input.superProfile || input.super_profile;
      const rawProfs = input.superProfiles || input.super_profiles;
      const rawStatuses = input.superStatuses || input.super_statuses;
      const rawDef = input.defaultSuper || input.default_super;
      return {
        statusline: input.statusline && typeof input.statusline === "object" ? input.statusline : null,
        claude: rawCl && typeof rawCl === "object" ? rawCl : null,
        cache: rawQc && typeof rawQc === "object" ? rawQc : null,
        superProfile: rawProf && typeof rawProf === "object" ? rawProf : null,
        superProfiles: Array.isArray(rawProfs) ? rawProfs : null,
        defaultSuper: typeof rawDef === "string" ? rawDef.trim() : "",
        superStatuses: rawStatuses && typeof rawStatuses === "object" ? rawStatuses : null,
        agyAccounts: input.agyAccounts && typeof input.agyAccounts === "object" ? input.agyAccounts : null,
      };
    }
    return { statusline: input, claude: null, cache: null, superProfile: null, superProfiles: null, defaultSuper: "", superStatuses: null, agyAccounts: null };
  }

  function currentSuperStatusView(input, now) {
    const { profile, snapshot } = input.currentSuperStatus;
    const sup = resolveSuperSummary(profile, null);
    const kind = sup?.kind;
    const raw = kind && snapshot?.kind === kind ? snapshot : null;
    const status = kind === "codex"
      ? raw?.source === "terminal" && statuslineView({ ctx_pct: raw.ctx_pct, ctx_window: raw.ctx_window,
          quota_5h_pct: raw.quota_5h_pct, quota_week_pct: raw.quota_week_pct }, now)
      : statuslineView(raw, now);
    const ctxStale = Boolean(status?.ctx && status.stale);
    const quotaStale = Boolean(status?.stale && (status.q5h || status.qWeek || status.q3p5h || status.q3pWeek));
    const active = status ? {
      ...status,
      ctx: status.ctx && { ...status.ctx, level: ctxStale ? "normal" : status.ctx.level },
      q5h: status.q5h && { ...status.q5h, level: quotaStale ? "normal" : status.q5h.level },
      qWeek: status.qWeek && { ...status.qWeek, level: quotaStale ? "normal" : status.qWeek.level },
    } : null;
    const tone = worstTone([active?.ctx?.level, active?.q5h?.level, active?.qWeek?.level]);
    const cache = quotaCacheView(input.cache, "", false, now);
    const hasQuota = Boolean(active?.q5h || active?.qWeek);
    const agy = kind === "agy" && (hasQuota || active?.q3p5h || active?.q3pWeek)
      ? active : statuslineView(input.statusline, now);
    const claude = kind === "claude" && hasQuota
      ? { ...active, q7d: active.qWeek } : claudeQuotaView(input.claude, now);
    const agyAccounts = currentAgyAccountsView(input.agyAccounts, cache, agy, now);
    const superProfiles = Array.isArray(input.superProfiles || input.super_profiles)
      ? (input.superProfiles || input.super_profiles)
      : null;
    const superStatuses = (input.superStatuses || input.super_statuses) && typeof (input.superStatuses || input.super_statuses) === "object"
      ? (input.superStatuses || input.super_statuses)
      : null;
    if (!sup && !claude && agyAccounts.readonly && !agyAccounts.slots.length) return null;
    return {
      current: true, super: sup, superProfiles, superStatuses, active, tone, ctxStale, quotaStale, claude, agyAccounts,
      tooltip: `${ctxStale || quotaStale ? "部分读数超过 15 分钟未更新\n" : ""}点击查看 Super 上下文、账号额度与 AGY Switch`,
    };
  }

  function quotaBarView(input, now = Date.now()) {
    if (input?.currentSuperStatus) return currentSuperStatusView(input, now);
    const bundle = normalizeQuotaBundle(input);
    const agy = statuslineView(bundle.statusline, now);
    const claude = claudeQuotaView(bundle.claude, now);
    const cache = quotaCacheView(bundle.cache, agy?.slot || "", Boolean(agy), now);
    const agyAccounts = agyAccountsView(bundle.agyAccounts, cache, now);
    const superInfo = resolveSuperSummary(bundle.superProfile, agy);
    if (!agy && !claude && !cache && !agyAccounts && !superInfo?.hasExplicitSuper) return null;

    const active = { agy, claude }[superInfo?.kind] || null;
    const tone = active?.tone || "normal";
    const stale = Boolean(active?.stale);

    const tip = [];
    if (superInfo?.kind) {
      const cliLabel = { agy: "AGY", claude: "Claude Code", codex: "Codex" }[superInfo.kind];
      const metaParts = [cliLabel];
      if (superInfo.disabled) metaParts.push("已禁用新启动");
      if (superInfo.model) metaParts.push(superInfo.model);
      if (superInfo.effort) metaParts.push(`effort: ${superInfo.effort}`);
      tip.push(`Super: ${metaParts.join(" · ")}`);
    }
    if (stale) {
      tip.push("数据超过 15 分钟未更新");
    } else if (active && active === agy) {
      tip.push(agy.tooltip);
    } else if (active && active === claude) {
      const q5h = currentQuotaBucket(claude.q5h);
      const q7d = currentQuotaBucket(claude.q7d);
      const format = (label, q) => q ? `${label} ${q.pct}%${q.reset ? ` (${q.reset})` : ""}` : `${label} --`;
      if (q5h || q7d) tip.push(`Claude Code: ${format("5h", q5h)} · ${format("7d", q7d)}`);
    }
    tip.push("点击查看额度与 AGY 账号");

    return {
      agy,
      claude,
      cache,
      agyAccounts,
      super: superInfo,
      superProfiles: bundle.superProfiles,
      superStatuses: bundle.superStatuses,
      active,
      tone,
      stale,
      tooltip: tip.join("\n"),
    };
  }

  function pairHTML(prefix, a, b, cls) {
    const seg = (m) => (m
      ? `<span class="sv-agy-num" data-level="${m.level}">${m.pct}%</span>`
      : '<span class="sv-agy-dim">--</span>');
    const level = worstTone([a?.level, b?.level]);
    return `<span class="sv-agy-item ${cls}" data-level="${level}"><span class="sv-agy-k">${escapeHTML(prefix)}</span>${seg(a)}<span class="sv-agy-slash">/</span>${seg(b)}</span>`;
  }

  function quotaBarHTML(view) {
    if (!view) return "";
    const parts = [];
    const sup = view.super;
    const kind = sup?.kind;
    const active = view.stale ? null : view.active;

    if (sup?.disabled) parts.push('<span class="sv-agy-item">已禁用新启动</span>');
    const label = { agy: "AGY", claude: "Claude", codex: "Codex" }[kind];
    if (label) {
      const multiCount = Array.isArray(view.superProfiles) ? view.superProfiles.length : 0;
      const slot = kind === "agy" ? active?.slot : "";
      const namePart = multiCount > 1 && sup?.name ? `(${escapeHTML(sup.name)})` : "";
      const slotPart = slot ? `<span class="sv-agy-slot">(${escapeHTML(slot)})</span>` : (namePart ? `<span class="sv-agy-slot">${namePart}</span>` : "");
      const profileSegs = [`<span class="sv-agy-item sv-agy-head sv-agy-head-${kind}">${label}${slotPart}</span>`];
      if (multiCount > 1) {
        profileSegs.push(`<span class="sv-agy-item sv-agy-multi" title="共配置 ${multiCount} 个 Super">+${multiCount - 1}</span>`);
      }
      if (sup.shortModel && !(kind === "agy" && active)) {
        profileSegs.push(`<span class="sv-agy-item sv-agy-model">${escapeHTML(sup.shortModel)}</span>`);
      }
      if (sup.effort && !(kind === "agy" && active)) {
        profileSegs.push(`<span class="sv-agy-item sv-agy-effort">${escapeHTML(sup.effort)}</span>`);
      }
      const q5h = currentQuotaBucket(active?.q5h);
      if (view.current && kind === "codex") {
        const reading = (label, value, level = "normal") => `<span class="sv-agy-item"><span class="sv-agy-k">${label}</span><span class="sv-agy-num" data-level="${level}">${value}</span></span>`;
        const pct = (bucket) => bucket ? `${bucket.pct}%` : "--";
        const ctx = active?.ctx;
        profileSegs.push(
          reading("ctx", ctx ? `${ctx.shortPct}%` : "--", ctx?.level),
          reading("窗口", escapeHTML(active?.ctxWindow || "--")),
          reading("5h", pct(q5h), q5h?.level),
          reading("周", pct(active?.qWeek), active?.qWeek?.level),
        );
      } else if (kind === "agy" || view.current) {
        const ctx = active?.ctx;
        if (ctx) {
          profileSegs.push(`<span class="sv-agy-item sv-agy-ctx" data-level="${ctx.level}"><span class="sv-agy-k">ctx</span><span class="sv-agy-num">${ctx.shortPct}%</span></span>`);
        }
        const qWeek = currentQuotaBucket(active?.qWeek);
        if (view.current) {
          for (const [label, q] of [["5h", q5h], ["周", qWeek]]) {
            if (q) profileSegs.push(`<span class="sv-agy-item"><span class="sv-agy-k">${label}</span><span class="sv-agy-num" data-level="${q.level}">${q.pct}%</span></span>`);
          }
          if (!ctx && !q5h && !qWeek) profileSegs.push('<span class="sv-agy-item sv-agy-dim">待读数</span>');
        } else if (q5h || qWeek) {
          profileSegs.push(pairHTML("G", q5h, qWeek, "sv-agy-g"));
        }
      }
      parts.push(profileSegs.join('<span class="sv-agy-sep" aria-hidden="true">·</span>'));
      if (kind === "claude" && !view.current) {
        const q7d = currentQuotaBucket(active?.q7d);
        if (q5h || q7d) parts.push(pairHTML("CC", q5h, q7d, "sv-agy-cc"));
      }
    } else {
      parts.push('<span class="sv-agy-item sv-agy-head">额度</span>');
    }
    if (view.stale) parts.push('<span class="sv-agy-item sv-agy-dim">数据待更新</span>');
    if (view.current && (view.ctxStale || view.quotaStale)) parts.push('<span class="sv-agy-item sv-agy-dim">较久</span>');
    return parts.join('<span class="sv-agy-pipe" aria-hidden="true">|</span>') +
      '<span class="sv-agy-chev" aria-hidden="true">▾</span>';
  }

  function statuslineHTML(view) {
    if (!view) return "";
    if ("agy" in view || "claude" in view || "cache" in view || "super" in view) return quotaBarHTML(view);
    return quotaBarHTML({ super: resolveSuperSummary(null, view), active: view, stale: view.stale });
  }

  function popoverMetricHTML(label, bucket, stale) {
    if (!bucket) {
      return `<span class="sv-qp-metric"><span class="sv-qp-k">${escapeHTML(label)}</span><span class="sv-qp-dim">--</span></span>`;
    }
    const reset = bucket.reset ? `<span class="sv-qp-reset">${escapeHTML(bucket.reset)}</span>` : "";
    return `<span class="sv-qp-metric" data-level="${stale ? "normal" : bucket.level}"><span class="sv-qp-k">${escapeHTML(label)}</span><strong>${bucket.pct}%</strong>${reset}</span>`;
  }

  function agySlotMetricText(label, metric) {
    const reading = metric
      ? `<strong class="sv-qp-val" data-level="${metric.level}">${metric.pct}%</strong>${metric.reset ? `<span class="sv-qp-reset">${escapeHTML(metric.reset)}</span>` : ""}`
      : '<span class="sv-qp-dim">--</span>';
    return `<span class="sv-qp-agy-window"><span class="sv-qp-k">${label}</span>${reading}</span>`;
  }

  function agySlotQuotaHTML(slot) {
    const group = (label, short, weekly) => `<span class="sv-qp-slot-group"><span class="sv-qp-k">${label}</span>${agySlotMetricText("5h", short)}${agySlotMetricText("周", weekly)}</span>`;
    const thirdParty = slot.tp5h || slot.tpWeek ? group("3P", slot.tp5h, slot.tpWeek) : "";
    return group("Gemini", slot.g5h, slot.gWeek) + thirdParty;
  }

  function agyAccountsSectionHTML(ac) {
    if (!ac) return "";
    const ui = ac.ui || {};
    const busy = String(ui.busy || "");
    const feedback = ui.feedback && ui.feedback.text
      ? `<div class="sv-qp-agy-feedback" data-tone="${escapeHTML(ui.feedback.tone || "info")}">${escapeHTML(ui.feedback.text)}</div>`
      : "";
    const headTime = ac.refreshedRel
      ? `<span class="sv-qp-time" title="上次实时刷新">刷新 · ${escapeHTML(ac.refreshedRel)}</span>`
      : ac.cacheUpdatedRel ? `<span class="sv-qp-time" title="${escapeHTML(ac.cacheUpdatedFull || "")}">缓存 · ${escapeHTML(ac.cacheUpdatedRel)}</span>` : "";
    const refreshAllBusy = busy === "refresh-all";
    const refreshBtn = ac.readonly ? "" : `<button type="button" class="sv-qp-agy-btn sv-qp-agy-refresh-btn" data-agy-refresh${refreshAllBusy ? " disabled" : ""} title="实时查询所有槽位的 AGY 额度">${refreshAllBusy ? "刷新中…" : "刷新额度"}</button>`;

    const rows = (ac.slots || []).map((s) => {
      const slotBusy = busy === `refresh:${s.name}` || busy === `switch:${s.name}` || busy === `remove:${s.name}`;
      const isActive = Boolean(s.active);
      const activeTag = isActive ? '<span class="sv-qp-badge is-soft">当前</span>' : "";
      const manageable = !ac.readonly && s.manageable !== false;
      let actions = "";
      if (manageable && !isActive && ui.forceSlot === s.name) {
        actions += `<button type="button" class="sv-qp-agy-btn is-danger" data-agy-switch-force="${escapeHTML(s.name)}"${slotBusy ? " disabled" : ""}>强制切换</button>`;
        actions += `<button type="button" class="sv-qp-agy-btn" data-agy-switch-cancel${slotBusy ? " disabled" : ""}>取消</button>`;
      } else if (manageable && !isActive && ui.confirmRemove === s.name) {
        actions += `<button type="button" class="sv-qp-agy-btn is-danger" data-agy-rm-confirm="${escapeHTML(s.name)}"${slotBusy ? " disabled" : ""}>确认移除</button>`;
        actions += `<button type="button" class="sv-qp-agy-btn" data-agy-rm-cancel${slotBusy ? " disabled" : ""}>取消</button>`;
      } else if (manageable && !isActive) {
        actions += `<button type="button" class="sv-qp-agy-btn" data-agy-switch="${escapeHTML(s.name)}"${slotBusy && busy === `switch:${s.name}` ? " disabled" : ""}>${busy === `switch:${s.name}` ? "切换中…" : "切换"}</button>`;
        actions += `<button type="button" class="sv-qp-agy-icon-btn" data-agy-rm="${escapeHTML(s.name)}"${slotBusy ? " disabled" : ""} title="移除槽位" aria-label="移除槽位 ${escapeHTML(s.name)}">×</button>`;
      }
      const refreshOne = manageable ? `<button type="button" class="sv-qp-agy-icon-btn" data-agy-refresh-slot="${escapeHTML(s.name)}"${busy === `refresh:${s.name}` ? " disabled" : ""} title="刷新该槽位额度" aria-label="刷新 ${escapeHTML(s.name)} 额度">⟳</button>` : "";
      const sample = s.sample
        ? `<span class="sv-qp-time sv-qp-agy-source" title="${escapeHTML(s.sample.updatedFull)}"${s.sample.stale ? ' data-stale="true"' : ""}>会话记录${s.sample.stale ? " · 较久" : ""}</span>` : "";
      return `<div class="sv-qp-slot sv-qp-agy-row" data-agy-row="${escapeHTML(s.name)}">` +
        `<div class="sv-qp-slot-name"><span class="sv-qp-agy-name" title="${escapeHTML(s.name)}">${escapeHTML(s.name)}</span>${activeTag}${refreshOne}${actions ? `<span class="sv-qp-agy-actions">${actions}</span>` : ""}</div>` +
        `<div class="sv-qp-slot-vals">${agySlotQuotaHTML(s)}${sample}</div>` +
      `</div>`;
    }).join("");

    const saveBusy = busy === "save";
    const saveRow = ac.readonly ? "" : `<div class="sv-qp-agy-save">` +
      `<input type="text" class="sv-qp-agy-input" data-agy-save-name maxlength="64" spellcheck="false" autocomplete="off" placeholder="新槽位名，保存当前登录" value="${escapeHTML(ui.saveDraft || "")}">` +
      `<button type="button" class="sv-qp-agy-btn" data-agy-save${saveBusy ? " disabled" : ""}>${saveBusy ? "保存中…" : "保存当前"}</button>` +
    `</div>`;
    const runningNote = ac.running ? '<div class="sv-qp-agy-running" data-tone="warn">检测到 agy 正在运行；切换默认被拦截，可在确认后强制切换。</div>' : "";

    return `<section class="sv-qp-sec" data-section="agy-accounts">` +
      `<div class="sv-qp-head"><span class="sv-qp-title">AGY Switch</span>${headTime}${refreshBtn}</div>` +
      (rows ? `<div class="sv-qp-slots">${rows}</div>` : `<div class="sv-qp-empty">${ac.readonly ? "暂无槽位额度" : "未发现已保存的账号槽位"}</div>`) +
      saveRow + runningNote + feedback +
    `</section>`;
  }

  function quotaReadingTime(fullTime, stale) {
    return fullTime
      ? `<span class="sv-qp-time"${stale ? ' data-stale="true"' : ""}>${escapeHTML(fullTime)}${stale ? " · 较久" : ""}</span>`
      : "";
  }

  function accountQuotaPairHTML(a, b, stale, weekLabel = "周") {
    return `<span class="sv-qp-pair">${popoverMetricHTML("5h", a, stale)}${popoverMetricHTML(weekLabel, b, stale)}</span>`;
  }

  function multiSuperSectionHTML(view) {
    const profiles = Array.isArray(view?.superProfiles) ? view.superProfiles : [];
    if (profiles.length <= 1) return "";
    const statuses = view?.superStatuses && typeof view.superStatuses === "object" ? view.superStatuses : {};
    const rows = profiles.map((p) => {
      const name = String(p?.name ?? "").trim();
      if (!name) return "";
      const kind = normalizeSuperKind(p.kind);
      const kindLabel = SUPER_KIND_LABELS[kind] || kind || "--";
      const model = shortSuperModel(p.model, kind);
      const effort = normalizeSuperEffort(p.effort);
      const meta = [model, effort].filter(Boolean).join(" · ");
      const defBadge = p.default ? '<span class="sv-qp-badge is-soft">默认</span>' : '<span class="sv-qp-badge">隔离</span>';
      const st = statuses[name];
      let ctxText = "";
      if (st && typeof st.ctx_pct === "number" && Number.isFinite(st.ctx_pct)) {
        ctxText = `<span class="sv-qp-time">ctx ${Math.round(st.ctx_pct)}%</span>`;
      }
      return `<div class="sv-qp-row sv-qp-super-row" data-super-name="${escapeHTML(name)}">` +
        `<span class="sv-qp-label"><strong class="sv-qp-super-name">${escapeHTML(name)}</strong>${defBadge}</span>` +
        `<span class="sv-qp-super-meta"><span class="sv-qp-super-kind" data-kind="${escapeHTML(kind)}">${escapeHTML(kindLabel)}</span>${meta ? `<span class="sv-qp-dim">${escapeHTML(meta)}</span>` : ""}${ctxText}</span>` +
      `</div>`;
    }).filter(Boolean).join("");
    if (!rows) return "";
    return `<section class="sv-qp-sec" data-section="multi-super">` +
      `<div class="sv-qp-head"><span class="sv-qp-title">多 Super 实例</span><span class="sv-qp-time">${profiles.length} 个</span></div>` +
      rows +
    `</section>`;
  }

  function currentSuperPopoverHTML(view) {
    const { super: sup, active, ctxStale, claude } = view;
    const kind = sup?.kind;
    const label = { agy: "AGY", claude: "Claude Code", codex: "Codex" }[kind];
    const ctx = active?.ctx;
    const size = active?.ctxSize ? `${formatTokenCount(active.ctxSize)} 窗口` : "";
    const ctxReading = ctx
      ? `<span class="sv-qp-ctx" data-level="${ctx.level}"><strong>${ctx.pct}%</strong>${kind !== "codex" && size ? ` <span class="sv-qp-dim">(${escapeHTML(ctx.tokens || size)})</span>` : ""}</span>`
      : `<span class="sv-qp-dim">${kind === "codex" ? "--" : "暂无读数"}</span>`;
    const contextWindow = kind === "codex"
      ? `<div class="sv-qp-row"><span class="sv-qp-label">窗口</span><span class="sv-qp-ctx">${escapeHTML(active?.ctxWindow || "--")}</span></div>` : "";
    const current = kind ? `<section class="sv-qp-sec" data-section="current-super" data-kind="${kind}">` +
      `<div class="sv-qp-head"><span class="sv-qp-title">当前 ${label}${sup?.name ? ` (${escapeHTML(sup.name)})` : ""}</span></div>` +
      `<div class="sv-qp-row"><span class="sv-qp-label">上下文 ${quotaReadingTime(active?.updatedFull, ctxStale)}</span>${ctxReading}</div>` +
      contextWindow + "</section>" : "";

    const multiSuper = multiSuperSectionHTML(view);
    const codexQuota = `<section class="sv-qp-sec" data-section="codex">` +
      `<div class="sv-qp-head"><span class="sv-qp-title">Codex 额度</span>${kind === "codex" ? '<span class="sv-qp-time">终端状态栏</span>' : ""}</div>` +
      `<div class="sv-qp-row"><span class="sv-qp-label">订阅池</span>${accountQuotaPairHTML(kind === "codex" ? active?.q5h : null, kind === "codex" ? active?.qWeek : null, false)}</div></section>`;
    const claudeQuota = `<section class="sv-qp-sec" data-section="claude">` +
      `<div class="sv-qp-head"><span class="sv-qp-title">个人 Claude Code</span>${quotaReadingTime(claude?.updatedFull, claude?.stale)}</div>` +
      `<div class="sv-qp-row"><span class="sv-qp-label">订阅池</span>${accountQuotaPairHTML(claude?.q5h, claude?.q7d, claude?.stale, "7d")}</div></section>`;
    return current + multiSuper + codexQuota + claudeQuota + agyAccountsSectionHTML(view.agyAccounts);
  }

  function quotaPopoverHTML(view) {
    if (!view) return "";
    if (view.current) return currentSuperPopoverHTML(view);
    const sections = [];

    // 1. Current AGY
    const agy = view.agy;
    const agyBadge = agy?.slot ? `<span class="sv-qp-badge">${escapeHTML(agy.slot)}</span>` : "";
    const agyTime = agy?.updatedRel
      ? `<span class="sv-qp-time"${agy.updatedFull ? ` title="${escapeHTML(agy.updatedFull)}"` : ""}${agy.stale ? ' data-stale="true"' : ""}>${escapeHTML(agy.updatedRel)}${agy.stale ? " · 较久" : ""}</span>`
      : "";
    let agyBody = '<div class="sv-qp-empty">待 Super 会话活跃后同步</div>';
    if (agy) {
      const ctxLevel = agy.stale ? "normal" : agy.ctx?.level;
      const ctxPart = agy.ctx
        ? `<span class="sv-qp-ctx" data-level="${ctxLevel}"><span class="sv-qp-k">ctx</span><strong>${agy.ctx.pct}%</strong>${agy.ctx.tokens ? `<span class="sv-qp-dim"> (${escapeHTML(agy.ctx.tokens)})</span>` : ""}</span>`
        : "";
      const modelRow = (agy.model || ctxPart)
        ? `<div class="sv-qp-model-row"><span class="sv-qp-model">${escapeHTML(agy.model || "AGY")}</span>${ctxPart}</div>`
        : "";
      const barRow = agy.ctx
        ? `<div class="sv-qp-bar" aria-hidden="true"><i class="sv-qp-bar-fill" data-level="${ctxLevel}" style="width:${Math.min(100, Math.max(0, agy.ctx.pct))}%"></i></div>`
        : "";
      const gemRow = `<div class="sv-qp-row"><span class="sv-qp-label">Gemini</span><span class="sv-qp-pair">${popoverMetricHTML("5h", agy.q5h, agy.stale)}${popoverMetricHTML("周", agy.qWeek, agy.stale)}</span></div>`;
      const tpPair = (agy.q3p5h || agy.q3pWeek)
        ? `${popoverMetricHTML("5h", agy.q3p5h, agy.stale)}${popoverMetricHTML("周", agy.q3pWeek, agy.stale)}`
        : '<span class="sv-qp-dim">暂无 3P 数据</span>';
      const tpRow = `<div class="sv-qp-row"><span class="sv-qp-label">3P <span class="sv-qp-dim">(Claude/GPT)</span></span><span class="sv-qp-pair">${tpPair}</span></div>`;
      agyBody = `${modelRow}${barRow}<div class="sv-qp-grid">${gemRow}${tpRow}</div>`;
    }
    sections.push(
      `<section class="sv-qp-sec" data-section="agy">` +
        `<div class="sv-qp-head"><span class="sv-qp-title">当前 AGY</span>${agyBadge}${agyTime}</div>` +
        agyBody +
      "</section>"
    );

    // 2. Personal Claude Code
    const cl = view.claude;
    const clTime = cl?.updatedRel
      ? `<span class="sv-qp-time"${cl.updatedFull ? ` title="${escapeHTML(cl.updatedFull)}"` : ""}${cl.stale ? ' data-stale="true"' : ""}>${escapeHTML(cl.updatedRel)}${cl.stale ? " · 较久" : ""}</span>`
      : "";
    const clBody = cl
      ? `<div class="sv-qp-grid"><div class="sv-qp-row"><span class="sv-qp-label">订阅池</span><span class="sv-qp-pair">${popoverMetricHTML("5h", cl.q5h, cl.stale)}${popoverMetricHTML("7d", cl.q7d, cl.stale)}</span></div></div>`
      : '<div class="sv-qp-empty">待 Claude 窗口活跃后同步</div>';
    sections.push(
      `<section class="sv-qp-sec" data-section="claude">` +
        `<div class="sv-qp-head"><span class="sv-qp-title">个人 Claude Code</span>${clTime}</div>` +
        clBody +
      "</section>"
    );

    const multiSection = multiSuperSectionHTML(view);
    if (multiSection) sections.push(multiSection);
    sections.push(agySlotSectionHTML(view));
    return sections.join("");
  }

  function agySlotSectionHTML(view) {
    if (view.agyAccounts) return agyAccountsSectionHTML(view.agyAccounts);
    // 3. Other AGY slots (from scheduled patrol cache)
    const qc = view.cache;
    const qcTime = qc?.updatedRel
      ? `<span class="sv-qp-time"${qc.updatedFull ? ` title="${escapeHTML(qc.updatedFull)}"` : ""}>巡检缓存 · ${escapeHTML(qc.updatedRel)}</span>`
      : qc ? '<span class="sv-qp-time">巡检缓存</span>' : "";
    let qcBody = '<div class="sv-qp-empty">待下次定时巡检</div>';
    if (qc) {
      if (!qc.otherSlots.length) {
        qcBody = '<div class="sv-qp-empty">巡检缓存仅含当前槽位</div>';
      } else {
        const rows = qc.otherSlots.map((s) => {
          const activeTag = s.active ? '<span class="sv-qp-badge is-soft">当前</span>' : "";
          const fmtVal = (m) => (m
            ? `<strong class="sv-qp-val" data-level="${m.level}">${m.pct}%</strong>${m.reset ? `<span class="sv-qp-reset">${escapeHTML(m.reset)}</span>` : ""}`
            : '<span class="sv-qp-dim">--</span>');
          const gText = `<span class="sv-qp-slot-group"><span class="sv-qp-k">G</span>${fmtVal(s.g5h)}<span class="sv-qp-slash">/</span>${fmtVal(s.gWeek)}</span>`;
          const tpText = (s.tp5h || s.tpWeek)
            ? `<span class="sv-qp-slot-group"><span class="sv-qp-k">3P</span>${fmtVal(s.tp5h)}<span class="sv-qp-slash">/</span>${fmtVal(s.tpWeek)}</span>`
            : "";
          return `<div class="sv-qp-slot">` +
            `<div class="sv-qp-slot-name"><span>${escapeHTML(s.slot)}</span>${activeTag}</div>` +
            `<div class="sv-qp-slot-vals">${gText}${tpText}</div>` +
          "</div>";
        }).join("");
        qcBody = `<div class="sv-qp-slots">${rows}</div>`;
      }
    }
    return `<section class="sv-qp-sec" data-section="other-agy">` +
      `<div class="sv-qp-head"><span class="sv-qp-title">其他 AGY 槽位</span>${qcTime}</div>` +
      qcBody + "</section>";
  }

  // ---------------------------------------------------------------------------
  // Theme (Light / Dark / System), Sidebar Search, Platform & Direct-Compose.
  // ---------------------------------------------------------------------------

  const THEME_STORAGE_KEY = "herdr-super-theme";
  const THEME_MODES = Object.freeze(["system", "light", "dark"]);
  const THEME_COLORS = Object.freeze({ light: "#f5f6f8", dark: "#111419" });

  function normalizeThemePreference(value) {
    const v = String(value ?? "").trim().toLowerCase();
    return v === "light" || v === "dark" ? v : "system";
  }

  function resolveTheme(pref, matchMediaFn = null) {
    const norm = normalizeThemePreference(pref);
    if (norm === "light" || norm === "dark") return norm;
    const mm = typeof matchMediaFn === "function"
      ? matchMediaFn
      : (typeof root !== "undefined" && typeof root?.matchMedia === "function" ? root.matchMedia.bind(root) : null);
    if (mm) {
      try {
        if (mm("(prefers-color-scheme: light)")?.matches) return "light";
        if (mm("(prefers-color-scheme: dark)")?.matches) return "dark";
      } catch { /* fall through to dark */ }
    }
    return "dark";
  }

  function nextThemePreference(current) {
    const norm = normalizeThemePreference(current);
    const idx = THEME_MODES.indexOf(norm);
    return THEME_MODES[(idx + 1) % THEME_MODES.length];
  }

  function readThemePreference(storage) {
    try {
      return normalizeThemePreference(storage?.getItem?.(THEME_STORAGE_KEY));
    } catch {
      return "system";
    }
  }

  function writeThemePreference(storage, pref) {
    const norm = normalizeThemePreference(pref);
    try {
      storage?.setItem?.(THEME_STORAGE_KEY, norm);
    } catch { /* storage blocked */ }
    return norm;
  }

  function themeMeta(pref, resolved = "dark") {
    const norm = normalizeThemePreference(pref);
    const actual = resolved === "light" ? "light" : "dark";
    if (norm === "light") {
      return { pref: norm, resolved: actual, icon: "sun", label: "浅色", title: "主题：浅色，点击切换深色" };
    }
    if (norm === "dark") {
      return { pref: norm, resolved: actual, icon: "moon", label: "深色", title: "主题：深色，点击跟随系统" };
    }
    return {
      pref: norm,
      resolved: actual,
      icon: "monitor",
      label: "跟随系统",
      title: `主题：跟随系统（当前${actual === "light" ? "浅色" : "深色"}），点击切换浅色`,
    };
  }

  function isMacPlatform(nav = typeof root !== "undefined" ? root?.navigator : null) {
    const p = String(nav?.userAgentData?.platform || nav?.platform || nav?.userAgent || "");
    return /mac|iphone|ipad|ipod/i.test(p);
  }

  function threadSearchHaystack(thread) {
    if (!thread || typeof thread !== "object") return "";
    const rt = thread.runtime && typeof thread.runtime === "object" ? thread.runtime : null;
    const supInfo = resolveThreadSuperInfo(thread);
    const rawPreview = typeof thread.preview === "string" ? thread.preview : "";
    const parts = [
      thread.title,
      thread.id,
      thread.super,
      supInfo?.name,
      supInfo?.kind,
      rt?.cwd,
      rt?.machine,
      thread.source,
      rawPreview,
      threadPreviewText(thread),
      thread.summary,
    ];
    return parts.filter(Boolean).join("\n").toLowerCase();
  }

  // Case-insensitive multi-token substring filter over title, id, runtime.cwd,
  // source, preview and summary. Composes cleanly with filterAndGroupThreads.
  function filterThreadsByQuery(threads, query) {
    const list = Array.isArray(threads) ? threads : [];
    const tokens = String(query ?? "").trim().toLowerCase().split(/\s+/).filter(Boolean);
    if (!tokens.length) return list.slice();
    return list.filter((th) => {
      const hay = threadSearchHaystack(th);
      return tokens.every((tok) => hay.includes(tok));
    });
  }

  // Extracts a crisp default thread title from the first meaningful line of
  // body text (mirroring server-side deriveSuperTitle).
  function extractThreadTitle(text, maxRunes = 48) {
    const raw = String(text ?? "").replace(/\r\n?/g, "\n");
    const limit = Math.max(8, Math.min(NEW_THREAD_TITLE_MAX, Number(maxRunes) || 48));
    const clip = (line) => {
      const clean = String(line || "")
        .replace(/[\s\u00a0]+/g, " ")
        .trim()
        .replace(/[ ：:，,；;、]+$/, "")
        .trim();
      if (!clean) return "";
      const chars = Array.from(clean);
      return chars.length > limit ? `${chars.slice(0, limit - 1).join("").trim()}…` : clean;
    };
    let fallback = "";
    for (const rawLine of raw.split("\n")) {
      const trimmed = rawLine.trim();
      if (!trimmed) continue;
      if (!fallback) fallback = trimmed;
      if (/^(?:```|~~~|[-*_]{3,}\s*$)/.test(trimmed)) continue;
      if (/^(?:!\[[^\]]*\]\([^)\n]+\)\s*)+$/.test(trimmed)) continue;
      const stripped = stripMarkdown(trimmed);
      const title = clip(stripped);
      if (title) return title;
    }
    return clip(stripMarkdown(fallback) || fallback);
  }

  // Builds the POST <api_base>/threads JSON payload. When autoTitle is true
  // and no explicit title is entered, extracts a clean title from the first
  // meaningful line of text.
  function buildCreateThreadPayload({ title = "", text = "", images = [], autoTitle = false } = {}) {
    const cleanText = String(text ?? "").trim();
    const cleanImages = Array.isArray(images)
      ? images.filter((p) => typeof p === "string" && p.trim()).map((p) => p.trim())
      : [];
    if (!cleanText && !cleanImages.length) return null;
    let cleanTitle = String(title ?? "").replace(/[\r\n]+/g, " ").trim();
    if (!cleanTitle && autoTitle && cleanText) {
      cleanTitle = extractThreadTitle(cleanText);
    }
    if (cleanTitle) {
      const chars = Array.from(cleanTitle);
      if (chars.length > NEW_THREAD_TITLE_MAX) cleanTitle = chars.slice(0, NEW_THREAD_TITLE_MAX).join("");
    }
    const payload = cleanTitle ? { text: cleanText, title: cleanTitle } : { text: cleanText };
    if (cleanImages.length) payload.images = cleanImages;
    return payload;
  }

  function isSubmitKey(event) {
    if (!event || event.defaultPrevented || event.isComposing || event.keyCode === 229) return false;
    if (event.key !== "Enter") return false;
    if (event.shiftKey || event.altKey) return false;
    // On iPhone/iPad (including iPadOS desktop mode), Return inserts a newline
    // cleanly while tapping Send or pressing Cmd/Ctrl+Enter submits.
    if (isIOSDevice()) return Boolean(event.metaKey || event.ctrlKey);
    return true;
  }

  const api = {
    API_BASE,
    BASE_PATH,
    LOCAL_MACHINE,
    FILTER_LABELS,
    WORKING_LABEL,
    STATUSLINE_STALE_MS,
    THEME_STORAGE_KEY,
    THEME_MODES,
    THEME_COLORS,
    normalizeThemePreference,
    resolveTheme,
    nextThemePreference,
    readThemePreference,
    writeThemePreference,
    themeMeta,
    isMacPlatform,
    filterThreadsByQuery,
    extractThreadTitle,
    buildCreateThreadPayload,
    formatTokenCount,
    formatResetCountdown,
    statuslineView,
    claudeQuotaView,
    quotaCacheView,
    agyAccountsView,
    normalizeQuotaBundle,
    quotaBarView,
    quotaBarHTML,
    quotaPopoverHTML,
    statuslineHTML,
    escapeHTML,
    matchFenceStart,
    replaceMarkdownLinks,
    MAX_QUOTE_DEPTH,
    fastMessageFingerprint,
    toSummaryThread,
    renderSafeRichText,
    renderInline,
    renderSafeMarkdown,
    parseTime,
    dayKey,
    formatRelativeTime,
    formatClock,
    formatFullTime,
    formatMessageTime,
    formatDayLabel,
    VISIBLE_ROLES,
    isVisibleRole,
    CARD_SWIPE_ACTION_WIDTH,
    CARD_SWIPE_LOCK_DX,
    CARD_SWIPE_ABORT_DY,
    CARD_SWIPE_FLICK_VX,
    cardSwipeMetrics,
    clampCardSwipeOffset,
    resolveCardSwipeEnd,
    buildStreamItems,
    threadPreviewText,
    threadPreviewParts,
    stripMarkdown,
    pendingReplyCount,
    failedReplyCount,
    deliveryState,
    latestDraft,
    isWorking,
    isDone,
    canToggleDone,
    filterAndGroupThreads,
    visibleThreads,
    isPinned,
    withPinned,
    overlayPins,
    applyPinResult,
    withDone,
    overlayDone,
    applyDoneResult,
    withRetrying,
    overlayRetries,
    applyRetryResult,
    unreadCount,
    firstUnreadId,
    latestMessageId,
    unreadByFilter,
    withReadMark,
    overlayReads,
    applyReadResult,
    computeCounts,
    applyReplyResult,
    applyCreateResult,
    NEW_THREAD_DRAFT_KEY,
    NEW_THREAD_TITLE_MAX,
    readNewThreadDraft,
    writeNewThreadDraft,
    avatarInitial,
    avatarTone,
    layoutStream,
    shortCwd,
    runtimeView,
    workerSummary,
    DEFAULT_IMAGE_ROOTS,
    DEFAULT_REPORT_ROOTS,
    normalizeAbsPath,
    setImageRoots,
    getImageRoots,
    setReportRoots,
    getReportRoots,
    resolveImagePath,
    resolveBareImageRef,
    resolveVideoPath,
    resolveBareVideoRef,
    resolveAudioPath,
    resolveBareAudioRef,
    resolveLocalFilePath,
    resolveReportPath,
    resolveBareReportRef,
    reportLabel,
    reportRelativePath,
    reportFileMeta,
    parseStandaloneReportLine,
    extractReportPaths,
    reportCardHTML,
    imageURL,
    fileStreamURL,
    fileDownloadURL,
    thumbImageURL,
    createMediaContext,
    flushGallery,
    isSubmitKey,
  };

  if (typeof module !== "undefined" && module.exports) {
    module.exports = api;
  }

  if (typeof document === "undefined" || typeof document.createElement !== "function") {
    root.HerdrSuperCore = api;
    return;
  }

  // ---------------------------------------------------------------------------
  // DOM builders (browser only).
  // ---------------------------------------------------------------------------

  const ICONS = {
    copy: '<rect x="8" y="8" width="12" height="12" rx="2.5"/><path d="M16 8V6.5A2.5 2.5 0 0 0 13.5 4h-7A2.5 2.5 0 0 0 4 6.5v7A2.5 2.5 0 0 0 6.5 16H8"/>',
    check: '<path d="m5 12.5 4.5 4.5L19 7.5"/>',
    doc: '<path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8Z"/><path d="M14 3v5h5M9 13h6M9 17h4"/>',
    chevron: '<path d="m9 6 6 6-6 6"/>',
    back: '<path d="m15 6-6 6 6 6"/>',
    send: '<path d="M12 19V5M6 11l6-6 6 6"/>',
    refresh: '<path d="M20 11a8 8 0 1 0-2.3 5.7"/><path d="M20 5v6h-6"/>',
    external: '<path d="M14 4h6v6M20 4l-8.5 8.5"/><path d="M18 14v4a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h4"/>',
    close: '<path d="M6 6l12 12M18 6 6 18"/>',
    pen: '<path d="M4 20h4L19 9a2.8 2.8 0 0 0-4-4L4 16Z"/><path d="m13.5 6.5 4 4"/>',
    terminal: '<path d="m5 8 4 4-4 4M12 17h7"/>',
    plus: '<path d="M12 5.5v13M5.5 12h13"/>',
    image: '<rect x="3.5" y="4.5" width="17" height="15" rx="2.5"/><circle cx="9" cy="10" r="1.6"/><path d="m20.5 15.5-4.6-4.6a1.5 1.5 0 0 0-2.1 0L5.5 19.3"/>',
    // Push pin; the body fills in when pinned (.sv-pin-body).
    pin: '<path d="M8 4h8"/><path class="sv-pin-body" d="M9.6 4.2v5.4l-2.9 3.5c-.4.5 0 1.2.6 1.2h9.4c.6 0 1-.7.6-1.2l-2.9-3.5V4.2"/><path d="M12 14.4v5.8"/>',
    // Mark Done (a check in a ring) and reopen (an arrow coming back round).
    done: '<circle cx="12" cy="12" r="8.2"/><path d="m8.4 12.3 2.5 2.5 4.8-5.2"/>',
    reopen: '<path d="M4.5 12a7.5 7.5 0 1 0 2.2-5.3"/><path d="M4.5 4.5v4h4"/>',
    alert: '<circle cx="12" cy="12" r="8.2"/><path d="M12 7.8v5"/><path d="M12 16.1v.1"/>',
    grip: '<circle cx="9" cy="7" r="1"/><circle cx="15" cy="7" r="1"/><circle cx="9" cy="12" r="1"/><circle cx="15" cy="12" r="1"/><circle cx="9" cy="17" r="1"/><circle cx="15" cy="17" r="1"/>',
    sun: '<circle cx="12" cy="12" r="4"/><path d="M12 2.5v2.2M12 19.3v2.2M4.9 4.9l1.6 1.6M17.5 17.5l1.6 1.6M2.5 12h2.2M19.3 12h2.2M4.9 19.1l1.6-1.6M17.5 6.5l1.6-1.6"/>',
    moon: '<path d="M20.2 14.6A8.2 8.2 0 1 1 9.4 3.8a6.4 6.4 0 0 0 10.8 10.8Z"/>',
    monitor: '<rect x="3" y="4" width="18" height="12" rx="2"/><path d="M8 20h8M12 16v4"/>',
    search: '<circle cx="11" cy="11" r="6.5"/><path d="m16.2 16.2 4.3 4.3"/>',
    folder: '<path d="M3.5 6.5A2 2 0 0 1 5.5 4.5h4.2l2 2h6.8a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2h-13a2 2 0 0 1-2-2Z"/>',
    folderOpen: '<path d="M3.5 7A2 2 0 0 1 5.5 5h4l2 2h7a2 2 0 0 1 2 2v1.5H7.2a2 2 0 0 0-1.9 1.4L3.5 18.5Z"/><path d="M5.3 11.9A2 2 0 0 1 7.2 10.5h13.3l-1.9 7.1a2 2 0 0 1-1.9 1.4H5.4a1.9 1.9 0 0 1-1.9-2.4Z"/>',
    paperclip: '<path d="M21.4 11.6 12.2 21a6.5 6.5 0 0 1-9.2-9.2L13 1.9a4.5 4.5 0 0 1 6.4 6.4l-10 10a2.5 2.5 0 0 1-3.5-3.6l9.2-9.2"/>',
    file: '<path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8Z"/><path d="M14 3v5h5"/>',
    code: '<path d="m8.5 8-4 4 4 4M15.5 8l4 4-4 4M13.2 5.5l-2.4 13"/>',
    expand: '<path d="M15 4h5v5M9 20H4v-5M20 4l-6 6M4 20l6-6"/>',
    shrink: '<path d="M4 14h6v6M20 10h-6V4M10 14l-6 6M14 10l6-6"/>',
  };

  function applyTheme(pref, opts = {}) {
    const norm = normalizeThemePreference(pref);
    const win = opts.window || root;
    const doc = opts.document || document;
    const resolved = resolveTheme(norm, opts.matchMedia || (typeof win?.matchMedia === "function" ? win.matchMedia.bind(win) : null));
    const themeColor = THEME_COLORS[resolved] || THEME_COLORS.dark;
    const docEl = doc?.documentElement;
    if (docEl) {
      docEl.setAttribute?.("data-theme", resolved);
      docEl.setAttribute?.("data-theme-pref", norm);
      if (docEl.dataset) {
        docEl.dataset.theme = resolved;
        docEl.dataset.themePref = norm;
      }
    }
    const meta = doc?.querySelector?.('meta[name="theme-color"]');
    if (meta) {
      meta.setAttribute?.("content", themeColor);
    }
    return { pref: norm, resolved, themeColor, meta: themeMeta(norm, resolved) };
  }

  function icon(name, cls = "") {
    return `<svg class="sv-ico${cls ? ` ${cls}` : ""}" viewBox="0 0 24 24" aria-hidden="true" focusable="false">${ICONS[name] || ""}</svg>`;
  }

  function el(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = text;
    return node;
  }

  async function copyText(text) {
    if (!text) return false;
    if (root.isSecureContext && root.navigator?.clipboard?.writeText) {
      try {
        await root.navigator.clipboard.writeText(text);
        return true;
      } catch { /* fall back below */ }
    }
    // The fallback selects a hidden textarea, which takes focus; it goes
    // back afterwards so copying never pulls the reader out of what they
    // were doing. On touch an editable stays blurred: focusing it again
    // would bring the keyboard back up.
    const prev = document.activeElement;
    const ta = document.createElement("textarea");
    ta.value = text;
    ta.readOnly = true;
    ta.setAttribute("aria-hidden", "true");
    ta.style.position = "fixed";
    ta.style.top = "-1000px";
    ta.style.opacity = "0";
    ta.style.fontSize = "16px";
    document.body.appendChild(ta);
    let copied = false;
    try {
      ta.select?.();
      ta.setSelectionRange?.(0, text.length);
      copied = Boolean(document.execCommand?.("copy"));
    } catch {
      copied = false;
    }
    ta.remove();
    if (prev && prev !== document.body && prev !== ta && prev.isConnected !== false &&
      typeof prev.focus === "function" && !(prefersTouch() && isEditableNode(prev))) {
      try { prev.focus({ preventScroll: true }); } catch { /* best effort */ }
    }
    return copied;
  }

  function flashCopyButton(btn, ok) {
    btn.classList.toggle("is-done", ok);
    btn.classList.toggle("is-failed", !ok);
    btn.innerHTML = `${icon(ok ? "check" : "close")}<span class="sv-copy-label">${ok ? "已复制" : "复制失败"}</span>`;
    root.clearTimeout?.(btn._svTimer);
    btn._svTimer = root.setTimeout?.(() => {
      btn.classList.remove("is-done", "is-failed");
      btn.innerHTML = `${icon("copy")}<span class="sv-copy-label">复制</span>`;
    }, 1600);
  }

  // Presses on it leave focus where it was (the composer keeps its caret,
  // the iPad keyboard stays up); the click never reaches what it sits in.
  function keepFocus(node) {
    for (const type of ["pointerdown", "mousedown"]) node.addEventListener(type, (event) => event.preventDefault());
  }

  function createCopyButton(getText, title = "复制", extraClass = "") {
    const btn = el("button", extraClass ? `sv-copy ${extraClass}` : "sv-copy");
    btn.type = "button";
    btn.title = title;
    btn.setAttribute("aria-label", title);
    btn.innerHTML = `${icon("copy")}<span class="sv-copy-label">复制</span>`;
    keepFocus(btn);
    btn.addEventListener("click", async (event) => {
      event.stopPropagation();
      flashCopyButton(btn, await copyText(getText()));
    });
    return btn;
  }

  // A quiet copy button in the corner of every fenced code block in scope
  // (a message or a report). Idempotent per block, and the button is part of
  // the block's node, so polling never re-adds or moves it.
  function hydrateCode(scope) {
    if (typeof window !== "undefined" && scope?.querySelectorAll) window.HerdrSuperMermaid?.hydrate(scope);
    if (typeof scope?.querySelectorAll !== "function") return;
    for (const block of scope.querySelectorAll(".sv-code")) {
      if (block.dataset.svCopy) continue;
      block.dataset.svCopy = "1";
      const code = block.querySelector("code");
      block.appendChild(createCopyButton(() => code?.textContent || "", "复制代码", "sv-code-copy"));
    }
  }

  // ---------------------------------------------------------------------------
  // Image thumbnails and native zero-dependency full-screen lightbox.
  // ---------------------------------------------------------------------------

  function lruSet(map, key, value, maxSize) {
    if (map.has(key)) map.delete(key);
    map.set(key, value);
    while (map.size > maxSize) {
      const oldest = map.keys().next().value;
      map.delete(oldest);
    }
  }

  const seenThumbUrls = new Map();
  const seenViewerImageUrls = new Map();
  const thumbBlobUrls = [];
  const MAX_SEEN_IMAGE_URLS = 256;
  const MAX_THUMB_BLOB_URLS = 64;

  function canRevalidateImageBlob(url) {
    return Boolean(
      url &&
      !/^(data:|blob:)/i.test(url) &&
      typeof root.fetch === "function" &&
      typeof root.URL?.createObjectURL === "function" &&
      typeof root.URL?.revokeObjectURL === "function"
    );
  }

  function trackThumbBlobUrl(objUrl) {
    thumbBlobUrls.push(objUrl);
    while (thumbBlobUrls.length > MAX_THUMB_BLOB_URLS) {
      const old = thumbBlobUrls.shift();
      try { root.URL?.revokeObjectURL?.(old); } catch { /* ignore */ }
    }
  }

  function revalidateRepeatThumb(img, rawSrc) {
    if (!canRevalidateImageBlob(rawSrc)) return;
    if (!seenThumbUrls.has(rawSrc)) {
      lruSet(seenThumbUrls, rawSrc, 1, MAX_SEEN_IMAGE_URLS);
      return;
    }
    lruSet(seenThumbUrls, rawSrc, 1, MAX_SEEN_IMAGE_URLS);
    root.fetch(rawSrc, { cache: "no-cache", credentials: "same-origin" })
      .then((resp) => (resp && resp.ok && typeof resp.blob === "function" ? resp.blob() : null))
      .then((blob) => {
        if (!blob || !img.isConnected) return;
        let objUrl = "";
        try { objUrl = root.URL.createObjectURL(blob); } catch { return; }
        trackThumbBlobUrl(objUrl);
        img.setAttribute("src", objUrl);
      })
      .catch(() => { /* ignore */ });
  }

  // Wires the thumbnails and image references inside freshly rendered HTML:
  // fade-in on load (none when already cached), a quiet file-name fallback on
  // error, scroll-anchor compensation for lazy images above viewport, and
  // click-to-preview. Idempotent per node.
  function hydrateMedia(scope, ctx) {
    if (typeof scope?.querySelectorAll !== "function") return;
    for (const img of scope.querySelectorAll("img.sv-img-el")) {
      const card = img.closest?.(".sv-img");
      if (!card || img.dataset.svReady) continue;
      img.dataset.svReady = "1";
      const rawSrc = img.getAttribute?.("src") || img.src || "";
      revalidateRepeatThumb(img, rawSrc);
      if (img.complete && img.naturalWidth > 0) {
        card.classList.add("is-loaded", "is-instant");
        continue;
      }
      const initialRect = typeof card.getBoundingClientRect === "function"
        ? card.getBoundingClientRect()
        : (typeof img.getBoundingClientRect === "function" ? img.getBoundingClientRect() : null);
      const placeholderH = Number(initialRect?.height) || 0;
      const settle = (ok) => {
        const scroller = typeof ctx?.getScroller === "function"
          ? ctx.getScroller()
          : (typeof document?.getElementById === "function" ? document.getElementById("detail-scroll") : null);
        const detailMsgs = typeof document?.getElementById === "function" ? document.getElementById("detail-messages") : null;
        const unpinned = typeof ctx?.isPinned === "function"
          ? !ctx.isPinned()
          : scroller?.dataset?.pinned === "false";
        const inStream = Boolean(
          scroller &&
          detailMsgs &&
          typeof detailMsgs.contains === "function" &&
          detailMsgs.contains(card) &&
          unpinned
        );
        let oldH = placeholderH;
        let aboveViewport = false;
        if (inStream && typeof img.getBoundingClientRect === "function" && typeof scroller.getBoundingClientRect === "function") {
          const imgRect = img.getBoundingClientRect();
          const cardRect = typeof card.getBoundingClientRect === "function" ? card.getBoundingClientRect() : imgRect;
          const scRect = scroller.getBoundingClientRect();
          if (!(oldH > 0)) oldH = Number(cardRect?.height) || Number(imgRect?.height) || 0;
          const imgBottom = Number(imgRect?.bottom ?? ((Number(imgRect?.top) || 0) + (Number(imgRect?.height) || 0)));
          const scTop = Number(scRect?.top) || 0;
          aboveViewport = imgBottom < scTop;
        }
        card.classList.add(ok ? "is-loaded" : "is-broken");
        if (!ok) card.title = `无法预览：${card.dataset.svImg || ""}`;
        if (inStream && aboveViewport && oldH > 0) {
          const nextRect = typeof card.getBoundingClientRect === "function" ? card.getBoundingClientRect() : img.getBoundingClientRect();
          const newH = Number(nextRect?.height) || 0;
          const delta = newH - oldH;
          if (delta !== 0) {
            scroller.scrollTop = Math.max(0, (Number(scroller.scrollTop) || 0) + delta);
          }
        }
        ctx?.onMediaLoad?.();
      };
      img.addEventListener("load", () => settle(true), { once: true });
      img.addEventListener("error", () => settle(false), { once: true });
    }
    for (const link of scope.querySelectorAll("a[data-sv-img]")) {
      if (link.dataset.svBound) continue;
      link.dataset.svBound = "1";
      link.addEventListener("click", (event) => {
        // Modified clicks keep the browser's own "open in new tab".
        if (event.button > 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
        event.preventDefault();
        event.stopPropagation();
        openImageViewer(link);
      });
    }
  }

  // Every image referenced in the trigger's document, in reading order, so the
  // viewer can page through them. Inline reference chips merge onto their
  // thumbnail; multiple distinct thumbnails sharing the same path remain
  // individually focusable so clicking a specific thumbnail focuses it.
  function viewerItemsFor(link) {
    if (!link) return { items: [], index: 0 };
    const scope = link.closest?.(".sv-media-scope");
    const nodes = scope && typeof scope.querySelectorAll === "function"
      ? Array.from(scope.querySelectorAll("a[data-sv-img]")).filter((node) => node.closest?.(".sv-media-scope") === scope)
      : [link];
    const items = [];
    const byPath = new Map();
    const byNode = new Map();
    const recordNode = (node) => {
      const abs = node.dataset?.svImg;
      if (!abs) return;
      const isCardThumb = Boolean(node.classList?.contains("sv-img"));
      const thumbImg = (isCardThumb ? node.querySelector?.("img.sv-img-el") : null)
        || node.querySelector?.("img.sv-fb-img-el")
        || node.querySelector?.("img.sv-img-el");
      const isThumb = Boolean(isCardThumb || node.classList?.contains("sv-fb-img-link") || thumbImg);
      const caption = (isCardThumb ? node.querySelector?.(".sv-img-cap")?.textContent || "" : "") || node.dataset?.svImgCap || "";
      const src = node.dataset?.svImgSrc || node.dataset?.fullSrc || imageURL(abs);
      const thumbReady = Boolean(thumbImg && thumbImg.complete && thumbImg.naturalWidth > 0);
      const thumbSrc = thumbReady ? (thumbImg.getAttribute?.("src") || thumbImg.src || "") : "";
      if (byPath.has(abs)) {
        const idx = byPath.get(abs);
        const existing = items[idx];
        if (isThumb) {
          if (!existing.hasThumb) {
            existing.hasThumb = true;
            if (caption) existing.caption = caption;
            if (src) existing.src = src;
            if (thumbSrc) existing.msrc = thumbSrc;
            existing.element = node;
            byNode.set(node, idx);
            return;
          }
          const newIdx = items.length;
          byNode.set(node, newIdx);
          items.push({
            abs,
            src,
            caption: caption || baseName(abs),
            msrc: thumbSrc,
            element: node,
            hasThumb: true,
          });
          return;
        }
        byNode.set(node, idx);
        return;
      }
      const newIdx = items.length;
      byPath.set(abs, newIdx);
      byNode.set(node, newIdx);
      items.push({
        abs,
        src,
        caption: caption || baseName(abs),
        msrc: thumbSrc,
        element: isThumb ? node : null,
        hasThumb: isThumb,
      });
    };
    for (const node of nodes) recordNode(node);
    if (!items.length && link.dataset?.svImg) recordNode(link);
    const index = byNode.has(link) ? byNode.get(link) : (byPath.get(link.dataset?.svImg) ?? 0);
    return { items, index };
  }

  let activeViewer = null;
  let viewerReturnFocus = null;
  let viewerScrollLock = null;
  const closingViewerOverlays = new Set();
  const VIEWER_KEY_EVENTS = ["keydown", "keypress", "keyup"];
  const VIEWER_MIN_SCALE = 1;
  const VIEWER_MAX_SCALE = 5;
  const VIEWER_SNAP_EPSILON = 1.01;
  const VIEWER_SWIPE_X_THRESHOLD = 55;
  const VIEWER_SWIPE_Y_THRESHOLD = 90;
  const VIEWER_DOUBLE_TAP_MS = 300;
  const VIEWER_DOUBLE_TAP_DIST = 36;

  function createCoreMediaWatcher(query) {
    let boundFn = null;
    let mq = null;
    let matches = false;
    const update = (ev) => {
      matches = Boolean(ev && "matches" in ev ? ev.matches : mq?.matches);
    };
    const ensure = () => {
      const fn = typeof root.matchMedia === "function" ? root.matchMedia : null;
      if (fn === boundFn) return;
      boundFn = fn;
      mq = fn ? fn.call(root, query) : null;
      matches = Boolean(mq?.matches);
      if (mq?.addEventListener) mq.addEventListener("change", update);
      else if (mq?.addListener) mq.addListener(update);
    };
    return () => {
      ensure();
      return matches;
    };
  }

  const watchCoarsePointer = createCoreMediaWatcher("(pointer: coarse)");
  const watchStandaloneMode = createCoreMediaWatcher("(display-mode: standalone)");

  function isEditableNode(node) {
    return Boolean(node && (node.isContentEditable || /^(?:INPUT|TEXTAREA|SELECT)$/.test(node.tagName || "")));
  }

  function prefersTouch() {
    return watchCoarsePointer();
  }

  function isStandaloneApp() {
    return root.navigator?.standalone === true || watchStandaloneMode();
  }

  function fetchWithTimeout(fetchFn, url, init = {}, timeoutMs = 30000) {
    if (typeof fetchFn !== "function") return Promise.reject(new Error("fetch unavailable"));
    const ms = Number(timeoutMs);
    if (!(ms > 0) || typeof root.setTimeout !== "function") return fetchFn(url, init);
    const outerSignal = init?.signal;
    const AC = typeof root.AbortController === "function" ? root.AbortController : null;
    const ctrl = AC ? new AC() : null;
    const onOuterAbort = () => ctrl?.abort?.();
    if (ctrl && outerSignal) {
      if (outerSignal.aborted) ctrl.abort();
      else outerSignal.addEventListener?.("abort", onOuterAbort, { once: true });
    }
    const opts = ctrl ? { ...init, signal: ctrl.signal } : init;
    let timer = 0;
    let timedOut = false;
    const cleanup = () => {
      if (timer) {
        root.clearTimeout?.(timer);
        timer = 0;
      }
      if (ctrl && outerSignal) outerSignal.removeEventListener?.("abort", onOuterAbort);
    };
    return new Promise((resolve, reject) => {
      timer = root.setTimeout(() => {
        timer = 0;
        timedOut = true;
        ctrl?.abort?.();
        reject(new Error("request timeout"));
      }, ms);
      let req;
      try {
        req = fetchFn(url, opts);
      } catch (err) {
        cleanup();
        reject(err);
        return;
      }
      Promise.resolve(req).then(
        (resp) => {
          cleanup();
          if (!timedOut) resolve(resp);
        },
        (err) => {
          cleanup();
          if (!timedOut) reject(err);
        },
      );
    });
  }

  function isImageViewerOpen() {
    return Boolean(activeViewer);
  }

  function clampNumber(val, min, max) {
    return Math.min(max, Math.max(min, val));
  }

  function cacheBustViewerURL(url, token) {
    const s = String(url || "");
    if (!s) return "";
    const hashIdx = s.indexOf("#");
    const base = hashIdx >= 0 ? s.slice(0, hashIdx) : s;
    const hash = hashIdx >= 0 ? s.slice(hashIdx) : "";
    const cleaned = base.replace(/([?&])_r=[^&]*&?/g, "$1").replace(/[?&]$/, "");
    const sep = cleaned.includes("?") ? "&" : "?";
    return `${cleaned}${sep}_r=${encodeURIComponent(String(token))}${hash}`;
  }

  function lockViewerBodyScroll() {
    if (viewerScrollLock) return;
    const bodyStyle = document?.body?.style;
    const docStyle = document?.documentElement?.style;
    viewerScrollLock = {
      scrollX: Number(root.scrollX) || 0,
      scrollY: Number(root.scrollY) || 0,
      bodyOverflow: bodyStyle ? (bodyStyle.overflow ?? "") : "",
      docOverflow: docStyle ? (docStyle.overflow ?? "") : "",
    };
    if (bodyStyle) bodyStyle.overflow = "hidden";
    if (docStyle) docStyle.overflow = "hidden";
    if (document?.body?.dataset) document.body.dataset.viewerOpen = "true";
  }

  function unlockViewerBodyScroll() {
    if (document?.body?.dataset) delete document.body.dataset.viewerOpen;
    const saved = viewerScrollLock;
    viewerScrollLock = null;
    if (!saved) return;
    if (document?.body?.style) document.body.style.overflow = saved.bodyOverflow;
    if (document?.documentElement?.style) document.documentElement.style.overflow = saved.docOverflow;
    const curX = Number(root.scrollX) || 0;
    const curY = Number(root.scrollY) || 0;
    if ((curX !== saved.scrollX || curY !== saved.scrollY) && typeof root.scrollTo === "function") {
      try { root.scrollTo(saved.scrollX, saved.scrollY); } catch { /* ignore */ }
    }
  }

  function flushClosingViewerOverlays() {
    for (const entry of Array.from(closingViewerOverlays)) {
      closingViewerOverlays.delete(entry);
      if (entry.timer) root.clearTimeout?.(entry.timer);
      entry.node?.removeEventListener?.("transitionend", entry.onEnd);
      try { entry.node?.remove?.(); } catch { /* ignore */ }
    }
  }

  function removeOrphanedViewerNodes() {
    flushClosingViewerOverlays();
    const scope = typeof document?.body?.querySelectorAll === "function"
      ? document.body
      : (typeof document?.querySelectorAll === "function" ? document : null);
    if (!scope) return;
    for (const node of Array.from(scope.querySelectorAll(".sv-lb"))) {
      try { node.remove(); } catch { /* ignore */ }
    }
  }

  function detachViewerKeyListeners() {
    for (const type of VIEWER_KEY_EVENTS) root.removeEventListener?.(type, onViewerKey, true);
  }

  function hasActiveFadeTransition(node) {
    if (!node || typeof root.getComputedStyle !== "function") return false;
    try {
      const style = root.getComputedStyle(node);
      const raw = String(style?.transitionDuration || "").split(",")[0].trim();
      if (!raw) return false;
      const ms = raw.endsWith("ms") ? parseFloat(raw) : parseFloat(raw) * 1000;
      return Number.isFinite(ms) && ms > 0;
    } catch {
      return false;
    }
  }

  // The viewer is modal: while it is open no key reaches the page behind it
  // (composer, search, or /_super/ Esc handler).
  function onViewerKey(event) {
    const viewer = activeViewer;
    if (!viewer) return;
    event.stopPropagation();
    if (event.type !== "keydown" || event.isComposing) return;
    const key = String(event.key || "");
    if (key === "Escape") {
      event.preventDefault();
      closeImageViewer();
      return;
    }
    if (event.metaKey || event.ctrlKey || event.altKey) return;
    if (key === "ArrowLeft") {
      event.preventDefault();
      viewer.prev();
    } else if (key === "ArrowRight") {
      event.preventDefault();
      viewer.next();
    } else if (key === "+" || key === "=") {
      event.preventDefault();
      viewer.zoomByStep(1.35);
    } else if (key === "-" || key === "_") {
      event.preventDefault();
      viewer.zoomByStep(1 / 1.35);
    } else if (key === "0") {
      event.preventDefault();
      viewer.resetZoom(true);
    } else if (key === "Tab") {
      const stops = viewer.focusStops();
      if (!stops.length) return;
      event.preventDefault();
      const at = stops.indexOf(document.activeElement);
      const step = event.shiftKey ? -1 : 1;
      stops[(at + step + stops.length) % stops.length].focus?.({ preventScroll: true });
    }
  }

  function openImageViewer(link) {
    const { items, index: initialIndex } = viewerItemsFor(link);
    if (!items.length || !document?.body) return;
    const prevReturnFocus = activeViewer ? viewerReturnFocus : document.activeElement;
    if (activeViewer) closeImageViewer({ immediate: true, restoreFocus: false });
    removeOrphanedViewerNodes();

    viewerReturnFocus = prevReturnFocus;
    if (viewerReturnFocus && viewerReturnFocus !== document.body) viewerReturnFocus.blur?.();

    const reduceMotion = Boolean(root.matchMedia?.("(prefers-reduced-motion: reduce)")?.matches);

    const overlayEl = el("div", "sv-lb");
    overlayEl.setAttribute("role", "dialog");
    overlayEl.setAttribute("aria-modal", "true");
    overlayEl.setAttribute("aria-label", "图片预览");
    overlayEl.setAttribute("tabindex", "-1");

    const backdropEl = el("div", "sv-lb-backdrop");
    overlayEl.appendChild(backdropEl);

    const topBarEl = el("header", "sv-lb-topbar");
    const counterEl = el("span", "sv-lb-counter");
    const captionEl = el("span", "sv-lb-caption");
    const actionsEl = el("div", "sv-lb-actions");

    const zoomBtn = el("button", "sv-lb-btn sv-lb-zoom-btn", "1:1");
    zoomBtn.setAttribute("type", "button");
    zoomBtn.setAttribute("aria-pressed", "false");
    zoomBtn.setAttribute("aria-label", "切换到 1:1 原始尺寸");
    zoomBtn.title = "切换到 1:1 原始尺寸 (0)";

    const openLink = el("a", "sv-lb-btn sv-lb-open");
    openLink.setAttribute("target", "_blank");
    openLink.setAttribute("rel", "noopener");
    openLink.setAttribute("aria-label", "在新标签页打开原图");
    openLink.title = "在新标签页打开原图";
    openLink.innerHTML = icon("external");

    const closeBtn = el("button", "sv-lb-btn sv-lb-close");
    closeBtn.setAttribute("type", "button");
    closeBtn.setAttribute("aria-label", "关闭 (Esc)");
    closeBtn.title = "关闭 (Esc)";
    closeBtn.innerHTML = icon("close");

    actionsEl.appendChild(zoomBtn);
    actionsEl.appendChild(openLink);
    actionsEl.appendChild(closeBtn);
    topBarEl.appendChild(counterEl);
    topBarEl.appendChild(captionEl);
    topBarEl.appendChild(actionsEl);
    overlayEl.appendChild(topBarEl);

    const stageEl = el("div", "sv-lb-stage");
    const canvasEl = el("div", "sv-lb-canvas");

    const thumbEl = document.createElement("img");
    thumbEl.className = "sv-lb-thumb";
    thumbEl.setAttribute("alt", "");
    thumbEl.setAttribute("aria-hidden", "true");
    thumbEl.hidden = true;

    let imgEl = document.createElement("img");
    imgEl.className = "sv-lb-img";
    imgEl.setAttribute("alt", "");
    imgEl.setAttribute("draggable", "false");

    const spinnerEl = el("div", "sv-lb-spinner");
    spinnerEl.setAttribute("role", "status");
    spinnerEl.setAttribute("aria-label", "加载中");
    spinnerEl.innerHTML = '<span class="sv-lb-spin-ring" aria-hidden="true"></span>';
    spinnerEl.hidden = true;

    const errorEl = el("div", "sv-lb-error");
    errorEl.setAttribute("role", "alert");
    errorEl.hidden = true;
    const errorIconEl = el("div", "sv-lb-error-ico");
    errorIconEl.innerHTML = icon("alert");
    const errorTitleEl = el("div", "sv-lb-error-title", "图片无法加载");
    const errorNameEl = el("div", "sv-lb-error-name");
    const errorActionsEl = el("div", "sv-lb-error-actions");
    const errorRetryBtn = el("button", "sv-lb-error-btn sv-lb-error-retry", "重试");
    errorRetryBtn.setAttribute("type", "button");
    const errorOpenLink = el("a", "sv-lb-error-btn sv-lb-error-open", "新标签打开");
    errorOpenLink.setAttribute("target", "_blank");
    errorOpenLink.setAttribute("rel", "noopener");
    errorActionsEl.appendChild(errorRetryBtn);
    errorActionsEl.appendChild(errorOpenLink);
    errorEl.appendChild(errorIconEl);
    errorEl.appendChild(errorTitleEl);
    errorEl.appendChild(errorNameEl);
    errorEl.appendChild(errorActionsEl);

    canvasEl.appendChild(thumbEl);
    canvasEl.appendChild(imgEl);
    canvasEl.appendChild(spinnerEl);
    canvasEl.appendChild(errorEl);
    stageEl.appendChild(canvasEl);
    overlayEl.appendChild(stageEl);

    const prevBtn = el("button", "sv-lb-nav sv-lb-prev");
    prevBtn.setAttribute("type", "button");
    prevBtn.setAttribute("aria-label", "上一张 (←)");
    prevBtn.title = "上一张 (←)";
    prevBtn.innerHTML = icon("back");

    const nextBtn = el("button", "sv-lb-nav sv-lb-next");
    nextBtn.setAttribute("type", "button");
    nextBtn.setAttribute("aria-label", "下一张 (→)");
    nextBtn.title = "下一张 (→)";
    nextBtn.innerHTML = icon("chevron");

    overlayEl.appendChild(prevBtn);
    overlayEl.appendChild(nextBtn);

    const state = {
      index: clampNumber(initialIndex, 0, items.length - 1),
      scale: VIEWER_MIN_SCALE,
      tx: 0,
      ty: 0,
      loading: false,
      loaded: false,
      error: false,
      loadSeq: 0,
      retryCount: 0,
      baseMetrics: null,
      dragging: false,
      didDrag: false,
      dragStartX: 0,
      dragStartY: 0,
      dragStartTx: 0,
      dragStartTy: 0,
      lastTouchTime: 0,
      touchMode: "none",
      touchStartX: 0,
      touchStartY: 0,
      touchLastX: 0,
      touchLastY: 0,
      touchStartTx: 0,
      touchStartTy: 0,
      touchMoved: false,
      pinch: null,
      lastTap: null,
      openRafId: 0,
      blobUrl: "",
      fetchCtrl: null,
    };

    function revokeBlobUrl() {
      if (state.blobUrl) {
        try { root.URL?.revokeObjectURL?.(state.blobUrl); } catch { /* ignore */ }
        state.blobUrl = "";
      }
    }

    function abortImageFetch() {
      if (state.fetchCtrl) {
        try { state.fetchCtrl.abort(); } catch { /* ignore */ }
        state.fetchCtrl = null;
      }
    }

    const fmtPx = (n) => Math.round(n * 100) / 100;
    const fmtScale = (n) => Math.round(n * 10000) / 10000;

    function getMetrics() {
      const sr = stageEl.getBoundingClientRect?.();
      const vpLeft = Number(sr?.left) || 0;
      const vpTop = Number(sr?.top) || 0;
      const vpW = Number(sr?.width) || Number(root.innerWidth) || 800;
      const vpH = Number(sr?.height) || Number(root.innerHeight) || 600;
      if (state.scale <= VIEWER_SNAP_EPSILON || !state.baseMetrics) {
        const ir = imgEl.getBoundingClientRect?.();
        const offW = Number(imgEl.offsetWidth) || 0;
        const offH = Number(imgEl.offsetHeight) || 0;
        let baseW = 0;
        let baseH = 0;
        if (offW > 0 && offH > 0) {
          baseW = offW;
          baseH = offH;
        } else if (state.scale <= VIEWER_SNAP_EPSILON && Number(ir?.width) > 0 && Number(ir?.height) > 0) {
          baseW = Number(ir.width);
          baseH = Number(ir.height);
        } else if (state.baseMetrics && state.baseMetrics.baseW > 0 && state.baseMetrics.baseH > 0) {
          baseW = state.baseMetrics.baseW;
          baseH = state.baseMetrics.baseH;
        } else if (imgEl.naturalWidth > 0 && imgEl.naturalHeight > 0) {
          const availW = Math.max(1, vpW - 32);
          const availH = Math.max(1, vpH - 76);
          const fit = Math.min(1, availW / imgEl.naturalWidth, availH / imgEl.naturalHeight);
          baseW = imgEl.naturalWidth * fit;
          baseH = imgEl.naturalHeight * fit;
        } else {
          baseW = Math.max(1, vpW);
          baseH = Math.max(1, vpH);
        }
        let originX = vpLeft + vpW / 2;
        let originY = vpTop + vpH / 2;
        if (state.scale <= VIEWER_SNAP_EPSILON && Number(ir?.width) > 0 && Number(ir?.height) > 0) {
          originX = (Number(ir.left) || 0) + Number(ir.width) / 2;
          originY = (Number(ir.top) || 0) + Number(ir.height) / 2;
        } else if (state.baseMetrics) {
          originX = state.baseMetrics.originX;
          originY = state.baseMetrics.originY;
        }
        state.baseMetrics = { baseW, baseH, originX, originY };
      }
      return {
        vpLeft,
        vpTop,
        vpW,
        vpH,
        baseW: state.baseMetrics.baseW,
        baseH: state.baseMetrics.baseH,
        originX: state.baseMetrics.originX,
        originY: state.baseMetrics.originY,
      };
    }

    function computeNaturalScale(metrics) {
      if (imgEl.naturalWidth > 0 && metrics.baseW > 0) {
        return imgEl.naturalWidth / metrics.baseW;
      }
      return 0;
    }

    function clampTransform(scale, tx, ty, metrics) {
      const clampedScale = clampNumber(scale, VIEWER_MIN_SCALE, VIEWER_MAX_SCALE);
      if (clampedScale <= VIEWER_SNAP_EPSILON) {
        return { scale: VIEWER_MIN_SCALE, tx: 0, ty: 0 };
      }
      const scaledW = metrics.baseW * clampedScale;
      const scaledH = metrics.baseH * clampedScale;
      let nextTx = tx;
      let nextTy = ty;
      if (scaledW <= metrics.vpW) {
        nextTx = 0;
      } else {
        const minTx = (metrics.vpLeft + metrics.vpW) - scaledW / 2 - metrics.originX;
        const maxTx = metrics.vpLeft + scaledW / 2 - metrics.originX;
        nextTx = clampNumber(tx, Math.min(minTx, maxTx), Math.max(minTx, maxTx));
      }
      if (scaledH <= metrics.vpH) {
        nextTy = 0;
      } else {
        const minTy = (metrics.vpTop + metrics.vpH) - scaledH / 2 - metrics.originY;
        const maxTy = metrics.vpTop + scaledH / 2 - metrics.originY;
        nextTy = clampNumber(ty, Math.min(minTy, maxTy), Math.max(minTy, maxTy));
      }
      return { scale: clampedScale, tx: nextTx, ty: nextTy };
    }

    function syncZoomUI() {
      const zoomed = state.scale > VIEWER_SNAP_EPSILON;
      overlayEl.classList.toggle("is-zoomed", zoomed);
      overlayEl.classList.toggle("is-dragging", Boolean(state.dragging));
      if (overlayEl.dataset) {
        overlayEl.dataset.scale = String(fmtScale(state.scale));
        overlayEl.dataset.zoomed = zoomed ? "true" : "false";
        overlayEl.dataset.tx = String(fmtPx(state.tx));
        overlayEl.dataset.ty = String(fmtPx(state.ty));
      }
      zoomBtn.textContent = zoomed ? "适配" : "1:1";
      zoomBtn.setAttribute("aria-pressed", zoomed ? "true" : "false");
      zoomBtn.classList.toggle("is-active", zoomed);
      zoomBtn.title = zoomed ? "适配窗口 (0)" : "切换到 1:1 原始尺寸 (0)";
      zoomBtn.setAttribute("aria-label", zoomed ? "适配窗口" : "切换到 1:1 原始尺寸");
      zoomBtn.disabled = Boolean(state.error);
    }

    function applyTransform(nextScale, nextTx, nextTy, animate = false) {
      const metrics = getMetrics();
      const clamped = clampTransform(nextScale, nextTx, nextTy, metrics);
      state.scale = clamped.scale;
      state.tx = clamped.tx;
      state.ty = clamped.ty;
      imgEl.classList.toggle("is-animating", Boolean(animate && !reduceMotion));
      if (state.scale <= VIEWER_SNAP_EPSILON) {
        imgEl.style.transform = "";
      } else {
        imgEl.style.transform = `translate3d(${fmtPx(state.tx)}px, ${fmtPx(state.ty)}px, 0) scale(${fmtScale(state.scale)})`;
      }
      syncZoomUI();
    }

    function zoomAt(targetScale, clientX, clientY, animate = false) {
      if (state.error) return;
      const metrics = getMetrics();
      const s0 = state.scale || VIEWER_MIN_SCALE;
      const s1 = clampNumber(targetScale, VIEWER_MIN_SCALE, VIEWER_MAX_SCALE);
      if (s1 <= VIEWER_SNAP_EPSILON) {
        applyTransform(VIEWER_MIN_SCALE, 0, 0, animate);
        return;
      }
      const cx = Number.isFinite(clientX) ? clientX : metrics.originX;
      const cy = Number.isFinite(clientY) ? clientY : metrics.originY;
      const px = cx - metrics.originX;
      const py = cy - metrics.originY;
      const ratio = s1 / s0;
      const nextTx = px - (px - state.tx) * ratio;
      const nextTy = py - (py - state.ty) * ratio;
      applyTransform(s1, nextTx, nextTy, animate);
    }

    function resetZoom(animate = false) {
      applyTransform(VIEWER_MIN_SCALE, 0, 0, animate);
    }

    function toggleOneToOne() {
      if (state.error) return;
      if (state.scale > VIEWER_SNAP_EPSILON) {
        resetZoom(true);
        return;
      }
      const metrics = getMetrics();
      const natScale = computeNaturalScale(metrics);
      const target = natScale > 1.05 ? clampNumber(natScale, 1.05, VIEWER_MAX_SCALE) : 2;
      applyTransform(target, 0, 0, true);
    }

    function togglePointZoom(clientX, clientY) {
      if (state.error) return;
      if (state.scale > VIEWER_SNAP_EPSILON) {
        resetZoom(true);
        return;
      }
      const metrics = getMetrics();
      const natScale = computeNaturalScale(metrics);
      const target = clampNumber(Math.max(2, natScale || 2), 2, VIEWER_MAX_SCALE);
      zoomAt(target, clientX, clientY, true);
    }

    function zoomByStep(factor) {
      if (state.error) return;
      const metrics = getMetrics();
      const next = state.scale * factor;
      zoomAt(next, metrics.originX, metrics.originY, true);
    }

    function clearSwipeFeedback(animate = false) {
      canvasEl.classList.toggle("is-swiping-back", Boolean(animate && !reduceMotion));
      canvasEl.style.transform = "";
      backdropEl.style.opacity = "";
    }

    function syncSlideChrome() {
      const cur = items[state.index];
      const total = items.length;
      counterEl.textContent = `${state.index + 1} / ${total}`;
      captionEl.textContent = cur ? cur.caption : "";
      captionEl.title = cur ? (cur.abs || cur.caption || "") : "";
      if (cur?.src) {
        openLink.setAttribute("href", cur.src);
        errorOpenLink.setAttribute("href", cur.src);
      }
      if (overlayEl.dataset) {
        overlayEl.dataset.index = String(state.index);
        overlayEl.dataset.count = String(total);
      }
      const multi = total > 1;
      prevBtn.hidden = !multi;
      nextBtn.hidden = !multi;
      prevBtn.disabled = !multi || state.index <= 0;
      nextBtn.disabled = !multi || state.index >= total - 1;
    }

    function onImgLoad(seq) {
      if (seq !== state.loadSeq || activeViewer !== viewer || state.loaded) return;
      state.loading = false;
      state.loaded = true;
      state.error = false;
      state.baseMetrics = null;
      spinnerEl.hidden = true;
      thumbEl.hidden = true;
      thumbEl.removeAttribute?.("src");
      errorEl.hidden = true;
      imgEl.hidden = false;
      imgEl.classList.remove("is-loading");
      syncZoomUI();
    }

    function onImgError(seq) {
      if (seq !== state.loadSeq || activeViewer !== viewer) return;
      const cur = items[state.index];
      state.loading = false;
      state.loaded = false;
      state.error = true;
      state.baseMetrics = null;
      spinnerEl.hidden = true;
      thumbEl.hidden = true;
      thumbEl.removeAttribute?.("src");
      imgEl.hidden = true;
      imgEl.classList.remove("is-loading");
      errorNameEl.textContent = cur ? (cur.caption || baseName(cur.abs) || cur.src) : "";
      if (cur?.src) errorOpenLink.setAttribute("href", cur.src);
      errorEl.hidden = false;
      resetZoom(false);
    }

    const handleLoadEvent = () => onImgLoad(state.loadSeq);
    const handleErrorEvent = () => onImgError(state.loadSeq);

    function mountFreshImage() {
      if (imgEl) {
        imgEl.removeEventListener?.("load", handleLoadEvent);
        imgEl.removeEventListener?.("error", handleErrorEvent);
        imgEl.removeEventListener?.("dblclick", onImgDblClick);
      }
      const fresh = document.createElement("img");
      fresh.className = "sv-lb-img is-loading";
      fresh.setAttribute("alt", "");
      fresh.setAttribute("draggable", "false");
      fresh.addEventListener("load", handleLoadEvent);
      fresh.addEventListener("error", handleErrorEvent);
      fresh.addEventListener("dblclick", onImgDblClick);
      if (imgEl && (imgEl.parentNode === canvasEl || imgEl.parent === canvasEl)) {
        canvasEl.insertBefore(fresh, imgEl);
        imgEl.remove();
      } else {
        canvasEl.insertBefore(fresh, spinnerEl);
      }
      imgEl = fresh;
      return fresh;
    }

    function loadSlide(nextIdx, opts = {}) {
      const clampedIdx = clampNumber(nextIdx, 0, items.length - 1);
      state.index = clampedIdx;
      state.loadSeq += 1;
      const mySeq = state.loadSeq;
      state.loading = true;
      state.loaded = false;
      state.error = false;
      state.baseMetrics = null;
      if (opts.retry) state.retryCount += 1;
      else state.retryCount = 0;
      abortImageFetch();
      revokeBlobUrl();
      clearSwipeFeedback(false);
      mountFreshImage();
      resetZoom(false);
      syncSlideChrome();

      const cur = items[clampedIdx];
      errorEl.hidden = true;
      spinnerEl.hidden = false;
      imgEl.hidden = false;
      imgEl.classList.add("is-loading");
      imgEl.setAttribute("alt", cur?.caption || "");

      const loadUrl = opts.retry
        ? cacheBustViewerURL(cur.src, `${Date.now()}-${state.retryCount}`)
        : cur.src;
      const alreadySeen = Boolean(cur?.src && seenViewerImageUrls.has(cur.src));
      if (cur?.src) lruSet(seenViewerImageUrls, cur.src, 1, MAX_SEEN_IMAGE_URLS);

      if (!opts.retry && !alreadySeen && cur?.msrc) {
        thumbEl.setAttribute("src", cur.msrc);
        thumbEl.hidden = false;
      } else {
        thumbEl.hidden = true;
        thumbEl.removeAttribute?.("src");
      }

      if (alreadySeen && !opts.retry && canRevalidateImageBlob(loadUrl)) {
        const ctrl = typeof root.AbortController === "function" ? new root.AbortController() : null;
        state.fetchCtrl = ctrl;
        root.fetch(loadUrl, {
          cache: "no-cache",
          credentials: "same-origin",
          ...(ctrl ? { signal: ctrl.signal } : {}),
        }).then((resp) => {
          if (mySeq !== state.loadSeq || activeViewer !== viewer) return null;
          if (!resp || !resp.ok || typeof resp.blob !== "function") {
            imgEl.setAttribute("src", loadUrl);
            if (imgEl.complete && imgEl.naturalWidth > 0) onImgLoad(mySeq);
            return null;
          }
          return resp.blob();
        }).then((blob) => {
          if (!blob || mySeq !== state.loadSeq || activeViewer !== viewer) return;
          let objUrl = "";
          try {
            objUrl = root.URL.createObjectURL(blob);
          } catch {
            imgEl.setAttribute("src", loadUrl);
            return;
          }
          state.blobUrl = objUrl;
          imgEl.setAttribute("src", objUrl);
          if (imgEl.complete && imgEl.naturalWidth > 0) {
            onImgLoad(mySeq);
          }
        }).catch((err) => {
          if (mySeq !== state.loadSeq || activeViewer !== viewer) return;
          if (err && err.name === "AbortError") return;
          onImgError(mySeq);
        });
        return;
      }

      imgEl.setAttribute("src", loadUrl);
      if (imgEl.complete && imgEl.naturalWidth > 0) {
        onImgLoad(mySeq);
      }
    }

    function prev() {
      if (state.index > 0) loadSlide(state.index - 1);
    }

    function next() {
      if (state.index < items.length - 1) loadSlide(state.index + 1);
    }

    // Mouse drag panning (zoomed) — attaches window move/up only while dragging.
    function stopMouseDrag() {
      if (!state.dragging) return;
      state.dragging = false;
      root.removeEventListener?.("mousemove", onWindowMouseMove);
      root.removeEventListener?.("mouseup", onWindowMouseUp);
      root.removeEventListener?.("blur", stopMouseDrag);
      syncZoomUI();
    }

    function onWindowMouseMove(event) {
      if (!state.dragging || activeViewer !== viewer) {
        stopMouseDrag();
        return;
      }
      const dx = (Number(event.clientX) || 0) - state.dragStartX;
      const dy = (Number(event.clientY) || 0) - state.dragStartY;
      if (Math.hypot(dx, dy) > 4) state.didDrag = true;
      applyTransform(state.scale, state.dragStartTx + dx, state.dragStartTy + dy, false);
    }

    function onWindowMouseUp() {
      stopMouseDrag();
    }

    function onOverlayMouseDown(event) {
      if (event.button === 0) state.didDrag = false;
    }

    function onStageMouseDown(event) {
      if (event.button !== 0 || state.error) return;
      if (Date.now() - state.lastTouchTime < 500) return;
      state.didDrag = false;
      if (state.scale <= VIEWER_SNAP_EPSILON) return;
      if (event.target !== imgEl && event.target !== stageEl && event.target !== canvasEl) return;
      event.preventDefault?.();
      state.dragging = true;
      state.dragStartX = Number(event.clientX) || 0;
      state.dragStartY = Number(event.clientY) || 0;
      state.dragStartTx = state.tx;
      state.dragStartTy = state.ty;
      syncZoomUI();
      root.addEventListener?.("mousemove", onWindowMouseMove);
      root.addEventListener?.("mouseup", onWindowMouseUp);
      root.addEventListener?.("blur", stopMouseDrag);
    }

    // Mouse wheel zoom centered on cursor.
    function onStageWheel(event) {
      if (activeViewer !== viewer) return;
      event.preventDefault?.();
      event.stopPropagation?.();
      if (state.error) return;
      let dy = Number(event.deltaY) || 0;
      if (event.deltaMode === 1) dy *= 16;
      else if (event.deltaMode === 2) dy *= 300;
      if (dy === 0) return;
      const clampedDy = clampNumber(dy, -180, 180);
      const sensitivity = event.ctrlKey ? 0.01 : 0.0025;
      const factor = Math.exp(-clampedDy * sensitivity);
      const nextScale = clampNumber(state.scale * factor, VIEWER_MIN_SCALE, VIEWER_MAX_SCALE);
      zoomAt(nextScale, Number(event.clientX), Number(event.clientY), false);
    }

    // Double-click on image toggles Fit <-> Zoomed around click point.
    function onImgDblClick(event) {
      if (state.error) return;
      event.preventDefault?.();
      event.stopPropagation?.();
      togglePointZoom(Number(event.clientX), Number(event.clientY));
    }

    // Backdrop blank-area click closes lightbox (outside image, toolbar, arrows, error box).
    function onOverlayClick(event) {
      if (state.didDrag) {
        state.didDrag = false;
        return;
      }
      const t = event.target;
      if (t === backdropEl || t === stageEl || t === canvasEl || t === overlayEl) {
        event.preventDefault?.();
        event.stopPropagation?.();
        closeImageViewer();
      }
    }

    // Touch gestures: 2-finger pinch-to-zoom, zoomed 1-finger pan, double-tap,
    // unzoomed horizontal slide swipe, and vertical downward dismiss.
    function startPinch(touches) {
      const t0 = touches[0];
      const t1 = touches[1];
      const x0 = Number(t0.clientX) || 0;
      const y0 = Number(t0.clientY) || 0;
      const x1 = Number(t1.clientX) || 0;
      const y1 = Number(t1.clientY) || 0;
      clearSwipeFeedback(false);
      state.touchMode = "pinch";
      state.touchMoved = true;
      state.pinch = {
        dist0: Math.max(1, Math.hypot(x1 - x0, y1 - y0)),
        midX0: (x0 + x1) / 2,
        midY0: (y0 + y1) / 2,
        scale0: state.scale,
        tx0: state.tx,
        ty0: state.ty,
      };
    }

    function onStageTouchStart(event) {
      if (activeViewer !== viewer) return;
      if (errorEl.contains?.(event.target)) return;
      const touches = event.touches || [];
      state.lastTouchTime = Date.now();
      if (touches.length >= 2) {
        event.preventDefault?.();
        if (!state.error) startPinch(touches);
        return;
      }
      if (touches.length !== 1) return;
      const t0 = touches[0];
      state.touchStartX = Number(t0.clientX) || 0;
      state.touchStartY = Number(t0.clientY) || 0;
      state.touchLastX = state.touchStartX;
      state.touchLastY = state.touchStartY;
      state.touchMoved = false;
      state.pinch = null;
      canvasEl.classList.remove("is-swiping-back");
      if (state.scale > 1.02 && !state.error) {
        state.touchMode = "pan";
        state.touchStartTx = state.tx;
        state.touchStartTy = state.ty;
      } else {
        state.touchMode = "idle";
      }
    }

    function onStageTouchMove(event) {
      if (activeViewer !== viewer) return;
      const touches = event.touches || [];
      state.lastTouchTime = Date.now();
      if (touches.length >= 2 && !state.error) {
        event.preventDefault?.();
        if (state.touchMode !== "pinch" || !state.pinch) {
          startPinch(touches);
          return;
        }
        const t0 = touches[0];
        const t1 = touches[1];
        const x0 = Number(t0.clientX) || 0;
        const y0 = Number(t0.clientY) || 0;
        const x1 = Number(t1.clientX) || 0;
        const y1 = Number(t1.clientY) || 0;
        const dist = Math.max(1, Math.hypot(x1 - x0, y1 - y0));
        const midX = (x0 + x1) / 2;
        const midY = (y0 + y1) / 2;
        const metrics = getMetrics();
        const nextScale = clampNumber(state.pinch.scale0 * (dist / state.pinch.dist0), VIEWER_MIN_SCALE, VIEWER_MAX_SCALE);
        const ratio = nextScale / (state.pinch.scale0 || 1);
        const px0 = state.pinch.midX0 - metrics.originX;
        const py0 = state.pinch.midY0 - metrics.originY;
        const px = midX - metrics.originX;
        const py = midY - metrics.originY;
        const nextTx = px - (px0 - state.pinch.tx0) * ratio;
        const nextTy = py - (py0 - state.pinch.ty0) * ratio;
        applyTransform(nextScale, nextTx, nextTy, false);
        return;
      }
      if (touches.length !== 1) return;
      const t0 = touches[0];
      const curX = Number(t0.clientX) || 0;
      const curY = Number(t0.clientY) || 0;
      state.touchLastX = curX;
      state.touchLastY = curY;
      const dx = curX - state.touchStartX;
      const dy = curY - state.touchStartY;

      if (state.touchMode === "pan") {
        event.preventDefault?.();
        if (Math.hypot(dx, dy) > 4) state.touchMoved = true;
        applyTransform(state.scale, state.touchStartTx + dx, state.touchStartTy + dy, false);
        return;
      }
      if (state.touchMode === "idle") {
        if (Math.hypot(dx, dy) < 10) return;
        state.touchMoved = true;
        if (Math.abs(dx) > Math.abs(dy) * 1.15) {
          state.touchMode = "swipe-x";
        } else if (dy > 0 && Math.abs(dy) > Math.abs(dx) * 1.15) {
          state.touchMode = "swipe-y";
        } else {
          state.touchMode = "none";
          return;
        }
      }
      if (state.touchMode === "swipe-x") {
        event.preventDefault?.();
        const atEdge = (dx > 0 && state.index <= 0) || (dx < 0 && state.index >= items.length - 1);
        const offsetX = atEdge ? dx * 0.28 : dx;
        canvasEl.style.transform = `translate3d(${fmtPx(offsetX)}px, 0, 0)`;
      } else if (state.touchMode === "swipe-y") {
        event.preventDefault?.();
        const offsetY = Math.max(0, dy);
        canvasEl.style.transform = `translate3d(0, ${fmtPx(offsetY)}px, 0)`;
        backdropEl.style.opacity = String(clampNumber(1 - offsetY / 360, 0.25, 1));
      }
    }

    function onStageTouchEnd(event) {
      if (activeViewer !== viewer) return;
      const touches = event.touches || [];
      const now = Date.now();
      state.lastTouchTime = now;
      const mode = state.touchMode;
      if (mode === "pinch") {
        if (touches.length === 1 && state.scale > 1.02) {
          const t0 = touches[0];
          state.touchMode = "pan";
          state.touchStartX = Number(t0.clientX) || 0;
          state.touchStartY = Number(t0.clientY) || 0;
          state.touchStartTx = state.tx;
          state.touchStartTy = state.ty;
          state.pinch = null;
          return;
        }
        state.touchMode = "none";
        state.pinch = null;
        if (state.scale <= 1.02) resetZoom(true);
        return;
      }

      const endTouch = event.changedTouches?.[0];
      const endX = endTouch && Number.isFinite(Number(endTouch.clientX)) ? Number(endTouch.clientX) : state.touchLastX;
      const endY = endTouch && Number.isFinite(Number(endTouch.clientY)) ? Number(endTouch.clientY) : state.touchLastY;
      const dx = endX - state.touchStartX;
      const dy = endY - state.touchStartY;
      state.touchMode = "none";

      if (mode === "swipe-x") {
        if (dx < -VIEWER_SWIPE_X_THRESHOLD && state.index < items.length - 1) {
          clearSwipeFeedback(false);
          next();
        } else if (dx > VIEWER_SWIPE_X_THRESHOLD && state.index > 0) {
          clearSwipeFeedback(false);
          prev();
        } else {
          clearSwipeFeedback(true);
        }
        return;
      }
      if (mode === "swipe-y") {
        if (dy > VIEWER_SWIPE_Y_THRESHOLD) {
          closeImageViewer();
        } else {
          clearSwipeFeedback(true);
        }
        return;
      }
      if (!state.touchMoved && event.type === "touchend" && touches.length === 0 && !state.error) {
        const tapTarget = event.target;
        const onImage = tapTarget === imgEl;
        if (onImage) {
          const prevTap = state.lastTap;
          if (
            prevTap &&
            (now - prevTap.time) <= VIEWER_DOUBLE_TAP_MS &&
            Math.hypot(state.touchStartX - prevTap.x, state.touchStartY - prevTap.y) <= VIEWER_DOUBLE_TAP_DIST
          ) {
            state.lastTap = null;
            event.preventDefault?.();
            togglePointZoom(state.touchStartX, state.touchStartY);
          } else {
            state.lastTap = { time: now, x: state.touchStartX, y: state.touchStartY };
          }
        } else {
          state.lastTap = null;
        }
      }
    }

    function onWindowResize() {
      if (activeViewer !== viewer) return;
      state.baseMetrics = null;
      if (state.scale > VIEWER_SNAP_EPSILON) {
        applyTransform(state.scale, state.tx, state.ty, false);
      }
    }

    zoomBtn.addEventListener("click", (e) => {
      e.stopPropagation?.();
      toggleOneToOne();
    });
    closeBtn.addEventListener("click", (e) => {
      e.stopPropagation?.();
      closeImageViewer();
    });
    openLink.addEventListener("click", (e) => {
      e.stopPropagation?.();
    });
    prevBtn.addEventListener("click", (e) => {
      e.stopPropagation?.();
      prev();
    });
    nextBtn.addEventListener("click", (e) => {
      e.stopPropagation?.();
      next();
    });
    errorRetryBtn.addEventListener("click", (e) => {
      e.stopPropagation?.();
      loadSlide(state.index, { retry: true });
    });
    errorOpenLink.addEventListener("click", (e) => {
      e.stopPropagation?.();
    });
    overlayEl.addEventListener("mousedown", onOverlayMouseDown);
    overlayEl.addEventListener("click", onOverlayClick);
    stageEl.addEventListener("mousedown", onStageMouseDown);
    stageEl.addEventListener("wheel", onStageWheel, { passive: false });
    stageEl.addEventListener("touchstart", onStageTouchStart, { passive: false });
    stageEl.addEventListener("touchmove", onStageTouchMove, { passive: false });
    stageEl.addEventListener("touchend", onStageTouchEnd, { passive: false });
    stageEl.addEventListener("touchcancel", onStageTouchEnd, { passive: false });

    function focusStops() {
      const candidates = [zoomBtn, openLink, closeBtn, prevBtn, nextBtn];
      if (!errorEl.hidden) candidates.push(errorRetryBtn, errorOpenLink);
      return candidates.filter((node) => node && !node.hidden && !node.disabled);
    }

    function teardown(opts = {}) {
      const immediate = Boolean(opts.immediate) || reduceMotion;
      state.loadSeq += 1;
      abortImageFetch();
      revokeBlobUrl();
      if (state.openRafId) {
        root.cancelAnimationFrame?.(state.openRafId);
        state.openRafId = 0;
      }
      stopMouseDrag();
      root.removeEventListener?.("resize", onWindowResize);
      imgEl.removeEventListener?.("load", handleLoadEvent);
      imgEl.removeEventListener?.("error", handleErrorEvent);
      imgEl.removeEventListener?.("dblclick", onImgDblClick);
      if (immediate || !hasActiveFadeTransition(overlayEl)) {
        try { overlayEl.remove(); } catch { /* ignore */ }
        return;
      }
      overlayEl.style.pointerEvents = "none";
      overlayEl.classList.remove("is-open");
      overlayEl.classList.add("is-closing");
      const entry = { node: overlayEl, timer: 0, onEnd: null };
      const finish = () => {
        if (!closingViewerOverlays.has(entry)) return;
        closingViewerOverlays.delete(entry);
        if (entry.timer) root.clearTimeout?.(entry.timer);
        overlayEl.removeEventListener?.("transitionend", entry.onEnd);
        try { overlayEl.remove(); } catch { /* ignore */ }
      };
      entry.onEnd = (ev) => {
        if (!ev || ev.target === overlayEl) finish();
      };
      closingViewerOverlays.add(entry);
      overlayEl.addEventListener("transitionend", entry.onEnd);
      if (typeof root.setTimeout === "function") {
        entry.timer = root.setTimeout(finish, 200);
      } else {
        finish();
      }
    }

    const viewer = {
      element: overlayEl,
      items,
      state,
      prev,
      next,
      zoomByStep,
      resetZoom,
      toggleOneToOne,
      focusStops,
      teardown,
    };

    activeViewer = viewer;
    lockViewerBodyScroll();
    document.body.appendChild(overlayEl);
    for (const type of VIEWER_KEY_EVENTS) root.addEventListener?.(type, onViewerKey, true);
    root.addEventListener?.("resize", onWindowResize);

    loadSlide(state.index);
    if (reduceMotion || typeof root.requestAnimationFrame !== "function") {
      overlayEl.classList.add("is-open");
    } else {
      state.openRafId = root.requestAnimationFrame(() => {
        state.openRafId = 0;
        if (activeViewer === viewer) overlayEl.classList.add("is-open");
      });
    }
    closeBtn.focus?.({ preventScroll: true });
  }

  function closeImageViewer(opts = {}) {
    const viewer = activeViewer;
    activeViewer = null;
    detachViewerKeyListeners();
    unlockViewerBodyScroll();
    if (viewer) {
      viewer.teardown({ immediate: Boolean(opts?.immediate) });
    } else {
      removeOrphanedViewerNodes();
    }
    const back = viewerReturnFocus;
    viewerReturnFocus = null;
    if (
      opts?.restoreFocus !== false &&
      back?.isConnected &&
      back !== document.body &&
      typeof back.focus === "function" &&
      !(isEditableNode(back) && prefersTouch())
    ) {
      back.focus({ preventScroll: true });
    }
  }

  // ---------------------------------------------------------------------------
  // External link confirmation dialog (matches Terminal's OSC 8 link dialog so
  // clicking http(s) links never traps an iOS PWA inside an in-app browser).
  // ---------------------------------------------------------------------------

  let linkDialogState = null;

  function isIOSDevice() {
    const ua = String(root.navigator?.userAgent || "");
    const plat = String(root.navigator?.platform || "");
    const touchPoints = Number(root.navigator?.maxTouchPoints) || 0;
    const isMacTouch = touchPoints > 1 && (/Macintosh/i.test(ua) || /^Mac/i.test(plat));
    return /iPhone|iPad|iPod/i.test(ua) || isMacTouch;
  }

  function isLinkDialogOpen() {
    return Boolean(linkDialogState && !linkDialogState.backdrop.hidden);
  }

  function openExternalURL(uri) {
    const target = String(uri || "").trim();
    if (!/^https?:\/\//i.test(target)) return;
    // iOS Home Screen apps trap window.open() in a cookie-less in-app browser;
    // hand off to Safari via x-safari-, matching Terminal's mobile.js.
    if (isIOSDevice() && isStandaloneApp()) {
      try {
        const navWin = root.top && root.top !== root ? root.top : root;
        if (navWin?.location) {
          navWin.location.href = `x-safari-${target}`;
          return;
        }
      } catch {
        // Fall through to current window.
      }
      if (root.location) {
        root.location.href = `x-safari-${target}`;
        return;
      }
    }
    const opened = root.open?.(target, "_blank", "noopener,noreferrer");
    if (opened) {
      try { opened.opener = null; } catch { /* cross-origin */ }
    }
  }

  function onLinkDialogKey(event) {
    const st = linkDialogState;
    if (!st || st.backdrop.hidden) return;
    event.stopPropagation();
    if (event.type !== "keydown" || event.isComposing) return;
    if (event.key === "Escape") {
      event.preventDefault();
      closeLinkDialog();
    } else if (event.key === "Tab") {
      const stops = [st.cancelBtn, st.copyBtn, st.openBtn].filter((n) => n && !n.disabled);
      if (!stops.length) return;
      event.preventDefault();
      const at = stops.indexOf(document.activeElement);
      const step = event.shiftKey ? -1 : 1;
      stops[(at + step + stops.length) % stops.length].focus?.({ preventScroll: true });
    }
  }

  function ensureLinkDialog() {
    if (linkDialogState?.backdrop?.isConnected) return linkDialogState;
    const backdrop = el("div", "sv sv-link-backdrop");
    backdrop.hidden = true;
    const dialog = el("div", "sv-link-dialog");
    dialog.setAttribute("role", "dialog");
    dialog.setAttribute("aria-modal", "true");
    dialog.setAttribute("aria-label", "Open link");

    const title = el("div", "sv-link-title", "Open link");
    const urlEl = el("div", "sv-link-url");
    const actions = el("div", "sv-link-actions");

    const cancelBtn = el("button", "sv-link-cancel", "Cancel");
    cancelBtn.type = "button";
    const copyBtn = el("button", "sv-link-copy", "Copy");
    copyBtn.type = "button";
    const openBtn = el("button", "sv-link-open", "Open");
    openBtn.type = "button";

    actions.appendChild(cancelBtn);
    actions.appendChild(copyBtn);
    actions.appendChild(openBtn);
    dialog.appendChild(title);
    dialog.appendChild(urlEl);
    dialog.appendChild(actions);
    backdrop.appendChild(dialog);
    document.body.appendChild(backdrop);

    const st = {
      backdrop,
      dialog,
      urlEl,
      cancelBtn,
      copyBtn,
      openBtn,
      uri: "",
      closeTimer: 0,
      returnFocus: null,
    };

    cancelBtn.addEventListener("click", (event) => {
      event.preventDefault();
      event.stopPropagation();
      closeLinkDialog();
    });

    copyBtn.addEventListener("click", (event) => {
      event.preventDefault();
      event.stopPropagation();
      const uri = st.uri;
      if (!uri) return;
      root.clearTimeout?.(st.closeTimer);
      st.closeTimer = 0;
      copyBtn.disabled = true;
      void copyText(uri).then((copied) => {
        if (st.uri !== uri || st.backdrop.hidden) return;
        copyBtn.disabled = false;
        copyBtn.textContent = copied ? "Copied" : "Copy unavailable";
        copyBtn.classList.toggle("is-done", Boolean(copied));
        if (copied) {
          st.closeTimer = root.setTimeout?.(closeLinkDialog, 600) || 0;
        }
      });
    });

    openBtn.addEventListener("click", (event) => {
      event.preventDefault();
      event.stopPropagation();
      const uri = st.uri;
      closeLinkDialog();
      if (uri) openExternalURL(uri);
    });

    backdrop.addEventListener("click", (event) => {
      if (event.target !== backdrop) return;
      event.preventDefault();
      event.stopPropagation();
      closeLinkDialog();
    });

    linkDialogState = st;
    return st;
  }

  function openLinkDialog(uri) {
    const target = String(uri || "").trim();
    if (!/^https?:\/\//i.test(target) || !document.body) return;
    const st = ensureLinkDialog();
    root.clearTimeout?.(st.closeTimer);
    st.closeTimer = 0;
    st.returnFocus = document.activeElement;
    if (st.returnFocus && st.returnFocus !== document.body) st.returnFocus.blur?.();
    st.uri = target;
    st.urlEl.textContent = target;
    st.copyBtn.disabled = false;
    st.copyBtn.textContent = "Copy";
    st.copyBtn.classList.remove("is-done");
    st.backdrop.hidden = false;
    for (const type of VIEWER_KEY_EVENTS) root.addEventListener?.(type, onLinkDialogKey, true);
    st.copyBtn.focus?.({ preventScroll: true });
  }

  function closeLinkDialog() {
    const st = linkDialogState;
    if (!st || st.backdrop.hidden) return;
    root.clearTimeout?.(st.closeTimer);
    st.closeTimer = 0;
    st.uri = "";
    st.backdrop.hidden = true;
    st.copyBtn.disabled = false;
    st.copyBtn.textContent = "Copy";
    st.copyBtn.classList.remove("is-done");
    for (const type of VIEWER_KEY_EVENTS) root.removeEventListener?.(type, onLinkDialogKey, true);
    const back = st.returnFocus;
    st.returnFocus = null;
    if (st.backdrop.contains(document.activeElement)) document.activeElement.blur?.();
    if (back?.isConnected && back !== document.body && typeof back.focus === "function" && !(isEditableNode(back) && prefersTouch())) {
      back.focus({ preventScroll: true });
    }
  }

  // Intercepts external http(s) links inside messages and report drawers so
  // clicking them opens the copy/open dialog instead of navigating the PWA.
  // Never touches image thumbnails/refs, report chips, or #hash links.
  function bindExternalLinks(scope) {
    if (!scope || scope.dataset?.svLinkBound) return;
    if (scope.dataset) scope.dataset.svLinkBound = "1";
    scope.addEventListener("click", (event) => {
      if (event.defaultPrevented || event.button > 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
      const link = event.target?.closest?.("a");
      if (!link || (typeof scope.contains === "function" && !scope.contains(link))) return;
      if (link.dataset?.svImg || link.dataset?.svReport || link.dataset?.svFile) return;
      const rawHref = String(link.getAttribute?.("href") || "").trim();
      if (!/^https?:\/\//i.test(rawHref)) return;
      event.preventDefault();
      event.stopPropagation();
      openLinkDialog(rawHref);
    });
  }

  // ---------------------------------------------------------------------------
  // Quota popover (click topbar capsule to inspect AGY + Claude Code + cached
  // AGY slots without cluttering the header). Mounted on document.body so no
  // overflow container clips it, and uses capture-phase Esc so pressing Esc
  // closes only the popover.
  // ---------------------------------------------------------------------------

  let quotaPopoverState = null;
  const quotaPopoverOpts = new WeakMap();

  function isQuotaPopoverOpen() {
    return Boolean(quotaPopoverState && !quotaPopoverState.pop.hidden);
  }

  function positionQuotaPopover() {
    const st = quotaPopoverState;
    if (!st || st.pop.hidden || !st.anchor) return;
    const vv = root.visualViewport && Number(root.visualViewport.height) > 0 ? root.visualViewport : null;
    const vw = Number(vv?.width) || Number(root.innerWidth) || 0;
    const vh = Number(vv?.height) || Number(root.innerHeight) || 0;
    const vvTop = Math.max(0, Number(vv?.offsetTop) || 0);
    const vvLeft = Math.max(0, Number(vv?.offsetLeft) || 0);
    const rect = typeof st.anchor.getBoundingClientRect === "function" ? st.anchor.getBoundingClientRect() : null;
    if (!rect || !vw) return;
    const margin = 10;
    const maxW = Math.min(392, Math.max(240, vw - margin * 2));
    const top = Math.max(vvTop + 8, Math.round(rect.bottom + 6 + vvTop));
    let left = Math.round(rect.left + vvLeft);
    if (vw <= 560) {
      left = Math.round(vvLeft + margin);
    } else if (left + maxW > vvLeft + vw - margin) {
      left = Math.max(Math.round(vvLeft + margin), Math.round(vvLeft + vw - maxW - margin));
    }
    if (left < vvLeft + margin) left = Math.round(vvLeft + margin);
    const nextTop = `${top}px`;
    const nextLeft = `${left}px`;
    const nextWidth = `${vw <= 560 ? Math.max(240, vw - margin * 2) : maxW}px`;
    if (st.pop.style.top !== nextTop) st.pop.style.top = nextTop;
    if (st.pop.style.left !== nextLeft) st.pop.style.left = nextLeft;
    if (st.pop.style.width !== nextWidth) st.pop.style.width = nextWidth;
    if (vh > 0) {
      const nextMaxH = `${Math.max(180, Math.floor(vvTop + vh - top - 14))}px`;
      if (st.pop.style.maxHeight !== nextMaxH) st.pop.style.maxHeight = nextMaxH;
    }
  }

  function onQuotaPopoverKey(event) {
    if (!isQuotaPopoverOpen()) return;
    if (event.type !== "keydown" || event.isComposing || event.key !== "Escape") return;
    event.preventDefault();
    event.stopPropagation();
    closeQuotaPopover(true);
  }

  function onQuotaPopoverOutsideClick(event) {
    const st = quotaPopoverState;
    if (!st || st.pop.hidden) return;
    const target = event.target;
    if (target && (st.pop.contains?.(target) || st.anchor?.contains?.(target))) return;
    closeQuotaPopover(false);
  }

  function bindAGYAccountsEvents(host) {
    if (!host || host.dataset.agyBound === "1") return;
    host.dataset.agyBound = "1";
    host.addEventListener("click", (event) => {
      const st = quotaPopoverState;
      if (!st || !st.anchor) return;
      const ac = quotaPopoverOpts.get(st.anchor)?.agyAccounts;
      if (!ac) return;
      const btn = event.target.closest?.("button[data-agy-refresh],button[data-agy-refresh-slot],button[data-agy-switch],button[data-agy-switch-force],button[data-agy-switch-cancel],button[data-agy-rm],button[data-agy-rm-confirm],button[data-agy-rm-cancel],button[data-agy-save]");
      if (!btn) return;
      event.preventDefault();
      event.stopPropagation();
      if (btn.disabled) return;
      const ds = btn.dataset || {};
      if ("agyRefresh" in ds) return void ac.onRefreshAll?.();
      if ("agyRefreshSlot" in ds) return void ac.onRefreshSlot?.(ds.agyRefreshSlot);
      if ("agySwitchForce" in ds) return void ac.onSwitch?.(ds.agySwitchForce, true);
      if ("agySwitch" in ds) return void ac.onSwitch?.(ds.agySwitch, false);
      if ("agySwitchCancel" in ds) return void ac.onSwitchCancel?.();
      if ("agyRmConfirm" in ds) return void ac.onRemove?.(ds.agyRmConfirm);
      if ("agyRm" in ds) return void ac.onRequestRemove?.(ds.agyRm);
      if ("agyRmCancel" in ds) return void ac.onRemoveCancel?.();
      if ("agySave" in ds) {
        const input = host.querySelector("[data-agy-save-name]");
        return void ac.onSave?.(input ? input.value : "");
      }
    });
    host.addEventListener("keydown", (event) => {
      if (event.key !== "Enter" || event.isComposing || event.keyCode === 229) return;
      const input = event.target?.closest?.("[data-agy-save-name]");
      if (!input) return;
      event.preventDefault();
      const st = quotaPopoverState;
      if (!st?.anchor) return;
      const ac = quotaPopoverOpts.get(st.anchor)?.agyAccounts;
      ac?.onSave?.(input.value);
    });
  }

  function ensureQuotaPopover() {
    if (quotaPopoverState?.pop?.isConnected) return quotaPopoverState;
    const pop = el("div", "sv sv-quota-popover");
    pop.hidden = true;
    pop.setAttribute("role", "dialog");
    pop.setAttribute("aria-modal", "false");
    pop.setAttribute("aria-label", "额度与 AGY 账号详情");
    const quotasHost = el("div", "sv-qp-quotas");
    pop.appendChild(quotasHost);
    pop.addEventListener("click", (event) => {
      event.stopPropagation();
    });
    bindAGYAccountsEvents(quotasHost);
    document.body.appendChild(pop);
    quotaPopoverState = {
      pop,
      quotasHost,
      anchor: null,
      view: null,
    };
    return quotaPopoverState;
  }

  function updateQuotaPopoverContent(view) {
    const st = quotaPopoverState;
    if (!st || st.pop.hidden) return;
    if (!view) {
      closeQuotaPopover(false);
      return;
    }
    st.view = view;
    const html = quotaPopoverHTML(view);
    if (st.quotasHost.dataset._html !== html) {
      st.quotasHost.dataset._html = html;
      st.quotasHost.innerHTML = html;
      positionQuotaPopover();
    }
  }

  function openQuotaPopover(anchor, data, now = Date.now(), opts = null) {
    if (!anchor || !document.body) return false;
    const boundOpts = opts || quotaPopoverOpts.get(anchor) || null;
    const view = data && typeof data === "object" && ("agy" in data || data.current === true) && "tone" in data ? data : quotaBarView(data, now);
    if (!view) return false;
    const st = ensureQuotaPopover();
    if (st.anchor && st.anchor !== anchor) st.anchor.setAttribute?.("aria-expanded", "false");
    st.anchor = anchor;
    st.view = view;

    const html = quotaPopoverHTML(view);
    if (st.quotasHost.dataset._html !== html) {
      st.quotasHost.dataset._html = html;
      st.quotasHost.innerHTML = html;
    }

    st.pop.hidden = false;
    anchor.setAttribute?.("aria-expanded", "true");
    positionQuotaPopover();
    root.addEventListener?.("keydown", onQuotaPopoverKey, true);
    document.body?.addEventListener?.("click", onQuotaPopoverOutsideClick, true);
    root.addEventListener?.("resize", positionQuotaPopover);
    root.visualViewport?.addEventListener?.("resize", positionQuotaPopover);
    root.visualViewport?.addEventListener?.("scroll", positionQuotaPopover);
    boundOpts?.onOpen?.();
    return true;
  }

  function closeQuotaPopover(restoreFocus = false) {
    const st = quotaPopoverState;
    if (!st || st.pop.hidden) return;
    st.pop.hidden = true;
    const anchor = st.anchor;
    anchor?.setAttribute?.("aria-expanded", "false");
    root.removeEventListener?.("keydown", onQuotaPopoverKey, true);
    document.body?.removeEventListener?.("click", onQuotaPopoverOutsideClick, true);
    root.removeEventListener?.("resize", positionQuotaPopover);
    root.visualViewport?.removeEventListener?.("resize", positionQuotaPopover);
    root.visualViewport?.removeEventListener?.("scroll", positionQuotaPopover);
    if (restoreFocus && anchor?.isConnected && typeof anchor.focus === "function" && !prefersTouch()) {
      anchor.focus({ preventScroll: true });
    }
  }

  function bindQuotaPopover(anchor, getData, opts = {}) {
    if (!anchor) return;
    if (opts && typeof opts === "object") quotaPopoverOpts.set(anchor, opts);
    if (anchor.dataset?.svQuotaBound) return;
    if (anchor.dataset) anchor.dataset.svQuotaBound = "1";
    anchor.addEventListener("click", (event) => {
      event.preventDefault();
      event.stopPropagation();
      if (isQuotaPopoverOpen() && quotaPopoverState?.anchor === anchor) {
        closeQuotaPopover(false);
        return;
      }
      const data = typeof getData === "function" ? getData() : null;
      openQuotaPopover(anchor, data, Date.now(), quotaPopoverOpts.get(anchor));
    });
  }

  function renderStatusline(host, data, now = Date.now()) {
    if (!host) return false;
    const view = quotaBarView(data, now);
    if (!view) {
      if (host.hidden !== true) host.hidden = true;
      if (host.innerHTML) host.innerHTML = "";
      if ("_html" in host.dataset) delete host.dataset._html;
      if ("tone" in host.dataset) delete host.dataset.tone;
      if ("stale" in host.dataset) delete host.dataset.stale;
      if ("superKind" in host.dataset) delete host.dataset.superKind;
      if (host.title !== "") host.title = "";
      if (host.getAttribute?.("aria-expanded") !== "false") host.setAttribute?.("aria-expanded", "false");
      if (isQuotaPopoverOpen() && quotaPopoverState?.anchor === host) closeQuotaPopover(false);
      return false;
    }
    const html = quotaBarHTML(view);
    if (host.hidden !== false) host.hidden = false;
    if (host.dataset.tone !== view.tone) host.dataset.tone = view.tone;
    if (view.stale) {
      if (host.dataset.stale !== "true") host.dataset.stale = "true";
    } else if ("stale" in host.dataset) {
      delete host.dataset.stale;
    }
    if (view.super?.kind) {
      if (host.dataset.superKind !== view.super.kind) host.dataset.superKind = view.super.kind;
    } else if ("superKind" in host.dataset) {
      delete host.dataset.superKind;
    }
    if (host.title !== view.tooltip) host.title = view.tooltip;
    if (host.dataset._html !== html) {
      host.dataset._html = html;
      host.innerHTML = html;
    }
    if (isQuotaPopoverOpen() && quotaPopoverState?.anchor === host) {
      updateQuotaPopoverContent(view);
    }
    return true;
  }

  // Drawer → per-drawer preview/edit controller state. WeakMap keeps detached
  // drawers collectible with zero leak.
  const drawerStates = new WeakMap();

  function getEditorDraftValue(st) {
    if (!st) return "";
    return st.editor ? String(st.editor.value ?? "") : String(st.draftContent ?? st.content ?? "");
  }

  function isDrawerDirty(st) {
    return Boolean(st && st.editing && getEditorDraftValue(st) !== st.content);
  }

  function setEditorStatus(st, message, tone = "") {
    if (st && "statusText" in st) {
      st.statusText = message;
      st.statusTone = tone;
    }
    if (!st?.statusEl) return;
    st.statusEl.textContent = message;
    if (st.statusEl.dataset) {
      if (tone) st.statusEl.dataset.tone = tone;
      else delete st.statusEl.dataset.tone;
    }
  }

  function flashReportSaved(st, onExpire) {
    if (!st) return;
    if ("savedUntil" in st) st.savedUntil = Date.now() + 2000;
    if (st.savedTag) st.savedTag.hidden = false;
    root.clearTimeout?.(st.savedTimer);
    st.savedTimer = root.setTimeout?.(() => {
      st.savedTimer = 0;
      if ("savedUntil" in st) st.savedUntil = 0;
      if (st.savedTag) st.savedTag.hidden = true;
      onExpire?.();
    }, 2000);
  }

  function createFileEditControls({
    onEdit,
    onCancel,
    onSave,
    stopPropagation = false,
    keepButtonFocus = true,
  } = {}) {
    const roTag = el("span", "sv-report-ro", "只读");
    roTag.hidden = true;
    const savedTag = el("span", "sv-report-saved", "已保存");
    savedTag.hidden = true;
    const editBtn = el("button", "sv-report-btn sv-report-edit");
    editBtn.type = "button";
    editBtn.hidden = true;
    editBtn.title = "编辑文件";
    editBtn.setAttribute("aria-label", "编辑文件");
    editBtn.innerHTML = `${icon("pen")}<span class="sv-report-btn-label">编辑</span>`;
    if (keepButtonFocus) keepFocus(editBtn);
    const cancelBtn = el("button", "sv-report-btn sv-report-cancel");
    cancelBtn.type = "button";
    cancelBtn.hidden = true;
    cancelBtn.title = "取消编辑 (Esc)";
    cancelBtn.setAttribute("aria-label", "取消编辑");
    cancelBtn.textContent = "取消";
    if (keepButtonFocus) keepFocus(cancelBtn);
    const saveBtn = el("button", "sv-report-btn sv-report-save");
    saveBtn.type = "button";
    saveBtn.hidden = true;
    saveBtn.title = "保存文件 (⌘/Ctrl+S)";
    saveBtn.setAttribute("aria-label", "保存文件");
    saveBtn.textContent = "保存";
    if (keepButtonFocus) keepFocus(saveBtn);

    const bind = (btn, fn) => {
      if (!btn || typeof fn !== "function") return;
      btn.addEventListener("click", (event) => {
        if (stopPropagation) event.stopPropagation?.();
        fn(event);
      });
    };
    bind(editBtn, onEdit);
    bind(cancelBtn, onCancel);
    bind(saveBtn, onSave);
    return { roTag, savedTag, editBtn, cancelBtn, saveBtn };
  }

  function syncEditControlsChrome(container, st, { extraHideOnEdit = [], showSaved = false } = {}) {
    if (!st) return;
    const hideExtras = (hide) => {
      for (const node of extraHideOnEdit) {
        if (node) node.hidden = hide;
      }
    };
    if (st.editing) {
      if (container) {
        container.dataset.editing = "true";
        container.classList.add("is-editing");
      }
      const dirty = isDrawerDirty(st);
      container?.classList.toggle("is-dirty", dirty);
      if (st.editBtn) st.editBtn.hidden = true;
      if (st.roTag) st.roTag.hidden = true;
      if (st.savedTag) st.savedTag.hidden = true;
      hideExtras(true);
      if (st.cancelBtn) {
        st.cancelBtn.hidden = false;
        st.cancelBtn.disabled = st.saving;
      }
      if (st.saveBtn) {
        st.saveBtn.hidden = false;
        st.saveBtn.disabled = st.saving;
        st.saveBtn.classList.toggle("is-primary", dirty && !st.saving);
        st.saveBtn.innerHTML = st.saving
          ? '<span class="sv-spinner" aria-hidden="true"></span><span>保存中…</span>'
          : "保存";
      }
      return;
    }
    if (container) {
      delete container.dataset.editing;
      container.classList.remove("is-editing", "is-dirty");
    }
    if (st.editBtn) {
      st.editBtn.hidden = st.writable !== true;
      st.editBtn.disabled = false;
    }
    if (st.roTag) {
      st.roTag.hidden = st.writable !== false;
      if (st.writable === false) st.roTag.title = st.readonlyReason || "只读，不可编辑";
    }
    if (st.savedTag && !showSaved) {
      st.savedTag.hidden = !(typeof st.savedUntil === "number" && st.savedUntil > Date.now());
    }
    if (st.cancelBtn) {
      st.cancelBtn.hidden = true;
      st.cancelBtn.disabled = false;
    }
    if (st.saveBtn) {
      st.saveBtn.hidden = true;
      st.saveBtn.disabled = false;
      st.saveBtn.classList.remove("is-primary");
      st.saveBtn.textContent = "保存";
    }
    hideExtras(false);
  }

  function syncReportDrawerChrome(drawer) {
    const st = drawerStates.get(drawer);
    if (!st) return;
    syncEditControlsChrome(drawer, st, {
      extraHideOnEdit: [st.copyBtn],
      showSaved: Boolean(st.savedTimer),
    });
  }

  function applyTextIndent(textarea, outdent = false) {
    const val = String(textarea.value ?? "");
    const start = typeof textarea.selectionStart === "number" ? textarea.selectionStart : val.length;
    const end = typeof textarea.selectionEnd === "number" ? textarea.selectionEnd : start;
    const indent = "  ";
    if (!outdent && start === end) {
      textarea.value = val.slice(0, start) + indent + val.slice(end);
      const pos = start + indent.length;
      textarea.selectionStart = pos;
      textarea.selectionEnd = pos;
      textarea.setSelectionRange?.(pos, pos);
      return;
    }
    const lineStart = val.lastIndexOf("\n", Math.max(0, start - 1)) + 1;
    let blockEnd = end;
    if (end > start && val[end - 1] === "\n") blockEnd = end - 1;
    const lineEndIdx = val.indexOf("\n", blockEnd);
    const blockFinish = lineEndIdx < 0 ? val.length : lineEndIdx;
    const lines = val.slice(lineStart, blockFinish).split("\n");
    let firstDelta = 0;
    let totalDelta = 0;
    const nextLines = lines.map((line, idx) => {
      if (!outdent) {
        if (idx === 0) firstDelta = indent.length;
        totalDelta += indent.length;
        return indent + line;
      }
      let cut = 0;
      if (line.startsWith("\t")) cut = 1;
      else if (line.startsWith("  ")) cut = 2;
      else if (line.startsWith(" ")) cut = 1;
      if (idx === 0) firstDelta = -cut;
      totalDelta -= cut;
      return line.slice(cut);
    });
    textarea.value = val.slice(0, lineStart) + nextLines.join("\n") + val.slice(blockFinish);
    const nextStart = Math.max(lineStart, start + firstDelta);
    const nextEnd = Math.max(nextStart, end + totalDelta);
    textarea.selectionStart = nextStart;
    textarea.selectionEnd = nextEnd;
    textarea.setSelectionRange?.(nextStart, nextEnd);
  }

  function paintReportPreview(drawer, path, content, ctx) {
    const body = drawer.querySelector(".sv-report-body") || drawer;
    if (REPORT_EXT_RE.test(path)) {
      const media = createMediaContext(parentDir(path), { lazy: true });
      body.innerHTML = `<div class="sv-md sv-media-scope">${renderSafeMarkdown(content, { media })}</div>`;
      hydrateCode(body);
      drawerHubs.get(drawer)?.hydrate(body);
      hydrateMedia(body, ctx);
    } else {
      body.innerHTML = `<pre class="sv-report-plain">${escapeHTML(content)}</pre>`;
    }
    body.dataset.loaded = path;
    syncReportDrawerChrome(drawer);
  }

  function confirmDiscardReportChanges() {
    return typeof root.confirm === "function"
      ? root.confirm("当前文件有未保存的修改，确定放弃修改吗？")
      : true;
  }

  function mountInlineTextEditor(body, {
    value = "",
    readOnly = false,
    statusText = "编辑中",
    statusTone = "",
    onSync = null,
    onSave = null,
    onCancel = null,
    focus = true,
  } = {}) {
    body.textContent = "";

    const wrap = el("div", "sv-report-editor-wrap");
    const editor = el("textarea", "sv-report-editor");
    editor.value = value;
    editor.readOnly = Boolean(readOnly);
    editor.setAttribute("aria-label", "编辑文件内容");
    editor.setAttribute("autocomplete", "off");
    editor.setAttribute("autocapitalize", "off");
    editor.setAttribute("autocorrect", "off");
    editor.setAttribute("spellcheck", "false");
    const lineCount = value ? value.split("\n").length : 1;
    editor.setAttribute("rows", String(Math.max(8, Math.min(24, lineCount + 2))));

    const bar = el("div", "sv-report-editor-bar");
    const statusEl = el("span", "sv-report-editor-status", statusText);
    statusEl.setAttribute("role", "status");
    if (statusTone && statusEl.dataset) statusEl.dataset.tone = statusTone;
    const hint = el("span", "sv-report-editor-hint", "⌘/Ctrl+S 保存 · Tab 缩进 · Esc 取消");
    bar.appendChild(statusEl);
    bar.appendChild(hint);
    wrap.appendChild(editor);
    wrap.appendChild(bar);
    body.appendChild(wrap);

    editor.addEventListener("input", () => onSync?.(editor));
    editor.addEventListener("keydown", (event) => {
      if (event.isComposing || event.keyCode === 229) return;
      const key = String(event.key || "").toLowerCase();
      if ((event.metaKey || event.ctrlKey) && !event.altKey && !event.shiftKey && key === "s") {
        event.preventDefault?.();
        event.stopPropagation?.();
        void onSave?.();
        return;
      }
      if (key === "tab" && !event.metaKey && !event.ctrlKey && !event.altKey) {
        event.preventDefault?.();
        event.stopPropagation?.();
        if (editor.readOnly) return;
        applyTextIndent(editor, Boolean(event.shiftKey));
        onSync?.(editor);
        return;
      }
      if (key === "escape") {
        event.preventDefault?.();
        event.stopPropagation?.();
        onCancel?.();
      }
    });

    if (focus) editor.focus?.({ preventScroll: true });
    return { wrap, editor, statusEl };
  }

  function enterReportEdit(drawer) {
    const st = drawerStates.get(drawer);
    if (!st || st.writable !== true || st.editing || st.saving) return false;
    root.clearTimeout?.(st.savedTimer);
    st.savedTimer = 0;
    if (st.savedTag) st.savedTag.hidden = true;
    st.editing = true;
    st.conflict = false;
    const body = drawer.querySelector(".sv-report-body") || drawer;
    const { editor, statusEl } = mountInlineTextEditor(body, {
      value: st.content,
      readOnly: false,
      statusText: "编辑中",
      focus: true,
      onSync: () => {
        if (!st.editing || st.saving) return;
        syncReportDrawerChrome(drawer);
        if (isDrawerDirty(st)) setEditorStatus(st, "有未保存修改", "warn");
        else setEditorStatus(st, "编辑中");
      },
      onSave: () => saveReportEdit(drawer),
      onCancel: () => cancelReportEdit(drawer),
    });

    st.editor = editor;
    st.statusEl = statusEl;

    syncReportDrawerChrome(drawer);
    st.ctx?.onLayout?.();
    return true;
  }

  function cancelReportEdit(drawer, { force = false } = {}) {
    const st = drawerStates.get(drawer);
    if (!st || !st.editing) return true;
    if (st.saving) return false;
    if (!force && isDrawerDirty(st) && !confirmDiscardReportChanges()) return false;
    const hadConflict = st.conflict;
    st.editing = false;
    st.conflict = false;
    st.editor = null;
    st.statusEl = null;
    if (hadConflict && st.loader?.reload) {
      syncReportDrawerChrome(drawer);
      void st.loader.reload(drawer, st.ctx);
    } else {
      paintReportPreview(drawer, st.path, st.content, st.ctx);
    }
    st.ctx?.onLayout?.();
    return true;
  }

  async function saveReportEdit(drawer) {
    const st = drawerStates.get(drawer);
    if (!st || !st.editing || !st.editor || st.saving) return false;
    const nextContent = String(st.editor.value ?? "");
    if (nextContent === st.content) {
      st.editing = false;
      st.conflict = false;
      st.editor = null;
      st.statusEl = null;
      paintReportPreview(drawer, st.path, st.content, st.ctx);
      st.ctx?.onLayout?.();
      return true;
    }
    if (st.loader?.save) return st.loader.save(drawer, nextContent);
    return false;
  }

  function activeReportEditorDrawers(scope = document) {
    const host = typeof scope?.querySelectorAll === "function" ? scope : scope?.body;
    if (typeof host?.querySelectorAll !== "function") return [];
    return Array.from(host.querySelectorAll(".sv-report-drawer")).filter((d) => {
      if (d.hidden) return false;
      const st = drawerStates.get(d);
      return Boolean(st && st.editing);
    });
  }

  function isReportEditorOpen(scope = document) {
    return activeReportEditorDrawers(scope).length > 0;
  }

  function hasUnsavedReportEdits(scope = document) {
    return activeReportEditorDrawers(scope).some((d) => {
      const st = drawerStates.get(d);
      return Boolean(st && (st.saving || isDrawerDirty(st)));
    });
  }

  function confirmDiscardReportEdits(scope = document) {
    const open = activeReportEditorDrawers(scope);
    if (!open.length) return true;
    if (open.some((d) => drawerStates.get(d)?.saving)) return false;
    const dirty = open.some((d) => isDrawerDirty(drawerStates.get(d)));
    if (dirty && !confirmDiscardReportChanges()) return false;
    for (const d of open) cancelReportEdit(d, { force: true });
    return true;
  }

  function cancelActiveReportEditor(scope = document) {
    const open = activeReportEditorDrawers(scope);
    if (!open.length) return false;
    const active = document.activeElement;
    const target = open.find((d) => active && d.contains?.(active)) || open[open.length - 1];
    cancelReportEdit(target);
    return true;
  }

  function closeActiveReportDrawer(scope = document) {
    const host = typeof scope?.querySelectorAll === "function" ? scope : scope?.body;
    if (typeof host?.querySelectorAll !== "function") return false;
    const open = Array.from(host.querySelectorAll(".sv-report-drawer")).filter((d) => !d.hidden);
    if (!open.length) return false;
    const active = document.activeElement;
    const target = open.find((d) => active && d.contains?.(active)) || open[open.length - 1];
    const st = drawerStates.get(target);
    if (typeof st?.closeDrawer === "function") {
      st.closeDrawer();
      return true;
    }
    return false;
  }

  const MAX_REPORT_CACHE_ENTRIES = 20;
  const MAX_REPORT_CACHE_BYTES = 4 * 1024 * 1024;
  const MAX_OPEN_REPORTS = 24;

  function createReportLoader(onUnauthorized) {
    const cache = new Map();
    let totalCacheBytes = 0;

    const cacheDelete = (k) => {
      if (!k) return;
      const old = cache.get(k);
      if (!old) return;
      totalCacheBytes = Math.max(0, totalCacheBytes - (old._bytes || 0));
      cache.delete(k);
    };

    const cacheGet = (k) => {
      if (!k || !cache.has(k)) return null;
      const rec = cache.get(k);
      cache.delete(k);
      cache.set(k, rec);
      return rec;
    };

    const cacheSet = (k, rec) => {
      if (!k || !rec) return;
      cacheDelete(k);
      const bytes = String(rec.content || "").length;
      const entry = { ...rec, _bytes: bytes };
      cache.set(k, entry);
      totalCacheBytes += bytes;
      while (cache.size > MAX_REPORT_CACHE_ENTRIES || (totalCacheBytes > MAX_REPORT_CACHE_BYTES && cache.size > 1)) {
        const oldestKey = cache.keys().next().value;
        if (oldestKey === k) break;
        cacheDelete(oldestKey);
      }
    };

    const applyRecord = (drawer, path, rec, ctx) => {
      const st = drawerStates.get(drawer);
      if (st) {
        st.canonicalPath = rec.path || path;
        st.content = rec.content;
        st.writable = rec.writable;
        st.version = rec.version;
        st.readonlyReason = rec.readonlyReason;
        st.ctx = ctx;
        st.conflict = false;
        st.loader = loaderOps;
      }
      paintReportPreview(drawer, path, rec.content, ctx);
    };

    const syncSiblingDrawers = (reqPath, savedPath, rec, sourceDrawer) => {
      const host = typeof document?.querySelectorAll === "function" ? document : document?.body;
      if (typeof host?.querySelectorAll !== "function") return;
      for (const other of Array.from(host.querySelectorAll(".sv-report-drawer"))) {
        if (other === sourceDrawer) continue;
        const ost = drawerStates.get(other);
        if (!ost || ost.editing) continue;
        if (ost.path !== reqPath && ost.canonicalPath !== savedPath && ost.path !== savedPath) continue;
        ost.canonicalPath = rec.path;
        ost.content = rec.content;
        ost.writable = rec.writable;
        ost.version = rec.version;
        ost.readonlyReason = rec.readonlyReason;
        if (!other.hidden) paintReportPreview(other, ost.path, rec.content, ost.ctx);
        else {
          const obody = other.querySelector(".sv-report-body");
          if (obody?.dataset) delete obody.dataset.loaded;
        }
      }
    };

    const loaderOps = {
      async reload(drawer, ctx) {
        const st = drawerStates.get(drawer);
        if (!st) return;
        const body = drawer.querySelector(".sv-report-body") || drawer;
        if (body?.dataset) delete body.dataset.loaded;
        await loadReport(st.path, drawer, ctx, { force: true });
      },
      async save(drawer, nextContent) {
        const st = drawerStates.get(drawer);
        if (!st || !st.editing || !st.editor || st.saving) return false;
        st.saving = true;
        st.editor.readOnly = true;
        syncReportDrawerChrome(drawer);
        setEditorStatus(st, "正在保存…");
        const targetPath = st.canonicalPath || st.path;
        const payload = { path: targetPath, content: nextContent, version: st.version };
        try {
          const resp = await fetchWithTimeout(fetch, REPORT_API, {
            method: "PUT",
            credentials: "same-origin",
            cache: "no-store",
            headers: { "Content-Type": "application/json; charset=utf-8" },
            body: JSON.stringify(payload),
          }, 30000);
          if (resp.status === 401) {
            st.saving = false;
            if (st.editor) st.editor.readOnly = false;
            syncReportDrawerChrome(drawer);
            setEditorStatus(st, "登录已过期，请重新登录", "error");
            onUnauthorized?.();
            return false;
          }
          if (!resp.ok) {
            const msg = (await resp.text().catch(() => "")).trim() || `保存失败 (${resp.status})`;
            if (resp.status === 409) {
              st.conflict = true;
              cacheDelete(st.path);
              if (st.canonicalPath) cacheDelete(st.canonicalPath);
            }
            st.saving = false;
            if (st.editor) st.editor.readOnly = false;
            syncReportDrawerChrome(drawer);
            setEditorStatus(st, `保存失败：${msg}`, "error");
            return false;
          }
          const etag = resp.headers?.get?.("etag") || "";
          const data = await resp.json();
          const savedPath = typeof data.path === "string" && data.path ? data.path : targetPath;
          const savedContent = typeof data.content === "string" ? data.content : nextContent;
          const savedRec = {
            path: savedPath,
            content: savedContent,
            writable: data.writable !== false,
            version: typeof data.version === "string" ? data.version : st.version,
            readonlyReason: typeof data.readonly_reason === "string" ? data.readonly_reason : "",
            etag,
          };
          cacheSet(st.path, savedRec);
          if (savedPath !== st.path) cacheSet(savedPath, savedRec);
          st.saving = false;
          st.editing = false;
          st.conflict = false;
          st.editor = null;
          st.statusEl = null;
          applyRecord(drawer, st.path, savedRec, st.ctx);
          flashReportSaved(st);
          syncSiblingDrawers(st.path, savedPath, savedRec, drawer);
          st.ctx?.onLayout?.();
          return true;
        } catch {
          st.saving = false;
          if (st.editor) st.editor.readOnly = false;
          syncReportDrawerChrome(drawer);
          setEditorStatus(st, "保存失败：网络异常，请重试（内容已保留）", "error");
          return false;
        }
      },
    };

    async function loadReport(path, drawer, ctx, opts = {}) {
      const st = drawerStates.get(drawer);
      if (st?.editing) return;
      const body = drawer.querySelector(".sv-report-body") || drawer;
      // Re-opening keeps the rendered report (scroll, loaded images) as is.
      if (!opts.force && body.dataset?.loaded === path) return;
      const prevRec = cache.get(path) || null;
      if (!opts.force && prevRec) {
        applyRecord(drawer, path, cacheGet(path), ctx);
        return;
      }
      if (st) {
        st.writable = null;
        st.readonlyReason = "";
        st.ctx = ctx;
        st.loader = loaderOps;
        syncReportDrawerChrome(drawer);
      }
      body.innerHTML = '<div class="sv-report-state"><span class="sv-spinner"></span>正在加载报告…</div>';
      try {
        const reqOpts = {
          cache: "no-store",
          credentials: "same-origin",
        };
        if (prevRec?.etag) {
          reqOpts.headers = { "If-None-Match": prevRec.etag };
        }
        const resp = await fetchWithTimeout(fetch, `${REPORT_API}?path=${encodeURIComponent(path)}`, reqOpts, 30000);
        if (resp.status === 401) {
          onUnauthorized?.();
          return;
        }
        if (resp.status === 304 && prevRec) {
          const hit = cacheGet(path) || prevRec;
          applyRecord(drawer, path, hit, ctx);
          return;
        }
        if (!resp.ok) {
          const msg = (await resp.text()).trim() || `读取失败 (${resp.status})`;
          if (st) {
            st.writable = null;
            syncReportDrawerChrome(drawer);
          }
          body.innerHTML = `<div class="sv-report-state is-error">${escapeHTML(msg)}</div>`;
          return;
        }
        const etag = resp.headers?.get?.("etag") || "";
        const data = await resp.json();
        const rec = {
          path: typeof data.path === "string" && data.path ? data.path : path,
          content: String(data.content || ""),
          writable: typeof data.writable === "boolean" ? data.writable : null,
          version: typeof data.version === "string" ? data.version : "",
          readonlyReason: typeof data.readonly_reason === "string" ? data.readonly_reason : "",
          etag,
        };
        cacheSet(path, rec);
        if (rec.path !== path) cacheSet(rec.path, rec);
        applyRecord(drawer, path, rec, ctx);
      } catch {
        if (st) {
          st.writable = null;
          syncReportDrawerChrome(drawer);
        }
        body.innerHTML = '<div class="sv-report-state is-error">网络异常，暂时无法读取报告</div>';
      }
    }
    return loadReport;
  }

  function createAvatar(role, name) {
    const av = el("span", `sv-avatar sv-avatar-${role}`);
    av.setAttribute("aria-hidden", "true");
    if (role === "super") {
      av.textContent = "S";
    } else {
      av.textContent = avatarInitial(name);
      av.dataset.tone = String(avatarTone(name));
    }
    return av;
  }

  function createDraftCard(draft) {
    const card = el("div", "sv-draft");
    const head = el("div", "sv-draft-head");
    const label = el("span", "sv-draft-label");
    label.innerHTML = `${icon("pen")}<span>拟回复</span>`;
    head.appendChild(label);
    head.appendChild(createCopyButton(() => draft, "复制拟回复"));
    const body = el("div", "sv-draft-body", draft);
    card.appendChild(head);
    card.appendChild(body);
    return card;
  }

  // Drawer → the hub that owns it, so a report painted later wires the
  // references inside it to the same message's drawers.
  const drawerHubs = new WeakMap();

  function insertAfter(node, ref) {
    ref.parentNode?.insertBefore(node, ref.nextSibling);
  }

  // Where a drawer opened from a reference in text unfolds: next to the
  // report that mentions it; inside the list item (above its sub-list);
  // after the paragraph, table or quote in Markdown; after the text block
  // in plain text and quotes.
  function placeNear(drawer, ref) {
    if (drawer.contains(ref)) return;
    const host = ref.closest(".sv-report-drawer");
    if (host) {
      insertAfter(drawer, host);
      return;
    }
    const scope = ref.closest(".sv-media-scope");
    if (!scope) {
      const stack = ref.closest(".sv-report-cards");
      if (stack) insertAfter(drawer, stack);
      return;
    }
    if (!scope.classList.contains("sv-md")) {
      insertAfter(drawer, scope);
      return;
    }
    const item = ref.closest("li");
    if (item && scope.contains(item)) {
      const sub = Array.from(item.children).find((c) => c.tagName === "UL" || c.tagName === "OL");
      item.insertBefore(drawer, sub || null);
      return;
    }
    let block = ref;
    while (block.parentNode && block.parentNode !== scope) block = block.parentNode;
    if (block.parentNode === scope) insertAfter(drawer, block);
  }

  // One message's report drawers: one per path, shared by every reference
  // to it (the chips under the bubble, chips in the text, chips inside other
  // reports). A drawer opens next to the reference pressed; closed, it goes
  // back under the bubble when it has a chip there and leaves the text
  // otherwise, so the text lays out as before. Open ones are remembered in
  // ctx.openReports by thread, message and path, so rebuilds keep them open.
  function createReportHub(thread, m, ctx) {
    const recs = new Map();
    const keyOf = (path) => `${thread.id}:${m.id}:${path}`;
    const hub = {};
    const recFor = (path) => {
      let rec = recs.get(path);
      if (rec) return rec;
      const drawer = el("div", "sv-report-drawer");
      drawer.hidden = true;
      const head = el("div", "sv-report-head");
      head.appendChild(el("span", "sv-report-path", path));
      const actions = el("div", "sv-report-actions");
      const { roTag, savedTag, editBtn, cancelBtn, saveBtn } = createFileEditControls({
        stopPropagation: true,
        onEdit: () => enterReportEdit(drawer),
        onCancel: () => cancelReportEdit(drawer),
        onSave: () => saveReportEdit(drawer),
      });
      const copyBtn = createCopyButton(() => path, "复制报告路径");
      actions.appendChild(roTag);
      actions.appendChild(savedTag);
      actions.appendChild(editBtn);
      actions.appendChild(cancelBtn);
      actions.appendChild(saveBtn);
      actions.appendChild(copyBtn);
      head.appendChild(actions);
      drawer.appendChild(head);
      drawer.appendChild(el("div", "sv-report-body"));

      const st = {
        path,
        canonicalPath: path,
        content: "",
        version: "",
        writable: null,
        readonlyReason: "",
        editing: false,
        saving: false,
        conflict: false,
        editor: null,
        statusEl: null,
        ctx,
        loader: null,
        savedTimer: 0,
        roTag,
        savedTag,
        editBtn,
        cancelBtn,
        saveBtn,
        copyBtn,
        closeDrawer: () => {
          if (setOpen(path, false, null) !== false) {
            ctx.onReportToggle?.(false, path, drawer);
            ctx.onLayout?.({ reportOpen: false });
          }
        },
      };
      drawerStates.set(drawer, st);
      drawer.addEventListener("keydown", (event) => {
        if (!st.editing || event.isComposing || event.keyCode === 229) return;
        const key = String(event.key || "").toLowerCase();
        if ((event.metaKey || event.ctrlKey) && !event.altKey && !event.shiftKey && key === "s") {
          event.preventDefault?.();
          event.stopPropagation?.();
          void saveReportEdit(drawer);
        } else if (key === "escape") {
          event.preventDefault?.();
          event.stopPropagation?.();
          cancelReportEdit(drawer);
        }
      });

      drawerHubs.set(drawer, hub);
      rec = { drawer, triggers: [], home: null };
      recs.set(path, rec);
      return rec;
    };
    const pruneTriggers = (rec, activeTrigger = null) => {
      if (!rec.triggers.length) return;
      const checkConnected = activeTrigger
        ? activeTrigger.isConnected === true
        : rec.triggers.some((t) => t && t.isConnected === true);
      if (!checkConnected) return;
      rec.triggers = rec.triggers.filter((t) => t && t.isConnected === true);
    };
    const syncTriggerState = (trigger, open) => {
      trigger.setAttribute("aria-expanded", String(open));
      const action = trigger.querySelector?.(".sv-report-card-action");
      if (action) action.textContent = open ? "收起" : "查看 / 编辑";
    };
    const setOpen = (path, open, place, activeTrigger = null) => {
      const rec = recFor(path);
      const { drawer } = rec;
      if (!open) {
        const st = drawerStates.get(drawer);
        if (st?.saving) return false;
        if (st?.editing && !cancelReportEdit(drawer)) return false;
      }
      if (open && place) place(drawer);
      else if (!open && rec.home) rec.home(drawer);
      else if (!open) {
        drawer.remove();
        const body = drawer.querySelector?.(".sv-report-body");
        if (body) {
          body.innerHTML = "";
          if (body.dataset) delete body.dataset.loaded;
        }
      }
      drawer.hidden = !open;
      pruneTriggers(rec, activeTrigger);
      for (const t of rec.triggers) syncTriggerState(t, open);
      if (open) {
        const k = keyOf(path);
        ctx.openReports.delete(k);
        ctx.openReports.add(k);
        while (ctx.openReports.size > MAX_OPEN_REPORTS) {
          const oldest = ctx.openReports.values().next().value;
          ctx.openReports.delete(oldest);
        }
        void ctx.loadReport(path, drawer, ctx);
      } else {
        ctx.openReports.delete(keyOf(path));
      }
      return true;
    };
    hub.drawerFor = (path) => recs.get(path)?.drawer || null;
    // place(drawer) puts the drawer next to this trigger; a home trigger's
    // place is also where the drawer rests while closed.
    hub.bind = (trigger, path, place, isHome = false) => {
      if (trigger.dataset.svBound) return;
      trigger.dataset.svBound = "1";
      const rec = recFor(path);
      pruneTriggers(rec, trigger);
      rec.triggers.push(trigger);
      if (isHome && !rec.home) {
        rec.home = place;
        if (rec.drawer.hidden) place(rec.drawer);
      }
      syncTriggerState(trigger, !rec.drawer.hidden);
      keepFocus(trigger);
      trigger.addEventListener("click", (event) => {
        event.stopPropagation();
        const nextOpen = rec.drawer.hidden;
        if (setOpen(path, nextOpen, place, trigger) !== false) {
          ctx.onReportToggle?.(nextOpen, path, rec.drawer);
          ctx.onLayout?.({ reportOpen: nextOpen });
        }
      });
      if (rec.drawer.hidden && ctx.openReports.has(keyOf(path))) setOpen(path, true, place, trigger);
    };
    // Wires the report chips and structured report cards left in scope.
    hub.hydrate = (scope) => {
      if (typeof scope?.querySelectorAll !== "function") return;
      for (const ref of scope.querySelectorAll(".sv-mdref")) {
        const path = ref.dataset.svReport;
        if (path) hub.bind(ref, path, (drawer) => placeNear(drawer, ref));
      }
      for (const card of scope.querySelectorAll(".sv-report-card")) {
        const path = card.dataset.reportPath || card.dataset.svReport;
        if (path) hub.bind(card, path, (drawer) => placeNear(drawer, card));
      }
    };
    return hub;
  }

  function createReportCard(reportPath, opts = {}) {
    const meta = reportFileMeta(reportPath);
    const extraCls = opts?.extraClass ? ` ${opts.extraClass}` : "";
    const card = el("button", `sv-report-card${extraCls}`);
    card.type = "button";
    card.dataset.reportPath = meta.path;
    card.dataset.svReport = meta.path;
    card.dataset.ext = meta.extTone;
    card.title = meta.path;
    const ico = el("span", "sv-report-card-ico");
    ico.setAttribute("aria-hidden", "true");
    ico.innerHTML = icon("doc", "sv-report-card-svg");
    ico.appendChild(el("span", "sv-report-card-ext", meta.extBadge));
    const metaEl = el("span", "sv-report-card-meta");
    metaEl.appendChild(el("span", "sv-report-card-name", meta.name));
    metaEl.appendChild(el("span", "sv-report-card-path", meta.relPath));
    const action = el("span", "sv-report-card-action", opts?.expanded ? "收起" : "查看 / 编辑");
    card.appendChild(ico);
    card.appendChild(metaEl);
    card.appendChild(action);
    return card;
  }

  // The message's own report list (msg.reports): structured file cards under
  // the bubble, drawers below them in the same order.
  function createReports(paths, hub) {
    const wrap = el("div", "sv-reports");
    const cards = el("div", "sv-report-cards sv-report-chips");
    const drawers = el("div", "sv-report-drawers");
    wrap.appendChild(cards);
    wrap.appendChild(drawers);
    const home = (path) => (drawer) => {
      if (drawer.parentNode === drawers) return;
      const later = paths.slice(paths.indexOf(path) + 1).map(hub.drawerFor).find((d) => d?.parentNode === drawers);
      drawers.insertBefore(drawer, later || null);
    };
    for (const reportPath of paths) {
      const card = createReportCard(reportPath, { extraClass: "sv-report-chip" });
      cards.appendChild(card);
      hub.bind(card, reportPath, home(reportPath), true);
    }
    return wrap;
  }

  function createMessageNode(entry, thread, ctx) {
    const m = entry.msg;
    const role = entry.role;
    const nowMs = ctx?.now ?? Date.now();
    const row = el("article", `sv-msg sv-msg-${role}${entry.continued ? " is-continued" : ""}`);
    row.dataset.id = m.id || "";

    const main = el("div", "sv-msg-main");
    if (!entry.continued && role !== "user") {
      const head = el("div", "sv-msg-head");
      head.appendChild(createAvatar(role, m.sender));
      const worker = reportWorker(m);
      const label = worker ? `Super · ${worker} 汇报` : "Super";
      head.appendChild(el("span", "sv-msg-name", role === "incoming" ? (m.sender || "对方") : label));
      if (role === "incoming" && thread.source) head.appendChild(el("span", "sv-msg-src", thread.source));
      if (m.legacy) head.appendChild(el("span", "sv-msg-src", "摘要"));
      if (m.ts) {
        const time = el("time", "sv-msg-time", formatMessageTime(m.ts, nowMs));
        time.title = formatFullTime(m.ts);
        head.appendChild(time);
      }
      main.appendChild(head);
    }

    const bubble = el("div", "sv-bubble");
    if (m.quote) {
      // Quoted context keeps image references clickable but adds no thumbnails.
      const quote = el("div", "sv-quote sv-media-scope");
      quote.innerHTML = renderSafeRichText(m.quote, { gallery: false });
      bubble.appendChild(quote);
    }
    if (m.text) {
      const lazy = Boolean(entry.lazyImages);
      if (role === "super") {
        const body = el("div", "sv-md sv-msg-md sv-media-scope");
        body.innerHTML = renderSafeMarkdown(m.text, lazy ? { lazy: true } : {});
        bubble.appendChild(body);
      } else {
        const body = el("div", "sv-msg-text sv-media-scope");
        body.innerHTML = renderSafeRichText(m.text, lazy ? { lazy: true } : {});
        bubble.appendChild(body);
      }
    }
    if (role === "super" && m.draft) bubble.appendChild(createDraftCard(String(m.draft)));
    const hub = createReportHub(thread, m, ctx);
    hub.hydrate(bubble);
    hydrateCode(bubble);
    hydrateMedia(bubble, ctx);
    if (bubble.childNodes.length) main.appendChild(bubble);

    if (role === "user") {
      const foot = el("div", "sv-msg-foot");
      if (m.ts) {
        const time = el("time", "sv-msg-time", formatMessageTime(m.ts, nowMs));
        time.title = formatFullTime(m.ts);
        foot.appendChild(time);
      }
      const state = deliveryState(m);
      if (state === "queued") {
        const st = el("span", "sv-deliv is-queued");
        st.innerHTML = '<i class="sv-pulse" aria-hidden="true"></i>投递中';
        foot.appendChild(st);
      } else if (state === "sent") {
        const st = el("span", "sv-deliv is-sent");
        st.innerHTML = `${icon("check")}已送达`;
        foot.appendChild(st);
      } else if (state === "failed") {
        const why = String(m.delivery_error).trim();
        const btn = el("button", "sv-deliv is-failed");
        btn.type = "button";
        btn.dataset.retry = String(m.id || "");
        btn.title = `${why}（点此重试）`;
        btn.innerHTML = `${icon("alert")}<span>未送达 · 点此重试</span>`;
        // Keep the tap from stealing focus from the reply box on desks.
        btn.addEventListener("pointerdown", (event) => event.preventDefault());
        btn.addEventListener("click", () => ctx?.onRetry?.(thread.id, m.id));
        foot.appendChild(btn);
        main.appendChild(foot);
        main.appendChild(el("div", "sv-deliv-why", why));
        row.appendChild(main);
        return row;
      }
      main.appendChild(foot);
    }

    row.appendChild(main);
    return row;
  }

  function createDayNode(entry, nowMs = Date.now()) {
    const node = el("div", "sv-day");
    node.setAttribute("role", "separator");
    node.appendChild(el("span", "", formatDayLabel(entry.ts, nowMs)));
    return node;
  }

  function createUnreadLine() {
    const node = el("div", "sv-unread-line");
    node.setAttribute("role", "separator");
    node.setAttribute("aria-label", "以下是新消息");
    node.appendChild(el("span", "", "新消息"));
    return node;
  }

  const streamNodeSigs = new WeakMap();

  function entrySignature(entry, thread, nowMs = Date.now()) {
    if (entry.kind === "day") return `day|${formatDayLabel(entry.ts, nowMs)}`;
    if (entry.kind === "unread") return "unread";
    return `msg|${entry.continued ? 1 : 0}|${entry.role === "incoming" ? (thread?.source || "") : ""}|${fastMessageFingerprint(entry.msg)}`;
  }

  const EAGER_TAIL_MESSAGES = 3;

  // Keyed reconciliation: unchanged messages keep their DOM nodes, so text
  // selections, open report drawers and copy feedback survive polling.
  // ctx.unreadFrom places the 新消息 line; the return value counts the stream
  // without it. Earlier history messages beyond the newest EAGER_TAIL_MESSAGES
  // use lazy image loading with a placeholder frame.
  function renderStream(container, thread, ctx) {
    const nowMs = ctx?.now ?? Date.now();
    const existing = new Map();
    for (const child of Array.from(container.children)) {
      if (child.dataset?.key) existing.set(child.dataset.key, child);
    }
    if (container.dataset.thread !== thread.id) {
      container.textContent = "";
      existing.clear();
      container.dataset.thread = thread.id;
    }

    if (thread?._detailLoading) {
      const loading = existing.get("loading") || el("div", "sv-stream-empty", "正在加载消息…");
      loading.dataset.key = "loading";
      streamNodeSigs.set(loading, "loading");
      for (const child of Array.from(container.children)) {
        if (child !== loading) child.remove();
      }
      if (container.children[0] !== loading) container.insertBefore(loading, container.children[0] || null);
      return 0;
    }

    const entries = layoutStream(buildStreamItems(thread), { unreadFrom: ctx?.unreadFrom });
    let totalMsgs = 0;
    for (const entry of entries) if (entry.kind === "msg") totalMsgs += 1;
    const lazyCutoff = Math.max(0, totalMsgs - EAGER_TAIL_MESSAGES);
    let msgOrdinal = 0;

    const wanted = [];
    if (ctx?.hasMoreMessages) {
      const remaining = Number(ctx.remainingMessages) || 0;
      const busy = Boolean(ctx.loadingMore);
      const label = busy ? "正在加载更早消息…" : remaining > 0 ? `查看更早消息（还有 ${remaining} 条）` : "查看更早消息";
      const sig = `more|${busy}|${remaining}`;
      let btn = existing.get("load-more");
      if (!btn || streamNodeSigs.get(btn) !== sig) {
        btn = el("button", "sv-stream-more", label);
        btn.type = "button";
        btn.disabled = busy;
        btn.dataset.key = "load-more";
        streamNodeSigs.set(btn, sig);
        btn.addEventListener("click", () => ctx?.onLoadMore?.());
      }
      wanted.push(btn);
    }

    for (const entry of entries) {
      const sig = entrySignature(entry, thread, nowMs);
      const isLazy = entry.kind === "msg" && msgOrdinal < lazyCutoff;
      if (entry.kind === "msg") msgOrdinal += 1;
      let node = existing.get(entry.key);
      if (!node || streamNodeSigs.get(node) !== sig) {
        if (entry.kind === "msg" && node?.querySelector?.('.sv-report-drawer[data-editing="true"]')) {
          // Never tear down a message while an inline report editor inside it is active.
          const timeNode = node.querySelector(".sv-msg-time");
          if (timeNode && entry.msg?.ts) {
            const nextTime = formatMessageTime(entry.msg.ts, nowMs);
            if (timeNode.textContent !== nextTime) timeNode.textContent = nextTime;
          }
        } else {
          if (entry.kind === "day") node = createDayNode(entry, nowMs);
          else if (entry.kind === "unread") node = createUnreadLine();
          else node = createMessageNode(isLazy ? { ...entry, lazyImages: true } : entry, thread, ctx);
          node.dataset.key = entry.key;
          streamNodeSigs.set(node, sig);
        }
      } else if (entry.kind === "msg" && entry.msg?.ts) {
        const timeNode = node.querySelector?.(".sv-msg-time");
        if (timeNode) {
          const nextTime = formatMessageTime(entry.msg.ts, nowMs);
          if (timeNode.textContent !== nextTime) timeNode.textContent = nextTime;
        }
      }
      wanted.push(node);
    }
    if (!entries.length) {
      const empty = existing.get("empty") || el("div", "sv-stream-empty", "还没有消息，在下方输入即可直接发给 Super");
      empty.dataset.key = "empty";
      streamNodeSigs.set(empty, "empty");
      wanted.push(empty);
    }
    const keep = new Set(wanted);
    for (const child of Array.from(container.children)) {
      if (!keep.has(child)) child.remove();
    }
    if (container.children.length === 0 && wanted.length > 1 && typeof document.createDocumentFragment === "function") {
      const frag = document.createDocumentFragment();
      for (const node of wanted) frag.appendChild(node);
      container.appendChild(frag);
    } else {
      wanted.forEach((node, idx) => {
        if (container.children[idx] !== node) container.insertBefore(node, container.children[idx] || null);
      });
    }
    return entries.filter((e) => e.kind !== "unread").length;
  }

  // The unread count on a card, like a chat list's.
  function createUnreadBadge(n) {
    const badge = el("span", "sv-unread", n > 99 ? "99+" : String(n));
    badge.title = `${n} 条未读`;
    return badge;
  }

  function createThreadCard(th, selected, nowMs = Date.now(), shortcut = "") {
    const pinned = isPinned(th);
    const done = isDone(th);
    const card = el("div", "sv-card");
    card.setAttribute("role", "listitem");
    card.dataset.id = th.id;
    if (isWorking(th)) card.dataset.working = "true";
    if (done) card.dataset.done = "true";
    card.dataset.selected = String(Boolean(selected));
    card.setAttribute("aria-current", selected ? "true" : "false");
    if (pinned) card.dataset.pinned = "true";
    const unread = unreadCount(th);
    if (unread) card.dataset.unread = "true";
    if (shortcut) card.dataset.shortcut = shortcut;

    // 1. Behind-card swipe tray (touch left-swipe reveals 置顶 + Done; full-swipe triggers Done).
    const swipeActions = el("div", "sv-card-swipe-actions");
    swipeActions.setAttribute("aria-hidden", "true");

    const swipePin = el("button", "sv-card-swipe-btn sv-swipe-pin");
    swipePin.type = "button";
    swipePin.tabIndex = -1;
    swipePin.dataset.cardAction = "pin";
    swipePin.setAttribute("aria-pressed", String(pinned));
    swipePin.setAttribute("aria-label", pinned ? "取消置顶" : "置顶");
    swipePin.innerHTML = `${icon("pin")}<span class="sv-swipe-pin-label">${pinned ? "取消置顶" : "置顶"}</span>`;
    swipeActions.appendChild(swipePin);

    const swipeDone = el("button", "sv-card-swipe-btn sv-swipe-done");
    swipeDone.type = "button";
    swipeDone.tabIndex = -1;
    swipeDone.dataset.cardAction = "done";
    swipeDone.dataset.done = String(done);
    swipeDone.disabled = !canToggleDone(th);
    swipeDone.setAttribute("aria-label", done ? "重新打开" : swipeDone.disabled ? "进行中，暂不能标为 Done" : "标为 Done");
    swipeDone.innerHTML = `${icon(done ? "reopen" : "done")}<span class="sv-swipe-done-label">${done ? "重开" : "Done"}</span>`;
    swipeActions.appendChild(swipeDone);
    card.appendChild(swipeActions);

    // 2. Sliding card foreground: selectable face.
    const body = el("div", "sv-card-body");
    const face = el("button", "sv-card-face");
    face.type = "button";
    face.setAttribute("aria-current", selected ? "true" : "false");

    const main = el("span", "sv-card-main");
    const top = el("span", "sv-card-top");
    const title = el("span", "sv-card-title", th.title);
    title.title = th.title;
    const time = el("time", "sv-card-time", formatRelativeTime(th.updated_at, nowMs));
    time.title = formatFullTime(th.updated_at);
    top.appendChild(title);
    if (pinned) {
      const pin = el("span", "sv-card-pin");
      pin.setAttribute("role", "img");
      pin.setAttribute("aria-label", "已置顶");
      pin.title = "已置顶";
      pin.innerHTML = icon("pin");
      top.appendChild(pin);
    }
    top.appendChild(time);
    main.appendChild(top);

    // The latest message, with the unread count at the end of its line.
    const preview = threadPreviewParts(th);
    if (preview.text || unread) {
      const row = el("span", "sv-card-row");
      if (preview.text) {
        const p = el("span", "sv-card-preview");
        if (preview.who) p.appendChild(el("span", "sv-card-who", `${preview.who}：`));
        p.appendChild(document.createTextNode(preview.text));
        row.appendChild(p);
      }
      if (unread) row.appendChild(createUnreadBadge(unread));
      main.appendChild(row);
    }

    const meta = el("span", "sv-card-meta");
    if (isWorking(th)) meta.appendChild(createWorkingTag());
    if (th.id) {
      const idTag = el("span", "sv-card-id", th.id);
      if (th.source) idTag.title = `来源：${th.source}`;
      meta.appendChild(idTag);
    }
    const supInfo = resolveThreadSuperInfo(th);
    if (supInfo) {
      const supTag = el("span", "sv-card-super", supInfo.label);
      if (supInfo.kind) supTag.dataset.kind = supInfo.kind;
      if (supInfo.isolated) supTag.dataset.isolated = "true";
      if (supInfo.explicit) supTag.dataset.explicit = "true";
      supTag.title = supInfo.title;
      meta.appendChild(supTag);
    }
    const rt = runtimeView(th.runtime);
    if (rt?.exec && th.runtime?.workers?.length > 1) {
      meta.appendChild(el("span", "sv-card-dir", rt.exec));
    } else if (rt && (rt.dir || rt.active)) {
      const dir = el("span", "sv-card-dir");
      dir.title = [rt.dirTitle, rt.active ? PANE_LIVE : ""].filter(Boolean).join(" · ");
      if (rt.active) dir.appendChild(createLiveDot());
      if (rt.dir) dir.appendChild(el("span", "sv-card-dir-text", rt.dir));
      meta.appendChild(dir);
    }
    if (!isWorking(th) && !done && latestDraft(th)) meta.appendChild(el("span", "sv-flag sv-flag-draft", "拟回复"));
    const failed = failedReplyCount(th);
    const pending = pendingReplyCount(th);
    if (failed) {
      const f = el("span", "sv-flag sv-flag-failed");
      f.innerHTML = `${icon("alert")}未送达`;
      f.title = `${failed} 条消息没送到 Super，点开重试`;
      meta.appendChild(f);
    } else if (pending) {
      const f = el("span", "sv-flag sv-flag-pending");
      f.innerHTML = '<i class="sv-pulse" aria-hidden="true"></i>投递中';
      meta.appendChild(f);
    }
    if (meta.childNodes.length) main.appendChild(meta);
    face.appendChild(main);
    body.appendChild(face);

    if (shortcut) {
      const kbd = el("kbd", "sv-card-kbd", shortcut);
      kbd.setAttribute("aria-hidden", "true");
      body.appendChild(kbd);
    }
    card.appendChild(body);
    return card;
  }

  function cardSuperKey(t) {
    const info = resolveThreadSuperInfo(t);
    return info ? [info.name, info.kind, info.explicit, info.isolated] : null;
  }

  function cardSignature(t) {
    return JSON.stringify([t.id, t.title, isWorking(t), isDone(t), t.source, threadPreviewText(t), t.updated_at, pendingReplyCount(t), failedReplyCount(t), Boolean(latestDraft(t)), t.runtime || null, isPinned(t), unreadCount(t), cardSuperKey(t)]);
  }

  function listSignature(threads, extra) {
    return JSON.stringify({
      extra,
      items: threads.map((t) => [t.id, t.title, isWorking(t), isDone(t), t.source, threadPreviewText(t), t.updated_at, pendingReplyCount(t), failedReplyCount(t), Boolean(latestDraft(t)), t.runtime || null, isPinned(t), unreadCount(t), cardSuperKey(t)]),
    });
  }

  // Updates relative time labels (<time class="sv-card-time">) in place so
  // minute ticks never tear down or rebuild thread cards.
  function refreshListTimes(container, threads, nowMs = Date.now()) {
    if (!container) return;
    const byId = new Map();
    for (const t of Array.isArray(threads) ? threads : []) {
      if (t?.id) byId.set(t.id, t);
    }
    for (const child of Array.from(container.children || [])) {
      const id = child.dataset?.id;
      if (!id) continue;
      const th = byId.get(id);
      if (!th) continue;
      const timeEl = child.querySelector?.(".sv-card-time");
      if (!timeEl) continue;
      const next = formatRelativeTime(th.updated_at, nowMs);
      if (timeEl.textContent !== next) timeEl.textContent = next;
    }
  }

  // The blue 进行中 tag: Super or a thread pane is on it.
  function createWorkingTag() {
    const tag = el("span", "sv-flag sv-flag-working");
    tag.innerHTML = '<i class="sv-pulse" aria-hidden="true"></i>';
    tag.appendChild(document.createTextNode(WORKING_LABEL));
    return tag;
  }

  function createLiveDot() {
    const dot = el("i", "sv-live");
    dot.setAttribute("role", "img");
    dot.setAttribute("aria-label", PANE_LIVE);
    return dot;
  }

  function progressAge(iso, now) {
    const age = Math.max(0, Math.floor((now - Date.parse(iso)) / 60000));
    if (!Number.isFinite(age)) return "";
    if (!age) return "刚刚";
    if (age < 60) return age + "分钟前";
    if (age < 1440) return Math.floor(age / 60) + "小时前";
    return Math.floor(age / 1440) + "天前";
  }

  function progressTime(iso, now) {
    const stamp = el("time", "sv-progress-time", progressAge(iso, now));
    stamp.dateTime = iso;
    stamp.title = formatFullTime(iso);
    return stamp;
  }

  function refreshProgressTimes(container, now = Date.now()) {
    for (const stamp of container?.querySelectorAll?.(".sv-progress-time") || []) {
      const age = progressAge(stamp.dateTime, now);
      if (stamp.textContent !== age) stamp.textContent = age;
    }
  }

  function renderWorkers(host, runtime) {
    if (!host) return;
    const workers = visibleWorkers(runtime);
    host.hidden = !workerSummary(runtime, workers);
    host.textContent = "";
    if (host.hidden) return;
    for (const worker of workers) {
      const row = el("div", "sv-worker-row");
      const failed = workerFailed(worker);
      const states = { working: "运行中", idle: "已完成" };
      const label = failed ? (worker.status === "empty" ? "空回复" : "异常") : states[worker.state];
      row.dataset.state = failed ? "error" : worker.state;
      row.appendChild(el("strong", "", worker.name));
      row.appendChild(el("span", "", [worker.kind, worker.level].filter(Boolean).join(" · ")));
      const waiting = worker.kind === "agy" && worker.state === "working";
      row.appendChild(worker.progress && worker.progress_at
        ? progressTime(worker.progress_at, Date.now())
        : el("span", "sv-worker-output", waiting ? "" : worker.output || ""));
      row.appendChild(el("span", "sv-worker-state", label || "待确认"));
      if (worker.progress || waiting) {
        row.appendChild(el("span", "sv-worker-progress", worker.progress || "等待首次进度"));
      }
      host.appendChild(row);
    }
  }

  // Fills a detail-header slot with the directory tag and the level · kind
  // tag (green dot while the execution pane is open); hidden when empty.
  function renderRuntimeTags(host, runtime) {
    if (!host) return false;
    const multi = runtime?.workers?.length > 1;
    const view = runtimeView(multi ? { cwd: runtime.cwd, machine: runtime.machine } : runtime);
    const sig = view ? JSON.stringify(view) : "";
    if (host.dataset.sig === sig) return Boolean(view);
    host.dataset.sig = sig;
    host.textContent = "";
    host.hidden = !view;
    if (!view) return false;
    if (view.dir) {
      const tag = el("span", "sv-tag sv-tag-dir");
      tag.title = view.dirTitle;
      tag.appendChild(el("span", "sv-tag-text", view.dir));
      host.appendChild(tag);
    }
    if (view.exec || view.active) {
      const tag = el("span", "sv-tag sv-tag-exec");
      if (view.execTitle) tag.title = view.execTitle;
      if (view.active) tag.appendChild(createLiveDot());
      tag.appendChild(el("span", "sv-tag-text", view.exec || "在线"));
      host.appendChild(tag);
    }
    return true;
  }

  // Keyed reconciliation for the thread list: unchanged cards keep their DOM
  // nodes and only update relative timestamps in place, avoiding full teardown
  // on every poll or minute tick. Returns the grouping it drew so the page can
  // hold on to closed threads shown as unread.
  function renderThreadList(container, threads, opts) {
    const {
      filter, doneExpanded, selectedId, keepId, held,
      onSelect, onToggleDone, onToggleCardPin, onToggleCardDone, onCloseCardSwipe,
      onLoadMoreDone, onClearSearch, onSwitchFilter,
      doneTotal, doneHasMore, doneRemaining, doneLoading,
      emptyText, searchQuery, shortcutPrefix,
    } = opts;
    const nowMs = opts?.now ?? Date.now();
    const focusedEl = container.contains?.(document.activeElement) ? document.activeElement : null;
    const focusedId = focusedEl?.closest?.(".sv-card")?.dataset?.id || "";
    const focusedAction = focusedEl?.dataset?.cardAction || "";
    const prevScroll = container.scrollTop;
    const trimmedQuery = String(searchQuery ?? "").trim();
    const searching = Boolean(trimmedQuery);
    const sourceThreads = searching ? filterThreadsByQuery(threads, trimmedQuery) : threads;
    const effectiveDoneExpanded = searching ? true : false;
    const effectiveKeepId = searching ? "" : keepId;

    container._svHandlers = {
      onSelect,
      onToggleDone,
      onToggleCardPin,
      onToggleCardDone,
      onCloseCardSwipe,
      onLoadMoreDone,
      onClearSearch,
      onSwitchFilter,
    };

    const existing = new Map();
    for (const child of Array.from(container.children)) {
      if (child.dataset?.key) existing.set(child.dataset.key, child);
    }

    const view = filterAndGroupThreads(sourceThreads, filter, effectiveDoneExpanded, effectiveKeepId, held);
    const wanted = [];
    let cardIndex = 0;

    const add = (th) => {
      const selected = th.id === selectedId;
      const shortcut = shortcutPrefix && cardIndex < 9 ? `${shortcutPrefix}${cardIndex + 1}` : "";
      cardIndex += 1;
      const key = `th:${th.id}`;
      const sig = cardSignature(th);
      let card = existing.get(key);
      if (!card || card.dataset.sig !== sig) {
        card = createThreadCard(th, selected, nowMs, shortcut);
        card.dataset.key = key;
        card.dataset.sig = sig;
        card.addEventListener("click", (ev) => {
          const target = ev?.target;
          const actBtn = target?.closest?.("[data-card-action]");
          if (actBtn) {
            ev.stopPropagation?.();
            if (actBtn.disabled) return;
            const act = actBtn.dataset?.cardAction;
            if (act === "pin") container._svHandlers?.onToggleCardPin?.(th.id, actBtn, card);
            else if (act === "done") container._svHandlers?.onToggleCardDone?.(th.id, actBtn, card);
            return;
          }
          if (card.dataset?.swipeSuppressClick === "true") {
            delete card.dataset.swipeSuppressClick;
            return;
          }
          if (card.dataset?.swipeOpen === "true") {
            container._svHandlers?.onCloseCardSwipe?.(th.id);
            return;
          }
          container._svHandlers?.onSelect?.(th.id);
        });
      } else {
        const selStr = selected ? "true" : "false";
        if (card.dataset.selected !== selStr) card.dataset.selected = selStr;
        if (card.getAttribute?.("aria-current") !== selStr) card.setAttribute("aria-current", selStr);
        const face = card.querySelector?.(".sv-card-face");
        if (face && face.getAttribute?.("aria-current") !== selStr) face.setAttribute("aria-current", selStr);
        if (shortcut) {
          if (card.dataset.shortcut !== shortcut) card.dataset.shortcut = shortcut;
          let kbd = card.querySelector?.(".sv-card-kbd");
          if (kbd) {
            if (kbd.textContent !== shortcut) kbd.textContent = shortcut;
          } else {
            kbd = el("kbd", "sv-card-kbd", shortcut);
            kbd.setAttribute("aria-hidden", "true");
            (card.querySelector?.(".sv-card-body") || card).appendChild(kbd);
          }
        } else {
          if ("shortcut" in card.dataset) delete card.dataset.shortcut;
          card.querySelector?.(".sv-card-kbd")?.remove?.();
        }
        const timeEl = card.querySelector?.(".sv-card-time");
        const next = formatRelativeTime(th.updated_at, nowMs);
        if (timeEl && timeEl.textContent !== next) timeEl.textContent = next;
      }
      wanted.push(card);
    };

    const group = (label, count, kind) => {
      const key = `grp:${kind}`;
      const sig = `${label}|${count}`;
      let h = existing.get(key);
      if (!h || h.dataset.sig !== sig) {
        h = el("div", "sv-group");
        h.dataset.group = kind;
        h.dataset.key = key;
        h.dataset.sig = sig;
        if (kind === "pinned") h.insertAdjacentHTML("beforeend", icon("pin", "sv-group-ico"));
        h.appendChild(el("span", "", label));
        h.appendChild(el("span", "sv-group-count", String(count)));
      }
      wanted.push(h);
    };

    const addDoneMore = () => {
      if (searching || !doneHasMore) return;
      const rem = Number(doneRemaining) || 0;
      const busy = Boolean(doneLoading);
      const label = busy ? "正在加载更多…" : rem > 0 ? `加载更多（还有 ${rem} 条）` : "加载更多";
      const key = "done-more";
      const sig = `${busy}|${rem}`;
      let btn = existing.get(key);
      if (!btn || btn.dataset.sig !== sig) {
        btn = el("button", "sv-load-more", label);
        btn.type = "button";
        btn.disabled = busy;
        btn.dataset.key = key;
        btn.dataset.sig = sig;
        btn.addEventListener("click", () => container._svHandlers?.onLoadMoreDone?.());
      }
      wanted.push(btn);
    };

    const addEmpty = (msg, isSearch = false, switchCount = 0) => {
      const key = isSearch ? "empty-search" : "empty";
      const sig = `${isSearch ? "search:" : ""}${msg}|${switchCount}`;
      let node = existing.get(key);
      if (!node || node.dataset.sig !== sig) {
        if (isSearch) {
          node = el("div", "sv-list-empty is-search-empty");
          node.appendChild(el("p", "sv-list-empty-msg", msg));
          const actions = el("div", "sv-list-empty-actions");
          if (switchCount > 0 && onSwitchFilter) {
            const allBtn = el("button", "sv-btn sv-switch-search-btn", `在全部中查看 (${switchCount})`);
            allBtn.type = "button";
            allBtn.addEventListener("click", () => container._svHandlers?.onSwitchFilter?.("active"));
            actions.appendChild(allBtn);
          }
          const clearBtn = el("button", "sv-btn sv-clear-search-btn", "清除搜索");
          clearBtn.type = "button";
          clearBtn.addEventListener("click", () => container._svHandlers?.onClearSearch?.());
          actions.appendChild(clearBtn);
          node.appendChild(actions);
        } else {
          node = el("div", "sv-list-empty", msg);
        }
        node.dataset.key = key;
        node.dataset.sig = sig;
      }
      wanted.push(node);
    };

    if (!view.grouped) {
      if (!view.filtered.length) {
        if (searching) {
          const otherCount = sourceThreads.length;
          addEmpty(otherCount > 0 ? `「${FILTER_LABELS[filter] || filter}」下没有匹配的 Thread` : "没有匹配的 Thread", true, otherCount);
        } else {
          addEmpty(`没有「${FILTER_LABELS[filter] || filter}」的 Thread`);
        }
      } else {
        view.filtered.forEach(add);
        if (filter === "done") addDoneMore();
      }
    } else if (!view.pinned.length && !view.active.length && (!searching || !view.done.length)) {
      if (searching) addEmpty("没有匹配的 Thread", true);
      else if (Array.isArray(threads) && threads.length > 0) addEmpty("没有活跃的 Thread");
      else addEmpty(emptyText || "看板为空，等待 Super 写入 Thread");
    } else {
      if (view.pinned.length) { group("置顶", view.pinned.length, "pinned"); view.pinned.forEach(add); }
      if (view.active.length) { group("活跃", view.active.length, "active"); view.active.forEach(add); }
      if (searching && view.done.length) {
        group("Done", view.done.length, "done");
        view.done.forEach(add);
      }
    }

    const keep = new Set(wanted);
    for (const child of Array.from(container.children)) {
      if (!keep.has(child)) child.remove();
    }
    if (container.children.length === 0 && wanted.length > 1 && typeof document.createDocumentFragment === "function") {
      const frag = document.createDocumentFragment();
      for (const node of wanted) frag.appendChild(node);
      container.appendChild(frag);
    } else {
      wanted.forEach((node, idx) => {
        if (container.children[idx] !== node) container.insertBefore(node, container.children[idx] || null);
      });
    }
    if (Math.abs((Number(container.scrollTop) || 0) - prevScroll) > 1) {
      container.scrollTop = prevScroll;
    }
    if (focusedId) {
      const nextCard = Array.from(container.children).find((c) => c.dataset?.id === focusedId);
      (nextCard?.querySelector?.(".sv-card-face") || nextCard)?.focus?.({ preventScroll: true });
    }
    return view;
  }

  // unread (unreadByFilter) puts a quiet dot on segments that hold unread
  // threads (for 活跃, only when currently viewing another filter so the dot
  // never duplicates card badges already on screen).
  function syncSegments(buttons, filter, counts, unread = null) {
    const activeCount = counts?.active !== undefined
      ? (Number(counts.active) || 0)
      : Math.max(0, (Number(counts?.total) || 0) - (Number(counts?.done) || 0));
    for (const seg of buttons) {
      const f = seg.dataset.filter;
      seg.setAttribute("aria-pressed", String(filter === f));
      const countEl = seg.querySelector(".sv-seg-count");
      const n = f === "active" ? activeCount : Number(counts?.[f]) || 0;
      if (countEl) countEl.textContent = n > 99 ? "99+" : String(n);
      seg.dataset.nonzero = String(n > 0);
      const fresh = f === "active"
        ? (filter !== "active" && Number(unread?.active) > 0)
        : Number(unread?.[f]) > 0;
      seg.dataset.unread = String(fresh);
      const label = seg.querySelector(".sv-seg-label")?.textContent || "";
      seg.title = fresh ? `${label}：${unread[f]} 个 Thread 有未读` : "";
    }
  }

  function segmentsHTML() {
    const seg = (f, label) =>
      `<button type="button" class="sv-seg-btn" data-filter="${f}" aria-pressed="false">` +
      (f === "active" ? "" : '<i class="sv-dot" aria-hidden="true"></i>') +
      `<span class="sv-seg-label">${label}</span><span class="sv-seg-count">0</span></button>`;
    return seg("active", FILTER_LABELS.active) + seg("working", FILTER_LABELS.working) + seg("done", FILTER_LABELS.done);
  }

  const autosizeCache = new WeakMap();

  function findAutosizeLockHost(textarea) {
    const directParent = textarea?.parentElement || (textarea?.parentNode?.style ? textarea.parentNode : null);
    let host = textarea?.closest?.(".sv-composer-box, .sv-empty-compose, .sv-new") || directParent;
    if (!host || !host.style) return null;
    // Avoid locking a direct column-flex parent because .sv-input has
    // flex: 1 1 auto and would stretch vertically during height="auto" measurement.
    if (host === directParent && root.getComputedStyle) {
      const cs = root.getComputedStyle(host);
      if (String(cs?.display || "").includes("flex") && String(cs?.flexDirection || "").startsWith("column")) {
        host = host.parentElement || (host.parentNode?.style ? host.parentNode : null);
      }
    }
    return host && host.style ? host : null;
  }

  // Auto-grows a textarea between 1 and maxRows lines without jumping the
  // caret or the surrounding scroll position.
  function autosize(textarea, maxRows = 5) {
    if (!textarea) return false;
    const val = String(textarea.value ?? "");
    const width = Number(textarea.clientWidth) || 0;
    const cached = autosizeCache.get(textarea);
    if (cached && cached.val === val && cached.width === width && cached.maxRows === maxRows && textarea.style.height) {
      return false;
    }
    let line;
    let pad;
    let border;
    if (cached && cached.width === width) {
      ({ line, pad, border } = cached);
    } else {
      const style = root.getComputedStyle ? root.getComputedStyle(textarea) : {};
      line = parseFloat(style.lineHeight) || 20;
      pad = (parseFloat(style.paddingTop) || 0) + (parseFloat(style.paddingBottom) || 0);
      border = (parseFloat(style.borderTopWidth) || 0) + (parseFloat(style.borderBottomWidth) || 0);
    }
    const max = Math.round(line * maxRows + pad + border);
    const min = Math.round(line + pad + border);
    const prev = textarea.style.height;
    const prevPx = parseFloat(prev) || 0;
    let next;
    let overflowY;
    if (!val) {
      next = min;
      overflowY = "hidden";
    } else {
      const grewOnly = Boolean(
        cached &&
        cached.width === width &&
        prevPx >= min &&
        prevPx <= max &&
        val.length >= cached.val.length &&
        val.startsWith(cached.val)
      );
      const currentScrollH = (grewOnly || prevPx >= max) ? (Number(textarea.scrollHeight) || 0) : 0;
      // Fast-path: already capped at maxRows and content still overflows max
      // (strictly > max + 1px for subpixel safety). No collapse or reflow needed.
      const stillCapped = Boolean(
        !grewOnly &&
        cached &&
        cached.width === width &&
        prevPx >= max &&
        currentScrollH + border > max + 1
      );
      if (grewOnly) {
        const contentH = currentScrollH + border;
        next = Math.max(min, Math.min(max, Math.max(prevPx, contentH)));
        overflowY = contentH > max ? "auto" : "hidden";
      } else if (stillCapped) {
        next = max;
        overflowY = "auto";
      } else {
        // Measure true unwrapped height while holding the enclosing box's minHeight
        // steady so sibling flex scrollers (.sv-detail-scroll) never expand
        // transiently and clamp scrollTop upward.
        const lockBox = findAutosizeLockHost(textarea);
        const lockRectH = lockBox?.getBoundingClientRect ? Number(lockBox.getBoundingClientRect().height) : 0;
        const lockH = lockRectH > 0 ? lockRectH : (Number(lockBox?.offsetHeight) || 0);
        const canLock = Boolean(lockBox && lockBox.style && lockH > 0);
        const prevLockMinH = canLock ? (lockBox.style.minHeight || "") : "";
        const savedTaScrollTop = Number(textarea.scrollTop) || 0;
        if (canLock) lockBox.style.minHeight = `${lockH}px`;
        try {
          textarea.style.height = "auto";
          const scrollH = Number(textarea.scrollHeight) || 0;
          const contentH = scrollH + border;
          next = Math.max(min, Math.min(max, contentH));
          overflowY = contentH > max ? "auto" : "hidden";
          const nextHeight = `${next}px`;
          if (textarea.style.height !== nextHeight) textarea.style.height = nextHeight;
          if (textarea.style.overflowY !== overflowY) textarea.style.overflowY = overflowY;
          if (overflowY === "auto" && savedTaScrollTop > 0 && textarea.scrollTop !== savedTaScrollTop) {
            textarea.scrollTop = savedTaScrollTop;
          }
        } finally {
          if (canLock) lockBox.style.minHeight = prevLockMinH;
        }
        autosizeCache.set(textarea, { val, width, maxRows, line, pad, border });
        return prev !== `${next}px`;
      }
    }
    const nextHeight = `${next}px`;
    if (textarea.style.height !== nextHeight) textarea.style.height = nextHeight;
    if (textarea.style.overflowY !== overflowY) textarea.style.overflowY = overflowY;
    autosizeCache.set(textarea, { val, width, maxRows, line, pad, border });
    return prev !== nextHeight;
  }

  function isNearBottom(scroller, slack = 72) {
    return scroller.scrollHeight - scroller.clientHeight - scroller.scrollTop < slack;
  }

  // ---------------------------------------------------------------------------
  // File tray: attachments waiting to go out with a message. Pasted (⌘/Ctrl+V),
  // dropped or picked, each one uploads at once; the strip above the input
  // shows it uploading, ready or failed (tap to retry), with × to drop it.
  // Items are kept per key (a thread id, or "new" for the new-thread
  // composer) and the uploaded paths survive a reload in `storage`. Sending
  // takes the paths of the ready ones; the gateway turns them into Markdown
  // links at the end of the message.
  // ---------------------------------------------------------------------------

  const UPLOAD_API = `${API_BASE}/upload`;
  const UPLOAD_MAX_BYTES = 20 * 1024 * 1024;
  const UPLOAD_MAX_FILES = 9;
  const UPLOAD_MAX_CONCURRENCY = 2;
  const UPLOAD_TYPES = ["image/png", "image/jpeg", "image/webp", "image/gif"];
  const FILE_DRAFT_KEY = "herdr-super-images";

  // Files in a clipboard or drop (DataTransfer), in order.
  function filesFromTransfer(transfer) {
    const files = Array.from(transfer?.files || []);
    if (!files.length) {
      for (const item of Array.from(transfer?.items || [])) {
        if (item?.kind !== "file") continue;
        const file = item.getAsFile?.();
        if (file) files.push(file);
      }
    }
    return files;
  }

  function isImageFile(file) {
    const type = String(file?.type || "").toLowerCase();
    return UPLOAD_TYPES.includes(type) || (!type && IMAGE_EXT_RE.test(String(file?.name || "")));
  }

  function hasFiles(transfer) {
    return Array.from(transfer?.types || []).includes("Files");
  }

  function uploadedFileName(path) {
    return /\/\d{8}-\d{6}-[0-9a-f]{16}-file-([^/]+)$/.exec(path)?.[1] || "";
  }

  function readFileDrafts(storage) {
    try {
      const raw = JSON.parse(storage?.getItem?.(FILE_DRAFT_KEY) || "null");
      return raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
    } catch {
      return {};
    }
  }

  function createFileTray(opts = {}) {
    const storage = opts.storage;
    const send = (...args) => (opts.fetch || fetch)(...args);
    const urls = () => root.URL || {};
    const strip = el("div", "sv-tray");
    strip.hidden = true;
    strip.setAttribute("role", "list");
    strip.setAttribute("aria-label", "待发送的文件");
    const input = el("input", "sv-tray-file");
    input.type = "file";
    input.multiple = true;
    input.hidden = true;
    input.tabIndex = -1;
    const pick = el("button", "sv-attach");
    pick.type = "button";
    pick.title = "添加文件（也可以粘贴或拖进来）";
    pick.setAttribute("aria-label", "添加文件");
    pick.innerHTML = icon("paperclip");
    const byKey = new Map();
    const activeUploadsByKey = new Map();
    const uploadQueueByKey = new Map();
    let key = String(opts.key ?? "");
    let seq = 0;

    const listFor = (k = key, create = false) => {
      const id = String(k ?? "");
      if (!byKey.has(id)) {
        const saved = readFileDrafts(storage)[id];
        const paths = Array.isArray(saved) ? saved.filter((p) => typeof p === "string" && (IMAGE_EXT_RE.test(p) || uploadedFileName(p))) : [];
        if (!paths.length && !create) return [];
        byKey.set(id, paths.slice(0, UPLOAD_MAX_FILES).map((path) => ({
          id: `img-${++seq}`,
          state: "ready",
          path,
          name: uploadedFileName(path),
          preview: IMAGE_EXT_RE.test(path) ? thumbImageURL(path, 320) : "",
          blob: false,
          file: null,
          key: id,
        })));
      }
      return byKey.get(id);
    };

    function persist() {
      const all = readFileDrafts(storage);
      for (const [k, list] of [...byKey.entries()]) {
        const paths = list.filter((it) => it.state === "ready").map((it) => it.path);
        if (paths.length) all[k] = paths;
        else delete all[k];
        if (!list.length) byKey.delete(k);
      }
      try {
        if (Object.keys(all).length) storage?.setItem?.(FILE_DRAFT_KEY, JSON.stringify(all));
        else storage?.removeItem?.(FILE_DRAFT_KEY);
      } catch { /* storage full or blocked: the tray still holds them */ }
    }

    function changed() {
      persist();
      render();
      opts.onChange?.();
    }

    // Dropped for good: an upload still running is aborted and its answer ignored.
    function release(item) {
      item.removed = true;
      const controller = item.controller;
      item.controller = null;
      controller?.abort?.();
      if (item.blob && item.preview) {
        urls().revokeObjectURL?.(item.preview);
        item.blob = false;
      }
      item.file = null;
      const releaseSlot = item._releaseSlot;
      item._releaseSlot = null;
      releaseSlot?.();
    }

    // One tile per item, kept across renders: a finished upload updates its
    // own tile without reloading the other attachments or replaying their entrance.
    const tiles = new Map();

    function buildTile(item) {
      const tile = el("div", "sv-tray-item");
      tile.setAttribute("role", "listitem");
      tile.dataset.id = item.id;
      const face = el("button", "sv-tray-face");
      face.type = "button";
      face.addEventListener("pointerdown", (event) => event.preventDefault());
      face.addEventListener("click", () => {
        if (item.state === "failed" && item.file) upload(item);
      });
      const x = el("button", "sv-tray-x");
      x.type = "button";
      x.title = "移除文件";
      x.innerHTML = icon("close");
      x.addEventListener("pointerdown", (event) => event.preventDefault());
      x.addEventListener("click", () => remove(item.id));
      tile.appendChild(face);
      tile.appendChild(x);
      return { tile, face, x, pic: null, src: null, mark: null, markState: "" };
    }

    function updateTile(t, item, i) {
      t.tile.dataset.state = item.state;
      const label = item.state === "failed" ? `第 ${i + 1} 个文件没传上去：${item.error}` : item.state === "uploading" ? `第 ${i + 1} 个文件正在上传` : `第 ${i + 1} 个文件`;
      t.face.title = item.state === "failed" ? `${item.error}${item.file ? "（点此重试）" : ""}` : item.name || label;
      t.face.setAttribute("aria-label", item.state === "failed" && item.file ? `${label}，点此重试` : label);
      t.x.setAttribute("aria-label", `移除第 ${i + 1} 个文件`);
      const src = item.preview || "";
      if (t.src !== src) {
        t.pic?.remove();
        if (src) {
          const img = el("img", "sv-tray-img");
          img.alt = "";
          img.decoding = "async";
          // A local copy the browser cannot draw (say, a refused fake) shows the placeholder.
          img.addEventListener("error", () => {
            if (item.preview !== src) return;
            if (item.blob) urls().revokeObjectURL?.(src);
            Object.assign(item, { preview: "", blob: false });
            render();
          });
          img.src = src;
          t.pic = img;
        } else {
          t.pic = el("span", "sv-tray-ph");
          if (item.name) {
            t.tile.classList.add("sv-tray-doc");
            t.pic.innerHTML = icon("file");
            t.pic.appendChild(el("span", "sv-tray-name", item.name));
          } else {
            t.pic.innerHTML = icon("image");
          }
        }
        t.face.insertBefore(t.pic, t.face.firstChild || null);
        t.src = src;
      }
      const markState = item.state === "ready" ? "" : item.state;
      if (t.markState !== markState) {
        t.mark?.remove();
        t.mark = null;
        if (markState) {
          t.mark = el("span", "sv-tray-mark");
          t.mark.innerHTML = markState === "uploading" ? '<span class="sv-spinner" aria-hidden="true"></span>' : icon("alert");
          t.face.appendChild(t.mark);
        }
        t.markState = markState;
      }
    }

    function render() {
      const list = listFor();
      strip.hidden = !list.length;
      const ids = new Set(list.map((it) => it.id));
      for (const [id, t] of tiles) {
        if (ids.has(id)) continue;
        t.tile.remove();
        tiles.delete(id);
      }
      list.forEach((item, i) => {
        let t = tiles.get(item.id);
        if (!t) {
          t = buildTile(item);
          tiles.set(item.id, t);
        }
        updateTile(t, item, i);
        const at = strip.children[i];
        if (at !== t.tile) strip.insertBefore(t.tile, at || null);
      });
    }

    function startUpload(item, k, resolvePromise) {
      const controller = typeof root.AbortController === "function" ? new root.AbortController() : null;
      item.controller = controller;
      activeUploadsByKey.set(k, (activeUploadsByKey.get(k) || 0) + 1);
      let slotReleased = false;
      const releaseSlot = () => {
        if (slotReleased) return;
        slotReleased = true;
        if (item._releaseSlot === releaseSlot) item._releaseSlot = null;
        const cur = Math.max(0, (activeUploadsByKey.get(k) || 1) - 1);
        if (cur === 0) activeUploadsByKey.delete(k);
        else activeUploadsByKey.set(k, cur);
        resolvePromise();
        pumpUploads(k);
      };
      item._releaseSlot = releaseSlot;

      (async () => {
        let error = "";
        try {
          const resp = await fetchWithTimeout(send, UPLOAD_API, {
            method: "POST",
            credentials: "same-origin",
            headers: item.name
              ? { "Content-Type": "application/octet-stream", "X-Super-Filename": encodeURIComponent(item.name) }
              : { "Content-Type": item.file?.type || "application/octet-stream" },
            body: item.file,
            signal: controller?.signal,
          }, 60000);
          if (resp.status === 401) {
            error = "登录已过期";
            opts.onUnauthorized?.();
          } else if (!resp.ok) {
            error = (await resp.text().catch(() => "")).trim() || `上传失败（${resp.status}）`;
          } else {
            const data = await resp.json().catch(() => null);
            if (typeof data?.path === "string" && data.path) item.path = data.path;
            else error = "上传失败：服务器没给出路径";
          }
        } catch {
          error = "网络异常";
        }
        if (item.removed || item.controller !== controller) {
          releaseSlot();
          return;
        }
        item.controller = null;
        item.state = error ? "failed" : "ready";
        item.error = error;
        if (!error && item.path) {
          const oldPreview = item.preview;
          const wasBlob = Boolean(item.blob);
          item.preview = IMAGE_EXT_RE.test(item.path) ? thumbImageURL(item.path, 320) : "";
          item.blob = false;
          item.file = null;
          if (wasBlob && oldPreview) urls().revokeObjectURL?.(oldPreview);
        }
        changed();
        releaseSlot();
      })();
    }

    function pumpUploads(k) {
      const queue = uploadQueueByKey.get(k);
      if (!queue || !queue.length) {
        uploadQueueByKey.delete(k);
        return;
      }
      while (queue.length && (activeUploadsByKey.get(k) || 0) < UPLOAD_MAX_CONCURRENCY) {
        const job = queue.shift();
        if (!job) break;
        if (job.item.removed || job.item.state !== "uploading") {
          job.resolve();
          continue;
        }
        startUpload(job.item, k, job.resolve);
      }
      if (!queue.length) uploadQueueByKey.delete(k);
    }

    function upload(item) {
      const k = String(item.key ?? key);
      item.key = k;
      item.state = "uploading";
      item.error = "";
      let resolvePromise;
      item.promise = new Promise((res) => { resolvePromise = res; });
      const job = { item, resolve: resolvePromise };
      let queue = uploadQueueByKey.get(k);
      if (!queue) {
        queue = [];
        uploadQueueByKey.set(k, queue);
      }
      queue.push(job);
      item._releaseSlot = () => {
        const q = uploadQueueByKey.get(k);
        if (q) {
          const idx = q.indexOf(job);
          if (idx >= 0) q.splice(idx, 1);
          if (!q.length) uploadQueueByKey.delete(k);
        }
        resolvePromise();
        pumpUploads(k);
      };
      changed();
      pumpUploads(k);
      return item.promise;
    }

    // Adds attachments to the current key; returns how many were taken.
    function add(files) {
      const list = listFor(key, true);
      const attachments = Array.from(files || []).filter(Boolean);
      if (!attachments.length) {
        if (!list.length) byKey.delete(String(key ?? ""));
        return 0;
      }
      const room = UPLOAD_MAX_FILES - list.length;
      if (room <= 0) {
        opts.onFeedback?.(`一条消息最多 ${UPLOAD_MAX_FILES} 个文件`, "error");
        return 0;
      }
      if (attachments.length > room) opts.onFeedback?.(`一条消息最多 ${UPLOAD_MAX_FILES} 个文件，多出的没有加上`, "error");
      const taken = attachments.slice(0, room);
      for (const file of taken) {
        const image = isImageFile(file);
        const empty = file.size === 0;
        const tooBig = Number(file.size) > UPLOAD_MAX_BYTES;
        const item = { id: `img-${++seq}`, state: "uploading", path: "", file, name: image ? "" : file.name || "file", preview: "", blob: false, error: "", key };
        if (image && !empty && !tooBig) {
          const preview = urls().createObjectURL?.(file);
          if (preview) Object.assign(item, { preview, blob: true });
        }
        list.push(item);
        if (empty) {
          Object.assign(item, { state: "failed", error: "文件为空", file: null });
        } else if (tooBig) {
          Object.assign(item, { state: "failed", error: "文件超过 20 MB 限制", file: null });
        } else {
          void upload(item);
        }
      }
      changed();
      return taken.length;
    }

    function remove(id) {
      for (const list of byKey.values()) {
        const at = list.findIndex((it) => it.id === id);
        if (at < 0) continue;
        const [item] = list.splice(at, 1);
        release(item);
        changed();
        return;
      }
    }

    function clear(k = key) {
      const list = listFor(k, false);
      if (!list.length) {
        changed();
        return;
      }
      for (const item of list.splice(0)) release(item);
      changed();
    }

    // Resolves once nothing under the key is still uploading.
    async function settle(k = key) {
      for (;;) {
        const busy = listFor(k).filter((it) => it.state === "uploading").map((it) => it.promise);
        if (!busy.length) return;
        await Promise.all(busy);
      }
    }

    function setKey(k) {
      key = String(k ?? "");
      render();
    }

    function bindPaste(field) {
      field?.addEventListener?.("paste", (event) => {
        const files = filesFromTransfer(event.clipboardData);
        if (!files.length) return;
        event.preventDefault();
        add(files);
      });
    }

    function bindDrop(zone) {
      if (!zone?.addEventListener) return;
      let depth = 0;
      const lit = (on) => {
        if (on) zone.dataset.drag = "true";
        else delete zone.dataset.drag;
      };
      zone.addEventListener("dragenter", (event) => {
        if (!hasFiles(event.dataTransfer)) return;
        event.preventDefault();
        depth += 1;
        lit(true);
      });
      zone.addEventListener("dragover", (event) => {
        if (!hasFiles(event.dataTransfer)) return;
        event.preventDefault();
        if (event.dataTransfer) event.dataTransfer.dropEffect = "copy";
      });
      zone.addEventListener("dragleave", () => {
        depth = Math.max(0, depth - 1);
        if (!depth) lit(false);
      });
      zone.addEventListener("drop", (event) => {
        depth = 0;
        lit(false);
        if (!hasFiles(event.dataTransfer)) return;
        event.preventDefault();
        add(Array.from(event.dataTransfer?.files || []));
      });
      const clearDrag = () => {
        if (!depth) return;
        depth = 0;
        lit(false);
      };
      zone.addEventListener("dragend", clearDrag);
      root.addEventListener?.("blur", clearDrag);
    }

    pick.addEventListener("click", () => {
      if (listFor().length >= UPLOAD_MAX_FILES) {
        opts.onFeedback?.(`一条消息最多 ${UPLOAD_MAX_FILES} 个文件`, "error");
        return;
      }
      input.value = "";
      input.click?.();
    });
    input.addEventListener("change", () => {
      const files = Array.from(input.files || []);
      input.value = "";
      if (files.length) add(files);
    });

    render();
    return {
      strip,
      pick,
      input,
      add,
      remove,
      clear,
      settle,
      setKey,
      bindPaste,
      bindDrop,
      key: () => key,
      count: (k = key) => listFor(k).length,
      paths: (k = key) => listFor(k).filter((it) => it.state === "ready").map((it) => it.path),
      uploading: (k = key) => listFor(k).filter((it) => it.state === "uploading").length,
      failed: (k = key) => listFor(k).filter((it) => it.state === "failed").length,
    };
  }

  // ---------------------------------------------------------------------------
  // New-thread composer: a quiet optional title line over an auto-growing
  // text box, Cancel and Send. The host decides where it lives and what
  // happens around it (opts.onCreated / onCancel / onUnauthorized /
  // onDraftChange / onResize).
  // ---------------------------------------------------------------------------

  const THREADS_API = `${API_BASE}/threads`;
  const SEND_LABEL = `${icon("send")}<span>发送</span>`;
  const TRAY_FAILED = "有文件没传上去：点它重试，或点 × 去掉";

  function createNewThreadComposer(opts = {}) {
    const storage = opts.storage;
    const enterHint = isIOSDevice() ? "enter" : "send";
    const form = el("form", "sv-new");
    form.setAttribute("autocomplete", "off");
    form.noValidate = true;
    form.innerHTML =
      '<div class="sv-new-card">' +
        `<input class="sv-new-title" type="text" maxlength="${NEW_THREAD_TITLE_MAX}" placeholder="可选标题，留空自动生成" aria-label="标题（可选）" autocomplete="off" enterkeyhint="next" spellcheck="false">` +
        `<textarea class="sv-input sv-new-text" rows="1" placeholder="输入你想让 Super 处理的事…" aria-label="要交给 Super 的事" enterkeyhint="${enterHint}"></textarea>` +
        '<div class="sv-new-foot">' +
          '<span class="sv-new-status"><span class="sv-feedback sv-new-feedback" role="status" aria-live="polite"></span></span>' +
          '<button type="button" class="sv-btn sv-new-cancel">取消</button>' +
          `<button type="submit" class="sv-btn sv-btn-primary sv-new-send" title="发送（Enter）">${SEND_LABEL}</button>` +
        "</div>" +
      "</div>" +
      '<p class="sv-new-note">发送后自动建 Thread 并投递给 Super，回复会出现在这条 Thread 里。</p>';
    const titleInput = form.querySelector(".sv-new-title");
    const textInput = form.querySelector(".sv-new-text");
    const cancelBtn = form.querySelector(".sv-new-cancel");
    const sendBtn = form.querySelector(".sv-new-send");
    const feedback = form.querySelector(".sv-new-feedback");
    let sending = false;
    let feedbackTimer = 0;

    // Images ride along with the text: the strip sits right above it.
    const tray = createFileTray({
      storage,
      key: "new",
      fetch: opts.fetch,
      onChange: () => {
        sync();
        persist();
      },
      onFeedback: (msg, tone) => setFeedback(msg, tone, 3200),
      onUnauthorized: () => opts.onUnauthorized?.(),
    });
    form.querySelector(".sv-new-card").insertBefore(tray.strip, textInput);
    const foot = form.querySelector(".sv-new-foot");
    foot.insertBefore(tray.pick, foot.firstChild);
    form.appendChild(tray.input);
    tray.bindPaste(textInput);
    tray.bindPaste(titleInput);
    tray.bindDrop(form);

    const draft = readNewThreadDraft(storage);
    titleInput.value = draft.title;
    textInput.value = draft.text;

    const hasDraft = () => Boolean(titleInput.value.trim() || textInput.value.trim() || tray.count());

    function setFeedback(msg, tone = "", ttl = 0) {
      root.clearTimeout?.(feedbackTimer);
      feedback.textContent = msg;
      if (tone) feedback.dataset.tone = tone;
      else delete feedback.dataset.tone;
      if (ttl) feedbackTimer = root.setTimeout?.(() => setFeedback(""), ttl);
    }

    function sync() {
      if (autosize(textInput, 6)) opts.onResize?.();
      sendBtn.classList.toggle("is-ready", Boolean(textInput.value.trim() || tray.count()) && !sending);
    }

    let draftSaveTimer = 0;
    let draftDirty = false;

    function flushDraftNow() {
      if (draftSaveTimer) {
        root.clearTimeout?.(draftSaveTimer);
        draftSaveTimer = 0;
      }
      if (!draftDirty) return;
      draftDirty = false;
      writeNewThreadDraft(storage, { title: titleInput.value, text: textInput.value });
    }

    function persist(immediate = false) {
      opts.onDraftChange?.(hasDraft());
      draftDirty = true;
      if (immediate || typeof root.setTimeout !== "function") {
        flushDraftNow();
        return;
      }
      if (draftSaveTimer) root.clearTimeout?.(draftSaveTimer);
      draftSaveTimer = root.setTimeout(() => {
        draftSaveTimer = 0;
        flushDraftNow();
      }, 250);
    }

    function focusText() {
      textInput.focus?.({ preventScroll: true });
      const end = textInput.value.length;
      textInput.setSelectionRange?.(end, end);
    }

    function setSending(on) {
      sending = on;
      sendBtn.disabled = on;
      cancelBtn.disabled = on;
      sendBtn.innerHTML = on ? '<span class="sv-spinner" aria-hidden="true"></span><span>发送</span>' : SEND_LABEL;
      sync();
    }

    async function submit(event) {
      event?.preventDefault?.();
      if (sending) return;
      flushDraftNow();
      let text = textInput.value.trim();
      if (!text && !tray.count()) {
        setFeedback("先写下要交给 Super 的事，或者添加文件", "error", 2400);
        focusText();
        return;
      }
      if (tray.failed()) {
        setFeedback(TRAY_FAILED, "error", 3600);
        return;
      }
      let title = titleInput.value.trim();
      setSending(true);
      try {
        if (tray.uploading()) {
          setFeedback("等文件传完…");
          await tray.settle();
          if (tray.failed()) {
            setFeedback(TRAY_FAILED, "error", 3600);
            return;
          }
          // Whatever was typed while waiting goes too: the boxes are cleared on success.
          text = textInput.value.trim();
          title = titleInput.value.trim();
        }
        const images = tray.paths();
        if (!text && !images.length) {
          setFeedback("先写下要交给 Super 的事，或者添加文件", "error", 2400);
          return;
        }
        setFeedback("正在新建…");
        const body = title ? { text, title } : { text };
        if (images.length) body.images = images;
        const resp = await fetchWithTimeout(fetch, THREADS_API, {
          method: "POST",
          credentials: "same-origin",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(body),
        }, 30000);
        if (resp.status === 401) {
          setFeedback("");
          opts.onUnauthorized?.();
          return;
        }
        if (!resp.ok) {
          setFeedback((await resp.text()).trim() || `新建失败 (${resp.status})`, "error");
          return;
        }
        // The thread exists now: the draft has served its purpose even if
        // the body turns out unreadable (the host then just refreshes).
        let data = null;
        try { data = await resp.json(); } catch { data = null; }
        titleInput.value = "";
        textInput.value = "";
        tray.clear();
        persist(true);
        setFeedback("");
        setSending(false);
        opts.onCreated?.(data);
      } catch {
        setFeedback("网络异常，草稿已保留", "error");
      } finally {
        if (sending) setSending(false);
      }
    }

    form.addEventListener("submit", (event) => void submit(event));
    form.addEventListener("input", () => {
      sync();
      persist();
      if (feedback.dataset.tone === "error") setFeedback("");
    });
    form.addEventListener("keydown", (event) => {
      if (event.isComposing || event.keyCode === 229) return;
      if (event.key === "Escape") {
        event.preventDefault();
        event.stopPropagation();
        opts.onCancel?.();
        return;
      }
      if (event.target === titleInput) {
        if (event.key === "Enter" && (event.metaKey || event.ctrlKey) && !event.shiftKey && !event.altKey) {
          event.preventDefault();
          void submit();
        } else if (event.key === "Enter" && !event.shiftKey && !event.altKey) {
          // One-line title: Enter moves on to the text instead of submitting.
          event.preventDefault();
          focusText();
        }
        return;
      }
      if (event.target === textInput && isSubmitKey(event)) {
        event.preventDefault();
        void submit();
      }
    });
    titleInput.addEventListener("blur", () => flushDraftNow());
    textInput.addEventListener("blur", () => flushDraftNow());
    root.addEventListener?.("pagehide", flushDraftNow);
    root.addEventListener?.("blur", flushDraftNow);
    document.addEventListener?.("visibilitychange", () => {
      if (document.hidden) flushDraftNow();
    });
    cancelBtn.addEventListener("click", () => {
      flushDraftNow();
      opts.onCancel?.();
    });

    return {
      form,
      tray,
      focus: focusText,
      sync,
      flushDraft: flushDraftNow,
      hasDraft,
      isSending: () => sending,
      clearFeedback: () => setFeedback(""),
    };
  }

  // ---------------------------------------------------------------------------
  // Thread File Browser: collapsible right sidebar (drawer on narrow screens)
  // browsing the selected thread's working directory.
  // ---------------------------------------------------------------------------

  const FILES_OPEN_STORAGE_KEY = "herdr-super-files-open";

  function formatFileSize(bytes) {
    const n = Number(bytes);
    if (!Number.isFinite(n) || n < 0) return "";
    if (n < 1024) return `${Math.round(n)} B`;
    if (n < 1024 * 1024) return `${(n / 1024).toFixed(n < 10 * 1024 ? 1 : 0)} KB`;
    if (n < 1024 * 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
    return `${(n / (1024 * 1024 * 1024)).toFixed(2)} GB`;
  }

  const CODE_LINE_TABLE_MAX_LINES = 1500;
  const CODE_LINE_MAX_CHARS = 8000;
  const MAX_FILE_BROWSER_CACHE = 64;

  function renderCodeLinesHTML(content) {
    const normalized = String(content ?? "").replace(/\r\n?/g, "\n");
    if (!normalized) {
      return '<div class="sv-fb-code-empty">空文件</div>';
    }
    const rawLines = normalized.split("\n");
    if (rawLines.length > 1 && rawLines[rawLines.length - 1] === "") rawLines.pop();
    let hasUltraLongLine = false;
    for (let i = 0; i < rawLines.length; i += 1) {
      if (rawLines[i].length > CODE_LINE_MAX_CHARS) {
        hasUltraLongLine = true;
        break;
      }
    }
    if (rawLines.length > CODE_LINE_TABLE_MAX_LINES || hasUltraLongLine) {
      return `<pre class="sv-fb-code-plain${hasUltraLongLine ? " is-wrapped" : ""}"><code>${escapeHTML(normalized)}</code></pre>`;
    }
    const rows = rawLines.map((line, idx) =>
      `<div class="sv-fb-code-line"><span class="sv-fb-ln" aria-hidden="true">${idx + 1}</span><span class="sv-fb-lc">${line ? escapeHTML(line) : " "}</span></div>`
    );
    return `<div class="sv-fb-code-view"><code>${rows.join("")}</code></div>`;
  }

  function fileBrowserUnavailableText(reason, info = {}) {
    const machine = String(info?.machine || "").trim();
    const pathText = String(info?.path || "").trim();
    if (reason === "remote_machine") {
      return {
        title: `远端主机目录${machine ? ` (${machine})` : ""}`,
        detail: "文件浏览器无法直接访问远端工作目录。",
      };
    }
    if (reason === "not_found" || reason === "invalid_root") {
      return {
        title: "工作目录不可访问",
        detail: pathText ? `目录不存在或不可读取：${shortCwd(pathText)}` : "该 Thread 关联的工作目录不存在或不可读取。",
      };
    }
    return {
      title: "暂无关联工作目录",
      detail: "该 Thread 尚未绑定工作目录。",
    };
  }

  function fileEntryIconName(entry) {
    if (entry?.directory) return "folder";
    switch (entry?.kind) {
      case "markdown": return "doc";
      case "image": return "image";
      case "code": return "code";
      default: return "file";
    }
  }

  function createFileBrowser(opts = {}) {
    const pane = opts.pane;
    const backdrop = opts.backdrop;
    const toggleBtn = opts.toggleBtn;
    const apiBase = typeof opts.apiBase === "string" && opts.apiBase ? opts.apiBase.replace(/\/+$/, "") : API_BASE;
    const fetchFn = typeof opts.fetch === "function"
      ? opts.fetch
      : (typeof fetch === "function" ? fetch : (typeof root.fetch === "function" ? root.fetch.bind(root) : null));
    const storage = opts.storage || null;
    const onUnauthorized = typeof opts.onUnauthorized === "function" ? opts.onUnauthorized : () => {};
    const onOpenChange = typeof opts.onOpenChange === "function" ? opts.onOpenChange : () => {};
    const isNarrow = typeof opts.isNarrow === "function"
      ? opts.isNarrow
      : () => Boolean(root.matchMedia?.("(max-width: 1100px)")?.matches);

    if (!pane) {
      return {
        open() {},
        close() {},
        toggle() {},
        isOpen: () => false,
        isDrawerOpen: () => false,
        isExpanded: () => false,
        closeExpanded() {},
        isEditorOpen: () => false,
        hasUnsavedEdits: () => false,
        confirmDiscardEdits: () => true,
        setThread() {},
        handleEscape: () => false,
        syncLayout() {},
      };
    }

    const state = {
      open: false,
      threadId: "",
      threadKey: "",
      currentPath: null, // null = thread cwd; string = path relative to the browsing boundary
      cwdRoot: null,
      dirCache: new Map(),
      dirEtags: new Map(),
      fileCache: new Map(),
      dirErrors: new Map(),
      loadingDirs: new Set(),
      selectedFile: "",
      preview: null, // { path, loading, error, data, mdMode: "render" | "source" }
      expandedModal: false,
      reqToken: 0,
      fileToken: 0,
    };

    let modalBackdrop = null;
    let modalHost = null;
    let focusEditorPending = false;
    let lastPaneSlot = "";
    let lastPaneLoading = false;
    let lastPaneSkippedForModal = false;
    const paneScrollBySlot = new Map();
    let lastModalSlot = "";
    let lastModalLoading = false;
    const modalScrollBySlot = new Map();

    function currentSlotKey() {
      if (!state.open || !state.threadId) return "";
      if (state.preview) {
        return `preview:${state.threadKey}|${state.preview.path}|${state.preview.mdMode || "render"}|${state.preview.editing ? "edit" : "view"}`;
      }
      return `tree:${state.threadKey}|${JSON.stringify(state.currentPath)}`;
    }

    function captureScrollSnapshot(host) {
      if (!host) return null;
      const bodyEl = host.querySelector?.(".sv-fb-preview-body");
      const codeEl = host.querySelector?.(".sv-fb-code-scroll");
      const treeEl = host.querySelector?.(".sv-fb-tree");
      if (!bodyEl && !codeEl && !treeEl) return null;
      return {
        bodyTop: bodyEl?.scrollTop || 0,
        bodyLeft: bodyEl?.scrollLeft || 0,
        codeTop: codeEl?.scrollTop || 0,
        codeLeft: codeEl?.scrollLeft || 0,
        treeTop: treeEl?.scrollTop || 0,
      };
    }

    function restoreScrollSnapshot(host, snap) {
      if (!host || !snap) return;
      const bodyEl = host.querySelector?.(".sv-fb-preview-body");
      const codeEl = host.querySelector?.(".sv-fb-code-scroll");
      const treeEl = host.querySelector?.(".sv-fb-tree");
      if (bodyEl) {
        bodyEl.scrollTop = snap.bodyTop;
        bodyEl.scrollLeft = snap.bodyLeft;
      }
      if (codeEl) {
        codeEl.scrollTop = snap.codeTop;
        codeEl.scrollLeft = snap.codeLeft;
      }
      if (treeEl) treeEl.scrollTop = snap.treeTop;
    }

    function persistOpen(nextOpen) {
      if (isNarrow()) return;
      try { storage?.setItem?.(FILES_OPEN_STORAGE_KEY, nextOpen ? "1" : "0"); } catch { /* ignore */ }
    }

    function readPersistedOpen() {
      if (isNarrow()) return false;
      try { return storage?.getItem?.(FILES_OPEN_STORAGE_KEY) === "1"; } catch { return false; }
    }

    function pruneDirEtags() {
      if (state.dirEtags.size <= MAX_FILE_BROWSER_CACHE) return;
      for (const ek of state.dirEtags.keys()) {
        if (!state.dirCache.has(ek)) state.dirEtags.delete(ek);
      }
    }

    function syncButtonAndBackdrop() {
      const visible = state.open && Boolean(state.threadId);
      pane.hidden = !visible;
      pane.dataset.mode = state.preview ? "preview" : "tree";
      if (backdrop) backdrop.hidden = !(visible && isNarrow());
      if (toggleBtn) {
        toggleBtn.setAttribute("aria-pressed", String(visible));
        toggleBtn.title = visible ? "收起文件浏览器" : "打开文件浏览器";
      }
      onOpenChange(visible);
    }

    function closeExpandedModal() {
      if (!state.expandedModal) return false;
      if (state.preview?.editor) {
        state.preview.draftContent = String(state.preview.editor.value ?? "");
        focusEditorPending = state.preview.editing;
      }
      state.expandedModal = false;
      if (modalBackdrop) {
        modalBackdrop.remove();
        modalBackdrop = null;
        modalHost = null;
      }
      render();
      return true;
    }

    function isEditablePreviewData(data) {
      return Boolean(
        data &&
        data.kind !== "image" &&
        data.kind !== "binary" &&
        data.kind !== "too_large" &&
        typeof data.content === "string"
      );
    }

    function invalidateDirCache() {
      state.dirCache.clear();
      state.dirEtags.clear();
      state.dirErrors.clear();
    }

    function syncPreviewChrome(preview = state.preview) {
      if (!preview) return;
      syncEditControlsChrome(preview.controlsHost || null, preview, {
        extraHideOnEdit: preview.extraHideOnEdit || [],
        showSaved: false,
      });
    }

    function hasUnsavedPreviewEdits() {
      const p = state.preview;
      return Boolean(state.threadId && p && p.editing && (p.saving || isDrawerDirty(p)));
    }

    function confirmDiscardPreviewEdits() {
      const p = state.preview;
      if (!p || !p.editing) return true;
      if (p.saving) return false;
      if (isDrawerDirty(p) && !confirmDiscardReportChanges()) return false;
      return cancelPreviewEdit({ force: true });
    }

    function enterPreviewEdit() {
      const p = state.preview;
      if (!p || p.loading || p.error || !isEditablePreviewData(p.data) || p.writable !== true || p.editing || p.saving) {
        return false;
      }
      root.clearTimeout?.(p.savedTimer);
      p.savedTimer = 0;
      p.savedUntil = 0;
      p.editing = true;
      p.conflict = false;
      p.draftContent = p.content;
      p.statusText = "编辑中";
      p.statusTone = "";
      focusEditorPending = true;
      render();
      return true;
    }

    function cancelPreviewEdit({ force = false } = {}) {
      const p = state.preview;
      if (!p || !p.editing) return true;
      if (p.saving) return false;
      if (p.editor) p.draftContent = String(p.editor.value ?? "");
      if (!force && isDrawerDirty(p) && !confirmDiscardReportChanges()) return false;
      const hadConflict = Boolean(p.conflict);
      const reloadPath = p.path;
      p.editing = false;
      p.conflict = false;
      p.draftContent = p.content;
      p.editor = null;
      p.statusEl = null;
      p.statusText = "";
      p.statusTone = "";
      focusEditorPending = false;
      render();
      if (hadConflict && reloadPath) {
        void openFile(reloadPath, { force: true });
      }
      return true;
    }

    async function savePreviewEdit() {
      const p = state.preview;
      if (!fetchFn || !state.threadId || !p || !p.editing || p.saving) return false;
      if (p.editor) p.draftContent = String(p.editor.value ?? "");
      const nextContent = String(p.draftContent ?? "");
      if (nextContent === p.content) {
        p.editing = false;
        p.conflict = false;
        p.editor = null;
        p.statusEl = null;
        p.statusText = "";
        p.statusTone = "";
        focusEditorPending = false;
        render();
        return true;
      }
      const reqThreadKey = state.threadKey;
      const url = `${apiBase}/threads/${encodeURIComponent(state.threadId)}/file`;
      const payload = {
        scope: "cwd",
        base: "boundary",
        path: p.path,
        content: nextContent,
        version: p.version || "",
      };
      p.saving = true;
      if (p.editor) p.editor.readOnly = true;
      setEditorStatus(p, "正在保存…");
      syncPreviewChrome(p);
      try {
        const resp = await fetchWithTimeout(fetchFn, url, {
          method: "PUT",
          credentials: "same-origin",
          cache: "no-store",
          headers: { "Content-Type": "application/json; charset=utf-8" },
          body: JSON.stringify(payload),
        }, 30000);
        if (state.preview !== p || state.threadKey !== reqThreadKey) return false;
        if (resp.status === 401) {
          p.saving = false;
          if (p.editor) p.editor.readOnly = false;
          setEditorStatus(p, "登录已过期，请重新登录", "error");
          syncPreviewChrome(p);
          onUnauthorized();
          return false;
        }
        if (!resp.ok) {
          const msg = (await resp.text().catch(() => "")).trim() || `保存失败 (${resp.status})`;
          if (resp.status === 409) {
            p.conflict = true;
            state.fileCache.delete(p.path);
          }
          p.saving = false;
          if (p.editor) p.editor.readOnly = false;
          setEditorStatus(p, `保存失败：${msg}`, "error");
          syncPreviewChrome(p);
          return false;
        }
        const etag = resp.headers?.get?.("etag") || "";
        const data = await resp.json();
        if (state.preview !== p || state.threadKey !== reqThreadKey) return false;
        const mergedData = { ...(p.data || {}), ...(data && typeof data === "object" ? data : {}) };
        const savedContent = typeof mergedData.content === "string" ? mergedData.content : nextContent;
        mergedData.content = savedContent;
        p.data = mergedData;
        p.content = savedContent;
        p.draftContent = savedContent;
        p.version = typeof mergedData.version === "string" ? mergedData.version : p.version;
        p.writable = typeof mergedData.writable === "boolean" ? mergedData.writable : true;
        p.readonlyReason = typeof mergedData.readonly_reason === "string" ? mergedData.readonly_reason : "";
        p.saving = false;
        p.editing = false;
        p.conflict = false;
        p.editor = null;
        p.statusEl = null;
        p.statusText = "";
        p.statusTone = "";
        focusEditorPending = false;
        lruSet(state.fileCache, p.path, { data: mergedData, etag }, MAX_FILE_BROWSER_CACHE);
        invalidateDirCache();
        p.savedUntil = Date.now() + 2000;
        render();
        flashReportSaved(p, () => {
          if (state.preview === p) syncPreviewChrome(p);
        });
        return true;
      } catch {
        if (state.preview !== p || state.threadKey !== reqThreadKey) return false;
        p.saving = false;
        if (p.editor) p.editor.readOnly = false;
        setEditorStatus(p, "保存失败：网络异常，请重试（内容已保留）", "error");
        syncPreviewChrome(p);
        return false;
      }
    }

    function resetThreadData(nextId, nextKey) {
      root.clearTimeout?.(state.preview?.savedTimer);
      closeExpandedModal();
      focusEditorPending = false;
      state.threadId = nextId;
      state.threadKey = nextKey;
      state.currentPath = null;
      state.cwdRoot = null;
      invalidateDirCache();
      state.fileCache.clear();
      state.loadingDirs.clear();
      state.selectedFile = "";
      state.preview = null;
      state.reqToken += 1;
      state.fileToken += 1;
      lastPaneSlot = "";
      lastPaneLoading = false;
      lastPaneSkippedForModal = false;
      paneScrollBySlot.clear();
      lastModalSlot = "";
      lastModalLoading = false;
      modalScrollBySlot.clear();
    }

    async function fetchDirectory(relPath = null, { force = false } = {}) {
      if (!fetchFn || !state.threadId) return;
      const key = relPath;
      if (!force && state.dirCache.has(key)) {
        const cached = state.dirCache.get(key);
        lruSet(state.dirCache, key, cached, MAX_FILE_BROWSER_CACHE);
        if (relPath === null && cached?.available !== false && typeof cached?.path === "string" && state.currentPath === null) {
          state.currentPath = cached.path;
        }
        render();
        return;
      }
      const prevData = state.dirCache.get(key) || null;
      const prevEtag = prevData ? (state.dirEtags.get(key) || "") : "";
      const token = state.reqToken;
      state.loadingDirs.add(key);
      state.dirErrors.delete(key);
      render();
      try {
        const params = new URLSearchParams({ scope: "cwd", base: "boundary" });
        if (relPath !== null) params.set("path", relPath);
        const url = `${apiBase}/threads/${encodeURIComponent(state.threadId)}/files?${params.toString()}`;
        const reqOpts = { cache: "no-store", credentials: "same-origin" };
        if (prevEtag) reqOpts.headers = { "If-None-Match": prevEtag };
        const resp = await fetchFn(url, reqOpts);
        if (token !== state.reqToken) return;
        if (resp.status === 401) {
          onUnauthorized();
          return;
        }
        if (resp.status === 304 && prevData) {
          lruSet(state.dirCache, key, prevData, MAX_FILE_BROWSER_CACHE);
          if (relPath === null && prevData.available !== false && typeof prevData.path === "string" && state.currentPath === null) {
            state.currentPath = prevData.path;
          }
          return;
        }
        if (!resp.ok) {
          const msg = (await resp.text().catch(() => "")).trim() || `加载目录失败 (${resp.status})`;
          state.dirErrors.set(key, msg);
          return;
        }
        const etag = resp.headers?.get?.("etag") || "";
        const data = await resp.json();
        if (token !== state.reqToken) return;
        if (data?.roots?.cwd) state.cwdRoot = data.roots.cwd;
        lruSet(state.dirCache, key, data, MAX_FILE_BROWSER_CACHE);
        if (etag) state.dirEtags.set(key, etag);
        else state.dirEtags.delete(key);
        if (data?.available !== false && typeof data?.path === "string") {
          const resolvedKey = data.path;
          lruSet(state.dirCache, resolvedKey, data, MAX_FILE_BROWSER_CACHE);
          if (etag) state.dirEtags.set(resolvedKey, etag);
          else state.dirEtags.delete(resolvedKey);
          if (relPath === null && state.currentPath === null) {
            state.currentPath = data.path;
          }
        }
        pruneDirEtags();
      } catch {
        if (token !== state.reqToken) return;
        state.dirErrors.set(key, "网络异常，无法读取目录");
      } finally {
        state.loadingDirs.delete(key);
        if (token === state.reqToken) render();
      }
    }

    function navigateToDir(nextRelPath) {
      if (!confirmDiscardPreviewEdits()) return false;
      closeExpandedModal();
      state.preview = null;
      state.selectedFile = "";
      state.currentPath = nextRelPath === undefined ? null : nextRelPath;
      render();
      void fetchDirectory(state.currentPath, { force: false });
      return true;
    }

    async function openFile(relPath, { force = false } = {}) {
      if (!fetchFn || !state.threadId || !relPath) return;
      if (!force && state.preview && state.preview.path === relPath && (state.preview.data || state.preview.editing)) {
        state.selectedFile = relPath;
        render();
        return;
      }
      if (!confirmDiscardPreviewEdits()) return;
      root.clearTimeout?.(state.preview?.savedTimer);
      focusEditorPending = false;
      const cachedFile = state.fileCache.get(relPath) || null;
      const token = ++state.fileToken;
      state.selectedFile = relPath;
      state.preview = {
        path: relPath,
        loading: true,
        error: "",
        data: null,
        mdMode: "render",
        content: "",
        draftContent: "",
        version: "",
        writable: null,
        readonlyReason: "",
        editing: false,
        saving: false,
        conflict: false,
        editor: null,
        statusEl: null,
        statusText: "",
        statusTone: "",
        savedUntil: 0,
        savedTimer: 0,
        roTag: null,
        savedTag: null,
        editBtn: null,
        cancelBtn: null,
        saveBtn: null,
        controlsHost: null,
        extraHideOnEdit: [],
      };
      render();
      const applyFileData = (data) => {
        const editable = isEditablePreviewData(data);
        const content = typeof data?.content === "string" ? data.content : "";
        state.preview = {
          ...state.preview,
          loading: false,
          error: "",
          data,
          content,
          draftContent: content,
          version: typeof data?.version === "string" ? data.version : "",
          writable: editable && typeof data?.writable === "boolean" ? data.writable : null,
          readonlyReason: typeof data?.readonly_reason === "string" ? data.readonly_reason : "",
          editing: false,
          saving: false,
          conflict: false,
          editor: null,
          statusEl: null,
          statusText: "",
          statusTone: "",
        };
      };
      try {
        const params = new URLSearchParams({ scope: "cwd", base: "boundary", path: relPath });
        const url = `${apiBase}/threads/${encodeURIComponent(state.threadId)}/file?${params.toString()}`;
        const reqOpts = { cache: "no-store", credentials: "same-origin" };
        if (cachedFile?.etag) reqOpts.headers = { "If-None-Match": cachedFile.etag };
        const resp = await fetchFn(url, reqOpts);
        if (token !== state.fileToken) return;
        if (resp.status === 401) {
          onUnauthorized();
          return;
        }
        if (resp.status === 304 && cachedFile?.data) {
          lruSet(state.fileCache, relPath, cachedFile, MAX_FILE_BROWSER_CACHE);
          applyFileData(cachedFile.data);
          render();
          return;
        }
        if (!resp.ok) {
          const msg = (await resp.text().catch(() => "")).trim() || `读取文件失败 (${resp.status})`;
          state.preview = { ...state.preview, loading: false, error: msg };
          render();
          return;
        }
        const etag = resp.headers?.get?.("etag") || "";
        const data = await resp.json();
        if (token !== state.fileToken) return;
        lruSet(state.fileCache, relPath, { data, etag }, MAX_FILE_BROWSER_CACHE);
        applyFileData(data);
        render();
      } catch {
        if (token !== state.fileToken) return;
        state.preview = { ...state.preview, loading: false, error: "网络异常，无法读取文件" };
        render();
      }
    }

    function refreshCurrent() {
      if (state.preview?.editing && !confirmDiscardPreviewEdits()) return;
      for (const key of state.dirCache.keys()) {
        if (key !== state.currentPath) {
          state.dirCache.delete(key);
          state.dirEtags.delete(key);
        }
      }
      state.dirErrors.clear();
      void fetchDirectory(state.currentPath, { force: true });
      if (state.preview?.path) {
        void openFile(state.preview.path, { force: true });
      }
    }

    function currentDirData() {
      const key = state.currentPath;
      if (state.dirCache.has(key)) return state.dirCache.get(key);
      return state.dirCache.get(null) || null;
    }

    function renderDirectoryList(container) {
      const key = state.currentPath;
      if (state.loadingDirs.has(key) && !state.dirCache.has(key)) {
        container.appendChild(el("div", "sv-fb-tree-note", "加载中…"));
        return;
      }
      const err = state.dirErrors.get(key);
      if (err) {
        container.appendChild(el("div", "sv-fb-tree-note is-error", err));
        return;
      }
      const data = state.dirCache.get(key);
      if (!data) return;

      if (data.available === false) {
        const info = fileBrowserUnavailableText(data.reason, {
          machine: data.machine,
          path: data.root_path,
        });
        const empty = el("div", "sv-fb-empty");
        empty.insertAdjacentHTML("beforeend", `<span class="sv-fb-empty-ico">${icon("folder")}</span>`);
        empty.appendChild(el("p", "sv-fb-empty-title", info.title));
        empty.appendChild(el("p", "sv-fb-empty-detail", info.detail));
        container.appendChild(empty);
        return;
      }

      const canGoUp = Boolean(data.can_go_up);
      if (canGoUp) {
        const parentRel = typeof data.parent_path === "string" ? data.parent_path : "";
        const parentRow = el("button", "sv-fb-row is-dir");
        parentRow.type = "button";
        parentRow.dataset.parentNav = "true";
        parentRow.dataset.path = parentRel;
        parentRow.dataset.kind = "dir";
        parentRow.title = "..";
        parentRow.insertAdjacentHTML("beforeend", icon("folder", "sv-fb-entry-ico"));
        parentRow.appendChild(el("span", "sv-fb-entry-name", ".."));
        parentRow.insertAdjacentHTML("beforeend", icon("chevron", "sv-fb-dir-arrow"));
        parentRow.addEventListener("click", () => navigateToDir(parentRel));
        container.appendChild(parentRow);
      }

      const entries = Array.isArray(data.entries) ? data.entries : [];
      if (!entries.length) {
        if (!canGoUp) {
          const empty = el("div", "sv-fb-empty");
          empty.appendChild(el("p", "sv-fb-empty-title", "目录为空"));
          container.appendChild(empty);
        } else {
          container.appendChild(el("div", "sv-fb-tree-note", "空目录"));
        }
        return;
      }

      for (const entry of entries) {
        const row = el("button", `sv-fb-row${entry.directory ? " is-dir" : " is-file"}`);
        row.type = "button";
        row.dataset.path = entry.path;
        row.dataset.kind = entry.kind || (entry.directory ? "dir" : "text");
        row.title = entry.path;

        if (entry.directory) {
          row.insertAdjacentHTML(
            "beforeend",
            `${icon("folder", "sv-fb-entry-ico")}`
          );
          row.appendChild(el("span", "sv-fb-entry-name", entry.name));
          row.insertAdjacentHTML("beforeend", icon("chevron", "sv-fb-dir-arrow"));
          row.addEventListener("click", () => navigateToDir(entry.path));
          container.appendChild(row);
        } else {
          if (state.selectedFile === entry.path) row.classList.add("is-selected");
          row.insertAdjacentHTML(
            "beforeend",
            `${icon(fileEntryIconName(entry), "sv-fb-entry-ico")}`
          );
          row.appendChild(el("span", "sv-fb-entry-name", entry.name));
          const sizeText = formatFileSize(entry.size);
          if (sizeText) row.appendChild(el("span", "sv-fb-entry-size", sizeText));
          row.addEventListener("click", () => void openFile(entry.path));
          container.appendChild(row);
        }
      }

      if (data.truncated) {
        const total = Number(data.total_entries) || entries.length;
        container.appendChild(el("div", "sv-fb-tree-note is-truncated", `仅展示前 ${entries.length} 项（共 ${total} 项）`));
      }
    }

    function buildPreviewBody(preview, hostBody) {
      hostBody.innerHTML = "";
      if (preview.loading) {
        hostBody.appendChild(el("div", "sv-fb-empty", "正在加载文件…"));
        return;
      }
      if (preview.error) {
        const box = el("div", "sv-fb-empty");
        box.insertAdjacentHTML("beforeend", `<span class="sv-fb-empty-ico is-error">${icon("alert")}</span>`);
        box.appendChild(el("p", "sv-fb-empty-title", "无法预览文件"));
        box.appendChild(el("p", "sv-fb-empty-detail", preview.error));
        hostBody.appendChild(box);
        return;
      }
      const data = preview.data;
      if (!data) return;

      if (data.kind === "binary" || data.kind === "too_large") {
        const box = el("div", "sv-fb-empty");
        box.insertAdjacentHTML("beforeend", `<span class="sv-fb-empty-ico">${icon("file")}</span>`);
        box.appendChild(el("p", "sv-fb-empty-title", data.kind === "too_large" ? "文件过大，暂不直接预览" : "二进制文件不支持文本预览"));
        const details = [formatFileSize(data.size), data.mime, data.message].filter(Boolean).join(" · ");
        box.appendChild(el("p", "sv-fb-empty-detail", details));
        hostBody.appendChild(box);
        return;
      }

      if (data.kind === "image" && data.raw_url) {
        const wrap = el("div", "sv-fb-img-wrap sv-media-scope");
        const link = el("a", "sv-fb-img-link");
        link.href = data.raw_url;
        link.target = "_blank";
        link.rel = "noopener";
        link.dataset.svImg = data.abs_path || data.path;
        link.dataset.svImgSrc = data.raw_url;
        link.dataset.svImgCap = data.name || baseName(data.path);
        link.title = "点击全屏缩放查看";

        const img = document.createElement("img");
        img.className = "sv-fb-img-el";
        img.src = data.raw_url;
        img.alt = data.name || baseName(data.path);
        img.decoding = "async";
        const dimEl = el("div", "sv-fb-img-meta", [formatFileSize(data.size), data.mime].filter(Boolean).join(" · "));
        img.addEventListener("load", () => {
          if (img.naturalWidth > 0 && img.naturalHeight > 0) {
            dimEl.textContent = [`${img.naturalWidth} × ${img.naturalHeight}`, formatFileSize(data.size), data.mime].filter(Boolean).join(" · ");
          }
        }, { once: true });
        link.appendChild(img);
        wrap.appendChild(link);
        wrap.appendChild(dimEl);
        wrap.appendChild(el("div", "sv-fb-img-hint", "点击图片可全屏缩放"));
        hostBody.appendChild(wrap);
        hydrateMedia(wrap);
        return;
      }

      if (preview.editing && isEditablePreviewData(data)) {
        const draft = typeof preview.draftContent === "string" ? preview.draftContent : (preview.content || "");
        const dirty = draft !== preview.content;
        const statusText = preview.statusText || (preview.saving ? "正在保存…" : (dirty ? "有未保存修改" : "编辑中"));
        const statusTone = preview.statusTone || (!preview.saving && dirty ? "warn" : "");
        const mounted = mountInlineTextEditor(hostBody, {
          value: draft,
          readOnly: preview.saving,
          statusText,
          statusTone,
          focus: focusEditorPending,
          onSync: (ed) => {
            if (!preview.editing || preview.saving) return;
            preview.draftContent = String(ed.value ?? "");
            if (isDrawerDirty(preview)) setEditorStatus(preview, "有未保存修改", "warn");
            else setEditorStatus(preview, "编辑中");
            syncPreviewChrome(preview);
          },
          onSave: () => savePreviewEdit(),
          onCancel: () => cancelPreviewEdit(),
        });
        focusEditorPending = false;
        preview.editor = mounted.editor;
        preview.statusEl = mounted.statusEl;
        syncPreviewChrome(preview);
        return;
      }

      if (data.kind === "markdown" && preview.mdMode !== "source") {
        const mdWrap = el("div", "sv-md sv-fb-md sv-media-scope");
        mdWrap.innerHTML = renderSafeMarkdown(data.content || "", { baseDir: data.base_dir || "", lazy: true });
        hydrateMedia(mdWrap);
        hydrateCode(mdWrap);
        bindExternalLinks(mdWrap);
        hostBody.appendChild(mdWrap);
        return;
      }

      const codeWrap = el("div", "sv-fb-code-scroll");
      codeWrap.innerHTML = renderCodeLinesHTML(data.content || "");
      hostBody.appendChild(codeWrap);
    }

    function buildPreviewHeader(preview, { inModal = false, container = null, active = true } = {}) {
      const header = el("div", "sv-fb-preview-head");
      const topRow = el("div", "sv-fb-preview-top");

      if (!inModal) {
        const backBtn = el("button", "sv-icon-btn sv-fb-back-btn");
        backBtn.type = "button";
        backBtn.innerHTML = `${icon("back")}<span>目录</span>`;
        backBtn.title = "返回目录树";
        backBtn.addEventListener("click", () => {
          if (!confirmDiscardPreviewEdits()) return;
          closeExpandedModal();
          state.preview = null;
          render();
          void fetchDirectory(state.currentPath, { force: false });
        });
        topRow.appendChild(backBtn);
      }

      const titleWrap = el("div", "sv-fb-preview-titles");
      const name = preview.data?.name || baseName(preview.path);
      const nameEl = el("span", "sv-fb-preview-name", name);
      nameEl.title = preview.data?.abs_path || preview.path;
      titleWrap.appendChild(nameEl);
      topRow.appendChild(titleWrap);

      const actions = el("div", "sv-fb-preview-actions");
      const extraHideOnEdit = [];
      let editControls = null;
      if (!preview.loading && !preview.error && isEditablePreviewData(preview.data)) {
        editControls = createFileEditControls({
          onEdit: () => enterPreviewEdit(),
          onCancel: () => cancelPreviewEdit(),
          onSave: () => savePreviewEdit(),
        });
        actions.appendChild(editControls.roTag);
        actions.appendChild(editControls.savedTag);
        actions.appendChild(editControls.editBtn);
        actions.appendChild(editControls.cancelBtn);
        actions.appendChild(editControls.saveBtn);
      }

      if (preview.data?.kind === "markdown") {
        const modeBtn = el("button", "sv-icon-btn sv-fb-mode-btn", preview.mdMode === "source" ? "预览" : "源码");
        modeBtn.type = "button";
        modeBtn.title = preview.mdMode === "source" ? "切换为 Markdown 渲染视图" : "查看 Markdown 源码";
        modeBtn.addEventListener("click", () => {
          preview.mdMode = preview.mdMode === "source" ? "render" : "source";
          render();
        });
        extraHideOnEdit.push(modeBtn);
        actions.appendChild(modeBtn);
      }

      const copyTarget = preview.data?.abs_path || preview.path;
      if (copyTarget) {
        const copyBtn = el("button", "sv-icon-btn sv-fb-copy-btn");
        copyBtn.type = "button";
        copyBtn.innerHTML = icon("copy");
        copyBtn.title = "复制文件路径";
        copyBtn.setAttribute("aria-label", "复制文件路径");
        copyBtn.addEventListener("click", async () => {
          const ok = await copyText(copyTarget);
          copyBtn.innerHTML = icon(ok ? "check" : "copy");
          copyBtn.classList.toggle("is-done", ok);
          root.setTimeout?.(() => {
            copyBtn.innerHTML = icon("copy");
            copyBtn.classList.remove("is-done");
          }, 1400);
        });
        extraHideOnEdit.push(copyBtn);
        actions.appendChild(copyBtn);
      }

      const expandBtn = el("button", "sv-icon-btn sv-fb-expand-btn");
      expandBtn.type = "button";
      expandBtn.innerHTML = icon(inModal ? "shrink" : "expand");
      expandBtn.title = inModal ? "退出宽屏预览" : "宽屏预览";
      expandBtn.setAttribute("aria-label", expandBtn.title);
      expandBtn.addEventListener("click", () => {
        if (inModal) closeExpandedModal();
        else {
          if (preview.editor) preview.draftContent = String(preview.editor.value ?? "");
          focusEditorPending = Boolean(preview.editing);
          state.expandedModal = true;
          render();
        }
      });
      actions.appendChild(expandBtn);

      if (inModal) {
        const closeBtn = el("button", "sv-icon-btn");
        closeBtn.type = "button";
        closeBtn.innerHTML = icon("close");
        closeBtn.title = "关闭 (Esc)";
        closeBtn.setAttribute("aria-label", "关闭");
        closeBtn.addEventListener("click", () => closeExpandedModal());
        actions.appendChild(closeBtn);
      }

      if (active) {
        preview.roTag = editControls?.roTag || null;
        preview.savedTag = editControls?.savedTag || null;
        preview.editBtn = editControls?.editBtn || null;
        preview.cancelBtn = editControls?.cancelBtn || null;
        preview.saveBtn = editControls?.saveBtn || null;
        preview.controlsHost = container || null;
        preview.extraHideOnEdit = extraHideOnEdit;
        syncEditControlsChrome(container || null, preview, { extraHideOnEdit, showSaved: false });
      }

      topRow.appendChild(actions);
      header.appendChild(topRow);

      const metaRow = el("div", "sv-fb-preview-meta");
      const relEl = el("span", "sv-fb-preview-rel", preview.path);
      relEl.title = preview.data?.abs_path || preview.path;
      metaRow.appendChild(relEl);
      if (preview.data) {
        const badges = [];
        if (preview.data.lang) badges.push(preview.data.lang.toUpperCase());
        else if (preview.data.ext) badges.push(preview.data.ext.toUpperCase());
        if (typeof preview.data.line_count === "number" && preview.data.kind !== "image" && preview.data.kind !== "binary" && preview.data.kind !== "too_large") {
          badges.push(`${preview.data.line_count} 行`);
        }
        const sz = formatFileSize(preview.data.size);
        if (sz) badges.push(sz);
        if (badges.length) metaRow.appendChild(el("span", "sv-fb-preview-stats", badges.join(" · ")));
      }
      header.appendChild(metaRow);
      return header;
    }

    function syncExpandedModal() {
      if (!state.expandedModal || !state.preview || !document.body) {
        if (modalBackdrop) {
          modalBackdrop.remove();
          modalBackdrop = null;
          modalHost = null;
        }
        lastModalSlot = "";
        lastModalLoading = false;
        return;
      }
      const slot = currentSlotKey();
      const loading = Boolean(state.preview?.loading);
      if (modalHost && !lastModalLoading && lastModalSlot) {
        const snap = captureScrollSnapshot(modalHost);
        if (snap) lruSet(modalScrollBySlot, lastModalSlot, snap, MAX_FILE_BROWSER_CACHE);
      }
      if (!modalBackdrop) {
        modalBackdrop = el("div", "sv-fb-modal-backdrop");
        modalHost = el("div", "sv-fb-modal");
        modalHost.setAttribute("role", "dialog");
        modalHost.setAttribute("aria-modal", "true");
        modalHost.setAttribute("aria-label", "文件预览");
        modalBackdrop.addEventListener("click", (ev) => {
          if (ev.target === modalBackdrop) closeExpandedModal();
        });
        modalBackdrop.appendChild(modalHost);
        document.body.appendChild(modalBackdrop);
      }
      if (modalHost && state.preview?.editor && modalHost.contains?.(state.preview.editor)) {
        state.preview.draftContent = String(state.preview.editor.value ?? "");
      }
      modalHost.innerHTML = "";
      modalHost.appendChild(buildPreviewHeader(state.preview, { inModal: true, container: modalHost, active: true }));
      const body = el("div", "sv-fb-preview-body");
      buildPreviewBody(state.preview, body);
      modalHost.appendChild(body);
      if (!loading && slot === lastModalSlot) {
        restoreScrollSnapshot(modalHost, modalScrollBySlot.get(slot));
      }
      if (!loading) lastModalSlot = slot;
      lastModalLoading = loading;
    }

    function render() {
      syncButtonAndBackdrop();
      if (!state.open || !state.threadId) {
        closeExpandedModal();
        lastPaneSlot = "";
        lastPaneLoading = false;
        return;
      }

      const slot = currentSlotKey();
      const loading = Boolean(state.preview?.loading);
      if (!lastPaneLoading && !lastPaneSkippedForModal && lastPaneSlot) {
        const snap = captureScrollSnapshot(pane);
        if (snap) lruSet(paneScrollBySlot, lastPaneSlot, snap, MAX_FILE_BROWSER_CACHE);
      }
      if (state.preview?.editor && pane.contains?.(state.preview.editor)) {
        state.preview.draftContent = String(state.preview.editor.value ?? "");
      }

      pane.innerHTML = "";

      const head = el("div", "sv-fb-head");
      const tools = el("div", "sv-fb-tools");
      const curData = currentDirData();

      const refreshBtn = el("button", "sv-icon-btn");
      refreshBtn.type = "button";
      refreshBtn.innerHTML = icon("refresh");
      refreshBtn.title = "刷新目录";
      refreshBtn.setAttribute("aria-label", "刷新目录");
      refreshBtn.addEventListener("click", () => refreshCurrent());
      tools.appendChild(refreshBtn);

      const closeBtn = el("button", "sv-icon-btn");
      closeBtn.type = "button";
      closeBtn.innerHTML = icon("close");
      closeBtn.title = "收起文件浏览器";
      closeBtn.setAttribute("aria-label", "收起文件浏览器");
      closeBtn.addEventListener("click", () => close(true));
      tools.appendChild(closeBtn);

      const curRoot = state.cwdRoot;
      const rawCurrentPath = curData?.current_path || curRoot?.path || curData?.root_path || "";
      if (rawCurrentPath) {
        const displayPath = shortCwd(rawCurrentPath, curRoot?.machine);
        const pathBtn = el("button", "sv-fb-path-btn", displayPath);
        pathBtn.type = "button";
        pathBtn.title = `${rawCurrentPath}（点击复制路径）`;
        pathBtn.addEventListener("click", async () => {
          const ok = await copyText(rawCurrentPath);
          if (!ok) return;
          const prev = pathBtn.textContent;
          pathBtn.textContent = "已复制路径";
          pathBtn.classList.add("is-done");
          root.setTimeout?.(() => {
            pathBtn.textContent = prev;
            pathBtn.classList.remove("is-done");
          }, 1200);
        });
        head.appendChild(pathBtn);

        const defaultPath = typeof curData?.default_path === "string"
          ? curData.default_path
          : (typeof curRoot?.default_path === "string" ? curRoot.default_path : "");
        if (curData?.available !== false && typeof curData?.path === "string" && curData.path !== defaultPath) {
          const resetBtn = el("button", "sv-fb-reset-btn", "工作目录");
          resetBtn.type = "button";
          resetBtn.title = "回到当前 Thread 工作目录";
          resetBtn.addEventListener("click", () => navigateToDir(defaultPath));
          head.appendChild(resetBtn);
        }
      } else {
        head.appendChild(el("span", "sv-fb-title", "工作目录"));
      }
      head.appendChild(tools);
      pane.appendChild(head);

      const skipSidebarPreviewBody = Boolean(state.expandedModal && state.preview);
      if (state.preview) {
        const previewWrap = el("div", "sv-fb-preview");
        previewWrap.appendChild(buildPreviewHeader(state.preview, {
          inModal: false,
          container: previewWrap,
          active: !skipSidebarPreviewBody,
        }));
        const body = el("div", "sv-fb-preview-body");
        if (skipSidebarPreviewBody) {
          body.dataset.deferred = "modal";
        } else {
          buildPreviewBody(state.preview, body);
        }
        previewWrap.appendChild(body);
        pane.appendChild(previewWrap);
      } else {
        const tree = el("div", "sv-fb-tree");
        tree.setAttribute("role", "list");
        renderDirectoryList(tree);
        pane.appendChild(tree);
      }

      if (!skipSidebarPreviewBody && !loading && slot === lastPaneSlot) {
        restoreScrollSnapshot(pane, paneScrollBySlot.get(slot));
      }
      if (!loading) lastPaneSlot = slot;
      lastPaneLoading = loading;
      lastPaneSkippedForModal = skipSidebarPreviewBody;

      syncExpandedModal();
    }

    function open(persist = true) {
      if (!state.threadId) return;
      state.open = true;
      if (persist) persistOpen(true);
      render();
      void fetchDirectory(state.currentPath, { force: false });
    }

    function close(persist = true) {
      closeExpandedModal();
      if (!state.open) return;
      state.open = false;
      if (persist) persistOpen(false);
      syncButtonAndBackdrop();
    }

    function toggle() {
      if (state.open) close(true);
      else open(true);
    }

    function setThread(thread) {
      const nextId = thread?.id || "";
      const nextKey = nextId
        ? `${nextId}|${thread?.runtime?.cwd || ""}|${thread?.runtime?.machine || ""}`
        : "";
      if (!nextId) {
        if (!state.threadId && !state.open && !pane.innerHTML) return;
        resetThreadData("", "");
        syncButtonAndBackdrop();
        return;
      }
      if (nextKey === state.threadKey) {
        // Polling / SSE / markRead call renderDetail -> setThread() repeatedly for
        // the unchanged thread/workspace: keep live DOM and preview scroll intact.
        return;
      }
      const wasOpen = state.open || (!state.threadId && readPersistedOpen());
      resetThreadData(nextId, nextKey);
      state.open = wasOpen;
      syncButtonAndBackdrop();
      if (state.open) {
        render();
        void fetchDirectory(state.currentPath, { force: false });
      }
    }

    function handleEscape() {
      if (state.preview?.editing) {
        cancelPreviewEdit();
        return true;
      }
      if (closeExpandedModal()) return true;
      if (!state.open) return false;
      if (isNarrow()) {
        if (state.preview) {
          if (!confirmDiscardPreviewEdits()) return true;
          state.preview = null;
          render();
          void fetchDirectory(state.currentPath, { force: false });
          return true;
        }
        close(false);
        return true;
      }
      if (state.preview && pane.contains?.(document.activeElement)) {
        if (!confirmDiscardPreviewEdits()) return true;
        state.preview = null;
        render();
        void fetchDirectory(state.currentPath, { force: false });
        return true;
      }
      return false;
    }

    toggleBtn?.addEventListener("click", () => toggle());
    backdrop?.addEventListener("click", () => close(false));

    return {
      open,
      close,
      toggle,
      openFile,
      refresh: refreshCurrent,
      isOpen: () => state.open && Boolean(state.threadId),
      isDrawerOpen: () => state.open && Boolean(state.threadId) && isNarrow(),
      isExpanded: () => state.expandedModal,
      closeExpanded: closeExpandedModal,
      isEditorOpen: () => Boolean(state.open && state.threadId && state.preview?.editing),
      hasUnsavedEdits: hasUnsavedPreviewEdits,
      confirmDiscardEdits: confirmDiscardPreviewEdits,
      setThread,
      handleEscape,
      syncLayout: () => syncButtonAndBackdrop(),
    };
  }

  Object.assign(api, {
    icon,
    el,
    applyTheme,
    hydrateMedia,
    openImageViewer,
    closeImageViewer,
    isImageViewerOpen,
    openLinkDialog,
    closeLinkDialog,
    isLinkDialogOpen,
    bindExternalLinks,
    openQuotaPopover,
    closeQuotaPopover,
    isQuotaPopoverOpen,
    bindQuotaPopover,
    renderStatusline,
    copyText,
    createCopyButton,
    hydrateCode,
    createReportCard,
    createReportHub,
    createReportLoader,
    isReportEditorOpen,
    hasUnsavedReportEdits,
    confirmDiscardReportEdits,
    cancelActiveReportEditor,
    closeActiveReportDrawer,
    setSuperDirectory,
    getSuperDirectory,
    superDirectorySignature,
    resolveThreadSuperInfo,
    createThreadCard,
    createMessageNode,
    renderStream,
    renderThreadList,
    refreshListTimes,
    refreshProgressTimes,
    renderRuntimeTags,
    renderWorkers,
    listSignature,
    syncSegments,
    segmentsHTML,
    autosize,
    isNearBottom,
    prefersTouch,
    isIOSDevice,
    isStandaloneApp,
    createNewThreadComposer,
    createFileTray,
    filesFromTransfer,
    fetchWithTimeout,
    TRAY_FAILED,
    FILES_OPEN_STORAGE_KEY,
    formatFileSize,
    renderCodeLinesHTML,
    fileBrowserUnavailableText,
    createFileBrowser,
  });
  root.HerdrSuperCore = api;
})(typeof window !== "undefined" ? window : globalThis);
