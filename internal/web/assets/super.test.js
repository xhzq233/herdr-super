"use strict";

const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");
const {
  escapeHTML,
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
  formatTokenCount,
  formatResetCountdown,
  statuslineView,
  statuslineHTML,
  normalizeQuotaBundle,
  quotaBarView,
  quotaBarHTML,
  quotaPopoverHTML,
  isCrossCli,
  normalizeCatalogKind,
  resolveCatalogModel,
  resolveSuperSubmission,
  pickDraftForCatalogModel,
  computeSuperSwitchState,
  normalizeSuperControlState,
  pickDraftForSuperKind,
  superSwitcherHTML,
  buildStreamItems,
  threadPreviewText,
  threadPreviewParts,
  pendingReplyCount,
  latestDraft,
  filterAndGroupThreads,
  avatarInitial,
  layoutStream,
  shortCwd,
  runtimeView,
} = require("./super-core.js");

test("renderSafeMarkdown escapes raw HTML and blocks unsafe link schemes", () => {
  const input = [
    "# 标题 <script>alert(1)</script>",
    "",
    '普通文本 <img src=x onerror="alert(2)"> **加粗** 和 `<span>code</span>`',
    "",
    "[恶意链接](javascript:alert(3)) 与 [安全链接](https://board.example.com/_super/)",
    "",
    "| 字段 | 值 |",
    "| --- | --- |",
    "| 状态 | <b>ok</b> |",
    "",
    "```html",
    "<script>nope()</script>",
    "```",
  ].join("\n");

  const html = renderSafeMarkdown(input);
  assert.doesNotMatch(html, /<script>/i);
  assert.doesNotMatch(html, /<img\b/i);
  assert.doesNotMatch(html, /javascript:/i);
  assert.match(html, /<h1>标题 &lt;script&gt;alert\(1\)&lt;\/script&gt;<\/h1>/);
  assert.match(html, /<strong>加粗<\/strong>/);
  assert.match(html, /<code>&lt;span&gt;code&lt;\/span&gt;<\/code>/);
  assert.match(html, /<a href="https:\/\/board\.example\.com\/_super\/" target="_blank" rel="noopener noreferrer">安全链接<\/a>/);
  assert.match(html, /<table><thead><tr><th>字段<\/th><th>值<\/th><\/tr><\/thead>/);
  assert.match(html, /<td>&lt;b&gt;ok&lt;\/b&gt;<\/td>/);
  assert.match(html, /<pre><code>&lt;script&gt;nope\(\)&lt;\/script&gt;<\/code><\/pre>/);
});

test("filterAndGroupThreads lists every thread not filed under Done newest first, above a folded Done", () => {
  const sample = [
    { id: "th-1", updated_at: "2026-11-27T08:00:00Z" },
    { id: "th-2", working: true, updated_at: "2026-11-27T09:00:00Z" },
    { id: "th-3", done: true },
    { id: "th-4", working: true, done: true },
  ];
  const overview = filterAndGroupThreads(sample, "all", false);
  assert.equal(overview.grouped, true);
  assert.deepEqual(overview.active.map((t) => t.id), ["th-2", "th-1"], "working or not, newest first");
  assert.deepEqual(overview.done.map((t) => t.id), ["th-3", "th-4"]);
  assert.equal(overview.doneVisible, false);

  const onlyDone = filterAndGroupThreads(sample, "done", false);
  assert.equal(onlyDone.grouped, false);
  assert.deepEqual(onlyDone.filtered.map((t) => t.id), ["th-3", "th-4"]);
  assert.deepEqual(filterAndGroupThreads(sample, "working", false).filtered.map((t) => t.id), ["th-2", "th-4"], "进行中 is the flag, Done or not");
  assert.equal(filterAndGroupThreads(sample, "action", false).grouped, true, "a filter that no longer exists shows everything");
  assert.equal(filterAndGroupThreads([{ id: "x", working: "true", done: 1 }], "working", false).filtered.length, 0, "only a real true counts");
  assert.equal(filterAndGroupThreads([{ id: "x", working: 1, done: "true" }], "done", false).filtered.length, 0, "Done too: only a real true");
});

test("escapeHTML escapes all special characters", () => {
  assert.equal(escapeHTML(`<a href="x">&'</a>`), "&lt;a href=&quot;x&quot;&gt;&amp;&#39;&lt;/a&gt;");
});

test("renderSafeRichText escapes HTML, preserves newlines, and auto-links safe http(s) URLs", () => {
  const raw = "第一行 <script>x()</script>\n看文档：https://example.com/a?b=1&c=2。\n忽略 javascript:alert(1)";
  const html = renderSafeRichText(raw);
  assert.doesNotMatch(html, /<script>/i);
  assert.doesNotMatch(html, /href="javascript:/i);
  assert.match(html, /第一行 &lt;script&gt;x\(\)&lt;\/script&gt;\n/);
  assert.match(
    html,
    /看文档：<a href="https:\/\/example\.com\/a\?b=1&amp;c=2" target="_blank" rel="noopener noreferrer">https:\/\/example\.com\/a\?b=1&amp;c=2<\/a>。/,
  );
});

test("buildStreamItems preserves incoming raw messages, multi-round super drafts/reports, and legacy top-level data", () => {
  // 1. Pure streaming thread with incoming + 2 rounds of super drafts
  const streaming = {
    id: "th-010",
    title: "流式讨论",
    summary: "",
    draft: "",
    reports: [],
    messages: [
      { id: "m-001", role: "incoming", sender: "Alice", quote: "前文", text: "这是对方原话" },
      { id: "m-002", role: "super", text: "第一轮分析", draft: "第一轮拟回复", reports: ["/w/r1.md"] },
      { id: "m-003", role: "user", text: "补充下细节", delivered: true },
      { id: "m-004", role: "super", text: "第二轮分析", draft: "第二轮拟回复", reports: ["/w/r2.md"] },
    ],
  };
  const items = buildStreamItems(streaming);
  assert.equal(items.length, 4);
  assert.equal(items[0].role, "incoming");
  assert.equal(items[0].sender, "Alice");
  assert.equal(items[0].quote, "前文");
  assert.equal(items[1].draft, "第一轮拟回复");
  assert.equal(items[3].draft, "第二轮拟回复");
  assert.equal(threadPreviewText(streaming), "第二轮分析");

  // 2. Legacy thread with top-level summary/draft/reports + existing messages
  const legacy = {
    id: "th-001",
    title: "旧格式 Thread",
    summary: "旧顶层摘要",
    draft: "旧顶层拟回复",
    reports: ["/home/alice/super/threads/th-008.d/report.md"],
    created_at: "2026-11-27T02:00:00Z",
    messages: [
      { id: "m-001", role: "user", text: "ok", delivered: true },
    ],
  };
  const legacyItems = buildStreamItems(legacy);
  assert.equal(legacyItems.length, 2);
  assert.equal(legacyItems[0].id, "_legacy");
  assert.equal(legacyItems[0].role, "super");
  assert.equal(legacyItems[0].text, "旧顶层摘要");
  assert.equal(legacyItems[0].draft, "旧顶层拟回复");
  assert.deepEqual(legacyItems[0].reports, ["/home/alice/super/threads/th-008.d/report.md"]);
  assert.equal(legacyItems[1].id, "m-001");
  assert.equal(threadPreviewText(legacy), "我: ok");

  // 3. Fallback preview to summary when no messages exist, or sender-prefixed incoming
  assert.equal(threadPreviewText({ summary: "仅摘要", messages: [] }), "仅摘要");
  assert.equal(
    threadPreviewText({ summary: "旧摘要", messages: [{ role: "incoming", sender: "李四", text: "麻烦看下\n这个" }] }),
    "李四: 麻烦看下 这个",
  );
});

test("renderInline handles code, emphasis, safe links and refuses unsafe schemes", () => {
  const html = renderInline("看 `a<b>` **重点** *斜体* ~~删除~~ [文档](https://x.com/a?b=1&c=2) [坏](javascript:alert(1)) https://y.com/p。");
  assert.match(html, /<code>a&lt;b&gt;<\/code>/);
  assert.match(html, /<strong>重点<\/strong>/);
  assert.match(html, /<em>斜体<\/em>/);
  assert.match(html, /<del>删除<\/del>/);
  assert.match(html, /<a href="https:\/\/x\.com\/a\?b=1&amp;c=2" target="_blank" rel="noopener noreferrer">文档<\/a>/);
  assert.match(html, /<a href="https:\/\/y\.com\/p" target="_blank" rel="noopener noreferrer">https:\/\/y\.com\/p<\/a>。/);
  assert.doesNotMatch(html, /javascript:/i);
  // Code spans are literal: no emphasis or links inside them.
  assert.equal(renderInline("`**x** https://z.com`"), "<code>**x** https://z.com</code>");
  // Stray NUL placeholders in input cannot pull in other slots.
  assert.doesNotMatch(renderInline("\u00000\u0000 `c`"), /\u0000/);
  // snake_case and arithmetic stay untouched.
  assert.equal(renderInline("a_b_c 3*4*5"), "a_b_c 3*4*5");
});

test("autolink and inline Markdown strip surrounding delimiters, CJK/ASCII punctuation, and balance parentheses", () => {
  const link = (url, label = url) =>
    `<a href="${escapeHTML(url)}" target="_blank" rel="noopener noreferrer">${escapeHTML(label)}</a>`;

  // Emphasis wrappers around bare URLs do not leak into href or link text.
  assert.equal(renderInline("**https://docs.example.com**"), `<strong>${link("https://docs.example.com")}</strong>`);
  assert.equal(renderInline("*https://a.com*"), `<em>${link("https://a.com")}</em>`);
  assert.equal(renderInline("__https://a.com__"), `<strong>${link("https://a.com")}</strong>`);
  assert.equal(renderInline("_https://a.com_"), `<em>${link("https://a.com")}</em>`);
  assert.equal(renderInline("~~https://a.com~~"), `<del>${link("https://a.com")}</del>`);
  assert.equal(renderInline("***https://a.com***"), `<em><strong>${link("https://a.com")}</strong></em>`);
  assert.equal(
    renderInline("**详见 https://docs.example.com/a_b/~user!**"),
    `<strong>详见 ${link("https://docs.example.com/a_b/~user")}!</strong>`,
  );
  assert.equal(renderInline("`**https://docs.example.com**`"), "<code>**https://docs.example.com**</code>");
  assert.equal(renderSafeRichText("**https://docs.example.com**"), `**${link("https://docs.example.com")}**`);

  // Trailing CJK and ASCII punctuation stay outside the link.
  for (const ch of ["。", "，", "、", "；", "：", "！", "？", "）", "】", "》", "」", "”", '"', "'", ".", ",", ";", ":", "!", "?", "]"]) {
    assert.equal(renderInline(`https://a.com/p${ch}`), `${link("https://a.com/p")}${escapeHTML(ch)}`);
    assert.equal(renderSafeRichText(`https://a.com/p${ch}`), `${link("https://a.com/p")}${escapeHTML(ch)}`);
  }

  // URL-internal balanced parens stay, while enclosing parens stay outside.
  assert.equal(
    renderInline("https://en.wikipedia.org/wiki/Foo_(bar)"),
    link("https://en.wikipedia.org/wiki/Foo_(bar)"),
  );
  assert.equal(renderInline("(https://a.com)"), `(${link("https://a.com")})`);
  assert.equal(
    renderInline("(https://en.wikipedia.org/wiki/Foo_(bar))"),
    `(${link("https://en.wikipedia.org/wiki/Foo_(bar)")})`,
  );
  assert.equal(
    renderInline("(**https://en.wikipedia.org/wiki/Foo_(bar)**)"),
    `(<strong>${link("https://en.wikipedia.org/wiki/Foo_(bar)")}</strong>)`,
  );
  // Bare scheme + emphasis does not produce a broken link.
  assert.equal(renderInline("https://*"), "https://*");
});

test("renderSafeMarkdown renders nested lists, tasks, aligned tables and fenced code safely", () => {
  const md = [
    "处理计划：",
    "1. 删除 `x`",
    "2. 补测",
    "   - 子项",
    "3. 发 MR",
    "",
    "另起一段：",
    "5. 从五开始",
    "",
    "- [ ] 待办",
    "- [x] 完成",
    "",
    "| 左 | 中 | 右 |",
    "| --- | :-: | --: |",
    "| a | b | c |",
    "",
    "```js\"><img src=x onerror=1>",
    "<b>",
    "```",
    "",
    "~~~sh",
    "echo <hi>",
    "~~~",
    "",
    "> 引用 **粗**",
  ].join("\n");
  const html = renderSafeMarkdown(md);
  assert.match(html, /<p>处理计划：<\/p>/);
  assert.match(html, /<ol><li>删除 <code>x<\/code><\/li><li>补测<ul><li>子项<\/li><\/ul><\/li><li>发 MR<\/li><\/ol>/);
  assert.match(html, /<ol start="5"><li>从五开始<\/li><\/ol>/);
  assert.match(html, /<span class="sv-task" aria-hidden="true"><\/span>待办/);
  assert.match(html, /<span class="sv-task is-done" aria-hidden="true"><\/span>完成/);
  assert.match(html, /<div class="sv-table"><table><thead><tr><th>左<\/th><th class="al-center">中<\/th><th class="al-right">右<\/th>/);
  assert.match(html, /<div class="sv-code" data-lang="sh"><pre><code>echo &lt;hi&gt;<\/code><\/pre><\/div>/);
  assert.match(html, /<blockquote><p>引用 <strong>粗<\/strong><\/p><\/blockquote>/);
  assert.doesNotMatch(html, /<img\b/i);
  assert.doesNotMatch(html, /<b>/);
  assert.doesNotMatch(html, /\son\w+=/i);
});

test("time helpers format all timestamps in Beijing Time (Asia/Shanghai) regardless of local TZ", () => {
  // Reference "now": 2026-12-01 01:00:00 CST (+08:00) == 2026-11-30 09:00:00 PST (-08:00) == 2026-11-30 17:00:00Z.
  const now = Date.parse("2026-12-01T01:00:00+08:00");

  // Parsing ISO offsets (-08:00, Z, +08:00) and bare YYYY-MM-DD HH:MM(:SS) as Beijing time.
  assert.equal(parseTime("2026-11-30T08:30:00-08:00").toISOString(), "2026-11-30T16:30:00.000Z");
  assert.equal(parseTime("2026-11-30 08:30").toISOString(), "2026-11-30T00:30:00.000Z");
  assert.equal(parseTime("2026-11-30 23:15:42").toISOString(), "2026-11-30T15:15:42.000Z");
  assert.equal(parseTime("2026-02-30 12:00"), null);
  assert.equal(parseTime(""), null);

  // PST -> CST cross-day boundary: PST 2026-11-30 08:30 = CST 2026-12-01 00:30 ("today" in Beijing!).
  const pstMorning = "2026-11-30T08:30:00-08:00";
  assert.equal(dayKey(pstMorning), "2026-12-01");
  assert.equal(formatClock(pstMorning), "00:30");
  assert.equal(formatFullTime(pstMorning), "2026-12-01 00:30:00");
  assert.equal(formatMessageTime(pstMorning, now), "00:30");
  assert.equal(formatRelativeTime(pstMorning, now), "30分钟前");
  assert.equal(formatDayLabel(pstMorning, now), "今天");

  // 10s ago -> 刚刚; earlier same Beijing day (>1h ago) -> HH:MM.
  assert.equal(formatRelativeTime("2026-12-01T00:59:30+08:00", now), "刚刚");
  const earlyTodayUtc = "2026-11-30T16:00:00Z"; // 2026-12-01 00:00:00 CST (still today in Beijing!)
  assert.equal(formatMessageTime(earlyTodayUtc, Date.parse("2026-12-01T08:30:00+08:00")), "00:00");
  assert.equal(formatRelativeTime(earlyTodayUtc, Date.parse("2026-12-01T08:30:00+08:00")), "00:00");

  // PST 2026-11-30 07:15 = CST 2026-11-30 23:15 ("yesterday" in Beijing, even though same PST calendar day!).
  const bjYesterday = "2026-11-30T07:15:09-08:00";
  assert.equal(dayKey(bjYesterday), "2026-11-30");
  assert.equal(formatMessageTime(bjYesterday, now), "11-30 23:15");
  assert.equal(formatFullTime(bjYesterday), "2026-11-30 23:15:09");
  assert.equal(formatRelativeTime(bjYesterday, now), "昨天");
  assert.equal(formatDayLabel(bjYesterday, now), "昨天");

  // Earlier in the same Beijing year -> MM-DD HH:MM for bubbles, M月D日 for cards, M月D日 周X for day dividers.
  const earlierSameYear = "2026-11-03 09:05";
  assert.equal(formatMessageTime(earlierSameYear, now), "11-03 09:05");
  assert.equal(formatFullTime(earlierSameYear), "2026-11-03 09:05:00");
  assert.equal(formatRelativeTime(earlierSameYear, now), "11月3日");
  assert.equal(formatDayLabel(earlierSameYear, now), "11月3日 周二");

  // Cross-year in Beijing time -> YYYY-MM-DD HH:MM for bubbles, YYYY/M/D for cards, YYYY年M月D日 周X for dividers.
  const crossYear = "2025-12-31T07:59:59-08:00"; // 2025-12-31 23:59:59 CST
  assert.equal(formatMessageTime(crossYear, now), "2025-12-31 23:59");
  assert.equal(formatFullTime(crossYear), "2025-12-31 23:59:59");
  assert.equal(formatRelativeTime(crossYear, now), "2025/12/31");
  assert.equal(formatDayLabel(crossYear, now), "2025年12月31日 周三");

  // Cross-year boundary at CST 00:00 (2025-12-31 16:00Z = 2026-01-01 00:00 CST).
  assert.equal(formatMessageTime("2025-12-31T16:00:00Z", now), "01-01 00:00");
  assert.equal(formatRelativeTime(""), "");
});

test("renderStream and createThreadCard display Beijing bubble times (today vs earlier vs cross-year) and refresh across CST midnight", () => {
  const { core, document } = loadCoreWithDOM();
  const container = document.createElement("div");
  const ctx = {
    openReports: new Set(),
    loadReport: async () => {},
    now: Date.parse("2026-12-01T01:00:00+08:00"),
  };
  const thread = {
    id: "th-tz",
    title: "时区测试",
    updated_at: "2026-11-30T08:30:00-08:00", // 2026-12-01 00:30:00 CST
    messages: [
      { id: "m-old-yr", role: "super", text: "跨年", ts: "2025-12-31T15:59:00Z" }, // 2025-12-31 23:59 CST
      { id: "m-yest", role: "incoming", sender: "Bob", text: "昨晚", ts: "2026-11-30T07:15:00-08:00" }, // 2026-11-30 23:15 CST
      { id: "m-today", role: "user", text: "今天凌晨", delivered: true, ts: "2026-11-30T08:30:00-08:00" }, // 2026-12-01 00:30 CST
    ],
  };

  core.renderStream(container, thread, ctx);
  const days = container.querySelectorAll(".sv-day").map((n) => n.textContent);
  assert.deepEqual(days, ["2025年12月31日 周三", "昨天", "今天"]);

  const msgTimes = container.querySelectorAll(".sv-msg-time").map((n) => [n.textContent, n.title]);
  assert.deepEqual(msgTimes, [
    ["2025-12-31 23:59", "2025-12-31 23:59:00"],
    ["11-30 23:15", "2026-11-30 23:15:00"],
    ["00:30", "2026-12-01 00:30:00"],
  ]);

  // Crossing Beijing midnight (2026-12-02 00:05 CST): today's bubble turns into 12-01 00:30 and divider updates to 昨天.
  core.renderStream(container, thread, { ...ctx, now: Date.parse("2026-12-02T00:05:00+08:00") });
  assert.deepEqual(container.querySelectorAll(".sv-day").map((n) => n.textContent), ["2025年12月31日 周三", "11月30日 周一", "昨天"]);
  assert.deepEqual(container.querySelectorAll(".sv-msg-time").map((n) => n.textContent), [
    "2025-12-31 23:59",
    "11-30 23:15",
    "12-01 00:30",
  ]);

  const card = core.createThreadCard(thread, false, ctx.now);
  const cardTime = card.querySelector(".sv-card-time");
  assert.equal(cardTime.textContent, "30分钟前");
  assert.equal(cardTime.title, "2026-12-01 00:30:00");
});

test("thread helpers: preview parts, pending replies, latest draft, avatar initials, stream layout", () => {
  const th = {
    messages: [
      { id: "m-1", role: "incoming", sender: "Alice", text: "原话", ts: "2026-11-27T01:00:00Z" },
      { id: "m-2", role: "incoming", sender: "Alice", text: "补充", ts: "2026-11-27T01:03:00Z" },
      { id: "m-3", role: "super", text: "分析", draft: "拟回复", ts: "2026-11-27T01:04:00Z" },
      { id: "m-4", role: "user", text: "发吧", delivered: false, ts: "2026-11-27T01:20:00Z" },
    ],
  };
  assert.deepEqual(threadPreviewParts(th), { who: "我", text: "发吧", role: "user" });
  assert.equal(threadPreviewText(th), "我: 发吧");
  assert.equal(pendingReplyCount(th), 1);
  assert.equal(latestDraft(th), "", "a reply after the draft supersedes it");
  assert.equal(latestDraft({ messages: th.messages.slice(0, 3) }), "拟回复");
  assert.equal(
    threadPreviewText({ messages: [{ role: "super", text: "### 1. **结论**\n- 改 `a.swift` 见 [MR](https://x.com/1)" }] }),
    "1. 结论 改 a.swift 见 MR",
  );
  assert.equal(avatarInitial("<b>张三</b>"), "张");
  assert.equal(avatarInitial("Alpha Oncall · #1"), "A");
  assert.equal(avatarInitial(""), "?");

  const layout = layoutStream(buildStreamItems(th));
  assert.equal(layout[0].kind, "day");
  assert.deepEqual(layout.slice(1).map((e) => [e.key, e.continued]), [
    ["msg:m-1", false],
    ["msg:m-2", true],
    ["msg:m-3", false],
    ["msg:m-4", false],
  ]);
});

// Tree links on the fake nodes are non-enumerable: a failing assert.equal on
// two nodes prints both with util.inspect (depth 1000), and enumerable
// parent/children links make that message grow exponentially with depth —
// enough to exhaust the machine's memory.
function treeLinks(node, names) {
  for (const name of names) Object.defineProperty(node, name, { value: name === "parent" ? null : [], writable: true });
}

// Minimal DOM for exercising the browser-side builders in super-core.js.
function makeFakeDocument() {
  class Node {
    constructor(tag) {
      this.tagName = String(tag).toUpperCase();
      treeLinks(this, ["children", "parent"]);
      this.dataset = {};
      this.attributes = {};
      this.style = {};
      this.className = "";
      this._text = "";
      this._html = "";
      this.listeners = {};
      this.hidden = false;
      this.scrollTop = 0;
      const self = this;
      this.classList = {
        add: (...c) => { const set = new Set(self.className.split(/\s+/).filter(Boolean)); c.forEach((x) => set.add(x)); self.className = [...set].join(" "); },
        remove: (...c) => { self.className = self.className.split(/\s+/).filter((x) => x && !c.includes(x)).join(" "); },
        toggle: (c, on) => { (on ?? !self.classList.contains(c)) ? self.classList.add(c) : self.classList.remove(c); },
        contains: (c) => self.className.split(/\s+/).includes(c),
      };
    }
    get childNodes() { return this.children; }
    get firstChild() { return this.children[0] || null; }
    set textContent(v) { this.children.forEach((c) => { c.parent = null; }); this.children = []; this._text = String(v); this._html = ""; }
    get textContent() { return this._text + this.children.map((c) => c.textContent).join(""); }
    set innerHTML(v) { this.children = []; this._html = String(v); }
    insertAdjacentHTML(_, v) { this._html += String(v); }
    get innerHTML() { return this._html; }
    setAttribute(k, v) { this.attributes[k] = String(v); }
    getAttribute(k) { return this.attributes[k]; }
    addEventListener(name, fn) { (this.listeners[name] ||= []).push(fn); }
    click() { (this.listeners.click || []).forEach((fn) => fn({ stopPropagation() {}, currentTarget: this })); }
    appendChild(child) { return this.insertBefore(child, null); }
    insertBefore(child, ref) {
      if (child.parent) child.parent.children.splice(child.parent.children.indexOf(child), 1);
      const idx = ref ? this.children.indexOf(ref) : -1;
      if (idx < 0) this.children.push(child);
      else this.children.splice(idx, 0, child);
      child.parent = this;
      return child;
    }
    remove() { if (this.parent) { this.parent.children.splice(this.parent.children.indexOf(this), 1); this.parent = null; } }
    contains(n) { for (let x = n; x; x = x.parent) if (x === this) return true; return false; }
    matches(sel) { return sel.startsWith(".") && this.classList.contains(sel.slice(1)); }
    querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
    querySelectorAll(sel) {
      const out = [];
      const walk = (n) => n.children.forEach((c) => { if (c instanceof Node) { if (c.matches(sel)) out.push(c); walk(c); } });
      walk(this);
      return out;
    }
  }
  const document = {
    activeElement: null,
    createElement: (tag) => new Node(tag),
    createTextNode: (text) => ({ nodeType: 3, textContent: String(text) }),
    body: new Node("body"),
  };
  return document;
}

function loadCoreWithDOM() {
  const document = makeFakeDocument();
  const window = { setTimeout: () => 0, clearTimeout() {}, navigator: { platform: "MacIntel" } };
  const ctx = { window, document, console };
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "super-core.js"), "utf8"), ctx);
  return { core: window.HerdrSuperCore, document, window };
}

test("renderStream reconciles by message id so polling keeps unchanged nodes", () => {
  const { core, document } = loadCoreWithDOM();
  const container = document.createElement("div");
  const ctx = { openReports: new Set(), loadReport: async () => {} };
  const thread = {
    id: "th-1",
    source: "私聊",
    messages: [
      { id: "m-1", role: "incoming", sender: "李四", quote: "<i>前文</i>", text: "看下 <script>x()</script>", ts: "2026-11-27T01:00:00Z" },
      { id: "m-2", role: "super", text: "**结论** ok", draft: "拟回复内容", reports: ["/w/w-1.d/report.md"], ts: "2026-11-27T01:02:00Z" },
    ],
  };
  core.renderStream(container, thread, ctx);
  const [day, first, second] = container.children;
  assert.equal(day.dataset.key.startsWith("day:"), true);
  assert.equal(first.dataset.key, "msg:m-1");
  assert.match(first.className, /sv-msg-incoming/);
  assert.equal(first.querySelector(".sv-msg-name").textContent, "李四");
  assert.equal(first.querySelector(".sv-msg-src").textContent, "私聊");
  assert.match(first.querySelector(".sv-quote").innerHTML, /&lt;i&gt;前文&lt;\/i&gt;/);
  assert.doesNotMatch(first.querySelector(".sv-msg-text").innerHTML, /<script>/);
  assert.match(second.querySelector(".sv-msg-md").innerHTML, /<strong>结论<\/strong> ok/);
  assert.equal(second.querySelector(".sv-draft-body").textContent, "拟回复内容");
  assert.ok(second.querySelector(".sv-copy"), "draft card has a copy button");
  assert.equal(second.querySelector(".sv-reports"), null, "bottom-of-bubble report card list is removed");
  assert.equal(second.querySelectorAll(".sv-report-card").length, 0, "no report cards render under bubbles");

  // Poll with an appended, queued user reply: existing nodes are reused.
  const next = { ...thread, messages: [...thread.messages, { id: "m-3", role: "user", text: "发吧", delivered: false, ts: "2026-11-27T01:10:00Z" }] };
  core.renderStream(container, next, ctx);
  assert.equal(container.children.length, 4);
  assert.equal(container.children[1], first);
  assert.equal(container.children[2], second);
  const reply = container.children[3];
  assert.match(reply.className, /sv-msg-user/);
  assert.match(reply.querySelector(".sv-deliv").className, /is-queued/);

  // Delivery flips only the changed message.
  const delivered = { ...next, messages: next.messages.map((m) => (m.id === "m-3" ? { ...m, delivered: true } : m)) };
  core.renderStream(container, delivered, ctx);
  assert.equal(container.children[1], first);
  assert.notEqual(container.children[3], reply);
  assert.match(container.children[3].querySelector(".sv-deliv").className, /is-sent/);

  // Switching threads rebuilds from scratch.
  core.renderStream(container, { id: "th-2", messages: [] }, ctx);
  assert.equal(container.children.length, 1);
  assert.match(container.children[0].className, /sv-stream-empty/);
});

test("renderThreadList puts active threads under 活跃 with a blue 进行中 tag, flags drafts and pending replies, and keeps Done in Done tab", () => {
  const { core, document } = loadCoreWithDOM();
  const list = document.createElement("div");
  const threads = [
    { id: "a", title: "待办", source: "消息", updated_at: "2026-11-27T09:00:00Z", messages: [{ id: "m-1", role: "super", text: "s", draft: "d" }] },
    { id: "w", title: "进行", working: true, updated_at: "2026-11-27T08:00:00Z", messages: [{ id: "m-1", role: "super", text: "s", draft: "d" }, { id: "m-2", role: "user", text: "x", delivered: false }] },
    { id: "d", title: "完成", done: true, read_msg_id: "m-1", messages: [{ id: "m-1", role: "super", text: "s", draft: "d" }] },
  ];
  const picked = [];
  core.renderThreadList(list, threads, { filter: "active", doneExpanded: false, selectedId: "w", onSelect: (id) => picked.push(id), onToggleDone() {} });
  const cards = list.querySelectorAll(".sv-card");
  assert.deepEqual(cards.map((c) => c.dataset.id), ["a", "w"]);
  assert.equal(cards[1].dataset.selected, "true");
  assert.ok(cards[0].querySelector(".sv-flag-draft"), "a draft waits on the user while nobody is on the thread");
  assert.equal(cards[0].querySelector(".sv-flag-working"), null, "no tag for a thread nobody is on");
  assert.equal(cards[0].dataset.working, undefined);
  assert.equal(cards[1].dataset.working, "true");
  const tag = cards[1].querySelector(".sv-flag-working");
  assert.equal(tag.textContent, "进行中");
  assert.equal(tag.parent.children[0], tag, "the tag leads the meta line");
  assert.match(tag.innerHTML, /<i class="sv-pulse" aria-hidden="true"><\/i>/, "the tag pulses while someone is on it");
  assert.ok(cards[1].querySelector(".sv-flag-pending"));
  assert.equal(list.querySelectorAll(".sv-dot").length, 0, "cards carry no status dot");
  assert.deepEqual(list.querySelectorAll(".sv-group").map((g) => [g.dataset.group, g.textContent]), [["active", "活跃2"]]);
  assert.equal(list.querySelector(".sv-done-toggle"), null, "活跃 tab shows only active threads without a Done fold");
  cards[0].click();
  assert.deepEqual(picked, ["a"]);

  core.renderThreadList(list, threads, { filter: "done", doneExpanded: false, selectedId: "", onSelect() {}, onToggleDone() {} });
  const done = list.querySelectorAll(".sv-card");
  assert.deepEqual(done.map((c) => [c.dataset.id, c.dataset.done]), [["d", "true"]]);
  assert.equal(done[0].querySelector(".sv-flag-draft"), null, "nothing waits on the user in the archive");
  core.renderThreadList(list, threads, { filter: "working", doneExpanded: false, selectedId: "", onSelect() {}, onToggleDone() {} });
  assert.deepEqual(list.querySelectorAll(".sv-card").map((c) => c.dataset.id), ["w"]);

  // A draft that waits under a thread someone is on is not the user's turn yet.
  const busy = [{ id: "b", title: "忙", working: true, messages: [{ id: "m-1", role: "super", text: "s", draft: "d" }] }];
  core.renderThreadList(list, busy, { filter: "active", doneExpanded: false, selectedId: "", onSelect() {}, onToggleDone() {} });
  assert.ok(list.querySelector(".sv-flag-working"));
  assert.equal(list.querySelector(".sv-flag-draft"), null, "no 拟回复 while someone is on it");
  assert.equal(list.querySelector(".sv-list-empty"), null);
  core.renderThreadList(list, [threads[0]], { filter: "working", doneExpanded: false, selectedId: "", onSelect() {}, onToggleDone() {} });
  assert.equal(list.querySelector(".sv-list-empty").textContent, "没有「进行中」的 Thread");
});

test("applyReplyResult marks the thread working, takes it out of Done and refreshes counts", () => {
  const { applyReplyResult, computeCounts } = require("./super-core.js");
  const threads = [
    { id: "a" },
    { id: "b", working: true },
    { id: "c", done: true },
  ];
  const fromServer = applyReplyResult(threads, "a", {
    thread: { id: "a", working: true, done: false, messages: [{ id: "m-1", role: "user" }] },
    counts: { active: 2, working: 2, done: 1, total: 3, unread: 0 },
  });
  assert.equal(fromServer.threads[0].working, true);
  assert.equal(fromServer.threads[0].messages.length, 1);
  assert.deepEqual(fromServer.counts, { active: 2, working: 2, done: 1, total: 3, unread: 0 });
  assert.equal(threads[0].working, undefined, "input list is not mutated");

  // Older gateway without counts/thread: fall back to local recount.
  const local = applyReplyResult(threads, "c", { ok: true });
  assert.deepEqual(local.threads[2], { id: "c", done: false, working: true });
  assert.deepEqual(local.counts, { active: 3, working: 2, done: 0, total: 3, unread: 0 });
  assert.deepEqual(computeCounts([]), { active: 0, working: 0, done: 0, total: 0, unread: 0 });
  assert.deepEqual(computeCounts([{ id: "x", working: true, done: true }]), { active: 0, working: 1, done: 1, total: 1, unread: 0 }, "the flags are counted apart");
});

test("filtered list keeps the thread being read after it leaves the filter", () => {
  const threads = [
    { id: "a", working: true },
    { id: "b", done: true },
  ];
  assert.deepEqual(filterAndGroupThreads(threads, "done", false).filtered.map((t) => t.id), ["b"]);
  assert.deepEqual(filterAndGroupThreads(threads, "done", false, "a").filtered.map((t) => t.id), ["a", "b"]);
  const { core, document } = loadCoreWithDOM();
  const list = document.createElement("div");
  core.renderThreadList(list, threads, { filter: "done", doneExpanded: false, selectedId: "a", keepId: "a", onSelect() {}, onToggleDone() {} });
  const cards = list.querySelectorAll(".sv-card");
  assert.deepEqual(cards.map((c) => [c.dataset.id, c.dataset.working, c.dataset.done, c.dataset.selected]), [["a", "true", undefined, "true"], ["b", undefined, "true", "false"]]);
});

test("pinned threads lead every list without touching counts: active pinned in 活跃, done pinned in Done", () => {
  const { visibleThreads, computeCounts } = require("./super-core.js");
  const sample = [
    { id: "a1", updated_at: "2026-11-27T09:00:00Z" },
    { id: "a2", updated_at: "2026-11-27T08:00:00Z", pinned: true },
    { id: "w1", working: true, updated_at: "2026-11-27T07:00:00Z" },
    { id: "d1", done: true, updated_at: "2026-11-27T06:00:00Z", pinned: true },
    { id: "d2", done: true, updated_at: "2026-11-27T10:00:00Z", pinned: true },
    { id: "d3", done: true, updated_at: "2026-11-27T05:00:00Z" },
    { id: "w2", working: true, updated_at: "garbage", pinned: true },
  ];
  const overview = filterAndGroupThreads(sample, "active", false);
  assert.deepEqual(overview.pinned.map((t) => t.id), ["a2", "w2"], "active pinned only, newest first, unreadable times last");
  assert.deepEqual(overview.active.map((t) => t.id), ["a1", "w1"]);
  assert.deepEqual(overview.done.map((t) => t.id), ["d2", "d1", "d3"]);
  assert.equal(overview.doneCount, 3);
  assert.deepEqual(visibleThreads(sample, "active", false).map((t) => t.id), ["a2", "w2", "a1", "w1"], "活跃 excludes Done threads");
  assert.deepEqual(visibleThreads(sample, "active", true).map((t) => t.id), ["a2", "w2", "a1", "w1", "d2", "d1", "d3"], "search mode reveals Done matches below active");
  assert.deepEqual(visibleThreads(sample, "working", false).map((t) => t.id), ["w2", "w1"], "进行中 never takes in a pinned thread nobody is on");
  assert.deepEqual(visibleThreads(sample, "done", false).map((t) => t.id), ["d2", "d1", "d3"]);
  assert.deepEqual(visibleThreads(sample, "working", false, "a1").map((t) => t.id), ["w2", "a1", "w1"], "the thread being read stays listed");
  assert.deepEqual(computeCounts(sample), { active: 4, working: 2, done: 3, total: 7, unread: 0 }, "counts ignore pins");

  // Equal times keep the gateway's order; only a real true pins.
  const tie = [
    { id: "p", working: true, pinned: true, updated_at: "2026-11-27T06:00:00Z" },
    { id: "q", pinned: true, updated_at: "2026-11-27T06:00:00Z" },
  ];
  assert.deepEqual(visibleThreads(tie, "active", false).map((t) => t.id), ["p", "q"]);
  const loose = filterAndGroupThreads([{ id: "s", pinned: "true" }, { id: "t", pinned: 1 }], "active", false);
  assert.deepEqual(loose.pinned, []);
  assert.deepEqual(loose.active.map((t) => t.id), ["s", "t"]);
  assert.deepEqual(visibleThreads([], "active", false), []);
});

test("pin helpers copy instead of mutating, drop the flag when unpinned, and let a pin in flight win over a poll", () => {
  const { withPinned, overlayPins, applyPinResult, isPinned } = require("./super-core.js");
  const threads = [{ id: "a" }, { id: "b", done: true, pinned: true }];
  const pinned = withPinned(threads, "a", true);
  assert.deepEqual(pinned, [{ id: "a", pinned: true }, { id: "b", done: true, pinned: true }]);
  assert.equal("pinned" in threads[0], false, "the input list is not mutated");
  assert.equal(pinned[1], threads[1], "other threads keep their objects");
  const unpinned = withPinned(threads, "b", false);
  assert.equal("pinned" in unpinned[1], false, "an unpinned thread carries no flag, as the gateway sends it");
  assert.equal(threads[1].pinned, true);
  assert.deepEqual(withPinned(threads, "zz", true), threads);
  assert.deepEqual(withPinned(null, "a", true), []);

  // A poll answered while pins are in flight still shows them.
  const poll = [{ id: "a" }, { id: "b", done: true, pinned: true }];
  assert.deepEqual(overlayPins(poll, new Map([["a", true], ["b", false]])).map(isPinned), [true, false]);
  assert.equal(overlayPins(poll, new Map()), poll);
  assert.deepEqual(overlayPins(undefined, new Map([["a", true]])), []);

  // The server's copy replaces ours in place; counts come as sent.
  const fromServer = applyPinResult(threads, "a", {
    ok: true,
    pinned: true,
    thread: { id: "a", working: false, done: false, pinned: true, title: "新" },
    counts: { active: 1, working: 0, done: 1, total: 2, unread: 0 },
  });
  assert.deepEqual(fromServer.threads[0], { id: "a", working: false, done: false, pinned: true, title: "新" });
  assert.deepEqual(fromServer.counts, { active: 1, working: 0, done: 1, total: 2, unread: 0 });
  // No copy: the flag alone. No counts: a local count. Another thread's copy is ignored.
  const flagOnly = applyPinResult(threads, "b", { pinned: false });
  assert.equal(isPinned(flagOnly.threads[1]), false);
  assert.deepEqual(flagOnly.counts, { active: 1, working: 0, done: 1, total: 2, unread: 0 });
  assert.deepEqual(applyPinResult(threads, "a", { thread: { id: "b" }, pinned: true }).threads[0], { id: "a", pinned: true });
  assert.equal(isPinned(null), false);
});

test("delivery states: 已送达, 投递中, and 未送达 only with a reason; a failure is never counted as 投递中 and changes the list signature", () => {
  const { deliveryState, pendingReplyCount, failedReplyCount } = require("./super-core.js");
  const { listSignature } = loadCoreWithDOM().core;
  assert.equal(deliveryState({ role: "user", delivered: true }), "sent");
  assert.equal(deliveryState({ role: "user", delivered: true, delivery_error: "旧原因" }), "sent", "delivered wins over a leftover reason");
  assert.equal(deliveryState({ role: "user", delivered: false }), "queued");
  assert.equal(deliveryState({ role: "user", delivered: false, delivery_error: "  " }), "queued", "a blank reason is no failure");
  assert.equal(deliveryState({ role: "user", delivered: false, delivery_error: "Super 一直在忙" }), "failed");
  assert.equal(deliveryState({ role: "user" }), "", "messages from before delivery tracking carry no state");
  assert.equal(deliveryState({ role: "super", delivered: false, delivery_error: "x" }), "", "only the user's own messages are delivered");
  assert.equal(deliveryState(null), "");
  const th = { messages: [
    { id: "m-1", role: "user", delivered: false, delivery_error: "Super 不在线" },
    { id: "m-2", role: "user", delivered: false },
    { id: "m-3", role: "user", delivered: true },
  ] };
  assert.equal(pendingReplyCount(th), 1);
  assert.equal(failedReplyCount(th), 1);
  assert.equal(failedReplyCount(null), 0);
  const queued = { id: "a", working: true, messages: [{ id: "m-1", role: "user", delivered: false }] };
  const failed = { ...queued, messages: [{ ...queued.messages[0], delivery_error: "投递超时" }] };
  const sent = { ...queued, messages: [{ ...queued.messages[0], delivered: true }] };
  assert.notEqual(listSignature([queued], {}), listSignature([failed], {}), "the card flag changes from 投递中 to 未送达");
  assert.notEqual(listSignature([failed], {}), listSignature([sent], {}), "…and 未送达 goes away once it is delivered");
});

test("Done helpers: copies leave the input alone, a Done in flight wins over a poll, working is never touched, and the server's answer is taken as sent", () => {
  const { withDone, overlayDone, applyDoneResult, isDone } = require("./super-core.js");
  const threads = [{ id: "a", working: true }, { id: "b", done: true }];
  const filed = withDone(threads, "a", true);
  assert.deepEqual(filed, [{ id: "a", working: true, done: true }, { id: "b", done: true }]);
  assert.equal(threads[0].done, undefined, "the input list is not mutated");
  assert.equal(filed[1], threads[1], "other threads keep their objects");
  assert.equal(withDone(threads, "b", true)[1], threads[1], "an unchanged flag keeps the object");
  assert.deepEqual(withDone(threads, "b", false)[1], { id: "b", done: false });
  assert.deepEqual(withDone(threads, "zz", true), threads);
  assert.deepEqual(withDone(null, "a", true), []);

  const poll = [{ id: "a", working: true, done: false }, { id: "b", done: true }];
  assert.deepEqual(overlayDone(poll, new Map([["a", true], ["b", false]])).map(isDone), [true, false]);
  assert.equal(overlayDone(poll, new Map()), poll);
  assert.deepEqual(overlayDone(undefined, new Map([["a", true]])), []);

  const fromServer = applyDoneResult(threads, "a", {
    ok: true,
    done: true,
    thread: { id: "a", working: true, done: true, title: "新" },
    counts: { active: 0, working: 1, done: 2, total: 2, unread: 0 },
  });
  assert.deepEqual(fromServer.threads[0], { id: "a", working: true, done: true, title: "新" });
  assert.deepEqual(fromServer.counts, { active: 0, working: 1, done: 2, total: 2, unread: 0 });
  // No copy: the flag alone. No counts: a local count. Another thread's copy is ignored.
  const flagOnly = applyDoneResult(threads, "b", { done: false });
  assert.equal(flagOnly.threads[1].done, false);
  assert.deepEqual(flagOnly.counts, { active: 2, working: 1, done: 0, total: 2, unread: 0 });
  assert.deepEqual(applyDoneResult(threads, "a", { thread: { id: "b", done: true }, done: "yes" }).threads[0], { id: "a", working: true });
  assert.equal(applyDoneResult(threads, "a", { counts: { working: 1, done: 1 } }).counts.total, 2);
});

test("retry helpers: only a failed message drops its reason while the retry is out, copies leave the input alone, and the server's copy replaces ours", () => {
  const { withRetrying, overlayRetries, applyRetryResult, deliveryState } = require("./super-core.js");
  const failedMsg = { id: "m-2", role: "user", text: "发吧", delivered: false, delivery_error: "Super 一直在忙" };
  const threads = [
    { id: "a", messages: [{ id: "m-1", role: "super", text: "x" }, failedMsg] },
    { id: "b", working: true, messages: [{ id: "m-1", role: "user", delivered: false }] },
  ];
  const retrying = withRetrying(threads, "a", "m-2");
  assert.equal(deliveryState(retrying[0].messages[1]), "queued");
  assert.equal("delivery_error" in retrying[0].messages[1], false);
  assert.equal(failedMsg.delivery_error, "Super 一直在忙", "the input message is not mutated");
  assert.equal(retrying[0].messages[0], threads[0].messages[0], "other messages keep their objects");
  assert.equal(retrying[1], threads[1], "other threads keep their objects");
  for (const [tid, mid] of [["a", "m-1"], ["a", "m-9"], ["b", "m-1"], ["zz", "m-2"]]) {
    assert.equal(withRetrying(threads, tid, mid)[tid === "b" ? 1 : 0], threads[tid === "b" ? 1 : 0], `${tid}/${mid} is not a failed message`);
  }
  assert.deepEqual(withRetrying([{ id: "a" }], "a", "m-2"), [{ id: "a" }], "a thread without messages is left alone");
  assert.deepEqual(withRetrying(null, "a", "m-2"), []);

  assert.equal(deliveryState(overlayRetries(threads, [["a", "m-2"]])[0].messages[1]), "queued");
  assert.equal(deliveryState(overlayRetries(threads, new Map([["a\nm-2", ["a", "m-2"]]]).values())[0].messages[1]), "queued");
  assert.equal(overlayRetries(threads, new Map().values()), threads);
  assert.equal(overlayRetries(threads, null), threads);

  const copy = { id: "a", working: true, done: false, messages: [{ id: "m-2", role: "user", delivered: false, retried_at: "2026-11-27T08:10:00Z" }] };
  const fromServer = applyRetryResult(threads, "a", { ok: true, retried: true, thread: copy, counts: { active: 2, working: 2, done: 0, total: 2, unread: 0 } });
  assert.equal(fromServer.threads[0], copy);
  assert.deepEqual(fromServer.counts, { active: 2, working: 2, done: 0, total: 2, unread: 0 });
  const bare = applyRetryResult(threads, "a", { ok: true, thread: { id: "b" } });
  assert.equal(bare.threads[0], threads[0], "another thread's copy is ignored");
  assert.deepEqual(bare.counts, { active: 2, working: 1, done: 0, total: 2, unread: 1 }, "no counts: a local count");
});

test("renderThreadList shows pinned active threads under 置顶 with a quiet pin on each card, and a pin changes the list signature", () => {
  const { core, document } = loadCoreWithParsingDOM();
  const list = document.createElement("div");
  const threads = [
    { id: "a", title: "待办", working: true, updated_at: "2026-11-27T09:00:00Z", messages: [] },
    { id: "p", title: "算力与机器每日巡检", pinned: true, updated_at: "2026-11-27T08:00:00Z", messages: [] },
    { id: "d", title: "已完成置顶", done: true, pinned: true, updated_at: "2026-11-27T08:30:00Z", messages: [] },
    { id: "e", title: "旧事", done: true, updated_at: "2026-11-27T07:00:00Z", messages: [] },
  ];
  const ids = () => list.querySelectorAll(".sv-card").map((c) => c.dataset.id);
  const opts = (extra) => ({ filter: "active", doneExpanded: false, selectedId: "p", onSelect() {}, onToggleDone() {}, ...extra });
  core.renderThreadList(list, threads, opts());
  assert.deepEqual(ids(), ["p", "a"]);
  const groups = list.querySelectorAll(".sv-group");
  assert.deepEqual(groups.map((g) => g.dataset.group), ["pinned", "active"]);
  assert.equal(groups[0].textContent, "置顶1");
  assert.ok(groups[0].querySelector(".sv-group-ico .sv-pin-body"), "the heading carries the pin");
  assert.equal(list.querySelector(".sv-done-toggle"), null);
  const [pinnedCard, activeCard] = list.querySelectorAll(".sv-card");
  assert.equal(pinnedCard.dataset.pinned, "true");
  assert.equal(pinnedCard.dataset.selected, "true");
  const mark = pinnedCard.querySelector(".sv-card-pin");
  assert.equal(mark.attributes.role, "img");
  assert.equal(mark.attributes["aria-label"], "已置顶");
  assert.equal(mark.title, "已置顶");
  assert.ok(mark.querySelector(".sv-pin-body"));
  assert.equal(mark.parent.className, "sv-card-top", "beside the time, in the title row");
  assert.equal(activeCard.dataset.pinned, undefined);
  assert.equal(activeCard.querySelector(".sv-card-pin"), null);

  core.renderThreadList(list, threads, opts({ searchQuery: "事" }));
  assert.deepEqual(ids(), ["e"], "searching under 活跃 finds Done matches too");
  core.renderThreadList(list, threads, opts({ filter: "done" }));
  assert.deepEqual(ids(), ["d", "e"]);
  assert.equal(list.querySelector(".sv-card").dataset.pinned, "true", "the mark stays under a filter");
  core.renderThreadList(list, threads, opts({ filter: "working" }));
  assert.deepEqual(ids(), ["a"]);
  core.renderThreadList(list, [{ ...threads[1] }], opts());
  assert.deepEqual(ids(), ["p"], "a board of pinned active threads is not empty");

  const sig = (list) => core.listSignature(list, { activeFilter: "active" });
  assert.notEqual(sig(threads), sig(core.withPinned(threads, "a", true)));
  assert.equal(sig(threads), sig(core.withPinned(threads, "p", true)));
});

test("read marks: what anyone but the user wrote after the mark is unread, all of it while there is no mark", () => {
  const { unreadCount, firstUnreadId, latestMessageId, unreadByFilter, computeCounts } = require("./super-core.js");
  const msgs = [
    { id: "m-001", role: "incoming", sender: "Bob", text: "a" },
    { id: "m-002", role: "super", text: "b" },
    { id: "m-003", role: "user", text: "c" },
    { id: "m-004", role: "super", text: "d" },
    { id: "m-005", role: "incoming", sender: "Bob", text: "e" },
  ];
  const th = (mark, extra = {}) => ({ id: "t", done: true, messages: msgs, ...(mark === undefined ? {} : { read_msg_id: mark }), ...extra });
  assert.equal(unreadCount(th(undefined)), 4, "no mark: everything but the user's own");
  assert.equal(firstUnreadId(th(undefined)), "m-001");
  assert.equal(unreadCount(th("m-002")), 2, "the user's reply in between never counts");
  assert.equal(firstUnreadId(th("m-002")), "m-004");
  assert.equal(unreadCount(th("m-003")), 2);
  assert.equal(unreadCount(th("m-005")), 0);
  assert.equal(firstUnreadId(th("m-005")), "");
  assert.equal(unreadCount(th("m-404")), 4, "a mark no longer in the thread counts as none");
  assert.equal(unreadCount(th("")), 4);
  assert.equal(unreadCount(th(7)), 4);
  assert.equal(unreadCount({ id: "e", messages: [] }), 0);
  assert.equal(unreadCount({ id: "x" }), 0);
  assert.equal(unreadCount(null), 0);
  assert.equal(latestMessageId(th("m-001")), "m-005");
  assert.equal(latestMessageId({ messages: [{ id: "m-001" }, { text: "no id" }] }), "m-001");
  assert.equal(latestMessageId({}), "");

  const board = [
    th("m-005", { id: "a", done: false }),
    th("m-002", { id: "b", done: false, working: true }),
    th(undefined, { id: "c" }),
    th("m-005", { id: "d", done: false, working: true }),
    { id: "e", working: true, messages: [{ id: "m-001", role: "user", text: "只有我说过话" }] },
  ];
  assert.deepEqual(unreadByFilter(board), { active: 1, working: 1, done: 1 });
  assert.deepEqual(computeCounts(board), { active: 4, working: 3, done: 1, total: 5, unread: 2 }, "unread counts threads, like the gateway");
});

test("read marks only move forward and copy just the thread they touch; a read in flight beats a poll; a read reply brings the server's copy", () => {
  const { withReadMark, overlayReads, applyReadResult, unreadCount } = require("./super-core.js");
  const a = { id: "a", done: true, messages: [{ id: "m-001", role: "super" }, { id: "m-002", role: "super" }, { id: "m-003", role: "incoming" }], read_msg_id: "m-001" };
  const b = { id: "b", working: true, messages: [{ id: "m-001", role: "super" }] };
  const list = [a, b];
  const moved = withReadMark(list, "a", "m-003");
  assert.notEqual(moved, list);
  assert.equal(moved[0].read_msg_id, "m-003");
  assert.equal(moved[1], b, "other threads are not copied");
  assert.equal(a.read_msg_id, "m-001", "the input is not mutated");
  assert.equal(withReadMark(moved, "a", "m-002")[0], moved[0], "never backwards");
  assert.equal(withReadMark(list, "a", "m-001")[0], a, "the same mark changes nothing");
  assert.equal(withReadMark(list, "a", "m-404")[0], a, "nor does a message that is not there");
  assert.deepEqual(withReadMark(list, "zz", "m-001"), list);
  assert.equal(withReadMark(list, "b", "m-001")[1].read_msg_id, "m-001", "a first mark");
  assert.deepEqual(withReadMark(null, "a", "m-001"), []);

  const overlaid = overlayReads(list, new Map([["a", "m-003"], ["b", "m-404"]]));
  assert.equal(overlaid[0].read_msg_id, "m-003", "a poll from before the read keeps the read");
  assert.equal(overlaid[1], b);
  const further = [{ ...a, messages: [...a.messages, { id: "m-004", role: "super" }], read_msg_id: "m-004" }];
  assert.equal(overlayReads(further, new Map([["a", "m-003"]]))[0].read_msg_id, "m-004", "another device that read further wins");
  assert.deepEqual(overlayReads(list, null), list);

  const server = { ...a, read_msg_id: "m-003" };
  const res = applyReadResult(list, "a", { ok: true, thread_id: "a", read_msg_id: "m-003", thread: server, counts: { active: 1, working: 1, done: 1, total: 2, unread: 1 } });
  assert.equal(res.threads[0], server);
  assert.deepEqual(res.counts, { active: 1, working: 1, done: 1, total: 2, unread: 1 });
  const bare = applyReadResult(list, "a", { ok: true, read_msg_id: "m-003" });
  assert.equal(unreadCount(bare.threads[0]), 0, "no thread in the answer: the mark still moves");
  assert.deepEqual(bare.counts, { active: 1, working: 1, done: 1, total: 2, unread: 1 });
  assert.deepEqual(applyReadResult(list, "zz", { thread: { id: "zz" } }).threads, list);
});

test("in 活跃 only non-Done threads appear; Done threads stay under Done and surface during search", () => {
  const { visibleThreads } = require("./super-core.js");
  const said = [{ id: "m-001", role: "super", text: "巡检正常" }];
  const sample = [
    { id: "a", messages: said },
    { id: "w", working: true, messages: said, read_msg_id: "m-001" },
    { id: "d-new", done: true, messages: said },
    { id: "d-read", done: true, messages: said, read_msg_id: "m-001" },
    { id: "d-pin", done: true, messages: said, pinned: true },
    { id: "d-held", done: true, working: true, messages: said, read_msg_id: "m-001" },
    { id: "d-mine", done: true, messages: [{ id: "m-001", role: "user", text: "收到" }] },
  ];
  const overview = filterAndGroupThreads(sample, "active", false);
  assert.deepEqual(overview.fresh, []);
  assert.deepEqual(overview.active.map((t) => t.id), ["a", "w"]);
  assert.deepEqual(overview.done.map((t) => t.id), ["d-new", "d-read", "d-pin", "d-held", "d-mine"]);
  assert.equal(overview.doneCount, 5);
  assert.deepEqual(overview.pinned, []);
  assert.deepEqual(visibleThreads(sample, "active", false).map((t) => t.id), ["a", "w"]);
  assert.deepEqual(visibleThreads(sample, "active", true).map((t) => t.id), ["a", "w", "d-new", "d-read", "d-pin", "d-held", "d-mine"]);
  assert.deepEqual(visibleThreads(sample, "done", false).map((t) => t.id), ["d-pin", "d-new", "d-read", "d-held", "d-mine"], "the filters list as before");
  assert.deepEqual(visibleThreads(sample, "working", false).map((t) => t.id), ["w", "d-held"]);
});

test("cards carry the unread count after the latest line, and the 活跃 / 进行中 / Done segments carry accurate counts and unread dots", () => {
  const { core, document } = loadCoreWithParsingDOM();
  const list = document.createElement("div");
  const many = Array.from({ length: 120 }, (_, i) => ({ id: `m-${i + 1}`, role: "super", text: `第 ${i + 1} 条` }));
  const threads = [
    { id: "a", title: "待办", messages: [{ id: "m-001", role: "incoming", sender: "Bob", text: "能带日期吗？" }] },
    { id: "w", title: "进行", working: true, messages: [{ id: "m-001", role: "user", text: "看下" }] },
    { id: "d", title: "证书续期", done: true, messages: [{ id: "m-001", role: "super", text: "**已续期**到 2027-02" }] },
    { id: "z", title: "刷屏", done: true, working: true, messages: many },
    { id: "o", title: "旧事", done: true, messages: [{ id: "m-001", role: "super", text: "好了" }], read_msg_id: "m-001" },
  ];
  const opts = (extra) => ({ filter: "active", doneExpanded: false, selectedId: "", onSelect() {}, onToggleDone() {}, ...extra });
  core.renderThreadList(list, threads, opts());
  assert.deepEqual(list.querySelectorAll(".sv-card").map((c) => c.dataset.id), ["a", "w"]);
  assert.deepEqual(list.querySelectorAll(".sv-group").map((g) => g.dataset.group), ["active"]);
  assert.equal(list.querySelector(".sv-done-toggle"), null);
  const card = (id) => list.querySelector(`.sv-card[data-id="${id}"]`);
  assert.equal(card("a").dataset.unread, "true");
  assert.equal(card("w").dataset.unread, undefined, "the user's own message is not news");
  assert.equal(card("w").querySelector(".sv-unread"), null);
  assert.equal(card("a").querySelector(".sv-card-who").textContent, "Bob：");

  core.renderThreadList(list, threads, opts({ filter: "done" }));
  assert.deepEqual(list.querySelectorAll(".sv-card").map((c) => c.dataset.id), ["d", "z", "o"]);
  const row = card("d").querySelector(".sv-card-row");
  assert.deepEqual(row.children.map((c) => c.className), ["sv-card-preview", "sv-unread"]);
  assert.equal(row.children[0].textContent, "已续期到 2027-02");
  assert.equal(row.children[1].textContent, "1");
  assert.equal(row.children[1].title, "1 条未读");
  assert.equal(card("z").querySelector(".sv-unread").textContent, "99+");
  assert.equal(card("z").querySelector(".sv-unread").title, "120 条未读");
  assert.equal(card("o").dataset.unread, undefined);

  const sig = (t) => core.listSignature(t, { activeFilter: "active" });
  assert.notEqual(sig(threads), sig(core.withReadMark(threads, "d", "m-001")), "a read redraws the list");
  assert.equal(sig(threads), sig(core.withReadMark(threads, "o", "m-001")));

  const bar = document.createElement("div");
  bar.innerHTML = core.segmentsHTML();
  const segs = bar.querySelectorAll(".sv-seg-btn");
  core.syncSegments(segs, "active", core.computeCounts(threads), core.unreadByFilter(threads));
  assert.deepEqual(segs.map((s) => [s.dataset.filter, s.querySelector(".sv-seg-count").textContent, s.dataset.unread, s.title]), [
    ["active", "2", "false", ""],
    ["working", "2", "true", "进行中：1 个 Thread 有未读"],
    ["done", "3", "true", "Done：2 个 Thread 有未读"],
  ]);
  core.syncSegments(segs, "done", core.computeCounts(threads), core.unreadByFilter(threads));
  assert.equal(segs[0].dataset.unread, "true", "when viewing Done, 活跃 lights up if active threads have unread");
  assert.equal(segs[0].title, "活跃：1 个 Thread 有未读");
  core.syncSegments(segs, "done", core.computeCounts(threads));
  assert.deepEqual(segs.map((s) => s.dataset.unread), ["false", "false", "false"], "no unread info: no dots");
  assert.equal(segs[2].attributes["aria-pressed"], "true");
});

test("the 新消息 line goes before the first unread message (after its day separator), and moving it keeps every message node", () => {
  const items = [
    { id: "m-001", role: "super", text: "a", ts: "2026-11-26T08:00:00Z" },
    { id: "m-002", role: "super", text: "b", ts: "2026-11-27T08:00:00Z" },
    { id: "m-003", role: "super", text: "c", ts: "2026-11-27T08:01:00Z" },
  ];
  const kinds = (opts) => layoutStream(items, opts).map((e) => (e.kind === "msg" ? `${e.msg.id}${e.continued ? "+" : ""}` : e.kind));
  assert.deepEqual(kinds(), ["day", "m-001", "day", "m-002", "m-003+"]);
  assert.deepEqual(kinds({ unreadFrom: "m-002" }), ["day", "m-001", "day", "unread", "m-002", "m-003+"]);
  assert.deepEqual(kinds({ unreadFrom: "m-003" }), ["day", "m-001", "day", "m-002", "unread", "m-003"], "the message after the line shows its author again");
  assert.deepEqual(kinds({ unreadFrom: "m-404" }), kinds());

  const { core, document } = loadCoreWithParsingDOM();
  const container = document.createElement("div");
  const ctx = { openReports: new Set(), loadReport: async () => {} };
  const thread = { id: "th-1", messages: items };
  const msgKeys = () => container.children.filter((c) => !c.dataset.key.startsWith("day:")).map((c) => c.dataset.key);
  assert.equal(core.renderStream(container, thread, { ...ctx, unreadFrom: "m-002" }), 5, "the line is not counted");
  assert.deepEqual(msgKeys(), ["msg:m-001", "unread", "msg:m-002", "msg:m-003"]);
  const line = container.querySelector(".sv-unread-line");
  assert.equal(line.attributes.role, "separator");
  assert.equal(line.attributes["aria-label"], "以下是新消息");
  assert.equal(line.textContent, "新消息");
  const [first, second] = ["msg:m-001", "msg:m-002"].map((k) => container.children.find((c) => c.dataset.key === k));
  core.renderStream(container, thread, { ...ctx, unreadFrom: "m-003" });
  assert.deepEqual(msgKeys(), ["msg:m-001", "msg:m-002", "unread", "msg:m-003"]);
  assertSameNode(container.children.find((c) => c.dataset.key === "msg:m-001"), first);
  assertSameNode(container.children.find((c) => c.dataset.key === "msg:m-002"), second, "m-002 keeps its node");
  assertSameNode(container.querySelector(".sv-unread-line"), line, "and so does the line");
  core.renderStream(container, thread, ctx);
  assert.deepEqual(msgKeys(), ["msg:m-001", "msg:m-002", "msg:m-003"]);
});

test("shortCwd keeps local paths home-relative and collapses remote ones to machine:project", () => {
  assert.equal(shortCwd("/home/alice/demo-app", "local"), "~/demo-app");
  assert.equal(shortCwd("/home/alice/super", ""), "~/super");
  assert.equal(shortCwd("/home/alice/demo-app/", "LOCAL"), "~/demo-app");
  assert.equal(shortCwd("/home/alice", "local"), "~");
  assert.equal(shortCwd("/home/alice/super/scripts/helper", "local"), "~/super/scripts/helper");
  assert.equal(shortCwd("/home/alice/a/b/c/d", "local"), "~/a/…/d", "deep paths keep first and last segment");
  assert.equal(shortCwd("/srv/platform", "local"), "/srv/platform");
  assert.equal(shortCwd("/opt/a/b/c/d", ""), "/opt/…/d");
  assert.equal(shortCwd("/homework/x", "local"), "/homework/x");
  assert.equal(shortCwd("/", "local"), "/");

  assert.equal(shortCwd("/Users/bob/dev/sample-app", "mac"), "mac:sample-app");
  assert.equal(shortCwd("/Users/bob/dev/sample-app-main/", "mac"), "mac:sample-app-main");
  assert.equal(shortCwd("/Users/bob", "mac"), "mac:~");
  assert.equal(shortCwd("/opt/agy", "worker-2"), "worker-2:agy");

  assert.equal(shortCwd("", "local"), "");
  assert.equal(shortCwd(undefined, "mac"), "");
});

test("runtimeView builds dir and level · kind tags, the active dot, and null for light threads", () => {
  assert.deepEqual(
    runtimeView({ cwd: "/home/alice/demo-app", machine: "local", kind: "claude", level: "deep", model: "opus", active: true }),
    { dir: "~/demo-app", dirTitle: "/home/alice/demo-app", exec: "deep · claude", execTitle: "opus · 执行窗口在线", active: true },
  );
  assert.deepEqual(
    runtimeView({ cwd: "/Users/bob/dev/sample-app", machine: "mac", kind: "agy", level: "fast", model: "gemini-2.5-flash", active: false }),
    {
      dir: "mac:sample-app",
      dirTitle: "mac:/Users/bob/dev/sample-app",
      exec: "fast · agy",
      execTitle: "gemini-2.5-flash · 执行窗口已回收",
      active: false,
    },
  );
  // A live pane with nothing else still gets its dot.
  assert.deepEqual(runtimeView({ active: true }), { dir: "", dirTitle: "", exec: "", execTitle: "执行窗口在线", active: true });
  // Only a strict boolean true counts as live; non-strings are ignored.
  assert.equal(runtimeView({ cwd: "/home/u/x", active: "true" }).active, false);
  assert.equal(runtimeView({ cwd: 42, kind: ["claude"], level: { deep: 1 }, active: false }), null);
  // Light threads: no runtime, nothing displayable -> null.
  for (const empty of [undefined, null, "runtime", {}, { machine: "local" }, { model: "opus" }, { active: false }]) {
    assert.equal(runtimeView(empty), null, `runtimeView(${JSON.stringify(empty)})`);
  }
});

test("thread cards show thread ID pill instead of source tag and add quiet dir label when runtime exists", () => {
  const { core, document } = loadCoreWithDOM();
  const list = document.createElement("div");
  const threads = [
    {
      id: "live",
      title: "运行中",
      working: true,
      source: "私聊",
      messages: [],
      runtime: { cwd: "/home/alice/demo-app", machine: "local", kind: "claude", level: "deep", model: "opus", active: true },
    },
    {
      id: "mac",
      title: "Mac 已回收",
      source: "看板",
      messages: [],
      runtime: { cwd: "/Users/bob/dev/sample-app", machine: "mac", kind: "agy", level: "fast", active: false },
    },
    { id: "light", title: "纯轻量", source: "群聊 · Oncall", messages: [] },
    { id: "", title: "无编号", messages: [] },
  ];
  core.renderThreadList(list, threads, { filter: "all", doneExpanded: false, selectedId: "", onSelect() {}, onToggleDone() {} });
  const cards = Object.fromEntries(list.querySelectorAll(".sv-card").map((c) => [c.dataset.id, c]));

  const live = cards.live.querySelector(".sv-card-dir");
  assert.equal(live.querySelector(".sv-card-dir-text").textContent, "~/demo-app");
  assert.ok(live.querySelector(".sv-live"), "active thread shows the green dot");
  assert.equal(live.title, "/home/alice/demo-app · 执行窗口在线");
  assert.equal(live.parent.className, "sv-card-meta");
  assert.deepEqual(live.parent.children.map((c) => c.className), ["sv-flag sv-flag-working", "sv-card-id", "sv-card-dir"], "the working tag leads, then the thread id pill, then the dir");
  const liveId = cards.live.querySelector(".sv-card-id");
  assert.equal(liveId.textContent, "live");
  assert.equal(liveId.title, "来源：私聊");
  assert.equal(cards.live.querySelector(".sv-card-src"), null);

  const mac = cards.mac.querySelector(".sv-card-dir");
  assert.equal(mac.querySelector(".sv-card-dir-text").textContent, "mac:sample-app");
  assert.equal(mac.querySelector(".sv-live"), null, "closed pane: no dot");
  assert.equal(mac.title, "mac:/Users/bob/dev/sample-app");
  assert.equal(cards.mac.querySelector(".sv-card-id").textContent, "mac");
  assert.equal(cards.mac.querySelector(".sv-card-id").title, "来源：看板");

  assert.deepEqual(cards.light.querySelector(".sv-card-meta").children.map((c) => c.className), ["sv-card-id"]);
  assert.equal(cards.light.querySelector(".sv-card-id").textContent, "light");
  assert.equal(cards.light.querySelector(".sv-card-id").title, "来源：群聊 · Oncall");
  assert.equal(cards.light.querySelector(".sv-card-dir"), null);

  assert.equal(cards[""].querySelector(".sv-card-meta"), null, "id-less minimal thread gets zero extra elements");

  // The list re-renders when only the pane state changes.
  const closed = threads.map((t) => (t.id === "live" ? { ...t, runtime: { ...t.runtime, active: false } } : t));
  assert.notEqual(core.listSignature(threads, {}), core.listSignature(closed, {}));
});

test("renderRuntimeTags fills the detail header slot, keeps nodes across polls, and hides when empty", () => {
  const { core, document } = loadCoreWithDOM();
  const host = document.createElement("span");
  host.hidden = true;
  const live = { cwd: "/home/alice/super", machine: "local", kind: "claude", level: "deep", model: "opus", active: true };

  assert.equal(core.renderRuntimeTags(host, live), true);
  assert.equal(host.hidden, false);
  const [dir, exec] = host.children;
  assert.equal(host.children.length, 2);
  assert.equal(dir.className, "sv-tag sv-tag-dir");
  assert.equal(dir.textContent, "~/super");
  assert.equal(dir.title, "/home/alice/super");
  assert.equal(exec.className, "sv-tag sv-tag-exec");
  assert.equal(exec.textContent, "deep · claude");
  assert.equal(exec.title, "opus · 执行窗口在线");
  assert.equal(exec.children[0].className, "sv-live", "dot leads the level · kind tag");

  // Same runtime on the next poll: untouched nodes.
  core.renderRuntimeTags(host, { ...live });
  assert.equal(host.children[0], dir);
  assert.equal(host.children[1], exec);

  // Pane recycled: dot goes out, tags stay.
  core.renderRuntimeTags(host, { ...live, active: false });
  assert.equal(host.children.length, 2);
  assert.equal(host.querySelector(".sv-live"), null);
  assert.equal(host.children[1].title, "opus · 执行窗口已回收");

  // Mac project, then a light thread without runtime.
  core.renderRuntimeTags(host, { cwd: "/Users/bob/dev/sample-app", machine: "mac", kind: "agy", level: "fast" });
  assert.equal(host.children[0].textContent, "mac:sample-app");
  assert.equal(host.children[1].textContent, "fast · agy");
  assert.equal(core.renderRuntimeTags(host, undefined), false);
  assert.equal(host.hidden, true);
  assert.equal(host.children.length, 0);
});

// ---------------------------------------------------------------------------
// Local images: path resolution, parsing, safety, gallery and the viewer.
// ---------------------------------------------------------------------------

const ROOT = "/home/alice/super";
const IMG = (p) => `/api/image?path=${encodeURIComponent(p)}`;
const THUMB = (p, w = 640) => `/api/image?path=${encodeURIComponent(p)}&w=${w}`;
const srcsOf = (html) => [...html.matchAll(/<img\b[^>]*\bsrc="([^"]*)"/g)].map((m) => m[1].replaceAll("&amp;", "&"));
const thumbsOf = (html) => [...html.matchAll(/<a class="sv-img" [^>]*data-sv-img="([^"]*)"/g)].map((m) => m[1]);
const refsOf = (html) => [...html.matchAll(/<a class="sv-imgref" [^>]*data-sv-img="([^"]*)"/g)].map((m) => m[1]);

test("resolveImagePath maps file://, absolute, root-relative, ~/ and report-relative paths while blocking sensitive paths", () => {
  const { resolveImagePath, resolveBareImageRef, getImageRoots, DEFAULT_IMAGE_ROOTS } = require("./super-core.js");
  assert.deepEqual(getImageRoots(), [...DEFAULT_IMAGE_ROOTS]);
  assert.ok(DEFAULT_IMAGE_ROOTS.includes(`${ROOT}/state/media`), "default image roots include state/media");
  const shot = `${ROOT}/threads/th-014.d/ad512610_latest.png`;
  const report = `${ROOT}/threads/th-014.d`;
  for (const [ref, base, want] of [
    [shot, "", shot],
    [`file://${shot}`, "", shot],
    [`file://localhost${shot}`, "", shot],
    [`file://${ROOT}/threads/th-014.d/%E6%88%AA%E5%9B%BE%201.png`, "", `${ROOT}/threads/th-014.d/截图 1.png`],
    ["threads/th-014.d/5d024f8f_loading.png", "", `${ROOT}/threads/th-014.d/5d024f8f_loading.png`],
    ["threads/legacy-workers/w-005.d/a.JPG", "", `${ROOT}/threads/legacy-workers/w-005.d/a.JPG`],
    ["context/infra/net.webp", "", `${ROOT}/context/infra/net.webp`],
    ["~/super/threads/th-001.d/x.gif", "", `${ROOT}/threads/th-001.d/x.gif`],
    [`${ROOT}/state/media/img_v3_abc.jpg`, "", `${ROOT}/state/media/img_v3_abc.jpg`],
    ["~/super/state/media/pic.png", "", `${ROOT}/state/media/pic.png`],
    [`file://${ROOT}/state/media/img_v3_abc.jpg`, "", `${ROOT}/state/media/img_v3_abc.jpg`],
    [`<${ROOT}/threads/th-1.d/with space.jpeg>`, "", `${ROOT}/threads/th-1.d/with space.jpeg`],
    // Arbitrary readable paths outside super/threads/ now resolve cleanly too.
    ["/tmp/x.png", "", "/tmp/x.png"],
    ["/rc/runs/preview.webp", "", "/rc/runs/preview.webp"],
    ["~/work/out/shot.png", "", "/home/alice/work/out/shot.png"],
    ["wb_interaction.jpg", report, `${report}/wb_interaction.jpg`],
    ["./ad512610_latest.png", report, shot],
    ["shots/a.png", report, `${report}/shots/a.png`],
    ["../th-013.d/b.png", report, `${ROOT}/threads/th-013.d/b.png`],
    ["threads/th-2.d/c.png", report, `${ROOT}/threads/th-2.d/c.png`],
    // Not previewable: no anchor, wrong type, sensitive system/cred paths, other schemes.
    ["wb_interaction.jpg", "", ""],
    ["./a.png", "", ""],
    ["/single.png", "", ""],
    ["threads/th-014.d/report.md", "", ""],
    [`${ROOT}/threads/th-014.d/evil.svg`, "", ""],
    [`${ROOT}/threads/th-014.d/old.bmp`, "", ""],
    [`${ROOT}/state/media`, "", ""],
    [`${ROOT}/threads`, "", ""],
    ["../../../../../../etc/a.png", report, ""],
    ["/etc/passwd.png", "", ""],
    ["/proc/self/a.png", "", ""],
    ["/home/alice/.ssh/id.png", "", ""],
    ["/home/alice/.aws/cred.png", "", ""],
    ["https://evil.example/a.png", "", ""],
    ["http://10.0.0.1/a.png", "", ""],
    ["//evil.example/a.png", "", ""],
    ["data:image/png;base64,iVBORw0KGgo=", "", ""],
    ["javascript:alert(1)//.png", "", ""],
    ["blob:https://x/a.png", "", ""],
    [`file://evil.example${shot}`, "", ""],
    [`file:${shot}`, "", ""],
    [`file://${ROOT}/threads/a.png?x=1`, "", ""],
    [`file://${ROOT}/threads/%E0%A4%A.png`, "", ""],
    [`${ROOT}/threads/a\u0000.png`, "", ""],
    [`${ROOT}\\threads\\a.png`, "", ""],
    ["", "", ""],
  ]) {
    assert.equal(resolveImagePath(ref, base), want, `resolveImagePath(${JSON.stringify(ref)}, ${JSON.stringify(base)})`);
  }
  // Prose and code spans: a lone name never counts, even inside a report; a
  // report's own dir/… paths are read from its folder, and only there.
  assert.equal(resolveBareImageRef("ad512610_latest.png", report), "");
  assert.equal(resolveBareImageRef("./ad512610_latest.png", report), shot);
  assert.equal(resolveBareImageRef("threads/th-014.d/ad512610_latest.png"), shot);
  assert.equal(resolveBareImageRef("foo/threads/a.png"), "");
  for (const [token, base, want] of [
    ["trajectory/done/shots/desk-2-done.png", report, `${report}/trajectory/done/shots/desk-2-done.png`],
    ["1440x900/lobby-host-ready.png", report, `${report}/1440x900/lobby-host-ready.png`],
    ["shots/../../th-013.d/b.png", report, `${ROOT}/threads/th-013.d/b.png`],
    ["trajectory/done/shots/desk-2-done.png", "", ""],
    ["shots/../../../../.ssh/a.png", report, ""],
    ["shots/../../../../../../etc/a.png", report, ""],
    ["ls shots/a.png", report, ""],
    ["shots/a.png --full", report, ""],
    ["shots/a b.png", report, ""],
  ]) {
    assert.equal(resolveBareImageRef(token, base), want, `resolveBareImageRef(${JSON.stringify(token)}, ${JSON.stringify(base)})`);
  }
});

test("setImageRoots follows the gateway's roots for shorthand & ~/ expansion and ignores junk", () => {
  const core = require("./super-core.js");
  try {
    assert.equal(core.setImageRoots(["/srv/board/threads/", "relative", 7, "/", "/srv/board/threads"]), true);
    assert.deepEqual(core.getImageRoots(), ["/srv/board/threads"]);
    assert.equal(core.resolveImagePath("threads/a.png"), "/srv/board/threads/a.png");
    assert.equal(core.resolveImagePath(`${ROOT}/threads/a.png`), `${ROOT}/threads/a.png`, "explicit absolute paths remain allowed");
    assert.equal(core.resolveImagePath("~/x/threads/a.png"), "", "no home under /srv");
    for (const junk of [undefined, null, "x", [], ["relative"], [42]]) {
      assert.equal(core.setImageRoots(junk), false);
      assert.deepEqual(core.getImageRoots(), ["/srv/board/threads"]);
    }
  } finally {
    core.setImageRoots([...core.DEFAULT_IMAGE_ROOTS]);
  }
});

test("Markdown images, image links, bare paths and code spans become thumbnails", () => {
  const a = `${ROOT}/threads/th-014.d/ad512610_latest.png`;
  const b = `${ROOT}/threads/th-014.d/5d024f8f_loading.png`;
  const c = `${ROOT}/threads/legacy-workers/w-005.d/crop.jpg`;
  const md = [
    `![修复前](${a}) ![修复后](file://${b})`,
    "",
    `对照 [ad512610_latest.png](file://${a})（iOS），原图在 threads/th-014.d/5d024f8f_loading.png。`,
    "",
    `- 截图：\`${c}\``,
    "- 命令：`cp threads/th-014.d/x.png /tmp/`",
    "",
    "| 端 | 图 |",
    "| --- | --- |",
    `| iOS | ![](${ROOT}/threads/th-014.d/zoom_latest.png) |`,
  ].join("\n");
  const html = renderSafeMarkdown(md);

  // Paragraph of only images: a two-up gallery, no empty <p>, alt as caption.
  assert.match(html, /^<div class="sv-gallery" data-layout="row"><a class="sv-img" /);
  assert.deepEqual(thumbsOf(html), [a, b, c, `${ROOT}/threads/th-014.d/zoom_latest.png`]);
  assert.match(html, /<span class="sv-img-cap">修复前<\/span>/);
  assert.match(html, /alt="修复后"/);
  assert.deepEqual(srcsOf(html), [THUMB(a), THUMB(b), THUMB(c), THUMB(`${ROOT}/threads/th-014.d/zoom_latest.png`)]);
  assert.match(html, new RegExp(`href="${IMG(a).replaceAll(/[.*+?^${}()|[\]\\]/g, "\\$&")}"`));
  // Later mentions of an image already shown become references only.
  assert.deepEqual(refsOf(html), [a, b]);
  assert.match(html, /对照 <a class="sv-imgref" href="[^"]+" target="_blank" rel="noopener" data-sv-img="[^"]+" title="[^"]+"><svg[^>]*>.*?<\/svg>ad512610_latest\.png<\/a>（iOS），原图在 <a class="sv-imgref"[^>]*>.*?threads\/th-014\.d\/5d024f8f_loading\.png<\/a>。<\/p>/);
  // A code span that is just a path keeps its code and gains the thumbnail
  // inside the list item; a command mentioning a path stays plain code.
  assert.match(html, new RegExp(`<li>截图：<code>${c.replaceAll(".", "\\.")}</code><div class="sv-gallery" data-layout="single">`));
  assert.match(html, /<li>命令：<code>cp threads\/th-014\.d\/x\.png \/tmp\/<\/code><\/li>/);
  // Table images stay in their cell, compact.
  assert.match(html, /<td>(?:<\/td>)?<div class="sv-gallery is-compact" data-layout="single">/);
});

test("fenced code blocks never turn paths into images", () => {
  const path = `${ROOT}/threads/th-014.d/ad512610_latest.png`;
  const html = renderSafeMarkdown(["```", path, `![x](${path})`, `[y](file://${path})`, "```", "", "~~~sh", `open ${path}`, "~~~"].join("\n"));
  assert.doesNotMatch(html, /<img\b|sv-img|sv-gallery|data-sv-img/);
  assert.match(html, /<pre><code>\/home\/alice\/super\/threads\/th-014\.d\/ad512610_latest\.png\n!\[x\]/);
});

test("report-relative images resolve against the report folder", () => {
  const base = `${ROOT}/threads/th-014.d`;
  const md = "![交互](wb_interaction.jpg)\n\n见 ./ad512610_latest.png 和 [对照](../th-013.d/prev.png)";
  const html = renderSafeMarkdown(md, { baseDir: base });
  assert.deepEqual(thumbsOf(html), [`${base}/wb_interaction.jpg`, `${base}/ad512610_latest.png`, `${ROOT}/threads/th-013.d/prev.png`]);
  // The same text outside a report has no anchor for bare names.
  const plain = renderSafeMarkdown(md);
  assert.doesNotMatch(plain, /<img\b/);
  assert.match(plain, /<p>交互<\/p>|交互/);
});

test("a report's own dir/… image paths in prose and code spans resolve against its folder", () => {
  const base = `${ROOT}/threads/th-016.d`;
  const md = [
    "桌面实拍：trajectory/done/shots/desk-2-done.png",
    "",
    "- 大厅：`1440x900/lobby-host-ready.png`",
    "- 对照 `compare/p0-lobby-start-ready-1440.png`；命令 `ls shots/a.png` 不算",
    "",
    "敏感路径 shots/../../../../.ssh/x.png 与 ../../../../../../etc/y.png 都不算",
    "",
    "```",
    "trajectory/in-code-block.png",
    "```",
  ].join("\n");
  const html = renderSafeMarkdown(md, { baseDir: base });
  assert.deepEqual(thumbsOf(html), [
    `${base}/trajectory/done/shots/desk-2-done.png`,
    `${base}/1440x900/lobby-host-ready.png`,
    `${base}/compare/p0-lobby-start-ready-1440.png`,
  ]);
  assert.match(html, /<code>ls shots\/a\.png<\/code>/);
  assert.match(html, /<pre><code>trajectory\/in-code-block\.png<\/code><\/pre>/);
  // The same text in a message has no folder to read them from.
  assert.deepEqual(thumbsOf(renderSafeMarkdown(md)), []);
});

test("image parsing refuses remote, data:, javascript: and out-of-root sources and escapes everything", () => {
  const html = renderSafeMarkdown([
    "![远程](https://evil.example/track.png) ![协议](//evil.example/a.png) ![数据](data:image/png;base64,iVBORw0KGgo=)",
    "![脚本](javascript:alert(1)) ![越权](/etc/passwd.png) ![穿越](threads/../../.ssh/id.png) ![svg](threads/a.svg)",
    `[外链](https://evil.example/a.png) [本机](file://evil.example${ROOT}/threads/a.png) /home/alice/.ssh/key.png`,
    `![" onerror="alert(1)](${ROOT}/threads/q.png)`,
    `${ROOT}/threads/x"onload="alert(2).png ${ROOT}/threads/<b>.png`,
    `![t](<${ROOT}/threads/a"b<c>.png>)`,
  ].join("\n"));
  const srcs = srcsOf(html);
  assert.ok(srcs.length > 0);
  for (const src of srcs) assert.match(src, /^\/api\/image\?path=%2Fhome%2Falice%2Fsuper%2Fthreads%2F/);
  assert.doesNotMatch(html, /src="(?:https?:|\/\/|data:|javascript:|blob:)/i);
  assert.doesNotMatch(html, /href="(?:javascript|data|blob):/i);
  // A web image is only ever a link, never loaded.
  assert.match(html, /<a href="https:\/\/evil\.example\/track\.png" target="_blank" rel="noopener noreferrer">远程<\/a>/);
  assert.doesNotMatch(html, /<img[^>]*evil\.example/);
  // Attribute values cannot be broken out of: every quote and bracket in a
  // caption or path is escaped, and paths are percent-encoded in URLs.
  assert.match(html, /alt="&quot; onerror=&quot;alert\(1\)"/);
  assert.match(html, /data-sv-img="\/home\/alice\/super\/threads\/a&quot;b&lt;c&gt;\.png"/);
  assert.ok(srcs.includes(THUMB(`${ROOT}/threads/a"b<c>.png`)));
  const tags = html.match(/<[a-z][^>]*>/gi) || [];
  for (const tag of tags) {
    const names = [...tag.matchAll(/\s([a-z-]+)="[^"]*"/gi)].map((m) => m[1].toLowerCase());
    assert.ok(names.every((n) => !n.startsWith("on")), `event handler attribute in ${tag}`);
  }
  assert.doesNotMatch(html, /<b>|<script/i);
});

test("plain-text messages auto-detect image paths and append thumbnails", () => {
  const a = `${ROOT}/threads/th-014.d/ad512610_latest.png`;
  const html = renderSafeRichText(`看下 ${a}，还有 file://${ROOT}/threads/th-014.d/zoom.png\n以及 https://x.com/a.png <script>`);
  assert.deepEqual(refsOf(html), [a, `${ROOT}/threads/th-014.d/zoom.png`]);
  assert.match(html, /<\/a>，还有 <a class="sv-imgref"/);
  assert.match(html, /\n以及 <a href="https:\/\/x\.com\/a\.png" target="_blank" rel="noopener noreferrer">https:\/\/x\.com\/a\.png<\/a> &lt;script&gt;<div class="sv-gallery" data-layout="row">/);
  assert.deepEqual(thumbsOf(html), [a, `${ROOT}/threads/th-014.d/zoom.png`]);
  // Quotes keep references but add no thumbnails; non-path text and sensitive paths stay untouched.
  assert.doesNotMatch(renderSafeRichText(`引用 ${a}`, { gallery: false }), /sv-gallery/);
  assert.equal(renderSafeRichText("普通文本 a.png /etc/passwd.png 3/4.png"), "普通文本 a.png /etc/passwd.png 3/4.png");
  assert.deepEqual(thumbsOf(renderSafeRichText("外部图 /tmp/x.png")), ["/tmp/x.png"]);
});

test("previews flatten Markdown images", () => {
  const { stripMarkdown } = require("./super-core.js");
  assert.equal(stripMarkdown("看 ![截图](threads/a.png) 和 ![](b.png)"), "看 [图片] 截图 和 [图片]");
  assert.equal(threadPreviewText({ messages: [{ role: "super", text: "### 结论\n![修复后](threads/a.png)" }] }), "结论 [图片] 修复后");
});

// A fake DOM that parses the renderer's own (well-formed) HTML, enough to
// exercise hydration, reconciliation and the viewer without a browser.
function makeParsingDocument() {
  const VOID = new Set(["img", "br", "hr", "input", "rect", "circle", "path"]);
  const decode = (s) => s.replace(/&(lt|gt|quot|#39|amp);/g, (_, e) => ({ lt: "<", gt: ">", quot: '"', "#39": "'", amp: "&" })[e]);
  const doc = { activeElement: null };
  const siblingAfter = (node) => {
    const list = node.parent?.childNodes || [];
    return list[list.indexOf(node) + 1] || null;
  };
  class Text {
    constructor(text) { this.nodeType = 3; this.textContent = text; treeLinks(this, ["parent"]); }
    get parentNode() { return this.parent; }
    get nextSibling() { return siblingAfter(this); }
  }
  class El {
    constructor(tag) {
      this.nodeType = 1;
      this.tagName = String(tag).toUpperCase();
      treeLinks(this, ["children", "childNodes", "parent"]);
      this.dataset = {};
      this.attributes = {};
      this.style = {};
      this.className = "";
      this.hidden = false;
      this.disabled = false;
      this.inert = false;
      this.listeners = {};
      this.scrollTop = 0;
      this.scrollLeft = 0;
      this.complete = false;
      this.naturalWidth = 0;
      this.naturalHeight = 0;
      this.focusCalls = 0;
      if (this.tagName === "INPUT" || this.tagName === "TEXTAREA") this.value = "";
      if (this.tagName === "INPUT") this.checked = false;
      this._html = null;
      const self = this;
      this.classList = {
        add: (...c) => { const s = new Set(self.className.split(/\s+/).filter(Boolean)); c.forEach((x) => s.add(x)); self.className = [...s].join(" "); },
        remove: (...c) => { self.className = self.className.split(/\s+/).filter((x) => x && !c.includes(x)).join(" "); },
        toggle: (c, on) => { const want = on ?? !self.classList.contains(c); if (want) self.classList.add(c); else self.classList.remove(c); return want; },
        contains: (c) => self.className.split(/\s+/).includes(c),
      };
    }
    get parentNode() { return this.parent; }
    get firstChild() { return this.childNodes[0] || null; }
    get nextSibling() { return siblingAfter(this); }
    get offsetWidth() { return 0; }
    get clientWidth() { return 100; }
    get clientHeight() { return 100; }
    get isConnected() { let n = this; while (n.parent) n = n.parent; return n === doc.body; }
    get textContent() { return this.childNodes.map((c) => c.textContent).join(""); }
    set textContent(v) { this._clear(); if (String(v)) this._append(new Text(String(v))); }
    get innerHTML() {
      if (this._html !== null && this._html !== undefined) return this._html;
      return this.childNodes.map(serializeNode).join("");
    }
    set innerHTML(v) { this._clear(); const s = String(v); parseInto(this, s); this._html = s; }
    insertAdjacentHTML(_, v) { this._html = null; parseInto(this, String(v)); }
    _clear() { for (const c of this.childNodes) c.parent = null; this.children = []; this.childNodes = []; this._html = null; }
    _append(node) {
      if (node.parent) node.parent.removeChild(node);
      node.parent = this;
      this.childNodes.push(node);
      if (node.nodeType === 1) this.children.push(node);
      return node;
    }
    removeChild(node) {
      this._html = null;
      this.childNodes = this.childNodes.filter((c) => c !== node);
      this.children = this.children.filter((c) => c !== node);
      node.parent = null;
      return node;
    }
    appendChild(node) { this._html = null; return this._append(node); }
    insertBefore(node, ref) {
      this._html = null;
      if (!ref) return this._append(node);
      if (node.parent) node.parent.removeChild(node);
      node.parent = this;
      this.childNodes.splice(this.childNodes.indexOf(ref), 0, node);
      this.children = this.childNodes.filter((c) => c.nodeType === 1);
      return node;
    }
    remove() { this.parent?.removeChild(this); }
    setAttribute(k, v) {
      v = String(v);
      this.attributes[k] = v;
      if (k === "class") this.className = v;
      else if (k === "hidden") this.hidden = true;
      else if (k === "inert") this.inert = true;
      else if (k === "disabled") this.disabled = true;
      else if (k === "checked") this.checked = true;
      else if (k === "value") this.value = v;
      else if (k.startsWith("data-")) this.dataset[k.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase())] = v;
      else if (["src", "href", "alt", "title", "type", "rel", "target"].includes(k)) this[k] = v;
    }
    hasAttribute(k) { return k in this.attributes; }
    removeAttribute(k) {
      delete this.attributes[k];
      if (k === "class") this.className = "";
      else if (k === "hidden") this.hidden = false;
      else if (k === "inert") this.inert = false;
      else if (k === "disabled") this.disabled = false;
      else if (k === "checked") this.checked = false;
      else if (k.startsWith("data-")) delete this.dataset[k.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase())];
    }
    getAttribute(k) { return k === "src" || k === "href" ? (this[k] ?? null) : (this.attributes[k] ?? null); }
    addEventListener(name, fn) { (this.listeners[name] ||= []).push(fn); }
    removeEventListener(name, fn) { this.listeners[name] = (this.listeners[name] || []).filter((f) => f !== fn); }
    fire(name, extra = {}) {
      const ev = { type: name, target: this, button: 0, defaultPrevented: false, stopped: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() { this.stopped = true; }, ...extra };
      for (let n = this; n && !ev.stopped; n = n.parent) {
        ev.currentTarget = n;
        for (const fn of [...(n.listeners[name] || [])]) fn(ev);
        if (name === "load" || name === "error") break;
      }
      return ev;
    }
    click() { return this.fire("click"); }
    focus() {
      for (let p = this; p; p = p.parent) if (p.inert || p.hidden) return;
      doc.activeElement = this;
      this.focusCalls += 1;
    }
    select() { this.selectCalls = (this.selectCalls || 0) + 1; }
    scrollIntoView(opts) { this.scrollIntoViewCalls = (this.scrollIntoViewCalls || 0) + 1; this.lastScrollIntoView = opts; }
    blur() { if (doc.activeElement === this) doc.activeElement = doc.body; }
    getBoundingClientRect() { return { left: 0, top: 0, width: 100, height: 100 }; }
    contains(n) { for (let x = n; x; x = x.parent) if (x === this) return true; return false; }
    matches(sel) { return sel.split(/\s*,\s*/).some((one) => matchCompound(this, one.trim())); }
    closest(sel) { for (let n = this; n && n.nodeType === 1; n = n.parent) if (n.matches(sel)) return n; return null; }
    querySelectorAll(sel) {
      const parts = sel.trim().split(/\s+/);
      const out = [];
      const walk = (n) => n.children.forEach((c) => {
        let ok = matchCompound(c, parts[parts.length - 1]);
        if (ok && parts.length > 1) {
          let i = parts.length - 2;
          for (let a = c.parent; a && i >= 0; a = a.parent) if (a !== this && a.nodeType === 1 && matchCompound(a, parts[i])) i -= 1;
          ok = i < 0;
        }
        if (ok) out.push(c);
        walk(c);
      });
      walk(this);
      return out;
    }
    querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  }
  function serializeNode(node) {
    if (node.nodeType === 3) {
      return String(node.textContent ?? "")
        .replaceAll("&", "&amp;")
        .replaceAll("<", "&lt;")
        .replaceAll(">", "&gt;");
    }
    const tag = node.tagName.toLowerCase();
    const attrs = { ...(node.attributes || {}) };
    if (node.className && !("class" in attrs)) attrs.class = node.className;
    const attrStr = Object.entries(attrs)
      .map(([k, v]) => (v === "" ? ` ${k}` : ` ${k}="${String(v).replaceAll("&", "&amp;").replaceAll('"', "&quot;")}"`))
      .join("");
    if (VOID.has(tag)) return `<${tag}${attrStr}>`;
    const inner = node._html !== null && node._html !== undefined
      ? node._html
      : node.childNodes.map(serializeNode).join("");
    return `<${tag}${attrStr}>${inner}</${tag}>`;
  }
  function matchCompound(node, compound) {
    const m = compound.match(/^([a-z][\w-]*)?((?:\.[\w-]+)*)((?:\[[\w-]+(?:="[^"]*")?\])*)$/i);
    if (!m) throw new Error(`unsupported selector ${compound}`);
    if (m[1] && node.tagName !== m[1].toUpperCase()) return false;
    for (const cls of (m[2] || "").split(".").filter(Boolean)) if (!node.classList.contains(cls)) return false;
    for (const [, attr, want] of (m[3] || "").matchAll(/\[([\w-]+)(?:="([^"]*)")?\]/g)) {
      const key = attr.startsWith("data-") ? attr.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase()) : "";
      if (key ? !(key in node.dataset) : !(attr in node.attributes)) return false;
      if (want !== undefined && String(key ? node.dataset[key] : node.attributes[attr]) !== want) return false;
    }
    return true;
  }
  function parseInto(parent, html) {
    const stack = [parent];
    const re = /<\/([a-z][\w-]*)\s*>|<([a-z][\w-]*)((?:\s+[\w:-]+(?:="[^"]*")?)*)\s*(\/?)>|([^<]+)/gi;
    for (const m of html.matchAll(re)) {
      const top = stack[stack.length - 1];
      if (m[1]) {
        const tag = m[1].toUpperCase();
        while (stack.length > 1 && stack.pop().tagName !== tag) { /* unwind */ }
      } else if (m[2]) {
        const node = new El(m[2]);
        for (const a of m[3].matchAll(/\s+([\w:-]+)(?:="([^"]*)")?/g)) node.setAttribute(a[1], decode(a[2] ?? ""));
        top._append(node);
        if (!m[4] && !VOID.has(m[2].toLowerCase())) stack.push(node);
      } else if (m[5]) {
        top._append(new Text(decode(m[5])));
      }
    }
  }
  doc.createElement = (tag) => new El(tag);
  doc.createTextNode = (text) => new Text(String(text));
  doc.getElementById = (id) => {
    const walk = (n) => {
      for (const c of n.children) {
        if (c.attributes.id === id) return c;
        const hit = walk(c);
        if (hit) return hit;
      }
      return null;
    };
    return walk(doc.body);
  };
  doc.body = new El("body");
  doc.activeElement = doc.body;
  return doc;
}

function loadCoreWithParsingDOM(extraWindow = {}) {
  const document = makeParsingDocument();
  const listeners = {};
  const window = {
    innerWidth: 1000,
    innerHeight: 800,
    scrollX: 0,
    scrollY: 0,
    scrollTo(x, y) { this.scrollX = x; this.scrollY = y; },
    setTimeout: () => 0,
    clearTimeout() {},
    navigator: { platform: "MacIntel" },
    addEventListener(type, fn, capture) { (listeners[type] ||= []).push({ fn, capture: Boolean(capture) }); },
    removeEventListener(type, fn) { listeners[type] = (listeners[type] || []).filter((l) => l.fn !== fn); },
    ...extraWindow,
  };
  const ctx = { window, document, console };
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "super-core.js"), "utf8"), ctx);
  const key = (type, key, extra = {}) => {
    const ev = { type, key, defaultPrevented: false, stopped: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() { this.stopped = true; }, ...extra };
    for (const l of [...(listeners[type] || [])]) if (l.capture) l.fn(ev);
    return ev;
  };
  const winEmit = (type, extra = {}) => {
    const ev = { type, defaultPrevented: false, stopped: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() { this.stopped = true; }, ...extra };
    for (const l of [...(listeners[type] || [])]) l.fn(ev);
    return ev;
  };
  return { core: window.HerdrSuperCore, document, window, listeners, key, winEmit, ctx };
}

test("fake DOM nodes keep their tree links out of assertion messages", () => {
  for (const document of [makeFakeDocument(), makeParsingDocument()]) {
    const a = document.createElement("div");
    const b = a.appendChild(document.createElement("span"));
    for (const node of [a, b]) {
      for (const link of ["parent", "children", "childNodes"]) {
        assert.equal(Object.keys(node).includes(link), false, `${link} must stay non-enumerable`);
      }
    }
    assert.equal(b.parent, a);
    assert.equal(a.children[0], b);
  }
});

test("thumbnails fade in once loaded, degrade to a file-name chip on error, and skip the fade when cached", () => {
  const { core, document } = loadCoreWithParsingDOM();
  const scope = document.createElement("div");
  document.body.appendChild(scope);
  scope.innerHTML = renderSafeMarkdown(`![a](threads/t.d/a.png) ![b](threads/t.d/b.png) ![c](threads/t.d/c.png)`);
  const [a, b, c] = scope.querySelectorAll("img.sv-img-el");
  c.complete = true;
  c.naturalWidth = 640;
  let loads = 0;
  core.hydrateMedia(scope, { onMediaLoad: () => { loads += 1; } });
  const card = (img) => img.closest(".sv-img");
  assert.equal(card(c).className, "sv-img is-loaded is-instant");
  a.fire("load");
  assert.equal(card(a).className, "sv-img is-loaded");
  b.fire("error");
  assert.equal(card(b).className, "sv-img is-broken");
  assert.match(card(b).title, /^无法预览：\/home\/alice\/super\/threads\/t\.d\/b\.png$/);
  assert.equal(card(b).querySelector(".sv-img-cap").textContent, "b");
  assert.equal(loads, 2);
  // Hydrating again (e.g. after a poll) attaches nothing twice.
  core.hydrateMedia(scope, {});
  assert.equal(a.listeners.load.length, 1);
  assert.equal(scope.querySelectorAll("a[data-sv-img]")[0].listeners.click.length, 1);
});

test("renderStream keeps image nodes across polls and reports render relative images", async () => {
  const { core, document, ctx: realm } = loadCoreWithParsingDOM();
  const container = document.createElement("div");
  document.body.appendChild(container);
  const ctx = { openReports: new Set(), loadReport: core.createReportLoader(() => {}) };
  const reportPath = `${ROOT}/threads/th-014.d/report.md`;
  const thread = {
    id: "th-014",
    messages: [
      { id: "m-1", role: "incoming", sender: "王五", text: `看图 ${ROOT}/threads/th-014.d/a.png`, ts: "2026-11-27T05:45:51Z" },
      { id: "m-2", role: "super", text: `截图：\`threads/th-014.d/b.png\`，详报见 ${reportPath}`, reports: [reportPath], ts: "2026-11-27T06:01:52Z" },
    ],
  };
  core.renderStream(container, thread, ctx);
  const [, incoming, superMsg] = container.children;
  const imgA = incoming.querySelector("img.sv-img-el");
  const imgB = superMsg.querySelector("img.sv-img-el");
  assert.equal(imgA.src, THUMB(`${ROOT}/threads/th-014.d/a.png`));
  assert.equal(imgB.src, THUMB(`${ROOT}/threads/th-014.d/b.png`));
  assert.ok(incoming.querySelector(".sv-msg-text.sv-media-scope .sv-gallery"), "plain-text gallery lives in the message scope");
  imgA.fire("load");

  // A poll appends a reply: both image nodes survive untouched.
  core.renderStream(container, { ...thread, messages: [...thread.messages, { id: "m-3", role: "user", text: "ok", delivered: false, ts: "2026-11-27T06:05:00Z" }] }, ctx);
  assert.equal(container.children[1].querySelector("img.sv-img-el"), imgA);
  assert.equal(container.children[2].querySelector("img.sv-img-el"), imgB);
  assert.match(imgA.closest(".sv-img").className, /is-loaded/);

  // Opening the report: report-relative images resolve against its folder.
  const requested = [];
  const fetchStub = async (url) => {
    requested.push(url);
    return { ok: true, status: 200, json: async () => ({ content: "![交互](wb_interaction.jpg)\n\n- ./zoom_latest.png" }) };
  };
  realm.fetch = fetchStub;
  {
    const chip = container.children[2].querySelector(".sv-mdref");
    chip.click();
    for (let i = 0; i < 4; i += 1) await new Promise((r) => setImmediate(r));
    const drawer = container.children[2].querySelector(".sv-report-drawer");
    assert.equal(requested.length, 1);
    const body = drawer.querySelector(".sv-report-body");
    assert.deepEqual(body.querySelectorAll("img.sv-img-el").map((n) => n.src), [
      THUMB(`${ROOT}/threads/th-014.d/wb_interaction.jpg`),
      THUMB(`${ROOT}/threads/th-014.d/zoom_latest.png`),
    ]);
    assert.ok(body.querySelector(".sv-md.sv-media-scope"));
    // Closing a non-home drawer clears its body DOM to free memory; reopening re-renders from cache without refetching.
    chip.click();
    assert.equal(body.innerHTML, "");
    chip.click();
    for (let i = 0; i < 4; i += 1) await new Promise((r) => setImmediate(r));
    assert.ok(body.querySelector("img.sv-img-el"));
    assert.equal(requested.length, 1);
  }
});

test("clicking an image opens native lightbox on body, adapts natively without size cache, traps keys and closes cleanly", () => {
  const { core, document, listeners, key } = loadCoreWithParsingDOM();
  const panel = document.createElement("section");
  document.body.appendChild(panel);
  const scope = document.createElement("div");
  scope.className = "sv-md sv-media-scope";
  panel.appendChild(scope);
  const a = `${ROOT}/threads/th-014.d/a.png`;
  const b = `${ROOT}/threads/th-014.d/b.png`;
  scope.innerHTML = renderSafeMarkdown(`![甲](${a}) ![乙](${b})\n\n再看 ${a}`);
  const other = document.createElement("div");
  other.className = "sv-media-scope";
  other.innerHTML = renderSafeMarkdown(`![丙](${ROOT}/threads/x.d/c.png)`);
  panel.appendChild(other);
  const imgs = scope.querySelectorAll("img.sv-img-el");
  imgs[0].complete = true;
  imgs[0].naturalWidth = 1600;
  imgs[0].naturalHeight = 900;
  core.hydrateMedia(panel, {});

  const terminal = document.createElement("textarea");
  document.body.appendChild(terminal);
  const thumbs = scope.querySelectorAll("a.sv-img");
  thumbs[1].focus();
  const click = thumbs[1].click();
  assert.equal(click.defaultPrevented, true, "plain click stays on the page");
  assert.equal(core.isImageViewerOpen(), true);
  const lb = document.body.querySelector(".sv-lb");
  assert.ok(lb, "native lightbox rendered");
  assert.equal(lb.parent, document.body, "viewer lives on body, outside the Panel");
  assert.equal(lb.getAttribute("role"), "dialog");
  assert.equal(lb.getAttribute("aria-modal"), "true");
  assert.equal(document.body.dataset.viewerOpen, "true");

  // Top bar elements: counter, caption with title tooltip, 1:1 toggle, open-original link, close button.
  assert.equal(lb.querySelector(".sv-lb-counter").textContent, "2 / 2", "pages through this document only");
  assert.equal(lb.querySelector(".sv-lb-caption").textContent, "乙");
  assert.equal(lb.querySelector(".sv-lb-caption").title, b);
  assert.equal(lb.querySelector(".sv-lb-zoom-btn").textContent, "1:1");
  assert.equal(lb.querySelector(".sv-lb-zoom-btn").getAttribute("aria-pressed"), "false");
  const openOrig = lb.querySelector(".sv-lb-open");
  assert.equal(openOrig.getAttribute("href"), IMG(b));
  assert.equal(openOrig.getAttribute("target"), "_blank");
  assert.equal(openOrig.getAttribute("rel"), "noopener");
  assert.equal(lb.querySelector(".sv-lb-close").getAttribute("aria-label"), "关闭 (Esc)");
  assert.equal(lb.querySelector(".sv-lb-next").disabled, true);
  assert.equal(lb.querySelector(".sv-lb-prev").disabled, false);

  // Renders full-res image directly in native <img> with loading spinner until load finishes.
  const imgB = lb.querySelector(".sv-lb-img");
  assert.equal(imgB.src, IMG(b), "opens the clicked image directly");
  assert.equal(lb.querySelector(".sv-lb-spinner").hidden, false, "shows loading spinner while fetching");
  imgB.naturalWidth = 2400;
  imgB.naturalHeight = 1500;
  imgB.complete = true;
  imgB.fire("load");
  assert.equal(lb.querySelector(".sv-lb-spinner").hidden, true, "hides spinner on load");

  // Arrow keys page; every key is kept from the page behind the viewer.
  const left = key("keydown", "ArrowLeft");
  assert.equal(left.stopped, true);
  assert.equal(left.defaultPrevented, true);
  assert.equal(lb.querySelector(".sv-lb-img").src, IMG(a));
  assert.equal(lb.querySelector(".sv-lb-thumb").hidden, false, "loaded thumb shown softly while full-res loads");
  assert.equal(lb.querySelector(".sv-lb-thumb").src, THUMB(a));
  assert.equal(lb.querySelector(".sv-lb-counter").textContent, "1 / 2");
  assert.equal(lb.querySelector(".sv-lb-prev").disabled, true);
  const imgA = lb.querySelector(".sv-lb-img");
  imgA.naturalWidth = 1600;
  imgA.naturalHeight = 900;
  imgA.complete = true;
  imgA.fire("load");
  assert.equal(lb.querySelector(".sv-lb-thumb").hidden, true, "thumb hidden once full-res loads");

  key("keydown", "ArrowLeft");
  assert.equal(lb.querySelector(".sv-lb-img").src, IMG(a), "stops at the first image");
  for (const type of ["keydown", "keypress", "keyup"]) assert.equal(key(type, "x").stopped, true, `${type} swallowed`);

  // Tab stays inside the dialog.
  const tab = key("keydown", "Tab");
  assert.equal(tab.defaultPrevented, true);
  assert.ok(lb.contains(document.activeElement));

  // Esc closes, unhooks ALL key/window listeners, clears DOM and hands focus back to the thumbnail.
  const esc = key("keydown", "Escape");
  assert.equal(esc.defaultPrevented, true);
  assert.equal(core.isImageViewerOpen(), false);
  assert.equal(document.body.querySelector(".sv-lb"), null);
  assert.equal(document.body.dataset.viewerOpen, undefined);
  assert.equal(document.activeElement, thumbs[1]);
  assert.equal(key("keydown", "x").stopped, false, "keys flow again after close");
  assert.ok(["keydown", "keypress", "keyup", "resize", "mousemove", "mouseup"].every((t) => (listeners[t] || []).length === 0));

  // A reference chip opens the same viewer; backdrop blank-area click closes it.
  const ref = scope.querySelector("a.sv-imgref");
  ref.click();
  const lb2 = document.body.querySelector(".sv-lb");
  assert.equal(lb2.querySelector(".sv-lb-img").src, IMG(a));
  lb2.querySelector(".sv-lb-img").click();
  assert.equal(core.isImageViewerOpen(), true, "clicking the image does not close");
  lb2.querySelector(".sv-lb-backdrop").click();
  assert.equal(core.isImageViewerOpen(), false, "backdrop click closes");
  assert.equal(document.body.querySelector(".sv-lb"), null);

  // Single image still shows 1 / 1 counter cleanly and hides prev/next arrows.
  other.querySelector("a.sv-img").click();
  const lb3 = document.body.querySelector(".sv-lb");
  assert.equal(lb3.querySelector(".sv-lb-counter").textContent, "1 / 1", "single image shows 1 / 1 counter");
  assert.equal(lb3.querySelector(".sv-lb-prev").hidden, true);
  assert.equal(lb3.querySelector(".sv-lb-next").hidden, true);
  lb3.querySelector(".sv-lb-close").click();
  assert.equal(core.isImageViewerOpen(), false);
  assert.equal(document.body.querySelector(".sv-lb"), null);

  // Modified clicks keep the browser's own new-tab behaviour.
  const meta = thumbs[0].fire("click", { metaKey: true });
  assert.equal(meta.defaultPrevented, false);
  assert.equal(core.isImageViewerOpen(), false);
});

test("viewer never refocuses a text field on touch devices and keeps open-original link available", () => {
  const { core, document, key } = loadCoreWithParsingDOM({
    matchMedia: (q) => ({ matches: q === "(pointer: coarse)" || q === "(display-mode: standalone)" }),
    navigator: { platform: "iPad", standalone: true },
  });
  const scope = document.createElement("div");
  scope.className = "sv-media-scope";
  document.body.appendChild(scope);
  scope.innerHTML = renderSafeMarkdown(`![a](${ROOT}/threads/a.png)`);
  core.hydrateMedia(scope, {});
  const terminal = document.createElement("textarea");
  terminal.className = "xterm-helper-textarea";
  document.body.appendChild(terminal);
  terminal.focus();
  scope.querySelector("a.sv-img").click();
  const lb = document.body.querySelector(".sv-lb");
  assert.ok(lb, "lightbox opens on touch device");
  const openOrig = lb.querySelector(".sv-lb-open");
  assert.ok(openOrig, "open-original link stays available in top bar");
  assert.equal(openOrig.getAttribute("href"), IMG(`${ROOT}/threads/a.png`));
  assert.notEqual(document.activeElement, terminal, "opening blurs the terminal (keyboard hides)");
  key("keydown", "Escape");
  assert.equal(core.isImageViewerOpen(), false);
  assert.equal(document.body.querySelector(".sv-lb"), null);
  assert.notEqual(document.activeElement, terminal, "closing does not pop the keyboard back up");
  assert.equal(terminal.focusCalls, 1);
});

// ---------------------------------------------------------------------------
// New thread: create result, draft storage, the composer, and the flow on the
// /_super/ page.
// ---------------------------------------------------------------------------

// DOM nodes are compared by identity with a short label: assert.equal would
// try to diff the whole circular fake tree when it fails.
const describeNode = (n) => (n && n.tagName ? `<${n.tagName.toLowerCase()} class="${n.className}">` : String(n));
function assertSameNode(actual, expected, msg = "") {
  if (actual !== expected) assert.fail(`${msg ? `${msg}: ` : ""}expected ${describeNode(expected)}, got ${describeNode(actual)}`);
}

const DRAFT_KEY = "herdr-super-new-thread";
const flush = async (n = 10) => {
  for (let i = 0; i < n; i += 1) await new Promise((r) => setImmediate(r));
};
const jsonResponse = (status, body) => ({
  ok: status >= 200 && status < 300,
  status,
  headers: { get: () => "application/json" },
  json: async () => JSON.parse(JSON.stringify(body)),
  text: async () => JSON.stringify(body),
});
const textResponse = (status, text) => ({
  ok: status >= 200 && status < 300,
  status,
  headers: { get: () => "text/plain; charset=utf-8" },
  json: async () => { throw new SyntaxError("not json"); },
  text: async () => text,
});

// Where the fake gateway saves the n-th upload, and the text a message with
// images gets (the gateway appends one Markdown image line per image).
const uploadPath = (n) => `${ROOT}/threads/uploads/20261128-08000${n}-00000000000000a${n}.png`;
const withImageLines = (body) =>
  [String(body.text || "").trim(), (body.images || []).map((p) => `![图片](${p})`).join("\n")].filter(Boolean).join("\n\n");
const pngFile = (name = "shot.png", type = "image/png", size = 3) => new File([new Uint8Array(size)], name, { type });

function memoryStorage(init = {}) {
  const m = new Map(Object.entries(init));
  return {
    getItem: (k) => (m.has(k) ? m.get(k) : null),
    setItem: (k, v) => { m.set(k, String(v)); },
    removeItem: (k) => { m.delete(k); },
  };
}

const segCount = (root, filter) =>
  root.querySelectorAll(".sv-seg-btn").find((b) => b.dataset.filter === filter).querySelector(".sv-seg-count").textContent;

// A tiny stand-in for the gateway's board API: GET lists, POST creates
// th-NNN, working, with an undelivered m-001 (read up to it), POST …/pin
// sets or clears the flag (pinReply(id, body) answers instead, to fail or
// hold it), POST …/read moves the read mark forward only (readReply likewise),
// POST …/done files a thread under Done or takes it out (doneReply likewise)
// and POST …/retry clears a delivery failure and hands the thread to Super
// (retryReply likewise).
// hold() parks the next GET after it has taken its snapshot, like a request
// answered before a write.
function fakeBoard(seed) {
  const threads = JSON.parse(JSON.stringify(seed ?? [
    {
      id: "th-001", title: "客户反馈：导出文件命名", source: "私聊", summary: "Bob：导出的文件名能带上日期吗？", reports: [],
      messages: [{ id: "m-001", role: "incoming", sender: "Bob", text: "导出的文件名能带上日期吗？", ts: "2026-11-27T06:40:00Z" }],
      read_msg_id: "m-001",
      updated_at: "2026-11-27T06:40:00Z",
    },
    { id: "th-002", title: "CI 偶发超时排查", working: true, source: "本地", summary: "已派 Thread 复现", reports: [], messages: [], updated_at: "2026-11-27T06:20:00Z" },
  ]));
  let gate = null;
  const { unreadCount } = require("./super-core.js");
  const board = {
    threads,
    posts: [],
    pins: [],
    reads: [],
    dones: [],
    retries: [],
    uploads: [],
    replies: [],
    uploadReply: null,
    pinReply: null,
    readReply: null,
    doneReply: null,
    retryReply: null,
    gets: 0,
    hold(promise) { gate = promise; },
    counts() {
      const c = { working: 0, done: 0, total: threads.length, unread: 0 };
      for (const t of threads) {
        if (t.working === true) c.working += 1;
        if (t.done === true) c.done += 1;
        if (unreadCount(t)) c.unread += 1;
      }
      return c;
    },
    applyRead(id, msgId) {
      const th = threads.find((t) => t.id === id);
      if (!th) return textResponse(404, "未找到对应的 Thread");
      const ids = th.messages.map((m) => m.id);
      if (!ids.includes(msgId)) return textResponse(400, "该 Thread 中没有这条消息");
      if (ids.indexOf(msgId) > ids.indexOf(th.read_msg_id)) th.read_msg_id = msgId;
      return jsonResponse(200, { ok: true, thread_id: id, read_msg_id: th.read_msg_id, thread: th, counts: board.counts() });
    },
    // Super (or a scheduled script) appends a message.
    note(id, text, role = "super") {
      const th = threads.find((t) => t.id === id);
      const msg = { id: `m-${String(th.messages.length + 1).padStart(3, "0")}`, role, text, ts: "2026-11-27T08:00:00Z" };
      th.messages.push(msg);
      th.updated_at = msg.ts;
      return msg;
    },
    applyPin(id, pinned) {
      const th = threads.find((t) => t.id === id);
      if (!th) return textResponse(404, "未找到对应的 Thread");
      if (pinned) th.pinned = true;
      else delete th.pinned;
      return jsonResponse(200, { ok: true, thread_id: id, pinned: Boolean(th.pinned), thread: th, counts: board.counts() });
    },
    applyDone(id, done) {
      const th = threads.find((t) => t.id === id);
      if (!th) return textResponse(404, "未找到对应的 Thread");
      if (typeof done !== "boolean") return textResponse(400, "缺少 done（true 或 false）");
      th.done = done;
      return jsonResponse(200, { ok: true, thread_id: id, done, thread: th, counts: board.counts() });
    },
    applyRetry(id, msgId) {
      const th = threads.find((t) => t.id === id);
      if (!th) return textResponse(404, "未找到对应的 Thread");
      const m = th.messages.find((x) => x.id === msgId);
      if (!m) return textResponse(400, "该 Thread 中没有这条消息");
      if (m.delivered === true) return jsonResponse(200, { ok: true, thread_id: id, retried: false, message: m, thread: th, counts: board.counts() });
      if (!m.delivery_error) return textResponse(409, "这条消息还在投递中");
      delete m.delivery_error;
      m.retried_at = "2026-11-27T08:10:00Z";
      // Sending it again hands the thread to Super, like a reply.
      th.working = true;
      th.done = false;
      return jsonResponse(200, { ok: true, thread_id: id, retried: true, message: m, thread: th, counts: board.counts() });
    },
    deliver(id, replyText) {
      const th = threads.find((t) => t.id === id);
      th.messages[0].delivered = true;
      th.messages.push({ id: "m-002", role: "super", text: replyText, ts: "2026-11-27T07:31:00Z" });
    },
    async fetch(url, opts = {}) {
      if (opts.method === "POST") {
        const read = /^\/api\/threads\/([^/]+)\/read$/.exec(url);
        if (read) {
          assert.equal(opts.credentials, "same-origin");
          assert.equal(opts.headers["Content-Type"], "application/json");
          const id = decodeURIComponent(read[1]);
          const body = JSON.parse(opts.body);
          assert.deepEqual(Object.keys(body), ["message_id"]);
          board.reads.push({ id, ...body });
          return board.readReply ? board.readReply(id, body) : board.applyRead(id, body.message_id);
        }
        const done = /^\/api\/threads\/([^/]+)\/done$/.exec(url);
        if (done) {
          assert.equal(opts.credentials, "same-origin");
          assert.equal(opts.headers["Content-Type"], "application/json");
          const id = decodeURIComponent(done[1]);
          const body = JSON.parse(opts.body);
          assert.deepEqual(Object.keys(body), ["done"]);
          board.dones.push({ id, ...body });
          return board.doneReply ? board.doneReply(id, body) : board.applyDone(id, body.done);
        }
        const retry = /^\/api\/threads\/([^/]+)\/retry$/.exec(url);
        if (retry) {
          assert.equal(opts.credentials, "same-origin");
          assert.equal(opts.headers["Content-Type"], "application/json");
          const id = decodeURIComponent(retry[1]);
          const body = JSON.parse(opts.body);
          assert.deepEqual(Object.keys(body), ["message_id"]);
          board.retries.push({ id, ...body });
          return board.retryReply ? board.retryReply(id, body) : board.applyRetry(id, body.message_id);
        }
        const pin = /^\/api\/threads\/([^/]+)\/pin$/.exec(url);
        if (pin) {
          assert.equal(opts.credentials, "same-origin");
          assert.equal(opts.headers["Content-Type"], "application/json");
          const id = decodeURIComponent(pin[1]);
          const body = JSON.parse(opts.body);
          board.pins.push({ id, ...body });
          return board.pinReply ? board.pinReply(id, body) : board.applyPin(id, body.pinned);
        }
        // An image upload: the raw file, saved under the next upload name.
        if (url === "/api/upload") {
          assert.equal(opts.credentials, "same-origin");
          board.uploads.push({ type: opts.headers["Content-Type"], body: opts.body });
          if (board.uploadReply) return board.uploadReply(opts, board.uploads.length);
          return jsonResponse(201, { ok: true, path: uploadPath(board.uploads.length), type: "image/png", bytes: 3 });
        }
        const reply = /^\/api\/threads\/([^/]+)\/reply$/.exec(url);
        if (reply) {
          assert.equal(opts.credentials, "same-origin");
          assert.equal(opts.headers["Content-Type"], "application/json");
          const id = decodeURIComponent(reply[1]);
          const body = JSON.parse(opts.body);
          board.replies.push({ id, ...body });
          const th = threads.find((t) => t.id === id);
          const msg = { id: `m-${String(th.messages.length + 1).padStart(3, "0")}`, role: "user", text: withImageLines(body), ts: "2026-11-27T08:20:00Z", delivered: false };
          th.messages.push(msg);
          Object.assign(th, { working: true, done: false, read_msg_id: msg.id, updated_at: msg.ts });
          return jsonResponse(200, { ok: true, thread_id: id, message: msg, thread: th, counts: board.counts() });
        }
        assert.equal(url, "/api/threads");
        const body = JSON.parse(opts.body);
        board.posts.push(body);
        const id = `th-${String(threads.length + 1).padStart(3, "0")}`;
        const thread = {
          id, title: body.title || (body.text || "图片").slice(0, 28), working: true, done: false, source: "看板", summary: "", reports: [],
          messages: [{ id: "m-001", role: "user", text: withImageLines(body), ts: "2026-11-27T07:30:00Z", delivered: false }],
          read_msg_id: "m-001",
          created_at: "2026-11-27T07:30:00Z", updated_at: "2026-11-27T07:30:00Z",
        };
        threads.unshift(thread);
        return jsonResponse(201, { ok: true, thread_id: id, message: thread.messages[0], thread, counts: board.counts() });
      }
      const reqPath = new URL(url, ORIGIN).pathname;
      if (reqPath === "/api/quota" || reqPath === "/api/super/config") {
        return jsonResponse(404, { error: "not found" });
      }
      board.gets += 1;
      const snapshot = jsonResponse(200, { threads, counts: board.counts(), image_roots: [] });
      const body = await snapshot.json();
      snapshot.json = async () => body;
      if (gate) {
        const g = gate;
        gate = null;
        await g;
      }
      return snapshot;
    },
  };
  return board;
}

// Runs super-core.js plus the page script against the parsing DOM.
const ORIGIN = "https://board.example.test";
function loadSuperApp(script, { html = "", bodyData = {}, narrow = false, touch = false, fetch, storage = memoryStorage(), local = memoryStorage(), standalone = false, innerHeight = 844, visualViewport = null, config = null, platform = "Linux x86_64", userAgent = "Mozilla/5.0 (X11; Linux x86_64)", maxTouchPoints = 0, colorScheme = null, historyLength = 1, historyState = null, abortController = null, eventSource = null } = {}) {
  const document = makeParsingDocument();
  document.body.innerHTML = html;
  Object.assign(document.body.dataset, bodyData);
  // The thread pane's scroller: a stream as tall as its box until a test
  // grows it (scrollHeight) or scrolls it (scrollTop, then fire("scroll")).
  const scroller = document.getElementById("detail-scroll");
  if (scroller) scroller.scrollHeight = 100;
  document.hidden = false;
  let focused = true;
  document.hasFocus = () => focused;
  const rootProps = {};
  const rootAttrs = {};
  const rootDataset = {};
  document.documentElement = {
    dataset: rootDataset,
    attributes: rootAttrs,
    setAttribute: (k, v) => {
      const s = String(v);
      rootAttrs[k] = s;
      if (k.startsWith("data-")) rootDataset[k.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase())] = s;
    },
    getAttribute: (k) => (k in rootAttrs ? rootAttrs[k] : null),
    style: {
      setProperty: (k, v) => { rootProps[k] = v; },
      removeProperty: (k) => { delete rootProps[k]; },
    },
  };
  const themeColorMeta = document.createElement("meta");
  themeColorMeta.setAttribute("name", "theme-color");
  themeColorMeta.setAttribute("content", "#111419");
  document.querySelector = (sel) => {
    if (sel === 'meta[name="theme-color"]') return themeColorMeta;
    return document.body.querySelector(sel);
  };
  const docListeners = {};
  document.addEventListener = (type, fn) => { (docListeners[type] ||= []).push(fn); };
  const winListeners = {};
  const vvListeners = {};
  const colorSchemeListeners = [];
  let currentColorScheme = colorScheme;
  const scrollCalls = [];
  const timers = new Map();
  let timerId = 0;
  const clearIntervalFn = (id) => { timers.delete(id); };
  const rafs = new Map();
  let rafId = 0;
  const resizeObservers = [];
  // One-shot timers wait for app.runTimers(ms): only those of exactly that
  // delay run (feedback and spinner timers never do).
  const timeouts = new Map();
  let timeoutId = 0;
  class FakeResizeObserver {
    constructor(cb) { this.cb = cb; this.targets = []; resizeObservers.push(this); }
    observe(target) { this.targets.push(target); }
    disconnect() { this.targets = []; }
    trigger() { this.cb(this.targets.map((target) => ({ target }))); }
  }
  const vv = visualViewport
    ? {
        height: innerHeight,
        offsetTop: 0,
        offsetLeft: 0,
        scale: 1,
        ...visualViewport,
        addEventListener: (type, fn) => { (vvListeners[type] ||= []).push(fn); },
        emit: (type, ev = {}) => { for (const fn of vvListeners[type] || []) fn(ev); },
      }
    : null;
  const window = {
    ResizeObserver: FakeResizeObserver,
    innerHeight,
    scrollX: 0,
    scrollY: 0,
    scrollTo: (x, y) => { scrollCalls.push([x, y]); window.scrollX = x; window.scrollY = y; },
    visualViewport: vv,
    navigator: { platform, userAgent, maxTouchPoints, standalone },
    sessionStorage: storage,
    localStorage: local,
    location: { origin: ORIGIN, href: `${ORIGIN}/`, assigned: [], replaced: [], assign(url) { this.assigned.push(url); }, replace(url) { this.replaced.push(url); } },
    history: {
      length: historyLength,
      state: historyState,
      pushed: [],
      pushState(state, title, url) {
        this.state = state;
        this.length += 1;
        this.pushed.push({ state, title, url });
      },
    },
    matchMedia: (q) => {
      if (q === "(prefers-color-scheme: light)") {
        return {
          get matches() { return currentColorScheme === "light"; },
          addEventListener: (type, fn) => { if (type === "change") colorSchemeListeners.push(fn); },
          removeEventListener: (type, fn) => {
            const i = colorSchemeListeners.indexOf(fn);
            if (i >= 0) colorSchemeListeners.splice(i, 1);
          },
        };
      }
      return { matches: (narrow && (q === "(max-width: 820px)" || q === "(max-width: 1100px)")) || (touch && q === "(pointer: coarse)") || (standalone && q === "(display-mode: standalone)") };
    },
    getComputedStyle: () => ({ lineHeight: "22px", paddingTop: "4px", paddingBottom: "10px" }),
    setTimeout: (fn, ms) => { timeoutId += 1; timeouts.set(timeoutId, { fn, ms }); return timeoutId; },
    clearTimeout: (id) => { timeouts.delete(id); },
    setInterval: (fn) => { timerId += 1; timers.set(timerId, fn); return timerId; },
    clearInterval: clearIntervalFn,
    requestAnimationFrame: (fn) => { rafId += 1; rafs.set(rafId, fn); return rafId; },
    cancelAnimationFrame: (id) => { rafs.delete(id); },
    addEventListener: (type, fn) => { (winListeners[type] ||= []).push(fn); },
    removeEventListener: (type, fn) => { winListeners[type] = (winListeners[type] || []).filter((f) => f !== fn); },
    dispatchEvent: () => true,
  };
  if (abortController) window.AbortController = abortController;
  if (eventSource) window.EventSource = eventSource;
  if (config) window.__SUPER_CONFIG__ = config;
  const ctx = { window, document, console, fetch, URL, URLSearchParams, clearInterval: clearIntervalFn, Event: class { constructor(type) { this.type = type; } } };
  if (abortController) ctx.AbortController = abortController;
  if (eventSource) ctx.EventSource = eventSource;
  vm.createContext(ctx);
  // The page's clock, which app.advance(ms) moves forward.
  vm.runInContext("(() => { const real = Date.now; let skew = 0; Date.now = () => real() + skew; globalThis.__advance = (ms) => { skew += ms; }; })();", ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "super-core.js"), "utf8"), ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, script), "utf8"), ctx);
  return {
    document,
    window,
    storage,
    local,
    rootProps,
    themeColorMeta,
    scrollCalls,
    vv,
    $: (id) => document.getElementById(id),
    emit: (type, event) => { for (const fn of winListeners[type] || []) fn(event); },
    docEmit: (type, event = {}) => { for (const fn of docListeners[type] || []) fn(event); },
    docKey: (key, extra = {}) => {
      const ev = { type: "keydown", key, defaultPrevented: false, stopped: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() { this.stopped = true; }, ...extra };
      for (const fn of docListeners.keydown || []) fn(ev);
      return ev;
    },
    setColorScheme(scheme) {
      currentColorScheme = scheme;
      const ev = { matches: scheme === "light" };
      for (const fn of [...colorSchemeListeners]) fn(ev);
    },
    setHidden(hidden) {
      document.hidden = hidden;
      for (const fn of docListeners.visibilitychange || []) fn({ type: "visibilitychange" });
      return flush();
    },
    // One polling tick: runs registered intervals plus any scheduled
    // self-scheduling poll timeout (without triggering unrelated timers).
    poll() {
      for (const fn of [...timers.values()]) fn();
      for (const [id, t] of [...timeouts]) {
        if (t.fn?.name !== "onPollTick" && t.ms !== 3500) continue;
        timeouts.delete(id);
        t.fn();
      }
      return flush();
    },
    pendingTimers: (ms) => [...timeouts.values()].filter((t) => t.ms === ms).length,
    timersList: () => [...timeouts.entries()].map(([id, t]) => ({ id, ms: t.ms, name: t.fn?.name || "" })),
    // Which timers of that delay are pending: the same ids mean the clock was not restarted.
    timerIds: (ms) => [...timeouts].filter(([, t]) => t.ms === ms).map(([id]) => id),
    runTimers(ms) {
      for (const [id, t] of [...timeouts]) {
        if (t.ms !== ms) continue;
        timeouts.delete(id);
        t.fn();
      }
      return flush();
    },
    runTimersWhere(pred) {
      for (const [id, t] of [...timeouts]) {
        if (!pred({ id, ms: t.ms, name: t.fn?.name || "" })) continue;
        timeouts.delete(id);
        t.fn();
      }
      return flush();
    },
    advance: (ms) => ctx.__advance(ms),
    flushRAF: () => {
      for (const [id, fn] of [...rafs]) { rafs.delete(id); fn(); }
    },
    triggerResize: () => { for (const ro of resizeObservers) ro.trigger(); },
    // The window gains or loses focus (another app in front on a desk).
    setFocus(on) {
      focused = on;
      for (const fn of winListeners[on ? "focus" : "blur"] || []) fn({ type: on ? "focus" : "blur" });
      return flush();
    },
  };
}

function pageBodyHTML() {
  const html = fs.readFileSync(path.join(__dirname, "super.html"), "utf8");
  return html.match(/<body[^>]*>([\s\S]*?)<script/)[1];
}

test("applyCreateResult puts the new thread first, replaces a polled copy and takes the server counts", () => {
  const { applyCreateResult } = require("./super-core.js");
  const old = [{ id: "th-001", done: true }, { id: "th-002", working: true }];
  const fresh = { id: "th-003", working: true, done: false, messages: [{ id: "m-001", role: "user", text: "hi", delivered: false }] };

  const r = applyCreateResult(old, { thread: fresh, counts: { active: 2, working: 2, done: 1, total: 3, unread: 0 } });
  assert.deepEqual(r.threads.map((t) => t.id), ["th-003", "th-001", "th-002"]);
  assert.equal(r.thread, fresh);
  assert.deepEqual(r.counts, { active: 2, working: 2, done: 1, total: 3, unread: 0 });
  assert.equal(old.length, 2, "the input list is left alone");

  // A poll already brought it in: no duplicate, the create response wins, and
  // missing counts are recomputed (total included).
  const r2 = applyCreateResult([{ id: "th-003", working: true, messages: [] }, ...old], { thread: fresh });
  assert.deepEqual(r2.threads.map((t) => t.id), ["th-003", "th-001", "th-002"]);
  assert.equal(r2.threads[0], fresh);
  assert.deepEqual(r2.counts, { active: 2, working: 2, done: 1, total: 3, unread: 0 });
  assert.equal(applyCreateResult(old, { thread: fresh, counts: { working: 2, done: 1 } }).counts.total, 3);

  for (const data of [null, undefined, {}, { thread: { title: "x" } }, { thread: { id: "" } }, { thread: { id: 7 } }]) {
    const r3 = applyCreateResult(old, data);
    assert.equal(r3.thread, null);
    assert.deepEqual(r3.threads.map((t) => t.id), ["th-001", "th-002"]);
    assert.deepEqual(r3.counts, { active: 1, working: 1, done: 1, total: 2, unread: 0 });
  }
});

test("new-thread draft lives under one fixed sessionStorage key and shrugs off junk or blocked storage", () => {
  const { readNewThreadDraft, writeNewThreadDraft, NEW_THREAD_DRAFT_KEY, NEW_THREAD_TITLE_MAX } = require("./super-core.js");
  assert.equal(NEW_THREAD_DRAFT_KEY, DRAFT_KEY);
  assert.equal(NEW_THREAD_TITLE_MAX, 120);
  const store = memoryStorage();
  assert.deepEqual(readNewThreadDraft(store), { title: "", text: "" });
  writeNewThreadDraft(store, { title: "导出命名", text: "带上日期\n第二行" });
  assert.deepEqual(JSON.parse(store.getItem(DRAFT_KEY)), { title: "导出命名", text: "带上日期\n第二行" });
  assert.deepEqual(readNewThreadDraft(store), { title: "导出命名", text: "带上日期\n第二行" });
  writeNewThreadDraft(store, { title: "", text: "" });
  assert.equal(store.getItem(DRAFT_KEY), null, "an empty draft removes the key");

  for (const raw of ["{", "42", '"x"', "null", '{"title":5,"text":["a"]}']) {
    store.setItem(DRAFT_KEY, raw);
    assert.deepEqual(readNewThreadDraft(store), { title: "", text: "" }, raw);
  }
  const blocked = {
    getItem() { throw new Error("denied"); },
    setItem() { throw new Error("quota"); },
    removeItem() { throw new Error("denied"); },
  };
  assert.deepEqual(readNewThreadDraft(blocked), { title: "", text: "" });
  assert.doesNotThrow(() => writeNewThreadDraft(blocked, { text: "x" }));
  assert.doesNotThrow(() => writeNewThreadDraft(blocked, {}));
  assert.doesNotThrow(() => writeNewThreadDraft(null, { text: "x" }));
  assert.deepEqual(readNewThreadDraft(undefined), { title: "", text: "" });
});

function loadComposer({ storage = memoryStorage(), fetchImpl = async () => jsonResponse(201, {}) } = {}) {
  const timeouts = new Map();
  let tid = 0;
  const env = loadCoreWithParsingDOM({
    navigator: { platform: "Linux x86_64" },
    getComputedStyle: () => ({ lineHeight: "22px", paddingTop: "4px", paddingBottom: "10px" }),
    setTimeout: (fn, ms) => { tid += 1; timeouts.set(tid, { fn, ms }); return tid; },
    clearTimeout: (id) => { timeouts.delete(id); },
  });
  env.ctx.fetch = fetchImpl;
  const calls = { created: [], cancel: 0, unauthorized: 0, draft: [], resize: 0 };
  const composer = env.core.createNewThreadComposer({
    storage,
    onCreated: (data) => calls.created.push(data),
    onCancel: () => { calls.cancel += 1; },
    onUnauthorized: () => { calls.unauthorized += 1; },
    onDraftChange: (has) => calls.draft.push(has),
    onResize: () => { calls.resize += 1; },
  });
  env.document.body.appendChild(composer.form);
  const q = (s) => composer.form.querySelector(s);
  return {
    ...env,
    storage,
    composer,
    calls,
    runTimers(ms) {
      for (const [id, t] of [...timeouts]) {
        if (ms !== undefined && t.ms !== ms) continue;
        timeouts.delete(id);
        t.fn();
      }
    },
    pendingTimers: (ms) => [...timeouts.values()].filter((t) => ms === undefined || t.ms === ms).length,
    form: composer.form,
    title: q(".sv-new-title"),
    text: q(".sv-new-text"),
    send: q(".sv-new-send"),
    cancel: q(".sv-new-cancel"),
    feedback: q(".sv-new-feedback"),
    hint: q(".sv-hint"),
  };
}

test("new-thread composer: a quiet title over a 1–6 row text box, restoring and saving the draft as you type", () => {
  const storage = memoryStorage({ [DRAFT_KEY]: JSON.stringify({ title: "旧标题", text: "接着写" }) });
  const c = loadComposer({ storage });
  assert.equal(c.title.attributes.placeholder, "可选标题，留空自动生成");
  assert.equal(c.title.attributes.maxlength, "120");
  assert.equal(c.text.attributes.placeholder, "输入你想让 Super 处理的事…");
  assert.equal(c.text.attributes.enterkeyhint, "send");
  assertSameNode(c.title.parent, c.text.parent, "title and text share one card");
  assertSameNode(c.hint, null, "no redundant shortcut hint in new-thread footer");
  assert.equal(c.send.attributes.title, "发送（Enter）");
  assert.equal(c.cancel.textContent, "取消");
  assert.match(c.send.textContent, /发送/);
  assert.equal(c.send.attributes.type, "submit");
  assert.equal(c.cancel.attributes.type, "button");
  assert.equal(c.title.value, "旧标题");
  assert.equal(c.text.value, "接着写");
  assert.equal(c.composer.hasDraft(), true);

  c.composer.focus();
  assertSameNode(c.document.activeElement, c.text, "focus lands in the text box, not the optional title");

  c.text.scrollHeight = 80;
  c.composer.sync();
  assert.equal(c.text.style.height, "80px");
  assert.equal(c.text.style.overflowY, "hidden");
  assert.ok(c.send.classList.contains("is-ready"));
  c.text.value = "接着写\n2\n3\n4\n5\n6\n7\n8";
  c.text.scrollHeight = 400;
  c.text.fire("input");
  assert.equal(c.text.style.height, `${22 * 6 + 14}px`, "stops growing at six rows");
  assert.equal(c.text.style.overflowY, "auto");
  c.text.value = "a";
  c.text.scrollHeight = 0;
  c.composer.sync();
  assert.equal(c.text.style.height, `${22 + 14}px`, "never below one row");
  assert.equal(c.calls.resize, 3, "each height change is reported to the host");

  c.text.value = "新的内容";
  c.text.fire("input");
  c.runTimers(250);
  assert.deepEqual(JSON.parse(storage.getItem(DRAFT_KEY)), { title: "旧标题", text: "新的内容" });
  assert.equal(c.calls.draft.at(-1), true);
  c.title.value = "";
  c.title.fire("input");
  c.text.value = "";
  c.text.fire("input");
  c.runTimers(250);
  assert.equal(storage.getItem(DRAFT_KEY), null);
  assert.equal(c.calls.draft.at(-1), false);
  assert.equal(c.composer.hasDraft(), false);
  assert.ok(!c.send.classList.contains("is-ready"));
});

test("new-thread composer keys: Enter and ⌘/Ctrl+Enter send, Shift+Enter inserts newline, Enter in title moves on, IME never sends, Esc cancels", async () => {
  const posts = [];
  const c = loadComposer({
    fetchImpl: async (url, opts) => {
      posts.push({ url, opts });
      return jsonResponse(201, { ok: true, thread: { id: "th-009", status: "working", messages: [] } });
    },
  });
  c.title.focus();
  assert.equal(c.title.fire("keydown", { key: "Enter", shiftKey: true }).defaultPrevented, false);
  const enterInTitle = c.title.fire("keydown", { key: "Enter" });
  assert.equal(enterInTitle.defaultPrevented, true);
  assertSameNode(c.document.activeElement, c.text);

  c.text.value = "排查一下";
  assert.equal(c.text.fire("keydown", { key: "Enter", shiftKey: true }).defaultPrevented, false, "Shift+Enter is a newline");
  assert.equal(c.text.fire("keydown", { key: "Enter", shiftKey: true, ctrlKey: true }).defaultPrevented, false);
  assert.equal(c.text.fire("keydown", { key: "Enter", shiftKey: true, metaKey: true }).defaultPrevented, false);
  assert.equal(c.text.fire("keydown", { key: "Enter", altKey: true }).defaultPrevented, false);
  assert.equal(c.text.fire("keydown", { key: "Enter", isComposing: true }).defaultPrevented, false);
  assert.equal(c.text.fire("keydown", { key: "Enter", keyCode: 229 }).defaultPrevented, false);
  assert.equal(c.text.fire("keydown", { key: "Enter", ctrlKey: true, isComposing: true }).defaultPrevented, false);
  assert.equal(c.text.fire("keydown", { key: "Enter", metaKey: true, keyCode: 229 }).defaultPrevented, false);
  assert.equal(c.cancel.fire("keydown", { key: "Enter" }).defaultPrevented, false, "Enter on a button does not submit the form");
  await flush();
  assert.equal(posts.length, 0);

  const esc = c.text.fire("keydown", { key: "Escape" });
  assert.equal(esc.defaultPrevented, true);
  assert.equal(esc.stopped, true, "Esc stops here instead of reaching the page or terminal");
  assert.equal(c.calls.cancel, 1);
  c.cancel.click();
  assert.equal(c.calls.cancel, 2);
  assert.equal(c.text.value, "排查一下", "cancel keeps the text");

  assert.equal(c.text.fire("keydown", { key: "Enter" }).defaultPrevented, true, "plain Enter sends");
  await flush();
  assert.equal(posts.length, 1);
  assert.equal(posts[0].url, "/api/threads");
  assert.equal(posts[0].opts.method, "POST");
  assert.equal(posts[0].opts.credentials, "same-origin");
  assert.equal(posts[0].opts.headers["Content-Type"], "application/json");
  assert.deepEqual(JSON.parse(posts[0].opts.body), { text: "排查一下" });
  assert.equal(c.calls.created[0].thread.id, "th-009");

  c.text.value = "兼容 Cmd+Enter";
  assert.equal(c.text.fire("keydown", { key: "Enter", metaKey: true }).defaultPrevented, true);
  await flush();
  assert.deepEqual(JSON.parse(posts[1].opts.body), { text: "兼容 Cmd+Enter" });

  c.text.value = "再来一条";
  assert.equal(c.text.fire("keydown", { key: "Enter", ctrlKey: true }).defaultPrevented, true);
  await flush();
  assert.deepEqual(JSON.parse(posts[2].opts.body), { text: "再来一条" });
});

test("new-thread composer submit: trims, sends the title only when given, clears the draft on success and keeps it on any failure", async () => {
  const storage = memoryStorage();
  const posts = [];
  let reply = null;
  const c = loadComposer({
    storage,
    fetchImpl: async (url, opts) => {
      posts.push(JSON.parse(opts.body));
      return typeof reply === "function" ? reply() : reply;
    },
  });

  // Nothing to send yet: no request, a hint, focus on the text box.
  c.title.value = "  只有标题 ";
  c.title.fire("input");
  c.form.fire("submit");
  await flush();
  assert.equal(posts.length, 0);
  assert.equal(c.feedback.textContent, "先写下要交给 Super 的事，或者加张图");
  assert.equal(c.feedback.dataset.tone, "error");
  assertSameNode(c.document.activeElement, c.text);
  c.text.value = "  导出文件名带上日期 \n";
  c.text.fire("input");
  assert.equal(c.feedback.textContent, "", "typing clears the error");

  // Gateway error: its message shows, the draft and the buttons come back.
  reply = textResponse(500, "新建 Thread 失败\n");
  c.form.fire("submit");
  await flush();
  assert.deepEqual(posts.at(-1), { text: "导出文件名带上日期", title: "只有标题" });
  assert.equal(c.feedback.textContent, "新建 Thread 失败");
  assert.equal(c.feedback.dataset.tone, "error");
  assert.equal(c.send.disabled, false);
  assert.equal(c.cancel.disabled, false);
  assert.equal(c.title.value, "  只有标题 ");
  assert.deepEqual(JSON.parse(storage.getItem(DRAFT_KEY)), { title: "  只有标题 ", text: "  导出文件名带上日期 \n" });
  reply = textResponse(413, "");
  c.form.fire("submit");
  await flush();
  assert.equal(c.feedback.textContent, "新建失败 (413)");

  reply = () => { throw new TypeError("Failed to fetch"); };
  c.form.fire("submit");
  await flush();
  assert.equal(c.feedback.textContent, "网络异常，草稿已保留");
  assert.equal(c.text.value, "  导出文件名带上日期 \n");

  reply = textResponse(401, "unauthorized");
  c.form.fire("submit");
  await flush();
  assert.equal(c.calls.unauthorized, 1, "signed out: the host sends the user to log in");
  assert.ok(storage.getItem(DRAFT_KEY), "and the draft waits for them");
  assert.equal(c.calls.created.length, 0);

  // In flight: a second submit is ignored and the buttons are locked.
  c.title.value = "";
  c.title.fire("input");
  let release;
  reply = () => new Promise((r) => { release = r; });
  c.form.fire("submit");
  c.text.fire("keydown", { key: "Enter", ctrlKey: true });
  await flush();
  assert.equal(posts.length, 5);
  assert.deepEqual(posts.at(-1), { text: "导出文件名带上日期" }, "an empty title is left out");
  assert.equal(c.composer.isSending(), true);
  assert.equal(c.send.disabled, true);
  assert.equal(c.cancel.disabled, true);
  assert.ok(c.send.querySelector(".sv-spinner"));
  assert.equal(c.feedback.textContent, "正在新建…");

  release(jsonResponse(201, { ok: true, thread: { id: "th-007", status: "working" } }));
  await flush();
  assert.equal(c.calls.created.length, 1);
  assert.equal(c.calls.created[0].thread.id, "th-007");
  assert.equal(c.text.value, "");
  assert.equal(c.title.value, "");
  assert.equal(storage.getItem(DRAFT_KEY), null);
  assert.equal(c.calls.draft.at(-1), false);
  assert.equal(c.composer.isSending(), false);
  assert.equal(c.send.disabled, false);
  assertSameNode(c.send.querySelector(".sv-spinner"), null);
  assert.equal(c.feedback.textContent, "");

  // Created but the body is unreadable: still a success, the host refreshes.
  c.text.value = "第三条";
  c.text.fire("input");
  reply = textResponse(201, "not json");
  c.form.fire("submit");
  await flush();
  assert.equal(c.calls.created.at(-1), null);
  assert.equal(storage.getItem(DRAFT_KEY), null);
});

test("page: + opens the composer in the detail pane, polls keep it, and a create opens the new thread despite a stale poll", async () => {
  const board = fakeBoard();
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch });
  await flush();
  const newBtn = app.$("new-thread-btn");
  assert.equal(app.$("detail-view").hidden, false, "desktop opens the first thread");
  assert.equal(app.$("detail-id").textContent, "th-001");
  assert.equal(newBtn.dataset.draft, "false");
  assert.equal(newBtn.attributes["aria-expanded"], "false");

  newBtn.click();
  const compose = app.$("compose-view");
  const text = app.$("compose-host").querySelector(".sv-new-text");
  const title = app.$("compose-host").querySelector(".sv-new-title");
  assert.equal(compose.hidden, false);
  assert.equal(app.$("detail-view").hidden, true);
  assert.equal(app.$("detail-empty").hidden, true);
  assert.equal(newBtn.attributes["aria-expanded"], "true");
  assertSameNode(app.document.activeElement, text);
  assert.ok(app.$("thread-list").querySelectorAll(".sv-card").every((card) => card.dataset.selected === "false"), "no card looks selected while composing");

  title.value = "导出命名";
  title.fire("input");
  text.value = "导出文件名能带上日期吗？";
  text.fire("input");
  assert.equal(newBtn.dataset.draft, "true");
  // th-001 (open before +) changes meanwhile: the composer keeps the pane.
  board.threads.find((t) => t.id === "th-001").messages.push({ id: "m-002", role: "incoming", sender: "Bob", text: "顺便加上时区", ts: "2026-11-27T07:20:00Z" });
  await app.poll();
  assert.equal(compose.hidden, false);
  assert.equal(app.$("detail-view").hidden, true);
  assertSameNode(app.$("compose-host").querySelector(".sv-new-text"), text);
  assert.equal(text.value, "导出文件名能带上日期吗？");
  assert.equal(title.value, "导出命名");
  assertSameNode(app.document.activeElement, text);

  // A poll answered before the create lands after it: it is dropped and
  // redone, so it cannot pull the page back to th-001.
  let release;
  board.hold(new Promise((r) => { release = r; }));
  const stalePoll = app.poll();
  text.fire("keydown", { key: "Enter", ctrlKey: true });
  await flush();
  assert.deepEqual(board.posts, [{ text: "导出文件名能带上日期吗？", title: "导出命名" }]);
  assert.equal(compose.hidden, true);
  assert.equal(app.$("detail-view").hidden, false);
  assert.equal(app.$("detail-id").textContent, "th-003");
  assert.equal(app.$("detail-title").textContent, "导出命名");
  assert.equal(app.$("detail-status").dataset.state, "working");
  assert.equal(app.$("detail-status").querySelector(".sv-status-label").textContent, "进行中");
  assert.match(app.$("detail-messages").textContent, /导出文件名能带上日期吗？/);
  assert.match(app.$("detail-messages").textContent, /投递中/);
  assert.equal(app.$("reply-feedback").textContent, "已新建 th-003，正在投递给 Super");
  assertSameNode(app.document.activeElement, app.$("reply-input"));
  assert.equal(segCount(app.$("filter-bar"), "working"), "2");
  assert.equal(segCount(app.$("filter-bar"), "active"), "3");
  assert.equal(app.document.title, "(1) Herdr Super");
  const selected = () => app.$("thread-list").querySelectorAll(".sv-card").filter((card) => card.dataset.selected === "true").map((card) => card.dataset.id);
  assert.deepEqual(selected(), ["th-003"]);
  assert.equal(app.storage.getItem(DRAFT_KEY), null);
  assert.equal(newBtn.dataset.draft, "false");
  assert.equal(newBtn.attributes["aria-expanded"], "false");

  const getsBefore = board.gets;
  release();
  await stalePoll;
  await flush();
  assert.equal(board.gets, getsBefore + 1, "the stale poll is redone at once");
  assert.equal(app.$("detail-id").textContent, "th-003", "still on the new thread");
  assert.deepEqual(selected(), ["th-003"]);

  board.deliver("th-003", "收到，已派 Thread 跟进");
  await app.poll();
  assert.match(app.$("detail-messages").textContent, /已送达/);
  assert.match(app.$("detail-messages").textContent, /收到，已派 Thread 跟进/);
});

test("page on an empty board: the empty state shows direct compose hub, and + 新建 / Esc toggles #compose-view", async () => {
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: fakeBoard([]).fetch });
  await flush();
  assert.equal(app.$("detail-empty").hidden, false);
  assert.ok(app.$("empty-compose-form"), "direct-compose hub form is present in empty state");
  assert.match(app.$("thread-list").textContent, /点右上角「新建」把事情交给 Super/);
  app.$("new-thread-btn").click();
  assert.equal(app.$("compose-view").hidden, false);
  assert.equal(app.$("detail-empty").hidden, true);
  const text = app.$("compose-host").querySelector(".sv-new-text");
  assertSameNode(app.document.activeElement, text);
  text.blur();
  app.docKey("Escape", { isComposing: true });
  assert.equal(app.$("compose-view").hidden, false, "IME Escape is left alone");
  app.docKey("Escape");
  assert.equal(app.$("compose-view").hidden, true);
  assert.equal(app.$("detail-empty").hidden, false);
  assertSameNode(app.document.activeElement, app.$("new-thread-btn"));
});

test("page on a phone: + slides the composer in, back keeps the draft, a reload restores it, Send opens the new thread", async () => {
  const storage = memoryStorage();
  const board = fakeBoard();
  let app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, narrow: true, touch: true, storage });
  await flush();
  assert.equal(app.document.body.dataset.mobileView, "list");
  assert.equal(app.$("detail-view").hidden, true, "phones start on the list");
  app.$("new-thread-btn").click();
  assert.equal(app.document.body.dataset.mobileView, "detail");
  const text = app.$("compose-host").querySelector(".sv-new-text");
  assertSameNode(app.document.activeElement, text, "tapping + focuses the box (inside the tap, so the keyboard may open)");
  text.value = "看下 iPad 横屏输入框被遮挡";
  text.fire("input");
  await app.poll();
  assert.equal(app.document.body.dataset.mobileView, "detail", "polls do not bounce back to the list");
  assert.equal(app.$("compose-view").hidden, false);
  assert.equal(text.value, "看下 iPad 横屏输入框被遮挡");
  app.$("compose-back-btn").click();
  assert.equal(app.document.body.dataset.mobileView, "list");
  assert.equal(app.$("compose-view").hidden, true);
  assert.equal(app.$("new-thread-btn").dataset.draft, "true");

  app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, narrow: true, touch: true, storage });
  await flush();
  const newBtn = app.$("new-thread-btn");
  assert.equal(newBtn.dataset.draft, "true", "the dot survives a reload");
  newBtn.click();
  const form = app.$("compose-host").querySelector(".sv-new");
  assert.equal(form.querySelector(".sv-new-text").value, "看下 iPad 横屏输入框被遮挡");
  form.fire("submit");
  await flush();
  assert.deepEqual(board.posts, [{ text: "看下 iPad 横屏输入框被遮挡" }]);
  assert.equal(app.document.body.dataset.mobileView, "detail");
  assert.equal(app.$("compose-view").hidden, true);
  assert.equal(app.$("detail-view").hidden, false);
  assert.equal(app.$("detail-id").textContent, "th-003");
  assertSameNode(app.document.activeElement, app.document.body, "touch: no field keeps focus, so the keyboard drops");
  await app.poll();
  assert.equal(app.document.body.dataset.mobileView, "detail");
  assert.equal(app.$("detail-id").textContent, "th-003");
});

// Three threads: one nobody is on, one working, one filed under Done. th-003
// stands in for the daily check that Super keeps pinned.
// Everything read, so pins are all that moves.
const pinSeed = () => [
  { id: "th-001", title: "客户反馈：导出文件命名", source: "私聊", summary: "Bob：导出的文件名能带上日期吗？", reports: [], messages: [{ id: "m-001", role: "incoming", sender: "Bob", text: "导出的文件名能带上日期吗？", ts: "2026-11-27T06:40:00Z" }], read_msg_id: "m-001", updated_at: "2026-11-27T06:40:00Z" },
  { id: "th-002", title: "CI 偶发超时排查", working: true, source: "本地", summary: "已派 Thread 复现", reports: [], messages: [], updated_at: "2026-11-27T06:20:00Z" },
  { id: "th-003", title: "算力与机器每日巡检", done: true, source: "定时", summary: "今日一切正常", reports: [], messages: [{ id: "m-001", role: "super", text: "今日一切正常", ts: "2026-11-27T05:00:00Z" }], read_msg_id: "m-001", updated_at: "2026-11-27T05:00:00Z" },
];
const cardIds = (app) => app.$("thread-list").querySelectorAll(".sv-card").map((c) => c.dataset.id);
const cardOf = (app, id) => app.$("thread-list").querySelector(`.sv-card[data-id="${id}"]`);
const pinState = (app, id = app.$("detail-id").textContent) => {
  const card = cardOf(app, id);
  const btn = card?.querySelector(".sv-swipe-pin");
  return {
    pressed: btn?.attributes["aria-pressed"] || "false",
    label: btn?.querySelector(".sv-swipe-pin-label")?.textContent || "置顶",
  };
};
const clickCardPin = (app, id = app.$("detail-id").textContent) => cardOf(app, id).querySelector(".sv-swipe-pin").click();
const clickCardDone = (app, id = app.$("detail-id").textContent) => cardOf(app, id).querySelector(".sv-swipe-done").click();
const allCounts = (app) => ["active", "working", "done"].map((f) => segCount(app.$("filter-bar"), f));

test("page: 置顶 floats the thread to the top at once, holds it through stale polls and the pending write, and leaves counts, draft and focus alone", async () => {
  const board = fakeBoard(pinSeed());
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch });
  await flush();
  assert.equal(app.$("detail-id").textContent, "th-001");
  assert.deepEqual(pinState(app, "th-001"), { pressed: "false", label: "置顶" });
  assert.deepEqual(cardIds(app), ["th-001", "th-002"], "活跃 tab lists only active threads");

  cardOf(app, "th-002").click();
  assert.equal(app.$("detail-id").textContent, "th-002");
  const input = app.$("reply-input");
  input.value = "明早再看一眼磁盘";
  input.fire("input");
  input.focus();

  // A poll that took its snapshot before the pin, and a write the server
  // has not answered yet.
  let releasePoll;
  board.hold(new Promise((r) => { releasePoll = r; }));
  const stalePoll = app.poll();
  let releasePin;
  const pinGate = new Promise((r) => { releasePin = r; });
  board.pinReply = async (id, body) => { await pinGate; return board.applyPin(id, body.pinned); };
  clickCardPin(app, "th-002");
  await flush();
  assert.deepEqual(board.pins, [{ id: "th-002", pinned: true }]);
  assert.deepEqual(cardIds(app), ["th-002", "th-001"], "up top before the server answers");
  assert.deepEqual(app.$("thread-list").querySelectorAll(".sv-group").map((g) => g.dataset.group), ["pinned", "active"]);
  assert.equal(cardOf(app, "th-002").dataset.pinned, "true");
  assert.equal(cardOf(app, "th-002").dataset.selected, "true");
  assert.deepEqual(pinState(app, "th-002"), { pressed: "true", label: "取消置顶" });
  assert.deepEqual(allCounts(app), ["2", "1", "1"], "counts never move with a pin");
  assert.equal(app.document.title, "Herdr Super");
  assert.equal(input.value, "明早再看一眼磁盘");
  assertSameNode(app.document.activeElement, input);

  clickCardPin(app, "th-002");
  await flush();
  assert.equal(board.pins.length, 1, "a second tap waits for the first");

  const shownCard = cardOf(app, "th-002");
  const gets = board.gets;
  releasePoll();
  await stalePoll;
  await flush();
  assert.equal(board.gets, gets + 1, "the stale poll is dropped and redone");
  assert.equal(board.threads[1].pinned, undefined, "the server has not pinned it yet…");
  assert.deepEqual(cardIds(app), ["th-002", "th-001"], "…and the list does not flicker back");
  assertSameNode(cardOf(app, "th-002"), shownCard, "not even re-rendered");
  assert.equal(pinState(app, "th-002").pressed, "true");

  releasePin();
  await flush();
  assert.equal(board.threads[1].pinned, true);
  assert.deepEqual(pinState(app, "th-002"), { pressed: "true", label: "取消置顶" });
  await app.poll();
  assert.deepEqual(cardIds(app), ["th-002", "th-001"]);
  assertSameNode(cardOf(app, "th-002"), shownCard, "polls after the write leave the list as it is");
  assert.equal(input.value, "明早再看一眼磁盘");
  assertSameNode(app.document.activeElement, input);
  assert.equal(board.posts.length, 0, "nothing was delivered");

  // 进行中 only ever lists working threads, pinned or not.
  const seg = (f) => app.$("filter-bar").querySelectorAll(".sv-seg-btn").find((b) => b.dataset.filter === f);
  seg("working").click();
  assert.deepEqual(cardIds(app), ["th-002"]);
  seg("done").click();
  assert.deepEqual(cardIds(app), ["th-003"]);
  seg("active").click();

  // Unpinning returns it to the 活跃 group in time order.
  board.pinReply = null;
  clickCardPin(app, "th-002");
  assert.deepEqual(cardIds(app), ["th-001", "th-002"]);
  assert.equal(cardOf(app, "th-002").dataset.pinned, undefined);
  assert.deepEqual(pinState(app, "th-002"), { pressed: "false", label: "置顶" });
  await flush();
  assert.deepEqual(board.pins.at(-1), { id: "th-002", pinned: false });
  assert.equal("pinned" in board.threads[1], false);
  assert.deepEqual(allCounts(app), ["2", "1", "1"]);
});

test("page: a pin that fails puts the card back and says why; a lapsed session signs in", async () => {
  const board = fakeBoard(pinSeed());
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch });
  await flush();
  const feedback = app.$("reply-feedback");

  board.pinReply = () => textResponse(500, "保存置顶失败");
  clickCardPin(app, "th-001");
  assert.equal(cardOf(app, "th-001").dataset.pinned, "true", "optimistic first");
  await flush();
  assert.deepEqual(cardIds(app), ["th-001", "th-002"]);
  assert.equal(cardOf(app, "th-001").dataset.pinned, undefined);
  assert.deepEqual(pinState(app, "th-001"), { pressed: "false", label: "置顶" });
  assert.equal(feedback.textContent, "置顶失败：保存置顶失败，已恢复");
  assert.equal(feedback.dataset.tone, "error");

  board.pinReply = () => Promise.reject(new TypeError("Failed to fetch"));
  clickCardPin(app, "th-001");
  await flush();
  assert.equal(pinState(app, "th-001").pressed, "false");
  assert.equal(feedback.textContent, "置顶失败：网络异常，已恢复");

  board.pinReply = () => textResponse(502, "");
  clickCardPin(app, "th-001");
  await flush();
  assert.equal(feedback.textContent, "置顶失败：服务器返回 502，已恢复");

  // Unpinning fails the same way: it stays pinned.
  board.threads[1].pinned = true;
  await app.poll();
  cardOf(app, "th-002").click();
  assert.deepEqual(pinState(app, "th-002"), { pressed: "true", label: "取消置顶" });
  board.pinReply = () => textResponse(404, "未找到对应的 Thread");
  clickCardPin(app, "th-002");
  assert.deepEqual(cardIds(app), ["th-001", "th-002"]);
  await flush();
  assert.deepEqual(cardIds(app), ["th-002", "th-001"]);
  assert.equal(pinState(app, "th-002").pressed, "true");
  assert.equal(feedback.textContent, "取消置顶失败：未找到对应的 Thread，已恢复");
  assert.deepEqual(allCounts(app), ["2", "1", "1"]);

  board.pinReply = () => textResponse(401, "authentication required");
  clickCardPin(app, "th-002");
  await flush();
  assert.deepEqual(app.window.location.assigned, ["/login"]);
});

test("page: pins set elsewhere (bin/panel) arrive with the next poll, and a fresh board opens on the top card", async () => {
  const seed = pinSeed();
  seed[1].pinned = true;
  const board = fakeBoard(seed);
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch });
  await flush();
  assert.deepEqual(cardIds(app), ["th-002", "th-001"]);
  assert.equal(app.$("detail-id").textContent, "th-002", "the pinned active card leads, so it opens first");
  assert.deepEqual(pinState(app, "th-002"), { pressed: "true", label: "取消置顶" });

  board.threads[0].pinned = true;
  await app.poll();
  assert.deepEqual(cardIds(app), ["th-001", "th-002"], "newest pinned first");
  assert.equal(app.$("detail-id").textContent, "th-002", "the open thread stays open");
  delete board.threads[1].pinned;
  await app.poll();
  assert.deepEqual(pinState(app, "th-002"), { pressed: "false", label: "置顶" });
  assert.deepEqual(cardIds(app), ["th-001", "th-002"]);
});

// Card swipe Done controls, and 未送达 · 点此重试 under a message.
const doneState = (app, id = app.$("detail-id").textContent) => {
  const card = cardOf(app, id);
  const btn = card?.querySelector(".sv-swipe-done");
  return {
    done: btn?.dataset.done || "false",
    aria: btn?.attributes["aria-label"] || "",
  };
};
const doneFold = (app) => app.$("thread-list").querySelector(".sv-done-toggle")?.textContent ?? null;
const segButton = (app, f) => app.$("filter-bar").querySelectorAll(".sv-seg-btn").find((b) => b.dataset.filter === f);

test("page: 标为 Done files the thread at once (card, segments, detail pill), holds through stale polls and the pending write, leaves 进行中 alone and wakes no one", async () => {
  const board = fakeBoard(pinSeed());
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch });
  await flush();
  assert.equal(app.$("detail-id").textContent, "th-001");
  assert.deepEqual(doneState(app, "th-001"), { done: "false", aria: "标为 Done" });
  assert.equal(app.$("detail-status").hidden, true, "nobody is on it and it is not Done: no pill");
  assert.deepEqual(allCounts(app), ["2", "1", "1"]);
  assert.equal(app.document.title, "Herdr Super");

  const input = app.$("reply-input");
  input.value = "顺手把文档也改了";
  input.fire("input");
  input.focus();

  let releasePoll;
  board.hold(new Promise((r) => { releasePoll = r; }));
  const stalePoll = app.poll();
  let releaseDone;
  const gate = new Promise((r) => { releaseDone = r; });
  board.doneReply = async (id, body) => { await gate; return board.applyDone(id, body.done); };
  clickCardDone(app, "th-001");
  await flush();
  assert.deepEqual(board.dones, [{ id: "th-001", done: true }]);
  assert.deepEqual(cardIds(app), ["th-002"], "filed out of 活跃 before the server answers");
  assert.equal(doneFold(app), null);
  assert.equal(app.$("detail-status").hidden, false);
  assert.equal(app.$("detail-status").dataset.state, "done");
  assert.equal(app.$("detail-status").querySelector(".sv-status-label").textContent, "Done", "the pill says Done");
  assert.deepEqual(allCounts(app), ["1", "1", "2"]);
  assert.equal(app.document.title, "Herdr Super");
  assert.equal(app.$("detail-id").textContent, "th-001", "the thread stays open");
  assert.equal(input.value, "顺手把文档也改了");
  assertSameNode(app.document.activeElement, input);

  // Switch to Done tab -> th-001 is there and second tap while inflight waits for the first.
  segButton(app, "done").click();
  clickCardDone(app, "th-001");
  await flush();
  assert.equal(board.dones.length, 1, "a second tap waits for the first");

  segButton(app, "active").click();
  const gets = board.gets;
  releasePoll();
  await stalePoll;
  await flush();
  assert.equal(board.gets, gets + 1, "the stale poll is dropped and redone");
  assert.equal(board.threads[0].done, undefined, "the server has not filed it yet…");
  assert.deepEqual(cardIds(app), ["th-002"], "…and the card does not flicker back");
  assert.deepEqual(allCounts(app), ["1", "1", "2"]);

  releaseDone();
  await flush();
  assert.equal(board.threads[0].done, true);
  assert.equal(app.$("reply-feedback").textContent, "已标为 Done，不会打扰 Super");
  await app.poll();
  assert.deepEqual(allCounts(app), ["1", "1", "2"]);
  assert.equal(input.value, "顺手把文档也改了");
  assertSameNode(app.document.activeElement, input);

  // 重新打开 takes it back out, just as quietly.
  board.doneReply = null;
  segButton(app, "done").click();
  clickCardDone(app, "th-001");
  assert.deepEqual(cardIds(app), ["th-003"], "reopened card leaves Done tab immediately");
  segButton(app, "active").click();
  assert.deepEqual(cardIds(app), ["th-001", "th-002"]);
  await flush();
  assert.deepEqual(board.dones.at(-1), { id: "th-001", done: false });
  assert.equal(board.threads[0].done, false);
  assert.equal(app.$("reply-feedback").textContent, "已重新打开");
  assert.equal(app.$("detail-status").hidden, true);
  assert.deepEqual(allCounts(app), ["2", "1", "1"]);
  assert.equal("working" in board.threads[0], false, "进行中 is the system's: never touched");
  assert.equal(board.posts.length, 0, "nothing was delivered");
  assert.equal(board.threads[0].updated_at, "2026-11-27T06:40:00Z");
});

test("page: a working thread filed under Done stays 进行中 while listed in Done tab and updates counts", async () => {
  const seed = pinSeed();
  seed.push({ id: "th-004", title: "灰度开关", working: true, source: "本地", summary: "", reports: [], messages: [], updated_at: "2026-11-27T06:10:00Z" });
  const board = fakeBoard(seed);
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch });
  await flush();
  segButton(app, "working").click();
  cardOf(app, "th-002").click();
  clickCardDone(app, "th-002");
  assert.deepEqual(cardIds(app), ["th-002", "th-004"], "filed under Done, it is still 进行中");
  assert.equal(cardOf(app, "th-002").dataset.done, "true");
  assert.equal(cardOf(app, "th-002").dataset.working, "true");
  assert.equal(app.$("detail-status").dataset.state, "working", "the pill keeps saying 进行中");
  await flush();
  assert.deepEqual(board.dones, [{ id: "th-002", done: true }]);
  assert.equal(board.threads[1].working, true, "the system's flag is left alone");
  assert.deepEqual(allCounts(app), ["2", "2", "2"]);

  segButton(app, "done").click();
  assert.deepEqual(cardIds(app), ["th-002", "th-003"]);
  assert.deepEqual(doneState(app, "th-003"), { done: "true", aria: "重新打开" });
  clickCardDone(app, "th-003");
  await flush();
  assert.deepEqual(board.dones.at(-1), { id: "th-003", done: false });
  assert.deepEqual(cardIds(app), ["th-002"], "reopened, it leaves Done tab at once");
  assert.deepEqual(allCounts(app), ["3", "2", "1"]);
  assert.equal(board.posts.length, 0);
});

test("page: a Done change that fails puts the thread and every count back and says why; a lapsed session signs in", async () => {
  const board = fakeBoard(pinSeed());
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch });
  await flush();
  const feedback = app.$("reply-feedback");

  board.doneReply = () => textResponse(500, "保存 Done 失败");
  clickCardDone(app, "th-001");
  assert.deepEqual(allCounts(app), ["1", "1", "2"], "optimistic first");
  await flush();
  assert.deepEqual(cardIds(app), ["th-001", "th-002"]);
  assert.equal(cardOf(app, "th-001").dataset.done, undefined);
  assert.deepEqual(allCounts(app), ["2", "1", "1"]);
  assert.deepEqual(doneState(app, "th-001"), { done: "false", aria: "标为 Done" });
  assert.equal(feedback.textContent, "标为 Done 失败：保存 Done 失败，已恢复");
  assert.equal(feedback.dataset.tone, "error");

  // A poll answered after the failure shows the server's flag as it is.
  await app.poll();
  assert.equal(cardOf(app, "th-001").dataset.done, undefined);

  board.doneReply = () => Promise.reject(new TypeError("Failed to fetch"));
  clickCardDone(app, "th-001");
  await flush();
  assert.equal(doneState(app, "th-001").done, "false");
  assert.equal(feedback.textContent, "标为 Done 失败：网络异常，已恢复");

  board.doneReply = () => textResponse(502, "");
  clickCardDone(app, "th-001");
  await flush();
  assert.equal(feedback.textContent, "标为 Done 失败：服务器返回 502，已恢复");

  // Reopening fails the same way: it stays Done.
  segButton(app, "done").click();
  board.doneReply = () => textResponse(404, "未找到对应的 Thread");
  clickCardDone(app, "th-003");
  assert.deepEqual(cardIds(app), [], "optimistic reopen leaves Done tab first");
  await flush();
  assert.deepEqual(cardIds(app), ["th-003"]);
  assert.equal(cardOf(app, "th-003").dataset.done, "true");
  assert.deepEqual(doneState(app, "th-003"), { done: "true", aria: "重新打开" });
  assert.equal(feedback.textContent, "重新打开失败：未找到对应的 Thread，已恢复");
  assert.deepEqual(allCounts(app), ["2", "1", "1"]);
  assert.equal(board.threads[2].done, true);

  board.doneReply = () => textResponse(401, "authentication required");
  clickCardDone(app, "th-003");
  await flush();
  assert.deepEqual(app.window.location.assigned, ["/login"]);
  assert.equal(board.posts.length, 0);
});

test("page: Done set on another device and 进行中 set by Super arrive with the next poll and turn the pill and the card", async () => {
  const board = fakeBoard(pinSeed());
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch });
  await flush();
  assert.equal(app.$("detail-status").hidden, true);
  board.threads[0].done = true;
  await app.poll();
  assert.equal(app.$("detail-status").dataset.state, "done");
  board.threads[0].done = false;
  board.threads[0].working = true;
  await app.poll();
  assert.equal(app.$("detail-status").dataset.state, "working");
  assert.equal(app.$("detail-status").querySelector(".sv-status-label").textContent, "进行中");
  assert.equal(cardOf(app, "th-001").querySelector(".sv-flag-working").textContent, "进行中");
  board.threads[0].working = false;
  await app.poll();
  assert.equal(app.$("detail-status").hidden, true);
  assert.equal(cardOf(app, "th-001").querySelector(".sv-flag-working"), null);
  assert.equal(board.dones.length, 0);
});

const failedSeed = () => {
  const seed = pinSeed();
  seed[0].messages.push({ id: "m-002", role: "user", text: "按日期命名吧", ts: "2026-11-27T06:45:00Z", delivered: false, delivery_error: "Super 不在线，等了 5 分钟没投出去" });
  seed[0].updated_at = "2026-11-27T06:45:00Z";
  return seed;
};
const msgNode = (app, id) => app.$("detail-messages").querySelector(`[data-key="msg:${id}"]`);

test("page: an undelivered message offers 未送达 · 点此重试 with the reason; a tap shows 投递中 at once, keeps it through polls and asks the gateway to deliver it again", async () => {
  const board = fakeBoard(failedSeed());
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch });
  await flush();
  const flag = cardOf(app, "th-001").querySelector(".sv-flag-failed");
  assert.equal(flag.textContent, "未送达");
  assert.equal(flag.title, "1 条消息没送到 Super，点开重试");
  assert.equal(cardOf(app, "th-001").querySelector(".sv-flag-pending"), null, "a failed message is not 投递中");
  const btn = msgNode(app, "m-002").querySelector(".sv-deliv.is-failed");
  assert.equal(btn.tagName, "BUTTON");
  assert.equal(btn.type, "button");
  assert.equal(btn.textContent, "未送达 · 点此重试");
  assert.equal(btn.title, "Super 不在线，等了 5 分钟没投出去（点此重试）");
  assert.equal(msgNode(app, "m-002").querySelector(".sv-deliv-why").textContent, "Super 不在线，等了 5 分钟没投出去");

  const input = app.$("reply-input");
  input.focus();
  assert.equal(btn.fire("pointerdown").defaultPrevented, true, "a tap does not take focus from the reply box");

  let release;
  const gate = new Promise((r) => { release = r; });
  board.retryReply = async (id, body) => { await gate; return board.applyRetry(id, body.message_id); };
  btn.click();
  btn.click();
  await flush();
  assert.deepEqual(board.retries, [{ id: "th-001", message_id: "m-002" }], "a double tap sends one retry");
  assert.equal(msgNode(app, "m-002").querySelector(".sv-deliv.is-failed"), null);
  assert.equal(msgNode(app, "m-002").querySelector(".sv-deliv.is-queued").textContent, "投递中");
  assert.equal(msgNode(app, "m-002").querySelector(".sv-deliv-why"), null);
  assert.ok(cardOf(app, "th-001").querySelector(".sv-flag-pending"));
  assert.equal(cardOf(app, "th-001").querySelector(".sv-flag-failed"), null);

  // A poll answered meanwhile still says 未送达; the page keeps 投递中.
  await app.poll();
  assert.equal(msgNode(app, "m-002").querySelector(".sv-deliv.is-queued").textContent, "投递中");
  assert.equal(cardOf(app, "th-001").querySelector(".sv-flag-failed"), null);
  msgNode(app, "m-002").querySelector(".sv-deliv").click();
  await flush();
  assert.equal(board.retries.length, 1, "one retry at a time");

  release();
  await flush();
  assert.equal(board.threads[0].messages[1].delivery_error, undefined);
  assert.equal(app.$("reply-feedback").textContent, "已重新投递给 Super");
  assert.equal(msgNode(app, "m-002").querySelector(".sv-deliv.is-queued").textContent, "投递中");
  assertSameNode(app.document.activeElement, input);

  // Delivered later: 已送达, like any other.
  board.threads[0].messages[1].delivered = true;
  await app.poll();
  assert.equal(msgNode(app, "m-002").querySelector(".sv-deliv.is-sent").textContent, "已送达");
  assert.equal(cardOf(app, "th-001").querySelector(".sv-flag-pending"), null);
  assert.equal(board.posts.length, 0, "a retry is not a new reply");
  assert.equal(board.threads[0].working, true, "sending it again hands the thread to Super, like a reply");
  assert.ok(cardOf(app, "th-001").querySelector(".sv-flag-working"));
});

test("page: two undelivered messages in one thread can each be retried while the other is still out", async () => {
  const seed = failedSeed();
  seed[0].messages.push({ id: "m-003", role: "user", text: "表头也带上", ts: "2026-11-27T06:46:00Z", delivered: false, delivery_error: "Super 一直在忙，等了 5 分钟没投出去" });
  const board = fakeBoard(seed);
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch });
  await flush();
  assert.equal(cardOf(app, "th-001").querySelector(".sv-flag-failed").title, "2 条消息没送到 Super，点开重试");
  let release;
  const gate = new Promise((r) => { release = r; });
  board.retryReply = async (id, body) => { await gate; return board.applyRetry(id, body.message_id); };
  msgNode(app, "m-002").querySelector(".sv-deliv.is-failed").click();
  await flush();
  assert.ok(msgNode(app, "m-003").querySelector(".sv-deliv.is-failed"), "the other one still offers its retry");
  msgNode(app, "m-003").querySelector(".sv-deliv.is-failed").click();
  await flush();
  assert.deepEqual(board.retries, [{ id: "th-001", message_id: "m-002" }, { id: "th-001", message_id: "m-003" }]);
  await app.poll();
  for (const id of ["m-002", "m-003"]) assert.equal(msgNode(app, id).querySelector(".sv-deliv.is-queued").textContent, "投递中", `${id} stays 投递中 through a poll`);
  assert.ok(cardOf(app, "th-001").querySelector(".sv-flag-pending"));
  release();
  await flush();
  assert.deepEqual(board.threads[0].messages.filter((m) => m.delivery_error), []);
  for (const id of ["m-002", "m-003"]) assert.ok(msgNode(app, id).querySelector(".sv-deliv.is-queued"));
  assert.equal(board.posts.length, 0);
});

test("page: a retry the gateway refuses puts 未送达 back and says why, one already underway stays 投递中, and a lapsed session signs in", async () => {
  const board = fakeBoard(failedSeed());
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch });
  await flush();
  const feedback = app.$("reply-feedback");
  const retryBtn = () => msgNode(app, "m-002").querySelector(".sv-deliv.is-failed");

  board.retryReply = () => textResponse(500, "保存重试失败");
  retryBtn().click();
  assert.equal(retryBtn(), null, "optimistic first");
  await flush();
  assert.equal(retryBtn().textContent, "未送达 · 点此重试");
  assert.equal(msgNode(app, "m-002").querySelector(".sv-deliv-why").textContent, "Super 不在线，等了 5 分钟没投出去");
  assert.ok(cardOf(app, "th-001").querySelector(".sv-flag-failed"));
  assert.equal(feedback.textContent, "重试失败：保存重试失败");
  assert.equal(feedback.dataset.tone, "error");

  board.retryReply = () => Promise.reject(new TypeError("Failed to fetch"));
  retryBtn().click();
  await flush();
  assert.ok(retryBtn());
  assert.equal(feedback.textContent, "重试失败：网络异常");

  // Retried from another page already: the gateway says so, it stays 投递中.
  board.retryReply = () => textResponse(409, "这条消息还在投递中");
  retryBtn().click();
  await flush();
  assert.equal(retryBtn(), null);
  assert.equal(msgNode(app, "m-002").querySelector(".sv-deliv.is-queued").textContent, "投递中");
  assert.equal(feedback.textContent, "这条消息已经在重新投递了");
  assert.equal(feedback.dataset.tone, "ok");
  // The next poll tells it as the server sees it.
  await app.poll();
  assert.ok(retryBtn(), "still failed on the server");

  board.retryReply = () => textResponse(401, "authentication required");
  retryBtn().click();
  await flush();
  assert.deepEqual(app.window.location.assigned, ["/login"]);
  assert.equal(board.posts.length, 0);
});

test("page: a reload reopens the thread and filter being read (a phone: its detail), and stale or junk view state is ignored", async () => {
  const VIEW_KEY = "herdr-super-view";
  const board = fakeBoard(pinSeed());
  const phone = (storage, extra = {}) => loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, narrow: true, touch: true, storage, ...extra });
  const desk = (storage, extra = {}) => loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, storage, ...extra });

  const storage = memoryStorage();
  let app = phone(storage);
  await flush();
  cardOf(app, "th-002").click();
  assert.equal(app.document.body.dataset.mobileView, "detail");
  app = phone(storage);
  await flush();
  assert.equal(app.document.body.dataset.mobileView, "detail", "back in the detail it showed");
  assert.equal(app.$("detail-id").textContent, "th-002");
  app.$("mobile-back-btn").click();
  app = phone(storage);
  await flush();
  assert.equal(app.document.body.dataset.mobileView, "list", "and on the list after going back");

  const deskStore = memoryStorage();
  app = desk(deskStore);
  await flush();
  app.$("filter-bar").querySelectorAll(".sv-seg-btn").find((b) => b.dataset.filter === "working").click();
  cardOf(app, "th-002").click();
  app = desk(deskStore);
  await flush();
  assert.equal(app.$("filter-bar").querySelector('.sv-seg-btn[aria-pressed="true"]').dataset.filter, "working");
  assert.deepEqual(cardIds(app), ["th-002"]);
  assert.equal(app.$("detail-id").textContent, "th-002");

  // The Home Screen app keeps it in local storage, which outlives a relaunch.
  const local = memoryStorage();
  app = phone(memoryStorage(), { local, standalone: true });
  await flush();
  cardOf(app, "th-001").click();
  assert.equal(JSON.parse(local.getItem(VIEW_KEY)).id, "th-001");
  app = phone(memoryStorage(), { local, standalone: true });
  await flush();
  assert.equal(app.document.body.dataset.mobileView, "detail");
  assert.equal(app.$("detail-id").textContent, "th-001");
  // Leaving the app saves what is on screen.
  local.setItem(VIEW_KEY, JSON.stringify({ ...JSON.parse(local.getItem(VIEW_KEY)), at: Date.now() - 11 * 3600e3 }));
  await app.setHidden(true);
  assert.ok(Date.now() - JSON.parse(local.getItem(VIEW_KEY)).at < 5000);

  const now = Date.now();
  for (const saved of [
    "{oops",
    JSON.stringify({ id: "th-002", view: "detail", filter: "working", at: now - 13 * 3600e3 }),
    JSON.stringify({ id: "th-002", view: "detail", filter: "working", at: now + 60e3 }),
    JSON.stringify({ id: "th-404", view: "detail", filter: "bogus", at: now }),
    JSON.stringify({ id: 7, view: "detail", filter: ["all"], at: now }),
    JSON.stringify({ id: "th-001", view: "list", filter: "all", at: now }),
  ]) {
    app = desk(memoryStorage({ [VIEW_KEY]: saved }));
    await flush();
    assert.equal(app.$("filter-bar").querySelector('.sv-seg-btn[aria-pressed="true"]').dataset.filter, "active", saved);
    assert.equal(app.$("detail-id").textContent, "th-001", saved);
    app = phone(memoryStorage({ [VIEW_KEY]: saved }));
    await flush();
    assert.equal(app.document.body.dataset.mobileView, "list", saved);
  }
  const blocked = { getItem() { throw new Error("SecurityError"); }, setItem() { throw new Error("QuotaExceededError"); }, removeItem() {} };
  app = desk(blocked);
  await flush();
  cardOf(app, "th-002").click();
  assert.equal(app.$("detail-id").textContent, "th-002", "blocked storage changes nothing else");
});

// ---------------------------------------------------------------------------
// Unread: th-001 is Bob's question nobody opened yet, th-002 is read (进行中),
// th-003 was filed under Done and got two messages since the user last
// looked, th-004 an old Done thread already read.
// ---------------------------------------------------------------------------

const unreadSeed = () => [
  {
    id: "th-001", title: "客户反馈：导出文件命名", source: "私聊", summary: "", reports: [],
    messages: [{ id: "m-001", role: "incoming", sender: "Bob", text: "导出的文件名能带上日期吗？", ts: "2026-11-27T06:40:00Z" }],
    updated_at: "2026-11-27T06:40:00Z",
  },
  {
    id: "th-002", title: "CI 偶发超时排查", working: true, source: "本地", summary: "", reports: [],
    messages: [
      { id: "m-001", role: "user", text: "查下 CI 为什么偶发超时", ts: "2026-11-27T06:00:00Z" },
      { id: "m-002", role: "super", text: "已派 Thread 复现", ts: "2026-11-27T06:20:00Z" },
    ],
    read_msg_id: "m-002", updated_at: "2026-11-27T06:20:00Z",
  },
  {
    id: "th-003", title: "证书续期", done: true, source: "本地", summary: "", reports: [],
    messages: [
      { id: "m-001", role: "user", text: "看下证书", ts: "2026-11-27T05:00:00Z" },
      { id: "m-002", role: "super", text: "已续期到 2027-02", ts: "2026-11-27T05:30:00Z" },
      { id: "m-003", role: "super", text: "定时器也验过了，闭环", ts: "2026-11-27T05:31:00Z" },
    ],
    read_msg_id: "m-001", updated_at: "2026-11-27T05:31:00Z",
  },
  {
    id: "th-004", title: "旧的巡检告警", done: true, source: "定时", summary: "", reports: [],
    messages: [{ id: "m-001", role: "super", text: "已恢复", ts: "2026-11-26T05:00:00Z" }],
    read_msg_id: "m-001", updated_at: "2026-11-26T05:00:00Z",
  },
];
const badgeOf = (app, id) => cardOf(app, id)?.querySelector(".sv-unread")?.textContent ?? null;
const groupsOf = (app) => app.$("thread-list").querySelectorAll(".sv-group").map((g) => g.dataset.group);
const foldOf = (app) => app.$("thread-list").querySelector(".sv-done-toggle")?.textContent ?? null;
const segOf = (app, f) => app.$("filter-bar").querySelectorAll(".sv-seg-btn").find((b) => b.dataset.filter === f);
const streamKeys = (app) => app.$("detail-messages").children.map((c) => c.dataset.key).filter((k) => !k.startsWith("day:"));
const deskApp = (board, extra = {}) => loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, ...extra });

test("page: Done threads with news light up the Done segment dot; opening one in Done reads it at once and keeps its stream marker", async () => {
  const board = fakeBoard(unreadSeed());
  const app = deskApp(board);
  await flush();
  assert.deepEqual(cardIds(app), ["th-001", "th-002"], "活跃 tab shows only active threads");
  assert.deepEqual(groupsOf(app), ["active"]);
  assert.equal(foldOf(app), null);
  assert.equal(badgeOf(app, "th-002"), null);
  assert.deepEqual(["active", "working", "done"].map((f) => segOf(app, f).dataset.unread), ["false", "false", "true"]);
  assert.equal(segOf(app, "done").title, "Done：1 个 Thread 有未读");
  assert.equal(app.document.title, "(2) Herdr Super", "the title counts the threads with news");
  assert.deepEqual(allCounts(app), ["2", "1", "2"]);

  // The board opened the top card by itself: shown, never marked read.
  assert.equal(app.$("detail-id").textContent, "th-001");
  assert.equal(app.pendingTimers(1200), 0);
  await app.poll();
  assert.deepEqual(board.reads, []);
  assert.equal(badgeOf(app, "th-001"), "1");

  // Switch to Done tab and open th-003: reads it at once, up to its last message.
  segOf(app, "done").click();
  assert.deepEqual(cardIds(app), ["th-003", "th-004"]);
  assert.equal(cardOf(app, "th-003").dataset.unread, "true");
  assert.equal(badgeOf(app, "th-003"), "2");
  assert.equal(cardOf(app, "th-003").querySelector(".sv-card-preview").textContent, "定时器也验过了，闭环", "its latest message under the title");
  assert.equal(segOf(app, "active").dataset.unread, "true", "活跃 segment shows unread dot while viewing Done");

  cardOf(app, "th-003").click();
  assert.equal(badgeOf(app, "th-003"), null, "the badge goes before the server answers");
  assert.equal(segOf(app, "done").dataset.unread, "false");
  await flush();
  assert.deepEqual(board.reads, [{ id: "th-003", message_id: "m-003" }]);
  assert.equal(board.threads[2].read_msg_id, "m-003");
  assert.equal(board.threads[2].done, true, "reading changes nothing else");
  assert.deepEqual(streamKeys(app), ["msg:m-001", "unread", "msg:m-002", "msg:m-003"], "the 新消息 line marks where the news began");
  const shown = cardOf(app, "th-003");
  const line = app.$("detail-messages").querySelector(".sv-unread-line");
  await app.poll();
  await app.poll();
  assertSameNode(cardOf(app, "th-003"), shown, "polls change nothing on screen");
  assertSameNode(app.$("detail-messages").querySelector(".sv-unread-line"), line);
  assert.equal(board.reads.length, 1);

  segOf(app, "active").click();
  cardOf(app, "th-001").click();
  await flush();
  assert.deepEqual(board.reads.at(-1), { id: "th-001", message_id: "m-001" });
  assert.equal(app.document.title, "Herdr Super", "all read");
  assert.equal(board.posts.length, 0, "reading never delivers anything");
});

test("page on a desk: news in the open thread is read once its end has been on screen a moment — not while scrolled up, behind another window or in a background tab", async () => {
  const board = fakeBoard(unreadSeed());
  const app = deskApp(board);
  await flush();
  const scroller = app.$("detail-scroll");
  assert.equal(app.$("detail-id").textContent, "th-001");
  // Touching the pane of the thread the board picked (wheel, click, key) opens it.
  app.$("detail-view").fire("wheel");
  await flush();
  assert.deepEqual(board.reads, [{ id: "th-001", message_id: "m-001" }]);
  app.$("detail-view").fire("pointerdown");
  await flush();
  assert.equal(board.reads.length, 1, "once is enough");

  board.note("th-001", "顺便把时区也带上", "incoming");
  await app.poll();
  assert.equal(badgeOf(app, "th-001"), "1");
  assert.equal(app.pendingTimers(1200), 1);
  const look = app.timerIds(1200);
  await app.poll();
  assert.deepEqual(app.timerIds(1200), look, "a poll does not restart the clock");
  await app.runTimers(1200);
  assert.deepEqual(board.reads.at(-1), { id: "th-001", message_id: "m-002" });
  assert.equal(badgeOf(app, "th-001"), null);
  assert.deepEqual(streamKeys(app), ["unread", "msg:m-001", "msg:m-002"], "no new line for what came in under the reader's eyes");

  // Scrolled up reading older messages: what came in below waits for them.
  scroller.scrollHeight = 2000;
  scroller.scrollTop = 0;
  scroller.fire("scroll");
  board.note("th-001", "再补一句：用 ISO 日期");
  await app.poll();
  assert.equal(scroller.scrollTop, 0, "the reader's place is kept");
  assert.equal(badgeOf(app, "th-001"), "1");
  assert.equal(app.pendingTimers(1200), 0);
  scroller.scrollTop = 1500;
  scroller.fire("scroll");
  assert.equal(app.pendingTimers(1200), 0, "not at the end yet");
  scroller.scrollTop = 1900;
  scroller.fire("scroll");
  assert.equal(app.pendingTimers(1200), 1);
  scroller.scrollTop = 1000;
  scroller.fire("scroll");
  await app.runTimers(1200);
  assert.equal(board.reads.length, 2, "scrolled away again before the moment was up");
  scroller.scrollTop = 1900;
  scroller.fire("scroll");
  await app.runTimers(1200);
  assert.deepEqual(board.reads.at(-1), { id: "th-001", message_id: "m-003" });

  // Behind another window: news waits; back in front, the line moves to it.
  await app.setFocus(false);
  board.note("th-001", "第三句");
  await app.poll();
  assert.equal(badgeOf(app, "th-001"), "1");
  assert.equal(app.pendingTimers(1200), 0);
  await app.runTimers(1200);
  assert.equal(board.reads.length, 3);
  await app.setFocus(true);
  assert.deepEqual(streamKeys(app), ["msg:m-001", "msg:m-002", "msg:m-003", "unread", "msg:m-004"]);
  assert.equal(app.pendingTimers(1200), 1);
  await app.runTimers(1200);
  assert.deepEqual(board.reads.at(-1), { id: "th-001", message_id: "m-004" });

  // A background tab polls nothing and marks nothing; back in front the
  // board refreshes first, then the reader gets their look.
  await app.setHidden(true);
  board.note("th-001", "第四句");
  const gets = board.gets;
  await app.poll();
  assert.equal(board.gets, gets, "hidden: no polling");
  await app.setHidden(false);
  assert.equal(board.gets, gets + 1, "shown: refreshed at once");
  assert.equal(badgeOf(app, "th-001"), "1");
  assert.deepEqual(streamKeys(app).slice(-2), ["unread", "msg:m-005"]);
  assert.equal(app.pendingTimers(1200), 1);
  await app.runTimers(1200);
  assert.deepEqual(board.reads.at(-1), { id: "th-001", message_id: "m-005" });

  // A look cut short marks nothing: hidden mid-way, or another thread opened.
  board.note("th-001", "第五句");
  await app.poll();
  assert.equal(app.pendingTimers(1200), 1);
  await app.setHidden(true);
  assert.equal(app.pendingTimers(1200), 0);
  await app.setHidden(false);
  assert.equal(app.pendingTimers(1200), 1);
  app.$("new-thread-btn").click();
  assert.equal(app.pendingTimers(1200), 1);
  await app.runTimers(1200);
  assert.equal(board.reads.length, 5, "the composer took the pane");
  app.$("compose-back-btn").click();
  assert.equal(app.pendingTimers(1200), 1, "back from the composer, the look starts over");
  await app.runTimers(1200);
  assert.deepEqual(board.reads.at(-1), { id: "th-001", message_id: "m-006" });
  assert.equal(board.posts.length, 0);
});

test("page: news that lands while the tab is hidden stays unread until visible again", async () => {
  const board = fakeBoard(unreadSeed());
  const app = deskApp(board);
  await flush();
  assert.equal(app.document.title, "(2) Herdr Super");
  segOf(app, "done").click();
  cardOf(app, "th-003").click();
  await flush();
  assert.deepEqual(board.reads, [{ id: "th-003", message_id: "m-003" }]);
  assert.equal(app.document.title, "(1) Herdr Super");

  // Hidden while a poll that carries news for th-003 is on its way.
  board.note("th-003", "补充：续期日志在 report.md");
  let release;
  board.hold(new Promise((r) => { release = r; }));
  const inFlight = app.poll();
  await app.setHidden(true);
  release();
  await inFlight;
  await flush();
  assert.equal(badgeOf(app, "th-003"), "1", "it lands, but nobody is looking");
  assert.equal(app.pendingTimers(1200), 0);
  await app.runTimers(1200);
  assert.equal(board.reads.length, 1);
  assert.equal(app.document.title, "(2) Herdr Super");
  const gets = board.gets;
  await app.poll();
  assert.equal(board.gets, gets, "hidden: no polling");

  // Visible again: refreshed, the line moves to the news, read after a look.
  await app.setHidden(false);
  await flush();
  assert.equal(board.gets, gets + 1);
  assert.deepEqual(streamKeys(app), ["msg:m-001", "msg:m-002", "msg:m-003", "unread", "msg:m-004"]);
  assert.equal(app.pendingTimers(1200), 1);
  await app.runTimers(1200);
  assert.deepEqual(board.reads.at(-1), { id: "th-003", message_id: "m-004" });
  assert.equal(app.document.title, "(1) Herdr Super");
});

test("page: a pinned patrol thread lights up when its schedule appends a report and keeps its place in 置顶 once read", async () => {
  const seed = unreadSeed().slice(1);
  seed[1].read_msg_id = "m-003";
  seed.push({
    id: "th-012", title: "算力与机器每日巡检", done: false, source: "定时", pinned: true, summary: "", reports: [],
    messages: [{ id: "m-001", role: "super", text: "11-26 巡检：一切正常", ts: "2026-11-26T01:00:00Z" }],
    read_msg_id: "m-001", updated_at: "2026-11-26T01:00:00Z",
  });
  const board = fakeBoard(seed);
  const app = deskApp(board);
  await flush();
  assert.deepEqual(cardIds(app), ["th-012", "th-002"]);
  assert.deepEqual(groupsOf(app), ["pinned", "active"]);
  assert.equal(foldOf(app), null);
  assert.equal(app.document.title, "Herdr Super");
  assert.equal(segOf(app, "done").dataset.unread, "false");
  assert.equal(app.$("detail-id").textContent, "th-012", "the top card, shown but not opened");

  // The daily script appends its report (bin/panel note, from cron).
  const patrol = board.threads.find((t) => t.id === "th-012");
  board.note("th-012", "11-27 巡检：节点内存 92%，已清理到 61%");
  await app.poll();
  assert.equal(cardOf(app, "th-012").dataset.unread, "true");
  assert.equal(badgeOf(app, "th-012"), "1");
  assert.equal(cardOf(app, "th-012").querySelector(".sv-card-preview").textContent, "11-27 巡检：节点内存 92%，已清理到 61%");
  assert.deepEqual(groupsOf(app), ["pinned", "active"], "it lights up where it is");
  assert.equal(app.document.title, "(1) Herdr Super", "the title counts it");
  await app.runTimers(1200);
  await app.poll();
  assert.deepEqual(board.reads, [], "nobody opened it");

  cardOf(app, "th-012").click();
  await flush();
  assert.deepEqual(board.reads, [{ id: "th-012", message_id: "m-002" }]);
  assert.equal(badgeOf(app, "th-012"), null);
  assert.deepEqual(cardIds(app), ["th-012", "th-002"]);
  assert.equal(app.document.title, "Herdr Super");

  // The next run lands while it is open: read after a look.
  board.note("th-012", "11-27 午间巡检：正常");
  await app.poll();
  assert.equal(app.pendingTimers(1200), 1);
  await app.runTimers(1200);
  assert.deepEqual(board.reads.at(-1), { id: "th-012", message_id: "m-003" });
  assert.equal(patrol.pinned, true);
  assert.equal(patrol.read_msg_id, "m-003");
});

test("page: the title counts threads with news and caps at 99+", async () => {
  const many = Array.from({ length: 120 }, (_, i) => ({
    id: `th-${String(i + 1).padStart(3, "0")}`, title: `t${i}`, reports: [], updated_at: "2026-11-27T09:00:00Z",
    messages: [{ id: "m-001", role: "super", text: "s", ts: "2026-11-27T09:00:00Z" }, { id: "m-002", role: "super", text: "t", ts: "2026-11-27T09:00:01Z" }],
  }));
  const app = deskApp(fakeBoard(many));
  await flush();
  assert.equal(app.document.title, "(99+) Herdr Super", "120 threads with news, not 240 messages");
});

test("page: polls answered before or during a read never bring the badge back", async () => {
  const board = fakeBoard(unreadSeed());
  const app = deskApp(board);
  await flush();
  segOf(app, "done").click();
  // A poll that took its snapshot before the read, and a read the server
  // has not answered yet.
  let releasePoll;
  board.hold(new Promise((r) => { releasePoll = r; }));
  const stalePoll = app.poll();
  let releaseRead;
  const readGate = new Promise((r) => { releaseRead = r; });
  board.readReply = async (id, body) => { await readGate; return board.applyRead(id, body.message_id); };
  cardOf(app, "th-003").click();
  await flush();
  assert.deepEqual(board.reads, [{ id: "th-003", message_id: "m-003" }]);
  assert.equal(badgeOf(app, "th-003"), null);
  const shown = cardOf(app, "th-003");

  const gets = board.gets;
  releasePoll();
  await stalePoll;
  await flush();
  assert.equal(board.gets, gets + 1, "the stale poll is dropped and redone");
  assert.equal(board.threads[2].read_msg_id, "m-001", "the server has not marked it yet…");
  assert.equal(badgeOf(app, "th-003"), null, "…and the badge stays gone");
  assertSameNode(cardOf(app, "th-003"), shown, "not even redrawn");
  await app.poll();
  assert.equal(badgeOf(app, "th-003"), null, "nor does a poll while the read is out");
  assert.equal(segOf(app, "done").dataset.unread, "false");

  releaseRead();
  await flush();
  assert.equal(board.threads[2].read_msg_id, "m-003");
  for (let i = 0; i < 3; i += 1) {
    await app.poll();
    assert.equal(badgeOf(app, "th-003"), null);
    assert.deepEqual(cardIds(app), ["th-003", "th-004"]);
  }
  assertSameNode(cardOf(app, "th-003"), shown);
  assert.equal(board.reads.length, 1);

  // Read on another device: the next poll brings it.
  segOf(app, "active").click();
  board.threads[0].read_msg_id = "m-001";
  await app.poll();
  assert.equal(badgeOf(app, "th-001"), null);
  assert.equal(app.document.title, "Herdr Super");
  assert.equal(board.reads.length, 1);
});

test("page: a read the server refuses puts the badge back and waits before trying on its own again; a lapsed session signs in", async () => {
  const board = fakeBoard(unreadSeed());
  const app = deskApp(board);
  await flush();
  segOf(app, "done").click();
  board.readReply = () => textResponse(500, "保存已读失败");
  cardOf(app, "th-003").click();
  assert.equal(badgeOf(app, "th-003"), null, "optimistic first");
  await flush();
  assert.equal(badgeOf(app, "th-003"), "2", "refused: the badge is back");
  assert.equal(segOf(app, "done").dataset.unread, "true");
  assert.equal(app.$("reply-feedback").textContent, "", "quietly: nobody asked for it");
  await app.poll();
  assert.equal(app.pendingTimers(1200), 0, "not again right away");
  board.readReply = () => Promise.reject(new TypeError("Failed to fetch"));
  cardOf(app, "th-003").click();
  await flush();
  assert.equal(board.reads.length, 2, "opening it again does try");
  assert.equal(badgeOf(app, "th-003"), "2");

  board.readReply = null;
  app.advance(16000);
  await app.poll();
  assert.equal(app.pendingTimers(1200), 1, "a while later it tries on its own");
  await app.runTimers(1200);
  assert.deepEqual(board.reads.at(-1), { id: "th-003", message_id: "m-003" });
  assert.equal(badgeOf(app, "th-003"), null);

  board.note("th-003", "补一句");
  board.readReply = () => textResponse(401, "authentication required");
  await app.poll();
  await app.runTimers(1200);
  assert.deepEqual(app.window.location.assigned, ["/login"]);
});

test("page on a phone: tapping a card reads it, the list itself never does; news that comes while on the list waits, and tapping in again starts the line there", async () => {
  const board = fakeBoard(unreadSeed());
  const storage = memoryStorage();
  const phone = () => loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, narrow: true, touch: true, storage });
  let app = phone();
  await flush();
  assert.equal(app.$("detail-view").hidden, true, "a phone opens nothing by itself");
  await app.poll();
  await app.runTimers(1200);
  assert.deepEqual(board.reads, []);

  segOf(app, "done").click();
  cardOf(app, "th-003").click();
  assert.equal(app.document.body.dataset.mobileView, "detail");
  await flush();
  assert.deepEqual(board.reads, [{ id: "th-003", message_id: "m-003" }]);

  // In the detail, news is read after a look; a touch device has no window
  // focus to wait for.
  await app.setFocus(false);
  board.note("th-003", "补一句：日志在 report.md");
  await app.poll();
  assert.equal(app.pendingTimers(1200), 1);
  await app.runTimers(1200);
  assert.deepEqual(board.reads.at(-1), { id: "th-003", message_id: "m-004" });

  // Back on the list: news waits with its badge, and the card stays put.
  app.$("mobile-back-btn").click();
  board.note("th-003", "再补一句");
  await app.poll();
  assert.equal(badgeOf(app, "th-003"), "1");
  assert.equal(app.pendingTimers(1200), 0);
  await app.runTimers(1200);
  assert.equal(board.reads.length, 2);
  assert.deepEqual(cardIds(app), ["th-003", "th-004"]);

  cardOf(app, "th-003").click();
  assert.deepEqual(streamKeys(app).slice(-3), ["msg:m-004", "unread", "msg:m-005"], "the line moves to what is new now");
  await flush();
  assert.deepEqual(board.reads.at(-1), { id: "th-003", message_id: "m-005" });

  // A reload that puts the phone back in this detail: news is read after a
  // look, not at once — nobody tapped.
  board.note("th-003", "第三次补充");
  app = phone();
  await flush();
  assert.equal(app.document.body.dataset.mobileView, "detail");
  assert.equal(app.$("detail-id").textContent, "th-003");
  assert.equal(board.reads.length, 3);
  assert.deepEqual(streamKeys(app).slice(-2), ["unread", "msg:m-006"]);
  assert.equal(app.pendingTimers(1200), 1);
  await app.runTimers(1200);
  assert.deepEqual(board.reads.at(-1), { id: "th-003", message_id: "m-006" });

  // A reload back on the list marks nothing.
  app.$("mobile-back-btn").click();
  board.note("th-003", "第四次补充");
  app = phone();
  await flush();
  assert.equal(app.document.body.dataset.mobileView, "list");
  await app.poll();
  await app.runTimers(1200);
  assert.equal(board.reads.length, 4);
  assert.equal(badgeOf(app, "th-003"), "1");
});

// ---------------------------------------------------------------------------
// Top-level /_super/ navigation (super.js) and terminal entry (super-entry.js).
// ---------------------------------------------------------------------------

test("page: 终端 navigates directly to /, clears standalone restore mark without re-writing on hide, guards dirty edits, and 401 signs in top-level", async () => {
  const OPEN_KEY = "herdr-super-open";
  const board = fakeBoard();
  let deny = false;
  const fetchImpl = async (url, opts) => (deny ? textResponse(401, "authentication required") : board.fetch(url, opts));
  const local = memoryStorage();
  const storage = memoryStorage({ [OPEN_KEY]: JSON.stringify({ at: Date.now() }) });
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: fetchImpl, standalone: true, local, storage });
  await flush();

  // Standalone /_super/ records its presence in localStorage so an iOS kill relaunches here.
  assert.ok(Math.abs(Date.now() - JSON.parse(local.getItem(OPEN_KEY)).at) < 5000);
  const link = app.$("terminal-link");
  assert.equal(link.attributes.href, "/");
  assert.equal(link.attributes.target, undefined, "top-level page needs no target=_top");
  assert.equal(link.title, "返回终端");

  // Leaving the standalone app refreshes the 12-hour restore window.
  local.setItem(OPEN_KEY, JSON.stringify({ at: Date.now() - 11 * 3600e3 }));
  await app.setHidden(true);
  assert.ok(Date.now() - JSON.parse(local.getItem(OPEN_KEY)).at < 5000);
  await app.setHidden(false);

  // Modifier click (new tab on desktop) does not disturb standalone state.
  const modEv = link.fire("click", { metaKey: true });
  assert.equal(modEv.defaultPrevented, false);
  assert.ok(local.getItem(OPEN_KEY));

  // Normal click on 终端 replaces the current history entry, saves draft/view,
  // blurs active input, clears herdr-super-open, and ensures subsequent
  // visibilitychange/pagehide during unload never re-sets it.
  const input = app.$("reply-input");
  input.value = "返回前草稿";
  input.fire("input");
  input.focus();
  assertSameNode(app.document.activeElement, input);
  const clickEv = link.fire("click", { button: 0 });
  assert.equal(clickEv.defaultPrevented, true);
  assert.deepEqual(app.window.location.replaced, ["/"]);
  assert.deepEqual(app.window.location.assigned, []);
  assert.equal(local.getItem(OPEN_KEY), null);
  assert.equal(storage.getItem(OPEN_KEY), null);
  assertSameNode(app.document.activeElement, app.document.body, "blurs input before navigating to /");
  await app.setHidden(true);
  app.emit("pagehide", { type: "pagehide" });
  assert.equal(local.getItem(OPEN_KEY), null, "hide/pagehide while leaving to terminal must not re-write mark");

  // Returning via bfcache (pageshow) re-arms the standalone mark.
  app.emit("pageshow", { type: "pageshow", persisted: true });
  assert.ok(local.getItem(OPEN_KEY));

  // 401 redirects at the top level to /login.
  await app.setHidden(false);
  deny = true;
  await app.poll();
  assert.deepEqual(app.window.location.assigned, ["/login"]);
});

test("non-standalone page: never writes herdr-super-open, 终端 stays a plain link, and polls on its own", async () => {
  const board = fakeBoard();
  const local = memoryStorage();
  const storage = memoryStorage();
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, local, storage });
  await flush();
  assert.equal(local.getItem("herdr-super-open"), null);
  assert.equal(storage.getItem("herdr-super-open"), null);
  const link = app.$("terminal-link");
  assert.equal(link.title, "返回终端");
  assert.equal(link.fire("click", { button: 0 }).defaultPrevented, true);
  assert.deepEqual(app.window.location.replaced, ["/"]);
  app.docKey("Escape");
  const gets = board.gets;
  await app.poll();
  assert.equal(board.gets, gets + 1);
});

test("history guard: skips pushState when history.length === 1, arms once when > 1, and re-arms on popstate unless leaving to terminal", async () => {
  const board = fakeBoard();
  const single = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, historyLength: 1 });
  await flush();
  assert.equal(single.window.history.length, 1);
  assert.deepEqual(single.window.history.pushed, []);
  single.emit("popstate", { type: "popstate", state: null });
  assert.equal(single.window.history.length, 1, "popstate on a single-entry tab must not create synthetic history");

  const stacked = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    bodyData: { mobileView: "list" },
    fetch: board.fetch,
    config: { terminal_url: "/terminal" },
    historyLength: 2,
  });
  await flush();
  assert.equal(stacked.window.history.pushed.length, 1);
  assert.equal(stacked.window.history.state.__svBackGuard, true);

  // Reloading while already on the guard entry must not stack another sentinel.
  const reloaded = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    bodyData: { mobileView: "list" },
    fetch: board.fetch,
    historyLength: 3,
    historyState: { __svBackGuard: true },
  });
  await flush();
  assert.deepEqual(reloaded.window.history.pushed, []);

  // Swiping/popping back off the guard re-arms a fresh guard entry instead of leaving /.
  stacked.window.history.state = null;
  stacked.emit("popstate", { type: "popstate", state: null });
  assert.equal(stacked.window.history.pushed.length, 2);
  assert.equal(stacked.window.history.state.__svBackGuard, true);

  // Explicitly clicking 终端 replaces history and disarms popstate re-arming.
  const navEv = stacked.$("terminal-link").fire("click", { button: 0 });
  assert.equal(navEv.defaultPrevented, true);
  assert.deepEqual(stacked.window.location.replaced, ["/terminal"]);
  stacked.window.history.state = null;
  stacked.emit("popstate", { type: "popstate", state: null });
  assert.equal(stacked.window.history.pushed.length, 2);
});

test("every page puts a fixed, full-width, invisible band on the top edge, and the board's safe areas run through one set of variables", () => {
  const read = (f) => fs.readFileSync(path.join(__dirname, f), "utf8");
  const rule = (css, selector) => {
    const m = css.match(new RegExp(`(?:^|\\n)${selector.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\s*\\{([^}]*)\\}`));
    assert.ok(m, `missing ${selector}`);
    return Object.fromEntries(m[1].split(";").map((d) => d.trim()).filter(Boolean).map((d) => [d.slice(0, d.indexOf(":")).trim(), d.slice(d.indexOf(":") + 1).trim()]));
  };
  // WebKit takes a fixed bar >= 90% of the width and > 10px tall at the top
  // edge, reads its background-color, and skips its blur.
  const assertBand = (decl, color) => {
    for (const [k, v] of Object.entries({ position: "fixed", top: "0", left: "0", right: "0", "z-index": "2147483647", "pointer-events": "none", "background-clip": "text", "-webkit-background-clip": "text", color: "transparent" })) {
      assert.equal(decl[k], v, k);
    }
    assert.ok(parseFloat(decl.height) > 10, "taller than WebKit's 10px thin-border cutoff");
    assert.equal(decl["background-color"], color);
    assert.equal(decl["backdrop-filter"], undefined);
  };
  assertBand(rule(read("super.css"), ".sv-edge"), "var(--sv-surface-1)");
  assert.match(read("super-stream.css"), /--sv-surface-1: #111419;/, "the board's top bar color, which the band and theme-color use");

  const html = read("super.html");
  assert.match(html, /<body[^>]*>\s*<div class="sv-edge" aria-hidden="true"><\/div>/, "the band is in the markup from the first frame");
  assert.match(html, /<div id="super-shell" class="sv-shell">/);
  assert.match(html, /name="viewport" content="[^"]*viewport-fit=cover/);
  assert.match(html, /name="theme-color" content="#111419"/);
  assert.match(html, /name="apple-mobile-web-app-status-bar-style" content="black"/);
  assert.doesNotMatch(html, /target="_top"/);

  // Nothing on the board blurs what is under it except the image viewer.
  assert.doesNotMatch(read("super.css"), /backdrop-filter/);
  // env() appears once per side, in :root.
  const superCSS = read("super-stream.css") + read("super.css");
  assert.deepEqual(superCSS.match(/env\(safe-area-inset-[a-z]+[^)]*\)/g), [
    "env(safe-area-inset-top, 0px)", "env(safe-area-inset-right, 0px)", "env(safe-area-inset-bottom, 0px)", "env(safe-area-inset-left, 0px)",
  ]);
  assert.match(read("super.css"), /\.sv-topbar \{[^}]*height: calc\(52px \+ var\(--sv-sat\)\);[^}]*padding: var\(--sv-sat\) /, "the top bar reaches up under the status bar");
  assert.match(read("super.css"), /html, body \{[^}]*overscroll-behavior: none;/, "no rubber band pulling the bar off the status bar");
  const streamCSS = read("super-stream.css");
  assert.match(streamCSS, /\.sv-code pre \{[^}]*overscroll-behavior-x: contain;/, "code blocks contain horizontal overscroll");
  assert.match(streamCSS, /\.sv-table \{[^}]*overscroll-behavior-x: contain;/, "tables contain horizontal overscroll");
  assert.match(streamCSS, /\.sv-fb-code-scroll \{[^}]*overscroll-behavior-x: contain;/, "file preview code contains horizontal overscroll");
  assert.match(read("super.css"), /\.sv-list-pane \{ padding-left: var\(--sv-sal\); \}\n\.sv-detail-pane \{ padding-right: var\(--sv-sar\); \}/, "landscape notch insets on the outer panes");

});

test("detail header removes pin and done buttons, keeping only title, meta status, and files toggle; cards keep fill pin mark", () => {
  const read = (f) => fs.readFileSync(path.join(__dirname, f), "utf8");
  const html = read("super.html");
  const head = [...html.matchAll(/<header class="sv-detail-head">([\s\S]*?)<\/header>/g)].map((m) => m[1]).find((h) => h.includes('id="detail-title"'));
  assert.doesNotMatch(head, /id="detail-pin"|id="detail-done"|id="detail-export-btn"/);
  assert.match(head, /id="detail-files-btn"/);

  const page = read("super.css");
  const stream = read("super-stream.css");
  assert.match(stream, /\.sv \.sv-card \{[^}]*flex:\s*0 0 auto;/, "cards must never vertically shrink inside .sv-list flexbox");
  assert.match(stream, /\.sv-card-pin \.sv-pin-body,\n\.sv-group-ico \.sv-pin-body \{ fill: currentColor; \}/);
  const phone = page.slice(page.indexOf("@media (max-width: 480px)"));
  assert.match(phone.slice(0, phone.indexOf("\n}\n")), /\.sv-files-label \{ display: none; \}/);
});

test("card failure indicator: 未送达 is a red pill that wraps its reason", () => {
  const read = (f) => fs.readFileSync(path.join(__dirname, f), "utf8");
  const rule = (css, sel) => {
    const at = css.indexOf(`\n${sel} {`);
    assert.ok(at >= 0, `missing ${sel}`);
    return css.slice(at, css.indexOf("}", at));
  };
  const html = read("super.html");
  const head = [...html.matchAll(/<header class="sv-detail-head">([\s\S]*?)<\/header>/g)].map((m) => m[1]).find((h) => h.includes('id="detail-title"'));
  assert.match(head, /<span id="detail-status" class="sv-status" hidden>/, "the pill waits until there is something to say");

  const stream = read("super-stream.css");
  const failed = rule(stream, ".sv .sv-deliv.is-failed");
  for (const want of [/border-radius: 999px;/, /color: var\(--sv-red\);/, /cursor: pointer;/, /font: inherit;/]) assert.match(failed, want);
  assert.match(stream, /\.sv \.sv-deliv\.is-failed:focus-visible \{ outline: 2px solid/);
  assert.match(stream, /@media \(pointer: coarse\) \{\n  \.sv \.sv-deliv\.is-failed \{ min-height: 30px;/);
  const why = rule(stream, ".sv-deliv-why");
  assert.match(why, /text-align: right;/);
  assert.match(why, /overflow-wrap: anywhere;/, "a long reason wraps instead of widening the bubble");
  assert.match(rule(stream, ".sv-flag-failed"), /color: var\(--sv-red\);/);
});

test("unread styles: a count pill on cards, a lit-up Done card, a dot on segments, the 新消息 line, and the Panel's blue count", () => {
  const read = (f) => fs.readFileSync(path.join(__dirname, f), "utf8");
  const stream = read("super-stream.css");
  const rule = (css, sel) => {
    const at = css.indexOf(`\n${sel} {`);
    assert.ok(at >= 0, `missing ${sel}`);
    return css.slice(at, css.indexOf("}", at));
  };
  assert.match(rule(stream, ".sv-unread"), /background: var\(--sv-accent\);/);
  assert.match(rule(stream, ".sv-unread"), /flex-shrink: 0;/, "the count never squeezes out");
  assert.match(rule(stream, ".sv-card-row .sv-card-preview"), /min-width: 0;/, "the preview ellipsizes beside it");
  assert.match(stream, /\.sv-card\[data-done="true"\]\[data-unread="true"\] \.sv-card-title \{ color: var\(--sv-text\); font-weight: 600; \}/);
  assert.match(rule(stream, '.sv-seg-btn[data-unread="true"] .sv-seg-label::after'), /border-radius: 50%;[\s\S]*background: var\(--sv-accent\);/);
  assert.match(rule(stream, ".sv-unread-line"), /color: var\(--sv-accent\);/);
  assert.match(stream, /\.sv-flag-working \{ color: var\(--sv-blue\);/, "进行中 is a blue tag");
  assert.doesNotMatch(stream, /data-status|data-filter="action"|--sv-amber-bg/, "nothing is left of the old single status");
});

// ---------------------------------------------------------------------------
// Code blocks get a copy button; report paths in text open the report drawer.
// ---------------------------------------------------------------------------

const settle = async (n = 4) => { for (let i = 0; i < n; i += 1) await new Promise((r) => setImmediate(r)); };
const unescapeAttr = (s) => s.replace(/&(lt|gt|quot|#39|amp);/g, (_, e) => ({ lt: "<", gt: ">", quot: '"', "#39": "'", amp: "&" })[e]);
const chipsOf = (html) => [...html.matchAll(/<button type="button" class="sv-mdref" data-sv-report="([^"]*)" title="[^"]*">/g)].map((m) => unescapeAttr(m[1]));

function loadBoardDOM(extraWindow = {}) {
  const env = loadCoreWithParsingDOM(extraWindow);
  const container = env.document.createElement("div");
  env.document.body.appendChild(container);
  return { ...env, container };
}

test("resolveReportPath takes .md files across readable local paths while blocking sensitive paths", () => {
  const { resolveReportPath, resolveBareReportRef, reportLabel } = require("./super-core.js");
  const r = `${ROOT}/threads/th-008.d/trajectory-and-clean-team-report.md`;
  const base = `${ROOT}/threads/th-008.d`;
  for (const [ref, dir, want] of [
    [r, "", r],
    [`file://${r}`, "", r],
    [`file://localhost${r}`, "", r],
    [`file://${ROOT}/threads/th-008.d/%E6%8A%A5%E5%91%8A.md`, "", `${ROOT}/threads/th-008.d/报告.md`],
    [`file://${r}#L10-L20`, "", r],
    ["threads/th-008.d/trajectory-and-clean-team-report.md", "", r],
    ["threads/legacy-workers/w-005.md", "", `${ROOT}/threads/legacy-workers/w-005.md`],
    ["context/projects/terminal.md", "", `${ROOT}/context/projects/terminal.md`],
    ["~/super/threads/th-001.d/notes.MD", "", `${ROOT}/threads/th-001.d/notes.MD`],
    [`<${ROOT}/threads/th-1.d/with space.md>`, "", `${ROOT}/threads/th-1.d/with space.md`],
    // Readable .md files outside super/threads/ now resolve cleanly too.
    [`${ROOT}/README.md`, "", `${ROOT}/README.md`],
    ["/tmp/design-doc.md", "", "/tmp/design-doc.md"],
    ["notes.md", base, `${base}/notes.md`],
    ["./notes.md", base, `${base}/notes.md`],
    ["../th-007.d/report.md", base, `${ROOT}/threads/th-007.d/report.md`],
    // Not a report the drawer may open.
    ["notes.md", "", ""],
    ["/single.md", "", ""],
    [`${ROOT}/threads`, "", ""],
    ["/etc/notes.md", "", ""],
    ["/proc/self/notes.md", "", ""],
    ["/home/alice/.ssh/config.md", "", ""],
    [`${ROOT}/threads/th-008.d/a.png`, "", ""],
    [`${ROOT}/threads/th-008.d/a.mdx`, "", ""],
    [`${ROOT}/threads/th-008.d/a.md.txt`, "", ""],
    ["https://example.com/threads/a.md", "", ""],
    ["//evil.example/threads/a.md", "", ""],
    ["javascript:alert(1)//.md", "", ""],
    [`file://evil.example${r}`, "", ""],
    [`file://${ROOT}/threads/a.md?x=1`, "", ""],
    [`${ROOT}\\threads\\a.md`, "", ""],
    ["../../../../../../etc/x.md", base, ""],
    ["", "", ""],
  ]) {
    assert.equal(resolveReportPath(ref, dir), want, `resolveReportPath(${JSON.stringify(ref)}, ${JSON.stringify(dir)})`);
  }
  // Prose needs a path marker, as with images.
  assert.equal(resolveBareReportRef("notes.md", base), "");
  assert.equal(resolveBareReportRef("./notes.md", base), `${base}/notes.md`);
  assert.equal(resolveBareReportRef("threads/th-008.d/trajectory-and-clean-team-report.md"), r);
  assert.equal(resolveBareReportRef("foo/threads/a.md"), "");
  assert.equal(resolveBareReportRef(`${ROOT}/threads/a.png`), "", "an image is not a report");
  assert.equal(reportLabel(r), "th-008 / trajectory-and-clean-team-report.md");
  assert.equal(reportLabel(`${ROOT}/threads/legacy-workers/w-005.md`), "legacy-workers / w-005.md");
  assert.equal(reportLabel("x.md"), "x.md");
});

test("report paths in Super's text become chips: Markdown links, file://, absolute and root-relative paths, and code spans", () => {
  const r = `${ROOT}/threads/th-008.d/report.md`;
  const n = `${ROOT}/threads/th-008.d/notes.md`;
  const w = `${ROOT}/threads/legacy-workers/w-005.md`;
  const md = [
    `详报 [report.md](file://${r})，另见 [笔记](${n})。`,
    "",
    `- 原文 ${r}，历史归档见 threads/legacy-workers/w-005.md`,
    "- 路径：`threads/th-008.d/notes.md`",
    "- 命令：`cat threads/th-008.d/notes.md`",
  ].join("\n");
  const html = renderSafeMarkdown(md);
  assert.deepEqual(chipsOf(html), [r, n, r, w, n]);
  // A link keeps its label; the full path is the title.
  assert.match(html, /<p>详报 <button type="button" class="sv-mdref" data-sv-report="[^"]+" title="[^"]+"><svg class="sv-ico sv-mdref-ico"[^>]*>.*?<\/svg><span class="sv-mdref-name">report\.md<\/span><\/button>，另见 <button[^>]*>.*?<span class="sv-mdref-name">笔记<\/span><\/button>。<\/p>/);
  // Bare paths and code spans show the short label.
  assert.match(html, /<li>原文 <button[^>]*>.*?<span class="sv-mdref-name">th-008 \/ report\.md<\/span><\/button>，历史归档见 <button[^>]*>.*?<span class="sv-mdref-name">legacy-workers \/ w-005\.md<\/span><\/button><\/li>/);
  assert.match(html, /<li>路径：<button type="button" class="sv-mdref"[^>]*>.*?th-008 \/ notes\.md<\/span><\/button><\/li>/);
  // A command that mentions a path stays plain code.
  assert.match(html, /<li>命令：<code>cat threads\/th-008\.d\/notes\.md<\/code><\/li>/);
  // Chips are buttons, never links, and carry no handlers.
  assert.doesNotMatch(html, /href="[^"]*\.md"|\son\w+=/i);
});

test("report chips never come from fenced code, other folders, web URLs or link labels, and are escaped", () => {
  const r = `${ROOT}/threads/th-008.d/report.md`;
  const fenced = renderSafeMarkdown(["```", r, `[x](${r})`, "```", "", "~~~md", "see threads/th-008.d/report.md", "~~~"].join("\n"));
  assert.doesNotMatch(fenced, /sv-mdref/);
  assert.match(fenced, /<pre><code>\/home\/alice\/super\/threads\/th-008\.d\/report\.md\n\[x\]/);
  assert.doesNotMatch(renderSafeMarkdown(`看 /etc/notes.md、/home/alice/.ssh/x.md、docs/x.md 和 notes.md`), /sv-mdref/);
  const web = renderSafeMarkdown("https://example.com/threads/th-008.d/report.md");
  assert.doesNotMatch(web, /sv-mdref/);
  assert.match(web, /href="https:\/\/example\.com\/threads\/th-008\.d\/report\.md"/);
  // In a link's label a path stays text (or code) inside that link: no button in a link.
  const label = renderSafeMarkdown("[看 `threads/th-008.d/report.md` 吧](https://example.com/x) 与 [threads/th-008.d/report.md](https://example.com/y)");
  assert.doesNotMatch(label, /sv-mdref/);
  assert.match(label, /<a [^>]*href="https:\/\/example\.com\/x"[^>]*>看 <code>threads\/th-008\.d\/report\.md<\/code> 吧<\/a>/);
  // A report link whose label is a code span keeps that code as its label.
  const coded = renderSafeMarkdown(`[\`notes.md\`](${r})`);
  assert.deepEqual(chipsOf(coded), [r]);
  assert.match(coded, /<span class="sv-mdref-name"><code>notes\.md<\/code><\/span>/);
  // Odd characters are escaped in both attributes.
  const odd = renderSafeMarkdown(`[x](${ROOT}/threads/a"b<i>.md)`);
  assert.deepEqual(chipsOf(odd), [`${ROOT}/threads/a"b<i>.md`]);
  assert.match(odd, /data-sv-report="\/home\/alice\/super\/threads\/a&quot;b&lt;i&gt;\.md" title="[^"<>]*a&quot;b&lt;i&gt;\.md"/);
});

test("plain-text messages and quotes turn report paths into chips too, punctuation left outside", () => {
  const r = `${ROOT}/threads/th-008.d/report.md`;
  const html = renderSafeRichText(`报告在 ${r}。另见 file://${ROOT}/threads/th-008.d/notes.md，以及 threads/th-007.d/a.md！`);
  assert.deepEqual(chipsOf(html), [r, `${ROOT}/threads/th-008.d/notes.md`, `${ROOT}/threads/th-007.d/a.md`]);
  assert.match(html, /^报告在 <button[^>]*>.*?<\/button>。另见 <button/);
  assert.match(html, /<\/button>！$/);
  assert.deepEqual(chipsOf(renderSafeRichText(`引用 ${r}`, { gallery: false })), [r]);
  assert.equal(renderSafeRichText("README.md 与 docs/x.md 与 /etc/a.md"), "README.md 与 docs/x.md 与 /etc/a.md");
});

test("inside a report, report paths resolve against the report's own folder", () => {
  const base = `${ROOT}/threads/th-008.d`;
  const html = renderSafeMarkdown("见 ./notes.md、[上一份](../th-007.d/report.md) 和 [同目录](appendix.md)；裸名 appendix.md 不算", { baseDir: base });
  assert.deepEqual(chipsOf(html), [`${base}/notes.md`, `${ROOT}/threads/th-007.d/report.md`, `${base}/appendix.md`]);
  assert.match(html, /裸名 appendix\.md 不算<\/p>$/);
});

test("every fenced code block gets one quiet copy button: it copies the code, says 已复制, keeps focus and the click to itself, and survives polls", async () => {
  const copied = [];
  const { core, document, container } = loadBoardDOM({
    isSecureContext: true,
    navigator: { platform: "MacIntel", clipboard: { writeText: async (t) => { copied.push(t); } } },
  });
  const ctx = { openReports: new Set(), loadReport: core.createReportLoader(() => {}) };
  const thread = {
    id: "th-008",
    messages: [
      { id: "m-1", role: "super", text: "拟回复：\n\n```text\n好的，<今天> 发。\n```\n\n命令：\n\n```sh\nmake check\n```", ts: "2026-11-27T05:00:00Z" },
    ],
  };
  core.renderStream(container, thread, ctx);
  const row = container.querySelector(".sv-msg-super");
  const blocks = row.querySelectorAll(".sv-code");
  assert.equal(blocks.length, 2);
  const buttons = blocks.map((b) => b.querySelectorAll(".sv-code-copy"));
  assert.deepEqual(buttons.map((b) => b.length), [1, 1]);
  const [btn] = buttons[0];
  assert.equal(btn.parent, blocks[0], "in the block's corner, outside the scrolling <pre>");
  assert.equal(btn.className, "sv-copy sv-code-copy");
  assert.equal(btn.type, "button");
  assert.equal(btn.title, "复制代码");
  assert.equal(btn.attributes["aria-label"], "复制代码");
  assert.equal(btn.textContent, "复制");

  let reachedRow = 0;
  row.addEventListener("click", () => { reachedRow += 1; });
  const composer = document.createElement("textarea");
  document.body.appendChild(composer);
  composer.focus();
  assert.equal(btn.fire("pointerdown").defaultPrevented, true, "pressing it leaves focus where it is");
  assert.equal(btn.fire("mousedown").defaultPrevented, true);
  btn.click();
  await settle();
  assert.deepEqual(copied, ["好的，<今天> 发。"], "the code itself, unescaped");
  assert.equal(reachedRow, 0, "the click stops at the button");
  assert.equal(document.activeElement, composer);
  assert.match(btn.className, /is-done/);
  assert.equal(btn.textContent, "已复制");

  // A poll (a new reply) keeps the node, its one button each and the 已复制 state.
  core.renderStream(container, { ...thread, messages: [...thread.messages, { id: "m-2", role: "user", text: "好", ts: "2026-11-27T05:01:00Z" }] }, ctx);
  assert.equal(container.querySelector(".sv-msg-super"), row);
  assert.equal(row.querySelectorAll(".sv-code-copy")[0], btn);
  assert.equal(btn.textContent, "已复制");
  core.hydrateCode(row);
  assert.equal(row.querySelectorAll(".sv-code-copy").length, 2, "hydrating again adds nothing");
  buttons[1][0].click();
  await settle();
  assert.deepEqual(copied, ["好的，<今天> 发。", "make check"]);
  // Other copy buttons keep focus too.
  const draft = core.createCopyButton(() => "x", "复制拟回复");
  assert.equal(draft.className, "sv-copy");
  assert.equal(draft.fire("pointerdown").defaultPrevented, true);
});

test("without the clipboard API copying falls back to a hidden textarea and hands focus back, never re-raising a keyboard on touch", async () => {
  for (const touch of [false, true]) {
    const { core, document } = loadBoardDOM(touch ? { matchMedia: (q) => ({ matches: q === "(pointer: coarse)" }) } : {});
    let works = true;
    const calls = [];
    document.execCommand = (cmd) => { calls.push([cmd, document.activeElement?.value]); return works; };
    const make = document.createElement;
    document.createElement = (tag) => {
      const node = make(tag);
      if (tag === "textarea") node.select = () => node.focus();
      return node;
    };
    const composer = make("textarea");
    document.body.appendChild(composer);
    composer.focus();
    const focusCalls = composer.focusCalls;
    const host = make("div");
    document.body.appendChild(host);
    host.innerHTML = renderSafeMarkdown("```\nmake build\n```");
    core.hydrateCode(host);
    const btn = host.querySelector(".sv-code-copy");
    btn.click();
    await settle();
    assert.deepEqual(calls, [["copy", "make build"]], "copies from the selected helper");
    assert.equal(document.body.querySelectorAll("textarea").length, 1, "the helper is gone");
    assert.equal(btn.textContent, "已复制");
    if (touch) {
      assert.equal(composer.focusCalls, focusCalls, "touch: the text field is left alone");
      assert.notEqual(document.activeElement, composer);
    } else {
      assert.equal(document.activeElement, composer, "desktop: focus is back in the composer");
      assert.equal(composer.focusCalls, focusCalls + 1);
    }
    works = false;
    btn.click();
    await settle();
    assert.equal(btn.textContent, "复制失败");
    assert.match(btn.className, /is-failed/);
  }
});

test("inline report chips open drawers right where they are without bottom-of-bubble file cards, and open drawers survive polls and rebuilds", async () => {
  const { core, container, ctx: realm } = loadBoardDOM();
  const r = `${ROOT}/threads/th-008.d/report.md`;
  const n = `${ROOT}/threads/th-008.d/notes.md`;
  const fetched = [];
  realm.fetch = async (url) => {
    const p = decodeURIComponent(url.slice(url.indexOf("?path=") + 6));
    fetched.push(p);
    const content = p === r ? "# 详报\n\n另见 ./notes.md\n\n```sh\nmake check\n```" : "笔记正文";
    return { ok: true, status: 200, json: async () => ({ content }) };
  };
  let layouts = 0;
  const ctx = { openReports: new Set(), loadReport: core.createReportLoader(() => {}), onLayout: () => { layouts += 1; } };
  const sup = { id: "m-1", role: "super", text: `结论见 ${r}。\n\n- 细节：\`threads/th-008.d/notes.md\`\n  - 子项\n\n尾段`, reports: [r, r], ts: "2026-11-27T05:00:00Z" };
  const inc = { id: "m-2", role: "incoming", sender: "王五", text: "看下 threads/th-008.d/notes.md 吧", ts: "2026-11-27T05:01:00Z" };
  const thread = { id: "th-008", messages: [sup, inc] };
  core.renderStream(container, thread, ctx);
  const first = container.querySelector(".sv-msg-super");
  const md = first.querySelector(".sv-msg-md");
  const [pChip, liChip] = md.querySelectorAll(".sv-mdref");
  assert.equal(pChip.dataset.svReport, r);
  assert.equal(liChip.dataset.svReport, n);
  assert.equal(first.querySelectorAll(".sv-report-card").length, 0, "no bottom-of-bubble file card stack");
  assert.equal(first.querySelector(".sv-reports"), null, "no .sv-reports section under bubble");
  for (const chip of [pChip, liChip]) assert.equal(chip.attributes["aria-expanded"], "false");
  let reachedRow = 0;
  first.addEventListener("click", () => { reachedRow += 1; });

  // A chip in a list item unfolds its drawer inside the item, above the sub-list…
  const li = liChip.closest("li");
  assert.equal(liChip.fire("pointerdown").defaultPrevented, true);
  liChip.click();
  await settle();
  const nDrawer = li.querySelector(".sv-report-drawer");
  assert.ok(nDrawer);
  assert.equal(nDrawer.hidden, false);
  assert.equal(nDrawer.nextSibling?.tagName, "UL", "above the sub-list");
  assert.equal(nDrawer.querySelector(".sv-report-path").textContent, n);
  assert.equal(nDrawer.querySelector(".sv-report-body").textContent, "笔记正文");
  assert.equal(liChip.attributes["aria-expanded"], "true");
  assert.ok(ctx.openReports.has(`th-008:m-1:${n}`));
  liChip.click();
  assert.equal(nDrawer.parent, null);
  assert.equal(nDrawer.hidden, true);
  assert.equal(liChip.attributes["aria-expanded"], "false");
  assert.ok(!ctx.openReports.has(`th-008:m-1:${n}`));

  // A chip in a paragraph opens its drawer right after that paragraph.
  pChip.click();
  await settle();
  const rDrawer = pChip.closest("p").nextSibling;
  assert.equal(rDrawer.className, "sv-report-drawer");
  assert.equal(rDrawer.hidden, false);
  assert.equal(pChip.attributes["aria-expanded"], "true");
  assert.ok(ctx.openReports.has(`th-008:m-1:${r}`));
  const rBody = rDrawer.querySelector(".sv-report-body");
  assert.equal(rBody.querySelectorAll(".sv-code-copy").length, 1, "report code blocks get the copy button too");
  // The report's own ./notes.md resolves to its folder and opens right after it.
  const inner = rBody.querySelector(".sv-mdref");
  assert.equal(inner.dataset.svReport, n);
  inner.click();
  await settle();
  assert.equal(rDrawer.nextSibling, nDrawer);
  assert.equal(nDrawer.hidden, false);
  assert.equal(liChip.attributes["aria-expanded"], "true", "shared with the chip in the list");
  assert.deepEqual(fetched, [n, r], "notes came from the cache");
  assert.equal(reachedRow, 0, "chip clicks never reach the message");
  assert.equal(layouts, 4);

  // A poll keeps the node and every open drawer as is.
  core.renderStream(container, { ...thread, messages: [...thread.messages, { id: "m-3", role: "user", text: "收到", ts: "2026-11-27T05:02:00Z" }] }, ctx);
  assert.equal(container.querySelector(".sv-msg-super"), first);
  assert.equal(rDrawer.hidden, false);
  assert.equal(nDrawer.hidden, false);

  // A rebuilt message (its record changed) reopens both from the cache.
  core.renderStream(container, { ...thread, messages: [{ ...sup, edited: true }, inc] }, ctx);
  const rebuilt = container.querySelector(".sv-msg-super");
  assert.notEqual(rebuilt, first);
  const [r2, n2, ...extra] = rebuilt.querySelectorAll(".sv-report-drawer");
  assert.equal(extra.length, 0);
  assert.equal(r2.hidden, false);
  assert.equal(n2.hidden, false);
  assert.equal(n2.querySelector(".sv-report-body").textContent, "笔记正文");
  assert.deepEqual(fetched, [n, r], "nothing fetched again");

  // Another message's chip has its own drawer, after its plain text.
  const incRow = container.querySelector(".sv-msg-incoming");
  incRow.querySelector(".sv-mdref").click();
  await settle();
  const text = incRow.querySelector(".sv-msg-text");
  assert.equal(text.nextSibling.className, "sv-report-drawer");
  assert.equal(text.nextSibling.hidden, false);
  assert.ok(ctx.openReports.has(`th-008:m-2:${n}`));
});

test("a report opened inside a message is its own document for the image viewer", async () => {
  const { core, document, container, ctx: realm } = loadBoardDOM();
  const r = `${ROOT}/threads/th-008.d/report.md`;
  realm.fetch = async () => ({ ok: true, status: 200, json: async () => ({ content: "![甲](a.png) ![乙](b.png)" }) });
  const ctx = { openReports: new Set(), loadReport: core.createReportLoader(() => {}) };
  core.renderStream(container, { id: "th-008", messages: [{ id: "m-1", role: "super", text: `![封面](threads/th-008.d/cover.png)\n\n详见 ${r}\n\n再看 threads/th-008.d/cover.png`, ts: "2026-11-27T05:00:00Z" }] }, ctx);
  container.querySelector(".sv-mdref").click();
  await settle();
  const msg = container.querySelector(".sv-msg-md");
  const drawer = container.querySelector(".sv-report-drawer");
  assert.equal(drawer.parent, msg, "unfolds inside the message text");
  msg.querySelectorAll("a.sv-img")[0].click();
  const lb1 = document.body.querySelector(".sv-lb");
  assert.ok(lb1);
  assert.equal(lb1.querySelector(".sv-lb-caption").textContent, "封面");
  assert.equal(lb1.querySelector(".sv-lb-counter").textContent, "1 / 1", "the message has one image of its own");
  core.closeImageViewer();
  drawer.querySelectorAll("a.sv-img")[1].click();
  const lb2 = document.body.querySelector(".sv-lb");
  assert.ok(lb2);
  assert.equal(lb2.querySelector(".sv-lb-counter").textContent, "2 / 2");
  core.closeImageViewer();
});

test("a report drawer pages the native lightbox through its own relative images by button and arrow keys", async () => {
  const { core, document, container, key, ctx: realm } = loadBoardDOM();
  const r = `${ROOT}/threads/th-016.d/report.md`;
  const base = `${ROOT}/threads/th-016.d`;
  realm.fetch = async () => ({ ok: true, status: 200, json: async () => ({
    content: "## 实拍\n\n- 大厅 `1440x900/lobby.png`\n- 对局 trajectory/done/shots/desk-2-done.png\n\n![对照](./compare/p0.png)",
  }) });
  const ctx = { openReports: new Set(), loadReport: core.createReportLoader(() => {}) };
  core.renderStream(container, { id: "th-016", messages: [{ id: "m-1", role: "super", text: `详见 ${r}`, ts: "2026-11-27T05:00:00Z" }] }, ctx);
  container.querySelector(".sv-mdref").click();
  await settle();
  const drawer = container.querySelector(".sv-report-drawer");
  const thumbs = drawer.querySelectorAll("a.sv-img");
  assert.deepEqual(thumbs.map((n) => n.dataset.svImg), [`${base}/1440x900/lobby.png`, `${base}/trajectory/done/shots/desk-2-done.png`, `${base}/compare/p0.png`]);
  thumbs[0].click();
  const lb = document.body.querySelector(".sv-lb");
  assert.equal(core.isImageViewerOpen(), true);
  assert.equal(lb.querySelector(".sv-lb-counter").textContent, "1 / 3");
  lb.querySelector(".sv-lb-next").click();
  assert.equal(lb.querySelector(".sv-lb-img").src, IMG(`${base}/trajectory/done/shots/desk-2-done.png`));
  key("keydown", "ArrowRight");
  assert.equal(lb.querySelector(".sv-lb-counter").textContent, "3 / 3");
  assert.equal(lb.querySelector(".sv-lb-caption").textContent, "对照");
  key("keydown", "ArrowLeft");
  assert.equal(lb.querySelector(".sv-lb-counter").textContent, "2 / 3");
  key("keydown", "Escape");
  assert.equal(core.isImageViewerOpen(), false);
  assert.equal(document.body.querySelector(".sv-lb"), null);
});

test("code copy and report chip styles: the button sits in the corner out of the flow, shows on hover on desktop and always on touch", () => {
  const css = fs.readFileSync(path.join(__dirname, "super-stream.css"), "utf8");
  const rule = (sel) => {
    const at = css.indexOf(`\n${sel} {`);
    assert.ok(at >= 0, `missing ${sel}`);
    return css.slice(at, css.indexOf("}", at));
  };
  assert.match(css, /\n\.sv-code \{ position: relative;/);
  const copy = rule(".sv .sv-code-copy");
  for (const decl of ["position: absolute;", "top: 6px;", "right: 6px;", "opacity: 0;", "user-select: none;"]) assert.ok(copy.includes(decl), decl);
  assert.match(css, /\.sv-code:hover > \.sv-code-copy,\n\.sv \.sv-code-copy:focus-visible,\n\.sv \.sv-code-copy\.is-done,\n\.sv \.sv-code-copy\.is-failed \{ opacity: 1; \}/);
  const touchAt = css.indexOf("@media (hover: none), (pointer: coarse) {");
  assert.ok(touchAt >= 0);
  const touch = css.slice(touchAt, css.indexOf("\n}\n", touchAt));
  assert.match(touch, /\.sv \.sv-code-copy \{[^}]*opacity: 1;/);
  assert.match(touch, /\.sv-code\[data-lang\]::after \{ display: none; \}/);
  // .sv .sv-copy has the same specificity: the code copy rules only win (size,
  // opaque background) when they come after it.
  const generic = css.indexOf("\n.sv .sv-copy {");
  assert.ok(generic >= 0);
  assert.ok(css.indexOf("\n.sv .sv-code-copy {") > generic, "code copy rules come after .sv .sv-copy");
  assert.ok(css.indexOf("\n.sv .sv-code-copy:hover {") > css.indexOf("\n.sv .sv-copy:hover {"), "hover after .sv .sv-copy:hover");
  assert.ok(css.indexOf("\n.sv .sv-code-copy.is-done {") > css.indexOf("\n.sv .sv-copy.is-done {"), "done after .sv .sv-copy.is-done");
  assert.ok(touchAt > generic, "touch sizes come after .sv .sv-copy");
  assert.match(rule(".sv .sv-mdref"), /display: inline-flex;/);
  assert.match(css, /\.sv \.sv-mdref\[aria-expanded="true"\] \{ border-color: var\(--sv-accent-line\);/);
  assert.match(css, /\n\.sv-bubble:has\(\.sv-report-drawer:not\(\[hidden\]\)\) \{ align-self: stretch; \}/);
});

// ---------------------------------------------------------------------------
// Images in messages: paste / drop / pick, upload at once, send with the text.
// ---------------------------------------------------------------------------

test("image tray: pasted, dropped and picked images upload at once, show their state, drop with ×, retry on a tap and survive a reload", async () => {
  const { core, document, window } = loadCoreWithDOM();
  const revoked = [];
  window.URL = { createObjectURL: (f) => `blob:${f.name}`, revokeObjectURL: (u) => revoked.push(u) };
  window.AbortController = AbortController;
  const calls = [];
  const answers = [];
  const fetch = (url, opts) => {
    calls.push({ url, opts });
    return new Promise((resolve) => answers.push(resolve));
  };
  const storage = memoryStorage();
  const feedback = [];
  let unauthorized = 0;
  let changes = 0;
  const tray = core.createImageTray({
    storage, key: "th-001", fetch,
    onChange: () => { changes += 1; },
    onFeedback: (m, tone) => feedback.push([m, tone]),
    onUnauthorized: () => { unauthorized += 1; },
  });
  const tiles = () => tray.strip.querySelectorAll(".sv-tray-item").map((t) => t.dataset.state);
  const faces = () => tray.strip.querySelectorAll(".sv-tray-face");
  assert.equal(tray.strip.hidden, true, "nothing waiting: no strip");
  assert.equal(tray.pick.getAttribute("aria-label"), "添加图片");
  assert.equal(tray.pick.type, "button");
  assert.equal(tray.input.type, "file");
  assert.equal(tray.input.accept, "image/*", "the photo library on iPhone / iPad");
  assert.equal(tray.input.multiple, true);
  assert.equal(tray.input.hidden, true);

  // Paste: images only; a text paste stays a text paste.
  const box = document.createElement("textarea");
  tray.bindPaste(box);
  const paste = (clipboardData) => {
    const ev = { clipboardData, prevented: false, preventDefault() { this.prevented = true; } };
    box.listeners.paste[0](ev);
    return ev.prevented;
  };
  assert.equal(paste({ files: [], items: [{ kind: "string" }] }), false);
  assert.equal(paste({ files: [{ name: "spec.pdf", type: "application/pdf", size: 9 }] }), false, "other files are left to the browser");
  assert.equal(calls.length, 0);
  assert.equal(paste({ files: [pngFile("a.png")] }), true);
  assert.equal(calls.length, 1);
  assert.equal(calls[0].url, "/api/upload");
  assert.equal(calls[0].opts.method, "POST");
  assert.equal(calls[0].opts.credentials, "same-origin");
  assert.equal(calls[0].opts.headers["Content-Type"], "image/png");
  assert.equal(calls[0].opts.body.name, "a.png", "the raw file is the body");
  assert.deepEqual(tiles(), ["uploading"]);
  assert.equal(tray.strip.hidden, false);
  assert.equal(tray.strip.querySelector(".sv-tray-img").src, "blob:a.png", "the local copy shows at once");
  assert.match(tray.strip.querySelector(".sv-tray-mark").innerHTML, /sv-spinner/);
  assert.equal(tray.uploading(), 1);
  assert.deepEqual([...tray.paths()], []);
  // A clipboard that only lists items (older Safari).
  assert.equal(paste({ files: [], items: [{ kind: "file", getAsFile: () => pngFile("b.png") }] }), true);
  assert.equal(calls.length, 2);

  // Unsupported or oversized images fail at once without an upload; other files are skipped.
  tray.add([{ name: "c.heic", type: "image/heic", size: 10 }, { name: "big.png", type: "image/png", size: 21 * 1024 * 1024 }, { name: "notes.txt", type: "text/plain", size: 2 }]);
  assert.equal(calls.length, 2);
  assert.deepEqual(tiles(), ["uploading", "uploading", "failed", "failed"]);
  assert.equal(faces()[2].title, "只支持 PNG、JPEG、WebP、GIF 图片");
  assert.equal(faces()[3].title, "图片超过 20 MB 限制");
  assert.ok(tray.strip.querySelectorAll(".sv-tray-item")[2].querySelector(".sv-tray-ph"), "no local preview for a type the browser may not draw");
  tray.add([{ name: "notes.txt", type: "text/plain", size: 2 }]);
  assert.deepEqual(feedback.at(-1), ["只能添加图片", "error"]);

  // Uploaded: ready; its path goes out with the message and into storage.
  answers[0](jsonResponse(201, { ok: true, path: uploadPath(1) }));
  await flush();
  assert.deepEqual(tiles(), ["ready", "uploading", "failed", "failed"]);
  assert.equal(tray.strip.querySelectorAll(".sv-tray-item")[0].querySelector(".sv-tray-mark"), null);
  assert.deepEqual([...tray.paths()], [uploadPath(1)]);
  assert.deepEqual(JSON.parse(storage.getItem("herdr-super-images")), { "th-001": [uploadPath(1)] });

  // The server refuses one: failed with its reason; a tap sends it again.
  const keptTile = tray.strip.querySelectorAll(".sv-tray-item")[0];
  const keptImg = keptTile.querySelector(".sv-tray-img");
  answers[1](textResponse(415, "只支持 PNG、JPEG、WebP、GIF 图片\n"));
  await flush();
  assert.deepEqual(tiles(), ["ready", "failed", "failed", "failed"]);
  assert.equal(tray.strip.querySelectorAll(".sv-tray-item")[0], keptTile, "another upload finislot-ag leaves this tile alone");
  assert.equal(keptTile.querySelector(".sv-tray-img"), keptImg, "…and does not reload its picture");
  assert.equal(faces()[1].title, "只支持 PNG、JPEG、WebP、GIF 图片（点此重试）");
  assert.equal(tray.failed(), 3);
  faces()[2].click();
  assert.equal(calls.length, 2, "nothing to resend for a file refused before upload");
  faces()[1].click();
  assert.equal(calls.length, 3, "a tap on a failed upload sends it again");
  assert.deepEqual(tiles(), ["ready", "uploading", "failed", "failed"]);
  answers[2](jsonResponse(201, { ok: true, path: uploadPath(2) }));
  await flush();
  assert.deepEqual([...tray.paths()], [uploadPath(1), uploadPath(2)]);

  // × drops a tile and its local copy; oversized files never created a blob URL, while uploaded ones revoked theirs on completion.
  tray.strip.querySelectorAll(".sv-tray-x")[3].click();
  tray.strip.querySelectorAll(".sv-tray-x")[2].click();
  assert.deepEqual(tiles(), ["ready", "ready"]);
  assert.ok(!revoked.includes("blob:big.png"), "oversized file rejected before createObjectURL");
  assert.ok(revoked.includes("blob:a.png"), "uploaded image revokes its local blob URL");
  assert.ok(revoked.includes("blob:b.png"), "retried uploaded image revokes its local blob URL");
  assert.equal(tray.failed(), 0);

  // Removing one mid-upload aborts it; its late answer changes nothing.
  tray.add([pngFile("d.png")]);
  const signal = calls[3].opts.signal;
  tray.strip.querySelectorAll(".sv-tray-x")[2].click();
  assert.equal(signal.aborted, true);
  answers[3](jsonResponse(201, { ok: true, path: uploadPath(9) }));
  await flush();
  assert.deepEqual([...tray.paths()], [uploadPath(1), uploadPath(2)]);
  assert.deepEqual(tiles(), ["ready", "ready"]);

  // A lapsed session: failed, and the host signs in again.
  tray.add([pngFile("e.png")]);
  answers[4](textResponse(401, "authentication required"));
  await flush();
  assert.equal(unauthorized, 1);
  assert.equal(faces()[2].title, "登录已过期（点此重试）");
  tray.strip.querySelectorAll(".sv-tray-x")[2].click();

  // Drop: files light the zone up; images are taken, other files skipped; text drags are left alone.
  const zone = document.createElement("form");
  tray.bindDrop(zone);
  const dt = { types: ["Files"], files: [pngFile("f.png"), { name: "x.pdf", type: "application/pdf", size: 1 }] };
  const ev = () => ({ dataTransfer: dt, prevented: false, preventDefault() { this.prevented = true; } });
  zone.listeners.dragenter[0](ev());
  assert.equal(zone.dataset.drag, "true");
  const over = ev();
  zone.listeners.dragover[0](over);
  assert.equal(over.prevented, true);
  zone.listeners.dragleave[0](ev());
  assert.equal(zone.dataset.drag, undefined);
  zone.listeners.dragenter[0](ev());
  const drop = ev();
  zone.listeners.drop[0](drop);
  assert.equal(drop.prevented, true);
  assert.equal(zone.dataset.drag, undefined);
  assert.equal(calls.length, 6);
  assert.equal(calls[5].opts.body.name, "f.png");
  const textDrag = { dataTransfer: { types: ["text/plain"] }, prevented: false, preventDefault() { this.prevented = true; } };
  zone.listeners.dragover[0](textDrag);
  assert.equal(textDrag.prevented, false);

  // Pick: the hidden input's files, then it resets for the same file again.
  tray.input.files = [pngFile("g.png")];
  tray.input.value = "C:\\fakepath\\g.png";
  tray.input.listeners.change[0]();
  assert.equal(calls.length, 7);
  assert.equal(tray.input.value, "");

  // Sending waits for uploads in flight.
  let settled = false;
  void tray.settle().then(() => { settled = true; });
  answers[5](jsonResponse(201, { ok: true, path: uploadPath(3) }));
  await flush();
  assert.equal(settled, false, "g.png is still on its way");
  answers[6](jsonResponse(201, { ok: true, path: uploadPath(4) }));
  await flush();
  assert.equal(settled, true);
  assert.deepEqual([...tray.paths()], [uploadPath(1), uploadPath(2), uploadPath(3), uploadPath(4)]);

  // Nine at most per message.
  tray.add(Array.from({ length: 7 }, (_, i) => pngFile(`n${i}.png`)));
  const inFlight = calls.at(-1).opts.signal;
  assert.equal(tray.count(), 9);
  assert.deepEqual(feedback.at(-1), ["一条消息最多 9 张图片，多出的没有加上", "error"]);
  tray.pick.click();
  assert.deepEqual(feedback.at(-1), ["一条消息最多 9 张图片", "error"]);

  // Each key keeps its own; a reload brings back the uploaded ones from storage.
  tray.setKey("th-002");
  tray.add([pngFile("h.png")]);
  answers.at(-1)(jsonResponse(201, { ok: true }));
  await flush();
  assert.deepEqual(tray.strip.querySelectorAll(".sv-tray-item").map((t) => t.dataset.state), ["failed"], "an answer without a path is no upload");
  assert.equal(tray.strip.querySelector(".sv-tray-face").title, "上传失败：服务器没给出路径（点此重试）");
  tray.strip.querySelector(".sv-tray-x").click();
  assert.equal(tray.strip.hidden, true);
  assert.deepEqual([...tray.paths()], []);
  tray.setKey("th-001");
  assert.equal(tray.count(), 9);
  const saved = JSON.parse(storage.getItem("herdr-super-images"));
  storage.setItem("herdr-super-images", JSON.stringify({ ...saved, "th-001": [...saved["th-001"], 42, "/x/notes.txt", null] }));
  const reloaded = core.createImageTray({ storage, key: "th-001", fetch });
  assert.deepEqual([...reloaded.paths()], [uploadPath(1), uploadPath(2), uploadPath(3), uploadPath(4)]);
  assert.equal(reloaded.strip.querySelector(".sv-tray-img").src, THUMB(uploadPath(1), 320), "restored tiles load thumbnails from the gateway");
  assert.deepEqual(reloaded.strip.querySelectorAll(".sv-tray-item").map((t) => t.dataset.state), ["ready", "ready", "ready", "ready"]);

  // Sent: clear drops them all (uploads in flight abort) and storage forgets them.
  tray.clear();
  assert.equal(inFlight.aborted, true);
  assert.equal(tray.count(), 0);
  assert.equal(tray.strip.hidden, true);
  assert.equal(storage.getItem("herdr-super-images"), null);
  assert.ok(changes > 0);

  // A local copy the browser cannot draw falls back to the placeholder.
  tray.add([pngFile("broken.png")]);
  const broken = tray.strip.querySelector(".sv-tray-img");
  assert.equal(broken.src, "blob:broken.png");
  broken.listeners.error[0]();
  assert.equal(tray.strip.querySelector(".sv-tray-img"), null);
  assert.ok(tray.strip.querySelector(".sv-tray-ph"), "the placeholder, not a broken picture");
  assert.ok(revoked.includes("blob:broken.png"));
  tray.clear();
});

test("a user's message shows its uploaded images as pictures alone, and previews read them as [图片]", () => {
  const { core } = loadCoreWithDOM();
  const a = uploadPath(1);
  const b = uploadPath(2);
  const html = core.renderSafeRichText(`看这两张图\n\n![图片](${a})\n![图片](${b})`);
  assert.match(html, /^看这两张图<div class="sv-gallery" data-layout="row">/, "the text, then the pictures");
  assert.equal((html.match(/class="sv-img"/g) || []).length, 2);
  assert.ok(html.includes(`data-sv-img="${a}"`) && html.includes(`data-sv-img="${b}"`));
  assert.doesNotMatch(html.replace(/<[^>]*>/g, ""), /!\[|\]\(|uploads/, "no Markdown or path left in the text");
  assert.match(core.renderSafeRichText(`![图片](${a})`), /^<div class="sv-gallery" data-layout="single">/, "images only: just the picture");
  // Only local whitelisted images become pictures; anything else stays text.
  const other = core.renderSafeRichText("![x](/etc/passwd.png) ![y](https://evil.test/a.png)");
  assert.doesNotMatch(other, /sv-gallery|<img/);
  assert.match(other, /!\[x\]\(\/etc\/passwd\.png\)/);
  const msg = (text) => ({ messages: [{ id: "m-1", role: "user", text }] });
  assert.equal(core.threadPreviewText(msg(`看这两张图\n\n![图片](${a})\n![图片](${b})`)), "我: 看这两张图 [图片] [图片]");
  assert.equal(core.threadPreviewText(msg(`![图片](${a})`)), "我: [图片]");
});

test("page: an image pasted into the reply box goes out with the text; the bubble shows the picture and opens the lightbox", async () => {
  const board = fakeBoard();
  const app = deskApp(board);
  app.window.URL = { createObjectURL: (f) => `blob:${f.name}`, revokeObjectURL() {} };
  await flush();
  cardOf(app, "th-001").click();
  await flush();
  const input = app.$("reply-input");
  const strip = app.$("reply-form").querySelector(".sv-tray");
  const pick = app.$("reply-form").querySelector(".sv-attach");
  assert.ok(pick, "a quiet pick button by the input");
  assert.equal(pick.parentNode, app.$("reply-send-btn").parentNode, "next to Send");
  assert.equal(strip.nextSibling, app.$("reply-form").querySelector(".sv-composer-box"), "the strip sits right above the input");
  assert.equal(strip.hidden, true);

  const pasted = input.fire("paste", { clipboardData: { files: [pngFile("截图.png")] } });
  assert.equal(pasted.defaultPrevented, true);
  await flush();
  assert.equal(board.uploads.length, 1);
  assert.equal(board.uploads[0].type, "image/png");
  assert.equal(strip.hidden, false);
  assert.deepEqual(strip.querySelectorAll(".sv-tray-item").map((t) => t.dataset.state), ["ready"]);
  assert.equal(app.$("reply-send-btn").classList.contains("is-ready"), true, "an image alone can be sent");

  input.value = "导出报错，见截图";
  input.fire("input");
  input.fire("keydown", { key: "Enter", ctrlKey: true });
  await flush();
  assert.deepEqual(board.replies, [{ id: "th-001", text: "导出报错，见截图", images: [uploadPath(1)] }]);
  assert.equal(strip.hidden, true, "sent: the strip empties");
  assert.equal(app.storage.getItem("herdr-super-images"), null);
  assert.equal(input.value, "");

  const bubble = app.$("detail-messages").querySelectorAll(".sv-msg-user").at(-1);
  const text = bubble.querySelector(".sv-msg-text");
  assert.equal(text.childNodes[0].textContent, "导出报错，见截图");
  const thumbs = bubble.querySelectorAll("a.sv-img");
  assert.deepEqual(thumbs.map((n) => n.dataset.svImg), [uploadPath(1)]);
  assert.equal(bubble.querySelector(".sv-img-el").src, THUMB(uploadPath(1)));
  assert.doesNotMatch(text.textContent.replace(/图片/g, ""), /uploads|!\[/, "no path or Markdown in the bubble");
  thumbs[0].click();
  const lb = app.document.body.querySelector(".sv-lb");
  assert.ok(lb, "a click opens the native lightbox");
  assert.equal(lb.querySelector(".sv-lb-img").src, IMG(uploadPath(1)));
  // Escape while lightbox is open does not leak to the page's Escape handler.
  app.docKey("Escape");
  lb.querySelector(".sv-lb-close").click();
  assert.equal(app.document.body.querySelector(".sv-lb"), null);
});

test("statuslineView and quotaBarView format AGY slot, 3P, Claude Code, patrol cache, countdowns and thresholds", () => {
  const now = Date.parse("2026-11-28T16:00:00Z");
  assert.equal(formatTokenCount(1000000), "1M");
  assert.equal(formatTokenCount(124300), "124k");
  assert.equal(formatTokenCount(850), "850");
  assert.equal(formatResetCountdown(now + (2 * 60 + 47) * 60 * 1000, now), "2h47m");
  assert.equal(formatResetCountdown(now + (4 * 24 + 14) * 3600 * 1000, now), "4d14h");
  assert.equal(formatResetCountdown(now - 1000, now), "0m");
  assert.equal(formatResetCountdown(0, now), "");

  assert.equal(statuslineView(null, now), null);
  assert.equal(statuslineView({}, now), null);

  const normal = statuslineView({
    slot: "slot-a",
    model: "Gemini 2.5 Pro",
    ctx_pct: 43.3,
    ctx_used: 433000,
    ctx_size: 1000000,
    quota_5h_pct: 92,
    quota_5h_reset_ms: now + (2 * 60 + 47) * 60 * 1000,
    quota_week_pct: 55,
    quota_week_reset_ms: now + (4 * 24 + 14) * 3600 * 1000,
    quota_3p_5h_pct: 100,
    quota_3p_week_pct: 62,
    quota_3p_week_reset_ms: now + 3 * 24 * 3600 * 1000,
    updated_at: "2026-11-28T15:59:00Z",
  }, now);
  assert.equal(normal.slot, "slot-a");
  assert.equal(normal.tone, "normal");
  assert.equal(normal.stale, false);
  assert.equal(normal.ctx.pct, 43.3);
  assert.equal(normal.ctx.shortPct, 43);
  assert.equal(normal.ctx.tokens, "433k/1M");
  assert.equal(normal.q5h.reset, "2h47m");
  assert.equal(normal.qWeek.reset, "4d14h");
  assert.equal(normal.q3p5h.pct, 100);
  assert.equal(normal.q3pWeek.pct, 62);
  assert.equal(normal.q3pWeek.reset, "3d");

  const barView = quotaBarView({
    statusline: {
      slot: "slot-a",
      model: "Gemini 2.5 Pro",
      ctx_pct: 43.3,
      ctx_used: 433000,
      ctx_size: 1000000,
      quota_5h_pct: 92,
      quota_5h_reset_ms: now + (2 * 60 + 47) * 60 * 1000,
      quota_week_pct: 55,
      quota_week_reset_ms: now + (4 * 24 + 14) * 3600 * 1000,
      quota_3p_5h_pct: 100,
      quota_3p_week_pct: 62,
      updated_at: "2026-11-28T15:59:00Z",
    },
    claude: {
      five_hour_pct: 80,
      five_hour_reset_ms: now + 135 * 60 * 1000,
      seven_day_pct: 60,
      seven_day_reset_ms: now + 72 * 3600 * 1000,
      updated_at: "2026-11-28T15:58:00Z",
    },
    cache: {
      updated_at: "2026-11-28T14:00:00Z",
      slots: [
        { slot: "slot-a", active: true, gemini_5h_pct: 92, gemini_week_pct: 55, tp_5h_pct: 100, tp_week_pct: 62 },
        { slot: "slot-b", active: false, gemini_5h_pct: 98, gemini_5h_reset: "11-28 23:00", gemini_week_pct: 91, gemini_week_reset: "12-02 08:00", tp_5h_pct: 100, tp_week_pct: 75 },
      ],
    },
  }, now);
  const barHtml = quotaBarHTML(barView);
  assert.match(barHtml, /AGY.*\(slot-a\)/);
  assert.match(barHtml, /ctx.*43%/);
  assert.match(barHtml, /92%.*55%/);
  assert.match(barHtml, /CC.*80%.*60%/);

  const popHtml = quotaPopoverHTML(barView);
  assert.match(popHtml, /当前 AGY/);
  assert.match(popHtml, /Gemini 2\.5 Pro/);
  assert.match(popHtml, /43\.3%/);
  assert.match(popHtml, /433k\/1M/);
  assert.match(popHtml, /2h47m/);
  assert.match(popHtml, /4d14h/);
  assert.match(popHtml, /3P/);
  assert.match(popHtml, /个人 Claude Code/);
  assert.match(popHtml, /2h15m/);
  assert.match(popHtml, /其他 AGY 槽位/);
  assert.match(popHtml, /slot-b/);
  assert.doesNotMatch(popHtml, /sv-qp-slot-name"><span>slot-a</, "current slot is not duplicated in other AGY slots");

  const warnCtx = statuslineView({ model: "Pro", ctx_pct: 75, quota_5h_pct: 80, quota_week_pct: 60, updated_at: "2026-11-28T15:58:00Z" }, now);
  assert.equal(warnCtx.tone, "warn");
  assert.equal(warnCtx.ctx.level, "warn");

  const critQuota = statuslineView({ model: "Pro", ctx_pct: 40, quota_5h_pct: 10, quota_week_pct: 20, updated_at: "2026-11-28T15:30:00Z" }, now);
  assert.equal(critQuota.tone, "crit");
  assert.equal(critQuota.q5h.level, "crit");
  assert.equal(critQuota.qWeek.level, "warn");
  assert.equal(critQuota.stale, true);
  assert.match(critQuota.tooltip, /超过 15 分钟未更新/);

  // Degraded popover when Claude & patrol cache are absent.
  const degraded = quotaBarView({ statusline: { slot: "slot-a", model: "Pro", ctx_pct: 20, quota_5h_pct: 90, quota_week_pct: 80 } }, now);
  const degradedPop = quotaPopoverHTML(degraded);
  assert.match(degradedPop, /待 Claude 窗口活跃后同步/);
  assert.match(degradedPop, /待下次定时巡检/);
});

test("page: topbar capsule renders AGY + CC, opens/closes quota popover cleanly and scopes Esc to popover", async () => {
  let slPayload = null;
  let clPayload = null;
  let qcPayload = null;
  const board = fakeBoard();
  const origFetch = board.fetch;
  board.fetch = async (url, init) => {
    const resp = await origFetch(url, init);
    if (new URL(url, ORIGIN).pathname === "/api/threads" && (!init?.method || init.method === "GET")) {
      const body = await resp.json();
      if (slPayload) body.statusline = slPayload;
      if (clPayload) body.claude_statusline = clPayload;
      if (qcPayload) body.quota_cache = qcPayload;
      return jsonResponse(200, body);
    }
    return resp;
  };
  const app = deskApp(board);
  await flush();
  const bar = app.$("super-statusline");
  assert.equal(bar.hidden, true, "hidden when API omits all quota snapshots");

  const baseNow = Date.now();
  slPayload = {
    slot: "slot-a",
    model: "Gemini 2.5 Pro",
    ctx_pct: 78.2,
    ctx_used: 782000,
    ctx_size: 1000000,
    quota_5h_pct: 18,
    quota_5h_reset_ms: baseNow + 90 * 60 * 1000,
    quota_week_pct: 55,
    quota_week_reset_ms: baseNow + 50 * 3600 * 1000,
    quota_3p_5h_pct: 100,
    quota_3p_week_pct: 62,
    updated_at: new Date(baseNow).toISOString(),
  };
  await app.poll();
  assert.equal(bar.hidden, false);
  assert.equal(bar.dataset.tone, "warn");
  assert.equal(bar.dataset.stale, undefined);
  assert.match(bar.innerHTML, /AGY.*\(slot-a\)/);
  assert.match(bar.innerHTML, /78%/);
  assert.match(bar.innerHTML, /18%.*55%/);
  assert.doesNotMatch(bar.innerHTML, /CC/);

  // Click capsule to open popover; verify missing Claude/cache graceful placeholders.
  bar.click();
  assert.equal(bar.getAttribute("aria-expanded"), "true");
  const pop = app.document.body.querySelector(".sv-quota-popover");
  assert.ok(pop && !pop.hidden);
  assert.match(pop.innerHTML, /Gemini 2\.5 Pro/);
  assert.match(pop.innerHTML, /78\.2%/);
  assert.match(pop.innerHTML, /782k\/1M/);
  assert.match(pop.innerHTML, /1h30m/);
  assert.match(pop.innerHTML, /待 Claude 窗口活跃后同步/);
  assert.match(pop.innerHTML, /待下次定时巡检/);

  // Poll arrives with Claude Code + patrol cache while popover is open: updates live without closing.
  clPayload = {
    five_hour_pct: 80,
    five_hour_reset_ms: baseNow + 120 * 60 * 1000,
    seven_day_pct: 60,
    seven_day_reset_ms: baseNow + 72 * 3600 * 1000,
    updated_at: new Date(baseNow).toISOString(),
  };
  qcPayload = {
    updated_at: new Date(baseNow - 3600 * 1000).toISOString(),
    slots: [
      { slot: "slot-a", active: true, gemini_5h_pct: 18, gemini_week_pct: 55 },
      { slot: "slot-c", active: false, gemini_5h_pct: 15, gemini_5h_reset: "11-28 23:00", gemini_week_pct: 88, tp_5h_pct: 100, tp_week_pct: 70 },
    ],
  };
  await app.poll();
  assert.equal(pop.hidden, false, "live poll refreshes open popover in place");
  assert.match(bar.innerHTML, /CC.*80%.*60%/);
  assert.match(pop.innerHTML, /2h/);
  assert.match(pop.innerHTML, /slot-c/);

  // Pressing Esc closes the popover without affecting the composer/page state.
  app.emit("keydown", { type: "keydown", key: "Escape", preventDefault() {}, stopPropagation() {} });
  assert.equal(pop.hidden, true);
  assert.equal(bar.getAttribute("aria-expanded"), "false");

  // Clicking outside closes the popover too.
  bar.click();
  assert.equal(pop.hidden, false);
  app.$("thread-list").click();
  assert.equal(pop.hidden, true);

  // Advancing 20 minutes marks stale and advances countdown dynamically.
  bar.click();
  app.advance(20 * 60 * 1000);
  await app.poll();
  assert.equal(bar.dataset.stale, "true");
  assert.match(pop.innerHTML, /1h10m/);

  // Dropping all snapshots hides the bar and closes the popover cleanly.
  slPayload = null;
  clPayload = null;
  qcPayload = null;
  await app.poll();
  assert.equal(bar.hidden, true);
  assert.equal(pop.hidden, true);
});

test("external http(s) links in messages and report drawers open the copy/open dialog without hijacking images, reports or #anchors", async () => {
  const copied = [];
  const opened = [];
  let scheduled = [];
  const { core, document, container, key, ctx: realm } = loadBoardDOM({
    isSecureContext: true,
    navigator: { platform: "MacIntel", clipboard: { writeText: async (text) => { copied.push(text); } } },
    open: (url, target, features) => { const w = { opener: "orig" }; opened.push({ url, target, features, w }); return w; },
    setTimeout: (fn, ms) => { scheduled.push({ fn, ms }); return scheduled.length; },
    clearTimeout: () => {},
  });
  core.bindExternalLinks(container);
  const reportPath = `${ROOT}/threads/th-008.d/links.md`;
  const imgPath = `${ROOT}/threads/th-008.d/shot.png`;
  const docURL = "https://app.example.com/client/docs/demo?id=42";
  const reportURL = "http://example.internal/dashboard#top";
  realm.fetch = async () => ({
    ok: true,
    status: 200,
    json: async () => ({ content: `报告外链：[面板](${reportURL}) 与 ![报告图](shot.png)` }),
  });
  const ctx = { openReports: new Set(), loadReport: core.createReportLoader(() => {}) };
  core.renderStream(container, {
    id: "th-008",
    messages: [{
      id: "m-1",
      role: "super",
      text: `看文档 ${docURL}\n\n![截图](${imgPath})\n\n报告 ${reportPath}`,
      ts: "2026-11-28T05:00:00Z",
    }],
  }, ctx);

  // Add an in-page hash anchor to verify it is not intercepted.
  const hashLink = document.createElement("a");
  hashLink.setAttribute("href", "#section-1");
  hashLink.textContent = "jump";
  container.appendChild(hashLink);
  const hashEv = hashLink.click();
  assert.equal(hashEv.defaultPrevented, false, "#hash anchor keeps default navigation");
  assert.equal(core.isLinkDialogOpen(), false);

  // Clicking the external http(s) link in a message opens the modal dialog.
  const msgLink = container.querySelectorAll("a").find((a) => a.getAttribute("href") === docURL);
  assert.ok(msgLink);
  msgLink.focus();
  const ev = msgLink.click();
  assert.equal(ev.defaultPrevented, true, "plain click does not navigate away");
  assert.equal(core.isLinkDialogOpen(), true);
  const backdrop = document.body.querySelector(".sv-link-backdrop");
  assert.equal(backdrop.hidden, false);
  assert.equal(backdrop.querySelector(".sv-link-url").textContent, docURL);
  assert.equal(opened.length, 0, "clicking link does not auto-open window");

  // Copy writes URL to clipboard, flips to Copied, and auto-closes after 600ms.
  const copyBtn = backdrop.querySelector(".sv-link-copy");
  copyBtn.click();
  await settle();
  assert.deepEqual(copied, [docURL]);
  assert.equal(copyBtn.textContent, "Copied");
  assert.ok(copyBtn.classList.contains("is-done"));
  assert.equal(scheduled.at(-1)?.ms, 600);
  scheduled.at(-1).fn();
  assert.equal(backdrop.hidden, true);
  assert.equal(core.isLinkDialogOpen(), false);
  assert.equal(document.activeElement, msgLink);

  // Open button opens externally with noopener/noreferrer and clears opener.
  msgLink.click();
  backdrop.querySelector(".sv-link-open").click();
  assert.equal(backdrop.hidden, true);
  assert.equal(opened.length, 1);
  assert.equal(opened[0].url, docURL);
  assert.equal(opened[0].target, "_blank");
  assert.equal(opened[0].w.opener, null);

  // Backdrop click and Esc close cleanly.
  msgLink.click();
  backdrop.click();
  assert.equal(backdrop.hidden, true, "backdrop click closes");
  msgLink.click();
  const esc = key("keydown", "Escape");
  assert.equal(esc.defaultPrevented, true);
  assert.equal(esc.stopped, true);
  assert.equal(backdrop.hidden, true, "Esc closes");

  // Report chip still opens the report drawer, and external links inside it open the same dialog.
  container.querySelector(".sv-mdref").click();
  await settle();
  const drawer = container.querySelector(".sv-report-drawer");
  assert.equal(drawer.hidden, false);
  const drawerLink = drawer.querySelectorAll("a").find((a) => a.getAttribute("href") === reportURL);
  assert.ok(drawerLink);
  const dev = drawerLink.click();
  assert.equal(dev.defaultPrevented, true);
  assert.equal(backdrop.hidden, false);
  assert.equal(backdrop.querySelector(".sv-link-url").textContent, reportURL);
  backdrop.querySelector(".sv-link-cancel").click();
  assert.equal(backdrop.hidden, true);

  // Image thumbnails still open the native lightbox (not the link dialog).
  container.querySelector("a.sv-img").click();
  assert.equal(backdrop.hidden, true);
  assert.equal(core.isImageViewerOpen(), true);
  assert.ok(document.body.querySelector(".sv-lb"));
  core.closeImageViewer();
  assert.equal(document.body.querySelector(".sv-lb"), null);

  // Modified clicks keep default new-tab behaviour.
  const metaEv = msgLink.fire("click", { metaKey: true });
  assert.equal(metaEv.defaultPrevented, false);
  assert.equal(core.isLinkDialogOpen(), false);
});

test("external link dialog hands off to Safari via x-safari- on iOS standalone PWA and opens from rendered links", async () => {
  const nav = { href: "https://board.example.test/_super/" };
  const { core, document, container } = loadBoardDOM({
    navigator: { platform: "iPhone", userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)", standalone: true },
    matchMedia: (q) => ({ matches: q === "(pointer: coarse)" || q === "(display-mode: standalone)" }),
    location: nav,
    top: { location: nav },
  });
  core.bindExternalLinks(container);
  core.openLinkDialog("https://app.example.com/client/chat/123");
  const backdrop = document.body.querySelector(".sv-link-backdrop");
  assert.equal(backdrop.hidden, false);
  backdrop.querySelector(".sv-link-open").click();
  assert.equal(backdrop.hidden, true);
  assert.equal(nav.href, "x-safari-https://app.example.com/client/chat/123");

  // In /_super/, clicking a rendered external link opens the dialog and Esc does not close compose/detail behind it.
  const board = fakeBoard([{
    id: "th-001",
    title: "外链测试",
    messages: [{ id: "m-001", role: "super", text: "请看 https://app.example.com/doc/abc", ts: "2026-11-28T05:00:00Z" }],
  }]);
  const app = deskApp(board);
  await flush();
  cardOf(app, "th-001").click();
  await flush();
  const a = app.$("detail-messages").querySelectorAll("a").find((n) => n.getAttribute("href") === "https://app.example.com/doc/abc");
  assert.ok(a);
  a.click();
  assert.equal(app.document.body.querySelector(".sv-link-backdrop").hidden, false);
  app.docKey("Escape");
  assert.equal(app.$("detail-view").hidden, false);
});

test("clicking **https://docs.example.com** in messages or .md reports opens Open link dialog with clean URL while keeping chips/images/[label](url)", async () => {
  const copied = [];
  const opened = [];
  const { core, document, container, ctx: realm } = loadBoardDOM({
    isSecureContext: true,
    navigator: { platform: "MacIntel", clipboard: { writeText: async (text) => { copied.push(text); } } },
    open: (url, target, features) => { const w = { opener: "orig" }; opened.push({ url, target, features, w }); return w; },
  });
  core.bindExternalLinks(container);
  const reportPath = `${ROOT}/threads/th-008.d/links2.md`;
  const imgPath = `${ROOT}/threads/th-008.d/shot2.png`;
  const goldURL = "https://docs.example.com";
  const wikiURL = "https://en.wikipedia.org/wiki/Foo_(bar)";
  realm.fetch = async () => ({
    ok: true,
    status: 200,
    json: async () => ({ content: `报告：**${goldURL}**，还有 **${wikiURL}** 与 [标注](https://b.example/x)` }),
  });
  const ctx = { openReports: new Set(), loadReport: core.createReportLoader(() => {}) };
  core.renderStream(container, {
    id: "th-008",
    messages: [{
      id: "m-009",
      role: "super",
      text: `入口：**${goldURL}**，参考 (${wikiURL})，另见 [文档](https://docs.example/a) ![图](${imgPath}) 报告 ${reportPath}`,
      ts: "2026-11-29T02:00:00Z",
    }],
  }, ctx);

  // Message bold URL opens dialog with clean URL (no trailing **), copies clean URL, opens clean URL.
  const goldLink = container.querySelectorAll("strong a").find((a) => a.getAttribute("href") === goldURL);
  assert.ok(goldLink, "bold autolink rendered as <strong><a> with clean href");
  assert.equal(goldLink.textContent, goldURL);
  goldLink.click();
  const backdrop = document.body.querySelector(".sv-link-backdrop");
  assert.equal(backdrop.hidden, false);
  assert.equal(backdrop.querySelector(".sv-link-url").textContent, goldURL);
  backdrop.querySelector(".sv-link-copy").click();
  await settle();
  assert.deepEqual(copied, [goldURL]);
  backdrop.querySelector(".sv-link-open").click();
  assert.deepEqual(opened.map((o) => o.url), [goldURL]);

  // Parenthesized wiki URL inside message retains balanced (bar) and omits outer ).
  const wikiLink = container.querySelectorAll("a").find((a) => a.getAttribute("href") === wikiURL);
  assert.ok(wikiLink, "parenthesized wiki URL keeps balanced inner parens");
  wikiLink.click();
  assert.equal(backdrop.querySelector(".sv-link-url").textContent, wikiURL);
  backdrop.querySelector(".sv-link-cancel").click();

  // Explicit [label](url), image, and .md report chip all stay intact; bold URL in report drawer is clean too.
  assert.ok(container.querySelectorAll("a").some((a) => a.getAttribute("href") === "https://docs.example/a" && a.textContent === "文档"));
  assert.ok(container.querySelector("a.sv-img"));
  const chip = container.querySelector("button.sv-mdref");
  assert.ok(chip);
  chip.click();
  await settle();
  const drawer = container.querySelector(".sv-report-drawer");
  assert.equal(drawer.hidden, false);
  const drawerGold = drawer.querySelectorAll("strong a").find((a) => a.getAttribute("href") === goldURL);
  assert.ok(drawerGold, "report drawer renders **URL** cleanly");
  assert.ok(drawer.querySelectorAll("a").some((a) => a.getAttribute("href") === "https://b.example/x" && a.textContent === "标注"));
  drawerGold.click();
  assert.equal(backdrop.hidden, false);
  assert.equal(backdrop.querySelector(".sv-link-url").textContent, goldURL);
});

test("page: an image-only reply waits for its upload, a failed one blocks sending until dropped, and images stay with their thread", async () => {
  const board = fakeBoard();
  let release;
  board.uploadReply = () => new Promise((r) => { release = () => r(jsonResponse(201, { ok: true, path: uploadPath(1) })); });
  const app = deskApp(board);
  await flush();
  cardOf(app, "th-001").click();
  await flush();
  const input = app.$("reply-input");
  const strip = app.$("reply-form").querySelector(".sv-tray");
  input.fire("paste", { clipboardData: { files: [pngFile()] } });
  await flush();
  assert.deepEqual(strip.querySelectorAll(".sv-tray-item").map((t) => t.dataset.state), ["uploading"]);

  // Sent before the upload is done: it waits, then goes with the path.
  app.$("reply-form").fire("submit");
  await flush();
  assert.equal(app.$("reply-feedback").textContent, "等图片传完…");
  assert.equal(app.$("reply-send-btn").disabled, true);
  assert.deepEqual(board.replies, []);
  release();
  await flush();
  assert.deepEqual(board.replies, [{ id: "th-001", text: "", images: [uploadPath(1)] }]);
  assert.equal(app.$("reply-send-btn").disabled, false);
  const last = app.$("detail-messages").querySelectorAll(".sv-msg-user").at(-1);
  assert.deepEqual(last.querySelectorAll("a.sv-img").map((n) => n.dataset.svImg), [uploadPath(1)]);
  assert.equal(cardOf(app, "th-001").querySelector(".sv-card-preview").textContent, "我：[图片]");

  // What was typed while waiting goes too (the box is cleared once sent).
  board.uploadReply = () => new Promise((r) => { release = () => r(jsonResponse(201, { ok: true, path: uploadPath(2) })); });
  input.fire("paste", { clipboardData: { files: [pngFile("w.png")] } });
  input.value = "第一句";
  input.fire("input");
  app.$("reply-form").fire("submit");
  await flush();
  input.value = "第一句，再补一句";
  input.fire("input");
  release();
  await flush();
  assert.deepEqual(board.replies.at(-1), { id: "th-001", text: "第一句，再补一句", images: [uploadPath(2)] });
  assert.equal(input.value, "");

  // A refused upload: sending is blocked and says why, until it is dropped.
  board.uploadReply = () => textResponse(415, "只支持 PNG、JPEG、WebP、GIF 图片");
  input.fire("paste", { clipboardData: { files: [pngFile("x.png")] } });
  await flush();
  assert.deepEqual(strip.querySelectorAll(".sv-tray-item").map((t) => t.dataset.state), ["failed"]);
  input.value = "再看这个";
  input.fire("input");
  app.$("reply-form").fire("submit");
  await flush();
  assert.equal(board.replies.length, 2, "nothing sent with a failed image");
  assert.equal(app.$("reply-feedback").textContent, "有图片没传上去：点它重试，或点 × 去掉");
  strip.querySelector(".sv-tray-x").click();
  assert.equal(strip.hidden, true);

  // Images belong to the thread they were added in.
  board.uploadReply = null;
  input.fire("paste", { clipboardData: { files: [pngFile("y.png")] } });
  await flush();
  assert.equal(strip.querySelectorAll(".sv-tray-item").length, 1);
  cardOf(app, "th-002").click();
  await flush();
  assert.equal(strip.hidden, true, "another thread: its own (empty) tray");
  cardOf(app, "th-001").click();
  await flush();
  assert.equal(strip.querySelectorAll(".sv-tray-item").length, 1, "back: the image is still waiting");
  assert.equal(input.value, "再看这个");
});

test("new-thread composer: picked images go out with or without text, count as a draft and survive closing it", async () => {
  const board = fakeBoard();
  const app = deskApp(board);
  await flush();
  const newBtn = app.$("new-thread-btn");
  newBtn.click();
  await flush();
  const form = app.$("compose-host").querySelector(".sv-new");
  const strip = form.querySelector(".sv-tray");
  const text = form.querySelector(".sv-new-text");
  assert.equal(strip.nextSibling, text, "the strip sits right above the text box");
  assert.equal(form.querySelector(".sv-new-foot").children[0].className, "sv-attach", "the pick button leads the foot");
  const input = form.querySelector(".sv-tray-file");
  input.files = [pngFile("a.png"), pngFile("b.png")];
  input.fire("change");
  await flush();
  assert.equal(board.uploads.length, 2);
  assert.deepEqual(strip.querySelectorAll(".sv-tray-item").map((t) => t.dataset.state), ["ready", "ready"]);
  assert.equal(newBtn.dataset.draft, "true", "images alone are a draft");
  assert.equal(form.querySelector(".sv-new-send").classList.contains("is-ready"), true);

  // Closed and reopened: still there.
  app.$("compose-back-btn").click();
  await flush();
  newBtn.click();
  await flush();
  assert.equal(strip.querySelectorAll(".sv-tray-item").length, 2);
  assert.deepEqual(JSON.parse(app.storage.getItem("herdr-super-images")), { new: [uploadPath(1), uploadPath(2)] });

  form.fire("submit");
  await flush();
  assert.deepEqual(board.posts, [{ text: "", images: [uploadPath(1), uploadPath(2)] }]);
  assert.equal(app.$("detail-title").textContent, "图片");
  const first = app.$("detail-messages").querySelector(".sv-msg-user");
  assert.deepEqual(first.querySelectorAll("a.sv-img").map((n) => n.dataset.svImg), [uploadPath(1), uploadPath(2)]);
  assert.equal(strip.hidden, true);
  assert.equal(app.storage.getItem("herdr-super-images"), null);
  assert.equal(newBtn.dataset.draft, "false");

  // Sent before the image is up: it waits, and what was typed meanwhile goes too.
  let release;
  board.uploadReply = () => new Promise((r) => { release = () => r(jsonResponse(201, { ok: true, path: uploadPath(3) })); });
  newBtn.click();
  await flush();
  text.fire("paste", { clipboardData: { files: [pngFile("c.png")] } });
  await flush();
  assert.deepEqual(strip.querySelectorAll(".sv-tray-item").map((t) => t.dataset.state), ["uploading"]);
  text.value = "看图";
  text.fire("input");
  text.fire("keydown", { key: "Enter", metaKey: true });
  await flush();
  assert.equal(form.querySelector(".sv-new-feedback").textContent, "等图片传完…");
  assert.equal(form.querySelector(".sv-new-send").disabled, true);
  text.value = "看图，第二页";
  text.fire("input");
  release();
  await flush();
  assert.deepEqual(board.posts.at(-1), { text: "看图，第二页", images: [uploadPath(3)] });
  assert.equal(text.value, "");
});

test("image tray styles: a quiet attach button, a scrolling strip whose × is not clipped, bigger targets on touch, captionless pictures in the user's bubble", () => {
  const css = fs.readFileSync(path.join(__dirname, "super-stream.css"), "utf8");
  const rule = (sel) => {
    const at = css.indexOf(`\n${sel} {`);
    assert.ok(at >= 0, `missing ${sel}`);
    return css.slice(at, css.indexOf("}", at));
  };
  const attach = rule(".sv .sv-attach");
  for (const decl of ["width: 32px;", "height: 32px;", "background: transparent;", "color: var(--sv-text-3);"]) assert.ok(attach.includes(decl), decl);
  const strip = rule(".sv-tray");
  for (const decl of ["display: flex;", "overflow-x: auto;", "scrollbar-width: none;", "padding: 8px 8px 8px 2px;"]) assert.ok(strip.includes(decl), decl);
  // The × hangs 6px past the tile; the strip's 8px padding keeps it inside the scroll box.
  const x = rule(".sv .sv-tray-x");
  for (const decl of ["position: absolute;", "top: -6px;", "right: -6px;", "width: 20px;", "border-radius: 50%;"]) assert.ok(x.includes(decl), decl);
  assert.match(rule(".sv-tray-item"), /position: relative; flex: 0 0 auto; width: 58px; height: 58px;/);
  assert.match(css, /\n\.sv-tray-item\[data-state="failed"\] \.sv-tray-face \{ border-color: rgba\(240, 138, 128, \.7\); cursor: pointer; \}/);
  assert.match(css, /\n\.sv-composer\[data-drag="true"\] \.sv-composer-box,\n\.sv-new\[data-drag="true"\] \.sv-new-card \{\n  border-color: var\(--sv-accent\);/);
  const touchAt = css.indexOf("@media (pointer: coarse) {\n  .sv .sv-input");
  assert.ok(touchAt >= 0);
  const touch = css.slice(touchAt, css.indexOf("\n}\n", touchAt));
  assert.match(touch, /\.sv-tray-item \{ width: 64px; height: 64px; \}/);
  assert.match(touch, /\.sv \.sv-tray-x \{ width: 24px; height: 24px; top: -7px; right: -7px; \}/);
  assert.match(touch, /\.sv \.sv-attach \{ width: 34px; height: 34px; \}/);
  assert.ok(touchAt > css.indexOf("\n.sv .sv-tray-x {"), "touch sizes come after the base rules");
  assert.match(css, /\n\.sv-msg-user \.sv-img:not\(\.is-broken\) \.sv-img-cap \{ display: none; \}/);
  assert.match(css, /\n\.sv \[hidden\] \{ display: none !important; \}/, "an empty strip takes no room");
});

test("stream bottom-pin: keeps bottom across async images, background/embed restores and in-place updates without yanking scrolled-up readers", async () => {
  const seed = [
    {
      id: "th-001",
      title: "普通对话",
      working: false,
      done: false,
      updated_at: "2026-11-29T01:00:00Z",
      messages: [{ id: "m-001", role: "super", text: "第一条", ts: "2026-11-29T01:00:00Z" }],
    },
    {
      id: "th-020",
      title: "多截图巡检",
      working: false,
      done: false,
      updated_at: "2026-11-29T01:01:00Z",
      messages: [
        { id: "m-001", role: "user", text: "看这几张截图", ts: "2026-11-29T01:01:00Z", delivered: true },
        { id: "m-002", role: "super", text: `![图1](${ROOT}/threads/th-020.d/a.png)\n![图2](${ROOT}/threads/th-020.d/b.png)`, ts: "2026-11-29T01:01:10Z" },
      ],
    },
  ];
  const board = fakeBoard(seed);
  const app = deskApp(board);
  await flush();
  const scroller = app.$("detail-scroll");
  let mockClientH = 400;
  Object.defineProperty(scroller, "clientHeight", { get: () => mockClientH, configurable: true });

  // 1. Switch to th-020; images load asynchronously and grow scrollHeight.
  cardOf(app, "th-020").click();
  await flush();
  assert.equal(scroller.dataset.pinned, "true");
  scroller.scrollHeight = 800;
  app.flushRAF();
  assert.equal(scroller.scrollTop, 800);

  // Even if browser fires a scroll event when scrollHeight jumps > 72px before img.load settles,
  // scrollTop was not moved up by user, so pinnedToBottom must stay true and re-pin!
  scroller.scrollHeight = 1400;
  scroller.fire("scroll");
  assert.equal(scroller.dataset.pinned, "true");
  assert.equal(scroller.scrollTop, 1400);

  // Image finishes loading later and grows container again -> stays at bottom.
  const imgs = app.$("detail-messages").querySelectorAll("img.sv-img-el");
  assert.equal(imgs.length, 2);
  scroller.scrollHeight = 2000;
  imgs[0].naturalWidth = 800;
  imgs[0].naturalHeight = 600;
  imgs[0].fire("load");
  assert.equal(scroller.scrollTop, 2000);

  // 2. Existing message grows in-place (count unchanged, grew === false) during poll -> stays pinned!
  board.threads[1].messages[1].text += "\n\n补充结论：已确认全绿。";
  board.threads[1].updated_at = "2026-11-29T01:02:00Z";
  scroller.scrollHeight = 2350;
  await app.poll();
  assert.equal(scroller.scrollTop, 2350);

  // 3. Page goes background (clientHeight becomes 0, Safari resets scrollTop to 0),
  // then returns to foreground -> automatically restores to bottom!
  mockClientH = 0;
  scroller.scrollTop = 0;
  scroller.fire("scroll");
  assert.equal(scroller.dataset.pinned, "true", "hidden scroll=0 never unpins");
  await app.setHidden(true);
  await app.setHidden(false);
  mockClientH = 400;
  app.triggerResize();
  app.flushRAF();
  assert.equal(scroller.scrollTop, 2350, "returning from background restores bottom");

  // 4. User intentionally scrolls UP to read older history -> NOT pulled back on image load, resize, or background restore.
  scroller.scrollTop = 300;
  scroller.fire("scroll");
  assert.equal(scroller.dataset.pinned, "false");
  scroller.scrollHeight = 2700;
  imgs[1].naturalWidth = 800;
  imgs[1].naturalHeight = 600;
  imgs[1].fire("load");
  app.triggerResize();
  app.emit("pageshow", { type: "pageshow" });
  await app.setHidden(true);
  await app.setHidden(false);
  assert.equal(scroller.scrollTop, 300, "user reading position stays intact");
});

test("inline message avatar sits inside sv-msg-head without sv-msg-gutter so bubbles expand full width", () => {
  const { core, document } = loadCoreWithDOM();
  const container = document.createElement("div");
  const ctx = { openReports: new Set(), loadReport: async () => {} };
  const thread = {
    id: "th-avatar",
    source: "群聊",
    messages: [
      { id: "m-1", role: "incoming", sender: "张明", text: "第一条", ts: "2026-11-29T01:00:00Z" },
      { id: "m-2", role: "super", text: "第一条回复", ts: "2026-11-29T01:01:00Z" },
      { id: "m-3", role: "super", text: "紧接续发", ts: "2026-11-29T01:02:00Z" },
      { id: "m-4", role: "user", text: "用户消息", delivered: true, ts: "2026-11-29T01:03:00Z" },
    ],
  };
  core.renderStream(container, thread, ctx);
  const msgs = container.querySelectorAll(".sv-msg");
  assert.equal(msgs.length, 4);
  assert.equal(container.querySelectorAll(".sv-msg-gutter").length, 0, "no separate gutter column");

  // Incoming message: avatar is first child of sv-msg-head before sender name.
  const incHead = msgs[0].querySelector(".sv-msg-head");
  assert.ok(incHead);
  assert.match(incHead.children[0].className, /sv-avatar-incoming/);
  assert.equal(incHead.children[0].textContent, "张");
  assert.equal(incHead.children[1].className, "sv-msg-name");

  // Super message: avatar S sits inside sv-msg-head before Super name.
  const superHead = msgs[1].querySelector(".sv-msg-head");
  assert.ok(superHead);
  assert.match(superHead.children[0].className, /sv-avatar-super/);
  assert.equal(superHead.children[0].textContent, "S");
  assert.equal(superHead.children[1].textContent, "Super");

  // Continued super message omits head and avatar, aligning flush left.
  assert.match(msgs[2].className, /is-continued/);
  assert.equal(msgs[2].querySelector(".sv-msg-head"), null);
  assert.equal(msgs[2].querySelector(".sv-avatar"), null);

  // User message stays right-aligned without head or avatar.
  assert.equal(msgs[3].querySelector(".sv-msg-head"), null);
  assert.equal(msgs[3].querySelector(".sv-avatar"), null);
});

test("mobile detail hides topbar, preserves safe-area top padding, closes quota popover, and uses dynamic title branding", async () => {
  const read = (f) => fs.readFileSync(path.join(__dirname, f), "utf8");
  const html = read("super.html");
  assert.match(html, /<title>__TITLE__<\/title>/);
  assert.match(html, /<h1 id="brand-name" class="sv-brand-name">Super <span>Agent<\/span><\/h1>/);
  assert.match(html, /getElementById\("brand-name"\)/);

  const pageCss = read("super.css");
  const narrow = pageCss.slice(pageCss.indexOf("@media (max-width: 820px)"));
  assert.match(narrow, /\.sv-page\[data-mobile-view="detail"\] \.sv-topbar \{ display: none; \}/);
  assert.match(narrow, /\.sv-page\[data-mobile-view="detail"\] \.sv-detail-head \{ padding-top: calc\(8px \+ var\(--sv-sat\)\); \}/);

  let slPayload = {
    slot: "slot-a",
    model: "Gemini 2.5 Pro",
    ctx_pct: 27,
    quota_5h_pct: 90,
    quota_week_pct: 48,
    updated_at: new Date().toISOString(),
  };
  const board = fakeBoard();
  const origFetch = board.fetch;
  board.fetch = async (url, init) => {
    const resp = await origFetch(url, init);
    if (new URL(url, ORIGIN).pathname === "/api/threads" && (!init?.method || init.method === "GET")) {
      const body = await resp.json();
      if (slPayload) body.statusline = slPayload;
      return jsonResponse(200, body);
    }
    return resp;
  };
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, narrow: true, touch: true });
  await flush();
  assert.equal(app.document.body.dataset.mobileView, "list");
  app.$("super-statusline").click();
  const pop = app.document.body.querySelector(".sv-quota-popover");
  assert.ok(pop && !pop.hidden, "quota popover opens on mobile list view");

  cardOf(app, "th-001").click();
  await flush();
  assert.equal(app.document.body.dataset.mobileView, "detail");
  assert.equal(pop.hidden, true, "entering thread detail closes open quota popover");

  app.$("mobile-back-btn").click();
  assert.equal(app.document.body.dataset.mobileView, "list");

  app.$("super-statusline").click();
  assert.equal(pop.hidden, false);
  app.$("new-thread-btn").click();
  assert.equal(app.document.body.dataset.mobileView, "detail");
  assert.equal(pop.hidden, true, "entering compose view also closes open quota popover");
});

test("renderThreadList reuses unchanged card DOM nodes and refreshListTimes updates timestamps in place", () => {
  const { core, document } = loadCoreWithParsingDOM();
  const list = document.createElement("div");
  const now1 = Date.parse("2026-11-30T10:02:00Z");
  const now2 = Date.parse("2026-11-30T10:05:00Z");
  const threads = [
    { id: "th-1", title: "活跃任务", working: true, done: false, updated_at: "2026-11-30T10:00:00Z", preview: { text: "进展一", role: "super" }, unread_count: 1 },
    { id: "th-2", title: "次活跃任务", working: false, done: false, updated_at: "2026-11-30T09:50:00Z", preview: { text: "跟进", role: "super" }, unread_count: 0 },
  ];
  const clicked = [];
  core.renderThreadList(list, threads, {
    filter: "active", doneExpanded: false, selectedId: "th-1", keepId: "", held: new Set(),
    onSelect: (id) => clicked.push(id), onToggleDone() {}, now: now1,
  });
  const card1Before = list.querySelector('[data-id="th-1"]');
  const card2Before = list.querySelector('[data-id="th-2"]');
  assert.ok(card1Before && card2Before);
  assert.equal(card1Before.querySelector(".sv-card-time").textContent, "2分钟前");

  // Re-render with identical threads at a later time: DOM nodes stay identical and time updates in place.
  core.renderThreadList(list, threads, {
    filter: "active", doneExpanded: false, selectedId: "th-1", keepId: "", held: new Set(),
    onSelect: (id) => clicked.push(`second:${id}`), onToggleDone() {}, now: now2,
  });
  assertSameNode(list.querySelector('[data-id="th-1"]'), card1Before, "unchanged active card is reused");
  assertSameNode(list.querySelector('[data-id="th-2"]'), card2Before, "unchanged second active card is reused");
  assert.equal(card1Before.querySelector(".sv-card-time").textContent, "5分钟前");
  // Reused card still invokes the latest onSelect handler.
  card1Before.click();
  assert.deepEqual(clicked, ["second:th-1"]);

  // refreshListTimes updates <time> in place without rebuilding nodes.
  core.refreshListTimes(list, threads, Date.parse("2026-11-30T10:10:00Z"));
  assertSameNode(list.querySelector('[data-id="th-1"]'), card1Before);
  assert.equal(card1Before.querySelector(".sv-card-time").textContent, "10分钟前");
});

test("renderStream marks earlier history images lazy while keeping newest 3 messages eager", () => {
  const { core, document } = loadCoreWithParsingDOM();
  const ROOT = "/home/alice/super";
  core.setImageRoots([`${ROOT}/threads`]);
  const container = document.createElement("div");
  const messages = [];
  for (let i = 1; i <= 12; i += 1) {
    messages.push({
      id: `m-${String(i).padStart(3, "0")}`,
      role: "super",
      text: `第 ${i} 条 ![图${i}](${ROOT}/threads/img-${i}.png)`,
      ts: `2026-11-30T01:${String(i).padStart(2, "0")}:00Z`,
    });
  }
  core.renderStream(container, { id: "th-lazy", source: "看板", messages }, {});
  const msgs = container.querySelectorAll("article.sv-msg");
  assert.equal(msgs.length, 12);
  // First 9 messages (older than newest 3) use loading="lazy" + is-lazy placeholder.
  for (let i = 0; i < 9; i += 1) {
    const img = msgs[i].querySelector("img.sv-img-el");
    assert.equal(img.attributes.loading, "lazy", `message ${i + 1} should be lazy`);
    assert.ok(msgs[i].querySelector(".sv-img").classList.contains("is-lazy"));
  }
  // Newest 3 messages stay eager.
  for (let i = 9; i < 12; i += 1) {
    const img = msgs[i].querySelector("img.sv-img-el");
    assert.equal(img.attributes.loading, undefined, `message ${i + 1} should stay eager`);
  }
});

test("page in summary mode: Done pagination load-more, on-demand detail pagination with scroll preservation, and 304 polling", async () => {
  const ROOT = "/home/alice/super";
  const allMessages = [];
  for (let i = 1; i <= 90; i += 1) {
    allMessages.push({
      id: `m-${String(i).padStart(3, "0")}`,
      role: i % 2 === 1 ? "user" : "super",
      text: i === 10 || i === 88 ? `带图消息 ${i} ![截图](${ROOT}/threads/s-${i}.png)` : `历史消息 ${i}`,
      ts: `2026-11-30T01:${String(Math.floor(i / 60)).padStart(2, "0")}:${String(i % 60).padStart(2, "0")}Z`,
    });
  }
  const activeSummary = {
    id: "th-001", title: "活跃长会话", working: false, done: false, source: "看板",
    updated_at: "2026-11-30T02:00:00Z", read_msg_id: "m-090",
    msg_count: 90, unread_count: 0, latest_msg_id: "m-090",
    preview: { text: "历史消息 90", role: "super" },
  };
  const doneSummaries = [];
  for (let i = 1; i <= 25; i += 1) {
    doneSummaries.push({
      id: `th-d${String(i).padStart(2, "0")}`,
      title: `归档 ${i}`,
      working: false,
      done: true,
      source: "本地",
      updated_at: `2026-11-29T00:${String(30 - i).padStart(2, "0")}:00Z`,
      read_msg_id: "m-001",
      msg_count: 1,
      unread_count: 0,
      latest_msg_id: "m-001",
      preview: { text: `完结 ${i}`, role: "super" },
    });
  }

  const calls = [];
  const fetchImpl = async (url, opts = {}) => {
    calls.push({ url, inm: opts.headers?.["If-None-Match"] || "" });
    const parsed = new URL(url, ORIGIN);
    if (parsed.pathname === "/api/threads") {
      const doneLimit = Number(parsed.searchParams.get("done_limit") || 20);
      const etag = `"list-v1-${doneLimit}"`;
      if (opts.headers?.["If-None-Match"] === etag) {
        return { ok: false, status: 304, headers: { get: () => etag }, json: async () => { throw new Error("304"); } };
      }
      const slice = doneSummaries.slice(0, doneLimit);
      return {
        ok: true,
        status: 200,
        headers: { get: (k) => (k.toLowerCase() === "etag" ? etag : "application/json") },
        json: async () => ({
          summary: true,
          threads: [activeSummary, ...slice],
          counts: { working: 0, done: 25, total: 26, unread: 0 },
          done_total: 25,
          done_offset: 0,
          done_limit: doneLimit,
          done_returned: slice.length,
          done_remaining: Math.max(0, 25 - slice.length),
          has_more: slice.length < 25,
          image_roots: [`${ROOT}/threads`],
        }),
      };
    }
    if (parsed.pathname === "/api/threads/th-001") {
      const limit = Number(parsed.searchParams.get("limit") || 40);
      const before = parsed.searchParams.get("before") || "";
      const end = before ? allMessages.findIndex((m) => m.id === before) : allMessages.length;
      const start = Math.max(0, end - limit);
      const slice = allMessages.slice(start, end);
      return {
        ok: true,
        status: 200,
        headers: { get: (k) => (k.toLowerCase() === "etag" ? `"d-th001-${start}-${end}"` : "application/json") },
        json: async () => ({
          thread: { ...activeSummary, messages: slice },
          msg_total: allMessages.length,
          msg_start: start,
          msg_returned: slice.length,
          has_more: start > 0,
          remaining: start,
          next_before: start > 0 ? slice[0].id : "",
          unread_count: 0,
          first_unread_id: "",
          latest_msg_id: "m-090",
        }),
      };
    }
    return jsonResponse(404, { error: "not found" });
  };

  const app = loadSuperApp("super.js", { html: pageBodyHTML(), fetch: fetchImpl });
  await flush();
  await flush();

  // Desktop auto-selects th-001 and fetches latest 40 messages on demand.
  const msgNodes1 = app.$("detail-messages").querySelectorAll("article.sv-msg");
  assert.equal(msgNodes1.length, 40);
  assert.equal(msgNodes1[0].dataset.id, "m-051");
  assert.equal(msgNodes1[39].dataset.id, "m-090");
  const loadEarlierBtn = app.$("detail-messages").querySelector(".sv-stream-more");
  assert.ok(loadEarlierBtn, "shows 查看更早消息 button");
  assert.match(loadEarlierBtn.textContent, /查看更早消息（还有 50 条）/);

  // Keep reference to m-051 node and simulate scrolling near top before loading earlier page.
  const nodeM51 = msgNodes1[0];
  const scroller = app.$("detail-scroll");
  scroller.scrollHeight = 4000;
  scroller.scrollTop = 20;
  loadEarlierBtn.click();
  // Simulate DOM growing as 40 older messages are prepended.
  scroller.scrollHeight = 7600;
  await flush();
  await flush();

  const msgNodes2 = app.$("detail-messages").querySelectorAll("article.sv-msg");
  assert.equal(msgNodes2.length, 80);
  assert.equal(msgNodes2[0].dataset.id, "m-011");
  assertSameNode(msgNodes2[40], nodeM51, "existing newer message DOM node stays intact");
  assert.match(app.$("detail-messages").querySelector(".sv-stream-more").textContent, /还有 10 条/);

  // Poll gets 304 Not Modified cleanly without re-fetching detail.
  const callsBeforePoll = calls.length;
  await app.poll();
  assert.equal(calls.length, callsBeforePoll + 1);
  assert.equal(calls.at(-1).inm, '"list-v1-20"');

  // Switch to Done tab: shows first 20 done cards + 加载更多（还有 5 条）button.
  segOf(app, "done").click();
  assert.equal(app.$("thread-list").querySelectorAll('.sv-card[data-done="true"]').length, 20);
  const moreDoneBtn = app.$("thread-list").querySelector(".sv-load-more");
  assert.ok(moreDoneBtn);
  assert.match(moreDoneBtn.textContent, /加载更多（还有 5 条）/);

  // Click 加载更多: fetches done_limit=40 and renders all 25 done cards, button disappears.
  moreDoneBtn.click();
  await flush();
  await flush();
  assert.equal(app.$("thread-list").querySelectorAll('.sv-card[data-done="true"]').length, 25);
  assert.equal(app.$("thread-list").querySelector(".sv-load-more"), null);
});

test("thread list cards and detail header show thread ID pill without duplicate IDs or source tags", async () => {
  const board = fakeBoard([
    { id: "th-066", title: "标签替换", working: true, source: "看板", messages: [{ id: "m-001", role: "user", text: "hi", ts: "2026-12-01T01:00:00Z", delivered: true }], read_msg_id: "m-001", updated_at: "2026-12-01T01:00:00Z" },
    { id: "th-002", title: "群消息", working: false, source: "群聊 · 缺陷", messages: [], updated_at: "2026-12-01T00:50:00Z" },
    { id: "th-003", title: "无来源", working: false, source: "", messages: [], updated_at: "2026-12-01T00:40:00Z" },
  ]);
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), fetch: board.fetch });
  await flush();

  // Detail header keeps a single #detail-id pill and no #detail-source tag.
  assert.equal(app.$("detail-source"), null);
  assert.equal(app.$("detail-id").textContent, "th-066");
  assert.equal(app.$("detail-id").title, "复制 Thread ID · 来源：看板");
  const detailMeta = app.$("detail-view").querySelector(".sv-detail-meta");
  assert.equal(detailMeta.querySelectorAll(".sv-id-chip").length, 1);
  assert.equal(detailMeta.textContent.includes("看板"), false);

  // Cards render .sv-card-id with thread.id and keep source on hover title.
  const c66 = cardOf(app, "th-066");
  assert.equal(c66.querySelector(".sv-card-id").textContent, "th-066");
  assert.equal(c66.querySelector(".sv-card-id").title, "来源：看板");
  assert.equal(c66.querySelector(".sv-card-src"), null);
  assert.equal(c66.querySelector(".sv-card-meta").textContent.includes("看板"), false);

  const c02 = cardOf(app, "th-002");
  assert.equal(c02.querySelector(".sv-card-id").textContent, "th-002");
  assert.equal(c02.querySelector(".sv-card-id").title, "来源：群聊 · 缺陷");
  assert.equal(c02.querySelector(".sv-card-meta").textContent.includes("群聊"), false);

  c02.click();
  await flush();
  assert.equal(app.$("detail-id").textContent, "th-002");
  assert.equal(app.$("detail-id").title, "复制 Thread ID · 来源：群聊 · 缺陷");

  cardOf(app, "th-003").click();
  await flush();
  assert.equal(app.$("detail-id").textContent, "th-003");
  assert.equal(app.$("detail-id").title, "复制 Thread ID");

  // CSS defines monospace pill styling for .sv-card-id.
  const streamCss = fs.readFileSync(path.join(__dirname, "super-stream.css"), "utf8");
  const cardIdAt = streamCss.indexOf("\n.sv-card-id {");
  assert.ok(cardIdAt >= 0);
  const cardIdRule = streamCss.slice(cardIdAt, streamCss.indexOf("}", cardIdAt));
  assert.match(cardIdRule, /border-radius: 5px;/);
  assert.match(cardIdRule, /var\(--sv-mono\)/);
});

test("iOS top-level /_super/ tracks visualViewport top/left/width/height on .sv-shell across keyboard open, pan, delayed settle, and dismiss without fighting offsetTop", async () => {
  const board = fakeBoard();
  const app = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    bodyData: { mobileView: "list" },
    fetch: board.fetch,
    narrow: true,
    touch: true,
    standalone: true,
    innerHeight: 852,
    visualViewport: { width: 393, height: 852, offsetTop: 0, offsetLeft: 0, scale: 1 },
  });
  await flush();

  // Idle full viewport: CSS 0/0/100%/100% owns .sv-shell (inline vars unset) and keyboard is closed.
  assert.equal(app.rootProps["--sv-vh"], undefined);
  assert.equal(app.rootProps["--sv-vt"], undefined);
  assert.equal(app.rootProps["--sv-vw"], undefined);
  assert.equal(app.rootProps["--sv-vl"], undefined);
  assert.equal(app.document.body.dataset.keyboardOpen, undefined);
  assert.deepEqual(app.scrollCalls, []);

  // Case 1: iOS keyboard opens with innerHeight unchanged (852) and visualViewport shrunk to 472 (offsetTop=0).
  app.vv.height = 472.6;
  app.vv.emit("resize");
  app.flushRAF();
  assert.equal(app.rootProps["--sv-vh"], "472px", "floor avoids 1px keyboard overlap");
  assert.equal(app.rootProps["--sv-vt"], "0px");
  assert.equal(app.rootProps["--sv-vw"], "393px");
  assert.equal(app.rootProps["--sv-vl"], "0px");
  assert.equal(app.document.body.dataset.keyboardOpen, "true");
  assert.equal(app.document.body.dataset.viewportShort, undefined);

  // Case 2: Recorded iPhone/iPad behavior — iOS pans visualViewport (offsetTop=180) while shrinking innerHeight too.
  // .sv-shell follows top: 180px & height: 472px directly instead of fighting WebKit with window.scrollTo(0, 0).
  const scrollCallsBeforePan = app.scrollCalls.length;
  app.window.innerHeight = 672;
  app.vv.height = 472;
  app.vv.offsetTop = 180;
  app.vv.emit("scroll");
  app.flushRAF();
  assert.equal(app.document.body.dataset.keyboardOpen, "true");
  assert.equal(app.rootProps["--sv-vt"], "180px");
  assert.equal(app.rootProps["--sv-vh"], "472px");
  assert.equal(app.scrollCalls.length, scrollCallsBeforePan, "never fights iOS visualViewport pan with scrollTo(0,0) while offsetTop > 0");

  // Case 3: Delayed iOS keyboard animation after focusin (visualViewport settles 240ms later without a fresh resize event).
  app.$("reply-input").focus();
  app.docEmit("focusin", { target: app.$("reply-input") });
  app.vv.height = 350;
  app.vv.offsetTop = 210;
  await app.runTimers(240);
  assert.equal(app.rootProps["--sv-vt"], "210px");
  assert.equal(app.rootProps["--sv-vh"], "350px");
  assert.equal(app.document.body.dataset.viewportShort, "true", "compact chrome activates when vv.height <= 360px");

  // Case 4: Keyboard dismisses -> restores full viewport, clears all 4 vars, and resets drifted window.scrollY when offsetTop === 0.
  app.$("reply-input").blur();
  app.window.innerHeight = 852;
  app.window.scrollY = 44;
  app.vv.height = 852;
  app.vv.offsetTop = 0;
  app.docEmit("focusout", { target: app.$("reply-input") });
  await app.runTimers(240);
  assert.equal(app.document.body.dataset.keyboardOpen, undefined);
  assert.equal(app.document.body.dataset.viewportShort, undefined);
  assert.equal(app.rootProps["--sv-vh"], undefined, "no stale --sv-vh left behind after keyboard dismiss");
  assert.equal(app.rootProps["--sv-vt"], undefined);
  assert.equal(app.rootProps["--sv-vw"], undefined);
  assert.equal(app.rootProps["--sv-vl"], undefined);
  assert.deepEqual(app.scrollCalls.at(-1), [0, 0], "drifted layout scrollY resets once offsetTop returns to 0");

  // Case 5: Accessibility pinch-zoom (scale > 1.05) leaves layout untouched.
  const callsBeforeZoom = app.scrollCalls.length;
  app.vv.scale = 1.5;
  app.vv.offsetTop = 120;
  app.vv.emit("scroll");
  app.flushRAF();
  assert.equal(app.scrollCalls.length, callsBeforeZoom);
  assert.equal(app.rootProps["--sv-vt"], undefined);
});

test("mobile swipe-back: detail & compose views support smooth right-swipe return with anti-false-trigger guards", async () => {
  const swipeSeed = () => [
    {
      id: "th-001",
      title: "宽表格与代码块消息",
      source: "本地",
      messages: [
        {
          id: "m-001",
          role: "super",
          text: "```sh\necho very-long-command-line-for-horizontal-scroll\n```\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 3 |",
          ts: "2026-11-27T08:00:00Z",
        },
      ],
      read_msg_id: "m-001",
      updated_at: "2026-11-27T08:00:00Z",
    },
  ];

  const touch = (x, y) => ({ clientX: x, clientY: y });
  const setPaneWidth = (app, w = 390) => {
    Object.defineProperty(app.$("detail-pane"), "clientWidth", { value: w, configurable: true });
  };

  // 1. Over-threshold right swipe in detail view blurs focused reply box, slides out (~160ms), returns to list, and cleans up styles.
  {
    const board = fakeBoard(swipeSeed());
    const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, narrow: true, touch: true });
    await flush();
    setPaneWidth(app, 390);
    cardOf(app, "th-001").click();
    await flush();
    assert.equal(app.document.body.dataset.mobileView, "detail");

    const reply = app.$("reply-input");
    reply.focus();
    assertSameNode(app.document.activeElement, reply);

    const pane = app.$("detail-pane");
    const target = app.$("detail-messages");
    target.fire("touchstart", { touches: [touch(40, 300)] });
    const lockEv = target.fire("touchmove", { touches: [touch(60, 303)] });
    assert.equal(lockEv.defaultPrevented, true, "locks after dx > 12 && dx > |dy| * 1.5");
    assert.equal(app.document.body.dataset.swiping, "true");
    assert.equal(pane.style.transform, "translateX(20px)");

    app.advance(250);
    target.fire("touchmove", { touches: [touch(150, 305)] });
    assert.equal(pane.style.transform, "translateX(110px)");

    target.fire("touchend", { touches: [] });
    assertSameNode(app.document.activeElement, app.document.body, "focused input is blurred to dismiss mobile keyboard");
    assert.equal(pane.style.transform, "translateX(390px)");
    assert.match(pane.style.transition, /transform 160ms/);
    assert.equal(app.document.body.dataset.mobileView, "detail", "waits for slide-out animation before switching view");

    await app.runTimers(190);
    assert.equal(app.document.body.dataset.mobileView, "list");
    assert.equal(app.document.body.dataset.swipeBack, "true");
    assert.equal(app.document.body.dataset.swiping, undefined);
    assert.equal(pane.style.transform, "");
    assert.equal(pane.style.transition, "");

    // Reopening detail clears swipeBack so sv-page-in plays again.
    cardOf(app, "th-001").click();
    await flush();
    assert.equal(app.document.body.dataset.mobileView, "detail");
    assert.equal(app.document.body.dataset.swipeBack, undefined);
  }

  // 2. Quick flick (dx >= 48 && vx >= 0.45 px/ms) returns to list; same distance slowly snaps back.
  {
    const board = fakeBoard(swipeSeed());
    const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, narrow: true, touch: true });
    await flush();
    setPaneWidth(app, 390);
    cardOf(app, "th-001").click();
    await flush();

    const pane = app.$("detail-pane");
    const target = app.$("detail-messages");

    // Slow 60px drag (< 96px threshold, vx < 0.45) snaps back.
    target.fire("touchstart", { touches: [touch(30, 300)] });
    app.advance(400);
    target.fire("touchmove", { touches: [touch(90, 302)] });
    assert.equal(pane.style.transform, "translateX(60px)");
    target.fire("touchend", { touches: [] });
    assert.equal(pane.style.transform, "translateX(0)");
    await app.runTimers(210);
    assert.equal(app.document.body.dataset.mobileView, "detail");
    assert.equal(app.document.body.dataset.swipeCancelled, "true");
    assert.equal(app.document.body.dataset.swiping, undefined);
    assert.equal(pane.style.transform, "");
    assert.equal(pane.style.transition, "");

    // Fast 60px flick (60px in 50ms -> vx = 1.2 px/ms >= 0.45) returns to list.
    target.fire("touchstart", { touches: [touch(30, 300)] });
    app.advance(50);
    target.fire("touchmove", { touches: [touch(90, 302)] });
    target.fire("touchend", { touches: [] });
    assert.equal(pane.style.transform, "translateX(390px)");
    pane.fire("transitionend", { propertyName: "transform" });
    assert.equal(app.document.body.dataset.mobileView, "list");
    assert.equal(pane.style.transform, "");
  }

  // 3. Vertical scroll aborts gesture permanently for that touch and never transforms later even if drifting right.
  {
    const board = fakeBoard(swipeSeed());
    const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, narrow: true, touch: true });
    await flush();
    setPaneWidth(app, 390);
    cardOf(app, "th-001").click();
    await flush();

    const pane = app.$("detail-pane");
    const target = app.$("detail-messages");
    target.fire("touchstart", { touches: [touch(50, 300)] });
    const vEv = target.fire("touchmove", { touches: [touch(53, 314)] });
    assert.equal(vEv.defaultPrevented, false);
    const laterEv = target.fire("touchmove", { touches: [touch(220, 320)] });
    assert.equal(laterEv.defaultPrevented, false, "aborted gesture never hijacks subsequent movement");
    assert.equal(app.document.body.dataset.swiping, undefined);
    assert.equal(pane.style.transform || "", "");
    target.fire("touchend", { touches: [] });
    assert.equal(app.document.body.dataset.mobileView, "detail");
  }

  // 4. Horizontally scrollable <pre> / <table> and open image lightbox never trigger swipe-back.
  {
    const seed = swipeSeed();
    seed[0].messages[0].text += "\n\n![图](/home/alice/super/threads/uploads/shot.png)";
    const board = fakeBoard(seed);
    const origFetch = board.fetch;
    board.fetch = async (url, init) => {
      const resp = await origFetch(url, init);
      if (new URL(url, ORIGIN).pathname === "/api/threads" && (!init?.method || init.method === "GET")) {
        const body = await resp.json();
        body.image_roots = ["/home/alice/super/threads"];
        return jsonResponse(200, body);
      }
      return resp;
    };
    const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, narrow: true, touch: true });
    await flush();
    setPaneWidth(app, 390);
    cardOf(app, "th-001").click();
    await flush();

    const pane = app.$("detail-pane");
    const pre = app.$("detail-messages").querySelector("pre");
    const table = app.$("detail-messages").querySelector("table");
    assert.ok(pre && table);
    Object.defineProperty(pre, "scrollWidth", { value: 360, configurable: true });
    Object.defineProperty(table, "scrollWidth", { value: 360, configurable: true });

    for (const el of [pre, table]) {
      el.fire("touchstart", { touches: [touch(40, 260)] });
      const ev = el.fire("touchmove", { touches: [touch(200, 260)] });
      assert.equal(ev.defaultPrevented, false, `${el.tagName} keeps horizontal scroll`);
      assert.equal(pane.style.transform || "", "");
      el.fire("touchend", { touches: [] });
      assert.equal(app.document.body.dataset.mobileView, "detail");
    }

    // Open native lightbox via rendered thumbnail and verify swipe-back is suppressed.
    const thumb = app.$("detail-messages").querySelector("a.sv-img");
    assert.ok(thumb);
    thumb.click();
    const lb = app.document.body.querySelector(".sv-lb");
    assert.ok(lb);
    app.$("detail-messages").fire("touchstart", { touches: [touch(40, 260)] });
    const lbEv = app.$("detail-messages").fire("touchmove", { touches: [touch(200, 260)] });
    assert.equal(lbEv.defaultPrevented, false, "open lightbox suppresses swipe-back");
    assert.equal(pane.style.transform || "", "");
    app.$("detail-messages").fire("touchend", { touches: [] });
    lb.querySelector(".sv-lb-close").click();
    assert.equal(app.document.body.querySelector(".sv-lb"), null);

    // Non-overflowing <pre> allows swipe-back.
    Object.defineProperty(pre, "scrollWidth", { value: 100, configurable: true });
    pre.fire("touchstart", { touches: [touch(40, 260)] });
    app.advance(40);
    const shortPreEv = pre.fire("touchmove", { touches: [touch(160, 260)] });
    assert.equal(shortPreEv.defaultPrevented, true, "non-overflowing <pre> allows swipe-back");
    pre.fire("touchend", { touches: [] });
    await app.runTimers(190);
    assert.equal(app.document.body.dataset.mobileView, "list");
  }

  // 5. Multi-touch and touchcancel safely snap back without returning to list or leaking styles.
  {
    const board = fakeBoard(swipeSeed());
    const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, narrow: true, touch: true });
    await flush();
    setPaneWidth(app, 390);
    cardOf(app, "th-001").click();
    await flush();

    const pane = app.$("detail-pane");
    const target = app.$("detail-messages");

    // touchcancel after lock
    target.fire("touchstart", { touches: [touch(20, 300)] });
    target.fire("touchmove", { touches: [touch(160, 302)] });
    assert.equal(pane.style.transform, "translateX(140px)");
    target.fire("touchcancel", {});
    assert.equal(pane.style.transform, "translateX(0)");
    await app.runTimers(210);
    assert.equal(app.document.body.dataset.mobileView, "detail");
    assert.equal(app.document.body.dataset.swiping, undefined);
    assert.equal(pane.style.transform, "");

    // Multi-touch (touches.length > 1) after lock
    target.fire("touchstart", { touches: [touch(20, 300)] });
    target.fire("touchmove", { touches: [touch(160, 302)] });
    assert.equal(pane.style.transform, "translateX(140px)");
    target.fire("touchmove", { touches: [touch(165, 302), touch(220, 340)] });
    assert.equal(pane.style.transform, "translateX(0)");
    await app.runTimers(210);
    assert.equal(app.document.body.dataset.mobileView, "detail");
    assert.equal(app.document.body.dataset.swiping, undefined);
    assert.equal(pane.style.transform, "");
  }

  // 6. Desktop split-pane mode ignores touch swipe-back.
  {
    const board = fakeBoard(swipeSeed());
    const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "detail" }, fetch: board.fetch, narrow: false, touch: true });
    await flush();
    const pane = app.$("detail-pane");
    const target = app.$("detail-messages");
    target.fire("touchstart", { touches: [touch(20, 300)] });
    const ev = target.fire("touchmove", { touches: [touch(200, 302)] });
    assert.equal(ev.defaultPrevented, false);
    assert.equal(pane.style.transform || "", "");
    target.fire("touchend", { touches: [] });
    assert.equal(app.document.body.dataset.swiping, undefined);
  }

  // 7. New-thread compose view supports right-swipe return, blurs composer, and keeps draft.
  {
    const storage = memoryStorage();
    const board = fakeBoard(swipeSeed());
    const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, narrow: true, touch: true, storage });
    await flush();
    setPaneWidth(app, 390);
    app.$("new-thread-btn").click();
    assert.equal(app.document.body.dataset.mobileView, "detail");
    assert.equal(app.$("compose-view").hidden, false);

    const text = app.$("compose-host").querySelector(".sv-new-text");
    assertSameNode(app.document.activeElement, text);
    text.value = "右滑保留新建草稿";
    text.fire("input");

    // Dragging horizontally inside #reply-input, .sv-new-text, or .sv-new-title never hijacks input for swipe-back.
    const title = app.$("compose-host").querySelector(".sv-new-title");
    const pane = app.$("detail-pane");
    for (const field of [text, title]) {
      field.fire("touchstart", { touches: [touch(30, 260)] });
      app.advance(60);
      const ev = field.fire("touchmove", { touches: [touch(150, 262)] });
      assert.equal(ev.defaultPrevented, false, `${field.className} must keep native touch input`);
      assert.equal(pane.style.transform || "", "");
      assert.equal(app.document.body.dataset.swiping, undefined);
      field.fire("touchend", { touches: [] });
    }

    // Swiping on the compose scroll area outside inputs still slides back, blurs composer, and keeps draft.
    const composeScroll = app.$("compose-view").querySelector(".sv-compose-scroll");
    composeScroll.fire("touchstart", { touches: [touch(30, 260)] });
    app.advance(60);
    const ev = composeScroll.fire("touchmove", { touches: [touch(150, 262)] });
    assert.equal(ev.defaultPrevented, true);
    assert.equal(pane.style.transform, "translateX(120px)");
    composeScroll.fire("touchend", { touches: [] });
    assertSameNode(app.document.activeElement, app.document.body);
    await app.runTimers(190);
    assert.equal(app.document.body.dataset.mobileView, "list");
    assert.equal(app.$("compose-view").hidden, true);
    assert.equal(app.$("new-thread-btn").dataset.draft, "true");
    assert.equal(pane.style.transform, "");
  }

  // 8. CSS narrow-screen swipe rules exist cleanly.
  {
    const pageCss = fs.readFileSync(path.join(__dirname, "super.css"), "utf8");
    const narrow = pageCss.slice(pageCss.indexOf("@media (max-width: 820px)"));
    assert.match(narrow, /\.sv-page\[data-mobile-view="detail"\]\[data-swiping="true"\] \.sv-detail-pane \{[^}]*position: fixed;/);
    assert.match(narrow, /\.sv-page\[data-mobile-view="detail"\]\[data-swiping="true"\] \.sv-list-pane \{ display: flex;/);
  }
});

test("firstUnreadId and renderStream never fall back to window[0] when paginated first_unread_id lies in an earlier page", () => {
  const { core, document } = loadCoreWithDOM();
  const windowMsgs = [];
  for (let i = 51; i <= 90; i += 1) {
    windowMsgs.push({
      id: `m-${String(i).padStart(3, "0")}`,
      role: i % 2 === 1 ? "user" : "super",
      text: `消息 ${i}`,
      ts: `2026-11-30T01:${String(i - 50).padStart(2, "0")}:00Z`,
    });
  }
  const pagedUnread = {
    id: "th-paged",
    has_more_messages: true,
    read_msg_id: "m-005",
    unread_count: 85,
    first_unread_id: "m-006",
    latest_msg_id: "m-090",
    messages: windowMsgs,
  };
  assert.equal(core.firstUnreadId(pagedUnread), "m-006", "keeps true first_unread_id instead of window[0]");

  const container = document.createElement("div");
  core.renderStream(container, pagedUnread, { openReports: new Set(), loadReport: async () => {}, unreadFrom: core.firstUnreadId(pagedUnread) });
  assert.equal(container.querySelector(".sv-unread-line"), null, "no bogus 新消息 divider inside partial 40-message window");

  // Missing first_unread_id when read_msg_id is outside the window also avoids window[0].
  assert.equal(core.firstUnreadId({ ...pagedUnread, first_unread_id: "" }), "");
  // Once read_msg_id is inside the window, the first unread in the window is returned accurately.
  assert.equal(core.firstUnreadId({ ...pagedUnread, first_unread_id: "", read_msg_id: "m-088" }), "m-090");

  // If first_unread_id IS inside the current window, the 新消息 divider still renders at that exact message.
  const inWindow = { ...pagedUnread, read_msg_id: "m-088", first_unread_id: "m-090" };
  assert.equal(core.firstUnreadId(inWindow), "m-090");
  core.renderStream(container, inWindow, { openReports: new Set(), loadReport: async () => {}, unreadFrom: core.firstUnreadId(inWindow) });
  const keys = container.children.map((c) => c.dataset.key);
  const unreadIdx = keys.indexOf("unread");
  assert.ok(unreadIdx >= 0);
  assert.equal(keys[unreadIdx + 1], "msg:m-090");
});

test("opening any thread (with many unread messages or after mobile backToList) lands directly at bottom and keeps 新消息 line above", async () => {
  // 1. Paginated long unread thread in summary mode: lands at bottom, no bogus divider at window[0], still marks read.
  {
    const allMessages = [];
    for (let i = 1; i <= 90; i += 1) {
      allMessages.push({
        id: `m-${String(i).padStart(3, "0")}`,
        role: i === 1 ? "user" : "super",
        text: `历史进展 ${i}`,
        ts: `2026-11-30T01:${String(Math.floor(i / 60)).padStart(2, "0")}:${String(i % 60).padStart(2, "0")}Z`,
      });
    }
    const readCalls = [];
    let readMsgId = "m-005";
    const summary = () => ({
      id: "th-old",
      title: "很长的未读旧 Thread",
      working: false,
      done: false,
      source: "看板",
      updated_at: "2026-11-30T02:00:00Z",
      read_msg_id: readMsgId,
      msg_count: 90,
      unread_count: readMsgId === "m-090" ? 0 : 85,
      first_unread_id: readMsgId === "m-090" ? "" : "m-006",
      latest_msg_id: "m-090",
      preview: { text: "历史进展 90", role: "super" },
    });
    const other = {
      id: "th-other",
      title: "另一个会话",
      working: false,
      done: false,
      source: "看板",
      updated_at: "2026-11-30T02:05:00Z",
      read_msg_id: "m-001",
      msg_count: 1,
      unread_count: 0,
      latest_msg_id: "m-001",
      preview: { text: "最新", role: "super" },
    };
    let releaseRead;
    const readGate = new Promise((r) => { releaseRead = r; });
    const fetchImpl = async (url, opts = {}) => {
      const parsed = new URL(url, ORIGIN);
      if (parsed.pathname === "/api/threads") {
        return jsonResponse(200, {
          summary: true,
          threads: [other, summary()],
          counts: { working: 0, done: 0, total: 2, unread: readMsgId === "m-090" ? 0 : 1 },
          done_total: 0,
          has_more: false,
        });
      }
      if (parsed.pathname === "/api/threads/th-other") {
        return jsonResponse(200, {
          thread: { ...other, messages: [{ id: "m-001", role: "super", text: "最新", ts: "2026-11-30T02:05:00Z" }] },
          msg_total: 1, has_more: false, remaining: 0, unread_count: 0, first_unread_id: "", latest_msg_id: "m-001",
        });
      }
      if (parsed.pathname === "/api/threads/th-old") {
        const before = parsed.searchParams.get("before") || "";
        const end = before ? allMessages.findIndex((m) => m.id === before) : allMessages.length;
        const start = Math.max(0, end - 40);
        const slice = allMessages.slice(start, end);
        return jsonResponse(200, {
          thread: { ...summary(), messages: slice },
          msg_total: 90,
          msg_start: start,
          msg_returned: slice.length,
          has_more: start > 0,
          remaining: start,
          next_before: start > 0 ? slice[0].id : "",
          unread_count: readMsgId === "m-090" ? 0 : 85,
          first_unread_id: readMsgId === "m-090" ? "" : "m-006",
          latest_msg_id: "m-090",
        });
      }
      if (parsed.pathname === "/api/threads/th-old/read" && opts.method === "POST") {
        const body = JSON.parse(opts.body);
        readCalls.push(body.message_id);
        await readGate;
        readMsgId = body.message_id;
        return jsonResponse(200, {
          thread: { ...summary(), messages: allMessages },
          counts: { working: 0, done: 0, total: 2, unread: 0 },
        });
      }
      return jsonResponse(404, { error: "not found" });
    };

    const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: fetchImpl, narrow: true, touch: true });
    await flush();
    const scroller = app.$("detail-scroll");
    Object.defineProperty(scroller, "clientHeight", { value: 600, configurable: true });
    scroller.scrollHeight = 5000;

    cardOf(app, "th-old").click();
    await flush();
    app.flushRAF();

    assert.equal(app.document.body.dataset.mobileView, "detail");
    assert.equal(scroller.dataset.pinned, "true");
    assert.equal(scroller.scrollTop, 5000, "lands directly at bottom of old unread thread");
    assert.equal(app.$("detail-messages").querySelector(".sv-unread-line"), null, "no bogus divider at window[0] while paginated");
    assert.deepEqual(readCalls, ["m-090"], "still marks paginated unread thread read");

    releaseRead();
    await flush();
    app.flushRAF();
    // P0-1: /read must preserve 40-message pagination instead of wiping it with all 90 messages.
    assert.equal(app.$("detail-messages").querySelectorAll("article.sv-msg").length, 40, "/read preserves 40-message pagination");
    assert.ok(app.$("detail-messages").querySelector(".sv-stream-more"), "load-earlier button remains after /read");
    assert.equal(app.$("detail-messages").querySelector(".sv-unread-line"), null, "still no bogus divider at window[0] while paginated");
    assert.equal(scroller.scrollTop, 5000, "remains pinned at bottom");

    // Scroll up, swipe/click back to list, then re-enter the SAME cached thread -> must jump right back to bottom.
    scroller.scrollTop = 400;
    scroller.fire("scroll");
    assert.equal(scroller.dataset.pinned, "false");
    assert.equal(app.$("scroll-bottom-btn").hidden, false);

    app.$("mobile-back-btn").click();
    assert.equal(app.document.body.dataset.mobileView, "list");
    assert.equal(app.$("scroll-bottom-btn").hidden, true, "hides scroll-bottom button on backToList");

    cardOf(app, "th-old").click();
    await flush();
    app.flushRAF();
    assert.equal(app.document.body.dataset.mobileView, "detail");
    assert.equal(scroller.dataset.pinned, "true");
    assert.equal(scroller.scrollTop, 5000, "re-entering same cached thread on mobile lands directly at bottom");
    assert.equal(app.$("scroll-bottom-btn").hidden, true);
  }

  // 2. Non-paginated thread with many unread messages: 新消息 line stays in DOM above, yet opening lands at bottom.
  {
    const msgs = [{ id: "m-001", role: "user", text: "开始", ts: "2026-11-30T01:00:00Z" }];
    for (let i = 2; i <= 15; i += 1) {
      msgs.push({ id: `m-${String(i).padStart(3, "0")}`, role: "super", text: `进展 ${i}`, ts: `2026-11-30T01:${String(i).padStart(2, "0")}:00Z` });
    }
    const board = fakeBoard([
      { id: "th-a", title: "第一条", working: false, done: false, updated_at: "2026-11-30T02:00:00Z", messages: [{ id: "m-001", role: "super", text: "hi", ts: "2026-11-30T02:00:00Z" }], read_msg_id: "m-001" },
      { id: "th-b", title: "十余条未读", working: false, done: false, updated_at: "2026-11-30T01:30:00Z", messages: msgs, read_msg_id: "m-001" },
    ]);
    const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, narrow: true, touch: true });
    await flush();
    const scroller = app.$("detail-scroll");
    Object.defineProperty(scroller, "clientHeight", { value: 500, configurable: true });
    scroller.scrollHeight = 3200;

    cardOf(app, "th-b").click();
    const line = app.$("detail-messages").querySelector(".sv-unread-line");
    assert.ok(line, "新消息 divider remains in stream for scrolling up");
    // Give the divider a bounding box well above the bottom to verify revealUnread no longer pulls scrollTop up.
    line.getBoundingClientRect = () => ({ top: -1800 });
    scroller.getBoundingClientRect = () => ({ top: 0 });
    await flush();
    app.flushRAF();

    assert.equal(scroller.dataset.pinned, "true");
    assert.equal(scroller.scrollTop, 3200, "stays at bottom instead of jumping up to 新消息 line");

    // Scroll up, go back, re-enter same thread in non-summary mode -> lands back at bottom.
    scroller.scrollTop = 200;
    scroller.fire("scroll");
    assert.equal(scroller.dataset.pinned, "false");
    app.$("mobile-back-btn").click();
    cardOf(app, "th-b").click();
    await flush();
    app.flushRAF();
    assert.equal(scroller.dataset.pinned, "true");
    assert.equal(scroller.scrollTop, 3200);
  }
});

test("scroll-to-bottom floating button shows above 280px offset, smoothly restores pinned bottom on click, and auto-hides", async () => {
  const board = fakeBoard([
    { id: "th-1", title: "长对话", working: false, done: false, updated_at: "2026-11-30T02:00:00Z", messages: [{ id: "m-001", role: "super", text: "最新", ts: "2026-11-30T02:00:00Z" }], read_msg_id: "m-001" },
    { id: "th-2", title: "另一条", working: false, done: false, updated_at: "2026-11-30T01:00:00Z", messages: [{ id: "m-001", role: "super", text: "你好", ts: "2026-11-30T01:00:00Z" }], read_msg_id: "m-001" },
  ]);
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), fetch: board.fetch });
  await flush();

  const scroller = app.$("detail-scroll");
  const btn = app.$("scroll-bottom-btn");
  assert.ok(btn, "scroll-bottom-btn exists in detail view");
  assert.equal(btn.hidden, true, "hidden initially at bottom");

  Object.defineProperty(scroller, "clientHeight", { value: 600, configurable: true });
  scroller.scrollHeight = 4000;
  scroller.scrollTop = 4000;
  scroller.fire("scroll");
  assert.equal(btn.hidden, true);

  // Scroll up slightly (distFromBottom = 200 <= 280): stays hidden even though unpinned.
  scroller.scrollTop = 3200; // 4000 - 3200 - 600 = 200
  scroller.fire("scroll");
  assert.equal(scroller.dataset.pinned, "false");
  assert.equal(btn.hidden, true, "hidden within 280px of bottom");

  // Scroll up further (distFromBottom = 400 > 280): button appears.
  scroller.scrollTop = 3000; // 4000 - 3000 - 600 = 400
  scroller.fire("scroll");
  assert.equal(btn.hidden, false, "visible when distFromBottom > 280");

  // Scroll back near bottom (distFromBottom = 250 <= 280): hides automatically.
  scroller.scrollTop = 3150;
  scroller.fire("scroll");
  assert.equal(btn.hidden, true);

  // Scroll up again and click button using smooth scrollTo path.
  const scrollCalls = [];
  scroller.scrollTo = (opts) => {
    scrollCalls.push(opts);
    scroller.scrollTop = opts.top;
    scroller.fire("scroll");
  };
  scroller.scrollTop = 1000;
  scroller.fire("scroll");
  assert.equal(btn.hidden, false);

  btn.click();
  assert.deepEqual(JSON.parse(JSON.stringify(scrollCalls)), [{ top: 4000, behavior: "smooth" }]);
  assert.equal(scroller.dataset.pinned, "true", "restores pinnedToBottom on click");
  assert.equal(scroller.scrollTop, 4000);
  assert.equal(btn.hidden, true, "hides once back at bottom");

  // Switching thread or opening compose hides the button.
  scroller.scrollTop = 1000;
  scroller.fire("scroll");
  assert.equal(btn.hidden, false);
  app.$("new-thread-btn").click();
  assert.equal(btn.hidden, true, "hides when entering compose view");
  app.$("compose-back-btn").click();
  assert.equal(btn.hidden, false, "restores visibility when returning from compose while still scrolled up");

  cardOf(app, "th-2").click();
  await flush();
  assert.equal(btn.hidden, true, "hides when switching thread");
  assert.equal(scroller.dataset.pinned, "true");

  // CSS rules for .sv-detail-body and .sv .sv-scroll-bottom exist without backdrop-filter.
  const pageCss = fs.readFileSync(path.join(__dirname, "super.css"), "utf8");
  assert.match(pageCss, /\.sv-detail-body \{[^}]*position: relative;/);
  assert.match(pageCss, /\.sv \.sv-scroll-bottom \{[^}]*position: absolute;/);
  assert.doesNotMatch(pageCss, /backdrop-filter/);
});

test("page reply input: Enter and ⌘/Ctrl+Enter send, Shift+Enter inserts newline, IME never sends", async () => {
  const { isSubmitKey } = require("./super-core.js");
  assert.equal(isSubmitKey({ key: "Enter" }), true);
  assert.equal(isSubmitKey({ key: "Enter", ctrlKey: true }), true);
  assert.equal(isSubmitKey({ key: "Enter", metaKey: true }), true);
  assert.equal(isSubmitKey({ key: "Enter", shiftKey: true }), false);
  assert.equal(isSubmitKey({ key: "Enter", shiftKey: true, metaKey: true }), false);
  assert.equal(isSubmitKey({ key: "Enter", altKey: true }), false);
  assert.equal(isSubmitKey({ key: "Enter", isComposing: true }), false);
  assert.equal(isSubmitKey({ key: "Enter", keyCode: 229 }), false);
  assert.equal(isSubmitKey({ key: "Enter", defaultPrevented: true }), false);

  {
    const board = fakeBoard();
    const app = deskApp(board);
    await flush();
    cardOf(app, "th-001").click();
    await flush();

    const input = app.$("reply-input");
    const sendBtn = app.$("reply-send-btn");
    assert.equal(input.attributes.enterkeyhint, "send");
    assert.equal(sendBtn.attributes.title, "发送（Enter）");
    assertSameNode(app.$("reply-hint"), null, "no redundant shortcut hint under reply box");

    // Empty submit still displays feedback in #reply-feedback, and stream CSS collapses empty footers.
    app.$("reply-form").fire("submit");
    assert.equal(app.$("reply-feedback").textContent, "请输入回复内容，或者加张图");
    assert.equal(app.$("reply-feedback").dataset.tone, "error");

    input.value = "第一行";
    input.fire("input");
    assert.equal(input.fire("keydown", { key: "Enter", shiftKey: true }).defaultPrevented, false, "Shift+Enter keeps newline");
    assert.equal(input.fire("keydown", { key: "Enter", shiftKey: true, ctrlKey: true }).defaultPrevented, false);
    assert.equal(input.fire("keydown", { key: "Enter", altKey: true }).defaultPrevented, false);
    assert.equal(input.fire("keydown", { key: "Enter", isComposing: true }).defaultPrevented, false, "IME isComposing never sends");
    assert.equal(input.fire("keydown", { key: "Enter", keyCode: 229 }).defaultPrevented, false, "IME keyCode 229 never sends");
    assert.equal(input.fire("keydown", { key: "Enter", metaKey: true, isComposing: true }).defaultPrevented, false);
    await flush();
    assert.equal(board.replies.length, 0);

    input.value = "第一行\n第二行";
    input.fire("input");
    assert.equal(input.fire("keydown", { key: "Enter" }).defaultPrevented, true, "plain Enter sends");
    await flush();
    assert.deepEqual(board.replies, [{ id: "th-001", text: "第一行\n第二行" }]);
    assert.equal(input.value, "");

    input.value = "兼容快捷键";
    input.fire("input");
    assert.equal(input.fire("keydown", { key: "Enter", ctrlKey: true }).defaultPrevented, true);
    await flush();
    assert.deepEqual(board.replies[1], { id: "th-001", text: "兼容快捷键" });
  }

  const streamCss = fs.readFileSync(path.join(__dirname, "super-stream.css"), "utf8");
  const footRule = streamCss.slice(streamCss.indexOf("\n.sv-composer-foot {"), streamCss.indexOf("}", streamCss.indexOf("\n.sv-composer-foot {")));
  assert.doesNotMatch(footRule, /min-height|margin-top/);
  assert.match(streamCss, /\.sv-composer-foot \.sv-feedback:not\(:empty\) \{ padding-top: 5px; \}/);
  assert.doesNotMatch(streamCss, /\.sv-hint\b/);
});

test("report drawer inline editor: writable file shows Edit beside Copy, supports Tab/Shift+Tab, Cmd/Ctrl+S, anti-reentry save, and refreshes preview & cache", async () => {
  const { core, document, container, ctx: realm } = loadBoardDOM();
  const mdPath = `${ROOT}/threads/t088.d/report.md`;
  const txtPath = `${ROOT}/threads/t088.d/notes.txt`;
  let releaseSave;
  const puts = [];
  let mdContent = "# 初版\n\n第一段";
  let mdVersion = "v1";
  realm.fetch = async (url, opts = {}) => {
    if (opts.method === "PUT") {
      const body = JSON.parse(opts.body);
      puts.push(body);
      await new Promise((r) => { releaseSave = r; });
      mdContent = body.content;
      mdVersion = `v${puts.length + 1}`;
      return {
        ok: true,
        status: 200,
        json: async () => ({ ok: true, path: body.path, content: mdContent, writable: true, version: mdVersion }),
      };
    }
    const p = decodeURIComponent(url.slice(url.indexOf("?path=") + 6));
    if (p === txtPath) {
      return { ok: true, status: 200, json: async () => ({ path: txtPath, content: "plain text\n  line 2", writable: true, version: "tv1" }) };
    }
    return { ok: true, status: 200, json: async () => ({ path: mdPath, content: mdContent, writable: true, version: mdVersion }) };
  };

  const ctx = { openReports: new Set(), loadReport: core.createReportLoader(() => {}) };
  const thread = {
    id: "t088",
    messages: [
      { id: "m-1", role: "super", text: `查看 ${mdPath}`, reports: [mdPath, txtPath], ts: "2026-12-03T05:00:00Z" },
      { id: "m-2", role: "super", text: `同文件 ${mdPath}`, ts: "2026-12-03T05:01:00Z" },
    ],
  };
  core.renderStream(container, thread, ctx);

  const [m1, m2] = container.querySelectorAll(".sv-msg-super");
  const mdChip = m1.querySelector(".sv-mdref");
  mdChip.click();
  await settle();

  const drawer = m1.querySelector(".sv-report-drawer");
  const actions = drawer.querySelector(".sv-report-actions");
  const editBtn = actions.querySelector(".sv-report-edit");
  const copyBtn = actions.querySelector(".sv-copy");
  const saveBtn = actions.querySelector(".sv-report-save");
  const cancelBtn = actions.querySelector(".sv-report-cancel");
  const roTag = actions.querySelector(".sv-report-ro");
  assert.ok(editBtn && copyBtn, "edit button sits beside copy button inside .sv-report-actions");
  assert.equal(editBtn.hidden, false);
  assert.equal(copyBtn.hidden, false);
  assert.equal(roTag.hidden, true);
  assert.equal(saveBtn.hidden, true);
  assert.equal(cancelBtn.hidden, true);

  // Also open the same report in m-2 so we verify sibling drawer sync after save.
  m2.querySelector(".sv-mdref").click();
  await settle();
  const siblingDrawer = m2.querySelector(".sv-report-drawer");
  assert.match(siblingDrawer.querySelector(".sv-report-body").textContent, /初版/);

  // Enter edit mode.
  editBtn.click();
  assert.equal(drawer.dataset.editing, "true");
  assert.equal(editBtn.hidden, true);
  assert.equal(copyBtn.hidden, true);
  assert.equal(saveBtn.hidden, false);
  assert.equal(cancelBtn.hidden, false);
  assert.equal(core.isReportEditorOpen(container), true);
  assert.equal(core.hasUnsavedReportEdits(container), false);

  const editor = drawer.querySelector("textarea.sv-report-editor");
  assert.ok(editor);
  assert.equal(editor.value, "# 初版\n\n第一段");
  assert.equal(editor.focusCalls, 1);

  // Tab indents 2 spaces; Shift+Tab outdents.
  editor.value = "alpha\nbeta";
  editor.selectionStart = 0;
  editor.selectionEnd = 10;
  assert.equal(editor.fire("keydown", { key: "Tab" }).defaultPrevented, true);
  assert.equal(editor.value, "  alpha\n  beta");
  assert.equal(editor.fire("keydown", { key: "Tab", shiftKey: true }).defaultPrevented, true);
  assert.equal(editor.value, "alpha\nbeta");

  // Edit content & save with Cmd+S while verifying anti-reentry.
  editor.value = "# 新版\n\n已更新内容";
  editor.fire("input");
  assert.equal(core.hasUnsavedReportEdits(container), true);
  assert.equal(drawer.classList.contains("is-dirty"), true);
  assert.equal(saveBtn.classList.contains("is-primary"), true);

  const saveKey = editor.fire("keydown", { key: "s", metaKey: true });
  assert.equal(saveKey.defaultPrevented, true);
  assert.equal(saveKey.stopped, true);
  assert.equal(saveBtn.disabled, true, "save button disabled while saving");
  assert.equal(cancelBtn.disabled, true, "cancel button disabled while saving");
  assert.equal(editor.readOnly, true, "editor readonly while saving");

  // Repeated Save clicks, Cmd+S, Cancel, and chip collapse are ignored while saving.
  saveBtn.click();
  editor.fire("keydown", { key: "s", ctrlKey: true });
  cancelBtn.click();
  mdChip.click();
  assert.equal(puts.length, 1, "no duplicate PUT while save in flight");
  assert.equal(drawer.hidden, false, "cannot collapse drawer while save in flight");

  releaseSave();
  await settle();

  assert.deepEqual(puts, [{ path: mdPath, content: "# 新版\n\n已更新内容", version: "v1" }]);
  assert.equal(drawer.dataset.editing, undefined);
  assert.equal(core.isReportEditorOpen(container), false);
  assert.equal(editBtn.hidden, false);
  assert.equal(copyBtn.hidden, false);
  assert.equal(actions.querySelector(".sv-report-saved").hidden, false, "shows brief saved badge");
  assert.match(drawer.querySelector(".sv-report-body").innerHTML, /<h1>新版<\/h1>/);
  assert.match(siblingDrawer.querySelector(".sv-report-body").innerHTML, /<h1>新版<\/h1>/, "sibling drawer refreshed");

  // Non-markdown .txt report renders inside <pre class="sv-report-plain"> and is also editable via createReportHub.
  const hub = core.createReportHub(thread, thread.messages[0], ctx);
  const txtBtn = document.createElement("button");
  container.appendChild(txtBtn);
  hub.bind(txtBtn, txtPath, (d) => container.appendChild(d), false);
  txtBtn.click();
  await settle();
  const txtDrawer = container.querySelectorAll(".sv-report-drawer").find((d) => d.querySelector(".sv-report-path")?.textContent === txtPath);
  assert.ok(txtDrawer.querySelector("pre.sv-report-plain"));
  assert.equal(txtDrawer.querySelector(".sv-report-edit").hidden, false);
});

test("report drawer inline editor: read-only & error files hide Edit; save error preserves edits; dirty cancel/collapse guard works", async () => {
  const confirms = [];
  let confirmAnswer = false;
  const { core, container, ctx: realm } = loadBoardDOM({
    confirm: (msg) => {
      confirms.push(msg);
      return confirmAnswer;
    },
  });
  const roPath = `${ROOT}/context/readonly.md`;
  const binPath = `${ROOT}/threads/t088.d/err.md`;
  const rwPath = `${ROOT}/threads/t088.d/edit.md`;
  let getCount = 0;
  let putStatus = 403;
  let putText = "文件为只读，没有写入权限";
  realm.fetch = async (url, opts = {}) => {
    if (opts.method === "PUT") {
      return { ok: false, status: putStatus, text: async () => putText };
    }
    const p = decodeURIComponent(url.slice(url.indexOf("?path=") + 6));
    if (p === roPath) {
      return { ok: true, status: 200, json: async () => ({ path: roPath, content: "# RO", writable: false, readonly_reason: "只读，不可编辑", version: "r1" }) };
    }
    if (p === binPath) {
      return { ok: false, status: 415, text: async () => "不支持预览二进制文件" };
    }
    getCount += 1;
    return { ok: true, status: 200, json: async () => ({ path: rwPath, content: `server-v${getCount}`, writable: true, version: `v${getCount}` }) };
  };

  const ctx = { openReports: new Set(), loadReport: core.createReportLoader(() => {}) };
  core.renderStream(container, {
    id: "t088",
    messages: [{ id: "m-1", role: "super", text: `只读 ${roPath}\n\n异常 ${binPath}\n\n可写 ${rwPath}`, reports: [roPath, binPath, rwPath], ts: "2026-12-03T05:00:00Z" }],
  }, ctx);

  const [roChip, binChip, rwChip] = container.querySelectorAll(".sv-mdref");

  // Read-only file: Edit hidden, read-only badge visible with reason tooltip.
  roChip.click();
  await settle();
  const roDrawer = container.querySelectorAll(".sv-report-drawer").find((d) => d.querySelector(".sv-report-path")?.textContent === roPath);
  assert.equal(roDrawer.querySelector(".sv-report-edit").hidden, true);
  assert.equal(roDrawer.querySelector(".sv-report-ro").hidden, false);
  assert.equal(roDrawer.querySelector(".sv-report-ro").title, "只读，不可编辑");

  // Binary / error file: both Edit and read-only badge hidden.
  binChip.click();
  await settle();
  const binDrawer = container.querySelectorAll(".sv-report-drawer").find((d) => d.querySelector(".sv-report-path")?.textContent === binPath);
  assert.equal(binDrawer.querySelector(".sv-report-edit").hidden, true);
  assert.equal(binDrawer.querySelector(".sv-report-ro").hidden, true);
  assert.match(binDrawer.querySelector(".sv-report-body").textContent, /不支持预览二进制文件/);

  // Writable file: failed save keeps editor open and preserves unsaved draft.
  rwChip.click();
  await settle();
  const rwDrawer = container.querySelectorAll(".sv-report-drawer").find((d) => d.querySelector(".sv-report-path")?.textContent === rwPath);
  rwDrawer.querySelector(".sv-report-edit").click();
  const editor = rwDrawer.querySelector("textarea.sv-report-editor");
  editor.value = "unsaved local draft";
  editor.fire("input");
  rwDrawer.querySelector(".sv-report-save").click();
  await settle();
  assert.equal(rwDrawer.dataset.editing, "true", "stays in edit mode on error");
  assert.equal(editor.value, "unsaved local draft", "preserves unsaved content on error");
  assert.equal(editor.readOnly, false);
  assert.equal(rwDrawer.querySelector(".sv-report-editor-status").dataset.tone, "error");
  assert.match(rwDrawer.querySelector(".sv-report-editor-status").textContent, /文件为只读，没有写入权限/);

  // Dirty cancel / collapse guard: declining confirm keeps editor and draft open.
  confirmAnswer = false;
  rwDrawer.querySelector(".sv-report-cancel").click();
  assert.equal(confirms.length, 1);
  assert.equal(rwDrawer.dataset.editing, "true");
  assert.equal(editor.value, "unsaved local draft");

  rwChip.click();
  assert.equal(confirms.length, 2);
  assert.equal(rwDrawer.hidden, false, "declining discard keeps drawer open");
  assert.equal(rwDrawer.dataset.editing, "true");

  // 409 Conflict followed by confirmed cancel evicts cache and reloads latest server version.
  putStatus = 409;
  putText = "文件已被其他进程修改，请刷新后重试";
  rwDrawer.querySelector(".sv-report-save").click();
  await settle();
  assert.equal(editor.value, "unsaved local draft");
  confirmAnswer = true;
  rwDrawer.querySelector(".sv-report-cancel").click();
  await settle();
  assert.equal(rwDrawer.dataset.editing, undefined);
  assert.equal(getCount, 2, "reloaded fresh version after conflict cancel");
  assert.match(rwDrawer.querySelector(".sv-report-body").textContent, /server-v2/);
});

test("page: Esc cancels report editor, and dirty edit guards thread switch, 终端 navigation, & styles", async () => {
  const reportPath = `${ROOT}/threads/th-001.d/report.md`;
  const board = fakeBoard([
    { id: "th-001", title: "一", working: false, done: false, updated_at: "2026-12-03T05:00:00Z", messages: [{ id: "m-1", role: "super", text: `见 ${reportPath}`, ts: "2026-12-03T05:00:00Z" }] },
    { id: "th-002", title: "二", working: false, done: false, updated_at: "2026-12-03T04:00:00Z", messages: [{ id: "m-2", role: "super", text: "第二条", ts: "2026-12-03T04:00:00Z" }] },
  ]);
  const origFetch = board.fetch;
  board.fetch = async (url, opts) => {
    if (url.startsWith("/api/report")) {
      return jsonResponse(200, { path: reportPath, content: "# 报告原文", writable: true, version: "v1" });
    }
    return origFetch(url, opts);
  };

  let allowDiscard = false;
  const local = memoryStorage();
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, standalone: true, local });
  app.window.confirm = () => allowDiscard;
  await flush();

  app.$("detail-messages").querySelector(".sv-mdref").click();
  await flush();
  const drawer = app.$("detail-messages").querySelector(".sv-report-drawer");
  drawer.querySelector(".sv-report-edit").click();
  const editor = drawer.querySelector("textarea.sv-report-editor");
  editor.value = "# 改了一半";
  editor.fire("input");

  // Escape prompts before discarding dirty report editor.
  app.docKey("Escape");
  assert.equal(drawer.dataset.editing, "true", "declining confirm keeps editor open");

  // Switching thread while dirty prompts and stays on current thread when declined.
  cardOf(app, "th-002").click();
  await flush();
  assert.equal(app.$("detail-id").dataset.id, "th-001", "declining discard blocks thread switch");

  // Clicking 终端 while dirty also prompts and prevents navigation + preserves standalone mark when declined.
  const navEv = app.$("terminal-link").fire("click", { button: 0 });
  assert.equal(navEv.defaultPrevented, true, "declining discard blocks 终端 navigation");
  assert.ok(local.getItem("herdr-super-open"));

  // Accepting discard exits edit mode on Esc.
  allowDiscard = true;
  app.docKey("Escape");
  assert.equal(drawer.dataset.editing, undefined);

  // CSS rules check: monospace editor, 16px on coarse touch, action bar styles.
  const css = fs.readFileSync(path.join(__dirname, "super-stream.css"), "utf8");
  assert.match(css, /\.sv-report-actions \{ display: inline-flex;/);
  assert.match(css, /\.sv \.sv-report-editor \{[^}]*font: 12\.5px\/1\.6 var\(--sv-mono\);/);
  assert.match(css, /@media \(pointer: coarse\) \{\n\s*\.sv \.sv-report-btn \{[^}]*\}\n\s*\.sv \.sv-report-editor \{ font-size: 16px;/);
});

test("iOS/mobile swipe-back self-heals lost touchend/touchcancel, ignores reply-input drags, and guards multi-touch animation", async () => {
  const seed = () => [{
    id: "t092",
    title: "iOS 触摸恢复",
    working: false,
    done: false,
    updated_at: "2026-12-03T10:00:00Z",
    read_msg_id: "m-001",
    messages: [{ id: "m-001", role: "super", text: "正文", ts: "2026-12-03T10:00:00Z" }],
  }];
  const touch = (x, y) => ({ clientX: x, clientY: y });
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: fakeBoard(seed()).fetch, narrow: true, touch: true });
  await flush();
  Object.defineProperty(app.$("detail-pane"), "clientWidth", { value: 390, configurable: true });
  cardOf(app, "t092").click();
  await flush();

  const pane = app.$("detail-pane");
  const msgs = app.$("detail-messages");
  const reply = app.$("reply-input");

  // 1. Horizontal drag inside #reply-input or .sv-composer never triggers swipe-back.
  for (const target of [reply, app.$("reply-form")]) {
    target.fire("touchstart", { touches: [touch(20, 760)] });
    const ev = target.fire("touchmove", { touches: [touch(140, 760)] });
    assert.equal(ev.defaultPrevented, false);
    assert.equal(app.document.body.dataset.swiping, undefined);
    assert.equal(pane.style.transform || "", "");
    target.fire("touchend", { touches: [] });
  }

  // 2. Interrupted swipe (missing touchend/touchcancel): next tap on detail-pane self-heals immediately.
  msgs.fire("touchstart", { touches: [touch(20, 300)] });
  msgs.fire("touchmove", { touches: [touch(220, 302)] });
  assert.equal(app.document.body.dataset.swiping, "true");
  assert.equal(pane.style.transform, "translateX(200px)");
  // Lost touchend -> next normal tap heals stuck swiping/transform.
  msgs.fire("touchstart", { touches: [touch(100, 400)] });
  assert.equal(app.document.body.dataset.swiping, undefined, "next touchstart clears stuck data-swiping");
  assert.equal(pane.style.transform, "", "next touchstart clears stuck transform");
  msgs.fire("touchend", { touches: [] });

  // 3. visibilitychange / blur / pagehide each clear a stuck swipe.
  for (const trigger of [
    () => app.setHidden(true),
    () => app.setFocus(false),
    () => app.emit("pagehide", { type: "pagehide" }),
  ]) {
    if (app.document.hidden) await app.setHidden(false);
    msgs.fire("touchstart", { touches: [touch(20, 300)] });
    msgs.fire("touchmove", { touches: [touch(180, 302)] });
    assert.equal(app.document.body.dataset.swiping, "true");
    await trigger();
    assert.equal(app.document.body.dataset.swiping, undefined);
    assert.equal(pane.style.transform, "");
  }

  // 4. Multi-touch during locked swipe clears swipe state so follow-up touchmove during snap animation cannot hijack transform.
  if (app.document.hidden) await app.setHidden(false);
  msgs.fire("touchstart", { touches: [touch(20, 300)] });
  msgs.fire("touchmove", { touches: [touch(160, 302)] });
  assert.equal(pane.style.transform, "translateX(140px)");
  msgs.fire("touchstart", { touches: [touch(160, 302), touch(220, 340)] });
  assert.equal(pane.style.transform, "translateX(0)");
  const midEv = msgs.fire("touchmove", { touches: [touch(260, 302)] });
  assert.equal(midEv.defaultPrevented, false, "touchmove during snap animation is ignored");
  assert.equal(pane.style.transform, "translateX(0)");
  await app.runTimers(210);
  assert.equal(app.document.body.dataset.swiping, undefined);
  assert.equal(pane.style.transform, "");
});

test("native lightbox honors reduced motion, cleans up fade-out & mid-open re-entry with zero zombie overlays", async () => {
  // 1. Reduced motion opens synchronously into .is-open and removes synchronously on close/re-entry.
  const { core, document, window } = loadCoreWithDOM();
  window.matchMedia = (q) => ({ matches: q === "(prefers-reduced-motion: reduce)" });

  const scope = document.createElement("div");
  scope.className = "sv-media-scope";
  const link = document.createElement("a");
  link.className = "sv-img";
  link.setAttribute("href", "/api/image?path=%2Ftmp%2Fa.png");
  link.dataset.svImg = "/tmp/a.png";
  scope.appendChild(link);
  document.body.appendChild(scope);

  core.openImageViewer(link);
  const firstLb = document.body.querySelector(".sv-lb");
  assert.ok(firstLb, "native lightbox opened without any external viewer library");
  assert.equal(firstLb.classList.contains("is-open"), true, "reduced motion skips fade-in delay");
  assert.equal(document.body.querySelectorAll(".sv-lb").length, 1);

  // Re-entering while open must replace cleanly with zero orphan nodes.
  core.openImageViewer(link);
  assert.equal(document.body.querySelectorAll(".sv-lb").length, 1, "no orphaned .sv-lb node on re-entry");

  core.closeImageViewer();
  assert.equal(document.body.querySelectorAll(".sv-lb").length, 0);
  assert.equal(core.isImageViewerOpen(), false);

  // 2. Active CSS fade-out waits for transitionend and is cancelled immediately on reopen.
  let rafCb = null;
  const timers = [];
  const env2 = loadCoreWithParsingDOM({
    getComputedStyle: () => ({ transitionDuration: "0.15s" }),
    requestAnimationFrame: (cb) => { rafCb = cb; return 1; },
    cancelAnimationFrame: () => { rafCb = null; },
    setTimeout: (fn, ms) => { timers.push({ fn, ms }); return timers.length; },
    clearTimeout: () => {},
  });
  const s2 = env2.document.createElement("div");
  s2.className = "sv-media-scope";
  s2.innerHTML = renderSafeMarkdown(`![A](${ROOT}/threads/t.d/a.png)`);
  env2.document.body.appendChild(s2);
  env2.core.hydrateMedia(s2, {});
  const l2 = s2.querySelector("a.sv-img");
  l2.click();
  const lb2 = env2.document.body.querySelector(".sv-lb");
  assert.equal(lb2.classList.contains("is-open"), false, "starts at opacity 0 before rAF fade-in");
  rafCb();
  assert.equal(lb2.classList.contains("is-open"), true, "fades in on next animation frame");

  env2.core.closeImageViewer();
  assert.equal(env2.core.isImageViewerOpen(), false, "viewer reports closed immediately");
  assert.equal(env2.document.body.dataset.viewerOpen, undefined, "viewerOpen flag cleared immediately");
  assert.equal(lb2.classList.contains("is-closing"), true, "applies fade-out closing class");
  assert.equal(lb2.style.pointerEvents, "none", "closing overlay does not intercept pointer events");
  lb2.fire("transitionend");
  assert.equal(env2.document.body.querySelectorAll(".sv-lb").length, 0, "transitionend removes node completely");

  // Re-opening during fade-out immediately cancels and purges the closing overlay.
  l2.click();
  rafCb();
  env2.core.closeImageViewer();
  assert.equal(env2.document.body.querySelectorAll(".sv-lb").length, 1);
  l2.click();
  assert.equal(env2.document.body.querySelectorAll(".sv-lb").length, 1, "re-open purges closing node cleanly");
  env2.core.closeImageViewer({ immediate: true });
  assert.equal(env2.document.body.querySelectorAll(".sv-lb").length, 0);
});

test("report editor survives stream time-format updates, resize does not yank scroll, stalled PUT/reply times out, and layout CSS prevents hit-test overlap", async () => {
  // 1. renderStream preserves an active report editor across signature changes (e.g. midnight rollover).
  const timeouts = new Map();
  let nextTimeoutId = 1;
  const { core, container, ctx: realm } = loadBoardDOM({
    setTimeout: (fn, ms) => { const id = nextTimeoutId++; timeouts.set(id, { fn, ms }); return id; },
    clearTimeout: (id) => { timeouts.delete(id); },
  });
  const reportPath = `${ROOT}/threads/t092.d/report.md`;
  let rejectStalledPut;
  realm.fetch = async (url, opts = {}) => {
    if (opts.method === "PUT") {
      return new Promise((_, reject) => { rejectStalledPut = reject; });
    }
    return { ok: true, status: 200, json: async () => ({ path: reportPath, content: "# 原文", writable: true, version: "v1" }) };
  };
  const ctx = { openReports: new Set(), loadReport: core.createReportLoader(() => {}), now: Date.parse("2026-12-03T15:59:00Z") };
  const thread = { id: "t092", messages: [{ id: "m-1", role: "super", text: `见 ${reportPath}`, reports: [reportPath], ts: "2026-12-03T15:00:00Z" }] };
  core.renderStream(container, thread, ctx);
  container.querySelector(".sv-mdref").click();
  await settle();
  const drawer = container.querySelector(".sv-report-drawer");
  drawer.querySelector(".sv-report-edit").click();
  const editor = drawer.querySelector("textarea.sv-report-editor");
  editor.value = "未保存草稿";
  editor.fire("input");

  // Re-render across Beijing midnight so formatMessageTime changes entrySignature.
  core.renderStream(container, thread, { ...ctx, now: Date.parse("2026-12-04T01:00:00Z") });
  assertSameNode(container.querySelector("textarea.sv-report-editor"), editor, "active report editor survives poll/midnight rerender");
  assert.equal(editor.value, "未保存草稿");

  // Stalled PUT times out after 30s and restores editable state.
  drawer.querySelector(".sv-report-save").click();
  assert.equal(editor.readOnly, true);
  const putTimer = [...timeouts.values()].find((t) => t.ms === 30000);
  assert.ok(putTimer, "PUT request schedules 30s timeout");
  putTimer.fn();
  await settle();
  assert.equal(editor.readOnly, false, "timed-out PUT unlocks editor");
  assert.equal(drawer.querySelector(".sv-report-save").disabled, false);
  assert.equal(editor.value, "未保存草稿");
  void rejectStalledPut;

  // 2. Clicking .sv-composer-box padding focuses #reply-input, and resize while report editor is open does not yank scrollTop.
  const board = fakeBoard([{
    id: "t092",
    title: "点击与滚动",
    working: false,
    done: false,
    updated_at: "2026-12-03T10:00:00Z",
    read_msg_id: "m-1",
    messages: [{ id: "m-1", role: "super", text: `见 ${reportPath}`, ts: "2026-12-03T10:00:00Z" }],
  }]);
  const baseFetch = board.fetch;
  board.fetch = async (url, opts) => {
    if (url.startsWith("/api/report")) {
      return jsonResponse(200, { path: reportPath, content: "# 报告", writable: true, version: "v1" });
    }
    if (url.includes("/reply")) return new Promise(() => {}); // intentionally stalled
    return baseFetch(url, opts);
  };
  const app = deskApp(board);
  await flush();

  const replyBox = app.$("reply-form").querySelector(".sv-composer-box");
  app.document.activeElement = app.document.body;
  replyBox.click();
  assertSameNode(app.document.activeElement, app.$("reply-input"), "tapping composer box padding focuses #reply-input");

  // Open report editor, scroll up, trigger window resize -> scrollTop must not jump to bottom.
  app.$("detail-messages").querySelector(".sv-mdref").click();
  await flush();
  app.$("detail-messages").querySelector(".sv-report-edit").click();
  const scroller = app.$("detail-scroll");
  Object.defineProperty(scroller, "clientHeight", { value: 400, configurable: true });
  scroller.scrollHeight = 2000;
  scroller.scrollTop = 300;
  app.emit("resize", {});
  assert.equal(scroller.scrollTop, 300, "resize does not yank scroll while report editor is open");

  // Stalled reply POST times out at 30s and re-enables Send button.
  app.$("reply-input").value = "测试超时解锁";
  app.$("reply-input").fire("input");
  app.$("reply-form").fire("submit");
  assert.equal(app.$("reply-send-btn").disabled, true);
  await app.runTimers(30000);
  assert.equal(app.$("reply-send-btn").disabled, false, "timed-out reply re-enables Send button");
  assert.equal(app.$("reply-feedback").dataset.tone, "error");

  // 3. Static CSS & HTML invariants preventing iOS keyboard overlap, terminal overlay bleed-through & flex overflow overlap.
  const superCss = fs.readFileSync(path.join(__dirname, "super.css"), "utf8");
  const superHtml = fs.readFileSync(path.join(__dirname, "super.html"), "utf8");
  assert.match(superCss, /\.sv-shell \{[^}]*position: fixed;[^}]*top: var\(--sv-vt, 0px\);[^}]*height: var\(--sv-vh, 100%\);/);
  assert.match(superCss, /\.sv-workspace \{[^}]*grid-template-rows: minmax\(0, 1fr\);/);
  assert.match(superCss, /\.sv-detail-body \{[^}]*overflow: hidden;/);
  assert.match(superCss, /\.sv-composer \{[^}]*position: relative;\s*z-index: 2;/);
  assert.match(superCss, /\.sv-page\[data-keyboard-open="true"\] \.sv-composer \{ padding-bottom: 8px; \}/);
  assert.doesNotMatch(superCss, /-webkit-overflow-scrolling/, "deprecated -webkit-overflow-scrolling must stay removed");
  assert.match(superHtml, /maximum-scale=1/);
  assert.match(superHtml, /id="super-shell" class="sv-shell"/);
});

// ---------------------------------------------------------------------------
// UI A Upgrade 1: Deep + Light + System Dual Theme
// ---------------------------------------------------------------------------

test("theme helpers resolve system/light/dark, default to dark without matchMedia, cycle cleanly, and persist", () => {
  const {
    THEME_STORAGE_KEY,
    THEME_COLORS,
    normalizeThemePreference,
    resolveTheme,
    nextThemePreference,
    readThemePreference,
    writeThemePreference,
    themeMeta,
  } = require("./super-core.js");

  assert.equal(THEME_STORAGE_KEY, "herdr-super-theme");
  assert.equal(THEME_COLORS.light, "#f5f6f8");
  assert.equal(THEME_COLORS.dark, "#111419");

  assert.equal(normalizeThemePreference("light"), "light");
  assert.equal(normalizeThemePreference("dark"), "dark");
  assert.equal(normalizeThemePreference("system"), "system");
  assert.equal(normalizeThemePreference("sepia"), "system");
  assert.equal(normalizeThemePreference(null), "system");

  assert.equal(resolveTheme("light", null), "light");
  assert.equal(resolveTheme("dark", () => ({ matches: true })), "dark");
  assert.equal(resolveTheme("system", () => ({ matches: true })), "light");
  assert.equal(resolveTheme("system", () => ({ matches: false })), "dark");
  assert.equal(resolveTheme("system", null), "dark", "headless/missing matchMedia defaults to dark");

  assert.equal(nextThemePreference("system"), "light");
  assert.equal(nextThemePreference("light"), "dark");
  assert.equal(nextThemePreference("dark"), "system");

  const store = memoryStorage();
  assert.equal(readThemePreference(store), "system");
  assert.equal(writeThemePreference(store, "light"), "light");
  assert.equal(store.getItem(THEME_STORAGE_KEY), "light");
  assert.equal(readThemePreference(store), "light");
  assert.equal(writeThemePreference(store, "invalid"), "system");
  assert.equal(store.getItem(THEME_STORAGE_KEY), "system");

  assert.equal(themeMeta("system", "light").icon, "monitor");
  assert.equal(themeMeta("light", "light").icon, "sun");
  assert.equal(themeMeta("dark", "dark").icon, "moon");
});

test("page theme toggle cycles system -> light -> dark -> system, updates data-theme + theme-color, and tracks OS prefers-color-scheme", async () => {
  const local = memoryStorage();
  const app = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    fetch: fakeBoard().fetch,
    local,
    colorScheme: "light",
  });
  await flush();

  const btn = app.$("theme-toggle-btn");
  assert.ok(btn);
  // Starts in system mode following OS light scheme.
  assert.equal(app.document.documentElement.dataset.theme, "light");
  assert.equal(app.document.documentElement.dataset.themePref, "system");
  assert.equal(app.themeColorMeta.getAttribute("content"), "#f5f6f8");
  assert.equal(btn.dataset.themePref, "system");

  // OS flips to dark while preference is system -> theme follows live.
  app.setColorScheme("dark");
  assert.equal(app.document.documentElement.dataset.theme, "dark");
  assert.equal(app.themeColorMeta.getAttribute("content"), "#111419");

  // Click 1: system -> light (explicit light ignores OS dark).
  btn.click();
  assert.equal(local.getItem("herdr-super-theme"), "light");
  assert.equal(app.document.documentElement.dataset.theme, "light");
  assert.equal(app.document.documentElement.dataset.themePref, "light");
  assert.equal(app.themeColorMeta.getAttribute("content"), "#f5f6f8");

  // OS flips while explicit light -> stays light.
  app.setColorScheme("light");
  app.setColorScheme("dark");
  assert.equal(app.document.documentElement.dataset.theme, "light");

  // Click 2: light -> dark.
  btn.click();
  assert.equal(local.getItem("herdr-super-theme"), "dark");
  assert.equal(app.document.documentElement.dataset.theme, "dark");
  assert.equal(app.themeColorMeta.getAttribute("content"), "#111419");

  // Click 3: dark -> system (back to OS dark).
  btn.click();
  assert.equal(local.getItem("herdr-super-theme"), "system");
  assert.equal(app.document.documentElement.dataset.theme, "dark");

  // Reload remembers explicit preference from localStorage.
  local.setItem("herdr-super-theme", "light");
  const app2 = loadSuperApp("super.js", { html: pageBodyHTML(), fetch: fakeBoard().fetch, local, colorScheme: "dark" });
  await flush();
  assert.equal(app2.document.documentElement.dataset.theme, "light");
  assert.equal(app2.themeColorMeta.getAttribute("content"), "#f5f6f8");

  // Static audit: anti-FOUC script in <head> + Light Theme tokens & component overrides in CSS.
  const html = fs.readFileSync(path.join(__dirname, "super.html"), "utf8");
  const head = html.slice(0, html.indexOf("</head>"));
  assert.match(head, /herdr-super-theme/, "anti-FOUC inline script reads theme preference in <head>");
  assert.ok(head.indexOf("herdr-super-theme") < head.indexOf("__ASSET_CSS__"), "anti-FOUC runs before stylesheet");
  const streamCss = fs.readFileSync(path.join(__dirname, "super-stream.css"), "utf8");
  const pageCss = fs.readFileSync(path.join(__dirname, "super.css"), "utf8");
  assert.match(streamCss, /html\[data-theme="light"\] \.sv[\s\S]*--sv-bg:\s*#ffffff/);
  assert.match(streamCss, /html\[data-theme="light"\] \.sv[\s\S]*--sv-surface-1:\s*#f5f6f8/);
  assert.match(streamCss, /html\[data-theme="light"\] \.sv[\s\S]*--sv-accent:\s*#2563eb/);
  assert.match(pageCss, /html\[data-theme="light"\] \.sv-empty-card/);
  assert.doesNotMatch(pageCss, /backdrop-filter/, "still zero backdrop-filter in super.css");
});

// ---------------------------------------------------------------------------
// UI A Upgrade 2: Centered Direct-Compose New-Thread Hub in Empty State
// ---------------------------------------------------------------------------

test("extractThreadTitle and buildCreateThreadPayload handle explicit titles, markdown stripping, and auto-extraction", () => {
  const { extractThreadTitle, buildCreateThreadPayload } = require("./super-core.js");
  assert.equal(extractThreadTitle("\n\n### **排查** 内存泄漏\n第二行详情"), "排查 内存泄漏");
  assert.equal(extractThreadTitle("- [ ] 修复 `login.go` 校验"), "修复 login.go 校验");
  assert.equal(extractThreadTitle("![截图](/tmp/a.png)\n真正的问题描述"), "真正的问题描述");
  assert.equal(extractThreadTitle("a".repeat(80), 40).length, 40);
  assert.equal(extractThreadTitle("   "), "");

  assert.equal(buildCreateThreadPayload({ title: "", text: "   ", images: [] }), null);
  assert.deepEqual(
    buildCreateThreadPayload({ title: "自定义标题", text: "详细说明", images: ["/tmp/a.png"], autoTitle: true }),
    { title: "自定义标题", text: "详细说明", images: ["/tmp/a.png"] },
  );
  assert.deepEqual(
    buildCreateThreadPayload({ title: "", text: "修复构建超时\n详见日志", images: [], autoTitle: true }),
    { title: "修复构建超时", text: "修复构建超时\n详见日志" },
  );
  assert.deepEqual(
    buildCreateThreadPayload({ title: "", text: "", images: ["/tmp/a.png"], autoTitle: true }),
    { text: "", images: ["/tmp/a.png"] },
  );
});

test("empty-state direct-compose hub creates a thread on Enter and switches directly into #detail-view", async () => {
  const board = fakeBoard([]);
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch });
  await flush();

  assert.equal(app.$("detail-empty").hidden, false);
  assert.equal(app.$("detail-view").hidden, true);
  assert.equal(app.$("compose-view").hidden, true);

  const titleInput = app.$("empty-title-input");
  const bodyInput = app.$("empty-body-input");
  const sendBtn = app.$("empty-send-btn");
  assert.ok(titleInput && bodyInput && sendBtn);

  // Shift+Enter and IME Enter must not submit.
  bodyInput.value = "排查 CI 超时\n补充复现步骤";
  bodyInput.fire("input");
  assert.ok(sendBtn.classList.contains("is-ready"));
  bodyInput.fire("keydown", { key: "Enter", shiftKey: true });
  bodyInput.fire("keydown", { key: "Enter", isComposing: true });
  await flush();
  assert.equal(board.posts.length, 0);

  // Plain Enter submits with auto-extracted title and transitions directly to #detail-view.
  bodyInput.fire("keydown", { key: "Enter" });
  await flush();
  assert.deepEqual(board.posts, [{ text: "排查 CI 超时\n补充复现步骤", title: "排查 CI 超时" }]);
  assert.equal(app.$("detail-empty").hidden, true);
  assert.equal(app.$("detail-view").hidden, false);
  assert.equal(app.$("detail-id").textContent, "th-001");
  assert.equal(app.$("detail-title").textContent, "排查 CI 超时");
  assert.equal(bodyInput.value, "");
  assert.equal(titleInput.value, "");
  assert.match(app.$("detail-messages").textContent, /排查 CI 超时/);
});

// ---------------------------------------------------------------------------
// UI A Upgrade 3: Sidebar Search Box + Keyboard Shortcuts
// ---------------------------------------------------------------------------

test("filterThreadsByQuery matches title, id, cwd, source, and preview case-insensitively with multi-token AND", () => {
  const { filterThreadsByQuery } = require("./super-core.js");
  const list = [
    { id: "th-101", title: "构建管道优化", source: "本地", runtime: { cwd: "/home/dev/backend-api" }, preview: { text: "已完成编译缓存" } },
    { id: "th-102", title: "iOS Keyboard Fix", source: "群聊 · Mobile", runtime: { cwd: "/Users/dev/ios-client" }, messages: [{ role: "super", text: "VisualViewport shell updated" }] },
    { id: "th-103", title: "每日巡检", source: "定时", preview: "节点内存恢复正常" },
  ];
  assert.equal(filterThreadsByQuery(list, "").length, 3);
  assert.equal(filterThreadsByQuery(list, "   ").length, 3);
  assert.deepEqual(filterThreadsByQuery(list, "th-102").map((t) => t.id), ["th-102"]);
  assert.deepEqual(filterThreadsByQuery(list, "backend-api").map((t) => t.id), ["th-101"]);
  assert.deepEqual(filterThreadsByQuery(list, "MOBILE visualviewport").map((t) => t.id), ["th-102"]);
  assert.deepEqual(filterThreadsByQuery(list, "编译缓存").map((t) => t.id), ["th-101"]);
  assert.deepEqual(filterThreadsByQuery(list, "定时 内存").map((t) => t.id), ["th-103"]);
  assert.deepEqual(filterThreadsByQuery(list, "不存在的关键词"), []);
});

test("sidebar search box filters threads live, composes with status tabs, shows clearable empty state, and wires keyboard shortcuts", async () => {
  const reportPath = `${ROOT}/threads/th-001.d/summary.md`;
  const seed = [
    {
      id: "th-001", title: "Alpha 后端重构", working: true, source: "本地",
      runtime: { cwd: "/home/dev/alpha-svc", machine: "local", active: true },
      messages: [{ id: "m-1", role: "super", text: `report: ${reportPath}`, ts: "2026-12-01T08:00:00Z" }],
      read_msg_id: "m-1", updated_at: "2026-12-01T08:00:00Z",
    },
    {
      id: "th-002", title: "Beta 前端主题", working: false, source: "看板",
      runtime: { cwd: "/Users/dev/beta-web", machine: "mac", active: false },
      messages: [{ id: "m-1", role: "super", text: "浅色模式已调优", ts: "2026-12-01T07:00:00Z" }],
      read_msg_id: "m-1", updated_at: "2026-12-01T07:00:00Z",
    },
    {
      id: "th-003", title: "Gamma 归档任务", working: false, done: true, source: "定时",
      messages: [{ id: "m-1", role: "super", text: "巡检通过", ts: "2026-12-01T06:00:00Z" }],
      read_msg_id: "m-1", updated_at: "2026-12-01T06:00:00Z",
    },
  ];
  const board = fakeBoard(seed);
  const origFetch = board.fetch;
  board.fetch = async (url, init) => {
    if (String(url).startsWith("/api/report")) {
      return jsonResponse(200, { path: reportPath, content: "# 摘要\n\n详情内容", writable: true, version: "v1" });
    }
    return origFetch(url, init);
  };

  // Mac platform: ⌘K and ⌘1..⌘9
  const app = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    bodyData: { mobileView: "list" },
    fetch: board.fetch,
    platform: "MacIntel",
  });
  await flush();

  const search = app.$("thread-search");
  const kbd = app.$("thread-search-kbd");
  const clearBtn = app.$("thread-search-clear");
  assert.equal(kbd.textContent, "⌘K");
  assert.equal(clearBtn.hidden, true);
  assert.equal(cardOf(app, "th-001").querySelector(".sv-card-kbd").textContent, "⌘1");
  assert.equal(cardOf(app, "th-002").querySelector(".sv-card-kbd").textContent, "⌘2");

  // ⌘K focuses & selects #thread-search even when typing in #reply-input.
  app.$("reply-input").focus();
  const cmdK = app.docKey("k", { metaKey: true });
  assert.equal(cmdK.defaultPrevented, true);
  assertSameNode(app.document.activeElement, search);
  assert.equal(search.selectCalls, 1);

  // Typing filters threads live and reveals clear button.
  search.value = "beta-web";
  search.fire("input");
  assert.equal(clearBtn.hidden, false);
  assert.equal(kbd.hidden, true);
  assert.deepEqual(cardIds(app), ["th-002"]);

  // No-match empty state offers 清除搜索 button.
  search.value = "zzz-nomatch";
  search.fire("input");
  assert.deepEqual(cardIds(app), []);
  assert.match(app.$("thread-list").textContent, /没有匹配的 Thread/);
  const emptyClearBtn = app.$("thread-list").querySelector(".sv-clear-search-btn");
  assert.ok(emptyClearBtn);
  emptyClearBtn.click();
  assert.equal(search.value, "");
  assert.deepEqual(cardIds(app), ["th-001", "th-002"]);

  // ArrowDown / ArrowUp step through visible threads when search is focused and scroll card into view.
  search.focus();
  app.docKey("ArrowDown");
  assert.equal(app.$("detail-id").textContent, "th-002");
  assert.ok(cardOf(app, "th-002").scrollIntoViewCalls >= 1);
  app.docKey("ArrowUp");
  assert.equal(app.$("detail-id").textContent, "th-001");

  // ArrowDown does NOT hijack cursor inside #reply-input.
  app.$("reply-input").focus();
  const arrowInReply = app.docKey("ArrowDown");
  assert.equal(arrowInReply.defaultPrevented, false);
  assert.equal(app.$("detail-id").textContent, "th-001");

  // ⌘2 jumps to 2nd visible thread.
  const cmd2 = app.docKey("2", { metaKey: true });
  assert.equal(cmd2.defaultPrevented, true);
  assert.equal(app.$("detail-id").textContent, "th-002");

  // ⌘1 jumps back to th-001.
  app.docKey("1", { metaKey: true });
  assert.equal(app.$("detail-id").textContent, "th-001");

  // Esc priority: report editor -> report drawer -> search clear -> search blur.
  const ref = app.$("detail-messages").querySelector(".sv-mdref");
  assert.ok(ref, "inline report link renders cleanly as .sv-mdref without bottom file cards");
  assert.equal(app.$("detail-messages").querySelector(".sv-report-card"), null, "no bottom-of-bubble file card stack");
  ref.click();
  await flush();
  const drawer = app.$("detail-messages").querySelector(".sv-report-drawer");
  assert.equal(drawer.hidden, false);
  drawer.querySelector(".sv-report-edit").click();
  assert.equal(drawer.dataset.editing, "true");

  // Esc #1 closes editor back to preview (drawer remains open).
  app.docKey("Escape");
  assert.equal(drawer.dataset.editing, undefined);
  assert.equal(drawer.hidden, false);

  // Esc #2 closes open report drawer.
  app.docKey("Escape");
  assert.equal(drawer.hidden, true);

  // Esc #3 inside non-empty search clears query; Esc #4 blurs search.
  search.focus();
  search.value = "alpha";
  search.fire("input");
  app.docKey("Escape");
  assert.equal(search.value, "");
  assertSameNode(app.document.activeElement, search);
  app.docKey("Escape");
  assertSameNode(app.document.activeElement, app.document.body);

  // Non-Mac platform: Ctrl+K and Alt+1..Alt+9.
  const linuxApp = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    bodyData: { mobileView: "list" },
    fetch: board.fetch,
    platform: "Linux x86_64",
  });
  await flush();
  assert.equal(linuxApp.$("thread-search-kbd").textContent, "Ctrl K");
  assert.equal(cardOf(linuxApp, "th-001").querySelector(".sv-card-kbd").textContent, "Alt 1");
  linuxApp.docKey("k", { ctrlKey: true });
  assertSameNode(linuxApp.document.activeElement, linuxApp.$("thread-search"));
  linuxApp.docKey("2", { altKey: true });
  assert.equal(linuxApp.$("detail-id").textContent, "th-002");
});

// ---------------------------------------------------------------------------
// UI A Upgrade 4: Structured Report File Cards + Topbar De-noising + Config
// ---------------------------------------------------------------------------

test("message bubbles stay clean without bottom-of-bubble file/report card stacks", async () => {
  const { renderSafeMarkdown, setReportRoots, getReportRoots } = require("./super-core.js");
  const prevRoots = getReportRoots();
  try {
    setReportRoots([`${ROOT}/threads`, `${ROOT}/context`]);
    const r1 = `${ROOT}/threads/th-020.d/plan.md`;
    const r2 = `${ROOT}/threads/th-020.d/metrics.json`;

    // Standalone `report: ...` lines stay normal prose without injecting `.sv-report-cards` blocks.
    const mdHtml = renderSafeMarkdown(`概要\n\nreport: ${r1}\n报告: ${r2}\n\n尾注`);
    assert.doesNotMatch(mdHtml, /class="sv-report-cards"/);
    assert.doesNotMatch(mdHtml, /class="sv-report-card"/);

    const { core, document, ctx: realm } = loadBoardDOM();
    core.setReportRoots([`${ROOT}/threads`, `${ROOT}/context`]);
    realm.fetch = async () => jsonResponse(200, { path: r1, content: "# 计划\n\n第 1 步", writable: true, version: "v1" });
    const container = document.createElement("div");
    document.body.appendChild(container);
    const ctx = { openReports: new Set(), loadReport: core.createReportLoader(() => {}) };
    core.renderStream(container, {
      id: "th-020",
      messages: [{
        id: "m-1",
        role: "super",
        text: `结果如下\n\nreport: ${r1}`,
        reports: [r1, r2],
        ts: "2026-12-01T09:00:00Z",
      }],
    }, ctx);

    assert.equal(container.querySelectorAll(".sv-reports").length, 0, "no .sv-reports footer under bubble");
    assert.equal(container.querySelectorAll(".sv-report-cards").length, 0, "no .sv-report-cards block in bubble");
    assert.equal(container.querySelectorAll(".sv-report-cards-inline").length, 0, "no inline report card stack under bubble");
    assert.equal(container.querySelectorAll(".sv-report-card").length, 0, "no report file cards rendered inside bubbles");

    // Inline prose reference remains clickable if explicitly mentioned in text.
    const ref = container.querySelector(".sv-mdref");
    assert.ok(ref);
    ref.click();
    await flush();
    assert.equal(container.querySelector(".sv-report-drawer").hidden, false);
  } finally {
    setReportRoots(prevRoots);
  }
});

test("window.__SUPER_CONFIG__ controls base_path, api_base, local_machine, title, terminal_url visibility, and quiet #sync-status", async () => {
  const seenUrls = [];
  const fetchCustom = async (url, init) => {
    seenUrls.push(String(url));
    if (String(url).startsWith("/_super/api/threads")) {
      return jsonResponse(200, {
        threads: [{
          id: "th-010",
          title: "配置测试",
          working: false,
          source: "本地",
          runtime: { cwd: "/home/alice/work-repo", machine: "workstation", kind: "claude", level: "deep", active: true },
          messages: [{ id: "m-1", role: "super", text: "ok", ts: "2026-12-01T10:00:00Z" }],
          read_msg_id: "m-1",
          updated_at: "2026-12-01T10:00:00Z",
        }],
        counts: { working: 0, done: 0, total: 1, unread: 0 },
      });
    }
    return textResponse(404, "not found");
  };

  // Empty terminal_url hides #terminal-link; custom title & base_path apply everywhere.
  const app = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    fetch: fetchCustom,
    config: {
      base_path: "/_super",
      api_base: "/_super/api",
      terminal_url: "",
      local_machine: "workstation",
      title: "Acme Control",
      report_roots: ["/srv/acme/reports"],
    },
  });
  await flush();

  assert.ok(seenUrls.some((u) => u.startsWith("/_super/api/threads")), "uses configured api_base");
  assert.equal(app.$("brand-name").textContent, "Acme Control");
  assert.equal(app.document.title, "Acme Control");
  assert.equal(app.$("terminal-link").hidden, true, "empty terminal_url hides Terminal link");
  // local_machine === "workstation" formats cwd as home-relative without machine prefix.
  assert.equal(cardOf(app, "th-010").querySelector(".sv-card-dir-text").textContent, "~/work-repo");

  // Quiet #sync-status when healthy: data-state="ok" with tooltip "已实时同步…".
  assert.equal(app.$("sync-status").dataset.state, "ok");
  assert.match(app.$("sync-status").title, /^已实时同步/);

  // Non-empty terminal_url reveals #terminal-link with exact href.
  const appWithTerm = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    fetch: fetchCustom,
    config: {
      base_path: "/_super",
      api_base: "/_super/api",
      terminal_url: "/term",
      local_machine: "local",
      title: "Herdr Super",
    },
  });
  await flush();
  assert.equal(appWithTerm.$("terminal-link").hidden, false);
  assert.equal(appWithTerm.$("terminal-link").getAttribute("href"), "/term");

  // Sync error expands error state cleanly (both HTTP status & network failure).
  const failingApp = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    fetch: async () => textResponse(503, "down"),
    config: { base_path: "/_super", api_base: "/_super/api", title: "Acme Control" },
  });
  await flush();
  assert.equal(failingApp.$("sync-status").dataset.state, "error");
  assert.equal(failingApp.$("sync-text").textContent, "同步失败 (503)");

  const offlineApp = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    fetch: async () => { throw new TypeError("Failed to fetch"); },
    config: { base_path: "/_super", api_base: "/_super/api", title: "Acme Control" },
  });
  await flush();
  assert.equal(offlineApp.$("sync-status").dataset.state, "error");
  assert.equal(offlineApp.$("sync-text").textContent, "网络断开，重试中…");
});

test("super-stream.css declares all 4 JetBrains Mono @font-face rules and super.html preloads regular woff2", () => {
  const html = fs.readFileSync(path.join(__dirname, "super.html"), "utf8");
  const head = html.slice(0, html.indexOf("</head>"));
  const preload = '<link rel="preload" as="font" type="font/woff2" href="__FONT_REGULAR__" crossorigin>';
  assert.ok(head.includes(preload), "super.html preloads __FONT_REGULAR__ as font/woff2 with crossorigin");
  assert.ok(head.indexOf("herdr-super-theme") < head.indexOf("__ASSET_CSS__"), "anti-FOUC script stays before stylesheet");
  assert.ok(head.indexOf(preload) < head.indexOf("__ASSET_CSS__"), "font preload appears before stylesheet");

  const streamCss = fs.readFileSync(path.join(__dirname, "super-stream.css"), "utf8");
  const expectedFaces = [
    { file: "JetBrainsMono-Regular.woff2", weight: "400", style: "normal" },
    { file: "JetBrainsMono-Bold.woff2", weight: "700", style: "normal" },
    { file: "JetBrainsMono-Italic.woff2", weight: "400", style: "italic" },
    { file: "JetBrainsMono-BoldItalic.woff2", weight: "700", style: "italic" },
  ];
  for (const face of expectedFaces) {
    const pattern = new RegExp(
      `@font-face\\s*\\{[^}]*font-family:\\s*"JetBrains Mono";[^}]*url\\("\\./fonts/${face.file.replace(".", "\\.")}"\\)\\s*format\\("woff2"\\);[^}]*font-weight:\\s*${face.weight};[^}]*font-style:\\s*${face.style};[^}]*font-display:\\s*swap;[^}]*\\}`,
    );
    assert.match(streamCss, pattern, `missing @font-face rule for ${face.file}`);
  }
  assert.match(
    streamCss,
    /\.sv-code\[data-lang\] pre \{\s*padding-top:\s*28px;\s*\}/,
    "language-labeled code blocks reserve top padding so the corner badge never overlaps long first lines",
  );
});

test("first tab defaults to 活跃 (non-Done only), migrates stored 'all', and searches across Done with auto-load", async () => {
  const seenUrls = [];
  const activePinned = {
    id: "t001",
    title: "置顶活跃任务",
    working: false,
    done: false,
    pinned: true,
    updated_at: "2026-12-04T09:00:00Z",
    latest_msg_id: "m-1",
    read_msg_id: "m-1",
    unread_count: 0,
    preview: { text: "持续跟进", role: "super" },
  };
  const activeWork = {
    id: "t002",
    title: "实时开发任务",
    working: true,
    done: false,
    updated_at: "2026-12-04T09:05:00Z",
    latest_msg_id: "m-2",
    read_msg_id: "m-2",
    unread_count: 0,
    preview: { text: "进行中", role: "super" },
  };
  const recentDone = {
    id: "t003",
    title: "近期已完成",
    working: false,
    done: true,
    updated_at: "2026-12-03T09:00:00Z",
    latest_msg_id: "m-3",
    read_msg_id: "m-3",
    unread_count: 0,
    preview: { text: "已完成", role: "super" },
  };
  const olderDone = {
    id: "t004",
    title: "历史归档：旧部署笔记",
    working: false,
    done: true,
    updated_at: "2026-11-20T09:00:00Z",
    latest_msg_id: "m-4",
    read_msg_id: "m-4",
    unread_count: 0,
    preview: { text: "nginx 迁移记录", role: "super" },
  };

  const fetchImpl = async (url) => {
    const u = String(url);
    seenUrls.push(u);
    const parsed = new URL(u, ORIGIN);
    if (parsed.pathname === "/api/threads") {
      const doneLim = Number(parsed.searchParams.get("done_limit") || 20);
      const list = doneLim >= 500
        ? [activePinned, activeWork, recentDone, olderDone]
        : [activePinned, activeWork, recentDone];
      return jsonResponse(200, {
        summary: true,
        threads: list,
        counts: { active: 2, working: 1, done: 2, total: 4, unread: 0 },
        done_total: 2,
        done_returned: doneLim >= 500 ? 2 : 1,
        done_remaining: doneLim >= 500 ? 0 : 1,
        has_more: doneLim < 500,
      });
    }
    if (parsed.pathname.startsWith("/api/threads/")) {
      const id = parsed.pathname.split("/")[3];
      const th = [activePinned, activeWork, recentDone, olderDone].find((t) => t.id === id);
      if (th) {
        return jsonResponse(200, {
          thread: { ...th, messages: [{ id: th.latest_msg_id, role: "super", text: th.preview.text, ts: th.updated_at }] },
          msg_total: 1,
          has_more: false,
        });
      }
    }
    return textResponse(404, "not found");
  };

  // Pre-seed legacy stored filter="all" to verify smooth migration to "active".
  const app = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    fetch: fetchImpl,
    storage: {
      "herdr-super-view": JSON.stringify({ filter: "all", id: "", view: "list", savedAt: Date.now() }),
    },
  });
  await flush();

  const segBtns = app.$("filter-bar").querySelectorAll(".sv-seg-btn");
  assert.deepEqual(segBtns.map((b) => b.dataset.filter), ["active", "working", "done"]);
  assert.equal(segBtns[0].getAttribute("aria-pressed"), "true", "first tab '活跃' is selected by default");
  assert.equal(segBtns[0].querySelector(".sv-seg-label").textContent, "活跃");
  assert.equal(segBtns[0].querySelector(".sv-seg-count").textContent, "2");

  // Only non-Done threads show in 活跃; no folded Done toggle.
  assert.deepEqual(cardIds(app), ["t001", "t002"]);
  assert.equal(app.$("thread-list").querySelector(".sv-done-toggle"), null);

  // Typing a search query matching an older Done thread automatically loads done_limit=500 and surfaces it.
  const search = app.$("thread-search");
  search.value = "部署笔记";
  search.fire("input");
  await flush();
  assert.ok(seenUrls.some((u) => u.includes("done_limit=500")), "search auto-fetches remaining Done summaries");
  assert.deepEqual(cardIds(app), ["t004"]);

  // Switching to narrowed tab (进行中) while searching shows one-click button to view matches across all threads.
  segBtns[1].click();
  await flush();
  assert.deepEqual(cardIds(app), []);
  const switchBtn = app.$("thread-list").querySelector(".sv-list-empty-actions .sv-btn");
  assert.ok(switchBtn, "narrowed tab empty search offers switch button");
  assert.match(switchBtn.textContent, /在全部中查看/);
  switchBtn.click();
  await flush();
  assert.equal(segBtns[0].getAttribute("aria-pressed"), "true");
  assert.deepEqual(cardIds(app), ["t004"]);

  // Clearing search returns cleanly to only active threads.
  app.$("thread-search-clear").click();
  await flush();
  assert.deepEqual(cardIds(app), ["t001", "t002"]);
});

test("File Browser helpers format sizes, escape code lines, and explain unavailable roots", () => {
  const { core } = loadBoardDOM();
  assert.equal(core.formatFileSize(0), "0 B");
  assert.equal(core.formatFileSize(512), "512 B");
  assert.equal(core.formatFileSize(1536), "1.5 KB");
  assert.equal(core.formatFileSize(2 * 1024 * 1024 + 300 * 1024), "2.3 MB");

  const codeHtml = core.renderCodeLinesHTML("const x = \"<script>alert(1)</script>\";\nreturn x;");
  assert.match(codeHtml, /class="sv-fb-ln"[^>]*>1</);
  assert.match(codeHtml, /class="sv-fb-ln"[^>]*>2</);
  assert.match(codeHtml, /&lt;script&gt;alert\(1\)&lt;\/script&gt;/);
  assert.doesNotMatch(codeHtml, /<script>/);

  assert.equal(core.fileBrowserUnavailableText("no_cwd", { scope: "cwd" }).altScope, "artifacts");
  assert.match(core.fileBrowserUnavailableText("remote_machine", { scope: "cwd", machine: "mac" }).title, /mac/);
  assert.match(core.fileBrowserUnavailableText("not_found", { scope: "cwd", path: "/tmp/gone" }).detail, /\/tmp\/gone/);
  assert.equal(core.fileBrowserUnavailableText("no_artifacts", { scope: "artifacts" }).altScope, "cwd");
});

test("File Browser sidebar: tree expansion, scope switch, hidden toggle, code/markdown/image/binary previews, modal, mobile drawer, and 401 redirect", async () => {
  const seenUrls = [];
  let lastRedirect = "";

  const threadWithCwd = {
    id: "t100",
    title: "File Browser 测试",
    working: true,
    done: false,
    updated_at: "2026-12-04T09:10:00Z",
    runtime: { cwd: "/srv/workspace/demo", machine: "local", kind: "agy", active: true },
    messages: [{ id: "m-1", role: "super", text: "ok", ts: "2026-12-04T09:10:00Z" }],
    read_msg_id: "m-1",
  };
  const threadRemote = {
    id: "t101",
    title: "远端任务",
    working: false,
    done: false,
    updated_at: "2026-12-04T09:05:00Z",
    runtime: { cwd: "/Users/dev/app", machine: "mac", kind: "claude", active: false },
    messages: [{ id: "m-2", role: "super", text: "remote", ts: "2026-12-04T09:05:00Z" }],
    read_msg_id: "m-2",
  };

  const fetchImpl = async (url) => {
    const u = String(url);
    seenUrls.push(u);
    const parsed = new URL(u, ORIGIN);
    if (parsed.pathname === "/api/threads") {
      return jsonResponse(200, {
        threads: [threadWithCwd, threadRemote],
        counts: { active: 2, working: 1, done: 0, total: 2, unread: 0 },
      });
    }
    if (parsed.pathname === "/api/threads/t100/files") {
      const scope = parsed.searchParams.get("scope") || "cwd";
      const hasPath = parsed.searchParams.has("path");
      const rel = hasPath ? (parsed.searchParams.get("path") || "") : (scope === "cwd" ? "demo" : "");
      const roots = {
        cwd: { available: true, path: "/srv/workspace/demo", boundary_path: "/srv/workspace", default_path: "demo" },
        artifacts: { available: true, path: "/srv/super/threads/t100.d", boundary_path: "/srv/super/threads/t100.d", default_path: "" },
      };
      if (scope === "cwd" && rel === "demo") {
        return jsonResponse(200, {
          thread_id: "t100",
          scope: "cwd",
          base: "boundary",
          available: true,
          root_path: "/srv/workspace/demo",
          boundary_path: "/srv/workspace",
          current_path: "/srv/workspace/demo",
          default_path: "demo",
          path: "demo",
          parent_path: "",
          can_go_up: true,
          entries: [
            { name: ".claude", path: "demo/.claude", directory: true, kind: "dir" },
            { name: "src", path: "demo/src", directory: true, kind: "dir" },
            { name: ".env", path: "demo/.env", directory: false, kind: "code", size: 12 },
            { name: "README.md", path: "demo/README.md", directory: false, kind: "markdown", size: 64 },
            { name: "archive.bin", path: "demo/archive.bin", directory: false, kind: "binary", size: 4096 },
          ],
          truncated: true,
          total_entries: 450,
          roots,
        });
      }
      if (scope === "cwd" && rel === "") {
        return jsonResponse(200, {
          thread_id: "t100",
          scope: "cwd",
          base: "boundary",
          available: true,
          root_path: "/srv/workspace/demo",
          boundary_path: "/srv/workspace",
          current_path: "/srv/workspace",
          default_path: "demo",
          path: "",
          parent_path: "",
          can_go_up: false,
          entries: [
            { name: ".claude", path: ".claude", directory: true, kind: "dir" },
            { name: ".config", path: ".config", directory: true, kind: "dir" },
            { name: "demo", path: "demo", directory: true, kind: "dir" },
            { name: "sibling-repo", path: "sibling-repo", directory: true, kind: "dir" },
          ],
          roots,
        });
      }
      if (scope === "cwd" && rel === "demo/src") {
        return jsonResponse(200, {
          thread_id: "t100",
          scope: "cwd",
          base: "boundary",
          available: true,
          root_path: "/srv/workspace/demo",
          boundary_path: "/srv/workspace",
          current_path: "/srv/workspace/demo/src",
          default_path: "demo",
          path: "demo/src",
          parent_path: "demo",
          can_go_up: true,
          entries: [
            { name: "main.go", path: "demo/src/main.go", directory: false, kind: "code", size: 42 },
          ],
          roots,
        });
      }
      if (scope === "artifacts" && rel === "") {
        return jsonResponse(200, {
          thread_id: "t100",
          scope: "artifacts",
          base: "boundary",
          available: true,
          root_path: "/srv/super/threads/t100.d",
          boundary_path: "/srv/super/threads/t100.d",
          current_path: "/srv/super/threads/t100.d",
          default_path: "",
          path: "",
          parent_path: "",
          can_go_up: false,
          entries: [
            { name: "shot.png", path: "shot.png", directory: false, kind: "image", size: 2048 },
          ],
          roots,
        });
      }
    }
    if (parsed.pathname === "/api/threads/t100/file") {
      const scope = parsed.searchParams.get("scope") || "cwd";
      const rel = parsed.searchParams.get("path") || "";
      if (scope === "cwd" && rel === "demo/src/main.go") {
        return jsonResponse(200, {
          thread_id: "t100",
          scope,
          path: rel,
          name: "main.go",
          abs_path: "/srv/workspace/demo/src/main.go",
          kind: "code",
          lang: "go",
          size: 42,
          line_count: 2,
          content: "package main\nfunc main() {}",
        });
      }
      if (scope === "cwd" && rel === "demo/README.md") {
        return jsonResponse(200, {
          thread_id: "t100",
          scope,
          path: rel,
          name: "README.md",
          abs_path: "/srv/workspace/demo/README.md",
          base_dir: "/srv/workspace/demo",
          kind: "markdown",
          lang: "markdown",
          size: 64,
          line_count: 3,
          content: "# Demo\n\nSafe **markdown** <script>evil()</script>",
        });
      }
      if (scope === "cwd" && rel === "demo/archive.bin") {
        return jsonResponse(200, {
          thread_id: "t100",
          scope,
          path: rel,
          name: "archive.bin",
          kind: "binary",
          mime: "application/octet-stream",
          size: 4096,
          message: "二进制文件不支持文本预览",
        });
      }
      if (scope === "artifacts" && rel === "shot.png") {
        return jsonResponse(200, {
          thread_id: "t100",
          scope,
          path: rel,
          name: "shot.png",
          abs_path: "/srv/super/threads/t100.d/shot.png",
          kind: "image",
          mime: "image/png",
          size: 2048,
          raw_url: "/api/threads/t100/raw?scope=artifacts&base=boundary&path=shot.png",
        });
      }
    }
    if (parsed.pathname === "/api/threads/t101/files") {
      const scope = parsed.searchParams.get("scope") || "cwd";
      const roots = {
        cwd: { available: false, reason: "remote_machine", machine: "mac", path: "/Users/dev/app" },
        artifacts: { available: true, path: "/srv/super/threads/t101.d" },
      };
      if (scope === "cwd") {
        return jsonResponse(200, {
          thread_id: "t101",
          scope: "cwd",
          available: false,
          reason: "remote_machine",
          machine: "mac",
          root_path: "/Users/dev/app",
          entries: [],
          roots,
        });
      }
      return jsonResponse(200, {
        thread_id: "t101",
        scope: "artifacts",
        available: true,
        root_path: "/srv/super/threads/t101.d",
        entries: [],
        roots,
      });
    }
    return textResponse(404, "not found");
  };

  // Desktop viewport: toggle File Browser, expand subdir, preview code/markdown/binary/image, wide modal + Escape.
  const app = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    fetch: fetchImpl,
    narrow: false,
  });
  await flush();

  const filesBtn = app.$("detail-files-btn");
  const filesPane = app.$("files-pane");
  assert.equal(filesPane.hidden, true, "file browser starts collapsed by default");

  filesBtn.click();
  await flush();
  assert.equal(filesPane.hidden, false);
  assert.equal(filesBtn.getAttribute("aria-pressed"), "true");
  assert.equal(app.local.getItem("herdr-super-files-open"), "1");
  assert.ok(filesPane.querySelector(".sv-fb-tree-note.is-truncated"), "renders truncation notice");
  assert.equal(filesPane.querySelector(".sv-fb-hidden-btn"), null, "no .* button in File Browser toolbar");
  assert.equal(seenUrls.some((u) => u.includes("show_hidden")), false, "never requests show_hidden");
  assert.ok(filesPane.querySelector('.sv-fb-row[data-path="demo/.claude"]'), "renders dot-prefixed config directory returned by default listing");
  assert.ok(filesPane.querySelector('.sv-fb-row[data-path="demo/.env"]'), "renders dot-prefixed file returned by default listing");

  // Top `..` row appears at thread cwd as an ordinary folder row (no special parent chrome).
  const cwdParentRow = filesPane.querySelector('.sv-fb-row[data-parent-nav="true"]');
  assert.ok(cwdParentRow, ".. parent directory row renders at top of cwd listing");
  assert.equal(cwdParentRow.className, "sv-fb-row is-dir", ".. uses the same class as ordinary folders");
  assert.equal(cwdParentRow.querySelector(".sv-fb-parent-ico"), null, "no special back arrow on ..");
  assert.equal(cwdParentRow.querySelector(".sv-fb-entry-size"), null, "no special label on ..");
  assert.equal(cwdParentRow.querySelector(".sv-fb-entry-name").textContent, "..");

  // Navigate UP from cwd via `..` to safe boundary root (/srv/workspace); `..` hides at boundary and reset button appears.
  cwdParentRow.click();
  await flush();
  assert.equal(filesPane.querySelector('.sv-fb-row[data-parent-nav="true"]'), null, ".. hides at safe boundary root");
  assert.ok(filesPane.querySelector('.sv-fb-row[data-path=".claude"]'), "can browse ~/.claude at safe boundary root");
  assert.ok(filesPane.querySelector('.sv-fb-row[data-path=".config"]'), "can browse ~/.config at safe boundary root");
  assert.ok(filesPane.querySelector('.sv-fb-row[data-path="sibling-repo"]'), "can browse sibling dir within safe boundary");
  const resetBtn = filesPane.querySelector(".sv-fb-reset-btn");
  assert.ok(resetBtn, "quick reset button returns to thread cwd");
  resetBtn.click();
  await flush();

  // Navigate INTO src/ directory, preview src/main.go, then return to demo via `..`.
  filesPane.querySelector('.sv-fb-row[data-path="demo/src"]').click();
  await flush();
  assert.ok(filesPane.querySelector('.sv-fb-row[data-parent-nav="true"]'), ".. renders inside subdirectory");
  const mainGoRow = filesPane.querySelector('.sv-fb-row[data-path="demo/src/main.go"]');
  assert.ok(mainGoRow, "subdirectory file renders cleanly");
  mainGoRow.click();
  await flush();
  assert.match(filesPane.querySelector(".sv-fb-preview-stats").textContent, /GO · 2 行/);
  assert.match(filesPane.querySelector(".sv-fb-code-scroll").innerHTML, /package main/);

  // Expand wide preview modal and close with Escape.
  filesPane.querySelector(".sv-fb-expand-btn").click();
  assert.ok(app.document.querySelector(".sv-fb-modal-backdrop"), "wide modal opens");
  app.docKey("Escape");
  assert.equal(app.document.querySelector(".sv-fb-modal-backdrop"), null, "Escape closes wide modal");

  // Back to directory (still in demo/src), click `..` to return to demo, then preview README.md.
  filesPane.querySelector(".sv-fb-back-btn").click();
  filesPane.querySelector('.sv-fb-row[data-parent-nav="true"]').click();
  await flush();
  filesPane.querySelector('.sv-fb-row[data-path="demo/README.md"]').click();
  await flush();
  const mdBody = filesPane.querySelector(".sv-fb-md");
  assert.ok(mdBody, "Markdown renders in .sv-fb-md");
  assert.doesNotMatch(mdBody.innerHTML, /<script>/, "Markdown strips raw scripts");
  filesPane.querySelector(".sv-fb-mode-btn").click();
  assert.ok(filesPane.querySelector(".sv-fb-code-scroll"), "源码 toggle switches to raw code lines");

  // Back to directory -> binary safe degradation.
  filesPane.querySelector(".sv-fb-back-btn").click();
  filesPane.querySelector('.sv-fb-row[data-path="demo/archive.bin"]').click();
  await flush();
  assert.match(filesPane.querySelector(".sv-fb-empty-title").textContent, /二进制文件/);

  // Switch scope to 产出目录 -> preview image -> click opens native lightbox.
  filesPane.querySelector('.sv-fb-scope-btn[data-scope="artifacts"]').click();
  await flush();
  filesPane.querySelector('.sv-fb-row[data-path="shot.png"]').click();
  await flush();
  const imgLink = filesPane.querySelector("a.sv-fb-img-link");
  assert.ok(imgLink);
  assert.equal(imgLink.dataset.svImgSrc, "/api/threads/t100/raw?scope=artifacts&base=boundary&path=shot.png");
  imgLink.click();
  const fbLb = app.document.body.querySelector(".sv-lb");
  assert.ok(fbLb, "clicking file browser image opens native lightbox");
  assert.equal(fbLb.querySelector(".sv-lb-img").src, "/api/threads/t100/raw?scope=artifacts&base=boundary&path=shot.png");
  assert.equal(fbLb.querySelector(".sv-lb-caption").textContent, "shot.png");
  assert.equal(fbLb.querySelector(".sv-lb-counter").textContent, "1 / 1");

  // Switching to a remote-machine thread closes the open lightbox cleanly with zero zombie overlays.
  cardOf(app, "t101").click();
  await flush();
  assert.equal(app.document.body.querySelector(".sv-lb"), null, "switching threads removes lightbox overlay cleanly");
  assert.equal(app.document.body.dataset.viewerOpen, undefined, "switching threads clears viewerOpen flag");
  assert.match(filesPane.querySelector(".sv-fb-empty-title").textContent, /mac/);
  const altBtn = filesPane.querySelector(".sv-fb-empty-btn");
  assert.ok(altBtn, "offers one-click switch to available artifacts root");
  altBtn.click();
  await flush();
  assert.equal(filesPane.querySelector('.sv-fb-scope-btn[data-scope="artifacts"]').getAttribute("aria-pressed"), "true");

  // Narrow viewport drawer behavior & 401 redirect handling.
  const narrowApp = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    fetch: async (url) => {
      if (String(url).includes("/files")) return textResponse(401, "unauthorized");
      return fetchImpl(url);
    },
    narrow: true,
  });
  await flush();
  cardOf(narrowApp, "t100").click();
  await flush();
  narrowApp.$("detail-files-btn").click();
  assert.equal(narrowApp.$("files-backdrop").hidden, false, "narrow screen shows drawer backdrop");
  await flush();
  assert.deepEqual(narrowApp.window.location.assigned, ["/login"], "401 from /files triggers login redirect");
  narrowApp.docKey("Escape");
  assert.equal(narrowApp.$("files-pane").hidden, true, "Escape closes narrow-screen file drawer");
});

test("File Browser preview preserves scrollTop/scrollLeft across polling, live stream updates, modal toggling, and refresh", async () => {
  let msgSeq = 1;
  let version = 1;
  const thread = {
    id: "t100",
    title: "长文件预览防回顶测试",
    working: true,
    done: false,
    updated_at: "2026-12-06T12:00:00Z",
    runtime: { cwd: "/srv/workspace/demo", machine: "local", kind: "claude", active: true },
    messages: [{ id: "m-1", role: "super", text: "init", ts: "2026-12-06T12:00:00Z" }],
    read_msg_id: "m-1",
  };
  const filesCalls = [];
  const longLines = Array.from({ length: 120 }, (_, i) => `line ${i + 1}: const payload_${i + 1} = "long content";`).join("\n");
  const fetchImpl = async (url) => {
    const parsed = new URL(String(url), ORIGIN);
    if (parsed.pathname === "/api/threads") {
      return jsonResponse(200, {
        threads: [thread],
        counts: { active: 1, working: 1, done: 0, total: 1, unread: 0 },
      });
    }
    if (parsed.pathname === "/api/threads/t100/files") {
      filesCalls.push(parsed.pathname + parsed.search);
      return jsonResponse(200, {
        thread_id: "t100",
        scope: "cwd",
        base: "boundary",
        available: true,
        root_path: "/srv/workspace/demo",
        boundary_path: "/srv/workspace",
        current_path: "/srv/workspace/demo",
        default_path: "demo",
        path: "demo",
        parent_path: "",
        can_go_up: true,
        entries: [
          { name: "long.ts", path: "demo/long.ts", directory: false, kind: "code", size: 4096 },
          { name: "other.ts", path: "demo/other.ts", directory: false, kind: "code", size: 128 },
        ],
        roots: {
          cwd: { available: true, path: "/srv/workspace/demo", boundary_path: "/srv/workspace", default_path: "demo" },
          artifacts: { available: false },
        },
      });
    }
    if (parsed.pathname === "/api/threads/t100/file") {
      const p = parsed.searchParams.get("path");
      filesCalls.push(`${parsed.pathname}:${p}`);
      if (p === "demo/long.ts") {
        return jsonResponse(200, {
          thread_id: "t100",
          scope: "cwd",
          path: "demo/long.ts",
          name: "long.ts",
          abs_path: "/srv/workspace/demo/long.ts",
          kind: "code",
          lang: "ts",
          size: 4096,
          line_count: 120,
          content: `${longLines}\n// v${version}`,
        });
      }
      return jsonResponse(200, {
        thread_id: "t100",
        scope: "cwd",
        path: "demo/other.ts",
        name: "other.ts",
        abs_path: "/srv/workspace/demo/other.ts",
        kind: "code",
        lang: "ts",
        size: 128,
        line_count: 2,
        content: "export const ok = true;",
      });
    }
    return textResponse(404, "not found");
  };

  const app = loadSuperApp("super.js", { html: pageBodyHTML(), fetch: fetchImpl, narrow: false });
  await flush();
  app.$("detail-files-btn").click();
  await flush();

  const filesPane = app.$("files-pane");
  filesPane.querySelector('.sv-fb-row[data-path="demo/long.ts"]').click();
  await flush();

  const previewBody = filesPane.querySelector(".sv-fb-preview-body");
  const codeScroll = filesPane.querySelector(".sv-fb-code-scroll");
  assert.ok(previewBody && codeScroll);
  previewBody.scrollTop = 1480;
  codeScroll.scrollLeft = 96;

  const callsBeforePolls = filesCalls.length;
  // 1. Multiple background polls + incoming message updates for the same thread must NOT rebuild DOM or reset scrollTop.
  for (let i = 0; i < 4; i += 1) {
    msgSeq += 1;
    thread.updated_at = `2026-12-06T12:00:0${msgSeq}Z`;
    thread.messages = [...thread.messages, { id: `m-${msgSeq}`, role: "super", text: `update ${msgSeq}`, ts: thread.updated_at }];
    await app.poll();
  }
  assert.equal(filesCalls.length, callsBeforePolls, "polling same thread never re-fetches open file browser");
  assertSameNode(filesPane.querySelector(".sv-fb-preview-body"), previewBody, "preview DOM node is never recreated across polls");
  assert.equal(filesPane.querySelector(".sv-fb-preview-body").scrollTop, 1480);
  assert.equal(filesPane.querySelector(".sv-fb-code-scroll").scrollLeft, 96);

  // 2. Manual refresh preserves scroll position even across loading -> ready rebuild, while updating content.
  version = 2;
  filesPane.querySelector('.sv-fb-tools button[aria-label="刷新目录"]').click();
  await flush();
  assert.match(filesPane.querySelector(".sv-fb-code-scroll").innerHTML, /v2/);
  assert.equal(filesPane.querySelector(".sv-fb-preview-body").scrollTop, 1480);
  assert.equal(filesPane.querySelector(".sv-fb-code-scroll").scrollLeft, 96);

  // 3. Wide modal keeps its own scroll across background polls and preserves underlying pane scroll on close.
  filesPane.querySelector(".sv-fb-expand-btn").click();
  const modalBody = app.document.querySelector(".sv-fb-modal .sv-fb-preview-body");
  modalBody.scrollTop = 920;
  await app.poll();
  assertSameNode(app.document.querySelector(".sv-fb-modal .sv-fb-preview-body"), modalBody);
  assert.equal(modalBody.scrollTop, 920);
  app.docKey("Escape");
  assert.equal(filesPane.querySelector(".sv-fb-preview-body").scrollTop, 1480);

  // 4. Going back to directory and opening another file starts cleanly at scrollTop = 0.
  filesPane.querySelector(".sv-fb-back-btn").click();
  filesPane.querySelector('.sv-fb-row[data-path="demo/other.ts"]').click();
  await flush();
  assert.equal(filesPane.querySelector(".sv-fb-preview-body").scrollTop, 0);
});

test("quotaBarView & quotaBarHTML render AGY Super, Claude Super, and fresh workspace superProfile without quota files", () => {
  const now = Date.parse("2026-12-04T12:00:00Z");

  // 1. Fresh workspace: NO quota snapshots, only super_profile (AGY)
  const freshAgy = quotaBarView({
    statusline: null,
    claude: null,
    cache: null,
    super_profile: { kind: "agy", model: "gemini-2.5-pro", effort: "high" },
  }, now);
  assert.ok(freshAgy, "capsule stays visible when only super_profile is present");
  assert.equal(freshAgy.super.kind, "agy");
  assert.equal(freshAgy.super.shortModel, "gemini-2.5-pro");
  assert.equal(freshAgy.super.effort, "high");
  assert.match(freshAgy.tooltip, /Super: AGY · gemini-2\.5-pro · effort: high/);
  assert.match(freshAgy.tooltip, /点击切换 Super 或查看额度/);
  const freshAgyHtml = quotaBarHTML(freshAgy);
  assert.match(freshAgyHtml, /AGY/);
  assert.match(freshAgyHtml, /gemini-2\.5-pro/);
  assert.match(freshAgyHtml, /high/);
  assert.match(freshAgyHtml, /▾/);

  // 2. Fresh workspace: only super_profile (Claude)
  const freshClaude = quotaBarView({
    statusline: null,
    claude: null,
    cache: null,
    superProfile: { kind: "claude", model: "claude-opus-4-6", effort: "max" },
  }, now);
  assert.ok(freshClaude);
  assert.equal(freshClaude.super.kind, "claude");
  assert.equal(freshClaude.super.shortModel, "opus-4-6");
  const freshClaudeHtml = quotaBarHTML(freshClaude);
  assert.match(freshClaudeHtml, /sv-agy-head-claude">Claude</);
  assert.match(freshClaudeHtml, /opus-4-6/);
  assert.match(freshClaudeHtml, /max/);

  // 3. Claude Super with live Claude quota + stale old AGY quota: leads with Claude badge, not marked stale
  const claudeLive = quotaBarView({
    superConfig: {
      configured: { kind: "claude", model: "opus", effort: "max" },
      runtime: { alive: true, status: "idle", kind: "claude", model: "opus", effort: "max" },
    },
    claude: {
      five_hour_pct: 84,
      five_hour_reset_ms: now + 90 * 60 * 1000,
      seven_day_pct: 66,
      seven_day_reset_ms: now + 48 * 3600 * 1000,
      updated_at: "2026-12-04T11:59:00Z",
    },
    statusline: {
      slot: "slot-a",
      model: "gemini-2.5-pro",
      ctx_pct: 38,
      quota_5h_pct: 89,
      quota_week_pct: 59,
      updated_at: "2026-12-04T10:00:00Z", // stale AGY from earlier
    },
  }, now);
  assert.equal(claudeLive.stale, false, "old stale AGY snapshot does not mark active Claude Super stale");
  const claudeHtml = quotaBarHTML(claudeLive);
  assert.match(claudeHtml, /Claude.*opus.*max/);
  assert.match(claudeHtml, /CC.*84%.*66%/);
  assert.match(claudeHtml, /AGY\(slot-a\).*G.*89%.*59%/);
  assert.ok(claudeHtml.indexOf("Claude") < claudeHtml.indexOf("CC"), "Claude badge leads CC quota");
  assert.ok(claudeHtml.indexOf("CC") < claudeHtml.indexOf("AGY(slot-a)"), "CC quota precedes optional AGY quota");

  // 4. AGY Super with live AGY statusline preserves existing crisp AGY layout
  const agyLive = quotaBarView({
    superProfile: { kind: "agy", model: "gemini-2.5-pro", effort: "" },
    statusline: {
      slot: "slot-a",
      model: "gemini-2.5-pro",
      ctx_pct: 38,
      quota_5h_pct: 89,
      quota_week_pct: 59,
      updated_at: "2026-12-04T11:59:00Z",
    },
    claude: { seven_day_pct: 77, updated_at: "2026-12-04T11:59:00Z" },
  }, now);
  const agyHtml = quotaBarHTML(agyLive);
  assert.match(agyHtml, /AGY.*\(slot-a\).*ctx.*38%.*G.*89%.*59%.*CC.*--.*77%/);
});

test("computeSuperSwitchState, isCrossCli, normalizeSuperControlState & pickDraftForSuperKind enforce hard-switch rules", () => {
  assert.equal(isCrossCli("agy", "claude"), true);
  assert.equal(isCrossCli("claude", "agy"), true);
  assert.equal(isCrossCli("agy", "agy"), false);
  assert.equal(isCrossCli("claude", "claude"), false);
  assert.equal(isCrossCli("", "agy"), false);

  const activeAgy = { kind: "agy", model: "gemini-2.5-pro", effort: "" };
  const activeClaude = { kind: "claude", model: "opus", effort: "max" };

  // Same-CLI unchanged
  const unchanged = computeSuperSwitchState({ kind: "agy", model: "gemini-2.5-pro", effort: "", fresh: false }, activeAgy);
  assert.equal(unchanged.crossCli, false);
  assert.equal(unchanged.freshLocked, false);
  assert.equal(unchanged.effectiveFresh, false);
  assert.equal(unchanged.dirty, false);
  assert.equal(unchanged.valid, true);
  assert.equal(unchanged.canSubmit, false);

  // Same-CLI model change
  const sameCliModel = computeSuperSwitchState({ kind: "agy", model: "gemini-2.5-flash", effort: "", fresh: false }, activeAgy);
  assert.equal(sameCliModel.crossCli, false);
  assert.equal(sameCliModel.freshLocked, false);
  assert.equal(sameCliModel.effectiveFresh, false);
  assert.equal(sameCliModel.dirty, true);
  assert.equal(sameCliModel.canSubmit, true);
  assert.equal(sameCliModel.notice, "");
  assert.equal(sameCliModel.submitLabel, "应用并重启 Super");

  // Same-CLI explicit fresh restart
  const sameCliFresh = computeSuperSwitchState({ kind: "agy", model: "gemini-2.5-pro", effort: "", fresh: true }, activeAgy);
  assert.equal(sameCliFresh.crossCli, false);
  assert.equal(sameCliFresh.freshLocked, false);
  assert.equal(sameCliFresh.effectiveFresh, true);
  assert.equal(sameCliFresh.dirty, true);
  assert.equal(sameCliFresh.canSubmit, true);

  // Cross-CLI agy -> claude forces fresh & locks checkbox
  const agyToClaude = computeSuperSwitchState({ kind: "claude", model: "opus", effort: "max", fresh: false }, activeAgy);
  assert.equal(agyToClaude.crossCli, true);
  assert.equal(agyToClaude.freshLocked, true);
  assert.equal(agyToClaude.effectiveFresh, true);
  assert.equal(agyToClaude.dirty, true);
  assert.equal(agyToClaude.valid, true);
  assert.equal(agyToClaude.canSubmit, true);
  assert.equal(agyToClaude.notice, "切换 CLI 将以全新会话（fresh）启动 Super，原会话上下文不会跨 CLI 续接");
  assert.equal(agyToClaude.submitLabel, "切换 CLI 并新开 Super");

  // Cross-CLI claude -> agy forces fresh & locks checkbox
  const claudeToAgy = computeSuperSwitchState({ kind: "agy", model: "gemini-2.5-pro", effort: "", fresh: false }, activeClaude);
  assert.equal(claudeToAgy.crossCli, true);
  assert.equal(claudeToAgy.freshLocked, true);
  assert.equal(claudeToAgy.effectiveFresh, true);
  assert.equal(claudeToAgy.canSubmit, true);
  assert.match(claudeToAgy.notice, /全新会话（fresh）/);

  // Empty model blocks submit
  const emptyModel = computeSuperSwitchState({ kind: "claude", model: "   ", effort: "max", fresh: false }, activeAgy);
  assert.equal(emptyModel.valid, false);
  assert.equal(emptyModel.canSubmit, false);

  // Submitting or canSwitch=false blocks submit
  assert.equal(computeSuperSwitchState({ kind: "claude", model: "opus", effort: "max", fresh: false }, activeAgy, { submitting: true }).canSubmit, false);
  assert.equal(computeSuperSwitchState({ kind: "claude", model: "opus", effort: "max", fresh: false }, activeAgy, { canSwitch: false }).canSubmit, false);

  // normalizeSuperControlState + pickDraftForSuperKind
  const cfg = {
    agent_name: "super",
    configured: { kind: "agy", model: "gemini-2.5-pro", effort: "high" },
    runtime: { alive: true, status: "working", kind: "agy", model: "gemini-2.5-pro", effort: "high", pane_id: "p1", session_id: "sid-1" },
    options: {
      kinds: ["agy", "claude"],
      models_by_kind: { agy: ["gemini-2.5-pro", "gemini-2.5-flash"], claude: ["opus", "sonnet", "haiku"] },
      efforts_by_kind: { agy: ["", "low", "medium", "high", "xhigh", "max"], claude: ["", "low", "medium", "high", "xhigh", "max"] },
    },
    capabilities: { can_switch: true, switching: false },
  };
  const norm = normalizeSuperControlState(cfg);
  assert.equal(norm.loaded, true);
  assert.equal(norm.active.kind, "agy");
  assert.equal(norm.active.status, "working");
  assert.equal(norm.active.pane_id, "p1");
  assert.deepEqual(norm.draft, { kind: "agy", model: "gemini-2.5-pro", effort: "high", fresh: false });
  assert.equal(norm.switchState.canSubmit, false);

  const pickedClaude = pickDraftForSuperKind(norm, "claude");
  assert.deepEqual(pickedClaude, { kind: "claude", model: "opus", effort: "max", fresh: false });
  const pickedBack = pickDraftForSuperKind({ ...norm, draft: pickedClaude }, "agy");
  assert.deepEqual(pickedBack, { kind: "agy", model: "gemini-2.5-pro", effort: "high", fresh: false });
});

test("superSwitcherHTML renders CLI switch, model input, presets, efforts, same-CLI checkbox, and cross-CLI alert", () => {
  const cfg = {
    agent_name: "super",
    configured: { kind: "agy", model: "gemini-2.5-pro", effort: "" },
    runtime: { alive: true, status: "idle", kind: "agy", model: "gemini-2.5-pro", effort: "" },
    options: {
      kinds: ["agy", "claude"],
      models_by_kind: { agy: ["gemini-2.5-pro", "gemini-2.5-flash"], claude: ["opus", "sonnet", "haiku"] },
      efforts_by_kind: { agy: ["", "low", "medium", "high", "xhigh", "max"], claude: ["", "low", "medium", "high", "xhigh", "max"] },
    },
    capabilities: { can_switch: true, switching: false },
  };

  // Same-CLI render
  const sameState = normalizeSuperControlState(cfg, { kind: "agy", model: "gemini-2.5-flash", effort: "medium", fresh: false });
  const sameHtml = superSwitcherHTML(sameState);
  assert.match(sameHtml, /data-section="super-switch"/);
  assert.match(sameHtml, /Super 运行配置/);
  assert.match(sameHtml, /在线/);
  assert.match(sameHtml, /data-sw-kind="agy"/);
  assert.match(sameHtml, /data-sw-kind="claude"/);
  assert.match(sameHtml, /data-sw-model/);
  assert.match(sameHtml, /data-sw-preset="gemini-2\.5-flash"/);
  assert.match(sameHtml, /data-sw-effort=""[^>]*>默认</);
  assert.match(sameHtml, /data-sw-effort="medium"/);
  assert.doesNotMatch(sameHtml, /sv-sw-warn/, "no cross-CLI warning when staying on same CLI");
  assert.match(sameHtml, /<input type="checkbox" data-sw-fresh>/, "same-CLI fresh checkbox is unlocked and unchecked");
  assert.match(sameHtml, /应用并重启 Super/);

  // Cross-CLI render
  const crossState = normalizeSuperControlState(cfg, { kind: "claude", model: "opus", effort: "max", fresh: false });
  const crossHtml = superSwitcherHTML(crossState);
  assert.match(crossHtml, /sv-sw-warn" role="alert"/);
  assert.match(crossHtml, /切换 CLI 将以全新会话（fresh）启动 Super/);
  assert.match(crossHtml, /原会话上下文不会跨 CLI 续接/);
  assert.match(crossHtml, /<input type="checkbox" data-sw-fresh checked disabled>/, "cross-CLI fresh checkbox is checked and disabled");
  assert.match(crossHtml, /切换 CLI 并新开 Super/);
  assert.match(crossHtml, /data-sw-preset="opus"/);

  // Escapes unsafe model input
  const xssState = normalizeSuperControlState(cfg, { kind: "agy", model: '"><script>x()</script>', effort: "", fresh: false });
  const xssHtml = superSwitcherHTML(xssState);
  assert.doesNotMatch(xssHtml, /<script>/);
  assert.match(xssHtml, /&lt;script&gt;x\(\)&lt;\/script&gt;/);
});

test("popover DOM interaction: CLI switch, preset & typing keep focus, 3.5s quota poll preserves user draft, and submit handles success/error", async () => {
  const { core, document } = loadCoreWithParsingDOM();
  const anchor = document.createElement("button");
  document.body.appendChild(anchor);

  let currentCfg = {
    agent_name: "super",
    configured: { kind: "agy", model: "gemini-2.5-pro", effort: "" },
    runtime: { alive: true, status: "idle", kind: "agy", model: "gemini-2.5-pro", effort: "", pane_id: "p1", session_id: "s1" },
    options: {
      kinds: ["agy", "claude"],
      models_by_kind: { agy: ["gemini-2.5-pro", "gemini-2.5-flash"], claude: ["opus", "sonnet", "haiku"] },
      efforts_by_kind: { agy: ["", "low", "medium", "high", "xhigh", "max"], claude: ["", "low", "medium", "high", "xhigh", "max"] },
    },
    capabilities: { can_switch: true, switching: false },
  };
  const now = Date.parse("2026-12-04T12:00:00Z");
  let quotaBundle = {
    superConfig: currentCfg,
    statusline: { slot: "slot-a", model: "gemini-2.5-pro", ctx_pct: 32, quota_5h_pct: 90, quota_week_pct: 70, updated_at: "2026-12-04T11:59:00Z" },
    claude: { five_hour_pct: 80, seven_day_pct: 60, updated_at: "2026-12-04T11:59:00Z" },
  };

  const switchCalls = [];
  let switchHandler = async () => ({ ok: true });
  let refreshCalls = 0;

  core.renderStatusline(anchor, quotaBundle, now);
  core.bindQuotaPopover(anchor, () => quotaBundle, {
    superControl: {
      getConfig: () => currentCfg,
      loadConfig: async () => currentCfg,
      onSwitch: async (payload) => {
        switchCalls.push(payload);
        return switchHandler(payload);
      },
      onRefresh: () => { refreshCalls += 1; },
    },
  });

  // Open popover
  anchor.click();
  await flush();
  const pop = document.body.querySelector(".sv-quota-popover");
  assert.ok(pop && !pop.hidden);
  const controlHost = pop.querySelector(".sv-qp-control");
  const quotasHost = pop.querySelector(".sv-qp-quotas");
  assert.ok(controlHost && !controlHost.hidden, "renders .sv-qp-control container");
  assert.ok(quotasHost && /90%/.test(quotasHost.innerHTML), "renders .sv-qp-quotas container");
  assert.equal(controlHost.querySelector("[data-sw-submit]").disabled, true, "submit disabled when unchanged");

  // Click Claude Code tab: popover stays open, warning appears, fresh checkbox locked+checked
  controlHost.querySelector('[data-sw-kind="claude"]').click();
  assert.equal(pop.hidden, false, "clicking inside popover does not trigger outside-click close");
  assert.ok(controlHost.querySelector(".sv-sw-warn"), "cross-CLI alert renders immediately");
  const freshCb = controlHost.querySelector("[data-sw-fresh]");
  assert.equal(freshCb.checked, true);
  assert.equal(freshCb.disabled, true);
  const modelInput = controlHost.querySelector("[data-sw-model]");
  assert.equal(modelInput.value, "opus");
  assert.equal(controlHost.querySelector("[data-sw-submit]").disabled, false);

  // Clicking preset chip updates input WITHOUT replacing DOM node
  controlHost.querySelector('[data-sw-preset="sonnet"]').click();
  assertSameNode(controlHost.querySelector("[data-sw-model]"), modelInput, "preset click keeps input node intact");
  assert.equal(modelInput.value, "sonnet");
  assert.equal(controlHost.querySelector('[data-sw-preset="sonnet"]').classList.contains("is-active"), true);

  // Typing custom model updates live WITHOUT replacing DOM node or losing focus
  modelInput.focus();
  modelInput.value = "claude-sonnet-4-5";
  modelInput.fire("input");
  assertSameNode(controlHost.querySelector("[data-sw-model]"), modelInput, "input event never replaces DOM node");
  assertSameNode(document.activeElement, modelInput, "input keeps focus while typing");
  assert.equal(controlHost.querySelector('[data-sw-preset="sonnet"]').classList.contains("is-active"), false);
  assert.equal(controlHost.querySelector("[data-sw-submit]").disabled, false);

  // Background 3.5s quota polling updates .sv-qp-quotas WITHOUT touching .sv-qp-control draft!
  quotaBundle = {
    ...quotaBundle,
    statusline: { ...quotaBundle.statusline, ctx_pct: 49, quota_5h_pct: 77 },
  };
  core.renderStatusline(anchor, quotaBundle, now);
  assert.match(quotasHost.innerHTML, /49%/, "quotas container refreshes live on poll");
  assert.match(quotasHost.innerHTML, /77%/);
  assertSameNode(controlHost.querySelector("[data-sw-model]"), modelInput, "poll does NOT clobber .sv-qp-control");
  assert.equal(modelInput.value, "claude-sonnet-4-5", "user draft survives background polling");

  // Error submit preserves user draft and displays red error feedback
  switchHandler = async () => ({ ok: false, error: "正在切换 Super，请稍候" });
  controlHost.querySelector("[data-sw-submit]").click();
  await flush();
  assert.deepEqual({ ...switchCalls.at(-1) }, { kind: "claude", model: "claude-sonnet-4-5", effort: "max", fresh: true });
  assert.equal(controlHost.querySelector("[data-sw-model]").value, "claude-sonnet-4-5", "draft preserved on error");
  assert.equal(controlHost.querySelector("[data-sw-feedback]").dataset.tone, "error");
  assert.match(controlHost.querySelector("[data-sw-feedback]").textContent, /正在切换 Super/);
  assert.equal(controlHost.querySelector("[data-sw-submit]").disabled, false, "submit re-enabled on error");

  // Click effort pill updates effort in place
  controlHost.querySelector('[data-sw-effort="high"]').click();
  assert.equal(controlHost.querySelector('[data-sw-effort="high"]').classList.contains("is-active"), true);
  assert.equal(controlHost.querySelector('[data-sw-effort="high"]').getAttribute("aria-checked"), "true");

  // Successful submit shows spinner while pending, then updates active state + green feedback + refreshes
  let resolveSwitch;
  switchHandler = () => new Promise((r) => { resolveSwitch = r; });
  controlHost.querySelector("[data-sw-submit]").click();
  assert.deepEqual({ ...switchCalls.at(-1) }, { kind: "claude", model: "claude-sonnet-4-5", effort: "high", fresh: true });
  assert.equal(controlHost.querySelector("[data-sw-submit]").disabled, true, "disabled while submitting");
  assert.ok(controlHost.querySelector(".sv-sw-spinner"), "shows spinner while submitting");

  const nextCfg = {
    ...currentCfg,
    configured: { kind: "claude", model: "claude-sonnet-4-5", effort: "high" },
    runtime: { alive: true, status: "idle", kind: "claude", model: "claude-sonnet-4-5", effort: "high", pane_id: "p2", session_id: "s2" },
  };
  currentCfg = nextCfg;
  resolveSwitch({
    ok: true,
    forced_fresh: true,
    fresh: true,
    resumed: false,
    current: nextCfg.runtime,
    message: "已切换到 Claude Code (claude-sonnet-4-5)",
    config: nextCfg,
  });
  await flush();
  assert.equal(refreshCalls, 1, "triggers onRefresh after switch");
  assert.equal(controlHost.querySelector("[data-sw-feedback]").dataset.tone, "ok");
  assert.match(controlHost.querySelector("[data-sw-feedback]").textContent, /已切换到 Claude Code/);
  assert.equal(controlHost.querySelector(".sv-sw-warn"), null, "cross-CLI alert clears once switched to active CLI");
  assert.equal(controlHost.querySelector("[data-sw-submit]").disabled, true, "submit disabled once draft matches new active state");

  // Same-CLI fresh checkbox change enables submit without clobbering input
  const sameFreshCb = controlHost.querySelector("[data-sw-fresh]");
  assert.equal(sameFreshCb.disabled, false, "same-CLI fresh checkbox is unlocked");
  assert.equal(sameFreshCb.checked, false);
  sameFreshCb.checked = true;
  sameFreshCb.fire("change");
  assert.equal(controlHost.querySelector("[data-sw-submit]").disabled, false, "checking fresh enables submit");

  // Delayed loadConfig refresh does NOT clobber user's unsaved edits when reopening popover
  let resolveDelayedCfg;
  core.closeQuotaPopover(false);
  core.bindQuotaPopover(anchor, () => quotaBundle, {
    superControl: {
      getConfig: () => currentCfg,
      loadConfig: () => new Promise((r) => { resolveDelayedCfg = r; }),
      onSwitch: async (payload) => { switchCalls.push(payload); return { ok: true, config: currentCfg }; },
      onRefresh: () => {},
    },
  });
  anchor.click();
  const editInput = pop.querySelector("[data-sw-model]");
  editInput.focus();
  editInput.value = "haiku";
  editInput.fire("input");
  resolveDelayedCfg({
    ...currentCfg,
    runtime: { ...currentCfg.runtime, status: "working" },
  });
  await flush();
  assert.equal(pop.querySelector("[data-sw-model]").value, "haiku", "delayed loadConfig preserves unsaved user draft");
  assertSameNode(pop.querySelector("[data-sw-model]"), editInput, "delayed loadConfig keeps focused input node intact");
  assert.match(pop.querySelector(".sv-sw-status").textContent, /忙碌/, "delayed loadConfig still updates live status pill");
});

test("page: super.js integrates GET /api/super/config, POST /api/super/switch, super_profile capsule, 409 & 401 handling", async () => {
  const html = fs.readFileSync(path.join(__dirname, "super.html"), "utf8");
  assert.match(html, /id="super-statusline"[^>]*aria-label="Super 运行配置与额度详情"/);
  const streamCss = fs.readFileSync(path.join(__dirname, "super-stream.css"), "utf8");
  assert.match(streamCss, /\.sv-sw-warn/);
  assert.match(streamCss, /html\[data-theme="light"\] \.sv-sw-warn/);
  assert.match(streamCss, /@media \(max-width: 560px\)/);

  let serverCfg = {
    agent_name: "super",
    configured: { kind: "agy", model: "gemini-2.5-pro", effort: "" },
    runtime: { alive: true, status: "idle", kind: "agy", model: "gemini-2.5-pro", effort: "", pane_id: "pane-1", session_id: "sid-1" },
    options: {
      kinds: ["agy", "claude"],
      models_by_kind: { agy: ["gemini-2.5-pro", "gemini-2.5-flash"], claude: ["opus", "sonnet", "haiku"] },
      efforts_by_kind: { agy: ["", "low", "medium", "high", "xhigh", "max"], claude: ["", "low", "medium", "high", "xhigh", "max"] },
    },
    capabilities: { can_switch: true, switching: false },
  };
  let serverProfile = { kind: "agy", model: "gemini-2.5-pro", effort: "" };
  const switchReqs = [];
  let switchMode = "ok";

  const board = fakeBoard();
  const origFetch = board.fetch;
  board.fetch = async (url, init = {}) => {
    const u = String(url);
    if (u === "/api/super/config" && (!init.method || init.method === "GET")) {
      assert.equal(init.credentials, "same-origin");
      assert.equal(init.cache, "no-store");
      return jsonResponse(200, serverCfg);
    }
    if (u === "/api/super/switch" && init.method === "POST") {
      assert.equal(init.credentials, "same-origin");
      assert.equal(init.headers["Content-Type"], "application/json");
      const body = JSON.parse(init.body);
      switchReqs.push(body);
      if (switchMode === "409") {
        return jsonResponse(409, { ok: false, error: "切换进行中，请稍后重试" });
      }
      if (switchMode === "401") {
        return textResponse(401, "unauthorized");
      }
      const prev = { ...serverCfg.runtime };
      const cross = body.kind !== prev.kind;
      serverCfg = {
        ...serverCfg,
        configured: { kind: body.kind, model: body.model, effort: body.effort },
        runtime: { alive: true, status: "idle", kind: body.kind, model: body.model, effort: body.effort, pane_id: "pane-2", session_id: "sid-2" },
      };
      serverProfile = { kind: body.kind, model: body.model, effort: body.effort };
      return jsonResponse(200, {
        ok: true,
        forced_fresh: cross,
        fresh: cross || body.fresh,
        resumed: !(cross || body.fresh),
        previous: prev,
        current: serverCfg.runtime,
        message: `已切换至 ${body.kind} · ${body.model}`,
        config: serverCfg,
      });
    }
    const resp = await origFetch(url, init);
    if (new URL(u, ORIGIN).pathname === "/api/threads" && (!init.method || init.method === "GET")) {
      const data = await resp.json();
      data.super_profile = serverProfile;
      return jsonResponse(200, data);
    }
    return resp;
  };

  const app = deskApp(board);
  await flush();
  await flush();

  // Capsule is visible even with ZERO quota snapshots thanks to super_profile / super/config
  const bar = app.$("super-statusline");
  assert.equal(bar.hidden, false, "topbar capsule is visible via super_profile even with no quota snapshots");
  assert.equal(bar.dataset.superKind, "agy");
  assert.match(bar.innerHTML, /AGY.*gemini-2\.5-pro/);

  // Open popover, switch to Claude opus + max
  bar.click();
  await flush();
  const pop = app.document.body.querySelector(".sv-quota-popover");
  assert.ok(pop && !pop.hidden);
  pop.querySelector('[data-sw-kind="claude"]').click();
  pop.querySelector("[data-sw-submit]").click();
  await flush();
  await flush();

  assert.deepEqual(switchReqs[0], { kind: "claude", model: "opus", effort: "max", fresh: true });
  assert.equal(bar.dataset.superKind, "claude");
  assert.match(bar.innerHTML, /Claude.*opus.*max/);
  assert.equal(pop.querySelector("[data-sw-feedback]").dataset.tone, "ok");

  // Same-CLI model switch (opus -> sonnet, fresh=false)
  pop.querySelector('[data-sw-preset="sonnet"]').click();
  pop.querySelector("[data-sw-submit]").click();
  await flush();
  await flush();
  assert.deepEqual(switchReqs[1], { kind: "claude", model: "sonnet", effort: "max", fresh: false });
  assert.match(bar.innerHTML, /Claude.*sonnet.*max/);

  // 409 conflict preserves draft and shows error
  switchMode = "409";
  pop.querySelector('[data-sw-preset="haiku"]').click();
  pop.querySelector("[data-sw-submit]").click();
  await flush();
  assert.equal(pop.querySelector("[data-sw-model]").value, "haiku");
  assert.equal(pop.querySelector("[data-sw-feedback]").dataset.tone, "error");
  assert.match(pop.querySelector("[data-sw-feedback]").textContent, /切换进行中/);

  // 401 redirects to /login
  switchMode = "401";
  pop.querySelector("[data-sw-submit]").click();
  await flush();
  assert.deepEqual(app.window.location.assigned, ["/login"]);
});

function makeSyntheticCatalogConfig() {
  return {
    agent_name: "super",
    configured: { kind: "agy", model: "alpha-pro-xhigh", effort: "" },
    runtime: {
      alive: true,
      status: "idle",
      kind: "agy",
      model: "alpha-pro-xhigh",
      effort: "",
      pane_id: "pane-cat-1",
      session_id: "sid-cat-1",
    },
    options: {
      kinds: ["agy", "claude"],
      models_by_kind: {
        agy: [
          "alpha-pro-low",
          "alpha-pro-medium",
          "alpha-pro-high",
          "alpha-pro-xhigh",
          "beta-core-low",
          "beta-core-medium",
          "beta-core-high",
          "router-alpha",
        ],
        claude: ["claude-tier-a", "claude-tier-b", "claude-legacy-a"],
      },
      efforts_by_kind: {
        agy: ["", "low", "medium", "high", "xhigh", "max"],
        claude: ["", "low", "medium", "high", "xhigh", "max"],
      },
      catalog_by_kind: {
        agy: {
          source: "cli",
          discovered_at: "2026-12-04T12:00:00Z",
          models: [
            {
              id: "alpha-pro",
              name: "Alpha Pro",
              section: "main",
              source: "cli",
              effort_mode: "model_suffix",
              efforts: ["low", "medium", "high", "xhigh"],
              default_effort: "high",
              variants: {
                low: "alpha-pro-low",
                medium: "alpha-pro-medium",
                high: "alpha-pro-high",
                xhigh: "alpha-pro-xhigh",
              },
            },
            {
              id: "beta-core",
              name: "Beta Core",
              section: "main",
              source: "cli",
              effort_mode: "model_suffix",
              efforts: ["low", "medium", "high"],
              default_effort: "medium",
              variants: {
                low: "beta-core-low",
                medium: "beta-core-medium",
                high: "beta-core-high",
              },
            },
            {
              id: "router-alpha",
              name: "Router Alpha",
              section: "main",
              source: "cli",
              effort_mode: "none",
              efforts: [],
              default_effort: "",
            },
          ],
        },
        claude: {
          source: "cli",
          catalog_version: 6806,
          discovered_at: "2026-12-04T12:00:00Z",
          models: [
            {
              id: "claude-tier-a",
              name: "Tier A",
              short_name: "tier-a",
              family: "tier-a",
              aliases: ["opus"],
              section: "main",
              source: "cli",
              effort_mode: "flag",
              efforts: ["low", "medium", "high", "xhigh", "max"],
              default_effort: "medium",
            },
            {
              id: "claude-tier-b",
              name: "Tier B",
              short_name: "tier-b",
              family: "tier-b",
              aliases: ["sonnet"],
              section: "main",
              source: "cli",
              effort_mode: "flag",
              efforts: ["low", "medium", "high", "max"],
              default_effort: "medium",
            },
            {
              id: "claude-legacy-a",
              name: "Legacy A",
              short_name: "legacy-a",
              family: "legacy",
              aliases: ["haiku"],
              section: "overflow",
              source: "cli",
              effort_mode: "none",
              efforts: [],
              default_effort: "",
            },
          ],
        },
      },
    },
    capabilities: { can_switch: true, switching: false },
  };
}

test("normalizeCatalogKind, resolveCatalogModel & resolveSuperSubmission cover model_suffix, flag, none, fallback & custom modes", () => {
  const cfg = makeSyntheticCatalogConfig();
  const agyCat = normalizeCatalogKind(
    cfg.options.catalog_by_kind.agy,
    cfg.options.models_by_kind.agy,
    cfg.options.efforts_by_kind.agy,
    "agy"
  );
  const claudeCat = normalizeCatalogKind(
    cfg.options.catalog_by_kind.claude,
    cfg.options.models_by_kind.claude,
    cfg.options.efforts_by_kind.claude,
    "claude"
  );

  assert.equal(agyCat.source, "cli");
  assert.equal(agyCat.catalogVersion, null);
  assert.equal(agyCat.discoveredAt, "2026-12-04T12:00:00Z");
  assert.equal(agyCat.models.length, 3);
  assert.equal(claudeCat.catalogVersion, 6806);
  assert.equal(claudeCat.models[2].section, "overflow");

  // Backward-compatible fallback synthesis when catalog_by_kind is absent
  const fbCat = normalizeCatalogKind(null, ["model-a", "model-b"], ["", "low", "high"], "agy");
  assert.equal(fbCat.source, "fallback");
  assert.equal(fbCat.models.length, 2);
  assert.equal(fbCat.models[0].effort_mode, "flag");
  assert.deepEqual(fbCat.models[0].efforts, ["low", "high"]);

  // Defensive degradation: model_suffix without variants degrades to none
  const brokenCat = normalizeCatalogKind(
    { source: "cli", models: [{ id: "broken-m", name: "Broken", effort_mode: "model_suffix", efforts: ["high"] }] },
    [],
    ["", "high"],
    "agy"
  );
  assert.equal(brokenCat.models[0].effort_mode, "none");
  assert.deepEqual(brokenCat.models[0].efforts, []);

  // resolveCatalogModel: exact variant, base id, alias (case-insensitive), none, unknown
  const hitVariant = resolveCatalogModel(agyCat, "alpha-pro-xhigh");
  assert.equal(hitVariant.model.id, "alpha-pro");
  assert.equal(hitVariant.matchedEffort, "xhigh");
  assert.equal(hitVariant.isVariant, true);

  const hitBase = resolveCatalogModel(agyCat, "beta-core");
  assert.equal(hitBase.model.id, "beta-core");
  assert.equal(hitBase.matchedEffort, "medium");
  assert.equal(hitBase.isVariant, false);

  const hitAlias = resolveCatalogModel(claudeCat, "OPUS", "xhigh");
  assert.equal(hitAlias.model.id, "claude-tier-a");
  assert.equal(hitAlias.matchedEffort, "xhigh");
  assert.equal(hitAlias.isVariant, false);

  assert.equal(resolveCatalogModel(claudeCat, "custom-model[1m]"), null);

  // resolveSuperSubmission: model_suffix 4-tier vs 3-tier
  const subAgy4 = resolveSuperSubmission("agy", "alpha-pro-xhigh", "", agyCat);
  assert.equal(subAgy4.effortMode, "model_suffix");
  assert.deepEqual(subAgy4.validEfforts, ["low", "medium", "high", "xhigh"]);
  assert.equal(subAgy4.activeEffort, "xhigh");
  assert.equal(subAgy4.model, "alpha-pro-xhigh");
  assert.equal(subAgy4.effort, "");

  // Base family id with unsupported effort falls back to default_effort
  const subAgy3Clamp = resolveSuperSubmission("agy", "beta-core", "xhigh", agyCat);
  assert.equal(subAgy3Clamp.effortMode, "model_suffix");
  assert.deepEqual(subAgy3Clamp.validEfforts, ["low", "medium", "high"]);
  assert.equal(subAgy3Clamp.activeEffort, "medium");
  assert.equal(subAgy3Clamp.model, "beta-core-medium");
  assert.equal(subAgy3Clamp.effort, "");

  // Explicit supported effort override on model_suffix maps to concrete variant with effort=""
  const subAgyOverride = resolveSuperSubmission("agy", "beta-core", "high", agyCat);
  assert.equal(subAgyOverride.activeEffort, "high");
  assert.equal(subAgyOverride.model, "beta-core-high");
  assert.equal(subAgyOverride.effort, "");

  // Standalone none model strips effort and exposes no effort pills
  const subNone = resolveSuperSubmission("agy", "router-alpha", "high", agyCat);
  assert.equal(subNone.effortMode, "none");
  assert.deepEqual(subNone.validEfforts, []);
  assert.equal(subNone.activeEffort, "");
  assert.equal(subNone.model, "router-alpha");
  assert.equal(subNone.effort, "");

  // Claude flag: 5-tier supports xhigh, 4-tier clamps xhigh -> ""
  const subCl5 = resolveSuperSubmission("claude", "claude-tier-a", "xhigh", claudeCat);
  assert.equal(subCl5.effortMode, "flag");
  assert.deepEqual(subCl5.validEfforts, ["", "low", "medium", "high", "xhigh", "max"]);
  assert.equal(subCl5.activeEffort, "xhigh");
  assert.equal(subCl5.model, "claude-tier-a");
  assert.equal(subCl5.effort, "xhigh");

  const subClAlias = resolveSuperSubmission("claude", "opus", "", claudeCat);
  assert.equal(subClAlias.model, "opus");
  assert.equal(subClAlias.effort, "");
  assert.equal(subClAlias.defaultEffort, "medium");

  const subCl4Clamp = resolveSuperSubmission("claude", "claude-tier-b", "xhigh", claudeCat);
  assert.equal(subCl4Clamp.effortMode, "flag");
  assert.deepEqual(subCl4Clamp.validEfforts, ["", "low", "medium", "high", "max"]);
  assert.equal(subCl4Clamp.activeEffort, "");
  assert.equal(subCl4Clamp.model, "claude-tier-b");
  assert.equal(subCl4Clamp.effort, "");

  // Claude none model
  const subClNone = resolveSuperSubmission("claude", "claude-legacy-a", "max", claudeCat);
  assert.equal(subClNone.effortMode, "none");
  assert.deepEqual(subClNone.validEfforts, []);
  assert.equal(subClNone.effort, "");

  // Custom manual model with [1m] bracket suffix falls back to efforts_by_kind
  const subCustom = resolveSuperSubmission("claude", "  custom-model[1m]  ", "high", claudeCat);
  assert.equal(subCustom.effortMode, "custom");
  assert.equal(subCustom.isCustom, true);
  assert.equal(subCustom.model, "custom-model[1m]");
  assert.equal(subCustom.effort, "high");
  assert.deepEqual(subCustom.validEfforts, ["", "low", "medium", "high", "xhigh", "max"]);

  // pickDraftForCatalogModel effort preservation & clamping
  const agyDraft4High = { kind: "agy", model: "alpha-pro-high", effort: "", fresh: false };
  assert.deepEqual(
    pickDraftForCatalogModel(agyDraft4High, agyCat.models[1], agyCat),
    { kind: "agy", model: "beta-core-high", effort: "", fresh: false },
    "preserves matching effort tier when switching model_suffix families"
  );
  const agyDraft4Xhigh = { kind: "agy", model: "alpha-pro-xhigh", effort: "", fresh: false };
  assert.deepEqual(
    pickDraftForCatalogModel(agyDraft4Xhigh, agyCat.models[1], agyCat),
    { kind: "agy", model: "beta-core-medium", effort: "", fresh: false },
    "drops unsupported xhigh and falls back to default_effort when switching to 3-tier family"
  );
  assert.deepEqual(
    pickDraftForCatalogModel(agyDraft4Xhigh, agyCat.models[2], agyCat),
    { kind: "agy", model: "router-alpha", effort: "", fresh: false },
    "clears effort when switching to standalone none model"
  );
});

test("superSwitcherHTML renders grouped family chips, linked effort pills, none hint, overflow toggle, and refresh button", () => {
  const cfg = makeSyntheticCatalogConfig();

  // 1. AGY model_suffix (4-tier): ONE chip for Alpha Pro, no 默认 pill, shows 随模型变体切换 hint + refresh button
  const agyState = normalizeSuperControlState(cfg);
  const agyHtml = superSwitcherHTML({ ...agyState, refreshing: true });
  assert.match(agyHtml, /class="sv-sw-refresh is-loading"[^>]*data-sw-refresh[^>]*disabled/);
  assert.match(agyHtml, /data-sw-preset="alpha-pro"[^>]*aria-pressed="true"[^>]*>Alpha Pro</);
  assert.match(agyHtml, /data-sw-preset="beta-core"[^>]*aria-pressed="false"[^>]*>Beta Core</);
  assert.match(agyHtml, /data-sw-preset="router-alpha"[^>]*>Router Alpha</);
  assert.doesNotMatch(agyHtml, /data-sw-preset="alpha-pro-xhigh"/, "variants collapse into single family chip");
  assert.match(agyHtml, /随模型变体切换/);
  assert.doesNotMatch(agyHtml, /data-sw-effort=""/, "model_suffix renders no 默认 pill");
  assert.match(agyHtml, /aria-checked="true"[^>]*data-sw-effort="xhigh"/);

  // 2. AGY standalone none model: hides effort pills and shows inline none hint
  const noneState = normalizeSuperControlState(cfg, { kind: "agy", model: "router-alpha", effort: "", fresh: false });
  const noneHtml = superSwitcherHTML(noneState);
  assert.match(noneHtml, /class="sv-sw-effort-none">该模型无独立 Effort 档位</);
  assert.doesNotMatch(noneHtml, /data-sw-effort=/, "none mode renders zero effort pills");

  // 3. Claude flag (4-tier, no xhigh) + collapsed overflow toggle
  const claudeCollapsed = normalizeSuperControlState(cfg, { kind: "claude", model: "claude-tier-b", effort: "xhigh", fresh: false });
  const claudeHtml = superSwitcherHTML(claudeCollapsed);
  assert.match(claudeHtml, /data-sw-effort=""[^>]*>默认 \(medium\)</);
  assert.doesNotMatch(claudeHtml, /data-sw-effort="xhigh"/, "4-tier Claude model omits xhigh pill");
  assert.match(claudeHtml, /data-sw-toggle-more[^>]*aria-expanded="false"[^>]*>更多模型 \(1\) ▾</);
  assert.doesNotMatch(claudeHtml, /data-sw-preset="claude-legacy-a"/, "overflow model hidden while collapsed");

  // 4. Expanded overflow reveals legacy model chip
  const claudeExpandedHtml = superSwitcherHTML({ ...claudeCollapsed, overflowExpanded: true });
  assert.match(claudeExpandedHtml, /data-sw-toggle-more[^>]*aria-expanded="true"[^>]*>收起更多模型 ▴</);
  assert.match(claudeExpandedHtml, /data-sw-preset="claude-legacy-a"[^>]*>Legacy A</);
});

test("popover DOM dynamic catalog linkage: AGY/Claude effort clamping, overflow toggle, focus-preserving typing, and refresh", async () => {
  const { core, document } = loadCoreWithParsingDOM();
  const anchor = document.createElement("button");
  document.body.appendChild(anchor);

  let currentCfg = makeSyntheticCatalogConfig();
  const quotaBundle = {
    superConfig: currentCfg,
    statusline: { slot: "slot-a", model: "alpha-pro-xhigh", ctx_pct: 25, quota_5h_pct: 92, quota_week_pct: 80, updated_at: "2026-12-04T11:59:00Z" },
  };

  const loadCalls = [];
  const switchCalls = [];
  let pendingRefreshResolve = null;
  let pendingRefreshReject = null;

  core.renderStatusline(anchor, quotaBundle, Date.parse("2026-12-04T12:00:00Z"));
  core.bindQuotaPopover(anchor, () => quotaBundle, {
    superControl: {
      getConfig: () => currentCfg,
      loadConfig: (opts = {}) => {
        loadCalls.push(opts);
        if (opts && opts.refresh) {
          return new Promise((resolve, reject) => {
            pendingRefreshResolve = resolve;
            pendingRefreshReject = reject;
          });
        }
        return Promise.resolve(currentCfg);
      },
      onSwitch: async (payload) => {
        switchCalls.push(payload);
        return { ok: true, config: currentCfg };
      },
      onRefresh: () => {},
    },
  });

  anchor.click();
  await flush();
  const pop = document.body.querySelector(".sv-quota-popover");
  const controlHost = pop.querySelector(".sv-qp-control");
  const modelInput = controlHost.querySelector("[data-sw-model]");
  assert.equal(modelInput.value, "alpha-pro-xhigh");
  assert.deepEqual(
    controlHost.querySelectorAll("[data-sw-effort]").map((el) => el.dataset.swEffort),
    ["low", "medium", "high", "xhigh"]
  );
  assert.equal(controlHost.querySelector('[data-sw-effort="xhigh"]').classList.contains("is-active"), true);

  // 1. AGY: switching from 4-tier alpha-pro-xhigh to 3-tier beta-core drops xhigh -> beta-core-medium, effort=""
  controlHost.querySelector('[data-sw-preset="beta-core"]').click();
  assertSameNode(controlHost.querySelector("[data-sw-model]"), modelInput, "chip click preserves model input DOM node");
  assert.equal(modelInput.value, "beta-core-medium");
  assert.equal(controlHost.querySelector('[data-sw-preset="beta-core"]').classList.contains("is-active"), true);
  assert.deepEqual(
    controlHost.querySelectorAll("[data-sw-effort]").map((el) => el.dataset.swEffort),
    ["low", "medium", "high"],
    "3-tier family renders only low/medium/high pills"
  );
  assert.equal(controlHost.querySelector('[data-sw-effort="medium"]').classList.contains("is-active"), true);

  // Clicking high effort pill updates model input live to beta-core-high and submits concrete variant with effort=""
  controlHost.querySelector('[data-sw-effort="high"]').click();
  assert.equal(modelInput.value, "beta-core-high");
  assert.equal(controlHost.querySelector('[data-sw-effort="high"]').classList.contains("is-active"), true);

  // Switching to standalone router-alpha hides effort pills and shows inline note
  controlHost.querySelector('[data-sw-preset="router-alpha"]').click();
  assert.equal(modelInput.value, "router-alpha");
  assert.equal(controlHost.querySelectorAll("[data-sw-effort]").length, 0);
  assert.match(controlHost.querySelector(".sv-sw-effort-none").textContent, /该模型无独立 Effort 档位/);

  // Submit standalone model sends effort: ""
  controlHost.querySelector("[data-sw-submit]").click();
  await flush();
  assert.deepEqual({ ...switchCalls.at(-1) }, { kind: "agy", model: "router-alpha", effort: "", fresh: false });

  // 2. Typing into [data-sw-model] keeps focus intact across model_suffix -> none -> custom [1m]
  const typedInput = controlHost.querySelector("[data-sw-model]");
  typedInput.focus();
  typedInput.value = "beta-core-low";
  typedInput.fire("input");
  assertSameNode(controlHost.querySelector("[data-sw-model]"), typedInput, "typing never rebuilds input");
  assertSameNode(document.activeElement, typedInput, "typing keeps focus");
  assert.equal(controlHost.querySelector('[data-sw-preset="beta-core"]').classList.contains("is-active"), true);
  assert.deepEqual(
    controlHost.querySelectorAll("[data-sw-effort]").map((el) => el.dataset.swEffort),
    ["low", "medium", "high"]
  );
  assert.equal(controlHost.querySelector('[data-sw-effort="low"]').classList.contains("is-active"), true);

  typedInput.value = "router-alpha";
  typedInput.fire("input");
  assertSameNode(document.activeElement, typedInput, "focus stays when effort host switches to none");
  assert.equal(controlHost.querySelectorAll("[data-sw-effort]").length, 0);

  typedInput.value = "custom-model[1m]";
  typedInput.fire("input");
  assertSameNode(document.activeElement, typedInput, "focus stays when switching to custom model");
  assert.equal(controlHost.querySelectorAll(".sv-sw-chip.is-active").length, 0);
  assert.deepEqual(
    controlHost.querySelectorAll("[data-sw-effort]").map((el) => el.dataset.swEffort),
    ["", "low", "medium", "high", "xhigh", "max"]
  );

  // 3. Refresh button triggers loadConfig({ refresh: true }), spins while pending, updates catalog & preserves focused draft
  const refreshBtn = controlHost.querySelector("[data-sw-refresh]");
  refreshBtn.click();
  assert.deepEqual({ ...loadCalls.at(-1) }, { refresh: true });
  assert.equal(refreshBtn.classList.contains("is-loading"), true, "refresh button spins while loading");
  assert.equal(refreshBtn.disabled, true);

  const refreshedCfg = {
    ...currentCfg,
    options: {
      ...currentCfg.options,
      catalog_by_kind: {
        ...currentCfg.options.catalog_by_kind,
        agy: {
          ...currentCfg.options.catalog_by_kind.agy,
          models: [
            ...currentCfg.options.catalog_by_kind.agy.models,
            {
              id: "gamma-ultra",
              name: "Gamma Ultra",
              section: "main",
              source: "cli",
              effort_mode: "none",
              efforts: [],
              default_effort: "",
            },
          ],
        },
      },
    },
  };
  currentCfg = refreshedCfg;
  pendingRefreshResolve(refreshedCfg);
  await flush();
  assert.equal(controlHost.querySelector("[data-sw-refresh]").classList.contains("is-loading"), false);
  assert.equal(controlHost.querySelector("[data-sw-refresh]").disabled, false);
  assert.ok(controlHost.querySelector('[data-sw-preset="gamma-ultra"]'), "newly discovered model chip appears after refresh");
  assertSameNode(controlHost.querySelector("[data-sw-model]"), typedInput, "refresh while focused keeps input node intact");
  assert.equal(typedInput.value, "custom-model[1m]", "refresh preserves user's in-progress custom input");

  // Failed refresh clears loading spinner, shows error feedback, and keeps focused input & draft intact
  controlHost.querySelector("[data-sw-refresh]").click();
  assert.equal(controlHost.querySelector("[data-sw-refresh]").classList.contains("is-loading"), true);
  pendingRefreshReject(new Error("boom"));
  await flush();
  assert.equal(controlHost.querySelector("[data-sw-refresh]").classList.contains("is-loading"), false);
  assert.equal(controlHost.querySelector("[data-sw-refresh]").disabled, false);
  assert.equal(controlHost.querySelector("[data-sw-feedback]").dataset.tone, "error");
  assert.match(controlHost.querySelector("[data-sw-feedback]").textContent, /刷新模型列表失败/);
  assertSameNode(controlHost.querySelector("[data-sw-model]"), typedInput, "failed refresh preserves focused input node");
  assert.equal(typedInput.value, "custom-model[1m]");

  // 4. Claude switching: 5-tier (xhigh) -> 4-tier (clamps to "") -> overflow expand/collapse -> none model
  controlHost.querySelector('[data-sw-kind="claude"]').click();
  const clInput = controlHost.querySelector("[data-sw-model]");
  assert.equal(clInput.value, "claude-tier-a");
  assert.deepEqual(
    controlHost.querySelectorAll("[data-sw-effort]").map((el) => el.dataset.swEffort),
    ["", "low", "medium", "high", "xhigh", "max"]
  );
  controlHost.querySelector('[data-sw-effort="xhigh"]').click();
  assert.equal(controlHost.querySelector('[data-sw-effort="xhigh"]').classList.contains("is-active"), true);

  // Switch to 4-tier claude-tier-b (no xhigh): clamps effort to "" and drops xhigh pill
  controlHost.querySelector('[data-sw-preset="claude-tier-b"]').click();
  assert.equal(clInput.value, "claude-tier-b");
  assert.deepEqual(
    controlHost.querySelectorAll("[data-sw-effort]").map((el) => el.dataset.swEffort),
    ["", "low", "medium", "high", "max"]
  );
  assert.equal(controlHost.querySelector('[data-sw-effort=""]').classList.contains("is-active"), true);

  // Bracketed context suffix on known 4-tier model inherits its exact efforts and preserves [1m] in submission
  const clBracketResolved = core.resolveSuperSubmission(
    "claude",
    "claude-tier-b[1m]",
    "xhigh",
    core.normalizeCatalogKind(currentCfg.options.catalog_by_kind.claude, null, null, "claude")
  );
  assert.equal(clBracketResolved.model, "claude-tier-b[1m]");
  assert.equal(clBracketResolved.effortMode, "flag");
  assert.deepEqual([...clBracketResolved.validEfforts], ["", "low", "medium", "high", "max"]);
  assert.equal(clBracketResolved.effort, "", "unsupported xhigh clamps even with [1m] suffix");

  // Overflow toggle expands & collapses legacy models cleanly without replacing input
  assert.equal(controlHost.querySelector('[data-sw-preset="claude-legacy-a"]'), null);
  controlHost.querySelector("[data-sw-toggle-more]").click();
  assertSameNode(controlHost.querySelector("[data-sw-model]"), clInput, "overflow toggle preserves input node");
  assert.equal(controlHost.querySelector("[data-sw-toggle-more]").getAttribute("aria-expanded"), "true");
  assert.ok(controlHost.querySelector('[data-sw-preset="claude-legacy-a"]'));

  // Select overflow none model: hides effort pills & submits effort=""
  controlHost.querySelector('[data-sw-preset="claude-legacy-a"]').click();
  assert.equal(clInput.value, "claude-legacy-a");
  assert.equal(controlHost.querySelectorAll("[data-sw-effort]").length, 0);
  assert.match(controlHost.querySelector(".sv-sw-effort-none").textContent, /该模型无独立 Effort 档位/);

  // Collapse overflow back
  controlHost.querySelector("[data-sw-toggle-more]").click();
  assert.equal(controlHost.querySelector("[data-sw-toggle-more]").getAttribute("aria-expanded"), "false");
  assert.equal(controlHost.querySelector('[data-sw-preset="claude-legacy-a"]'), null);

  controlHost.querySelector("[data-sw-submit]").click();
  await flush();
  assert.deepEqual({ ...switchCalls.at(-1) }, { kind: "claude", model: "claude-legacy-a", effort: "", fresh: true });
});

test("page: super.js sends GET /api/super/config?refresh=1 on refresh button and submits resolved model_suffix payload", async () => {
  const streamCss = fs.readFileSync(path.join(__dirname, "super-stream.css"), "utf8");
  assert.match(streamCss, /\.sv \.sv-sw-refresh/);
  assert.match(streamCss, /\.sv \.sv-sw-refresh\.is-loading/);
  assert.match(streamCss, /\.sv \.sv-sw-more/);
  assert.match(streamCss, /\.sv-sw-hint/);
  assert.match(streamCss, /\.sv-sw-effort-none/);
  assert.match(streamCss, /html\[data-theme="light"\] \.sv \.sv-sw-refresh/);
  assert.match(streamCss, /html\[data-theme="light"\] \.sv \.sv-sw-more/);
  assert.match(streamCss, /html\[data-theme="light"\] \.sv-sw-effort-none/);

  let serverCfg = makeSyntheticCatalogConfig();
  const configUrls = [];
  const switchReqs = [];

  const board = fakeBoard();
  const origFetch = board.fetch;
  board.fetch = async (url, init = {}) => {
    const u = String(url);
    if ((u === "/api/super/config" || u === "/api/super/config?refresh=1") && (!init.method || init.method === "GET")) {
      assert.equal(init.credentials, "same-origin");
      assert.equal(init.cache, "no-store");
      configUrls.push(u);
      if (u.endsWith("?refresh=1")) {
        serverCfg = {
          ...serverCfg,
          options: {
            ...serverCfg.options,
            catalog_by_kind: {
              ...serverCfg.options.catalog_by_kind,
              agy: {
                ...serverCfg.options.catalog_by_kind.agy,
                models: [
                  ...serverCfg.options.catalog_by_kind.agy.models,
                  {
                    id: "gamma-ultra",
                    name: "Gamma Ultra",
                    section: "main",
                    source: "cli",
                    effort_mode: "none",
                    efforts: [],
                    default_effort: "",
                  },
                ],
              },
            },
          },
        };
      }
      return jsonResponse(200, serverCfg);
    }
    if (u === "/api/super/switch" && init.method === "POST") {
      const body = JSON.parse(init.body);
      switchReqs.push(body);
      serverCfg = {
        ...serverCfg,
        configured: { kind: body.kind, model: body.model, effort: body.effort },
        runtime: { ...serverCfg.runtime, kind: body.kind, model: body.model, effort: body.effort },
      };
      return jsonResponse(200, { ok: true, current: serverCfg.runtime, config: serverCfg });
    }
    return origFetch(url, init);
  };

  const app = deskApp(board);
  await flush();
  await flush();

  const bar = app.$("super-statusline");
  bar.click();
  await flush();
  const pop = app.document.body.querySelector(".sv-quota-popover");
  assert.ok(pop && !pop.hidden);
  assert.ok(configUrls.includes("/api/super/config"));

  // Click refresh button -> requests GET /api/super/config?refresh=1
  pop.querySelector("[data-sw-refresh]").click();
  await flush();
  await flush();
  assert.equal(configUrls.at(-1), "/api/super/config?refresh=1");
  assert.ok(pop.querySelector('[data-sw-preset="gamma-ultra"]'), "refreshed catalog renders new chip");

  // Select beta-core -> change effort to high -> submit sends beta-core-high with effort: ""
  pop.querySelector('[data-sw-preset="beta-core"]').click();
  pop.querySelector('[data-sw-effort="high"]').click();
  pop.querySelector("[data-sw-submit]").click();
  await flush();
  await flush();
  assert.deepEqual(switchReqs[0], { kind: "agy", model: "beta-core-high", effort: "", fresh: false });
});

test("pruned flagship-only catalog hides 更多模型 toggle while custom typed models still submit", () => {
  const prunedCfg = {
    agent_name: "super",
    configured: { kind: "claude", model: "claude-tier-a", effort: "" },
    runtime: { alive: true, status: "idle", kind: "claude", model: "claude-tier-a", effort: "", pane_id: "p1", session_id: "s1" },
    options: {
      kinds: ["agy", "claude"],
      models_by_kind: { agy: ["alpha-pro-high"], claude: ["claude-tier-a", "claude-tier-b"] },
      efforts_by_kind: {
        agy: ["", "low", "medium", "high", "xhigh", "max"],
        claude: ["", "low", "medium", "high", "xhigh", "max"],
      },
      catalog_by_kind: {
        agy: {
          source: "cli",
          models: [
            {
              id: "alpha-pro",
              name: "Alpha Pro",
              section: "main",
              source: "cli",
              effort_mode: "model_suffix",
              efforts: ["low", "medium", "high", "xhigh"],
              default_effort: "high",
              variants: { low: "alpha-pro-low", medium: "alpha-pro-medium", high: "alpha-pro-high", xhigh: "alpha-pro-xhigh" },
            },
          ],
        },
        claude: {
          source: "cli",
          catalog_version: 8100,
          models: [
            {
              id: "claude-tier-a",
              name: "Tier A",
              section: "main",
              source: "cli",
              effort_mode: "flag",
              efforts: ["low", "medium", "high", "xhigh", "max"],
              default_effort: "medium",
              aliases: ["tier-a"],
            },
            {
              id: "claude-tier-b",
              name: "Tier B",
              section: "main",
              source: "cli",
              effort_mode: "flag",
              efforts: ["low", "medium", "high", "xhigh", "max"],
              default_effort: "medium",
              aliases: ["tier-b"],
            },
          ],
        },
      },
    },
    capabilities: { can_switch: true, switching: false },
  };

  const state = normalizeSuperControlState(prunedCfg);
  const html = superSwitcherHTML(state);
  assert.doesNotMatch(html, /data-sw-toggle-more/, "no overflow items -> no 更多模型 toggle");
  assert.match(html, /data-sw-preset="claude-tier-a"/);
  assert.match(html, /data-sw-preset="claude-tier-b"/);

  // Hand-typing a filtered/unlisted model still resolves as custom and remains submittable.
  const customSw = computeSuperSwitchState(
    { kind: "claude", model: "claude-legacy-manual", effort: "", fresh: false },
    state.active,
    { catalog: state.options.catalog_by_kind.claude, fallbackEfforts: state.options.efforts_by_kind.claude }
  );
  assert.equal(customSw.canSubmit, true);
  assert.equal(customSw.submitModel, "claude-legacy-manual");
  assert.equal(customSw.resolved.isCustom, true);
});

test("4-role filter defense: isVisibleRole, buildStreamItems, threadPreviewParts, and stream DOM never leak internal roles", () => {
  const {
    VISIBLE_ROLES,
    isVisibleRole,
    unreadCount,
    firstUnreadId,
    latestMessageId,
  } = require("./super-core.js");

  assert.ok(VISIBLE_ROLES instanceof Set);
  for (const r of ["user", "incoming", "super"]) assert.equal(isVisibleRole(r), true, r);
  for (const r of ["super_to_thread", "thread_to_super", "", null, undefined, "system", "worker"]) {
    assert.equal(isVisibleRole(r), false, String(r));
  }

  const mixed = {
    id: "t042",
    title: "内部派单隔离测试",
    summary: "外部摘要",
    read_msg_id: "m-001",
    messages: [
      { id: "m-001", role: "incoming", sender: "Alice", text: "请看下接口报错", ts: "2026-12-01T01:00:00Z" },
      { id: "m-002", role: "super_to_thread", text: "内部指令：去查日志", draft: "不应泄露的内部草稿", reports: ["/home/alice/super/threads/t042.d/internal.md"], ts: "2026-12-01T01:01:00Z" },
      { id: "m-003", role: "thread_to_super", text: "内部回报：已定位 NPE", draft: "不应泄露的回报草稿", reports: ["/home/alice/super/threads/t042.d/raw.md"], ts: "2026-12-01T01:02:00Z" },
      { id: "m-004", role: "super", text: "已定位原因并修复。", ts: "2026-12-01T01:03:00Z" },
      { id: "m-005", role: "user", text: "好的，辛苦验证下", delivered: true, ts: "2026-12-01T01:04:00Z" },
      { id: "m-006", role: "super_to_thread", text: "再跑一轮回归", ts: "2026-12-01T01:05:00Z" },
      { id: "m-007", role: "thread_to_super", text: "回归 100% 通过", ts: "2026-12-01T01:06:00Z" },
    ],
  };

  const items = buildStreamItems(mixed);
  assert.deepEqual(items.map((m) => [m.id, m.role]), [
    ["_legacy", "super"],
    ["m-001", "incoming"],
    ["m-004", "super"],
    ["m-005", "user"],
  ]);
  assert.ok(items.every((m) => isVisibleRole(m.role)));
  assert.deepEqual(threadPreviewParts(mixed), { who: "我", text: "好的，辛苦验证下", role: "user" });
  assert.equal(threadPreviewText(mixed), "我: 好的，辛苦验证下");
  assert.equal(latestDraft(mixed), "");
  assert.equal(unreadCount(mixed), 1, "only visible m-004 counts as unread");
  assert.equal(firstUnreadId(mixed), "m-004");
  assert.equal(latestMessageId(mixed), "m-005");

  // Thread containing ONLY internal messages falls back to visible preview/summary, never leaking internal text.
  const onlyInternal = {
    id: "t043",
    title: "仅内部往来",
    summary: "已派工处理中",
    messages: [
      { id: "m-001", role: "super_to_thread", text: "敏感内部派单", ts: "2026-12-01T02:00:00Z" },
      { id: "m-002", role: "thread_to_super", text: "敏感内部回报", ts: "2026-12-01T02:01:00Z" },
    ],
  };
  assert.deepEqual(buildStreamItems({ ...onlyInternal, summary: "" }), []);
  assert.deepEqual(threadPreviewParts(onlyInternal), { who: "", text: "已派工处理中", role: "super" });
  assert.deepEqual(
    threadPreviewParts({ ...onlyInternal, preview: { role: "thread_to_super", text: "不应显示" } }),
    { who: "", text: "已派工处理中", role: "super" },
  );

  // DOM stream rendering also drops internal messages even when passed directly.
  const { core, document } = loadCoreWithDOM();
  const host = document.createElement("div");
  core.renderStream(host, { ...mixed, summary: "" }, { openReports: new Set(), loadReport: async () => {} });
  const renderedKeys = host.children.map((c) => c.dataset.key).filter((k) => k?.startsWith("msg:"));
  assert.deepEqual(renderedKeys, ["msg:m-001", "msg:m-004", "msg:m-005"]);
  assert.doesNotMatch(host.innerHTML, /内部指令|内部回报|再跑一轮回归|回归 100% 通过/);
});

test("detail header omits export, done, and pin buttons and collapses files label at narrow widths", () => {
  const html = fs.readFileSync(path.join(__dirname, "super.html"), "utf8");
  const css = fs.readFileSync(path.join(__dirname, "super.css"), "utf8");

  assert.doesNotMatch(html, /detail-export-btn|detail-export-menu|sv-export-wrap|id="detail-done"|id="detail-pin"/);
  assert.doesNotMatch(css, /\.sv-export-|\.sv-done-btn|\.sv-pin-btn/);

  const head = [...html.matchAll(/<header class="sv-detail-head">([\s\S]*?)<\/header>/g)]
    .map((m) => m[1])
    .find((h) => h.includes('id="detail-files-btn"'));
  assert.ok(head);

  const medium = css.slice(css.indexOf("@media (max-width: 980px)"));
  assert.match(medium.slice(0, medium.indexOf("\n}\n")), /\.sv-files-label \{ display: none; \}/);

  const core = require("./super-core.js");
  assert.equal(core.EXPORT_OPTIONS, undefined);
  assert.equal(core.threadExportURL, undefined);
});

test("cardSwipeMetrics, clampCardSwipeOffset, and resolveCardSwipeEnd model Lark-style left-swipe & full-swipe Done thresholds", () => {
  const {
    CARD_SWIPE_ACTION_WIDTH,
    cardSwipeMetrics,
    clampCardSwipeOffset,
    resolveCardSwipeEnd,
  } = require("./super-core.js");

  assert.equal(CARD_SWIPE_ACTION_WIDTH, 144);
  const m = cardSwipeMetrics(390);
  assert.equal(m.actionWidth, 144);
  assert.ok(m.fullThreshold > m.actionWidth + 40 && m.fullThreshold <= 248);
  assert.ok(m.maxPull > m.fullThreshold);

  // Right swipe from closed clamps cleanly at 0; left swipe clamps at -maxPull.
  assert.equal(clampCardSwipeOffset(0, 40, m.maxPull), 0);
  assert.equal(clampCardSwipeOffset(0, -100, m.maxPull), -100);
  assert.equal(clampCardSwipeOffset(0, -999, m.maxPull), -m.maxPull);
  assert.equal(clampCardSwipeOffset(-144, 60, m.maxPull), -84);
  assert.equal(clampCardSwipeOffset(-144, 240, m.maxPull), 0);

  // Closed -> tiny drag closes; past openSnap or fast flick opens; past fullThreshold triggers full_done.
  assert.equal(resolveCardSwipeEnd({ startOffset: 0, endOffset: -24, dx: -24, vx: -0.05, width: 390 }), "close");
  assert.equal(resolveCardSwipeEnd({ startOffset: 0, endOffset: -42, dx: -42, vx: -0.45, width: 390 }), "open");
  assert.equal(resolveCardSwipeEnd({ startOffset: 0, endOffset: -100, dx: -100, vx: -0.05, width: 390 }), "open");
  assert.equal(resolveCardSwipeEnd({ startOffset: 0, endOffset: -m.fullThreshold, dx: -m.fullThreshold, vx: -0.1, width: 390 }), "full_done");

  // Already open -> dragging right closes; pulling further past fullThreshold triggers full_done.
  assert.equal(resolveCardSwipeEnd({ startOffset: -144, endOffset: -100, dx: 44, vx: 0.1, width: 390 }), "close");
  assert.equal(resolveCardSwipeEnd({ startOffset: -144, endOffset: -132, dx: 12, vx: 0.05, width: 390 }), "open");
  assert.equal(resolveCardSwipeEnd({ startOffset: -144, endOffset: -m.fullThreshold - 10, dx: -(m.fullThreshold - 134), vx: -0.2, width: 390 }), "full_done");
});

test("page: card hover overlay is completely removed & desktop right-click context menu provides Pin/Done/Reopen/Escape/edge-clamp without stealing selection", async () => {
  const streamCss = fs.readFileSync(path.join(__dirname, "super-stream.css"), "utf8");
  assert.doesNotMatch(streamCss, /\.sv-card-hover-actions/);
  assert.doesNotMatch(streamCss, /\.sv-card-act/);
  assert.doesNotMatch(streamCss, /:hover\s+\.sv-card-time/);
  assert.match(streamCss, /\.sv \.sv-card \{[^}]*flex:\s*0 0 auto;/);
  assert.match(streamCss, /\.sv-group,\n\.sv \.sv-done-toggle \{[^}]*flex:\s*0 0 auto;/);

  const board = fakeBoard(pinSeed());
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch });
  await flush();

  assert.equal(app.$("detail-export-btn"), null);
  assert.equal(app.$("detail-export-menu"), null);
  assert.equal(app.$("detail-done"), null);
  assert.equal(app.$("detail-pin"), null);
  assert.equal(app.$("detail-id").textContent, "th-001");
  assert.deepEqual(cardIds(app), ["th-001", "th-002"]);

  // Cards render cleanly with zero hover floating buttons.
  const secondCard = cardOf(app, "th-002");
  assert.equal(secondCard.querySelector(".sv-card-hover-actions"), null);
  assert.equal(secondCard.querySelector(".sv-card-act"), null);

  // Desktop right-click near bottom-right corner clamps cleanly within viewport and opens Pin/Done without switching selection.
  secondCard.querySelector(".sv-card-face").fire("contextmenu", { clientX: 2000, clientY: 2000 });
  const ctxMenu = app.$("card-context-menu");
  assert.ok(ctxMenu && ctxMenu.hidden === false);
  assert.ok(parseInt(ctxMenu.style.left, 10) <= 1280 - 156 - 8);
  assert.ok(parseInt(ctxMenu.style.top, 10) <= 844 - 82 - 8);
  assert.equal(app.$("detail-id").textContent, "th-001", "opening contextmenu does not change selection");

  // Escape closes the context menu cleanly.
  app.docKey("Escape");
  assert.equal(ctxMenu.hidden, true);

  // Outside click and outside contextmenu close the context menu cleanly.
  secondCard.querySelector(".sv-card-face").fire("contextmenu", { clientX: 180, clientY: 220 });
  assert.equal(ctxMenu.hidden, false);
  app.docEmit("click", { target: app.$("filter-bar") });
  assert.equal(ctxMenu.hidden, true);

  secondCard.querySelector(".sv-card-face").fire("contextmenu", { clientX: 180, clientY: 220 });
  assert.equal(ctxMenu.hidden, false);
  app.docEmit("contextmenu", { target: app.$("detail-view") });
  assert.equal(ctxMenu.hidden, true);

  // Scroll closes the context menu cleanly.
  secondCard.querySelector(".sv-card-face").fire("contextmenu", { clientX: 180, clientY: 220 });
  assert.equal(ctxMenu.hidden, false);
  app.$("thread-list").fire("scroll");
  assert.equal(ctxMenu.hidden, true);

  // Pin via right-click contextmenu keeps active detail on th-001.
  secondCard.querySelector(".sv-card-face").fire("contextmenu", { clientX: 180, clientY: 220 });
  ctxMenu.querySelector('[data-action="pin"]').click();
  await flush();
  assert.equal(ctxMenu.hidden, true);
  assert.equal(app.$("detail-id").textContent, "th-001", "contextmenu Pin does not steal active thread selection");
  assert.deepEqual(board.pins.at(-1), { id: "th-002", pinned: true });
  assert.deepEqual(cardIds(app), ["th-002", "th-001"]);

  // Mark Done via right-click contextmenu archives th-002 out of 活跃 without switching detail.
  cardOf(app, "th-002").querySelector(".sv-card-face").fire("contextmenu", { clientX: 180, clientY: 220 });
  assert.equal(ctxMenu.querySelector('[data-action="done"]').dataset.done, "false");
  ctxMenu.querySelector('[data-action="done"]').click();
  await flush();

  assert.deepEqual(board.dones.at(-1), { id: "th-002", done: true });
  assert.deepEqual(cardIds(app), ["th-001"], "archived card leaves 活跃 immediately");
  assert.equal(app.$("detail-id").textContent, "th-001");

  // In Done tab, right-click contextmenu shows 重新打开 and reopens cleanly back to 活跃.
  segButton(app, "done").click();
  await flush();
  cardOf(app, "th-002").querySelector(".sv-card-face").fire("contextmenu", { clientX: 180, clientY: 220 });
  const doneCtxBtn = ctxMenu.querySelector('[data-action="done"]');
  assert.equal(doneCtxBtn.dataset.done, "true");
  assert.match(doneCtxBtn.textContent, /重新打开/);
  doneCtxBtn.click();
  await flush();
  assert.deepEqual(board.dones.at(-1), { id: "th-002", done: false });
  assert.deepEqual(cardIds(app), ["th-003"], "reopened card leaves Done tab immediately");
});

test("page: touch left-swipe reveals Pin + Done tray, handles exclusive open/outside close/scroll lock, and full-swipe triggers Done", async () => {
  const touch = (x, y) => ({ clientX: x, clientY: y });
  const board = fakeBoard(pinSeed());
  const app = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, narrow: true, touch: true });
  await flush();

  const setCardWidths = (w = 390) => {
    Object.defineProperty(app.$("thread-list"), "clientWidth", { value: w, configurable: true });
    for (const c of app.$("thread-list").querySelectorAll(".sv-card")) {
      Object.defineProperty(c, "clientWidth", { value: w, configurable: true });
    }
  };
  setCardWidths(390);

  // 1. Vertical scroll drag must abort left-swipe and never call preventDefault.
  const c1 = cardOf(app, "th-001");
  const c1Face = c1.querySelector(".sv-card-face");
  c1Face.fire("touchstart", { touches: [touch(240, 200)] });
  const vEv = c1Face.fire("touchmove", { touches: [touch(236, 224)] });
  assert.equal(vEv.defaultPrevented, false);
  const hAfterV = c1Face.fire("touchmove", { touches: [touch(140, 226)] });
  assert.equal(hAfterV.defaultPrevented, false);
  c1Face.fire("touchend", { touches: [] });
  assert.equal(c1.dataset.swipeOpen, undefined);

  // 2. Right-swipe on a closed card is ignored completely.
  c1Face.fire("touchstart", { touches: [touch(100, 200)] });
  const rEv = c1Face.fire("touchmove", { touches: [touch(140, 201)] });
  assert.equal(rEv.defaultPrevented, false);
  c1Face.fire("touchend", { touches: [] });
  assert.equal(c1.dataset.swipeOpen, undefined);

  // 3. Moderate left-swipe opens Pin + Done tray and snaps to -144px.
  c1Face.fire("touchstart", { touches: [touch(300, 200)] });
  const lockLeft = c1Face.fire("touchmove", { touches: [touch(270, 202)] });
  assert.equal(lockLeft.defaultPrevented, true);
  assert.equal(c1.classList.contains("is-swiping"), true);
  c1Face.fire("touchmove", { touches: [touch(190, 203)] });
  app.flushRAF();
  assert.equal(c1.querySelector(".sv-card-body").style.transform, "translateX(-110px)");
  assert.equal(c1.dataset.swipeFull, undefined);
  c1Face.fire("touchend", { touches: [] });
  assert.equal(c1.classList.contains("is-swiping"), false);
  assert.equal(c1.dataset.swipeOpen, "true");
  assert.equal(c1.querySelector(".sv-card-body").style.transform, "translateX(-144px)");

  // Trailing synthetic click right after drag does not close the tray or navigate to detail.
  c1Face.click();
  assert.equal(c1.dataset.swipeOpen, "true");
  assert.equal(app.document.body.dataset.mobileView, "list");

  // 4. Starting to swipe card #2 automatically closes card #1 (only 1 open at a time).
  const c2 = cardOf(app, "th-002");
  const c2Face = c2.querySelector(".sv-card-face");
  c2Face.fire("touchstart", { touches: [touch(300, 280)] });
  assert.equal(c1.dataset.swipeOpen, undefined, "previous open card closes cleanly");
  assert.equal(c1.querySelector(".sv-card-body").style.transform, "");
  c2Face.fire("touchmove", { touches: [touch(200, 281)] });
  c2Face.fire("touchend", { touches: [] });
  assert.equal(c2.dataset.swipeOpen, "true");

  // 5. Clicking Pin inside card #2 swipe tray pins it and closes tray without opening detail.
  c2.querySelector(".sv-swipe-pin").click();
  await flush();
  assert.deepEqual(board.pins.at(-1), { id: "th-002", pinned: true });
  assert.deepEqual(cardIds(app), ["th-002", "th-001"]);
  assert.equal(app.document.body.dataset.mobileView, "list");
  assert.equal(cardOf(app, "th-002").dataset.swipeOpen, undefined);

  // 6. Clicking an open card's face (after suppress timer) closes the tray without opening detail.
  setCardWidths(390);
  const c2New = cardOf(app, "th-002");
  const c2NewFace = c2New.querySelector(".sv-card-face");
  c2NewFace.fire("touchstart", { touches: [touch(300, 200)] });
  c2NewFace.fire("touchmove", { touches: [touch(200, 200)] });
  c2NewFace.fire("touchend", { touches: [] });
  await app.runTimers(320);
  assert.equal(c2New.dataset.swipeOpen, "true");
  c2NewFace.click();
  assert.equal(c2New.dataset.swipeOpen, undefined);
  assert.equal(app.document.body.dataset.mobileView, "list");

  // 7. Dragging left all the way past fullThreshold sets swipeFull feedback and releasing immediately marks Done!
  c2NewFace.fire("touchstart", { touches: [touch(340, 200)] });
  c2NewFace.fire("touchmove", { touches: [touch(310, 200)] });
  c2NewFace.fire("touchmove", { touches: [touch(100, 201)] }); // dx = -240 <= -218 fullThreshold
  app.flushRAF();
  assert.equal(c2New.dataset.swipeFull, "true");
  assert.equal(c2New.querySelector(".sv-swipe-done-label").textContent, "松手 Done");
  c2NewFace.fire("touchend", { touches: [] });
  await flush();

  assert.deepEqual(board.dones.at(-1), { id: "th-002", done: true });
  assert.deepEqual(cardIds(app), ["th-001"], "full-swipe Done removes card from 活跃 immediately");
  assert.equal(app.document.body.dataset.mobileView, "list");
});

test("isIOSDevice and isSubmitKey switch iOS and iPadOS desktop mode to multiline Return-for-newline while keeping desktop Enter-to-send", () => {
  const cases = [
    {
      name: "iPhone UA",
      nav: { userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 17_4 like Mac OS X) AppleWebKit/605.1.15", platform: "iPhone", maxTouchPoints: 5 },
      wantIOS: true,
    },
    {
      name: "classic iPad UA",
      nav: { userAgent: "Mozilla/5.0 (iPad; CPU OS 16_0 like Mac OS X) AppleWebKit/605.1.15", platform: "iPad", maxTouchPoints: 5 },
      wantIOS: true,
    },
    {
      name: "iPadOS 13+ desktop Safari (MacIntel + maxTouchPoints > 1)",
      nav: { userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.4 Safari/605.1.15", platform: "MacIntel", maxTouchPoints: 5 },
      wantIOS: true,
    },
    {
      name: "iPadOS desktop UA with Macintosh + maxTouchPoints > 1 and blank platform",
      nav: { userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15", platform: "", maxTouchPoints: 5 },
      wantIOS: true,
    },
    {
      name: "macOS desktop (MacIntel + maxTouchPoints 0)",
      nav: { userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15", platform: "MacIntel", maxTouchPoints: 0 },
      wantIOS: false,
    },
    {
      name: "Linux desktop",
      nav: { userAgent: "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36", platform: "Linux x86_64", maxTouchPoints: 0 },
      wantIOS: false,
    },
  ];

  for (const c of cases) {
    const { core } = loadCoreWithParsingDOM({ navigator: c.nav });
    assert.equal(core.isIOSDevice(), c.wantIOS, `${c.name}: isIOSDevice()`);
    assert.equal(core.isSubmitKey({ key: "Enter" }), !c.wantIOS, `${c.name}: plain Enter submit`);
    assert.equal(core.isSubmitKey({ key: "Enter", metaKey: true }), true, `${c.name}: Cmd+Enter submits`);
    assert.equal(core.isSubmitKey({ key: "Enter", ctrlKey: true }), true, `${c.name}: Ctrl+Enter submits`);
    assert.equal(core.isSubmitKey({ key: "Enter", shiftKey: true }), false, `${c.name}: Shift+Enter never submits`);
    assert.equal(core.isSubmitKey({ key: "Enter", isComposing: true }), false, `${c.name}: IME never submits`);
  }
});

test("page: iPadOS desktop mode & iPhone preserve original UI while turning Return into newline and Send/Cmd+Enter into submit", async () => {
  const iosEnvs = [
    {
      name: "iPadOS desktop Safari",
      narrow: false,
      touch: true,
      platform: "MacIntel",
      userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.4 Safari/605.1.15",
      maxTouchPoints: 5,
    },
    {
      name: "iPhone",
      narrow: true,
      touch: true,
      platform: "iPhone",
      userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 17_4 like Mac OS X) AppleWebKit/605.1.15",
      maxTouchPoints: 5,
    },
  ];

  for (const env of iosEnvs) {
    // 1. Reply & New Thread composer keep original UI while Enter inserts newline.
    const board = fakeBoard();
    const app = loadSuperApp("super.js", { html: pageBodyHTML(), fetch: board.fetch, ...env });
    await flush();
    cardOf(app, "th-001").click();
    await flush();

    assert.equal(app.document.body.dataset.multilineComposer, undefined, `${env.name}: no visual UI attribute`);
    const replyInput = app.$("reply-input");
    const replySend = app.$("reply-send-btn");
    assert.equal(replyInput.attributes.rows, "1");
    assert.equal(replyInput.attributes.enterkeyhint, "enter");
    assert.equal(replyInput.attributes.placeholder, "回复 Super…");
    assert.equal(replySend.attributes.title, "发送（Enter）");
    assert.equal(replyInput.style.height, "36px", `${env.name}: default 1-row height preserved (22+4+10)`);

    // Plain Enter must NOT submit or preventDefault
    replyInput.value = "第一行";
    replyInput.fire("input");
    const enterEv = replyInput.fire("keydown", { key: "Enter" });
    assert.equal(enterEv.defaultPrevented, false, `${env.name}: plain Enter stays newline`);
    await flush();
    assert.equal(board.replies.length, 0);

    // Cmd+Enter with external keyboard still submits
    const cmdEv = replyInput.fire("keydown", { key: "Enter", metaKey: true });
    assert.equal(cmdEv.defaultPrevented, true, `${env.name}: Cmd+Enter submits`);
    await flush();
    assert.equal(board.replies.length, 1);

    // Clicking Send button submits
    replyInput.value = "点按钮发送\n第二行";
    replyInput.fire("input");
    app.$("reply-form").fire("submit");
    await flush();
    assert.equal(board.replies.length, 2);

    // Modal new-thread composer keeps original rows="1"/title, updates enterkeyhint="enter", Return=newline, Ctrl+Enter=submit
    app.$("new-thread-btn").click();
    const newText = app.$("compose-host").querySelector(".sv-new-text");
    const newSend = app.$("compose-host").querySelector(".sv-new-send");
    assert.equal(newText.attributes.rows, "1");
    assert.equal(newText.attributes.enterkeyhint, "enter");
    assert.equal(newText.attributes.placeholder, "输入你想让 Super 处理的事…");
    assert.equal(newSend.attributes.title, "发送（Enter）");
    newText.value = "多行任务";
    newText.fire("input");
    assert.equal(newText.style.height, "36px", `${env.name}: default 1-row new-thread height preserved`);
    assert.equal(newText.fire("keydown", { key: "Enter" }).defaultPrevented, false);
    assert.equal(board.posts.length, 0);
    assert.equal(newText.fire("keydown", { key: "Enter", ctrlKey: true }).defaultPrevented, true);
    await flush();
    assert.equal(board.posts.length, 1);

    // 2. Empty-state direct compose hub keeps original UI and uses Enter as newline
    const emptyBoard = fakeBoard([]);
    const emptyApp = loadSuperApp("super.js", { html: pageBodyHTML(), fetch: emptyBoard.fetch, ...env });
    await flush();
    const emptyBody = emptyApp.$("empty-body-input");
    assert.equal(emptyBody.attributes.rows, "2");
    assert.equal(emptyBody.attributes.enterkeyhint, "enter");
    assert.equal(emptyApp.$("empty-send-btn").attributes.title, "发送（Enter）");
    emptyBody.value = "空状态多行内容";
    emptyBody.fire("input");
    assert.equal(emptyBody.style.height, "36px");
    assert.equal(emptyBody.fire("keydown", { key: "Enter" }).defaultPrevented, false);
    assert.equal(emptyBoard.posts.length, 0);
    assert.equal(emptyBody.fire("keydown", { key: "Enter", metaKey: true }).defaultPrevented, true);
    await flush();
    assert.equal(emptyBoard.posts.length, 1);
  }
});

// ---------------------------------------------------------------------------
// Batch 1C (P0-1 .. P0-5) regression tests.
// ---------------------------------------------------------------------------

test("P0-2: Markdown ReDoS inputs stay linear (< 150ms) and 4,000 nested blockquotes cap recursion safely", () => {
  const {
    renderSafeMarkdown,
    renderInline,
    renderSafeRichText,
    extractReportPaths,
    matchFenceStart,
    MAX_QUOTE_DEPTH,
  } = require("./super-core.js");

  const measure = (fn) => {
    const t0 = performance.now();
    const res = fn();
    return { res, ms: performance.now() - t0 };
  };

  // 1. Backtick fence ReDoS payload: "```" + " ".repeat(4000) + "`"
  const badFence = "```" + " ".repeat(4000) + "`";
  const fenceCheck = measure(() => matchFenceStart(badFence));
  assert.equal(fenceCheck.res, null, "backtick in fence info string is rejected");
  assert.ok(fenceCheck.ms < 50, `matchFenceStart took ${fenceCheck.ms.toFixed(2)}ms`);

  const fenceMd = measure(() => renderSafeMarkdown(badFence));
  assert.ok(fenceMd.ms < 150, `renderSafeMarkdown(badFence) took ${fenceMd.ms.toFixed(2)}ms`);
  assert.doesNotMatch(fenceMd.res, /<div class="sv-code"/);

  const fenceReports = measure(() => extractReportPaths(badFence));
  assert.ok(fenceReports.ms < 150, `extractReportPaths(badFence) took ${fenceReports.ms.toFixed(2)}ms`);

  // 2. Unclosed bracket link ReDoS payloads
  for (const payload of ["[".repeat(60000), "[a ".repeat(20000), "[a](".repeat(20000)]) {
    const inlineRun = measure(() => renderInline(payload));
    assert.ok(inlineRun.ms < 150, `renderInline(${payload.slice(0, 6)}...) took ${inlineRun.ms.toFixed(2)}ms`);
    const repRun = measure(() => extractReportPaths(payload));
    assert.ok(repRun.ms < 150, `extractReportPaths(${payload.slice(0, 6)}...) took ${repRun.ms.toFixed(2)}ms`);
  }

  // 3. Trailing ")" URL punctuation ReDoS payload
  const parensUrl = "https://example.com/path" + ")".repeat(4000);
  const richRun = measure(() => renderSafeRichText(parensUrl));
  assert.ok(richRun.ms < 150, `renderSafeRichText(4000 parens) took ${richRun.ms.toFixed(2)}ms`);
  assert.match(richRun.res, /href="https:\/\/example\.com\/path"/);

  // 4. ATX heading trailing '#' linear trimming (no regex backtracking)
  const headingPayload = "## " + "word ".repeat(3000) + "#".repeat(3000);
  const headingRun = measure(() => renderSafeMarkdown(headingPayload));
  assert.ok(headingRun.ms < 150, `renderSafeMarkdown(heading) took ${headingRun.ms.toFixed(2)}ms`);
  assert.equal(renderSafeMarkdown("## Title ##  "), "<h2>Title</h2>");
  assert.equal(renderSafeMarkdown("## C#"), "<h2>C#</h2>");

  // 5. 4,000 nested blockquotes must not throw RangeError and cap depth at MAX_QUOTE_DEPTH
  const deepQuote = "> ".repeat(4000) + "deepest-leaf";
  const quoteRun = measure(() => renderSafeMarkdown(deepQuote));
  assert.ok(quoteRun.ms < 150, `renderSafeMarkdown(4000 quotes) took ${quoteRun.ms.toFixed(2)}ms`);
  assert.match(quoteRun.res, /deepest-leaf/);
  const blockquoteCount = (quoteRun.res.match(/<blockquote>/g) || []).length;
  assert.equal(blockquoteCount, MAX_QUOTE_DEPTH, `blockquote nesting capped at ${MAX_QUOTE_DEPTH}`);

  // 6. Valid markdown links & fences still render identically
  assert.match(renderInline("[a]( [b](https://example.com/x))"), /<a href="https:\/\/example\.com\/x"/);
  assert.match(renderSafeMarkdown("```js\nconst x = 1;\n```"), /data-lang="js"/);
  assert.match(renderSafeMarkdown("~~~sh\necho hi\n~~~"), /data-lang="sh"/);
});

test("P0-1: apply*Result keeps summary threads message-free and page preserves 40-message pagination across /read, /reply, /retry", async () => {
  const { applyReadResult, applyReplyResult, applyRetryResult } = require("./super-core.js");

  // Unit: summary threads stay message-free even if mutation payload includes full messages.
  const summaryList = [{
    id: "th-s",
    title: "长会话",
    working: false,
    done: false,
    msg_count: 100,
    unread_count: 2,
    latest_msg_id: "m-100",
    preview: { text: "最新", role: "super" },
  }];
  const fullPayloadThread = {
    id: "th-s",
    title: "长会话",
    working: true,
    done: false,
    read_msg_id: "m-100",
    messages: [
      { id: "m-099", role: "user", text: "请求", delivered: false },
      { id: "m-100", role: "super", text: "最新" },
    ],
  };
  const rRead = applyReadResult(summaryList, "th-s", { thread: fullPayloadThread, read_msg_id: "m-100" });
  assert.equal("messages" in rRead.threads[0], false, "applyReadResult strips messages from summary entry");
  assert.equal(rRead.threads[0].read_msg_id, "m-100");
  const rReply = applyReplyResult(summaryList, "th-s", { thread: fullPayloadThread });
  assert.equal("messages" in rReply.threads[0], false, "applyReplyResult strips messages from summary entry");
  assert.equal(rReply.threads[0].pending_count, 1);
  const rRetry = applyRetryResult(summaryList, "th-s", { thread: fullPayloadThread });
  assert.equal("messages" in rRetry.threads[0], false, "applyRetryResult strips messages from summary entry");

  // Page: 100-message thread paginated to 40 stays paginated across /read, /reply, /retry.
  const allMsgs = [];
  for (let i = 1; i <= 100; i += 1) {
    const id = `m-${String(i).padStart(3, "0")}`;
    if (i === 99) {
      allMsgs.push({ id, role: "user", text: "失败的消息", ts: "2026-12-04T01:39:00Z", delivered: false, delivery_error: "Super 忙碌" });
    } else {
      allMsgs.push({
        id,
        role: i === 1 ? "user" : "super",
        text: `消息 ${i}`,
        ts: `2026-12-04T01:${String(Math.floor(i / 60)).padStart(2, "0")}:${String(i % 60).padStart(2, "0")}Z`,
        ...(i === 1 ? { delivered: true } : {}),
      });
    }
  }
  let readMark = "m-098";
  let detailFetches = 0;
  let lastDetailInm = "";
  const makeSummary = () => ({
    id: "th-pag",
    title: "分页长会话",
    working: false,
    done: false,
    source: "看板",
    updated_at: allMsgs.at(-1).ts,
    read_msg_id: readMark,
    msg_count: allMsgs.length,
    unread_count: readMark === allMsgs.at(-1).id ? 0 : 1,
    first_unread_id: readMark === allMsgs.at(-1).id ? "" : "m-100",
    latest_msg_id: allMsgs.at(-1).id,
    failed_count: allMsgs.filter((m) => m.delivery_error).length,
    pending_count: allMsgs.filter((m) => m.role === "user" && m.delivered === false && !m.delivery_error).length,
    preview: { text: allMsgs.at(-1).text, role: allMsgs.at(-1).role },
  });

  const fetchImpl = async (url, opts = {}) => {
    const parsed = new URL(url, ORIGIN);
    if (parsed.pathname === "/api/quota" || parsed.pathname === "/api/super/config") {
      return jsonResponse(404, { error: "not found" });
    }
    if (parsed.pathname === "/api/threads") {
      return jsonResponse(200, {
        summary: true,
        threads: [makeSummary()],
        counts: { active: 1, working: 0, done: 0, total: 1, unread: readMark === allMsgs.at(-1).id ? 0 : 1 },
        done_total: 0,
        has_more: false,
      });
    }
    if (parsed.pathname === "/api/threads/th-pag" && (!opts.method || opts.method === "GET")) {
      detailFetches += 1;
      lastDetailInm = opts.headers?.["If-None-Match"] || "";
      const slice = allMsgs.slice(-40);
      return {
        ok: true,
        status: 200,
        headers: { get: (k) => (k.toLowerCase() === "etag" ? '"det-v1"' : "application/json") },
        json: async () => ({
          thread: { ...makeSummary(), messages: slice },
          msg_total: allMsgs.length,
          has_more: allMsgs.length > 40,
          remaining: allMsgs.length - 40,
          next_before: slice[0].id,
          unread_count: readMark === allMsgs.at(-1).id ? 0 : 1,
          first_unread_id: readMark === allMsgs.at(-1).id ? "" : "m-100",
          latest_msg_id: allMsgs.at(-1).id,
        }),
      };
    }
    if (parsed.pathname === "/api/threads/th-pag/read" && opts.method === "POST") {
      readMark = JSON.parse(opts.body).message_id;
      return jsonResponse(200, {
        ok: true,
        thread_id: "th-pag",
        read_msg_id: readMark,
        // Even if server sends full messages array, client must preserve pagination!
        thread: { ...makeSummary(), messages: allMsgs.slice() },
        counts: { active: 1, working: 0, done: 0, total: 1, unread: 0 },
      });
    }
    if (parsed.pathname === "/api/threads/th-pag/reply" && opts.method === "POST") {
      const body = JSON.parse(opts.body);
      const msg = { id: "m-101", role: "user", text: body.text, ts: "2026-12-04T02:00:00Z", delivered: false };
      allMsgs.push(msg);
      readMark = msg.id;
      return jsonResponse(200, {
        ok: true,
        thread_id: "th-pag",
        message: msg,
        msg_total: allMsgs.length,
        thread: makeSummary(),
        counts: { active: 1, working: 1, done: 0, total: 1, unread: 0 },
      });
    }
    if (parsed.pathname === "/api/threads/th-pag/retry" && opts.method === "POST") {
      const target = allMsgs.find((m) => m.id === "m-099");
      delete target.delivery_error;
      target.retried_at = "2026-12-04T02:01:00Z";
      return jsonResponse(200, {
        ok: true,
        thread_id: "th-pag",
        retried: true,
        message: { ...target },
        thread: makeSummary(),
        counts: { active: 1, working: 1, done: 0, total: 1, unread: 0 },
      });
    }
    return jsonResponse(404, { error: "not found" });
  };

  const app = loadSuperApp("super.js", { html: pageBodyHTML(), fetch: fetchImpl });
  await flush();
  await flush();
  assert.equal(detailFetches, 1);

  // 1. Click card to trigger POST /read: stays paginated at 40 messages with remaining 60.
  cardOf(app, "th-pag").click();
  await flush();
  await flush();
  assert.equal(app.$("detail-messages").querySelectorAll("article.sv-msg").length, 40, "POST /read keeps 40 messages");
  assert.match(app.$("detail-messages").querySelector(".sv-stream-more").textContent, /还有 60 条/);

  // 2. Reply appends 1 message (now 41) while keeping remaining 60 untouched.
  app.$("reply-input").value = "补充回复";
  app.$("reply-input").fire("input");
  app.$("reply-form").fire("submit");
  await flush();
  await flush();
  const afterReply = app.$("detail-messages").querySelectorAll("article.sv-msg");
  assert.equal(afterReply.length, 41, "POST /reply appends 1 message without collapsing pagination");
  assert.equal(afterReply[0].dataset.id, "m-061");
  assert.equal(afterReply[40].dataset.id, "m-101");
  assert.match(app.$("detail-messages").querySelector(".sv-stream-more").textContent, /还有 60 条/);

  // 3. Retry patches m-099 in place while keeping 41 messages and remaining 60 untouched.
  const retryBtn = app.$("detail-messages").querySelector('button[data-retry="m-099"]');
  assert.ok(retryBtn, "failed m-099 retry button present");
  retryBtn.click();
  await flush();
  await flush();
  const afterRetry = app.$("detail-messages").querySelectorAll("article.sv-msg");
  assert.equal(afterRetry.length, 41, "POST /retry keeps paginated window length");
  assert.equal(app.$("detail-messages").querySelector('button[data-retry="m-099"]'), null, "m-099 error cleared in place");
  assert.match(app.$("detail-messages").querySelector(".sv-stream-more").textContent, /还有 60 条/);
  void lastDetailInm;
});

test("P0-3: AbortController timeout & manual refresh unblock stuck fetchThreads, online/pageshow catch up, and super-entry.js guards timeouts & hide", async () => {
  const abortedSignals = [];
  let mode = "ok";
  let threadGets = 0;

  const fetchImpl = (url, opts = {}) => {
    const parsed = new URL(url, ORIGIN);
    if (parsed.pathname === "/api/quota" || parsed.pathname === "/api/super/config") {
      return Promise.resolve(jsonResponse(404, { error: "not found" }));
    }
    if (parsed.pathname === "/api/threads") {
      threadGets += 1;
      assert.ok(opts.signal, "fetchThreads passes AbortSignal");
      if (mode === "stall") {
        return new Promise((_, reject) => {
          opts.signal.addEventListener("abort", () => {
            abortedSignals.push("threads");
            const err = new Error("aborted");
            err.name = "AbortError";
            reject(err);
          }, { once: true });
        });
      }
      return Promise.resolve(jsonResponse(200, {
        threads: [{ id: "th-1", title: `同步 #${threadGets}`, working: false, done: false, updated_at: "2026-12-04T02:00:00Z", messages: [] }],
        counts: { active: 1, working: 0, done: 0, total: 1, unread: 0 },
      }));
    }
    return Promise.resolve(jsonResponse(404, {}));
  };

  const app = loadSuperApp("super.js", { html: pageBodyHTML(), fetch: fetchImpl, abortController: AbortController });
  await flush();
  assert.equal(app.$("sync-status").dataset.state, "ok");
  assert.equal(threadGets, 1);

  // Case A: Stalled poll times out after 10s, sets error, and next poll recovers.
  mode = "stall";
  const stalledPoll = app.poll();
  assert.equal(threadGets, 2);
  assert.equal(app.pendingTimers(10000), 1, "10s fetch timeout armed");
  await app.runTimers(10000);
  await stalledPoll;
  await flush();
  assert.equal(abortedSignals.length, 1, "timeout aborted stuck fetch signal");
  assert.equal(app.$("sync-status").dataset.state, "error");

  mode = "ok";
  await app.poll();
  assert.equal(app.$("sync-status").dataset.state, "ok", "next poll recovers after timeout");

  // Case B: Topbar refresh button next to Terminal link is removed.
  assert.equal(app.$("refresh-btn"), null, "topbar refresh button next to terminal link is removed");

  // Case C: Hiding document aborts in-flight poll; online & bfcache pageshow trigger catch-up.
  mode = "stall";
  const hiddenStuck = app.poll();
  const abortsBeforeHide = abortedSignals.length;
  await app.setHidden(true);
  await hiddenStuck;
  assert.equal(abortedSignals.length, abortsBeforeHide + 1, "document.hidden aborted in-flight poll");
  assert.equal(app.pendingTimers(3500), 0, "poll timer paused while hidden");

  mode = "ok";
  await app.setHidden(false);
  const getsAfterShow = threadGets;
  app.emit("online", { type: "online" });
  await flush();
  assert.equal(threadGets, getsAfterShow + 1, "online event triggers catch-up fetch");
  app.emit("pageshow", { type: "pageshow", persisted: true });
  await flush();
  assert.equal(threadGets, getsAfterShow + 2, "persisted pageshow triggers catch-up fetch");

  // Case D: super-entry.js aborts /api/counts on 10s timeout and on document.hidden.
  const entryTimeouts = new Map();
  let entryTid = 0;
  let entryAborts = 0;
  let entryMode = "stall";
  let entryCountsCalls = 0;
  const entryDocListeners = {};
  const entryWinListeners = {};
  const badgeEl = { textContent: "", hidden: true };
  const hostEl = { dataset: {}, querySelector: () => badgeEl };
  const entryDoc = {
    hidden: false,
    activeElement: null,
    body: {},
    getElementById: (id) => (id === "desktop-panel-button" ? hostEl : null),
    addEventListener: (t, fn) => { (entryDocListeners[t] ||= []).push(fn); },
  };
  const entryWin = {
    AbortController,
    location: { assign() {}, replace() {} },
    addEventListener: (t, fn) => { (entryWinListeners[t] ||= []).push(fn); },
    setInterval: () => 1,
    setTimeout: (fn, ms) => { entryTid += 1; entryTimeouts.set(entryTid, { fn, ms }); return entryTid; },
    clearTimeout: (id) => { entryTimeouts.delete(id); },
  };
  const entryFetch = (url, opts = {}) => {
    entryCountsCalls += 1;
    assert.equal(url, "/api/counts");
    assert.ok(opts.signal, "super-entry.js passes AbortSignal");
    if (entryMode === "stall") {
      return new Promise((_, reject) => {
        opts.signal.addEventListener("abort", () => {
          entryAborts += 1;
          reject(new Error("aborted"));
        }, { once: true });
      });
    }
    return Promise.resolve({
      ok: true,
      status: 200,
      headers: { get: (k) => (k.toLowerCase() === "content-type" ? "application/json" : '"c-1"') },
      json: async () => ({ counts: { unread: 4 } }),
    });
  };
  const entryCtx = { window: entryWin, document: entryDoc, fetch: entryFetch, console, AbortController };
  vm.createContext(entryCtx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "../../terminal/web/super-entry.js"), "utf8"), entryCtx);
  assert.equal(entryCountsCalls, 1);
  // Fire 10s timeout -> aborts and clears inflight
  for (const [id, t] of [...entryTimeouts]) {
    if (t.ms === 10000) { entryTimeouts.delete(id); t.fn(); }
  }
  await flush();
  assert.equal(entryAborts, 1, "super-entry.js 10s timeout aborts stuck /api/counts");

  // Start another stalled poll, then hide document -> aborts immediately
  for (const fn of entryDocListeners.visibilitychange || []) fn();
  assert.equal(entryCountsCalls, 2);
  entryDoc.hidden = true;
  for (const fn of entryDocListeners.visibilitychange || []) fn();
  await flush();
  assert.equal(entryAborts, 2, "super-entry.js aborts in-flight /api/counts when hidden");

  // Resume visible -> recovers and updates unread badge
  entryMode = "ok";
  entryDoc.hidden = false;
  for (const fn of entryDocListeners.visibilitychange || []) fn();
  await flush();
  assert.equal(badgeEl.textContent, "4");
  assert.equal(badgeEl.hidden, false);
});

test("P0-4: /api/quota independent polling, GET /api/threads?quota=0, disk-to-disk drift fix, and renderStream WeakMap + midnight in-place time update", async () => {
  const baseNow = Date.parse("2026-12-04T08:00:00Z");
  const seenThreadUrls = [];
  const quotaReqs = [];
  let configCalls = 0;
  let quotaEtag = '"q-v1"';
  let quotaPct = 88;
  let quotaEmpty = false;
  let diskProfile = { kind: "agy", model: "gemini-2.5-pro", effort: "high" };

  const fetchImpl = async (url, opts = {}) => {
    const parsed = new URL(url, ORIGIN);
    if (parsed.pathname === "/api/threads") {
      seenThreadUrls.push(String(url));
      assert.equal(parsed.searchParams.get("quota"), "0", "threads list requests quota=0");
      return jsonResponse(200, {
        threads: [{ id: "th-1", title: "常规会话", working: false, done: false, updated_at: "2026-12-04T07:59:00Z", messages: [] }],
        counts: { active: 1, working: 0, done: 0, total: 1, unread: 0 },
        super_profile: diskProfile,
      });
    }
    if (parsed.pathname === "/api/quota") {
      const inm = opts.headers?.["If-None-Match"] || "";
      quotaReqs.push({ inm });
      if (inm && inm === quotaEtag) {
        return { ok: false, status: 304, headers: { get: () => quotaEtag }, json: async () => { throw new Error("304"); } };
      }
      return {
        ok: true,
        status: 200,
        headers: { get: (k) => (k.toLowerCase() === "etag" ? quotaEtag : "application/json") },
        json: async () => (quotaEmpty ? {} : {
          statusline: {
            slot: "slot-a",
            model: "Gemini 2.5 Pro",
            ctx_pct: 30,
            quota_5h_pct: quotaPct,
            quota_week_pct: 60,
            updated_at: new Date(baseNow).toISOString(),
          },
          super_profile: diskProfile,
        }),
      };
    }
    if (parsed.pathname === "/api/super/config") {
      configCalls += 1;
      return jsonResponse(200, {
        agent_name: "super",
        configured: { kind: "agy", model: "gemini-2.5-pro", effort: "high" },
        // Deliberately formatted differently from disk super_profile (suffix vs separate effort):
        // must NOT trigger a 3.5s drift loop!
        runtime: { alive: true, status: "idle", kind: "agy", model: "gemini-2.5-pro-high", effort: "" },
        options: { kinds: ["agy", "claude"], models_by_kind: { agy: ["gemini-2.5-pro-high"], claude: ["opus"] }, efforts_by_kind: { agy: [""], claude: ["max"] } },
      });
    }
    return jsonResponse(404, {});
  };

  const app = loadSuperApp("super.js", { html: pageBodyHTML(), fetch: fetchImpl });
  await flush();
  await flush();

  assert.ok(seenThreadUrls.length >= 1);
  assert.equal(quotaReqs.length, 1, "fetches /api/quota once on boot");
  assert.equal(configCalls, 1, "fetches /api/super/config once on boot");
  const bar = app.$("super-statusline");
  assert.equal(bar.hidden, false);
  assert.match(bar.innerHTML, /88%/);

  // Repeated 3.5s thread polls with unchanged disk super_profile must NOT re-trigger /api/super/config
  // and must NOT wipe latestQuota when /api/threads?quota=0 omits quota fields.
  await app.poll();
  await app.poll();
  assert.equal(configCalls, 1, "no drift loop despite runtime/disk format difference");
  assert.equal(bar.hidden, false, "threads?quota=0 never wipes /api/quota state");
  assert.match(bar.innerHTML, /88%/);

  // Changing disk super_profile on server triggers /api/super/config ONCE (not on subsequent polls).
  diskProfile = { kind: "claude", model: "opus", effort: "max" };
  await app.poll();
  assert.equal(configCalls, 2, "real disk super_profile change triggers one config refresh");
  await app.poll();
  assert.equal(configCalls, 2, "subsequent poll with same new disk profile does not loop");

  // 15s quota timer sends If-None-Match and handles 304, then picks up updated ETag.
  await app.runTimers(15000);
  assert.equal(quotaReqs.length, 2);
  assert.equal(quotaReqs[1].inm, '"q-v1"');

  // Opening quota popover within 15s cooldown skips redundant /api/quota fetch.
  const quotaBeforePop = quotaReqs.length;
  bar.click();
  await flush();
  assert.equal(quotaReqs.length, quotaBeforePop, "popover respects 15s cooldown");
  bar.click(); // close

  // After advancing > 15s, opening popover fetches fresh /api/quota.
  quotaEtag = '"q-v2"';
  quotaPct = 64;
  app.advance(16000);
  bar.click();
  await flush();
  assert.equal(quotaReqs.length, quotaBeforePop + 1, "popover refreshes /api/quota after cooldown");
  assert.match(bar.innerHTML, /64%/);

  // Empty {} from /api/quota clears quota snapshots cleanly (matching Go serveSuperQuota).
  quotaEtag = '"q-v3"';
  quotaEmpty = true;
  await app.runTimers(15000);
  assert.doesNotMatch(bar.innerHTML, /64%/, "empty /api/quota payload clears stale statusline");

  // renderStream: stores signatures in WeakMap (no data-sig JSON in DOM) and updates .sv-msg-time in place across midnight.
  const { core, container } = loadBoardDOM();
  const ctx = { openReports: new Set(), loadReport: async () => {}, now: Date.parse("2026-12-03T15:59:00Z") };
  const thread = {
    id: "th-wm",
    messages: [
      { id: "m-1", role: "super", text: "很长的正文 ".repeat(200), ts: "2026-12-03T15:00:00Z" },
      { id: "m-2", role: "user", text: "收到", ts: "2026-12-03T15:30:00Z", delivered: true },
    ],
  };
  core.renderStream(container, thread, ctx);
  const msgNodes = container.querySelectorAll("article.sv-msg");
  assert.equal(msgNodes.length, 2);
  for (const child of container.children) {
    assert.equal(child.dataset.sig, undefined, "no full JSON data-sig attribute on stream DOM nodes");
  }
  const time1 = msgNodes[0].querySelector(".sv-msg-time");
  const time2 = msgNodes[1].querySelector(".sv-msg-time");
  assert.equal(time1.textContent, "23:00");
  assert.equal(time2.textContent, "23:30");

  // Roll over Beijing midnight: DOM nodes MUST be reused while .sv-msg-time updates in place.
  core.renderStream(container, thread, { ...ctx, now: Date.parse("2026-12-04T01:00:00Z") });
  const msgNodesAfter = container.querySelectorAll("article.sv-msg");
  assertSameNode(msgNodesAfter[0], msgNodes[0], "midnight rollover reuses super message DOM node");
  assertSameNode(msgNodesAfter[1], msgNodes[1], "midnight rollover reuses user message DOM node");
  assert.equal(time1.textContent, "12-03 23:00");
  assert.equal(time2.textContent, "12-03 23:30");
});

test("P0-5: syncViewport dirty cache skips unchanged CSS writes, rAF preserves focus timers, and ignores non-editable focus", async () => {
  const board = fakeBoard();
  const app = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    bodyData: { mobileView: "list" },
    fetch: board.fetch,
    narrow: true,
    touch: true,
    standalone: true,
    innerHeight: 852,
    visualViewport: { width: 393, height: 852, offsetTop: 0, offsetLeft: 0, scale: 1 },
  });
  await flush();

  let setWrites = 0;
  let removeWrites = 0;
  const origSet = app.document.documentElement.style.setProperty;
  const origRemove = app.document.documentElement.style.removeProperty;
  app.document.documentElement.style.setProperty = (k, v) => { setWrites += 1; return origSet(k, v); };
  app.document.documentElement.style.removeProperty = (k) => { removeWrites += 1; return origRemove(k); };

  // 1. Unchanged viewport events perform ZERO root CSS variable writes.
  app.emit("scroll", { type: "scroll" });
  app.emit("focus", { type: "focus" });
  app.vv.emit("resize");
  app.vv.emit("scroll");
  app.flushRAF();
  assert.equal(setWrites, 0, "no setProperty when viewport unchanged");
  assert.equal(removeWrites, 0, "no removeProperty when viewport unchanged");

  // 2. Non-editable focusin/focusout (buttons, cards) schedules ZERO viewport timers.
  const themeBtn = app.$("theme-toggle-btn");
  app.docEmit("focusin", { target: themeBtn });
  app.docEmit("focusout", { target: themeBtn });
  assert.equal(app.pendingTimers(80), 0, "non-editable focus ignores 80ms timer");
  assert.equal(app.pendingTimers(240), 0, "non-editable focus ignores 240ms timer");
  assert.equal(app.pendingTimers(420), 0, "non-editable focus ignores 420ms timer");

  // 3. Editable focusin schedules 80/240/420ms timers, and rapid visualViewport resize/scroll
  //    coalesce into rAF WITHOUT clearing those settle timers.
  const replyInput = app.$("reply-input");
  replyInput.focus();
  app.docEmit("focusin", { target: replyInput });
  assert.equal(app.pendingTimers(240), 1);
  assert.equal(app.pendingTimers(420), 1);

  app.vv.height = 472.8;
  app.vv.emit("resize");
  app.vv.emit("scroll");
  assert.equal(app.pendingTimers(240), 1, "vv resize/scroll never cancels 240ms focus settle timer");
  assert.equal(app.pendingTimers(420), 1, "vv resize/scroll never cancels 420ms focus settle timer");
  assert.equal(setWrites, 0, "writes deferred until single rAF");
  app.flushRAF();
  assert.equal(app.rootProps["--sv-vh"], "472px");
  const writesAfterOpen = setWrites;
  assert.ok(writesAfterOpen > 0);

  // 4. Sub-pixel fluctuation that produces identical rounded/floored values skips ALL CSS writes.
  app.vv.height = 472.1;
  app.vv.emit("resize");
  app.flushRAF();
  assert.equal(setWrites, writesAfterOpen, "identical computed px values skip CSS writes");
  assert.equal(removeWrites, 0);
});

test("Batch 2C P1-1/P1-7/P1-8: doneLimit resets on search clear/empty, adaptive polling backoff & focus wakeup, and zero redundant detail refetches", async () => {
  const listCalls = [];
  const detailCalls = [];
  let failList = false;
  let return304 = false;
  let workingFlag = true;
  let pinnedFlag = false;
  let doneFlag = false;
  let pendingCount = 0;
  let readMsgId = "";

  const makeSummary = () => ({
    id: "th-001",
    title: "核心任务",
    working: workingFlag,
    done: doneFlag,
    pinned: pinnedFlag,
    source: "看板",
    summary: "最新状态",
    msg_count: 2,
    latest_msg_id: "m-002",
    read_msg_id: readMsgId,
    unread_count: readMsgId === "m-002" ? 0 : 1,
    pending_count: pendingCount,
    failed_count: 0,
    updated_at: "2026-12-05T01:00:00Z",
  });

  const makeThread2 = () => ({
    id: "th-002",
    title: "缓存未读线程",
    working: false,
    done: false,
    pinned: false,
    source: "看板",
    summary: "第二条",
    msg_count: 1,
    latest_msg_id: "m-010",
    read_msg_id: "",
    unread_count: 1,
    pending_count: 0,
    failed_count: 0,
    updated_at: "2026-12-05T00:30:00Z",
  });

  const fetchImpl = async (url, opts = {}) => {
    const parsed = new URL(url, ORIGIN);
    if (parsed.pathname === "/api/quota" || parsed.pathname === "/api/super/config") {
      return jsonResponse(404, {});
    }
    if (parsed.pathname === "/api/threads") {
      listCalls.push({ url: parsed.pathname + parsed.search, inm: opts.headers?.["If-None-Match"] || "" });
      if (failList) return textResponse(503, "unavailable");
      if (return304) return { ok: false, status: 304, headers: { get: () => "" } };
      return {
        ok: true,
        status: 200,
        headers: { get: (k) => (k.toLowerCase() === "etag" ? `"list-${workingFlag}-${pinnedFlag}-${doneFlag}-${pendingCount}-${readMsgId}"` : "application/json") },
        json: async () => ({
          summary: true,
          threads: [makeSummary(), makeThread2()],
          counts: { active: doneFlag ? 1 : 2, working: workingFlag ? 1 : 0, done: doneFlag ? 21 : 20, total: 22, unread: readMsgId === "m-002" ? 1 : 2 },
          done_total: 25,
          done_remaining: 5,
          has_more: true,
        }),
      };
    }
    if (parsed.pathname === "/api/threads/th-001") {
      detailCalls.push(parsed.pathname + parsed.search);
      return jsonResponse(200, {
        thread: {
          ...makeSummary(),
          messages: [
            { id: "m-001", role: "user", text: "hi", ts: "2026-12-05T00:50:00Z", delivered: true },
            { id: "m-002", role: "super", text: "ok", ts: "2026-12-05T01:00:00Z" },
          ],
        },
        msg_total: 2,
        has_more: false,
        remaining: 0,
        next_before: "",
        latest_msg_id: "m-002",
        first_unread_id: readMsgId === "m-002" ? "" : "m-002",
      });
    }
    if (parsed.pathname === "/api/threads/th-002") {
      detailCalls.push(parsed.pathname + parsed.search);
      return jsonResponse(200, {
        thread: {
          ...makeThread2(),
          messages: [{ id: "m-010", role: "super", text: "unread", ts: "2026-12-05T00:30:00Z" }],
        },
        msg_total: 1,
        has_more: false,
        remaining: 0,
        next_before: "",
        latest_msg_id: "m-010",
        first_unread_id: "m-010",
      });
    }
    if (parsed.pathname === "/api/threads/th-002/read") {
      return jsonResponse(200, {
        ok: true,
        thread: { ...makeThread2(), read_msg_id: "m-010", unread_count: 0, first_unread_id: "" },
        counts: { active: 2, working: 0, done: 20, total: 22, unread: 0 },
      });
    }
    return jsonResponse(404, {});
  };

  const app = loadSuperApp("super.js", { html: pageBodyHTML(), fetch: fetchImpl });
  await flush();
  await flush();

  // 1. Working board polls at 3500ms.
  assert.equal(app.pendingTimers(3500), 1, "active working board schedules 3500ms poll");
  assert.equal(detailCalls.length, 1, "initial detail fetched once for th-001");

  // 2. Pin / Done / Working / Read toggles change NONE of summaryFingerprint -> ZERO redundant detail refetches!
  workingFlag = false;
  pinnedFlag = true;
  doneFlag = true;
  readMsgId = "m-002";
  await app.poll();
  assert.equal(detailCalls.length, 1, "Pin/Done/Working/Read toggle triggers ZERO detail refetches");

  // Idle focused desktop now schedules at 12000ms (not 3500ms).
  assert.equal(app.pendingTimers(3500), 0);
  assert.equal(app.pendingTimers(12000), 1, "idle focused desktop schedules 12000ms poll");

  // 3. 304 Not Modified never refetches cached detail even when pending_count > 0.
  doneFlag = false;
  pendingCount = 1;
  await app.poll(); // 200 OK with pending_count=1 -> refetches detail once + switches back to 3500ms!
  assert.equal(detailCalls.length, 2);
  assert.equal(app.pendingTimers(3500), 1, "pending_count > 0 polls at 3500ms");

  return304 = true;
  await app.poll();
  assert.equal(detailCalls.length, 2, "304 Not Modified skips detail refetch even with pending_count > 0");

  // 4. Unfocused idle desktop backs off to 30000ms; refocusing immediately reschedules to 12000ms!
  return304 = false;
  pendingCount = 0;
  await app.setFocus(false);
  await app.poll();
  assert.equal(app.pendingTimers(30000), 1, "unfocused idle desktop sleeps at 30000ms");
  assert.equal(app.pendingTimers(12000), 0);
  await app.setFocus(true);
  assert.equal(app.pendingTimers(30000), 0, "focus wakeup cancels 30000ms sleep");
  assert.equal(app.pendingTimers(12000), 1, "focus wakeup reschedules to 12000ms");

  // 5. Exponential error backoff: 3500 -> 7000 -> 14000 -> 28000, resets on 200 success.
  failList = true;
  await app.poll();
  assert.equal(app.pendingTimers(3500), 1, "1st error backoff = 3500ms");
  await app.poll();
  assert.equal(app.pendingTimers(7000), 1, "2nd error backoff = 7000ms");
  await app.poll();
  assert.equal(app.pendingTimers(14000), 1, "3rd error backoff = 14000ms");
  await app.poll();
  assert.equal(app.pendingTimers(28000), 1, "4th error backoff = 28000ms");
  failList = false;
  await app.poll();
  assert.equal(app.pendingTimers(12000), 1, "200 OK resets backoff back to idle 12000ms");

  // 6. Search bumps done_limit=500; clearing via button AND emptying input resets done_limit back to 20!
  const search = app.$("thread-search");
  search.value = "任务";
  search.fire("input");
  await flush();
  assert.match(listCalls.at(-1).url, /done_limit=500/, "search loads done_limit=500");
  app.$("thread-search-clear").click();
  await app.poll();
  assert.doesNotMatch(listCalls.at(-1).url, /done_limit=500/, "clearSearch resets done_limit to default 20");
  assert.equal(listCalls.at(-1).inm, "", "clearSearch invalidated list ETag cache");

  search.value = "任务";
  search.fire("input");
  await flush();
  assert.match(listCalls.at(-1).url, /done_limit=500/);
  search.value = "   ";
  search.fire("input");
  await app.poll();
  assert.doesNotMatch(listCalls.at(-1).url, /done_limit=500/, "emptying search input resets done_limit to 20");

  // 7. Selecting a cached unread thread marks it read WITHOUT a redundant parallel detail GET.
  cardOf(app, "th-002").click();
  await flush();
  await flush();
  const detailCallsAfterFirstOpen = detailCalls.length;
  // Switch back to th-001, then re-open cached th-002: zero extra GET for th-002!
  cardOf(app, "th-001").click();
  await flush();
  cardOf(app, "th-002").click();
  await flush();
  assert.equal(detailCalls.length, detailCallsAfterFirstOpen, "re-selecting cached thread makes zero extra detail GET");
});

test("Batch 2C P1-8/P2-1/P1-15: incremental ?after= append, fallback on incremental:false, concurrent loadEarlierMessages race safety, and >80 detailCache trim", async () => {
  const allMessages = [];
  for (let i = 1; i <= 90; i += 1) {
    allMessages.push({
      id: `m-${String(i).padStart(3, "0")}`,
      role: i % 2 === 0 ? "super" : "user",
      text: `消息 #${i}`,
      ts: `2026-12-05T01:${String(Math.floor(i / 60)).padStart(2, "0")}:${String(i % 60).padStart(2, "0")}Z`,
      delivered: true,
    });
  }
  const detailReqs = [];
  let incrementalMode = true;
  let holdBeforeResolve = null;

  const makeList = () => [
    {
      id: "th-001",
      title: "长对话",
      working: false,
      done: false,
      source: "看板",
      summary: allMessages.at(-1).text,
      msg_count: allMessages.length,
      latest_msg_id: allMessages.at(-1).id,
      read_msg_id: allMessages.at(-1).id,
      unread_count: 0,
      pending_count: 0,
      failed_count: 0,
      updated_at: "2026-12-05T02:00:00Z",
    },
    {
      id: "th-002",
      title: "短对话",
      working: false,
      done: false,
      source: "看板",
      summary: "短",
      msg_count: 1,
      latest_msg_id: "m-201",
      read_msg_id: "m-201",
      unread_count: 0,
      pending_count: 0,
      failed_count: 0,
      updated_at: "2026-12-05T01:00:00Z",
    },
  ];

  const fetchImpl = (url) => {
    const parsed = new URL(url, ORIGIN);
    if (parsed.pathname === "/api/quota" || parsed.pathname === "/api/super/config") {
      return Promise.resolve(jsonResponse(404, {}));
    }
    if (parsed.pathname === "/api/threads") {
      return Promise.resolve(jsonResponse(200, {
        summary: true,
        threads: makeList(),
        counts: { active: 2, working: 0, done: 0, total: 2, unread: 0 },
        done_total: 0,
        done_remaining: 0,
        has_more: false,
      }));
    }
    if (parsed.pathname === "/api/threads/th-001") {
      detailReqs.push(parsed.search);
      const limit = Number(parsed.searchParams.get("limit")) || 40;
      const before = parsed.searchParams.get("before") || "";
      const after = parsed.searchParams.get("after") || "";

      if (before) {
        const end = allMessages.findIndex((m) => m.id === before);
        const start = Math.max(0, end - limit);
        const slice = allMessages.slice(start, end);
        const respond = () => jsonResponse(200, {
          thread: { ...makeList()[0], messages: slice },
          msg_total: allMessages.length,
          has_more: start > 0,
          remaining: start,
          next_before: start > 0 ? slice[0].id : "",
          latest_msg_id: allMessages.at(-1).id,
        });
        if (holdBeforeResolve === "arm") {
          return new Promise((resolve) => {
            holdBeforeResolve = () => resolve(respond());
          });
        }
        return Promise.resolve(respond());
      }

      if (after && incrementalMode) {
        const idx = allMessages.findIndex((m) => m.id === after);
        const newer = idx >= 0 ? allMessages.slice(idx + 1) : [];
        return Promise.resolve(jsonResponse(200, {
          incremental: true,
          thread: { ...makeList()[0], messages: newer },
          msg_total: allMessages.length,
          latest_msg_id: allMessages.at(-1).id,
          first_unread_id: "",
        }));
      }

      const start = Math.max(0, allMessages.length - limit);
      const slice = allMessages.slice(start);
      return Promise.resolve(jsonResponse(200, {
        incremental: false,
        thread: { ...makeList()[0], messages: slice },
        msg_total: allMessages.length,
        has_more: start > 0,
        remaining: start,
        next_before: start > 0 ? slice[0].id : "",
        latest_msg_id: allMessages.at(-1).id,
        first_unread_id: "",
      }));
    }
    if (parsed.pathname === "/api/threads/th-002") {
      detailReqs.push(`th-002${parsed.search}`);
      return Promise.resolve(jsonResponse(200, {
        thread: { ...makeList()[1], messages: [{ id: "m-201", role: "super", text: "短", ts: "2026-12-05T01:00:00Z" }] },
        msg_total: 1,
        has_more: false,
        remaining: 0,
        next_before: "",
        latest_msg_id: "m-201",
      }));
    }
    return Promise.resolve(jsonResponse(404, {}));
  };

  const app = loadSuperApp("super.js", { html: pageBodyHTML(), fetch: fetchImpl });
  await flush();
  await flush();
  assert.equal(app.$("detail-messages").querySelectorAll("article.sv-msg").length, 40);
  assert.equal(detailReqs[0], "?limit=40");

  // 1. New message arrives -> client requests incremental ?after=m-090&limit=40 and appends without losing hasMore!
  allMessages.push({ id: "m-091", role: "super", text: "增量新消息", ts: "2026-12-05T02:01:00Z" });
  await app.poll();
  assert.equal(detailReqs.at(-1), "?after=m-090&limit=40", "uses incremental ?after=<latestMsgId>");
  const msgsAfterInc = app.$("detail-messages").querySelectorAll("article.sv-msg");
  assert.equal(msgsAfterInc.length, 41, "appended new message onto 40 cached messages");
  assert.equal(msgsAfterInc[0].dataset.id, "m-051");
  assert.equal(msgsAfterInc[40].dataset.id, "m-091");
  assert.match(app.$("detail-messages").querySelector(".sv-stream-more").textContent, /还有 50 条/, "preserves pagination cursor");

  // 2. Server replies incremental: false fallback -> still merges cleanly while preserving older messages!
  incrementalMode = false;
  allMessages.push({ id: "m-092", role: "super", text: "回退全量窗口", ts: "2026-12-05T02:02:00Z" });
  await app.poll();
  assert.equal(detailReqs.at(-1), "?after=m-091&limit=40");
  const msgsAfterFallback = app.$("detail-messages").querySelectorAll("article.sv-msg");
  assert.equal(msgsAfterFallback.length, 42, "fallback merges with overlap keeping earlier cached m-051");
  assert.equal(msgsAfterFallback[0].dataset.id, "m-051");
  assert.equal(msgsAfterFallback[41].dataset.id, "m-092");

  // 3. P2-1 race: loadEarlierMessages is in flight while an incremental poll resolves -> preserves loadingMore & prepended page!
  incrementalMode = true;
  holdBeforeResolve = "arm";
  app.$("detail-messages").querySelector(".sv-stream-more").click();
  await flush();
  assert.equal(typeof holdBeforeResolve, "function", "loadEarlierMessages request in flight");

  // Poll arrives with m-093 while loadEarlierMessages is still pending.
  allMessages.push({ id: "m-093", role: "super", text: "并发消息", ts: "2026-12-05T02:03:00Z" });
  await app.poll();
  assert.equal(app.$("detail-messages").querySelectorAll("article.sv-msg").length, 43);
  assert.equal(app.$("detail-messages").querySelector(".sv-stream-more").disabled, true, "live loadingMore preserved across concurrent poll");

  // Now loadEarlierMessages completes (prepends 40 older messages -> total 83 messages > 80 threshold!).
  holdBeforeResolve();
  holdBeforeResolve = null;
  await flush();
  await flush();
  const msgsAfterEarlier = app.$("detail-messages").querySelectorAll("article.sv-msg");
  assert.equal(msgsAfterEarlier.length, 83, "both earlier page (40) and concurrent new message (m-093) are present");
  assert.equal(msgsAfterEarlier[0].dataset.id, "m-011");
  assert.equal(msgsAfterEarlier[82].dataset.id, "m-093");

  // 4. P1-15 trim: switching away from th-001 (83 msgs > 80) trims its background cache entry back to latest 40!
  cardOf(app, "th-002").click();
  await flush();
  await flush();
  assert.equal(app.$("detail-id").textContent, "th-002");

  const reqsBeforeReturn = detailReqs.length;
  cardOf(app, "th-001").click();
  await flush();
  assert.equal(detailReqs.length, reqsBeforeReturn, "returning to trimmed cached thread needs zero refetch");
  const msgsTrimmed = app.$("detail-messages").querySelectorAll("article.sv-msg");
  assert.equal(msgsTrimmed.length, 40, "background cache trimmed >80 entry back to 40 latest messages");
  assert.equal(msgsTrimmed[0].dataset.id, "m-054");
  assert.equal(msgsTrimmed[39].dataset.id, "m-093");
  assert.match(app.$("detail-messages").querySelector(".sv-stream-more").textContent, /还有 53 条/, "recalculated remaining = 93 - 40");
});

test("Batch 2C P1-2/P1-3/P1-4/P1-6/P2-2..P2-5: card DOM reuse, scrollTop guard, swipe defer & wide pane, report unpin, smooth cancel, hydrateMedia compensation, autosize & debounced drafts", async () => {
  const { core, document, window } = loadCoreWithParsingDOM({
    getComputedStyle: () => {
      styleReads += 1;
      return { lineHeight: "22px", paddingTop: "4px", paddingBottom: "10px", borderTopWidth: "0px", borderBottomWidth: "0px" };
    },
  });
  let styleReads = 0;

  // 1. P1-3: renderThreadList reuses card DOM nodes across selection & reorder and never overwrites unchanged scrollTop.
  const listEl = document.createElement("div");
  document.body.appendChild(listEl);
  let scrollTopWrites = 0;
  let _scrollTop = 120;
  Object.defineProperty(listEl, "scrollTop", {
    get: () => _scrollTop,
    set: (v) => { scrollTopWrites += 1; _scrollTop = v; },
    configurable: true,
  });
  const seed = [
    { id: "th-a", title: "Alpha", working: false, done: false, updated_at: "2026-12-05T02:00:00Z", messages: [] },
    { id: "th-b", title: "Beta", working: false, done: false, updated_at: "2026-12-05T01:00:00Z", messages: [] },
  ];
  core.renderThreadList(listEl, seed, { filter: "active", selectedId: "th-a", shortcutPrefix: "⌘" });
  const cardA = listEl.querySelector('.sv-card[data-id="th-a"]');
  const cardB = listEl.querySelector('.sv-card[data-id="th-b"]');
  assert.equal(cardA.dataset.selected, "true");
  assert.equal(cardA.querySelector(".sv-card-kbd").textContent, "⌘1");
  assert.equal(cardB.querySelector(".sv-card-kbd").textContent, "⌘2");

  // Switch selection and prepend a newer thread (th-c) so th-a & th-b shift shortcuts (⌘1->⌘2, ⌘2->⌘3) and selection flips:
  // BOTH existing card nodes MUST be reused in place without destroying/rebuilding subtrees!
  scrollTopWrites = 0;
  const withNewTop = [
    { id: "th-c", title: "Gamma", working: false, done: false, updated_at: "2026-12-05T03:00:00Z", messages: [] },
    ...seed,
  ];
  core.renderThreadList(listEl, withNewTop, { filter: "active", selectedId: "th-b", shortcutPrefix: "⌘" });
  assertSameNode(listEl.querySelector('.sv-card[data-id="th-a"]'), cardA, "unselected shifted card node reused");
  assertSameNode(listEl.querySelector('.sv-card[data-id="th-b"]'), cardB, "selected shifted card node reused");
  assert.equal(cardB.dataset.selected, "true");
  assert.equal(cardB.querySelector(".sv-card-face").attributes["aria-current"], "true");
  assert.equal(cardB.querySelector(".sv-card-kbd").textContent, "⌘3");
  assert.equal(cardA.dataset.selected, "false");
  assert.equal(cardA.querySelector(".sv-card-kbd").textContent, "⌘2");
  assert.equal(scrollTopWrites, 0, "unchanged scrollTop is never reassigned (preserves iOS momentum scroll)");

  // 2. P1-4: autosize caches computed metrics & skips identical value/width passes.
  const ta = document.createElement("textarea");
  Object.defineProperty(ta, "clientWidth", { value: 300, configurable: true });
  ta.value = "hello";
  ta.scrollHeight = 50;
  styleReads = 0;
  core.autosize(ta, 5);
  assert.equal(styleReads, 1);
  assert.equal(ta.style.height, "50px");
  core.autosize(ta, 5);
  assert.equal(styleReads, 1, "identical value + width exits early without getComputedStyle");
  ta.value = "hello world";
  ta.scrollHeight = 72;
  core.autosize(ta, 5);
  assert.equal(styleReads, 1, "same width reuses cached computed metrics");
  assert.equal(ta.style.height, "72px");

  // 3. P1-6: hydrateMedia compensates scroller.scrollTop for above-viewport lazy image when unpinned.
  const scroller = document.createElement("div");
  scroller.dataset.pinned = "false";
  scroller.scrollTop = 500;
  scroller.getBoundingClientRect = () => ({ top: 100, bottom: 700, height: 600 });
  const detailMsgs = document.createElement("div");
  detailMsgs.setAttribute("id", "detail-messages");
  scroller.appendChild(detailMsgs);
  document.body.appendChild(scroller);
  const scope = document.createElement("div");
  scope.className = "sv-md sv-media-scope";
  scope.innerHTML = core.renderSafeMarkdown(`![图](${ROOT}/threads/th-1.d/above.png)`, { lazy: true });
  detailMsgs.appendChild(scope);
  const card = scope.querySelector(".sv-img");
  const img = scope.querySelector("img.sv-img-el");
  let imgHeight = 120;
  card.getBoundingClientRect = () => ({ top: -200, bottom: -80, height: imgHeight });
  img.getBoundingClientRect = () => ({ top: -200, bottom: -80, height: imgHeight });
  core.hydrateMedia(scope, { getScroller: () => scroller, isPinned: () => false });
  imgHeight = 360;
  img.naturalWidth = 800;
  img.naturalHeight = 600;
  img.fire("load");
  assert.equal(scroller.scrollTop, 740, "scrollTop adjusted by +(360-120) for above-viewport lazy image");

  // 4. Wide desktop pane has NO touchmove listener on #detail-pane; debounced reply drafts;
  //    report open unpins bottom; smooth scroll cancels on touchstart/wheel; hidden skips 15s interval.
  const board = fakeBoard([
    {
      id: "th-001",
      title: "主对话",
      working: false,
      done: false,
      updated_at: "2026-12-05T02:00:00Z",
      messages: [
        { id: "m-1", role: "super", text: `详报见 ${ROOT}/threads/th-001.d/report.md`, reports: [`${ROOT}/threads/th-001.d/report.md`], ts: "2026-12-05T02:00:00Z" },
      ],
    },
    {
      id: "th-002",
      title: "次对话",
      working: false,
      done: false,
      updated_at: "2026-12-05T01:00:00Z",
      messages: [{ id: "m-2", role: "super", text: "hi", ts: "2026-12-05T01:00:00Z" }],
    },
  ]);
  const origFetch = board.fetch;
  const app = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    narrow: false,
    fetch: async (url, opts) => {
      if (String(url).includes("/api/report")) {
        return jsonResponse(200, { content: "# 详细报告\n\n很多行正文" });
      }
      return origFetch(url, opts);
    },
  });
  await flush();
  await flush();

  // Wide screen: #detail-pane has ZERO touchmove listener (never blocks iPad landscape scrolling).
  assert.equal((app.$("detail-pane").listeners.touchmove || []).length, 0, "wide screen skips detailPane touchmove listener");

  // Debounced reply drafts: input updates after 250ms, or flushes immediately on blur.
  const replyInput = app.$("reply-input");
  replyInput.value = "草稿1";
  replyInput.fire("input");
  assert.equal(app.storage.getItem("herdr-super-reply-drafts"), null, "input debounces sessionStorage write");
  assert.equal(app.pendingTimers(250), 1);
  await app.runTimers(250);
  assert.deepEqual(JSON.parse(app.storage.getItem("herdr-super-reply-drafts")), { "th-001": "草稿1" });
  replyInput.value = "草稿2";
  replyInput.fire("input");
  replyInput.fire("blur");
  assert.deepEqual(JSON.parse(app.storage.getItem("herdr-super-reply-drafts")), { "th-001": "草稿2" }, "blur flushes draft synchronously");

  // Smooth scroll cancels immediately on user wheel/touchstart so 900ms settle timer does NOT snap back.
  const detailScroll = app.$("detail-scroll");
  Object.defineProperty(detailScroll, "clientHeight", { value: 400, configurable: true });
  detailScroll.scrollHeight = 2000;
  detailScroll.scrollTop = 2000;
  detailScroll.scrollTo = () => {};
  detailScroll.fire("scroll");
  detailScroll.scrollTop = 100;
  detailScroll.fire("scroll");
  assert.equal(detailScroll.dataset.pinned, "false");
  app.$("scroll-bottom-btn").click();
  assert.equal(detailScroll.dataset.pinned, "true");
  detailScroll.scrollTop = 500;
  detailScroll.fire("touchstart");
  assert.equal(detailScroll.dataset.pinned, "false", "touchstart halts smooth scroll immediately");
  await app.runTimers(900);
  assert.equal(detailScroll.scrollTop, 500, "900ms settle timer never snaps back after user halted scroll");

  // Opening a report drawer unpins bottom so ResizeObserver never yanks scroll past the report!
  detailScroll.scrollTop = 1600;
  detailScroll.fire("scroll");
  assert.equal(detailScroll.dataset.pinned, "true");
  const chip = app.$("detail-messages").querySelector(".sv-mdref");
  chip.click();
  assert.equal(detailScroll.dataset.pinned, "false", "opening report immediately unpins bottom");
  detailScroll.scrollHeight = 3200;
  app.triggerResize();
  app.flushRAF();
  assert.equal(detailScroll.scrollTop, 1600, "ResizeObserver never yanks scroll past opened report");
  await flush();

  // P1-2: While a card left-swipe is locked, background poll defers renderList and flushes on touchend!
  const mobileApp = loadSuperApp("super.js", { html: pageBodyHTML(), bodyData: { mobileView: "list" }, fetch: board.fetch, narrow: true, touch: true });
  await flush();
  assert.equal((mobileApp.$("detail-pane").listeners.touchmove || []).length, 1, "narrow screen binds detailPane touchmove");
  const c1 = cardOf(mobileApp, "th-001");
  Object.defineProperty(c1, "clientWidth", { value: 390, configurable: true });
  const c1Face = c1.querySelector(".sv-card-face");
  c1Face.fire("touchstart", { touches: [{ clientX: 300, clientY: 200 }] });
  c1Face.fire("touchmove", { touches: [{ clientX: 220, clientY: 201 }] });
  mobileApp.flushRAF();
  // Mutate title on server & poll while card swipe is locked: DOM must stay untouched!
  board.threads[0].title = "新标题（滑动后生效）";
  await mobileApp.poll();
  assert.equal(c1.querySelector(".sv-card-title").textContent, "主对话", "renderList deferred while cardSwipe is locked");
  c1Face.fire("touchend", { touches: [] });
  assert.equal(cardOf(mobileApp, "th-001").querySelector(".sv-card-title").textContent, "新标题（滑动后生效）", "deferred renderList flushes on touchend");

  // Sync status never double-bounces to "已同步", and hidden 15s interval is a no-op.
  assert.equal(app.$("sync-text").textContent, "已实时同步");
  await app.setHidden(true);
  await app.poll();
  assert.equal(app.document.hidden, true);
});

test("Batch 2C P1-14/P2-9: renderCodeLinesHTML fast <pre> fallback for large/long files, modal skips sidebar preview body, and File Browser 304 ETag", async () => {
  const { core, document, ctx: fbRealm } = loadCoreWithParsingDOM();
  fbRealm.URLSearchParams = URLSearchParams;
  core.setImageRoots([`${ROOT}/threads`]);

  // 1. >1500 lines uses single <pre class="sv-fb-code-plain"><code> without per-line spans.
  const manyLines = Array.from({ length: 1600 }, (_, i) => `line ${i + 1} <tag>`).join("\n");
  const largeHTML = core.renderCodeLinesHTML(manyLines);
  assert.match(largeHTML, /^<pre class="sv-fb-code-plain"><code>/);
  assert.doesNotMatch(largeHTML, /sv-fb-code-line/);
  assert.match(largeHTML, /&lt;tag&gt;/, "HTML is escaped in plain-pre fallback");

  // 2. Ultra-long minified line (>8000 chars) adds is-wrapped.
  const minified = "const x=" + "a".repeat(8500) + ";";
  const minHTML = core.renderCodeLinesHTML(minified);
  assert.match(minHTML, /^<pre class="sv-fb-code-plain is-wrapped"><code>/);

  // 3. Normal file keeps per-line numbered markup.
  const normalHTML = core.renderCodeLinesHTML("a\nb\n");
  assert.match(normalHTML, /sv-fb-code-line/);

  // 4. File Browser: 304 ETag revalidation on /files and /file, lazy Markdown images, and modal skips sidebar preview body.
  const pane = document.createElement("aside");
  const backdrop = document.createElement("div");
  const toggleBtn = document.createElement("button");
  document.body.appendChild(pane);
  document.body.appendChild(backdrop);
  document.body.appendChild(toggleBtn);

  const reqs = [];
  let dir304 = false;
  let file304 = false;
  const fetchStub = async (url, opts = {}) => {
    const parsed = new URL(url, ORIGIN);
    const inm = opts.headers?.["If-None-Match"] || "";
    reqs.push({ path: parsed.pathname, q: parsed.search, inm });
    if (parsed.pathname.endsWith("/files")) {
      if (dir304 && inm === '"dir-v1"') return { ok: false, status: 304, headers: { get: () => "" } };
      return {
        ok: true,
        status: 200,
        headers: { get: (k) => (k.toLowerCase() === "etag" ? '"dir-v1"' : "application/json") },
        json: async () => ({
          available: true,
          root_path: `${ROOT}/threads/th-fb.d`,
          path: "",
          entries: [{ name: "notes.md", path: "notes.md", directory: false, size: 120 }],
        }),
      };
    }
    if (parsed.pathname.endsWith("/file")) {
      if (file304 && inm === '"file-v1"') return { ok: false, status: 304, headers: { get: () => "" } };
      return {
        ok: true,
        status: 200,
        headers: { get: (k) => (k.toLowerCase() === "etag" ? '"file-v1"' : "application/json") },
        json: async () => ({
          kind: "markdown",
          name: "notes.md",
          path: "notes.md",
          base_dir: `${ROOT}/threads/th-fb.d`,
          size: 120,
          content: `# 预览\n\n![图](${ROOT}/threads/th-fb.d/pic.png)`,
        }),
      };
    }
    return jsonResponse(404, {});
  };

  const fb = core.createFileBrowser({
    pane,
    backdrop,
    toggleBtn,
    apiBase: "/api",
    fetch: fetchStub,
    storage: memoryStorage(),
    isNarrow: () => false,
  });
  fb.setThread({ id: "th-fb", title: "测试" });
  toggleBtn.click();
  await flush();
  await flush();

  // Click notes.md to load preview (images in file browser MD preview are lazy!).
  pane.querySelector(".sv-fb-row").click();
  await flush();
  await flush();
  const previewImg = pane.querySelector(".sv-fb-preview-body img.sv-img-el");
  assert.ok(previewImg, "markdown preview renders image");
  assert.equal(previewImg.attributes.loading, "lazy", "file browser MD preview uses loading=lazy");
  assert.equal(previewImg.src, THUMB(`${ROOT}/threads/th-fb.d/pic.png`));

  // Refresh sends If-None-Match and preserves cached dir & file on 304!
  dir304 = true;
  file304 = true;
  fb.refresh();
  await flush();
  await flush();
  const dirReqs = reqs.filter((r) => r.path.endsWith("/files"));
  const fileReqs = reqs.filter((r) => r.path.endsWith("/file"));
  assert.equal(dirReqs.at(-1).inm, '"dir-v1"', "/files refresh sends If-None-Match");
  assert.equal(fileReqs.at(-1).inm, '"file-v1"', "/file refresh sends If-None-Match");
  assert.ok(pane.querySelector(".sv-fb-preview-body img.sv-img-el"), "304 keeps preview intact");

  // Expand modal: sidebar preview body is skipped while modal is open, then restored on close!
  const paneBodyBefore = pane.querySelector(".sv-fb-preview-body");
  paneBodyBefore.scrollTop = 180;
  pane.querySelector(".sv-fb-expand-btn").click();
  const modal = document.body.querySelector(".sv-fb-modal");
  assert.ok(modal, "expanded modal opened");
  assert.ok(modal.querySelector(".sv-fb-preview-body img.sv-img-el"), "modal renders full preview");
  assert.equal(pane.querySelector(".sv-fb-preview-body").innerHTML, "", "sidebar preview body skipped while modal is open");

  // Close modal: sidebar preview body renders again and restores scrollTop!
  fb.closeExpanded();
  assert.ok(pane.querySelector(".sv-fb-preview-body img.sv-img-el"), "sidebar preview restores after closing modal");
  assert.equal(pane.querySelector(".sv-fb-preview-body").scrollTop, 180, "sidebar preview scrollTop preserved across modal");
});

test("Batch 2C P1-5/P1-13/P1-15/P1-16: native lightbox viewerOpen + zero probe Image()s + scroll lock, report LRU/ETag/openReports cap, and image tray concurrency + pre-blob + revoke", async () => {
  const probedImages = [];
  class TrackingImage {
    constructor() {
      this._src = "";
      probedImages.push(this);
    }
    set src(v) { this._src = v; }
    get src() { return this._src; }
  }
  const { core, document, window, ctx: realm } = loadCoreWithParsingDOM({
    Image: TrackingImage,
    scrollY: 320,
  });
  core.setImageRoots([`${ROOT}/threads`]);

  // 1. P1-5: Native lightbox sets body.dataset.viewerOpen, locks scroll, uses zero probe Image()s, and restores cleanly.
  const scope = document.createElement("div");
  scope.className = "sv-md sv-media-scope";
  scope.innerHTML = core.renderSafeMarkdown(`![A](${ROOT}/threads/th-1.d/a.png) ![B](${ROOT}/threads/th-1.d/b.png)`);
  document.body.appendChild(scope);
  const links = scope.querySelectorAll("a.sv-img");
  assert.equal(links[0].attributes["data-full-src"], IMG(`${ROOT}/threads/th-1.d/a.png`));
  assert.equal(links[0].querySelector("img").src, THUMB(`${ROOT}/threads/th-1.d/a.png`));
  document.body.style.overflow = "auto";
  core.hydrateMedia(scope, {});
  links[0].click();
  const lb = document.body.querySelector(".sv-lb");
  assert.ok(lb, "native lightbox rendered");
  assert.equal(document.body.dataset.viewerOpen, "true", "viewerOpen set on body while lightbox is open");
  assert.equal(document.body.style.overflow, "hidden", "body scroll locked while lightbox is open");
  assert.equal(probedImages.length, 0, "native lightbox renders <img> directly without dimension probing");
  window.scrollY = 0; // simulate drifted scroll while open
  core.closeImageViewer();
  assert.equal(document.body.dataset.viewerOpen, undefined, "viewerOpen removed on close");
  assert.equal(document.body.style.overflow, "auto", "body overflow restored on close");
  assert.equal(window.scrollY, 320, "original scroll position preserved on close");
  assert.equal(document.body.querySelector(".sv-lb"), null, "overlay DOM node removed cleanly");

  // 2. P1-15: createReportLoader LRU (max 20 entries & 4MB budget) + ETag 304 revalidation.
  const reportReqs = [];
  let report304 = false;
  realm.fetch = async (url, opts = {}) => {
    const parsed = new URL(url, ORIGIN);
    const p = parsed.searchParams.get("path") || "";
    const inm = opts.headers?.["If-None-Match"] || "";
    reportReqs.push({ p, inm });
    if (report304 && inm === `"rep-${p}"`) {
      return { ok: false, status: 304, headers: { get: () => "" } };
    }
    const big = p.includes("huge-") ? "x".repeat(1.6 * 1024 * 1024) : `# ${p}\n\n![图](pic.png)`;
    return {
      ok: true,
      status: 200,
      headers: { get: (k) => (k.toLowerCase() === "etag" ? `"rep-${p}"` : "application/json") },
      json: async () => ({ content: big }),
    };
  };
  const loader = core.createReportLoader(() => {});
  const makeDrawer = () => {
    const d = document.createElement("div");
    d.className = "sv-report-drawer";
    const b = document.createElement("div");
    b.className = "sv-report-body";
    d.appendChild(b);
    return d;
  };
  // Load 21 distinct reports -> #0 evicted by 20-entry cap; #1 stays cached.
  for (let i = 0; i < 21; i += 1) {
    await loader(`${ROOT}/threads/r-${i}.md`, makeDrawer());
  }
  assert.equal(reportReqs.length, 21);
  await loader(`${ROOT}/threads/r-1.md`, makeDrawer());
  assert.equal(reportReqs.length, 21, "r-1 still cached");
  await loader(`${ROOT}/threads/r-0.md`, makeDrawer());
  assert.equal(reportReqs.length, 22, "r-0 was evicted past 20-entry LRU limit");

  // Force reload sends If-None-Match and reuses cached body on 304!
  report304 = true;
  const dForce = makeDrawer();
  await loader(`${ROOT}/threads/r-1.md`, dForce, {}, { force: true });
  assert.equal(reportReqs.at(-1).inm, `"rep-${ROOT}/threads/r-1.md"`);
  assert.match(dForce.querySelector(".sv-report-body").innerHTML, /r-1\.md/);
  report304 = false;

  // Byte budget (4MB): 3 huge 1.6MB reports (4.8MB > 4MB) evict earlier huge entries.
  await loader(`${ROOT}/threads/huge-1.md`, makeDrawer());
  await loader(`${ROOT}/threads/huge-2.md`, makeDrawer());
  await loader(`${ROOT}/threads/huge-3.md`, makeDrawer());
  const beforeRegetHuge1 = reportReqs.length;
  await loader(`${ROOT}/threads/huge-1.md`, makeDrawer());
  assert.equal(reportReqs.length, beforeRegetHuge1 + 1, "huge-1 evicted by 4MB byte budget");

  // 3. P1-15: report preview images are lazy & createReportHub caps openReports at 24.
  const streamBox = document.createElement("div");
  document.body.appendChild(streamBox);
  const openSet = new Set();
  const reportPaths = Array.from({ length: 26 }, (_, i) => `${ROOT}/threads/th-cap.d/rep-${i}.md`);
  const msgs = reportPaths.map((rp, i) => ({
    id: `m-${i}`,
    role: "super",
    text: `报告 ${i}: ${rp}`,
    reports: [rp],
    ts: `2026-12-05T01:${String(i).padStart(2, "0")}:00Z`,
  }));
  core.renderStream(streamBox, { id: "th-cap", messages: msgs }, { openReports: openSet, loadReport: loader });
  const chips = streamBox.querySelectorAll(".sv-mdref");
  for (const ch of chips) ch.click();
  await flush();
  await flush();
  assert.equal(openSet.size, 24, "openReports capped at 24");
  assert.equal(openSet.has(`th-cap:m-0:${reportPaths[0]}`), false, "oldest open report evicted");
  assert.equal(openSet.has(`th-cap:m-25:${reportPaths[25]}`), true, "newest open report retained");
  const openDrawerImg = streamBox.querySelectorAll(".sv-report-drawer")[25].querySelector("img.sv-img-el");
  assert.equal(openDrawerImg.attributes.loading, "lazy", "report images use loading=lazy");

  // 4. P1-16: createImageTray pre-blob check, max-2 concurrency queue, post-upload blob revoke & byKey pruning.
  const createdBlobs = [];
  const revokedBlobs = [];
  window.URL = {
    createObjectURL: (f) => { const u = `blob:${f.name}`; createdBlobs.push(u); return u; },
    revokeObjectURL: (u) => { revokedBlobs.push(u); },
  };
  const uploadCalls = [];
  const resolvers = [];
  const uploadFetch = (url, opts) => {
    uploadCalls.push({ url, name: opts.body.name });
    return new Promise((resolve) => { resolvers.push(resolve); });
  };
  const trayStore = memoryStorage();
  const tray = core.createImageTray({ storage: trayStore, key: "th-q", fetch: uploadFetch });

  // Oversized & unsupported rejected BEFORE createObjectURL.
  tray.add([
    { name: "huge.png", type: "image/png", size: 25 * 1024 * 1024 },
    { name: "bad.heic", type: "image/heic", size: 100 },
  ]);
  assert.deepEqual(createdBlobs, [], "rejected files never call createObjectURL");
  tray.clear();

  // Add 4 valid images -> only 2 upload concurrently; completing one starts the 3rd, etc.
  tray.add([pngFile("u1.png"), pngFile("u2.png"), pngFile("u3.png"), pngFile("u4.png")]);
  assert.equal(uploadCalls.length, 2, "at most 2 uploads run concurrently");
  assert.deepEqual(uploadCalls.map((c) => c.name), ["u1.png", "u2.png"]);

  resolvers[0](jsonResponse(201, { ok: true, path: uploadPath(1) }));
  await flush();
  assert.equal(uploadCalls.length, 3, "completing 1st upload starts 3rd from queue");
  assert.equal(uploadCalls[2].name, "u3.png");
  assert.ok(revokedBlobs.includes("blob:u1.png"), "completed upload revokes its local blob URL");
  assert.equal(tray.strip.querySelectorAll(".sv-tray-img")[0].src, THUMB(uploadPath(1), 320), "switches tile to 320px thumbnail");

  resolvers[1](jsonResponse(201, { ok: true, path: uploadPath(2) }));
  await flush();
  assert.equal(uploadCalls.length, 4, "completing 2nd upload starts 4th from queue");
  resolvers[2](jsonResponse(201, { ok: true, path: uploadPath(3) }));
  resolvers[3](jsonResponse(201, { ok: true, path: uploadPath(4) }));
  await flush();
  assert.equal(tray.paths().length, 4);
  assert.deepEqual(revokedBlobs.sort(), ["blob:u1.png", "blob:u2.png", "blob:u3.png", "blob:u4.png"]);

  // Removing all items prunes empty key from storage.
  while (tray.count() > 0) tray.strip.querySelector(".sv-tray-x").click();
  assert.equal(trayStore.getItem("herdr-super-images"), null, "empty byKey entries are pruned from storage");
});

function makeMockEventSource() {
  const instances = [];
  class MockEventSource {
    constructor(url, opts) {
      this.url = url;
      this.opts = opts;
      this.closed = false;
      this.readyState = 1;
      this.listeners = Object.create(null);
      instances.push(this);
    }
    addEventListener(type, fn) {
      (this.listeners[type] ||= []).push(fn);
    }
    removeEventListener(type, fn) {
      this.listeners[type] = (this.listeners[type] || []).filter((f) => f !== fn);
    }
    emit(type, payload) {
      const ev = payload === undefined
        ? { type }
        : { type, data: typeof payload === "string" ? payload : JSON.stringify(payload) };
      for (const fn of [...(this.listeners[type] || [])]) fn(ev);
    }
    close() {
      this.closed = true;
      this.readyState = 2;
    }
  }
  return { MockEventSource, instances };
}

test("Batch 3B SSE: boot EventSource + base_path, hello relaxes poll to 45s/60s, threads hint deduplicates & appends, quota hint throttles without touching threads", async () => {
  const { MockEventSource, instances } = makeMockEventSource();
  const baseNow = Date.parse("2026-12-06T08:00:00Z");
  const messages = [
    { id: "m-001", role: "user", text: "启动任务", ts: "2026-12-06T07:58:00Z", delivered: true },
    { id: "m-002", role: "super", text: "处理中", ts: "2026-12-06T07:59:00Z" },
  ];
  let threadGets = 0;
  let detailReqs = [];
  let quotaGets = 0;
  let quotaPct = 88;
  let quotaEtag = '"q-v1"';

  const makeSummary = () => ({
    id: "th-001",
    title: "实时同步任务",
    working: true,
    done: false,
    source: "看板",
    summary: messages.at(-1).text,
    msg_count: messages.length,
    latest_msg_id: messages.at(-1).id,
    read_msg_id: messages.at(-1).id,
    unread_count: 0,
    pending_count: 0,
    failed_count: 0,
    updated_at: "2026-12-06T07:59:00Z",
  });

  const fetchImpl = async (url, opts = {}) => {
    const parsed = new URL(url, ORIGIN);
    if (parsed.pathname === "/api/super/config" || parsed.pathname === "/_super/api/super/config") {
      return jsonResponse(404, {});
    }
    if (parsed.pathname === "/api/quota" || parsed.pathname === "/_super/api/quota") {
      quotaGets += 1;
      const inm = opts.headers?.["If-None-Match"] || "";
      if (inm && inm === quotaEtag) {
        return { ok: false, status: 304, headers: { get: () => quotaEtag } };
      }
      return {
        ok: true,
        status: 200,
        headers: { get: (k) => (k.toLowerCase() === "etag" ? quotaEtag : "application/json") },
        json: async () => ({
          statusline: {
            slot: "slot-a",
            model: "Pro",
            ctx_pct: 25,
            quota_5h_pct: quotaPct,
            quota_week_pct: 70,
            updated_at: new Date(baseNow).toISOString(),
          },
        }),
      };
    }
    if (parsed.pathname === "/api/threads" || parsed.pathname === "/_super/api/threads") {
      threadGets += 1;
      return jsonResponse(200, {
        summary: true,
        threads: [makeSummary()],
        counts: { active: 1, working: 1, done: 0, total: 1, unread: 0 },
        done_total: 0,
        done_remaining: 0,
        has_more: false,
      });
    }
    if (parsed.pathname === "/api/threads/th-001") {
      detailReqs.push(parsed.search);
      const after = parsed.searchParams.get("after") || "";
      if (after) {
        const idx = messages.findIndex((m) => m.id === after);
        const newer = idx >= 0 ? messages.slice(idx + 1) : [];
        return jsonResponse(200, {
          incremental: true,
          thread: { ...makeSummary(), messages: newer },
          msg_total: messages.length,
          latest_msg_id: messages.at(-1).id,
          first_unread_id: "",
        });
      }
      return jsonResponse(200, {
        thread: { ...makeSummary(), messages: messages.slice() },
        msg_total: messages.length,
        has_more: false,
        remaining: 0,
        next_before: "",
        latest_msg_id: messages.at(-1).id,
        first_unread_id: "",
      });
    }
    return jsonResponse(404, {});
  };

  const app = loadSuperApp("super.js", { html: pageBodyHTML(), fetch: fetchImpl, eventSource: MockEventSource });
  await flush();
  await flush();

  // 1. Boot opens EventSource("/api/events") with credentials; before hello, active poll is 3500ms & quota is 15000ms.
  assert.equal(instances.length, 1, "opens one EventSource on boot");
  assert.equal(instances[0].url, "/api/events");
  assert.equal(instances[0].opts?.withCredentials, true);
  assert.equal(app.pendingTimers(3500), 1, "active working poll is 3500ms before hello");
  assert.equal(app.pendingTimers(15000), 1, "quota poll is 15000ms before hello");
  assert.equal(app.pendingTimers(45000), 0);
  const threadsAfterBoot = threadGets;
  const quotaAfterBoot = quotaGets;

  // 2. Receiving hello relaxes thread safety-net poll to 45000ms and quota safety-net poll to 60000ms with zero extra fetches.
  instances[0].emit("hello", { threads_rev: "t-rev-1", quota_rev: "q-rev-1" });
  await flush();
  assert.equal(app.pendingTimers(3500), 0, "hello cancels 3500ms active poll");
  assert.equal(app.pendingTimers(45000), 1, "hello relaxes fallback poll to 45000ms");
  assert.equal(app.pendingTimers(15000), 0, "hello cancels 15000ms quota poll");
  assert.equal(app.pendingTimers(60000), 1, "hello relaxes quota safety-net poll to 60000ms");
  assert.equal(threadGets, threadsAfterBoot, "initial hello does not refetch threads");
  assert.equal(quotaGets, quotaAfterBoot, "initial hello does not refetch quota");

  // 3. Duplicate threads rev is ignored; new rev immediately fetches threads & incremental ?after= detail!
  instances[0].emit("threads", { rev: "t-rev-1" });
  await flush();
  assert.equal(threadGets, threadsAfterBoot, "duplicate threads rev is ignored");

  messages.push({ id: "m-003", role: "super", text: "SSE 实时推送的新回复", ts: "2026-12-06T08:00:00Z" });
  instances[0].emit("threads", { rev: "t-rev-2" });
  await flush();
  await flush();
  assert.equal(threadGets, threadsAfterBoot + 1, "new threads rev triggers immediate fetchThreads");
  assert.equal(detailReqs.at(-1), "?after=m-002&limit=40", "SSE threads hint pairs with incremental ?after= detail fetch");
  assert.equal(app.$("detail-messages").querySelectorAll("article.sv-msg").length, 3);
  assert.equal(app.pendingTimers(45000), 1, "stays on 45000ms safety-net poll after SSE refresh");
  assert.equal(app.pendingTimers(3500), 0);

  instances[0].emit("threads", { rev: "t-rev-2" });
  await flush();
  assert.equal(threadGets, threadsAfterBoot + 1, "repeated same threads rev is ignored");

  // 4. Quota hints trigger throttled /api/quota (at most once per 2000ms) WITHOUT triggering /api/threads!
  const threadsBeforeQuota = threadGets;
  instances[0].emit("quota", { rev: "q-rev-1" });
  await flush();
  assert.equal(quotaGets, quotaAfterBoot, "duplicate quota rev is ignored");

  quotaPct = 72;
  quotaEtag = '"q-v2"';
  instances[0].emit("quota", { rev: "q-rev-2" });
  await flush();
  assert.equal(quotaGets, quotaAfterBoot + 1, "new quota rev fetches /api/quota immediately");
  assert.equal(threadGets, threadsBeforeQuota, "quota event never triggers /api/threads");
  assert.match(app.$("super-statusline").innerHTML, /72%/);
  assert.equal(app.pendingTimers(60000), 1, "quota safety-net stays at 60000ms");

  // Rapid ticks within 2000ms coalesce into a single trailing throttled fetch.
  app.advance(400);
  quotaPct = 65;
  quotaEtag = '"q-v3"';
  instances[0].emit("quota", { rev: "q-rev-3" });
  await flush();
  assert.equal(quotaGets, quotaAfterBoot + 1, "quota hint inside 2000ms window is throttled");
  const throttleTimers = app.timersList().filter((t) => t.name === "onSseQuotaTick");
  assert.equal(throttleTimers.length, 1, "trailing throttle timer scheduled");
  assert.ok(throttleTimers[0].ms > 0 && throttleTimers[0].ms <= 1600, `trailing throttle wait (${throttleTimers[0].ms}ms) <= 1600ms`);

  app.advance(300);
  quotaPct = 58;
  quotaEtag = '"q-v4"';
  instances[0].emit("quota", { rev: "q-rev-4" });
  await flush();
  assert.equal(quotaGets, quotaAfterBoot + 1, "burst quota hints coalesce into one trailing fetch");
  const throttleTimers2 = app.timersList().filter((t) => t.name === "onSseQuotaTick");
  assert.equal(throttleTimers2.length, 1);
  assert.equal(throttleTimers2[0].id, throttleTimers[0].id, "burst does not duplicate or restart throttle timer");

  app.advance(1300);
  await app.runTimersWhere((t) => t.name === "onSseQuotaTick");
  await flush();
  assert.equal(quotaGets, quotaAfterBoot + 2, "trailing throttled quota fetch runs once");
  assert.equal(threadGets, threadsBeforeQuota, "throttled quota fetch never triggers /api/threads");
  assert.match(app.$("super-statusline").innerHTML, /58%/);

  // 60s safety-net quota poll still fires when timer expires.
  await app.runTimers(60000);
  await flush();
  assert.equal(quotaGets, quotaAfterBoot + 3, "60s safety-net quota timer triggers revalidation");

  // 5. base_path prefix propagates to EventSource URL (/_super/api/events).
  const prefixed = makeMockEventSource();
  loadSuperApp("super.js", {
    html: pageBodyHTML(),
    fetch: fetchImpl,
    eventSource: prefixed.MockEventSource,
    config: { base_path: "/_super" },
  });
  await flush();
  assert.equal(prefixed.instances.length, 1);
  assert.equal(prefixed.instances[0].url, "/_super/api/events", "EventSource honors base_path");
});

test("Batch 3B SSE: error falls back immediately to Batch 2 adaptive polling, reconnects with exponential backoff, and catches up on reconnect hello", async () => {
  const { MockEventSource, instances } = makeMockEventSource();
  let workingFlag = true;
  let threadGets = 0;
  let quotaGets = 0;

  const fetchImpl = async (url) => {
    const parsed = new URL(url, ORIGIN);
    if (parsed.pathname === "/api/super/config") return jsonResponse(404, {});
    if (parsed.pathname === "/api/quota") {
      quotaGets += 1;
      return jsonResponse(200, { statusline: { slot: "slot-a", model: "Pro", quota_5h_pct: 90, updated_at: "2026-12-06T08:00:00Z" } });
    }
    if (parsed.pathname === "/api/threads") {
      threadGets += 1;
      return jsonResponse(200, {
        threads: [{ id: "th-1", title: "测试", working: workingFlag, done: false, updated_at: "2026-12-06T08:00:00Z", messages: [] }],
        counts: { active: 1, working: workingFlag ? 1 : 0, done: 0, total: 1, unread: 0 },
      });
    }
    return jsonResponse(404, {});
  };

  const app = loadSuperApp("super.js", { html: pageBodyHTML(), fetch: fetchImpl, eventSource: MockEventSource });
  await flush();
  await flush();

  instances[0].emit("hello", { threads_rev: "t1", quota_rev: "q1" });
  await flush();
  assert.equal(app.pendingTimers(45000), 1);
  assert.equal(app.pendingTimers(60000), 1);

  // 1. Stream error closes EventSource, immediately restores active 3500ms polling & 15000ms quota polling, and backs off 3000ms.
  instances[0].emit("error");
  assert.equal(instances[0].closed, true, "broken EventSource is closed immediately");
  assert.equal(app.pendingTimers(45000), 0, "45s timer replaced immediately on SSE error");
  assert.equal(app.pendingTimers(60000), 0, "60s quota timer replaced immediately on SSE error");
  assert.equal(app.pendingTimers(3500), 1, "falls back immediately to 3500ms active polling");
  assert.equal(app.pendingTimers(15000), 1, "falls back immediately to 15000ms quota polling");
  assert.equal(app.pendingTimers(3000), 1, "1st SSE reconnect backoff is 3000ms");

  // Stale EventSource events after close are ignored.
  const getsBeforeStale = threadGets;
  instances[0].emit("threads", { rev: "t-stale" });
  await flush();
  assert.equal(threadGets, getsBeforeStale, "stale closed EventSource events are ignored");

  // 2. While disconnected, idle board seamlessly adapts to 12000ms polling.
  workingFlag = false;
  await app.poll();
  assert.equal(app.pendingTimers(3500), 0);
  assert.equal(app.pendingTimers(12000), 1, "idle disconnected board seamlessly uses 12000ms adaptive poll");

  // 3. Exponential reconnect backoff: 3000 -> 6000 -> 15000 -> 30000 -> 60000 -> 60000.
  const reconnectMs = () => app.timersList().filter((t) => t.name === "onSseReconnect").map((t) => t.ms);
  assert.deepEqual(reconnectMs(), [3000]);
  await app.runTimersWhere((t) => t.name === "onSseReconnect");
  assert.equal(instances.length, 2, "reconnect attempt #1 opens after 3000ms");
  instances[1].emit("error");
  assert.equal(instances[1].closed, true);
  assert.equal(app.pendingTimers(12000), 1, "idle 12000ms fallback stays active across SSE retry errors");
  assert.deepEqual(reconnectMs(), [6000], "2nd SSE reconnect backoff is 6000ms");

  await app.runTimersWhere((t) => t.name === "onSseReconnect");
  assert.equal(instances.length, 3);
  instances[2].emit("error");
  assert.deepEqual(reconnectMs(), [15000], "3rd SSE reconnect backoff is 15000ms");

  await app.runTimersWhere((t) => t.name === "onSseReconnect");
  assert.equal(instances.length, 4);
  instances[3].emit("error");
  assert.deepEqual(reconnectMs(), [30000], "4th SSE reconnect backoff is 30000ms");

  await app.runTimersWhere((t) => t.name === "onSseReconnect");
  assert.equal(instances.length, 5);
  instances[4].emit("error");
  assert.deepEqual(reconnectMs(), [60000], "5th SSE reconnect backoff caps at 60000ms");

  await app.runTimersWhere((t) => t.name === "onSseReconnect");
  assert.equal(instances.length, 6);

  // 4. Reconnect hello with changed threads_rev & quota_rev triggers catch-up fetches and relaxes back to 45s/60s!
  app.advance(5000);
  const threadsBeforeReconnect = threadGets;
  const quotaBeforeReconnect = quotaGets;
  instances[5].emit("hello", { threads_rev: "t2", quota_rev: "q2" });
  await flush();
  await flush();
  assert.equal(threadGets, threadsBeforeReconnect + 1, "reconnect hello with new threads_rev performs catch-up fetchThreads");
  assert.equal(quotaGets, quotaBeforeReconnect + 1, "reconnect hello with new quota_rev performs catch-up fetchQuota");
  assert.equal(app.pendingTimers(45000), 1, "reconnected SSE relaxes poll back to 45000ms");
  assert.equal(app.pendingTimers(60000), 1, "reconnected SSE relaxes quota back to 60000ms");
  assert.equal(app.pendingTimers(12000), 0);

  // Error count was reset on hello: a future error starts backoff at 3000ms again.
  instances[5].emit("error");
  assert.equal(app.pendingTimers(3000), 1, "successful hello resets SSE backoff counter to 3000ms");
});

test("Batch 3B SSE: visibilitychange, pagehide/pageshow, online, beforeunload lifecycle & concurrent in-flight threads hint", async () => {
  const { MockEventSource, instances } = makeMockEventSource();
  let threadGets = 0;
  let holdThreadResolve = null;

  const fetchImpl = (url) => {
    const parsed = new URL(url, ORIGIN);
    if (parsed.pathname === "/api/quota" || parsed.pathname === "/api/super/config") {
      return Promise.resolve(jsonResponse(404, {}));
    }
    if (parsed.pathname === "/api/threads") {
      threadGets += 1;
      const body = {
        threads: [{ id: "th-1", title: `轮次 #${threadGets}`, working: false, done: false, updated_at: "2026-12-06T08:00:00Z", messages: [] }],
        counts: { active: 1, working: 0, done: 0, total: 1, unread: 0 },
      };
      if (holdThreadResolve === "arm") {
        return new Promise((resolve) => {
          holdThreadResolve = () => resolve(jsonResponse(200, body));
        });
      }
      return Promise.resolve(jsonResponse(200, body));
    }
    return Promise.resolve(jsonResponse(404, {}));
  };

  const app = loadSuperApp("super.js", { html: pageBodyHTML(), fetch: fetchImpl, eventSource: MockEventSource });
  await flush();
  await flush();
  assert.equal(instances.length, 1);
  instances[0].emit("hello", { threads_rev: "t1", quota_rev: "q1" });
  await flush();
  assert.equal(app.pendingTimers(45000), 1);

  // 1. visibilitychange -> hidden closes EventSource and cancels all timers.
  await app.setHidden(true);
  assert.equal(instances[0].closed, true, "hiding page closes EventSource cleanly");
  assert.equal(app.pendingTimers(45000), 0);
  assert.equal(app.pendingTimers(60000), 0);
  assert.equal(app.pendingTimers(3000), 0);

  // 2. visibilitychange -> visible reconnects EventSource and performs catch-up fetchThreads.
  const getsBeforeShow = threadGets;
  await app.setHidden(false);
  await flush();
  assert.equal(instances.length, 2, "returning to foreground opens fresh EventSource");
  assert.equal(instances[1].closed, false);
  assert.equal(threadGets, getsBeforeShow + 1, "returning to foreground catches up threads");
  instances[1].emit("hello", { threads_rev: "t1", quota_rev: "q1" });
  await flush();
  assert.equal(app.pendingTimers(45000), 1);

  // 3. pagehide closes stream; persisted pageshow reconnects and catches up.
  app.emit("pagehide", { type: "pagehide" });
  assert.equal(instances[1].closed, true, "pagehide closes EventSource");
  const getsBeforePageshow = threadGets;
  app.emit("pageshow", { type: "pageshow", persisted: true });
  await flush();
  assert.equal(instances.length, 3, "persisted pageshow reconnects EventSource");
  assert.equal(threadGets, getsBeforePageshow + 1, "persisted pageshow catches up threads");

  // 4. online immediately cancels pending SSE backoff and reconnects.
  instances[2].emit("error");
  assert.equal(instances[2].closed, true);
  assert.equal(app.pendingTimers(3000), 1);
  const getsBeforeOnline = threadGets;
  app.emit("online", { type: "online" });
  await flush();
  assert.equal(app.pendingTimers(3000), 0, "online cancels SSE backoff timer");
  assert.equal(instances.length, 4, "online reconnects EventSource immediately");
  assert.equal(threadGets, getsBeforeOnline + 1, "online catches up threads");
  instances[3].emit("hello", { threads_rev: "t1", quota_rev: "q1" });
  await flush();

  // 5. Concurrent event: threads arriving while fetchThreads is in flight queues one follow-up fetch (no lost rev).
  const getsBeforeBurst = threadGets;
  holdThreadResolve = "arm";
  instances[3].emit("threads", { rev: "t2" });
  assert.equal(threadGets, getsBeforeBurst + 1);
  assert.equal(typeof holdThreadResolve, "function");
  instances[3].emit("threads", { rev: "t3" });
  assert.equal(threadGets, getsBeforeBurst + 1, "does not overlap concurrent fetchThreads");
  const release = holdThreadResolve;
  holdThreadResolve = null;
  release();
  await flush();
  await flush();
  assert.equal(threadGets, getsBeforeBurst + 2, "follow-up fetchThreads runs immediately after in-flight request completes");

  // 6. beforeunload closes EventSource cleanly.
  app.emit("beforeunload", { type: "beforeunload" });
  assert.equal(instances[3].closed, true, "beforeunload closes EventSource cleanly");
});

test("native lightbox: duplicate-path thumbnails focus clicked item & overwritten same-path file adapts immediately with zero size cache", async () => {
  const { core, document } = loadCoreWithParsingDOM();
  core.setImageRoots([`${ROOT}/threads`]);

  const abs = `${ROOT}/threads/t100.d/preview.png`;
  const scope = document.createElement("div");
  scope.className = "sv-md sv-media-scope";
  scope.innerHTML =
    core.renderSafeMarkdown(`![Old](${abs})`) +
    core.renderSafeMarkdown(`![New](${abs})`);
  document.body.appendChild(scope);

  const links = scope.querySelectorAll("a.sv-img");
  assert.equal(links.length, 2);
  links[0].querySelector("img.sv-img-el").setAttribute("src", `${THUMB(abs)}&v=1`);
  links[1].querySelector("img.sv-img-el").setAttribute("src", `${THUMB(abs)}&v=2`);
  for (const link of links) {
    const img = link.querySelector("img.sv-img-el");
    img.complete = true;
    img.naturalWidth = 640;
    img.naturalHeight = 360;
  }
  core.hydrateMedia(scope, {});

  // Click second (newer) thumbnail -> focuses item 2 / 2 with its own caption and msrc.
  links[1].click();
  const lb1 = document.body.querySelector(".sv-lb");
  assert.ok(lb1);
  assert.equal(lb1.querySelector(".sv-lb-counter").textContent, "2 / 2", "focuses clicked second thumbnail");
  assert.equal(lb1.querySelector(".sv-lb-caption").textContent, "New");
  assert.equal(lb1.querySelector(".sv-lb-thumb").src, `${THUMB(abs)}&v=2`);
  const img1 = lb1.querySelector(".sv-lb-img");
  assert.equal(img1.src, IMG(abs));
  // First open: landscape 2400x1200 in 1000x800 stage (fit 800x400 -> 1:1 scale = 3x).
  lb1.querySelector(".sv-lb-stage").getBoundingClientRect = () => ({ left: 0, top: 0, width: 1000, height: 800 });
  img1.getBoundingClientRect = () => ({ left: 100, top: 200, width: 800, height: 400 });
  img1.naturalWidth = 2400;
  img1.naturalHeight = 1200;
  img1.complete = true;
  img1.fire("load");
  lb1.querySelector(".sv-lb-zoom-btn").click();
  assert.equal(Number(lb1.dataset.scale), 3, "1:1 zooms landscape image to 2400 / 800 = 3x");
  core.closeImageViewer();

  // Overwrite same file on disk with tall portrait 1000x2000 -> reopening has zero stale cached dimensions!
  links[0].click();
  const lb2 = document.body.querySelector(".sv-lb");
  assert.ok(lb2);
  assert.equal(lb2.querySelector(".sv-lb-counter").textContent, "1 / 2", "focuses clicked first thumbnail");
  assert.equal(lb2.querySelector(".sv-lb-caption").textContent, "Old");
  const img2 = lb2.querySelector(".sv-lb-img");
  lb2.querySelector(".sv-lb-stage").getBoundingClientRect = () => ({ left: 0, top: 0, width: 1000, height: 800 });
  img2.getBoundingClientRect = () => ({ left: 325, top: 50, width: 350, height: 700 });
  img2.naturalWidth = 1000;
  img2.naturalHeight = 2000;
  img2.complete = true;
  img2.fire("load");
  lb2.querySelector(".sv-lb-zoom-btn").click();
  assert.equal(Math.round(Number(lb2.dataset.scale) * 100) / 100, Math.round((1000 / 350) * 100) / 100, "recomputes fresh 1:1 ratio for overwritten portrait dimensions");
  core.closeImageViewer();
});

test("native lightbox desktop interactions: 1:1/fit toggle, wheel zoom, dblclick zoom, keyboard +/-/0, drag-pan clamping, and error retry", () => {
  const { core, document, listeners, key, winEmit } = loadCoreWithParsingDOM();
  core.setImageRoots([`${ROOT}/threads`]);
  const a = `${ROOT}/threads/t200.d/wide.png`;
  const b = `${ROOT}/threads/t200.d/small.png`;
  const scope = document.createElement("div");
  scope.className = "sv-md sv-media-scope";
  scope.innerHTML = core.renderSafeMarkdown(`![Wide](${a}) ![Small](${b})`);
  document.body.appendChild(scope);
  core.hydrateMedia(scope, {});

  scope.querySelectorAll("a.sv-img")[0].click();
  const lb = document.body.querySelector(".sv-lb");
  const stage = lb.querySelector(".sv-lb-stage");
  const zoomBtn = lb.querySelector(".sv-lb-zoom-btn");
  stage.getBoundingClientRect = () => ({ left: 0, top: 0, width: 1000, height: 800 });

  const wireImg = (w, h, natW, natH) => {
    const img = lb.querySelector(".sv-lb-img");
    img.getBoundingClientRect = () => ({
      left: (1000 - w) / 2,
      top: (800 - h) / 2,
      width: w,
      height: h,
    });
    img.naturalWidth = natW;
    img.naturalHeight = natH;
    img.complete = true;
    img.fire("load");
    return img;
  };

  // 1. 1:1 / 适配 toggle on large image (2400x1800 fit into 800x600 -> 3x).
  let img = wireImg(800, 600, 2400, 1800);
  assert.equal(zoomBtn.textContent, "1:1");
  assert.equal(zoomBtn.getAttribute("aria-pressed"), "false");
  zoomBtn.click();
  assert.equal(Number(lb.dataset.scale), 3);
  assert.equal(zoomBtn.textContent, "适配");
  assert.equal(zoomBtn.getAttribute("aria-pressed"), "true");
  assert.equal(zoomBtn.classList.contains("is-active"), true);
  assert.equal(lb.classList.contains("is-zoomed"), true);

  // 2. Left-button drag panning with strict edge clamping (scaledW=2400, vpW=1000 -> maxTx=700; scaledH=1800, vpH=800 -> maxTy=500).
  const md = img.fire("mousedown", { button: 0, clientX: 500, clientY: 400 });
  assert.equal(md.defaultPrevented, true);
  assert.equal(lb.classList.contains("is-dragging"), true);
  winEmit("mousemove", { clientX: 2500, clientY: -2000 });
  assert.equal(Number(lb.dataset.tx), 700, "horizontal drag clamps cleanly to left edge");
  assert.equal(Number(lb.dataset.ty), -500, "vertical drag clamps cleanly to bottom edge");
  winEmit("mousemove", { clientX: -2500, clientY: 2500 });
  assert.equal(Number(lb.dataset.tx), -700, "horizontal drag clamps cleanly to right edge");
  assert.equal(Number(lb.dataset.ty), 500, "vertical drag clamps cleanly to top edge");
  winEmit("mouseup", { clientX: -2500, clientY: 2500 });
  assert.equal(lb.classList.contains("is-dragging"), false);
  assert.equal((listeners.mousemove || []).length, 0, "mousemove detached on mouseup");
  assert.equal((listeners.mouseup || []).length, 0, "mouseup detached on mouseup");
  // Releasing a drag over the backdrop must NOT accidentally close the lightbox.
  lb.querySelector(".sv-lb-canvas").click();
  assert.equal(core.isImageViewerOpen(), true, "click immediately after drag does not close");

  // Toggle back to fit via 适配 button.
  zoomBtn.click();
  assert.equal(Number(lb.dataset.scale), 1);
  assert.equal(Number(lb.dataset.tx), 0);
  assert.equal(Number(lb.dataset.ty), 0);
  assert.equal(img.style.transform, "");
  assert.equal(zoomBtn.textContent, "1:1");

  // 3. Mouse wheel zoom centered around cursor & clamped [1..5], snapping cleanly back to 1.
  const wh1 = stage.fire("wheel", { deltaY: -120, clientX: 700, clientY: 400 });
  assert.equal(wh1.defaultPrevented, true);
  const sAfterWheel = Number(lb.dataset.scale);
  assert.ok(sAfterWheel > 1.2 && sAfterWheel < 2, `wheel zooms smoothly (${sAfterWheel})`);
  assert.ok(Number(lb.dataset.tx) <= 0, "zooming right of center shifts image left to anchor cursor");
  for (let i = 0; i < 20; i += 1) stage.fire("wheel", { deltaY: -180, clientX: 700, clientY: 400 });
  assert.equal(Number(lb.dataset.scale), 5, "wheel zoom clamps at 5x");
  for (let i = 0; i < 30; i += 1) stage.fire("wheel", { deltaY: 180, clientX: 500, clientY: 400 });
  assert.equal(Number(lb.dataset.scale), 1, "wheel zoom out snaps cleanly to fit");
  assert.equal(Number(lb.dataset.tx), 0);
  assert.equal(Number(lb.dataset.ty), 0);

  // 4. Double-click toggles fit <-> zoomed centered around click point.
  img.fire("dblclick", { clientX: 700, clientY: 300 });
  assert.equal(Number(lb.dataset.scale), 3, "dblclick zooms to max(2, naturalScale) clamped <= 5");
  assert.ok(Number(lb.dataset.tx) < 0, "dblclick anchors right-of-center click point");
  assert.ok(Number(lb.dataset.ty) > 0, "dblclick anchors above-center click point");
  img.fire("dblclick", { clientX: 700, clientY: 300 });
  assert.equal(Number(lb.dataset.scale), 1, "second dblclick resets to fit");

  // 5. Keyboard +, =, -, _, 0 zoom controls.
  key("keydown", "+");
  assert.ok(Number(lb.dataset.scale) > 1.2, "+ zooms in");
  const sPlus = Number(lb.dataset.scale);
  key("keydown", "=");
  assert.ok(Number(lb.dataset.scale) > sPlus, "= zooms in further");
  key("keydown", "-");
  assert.ok(Number(lb.dataset.scale) < sPlus * 1.35, "- zooms out");
  key("keydown", "_");
  assert.equal(Number(lb.dataset.scale), 1, "_ zooms back down to fit");
  key("keydown", "+");
  assert.ok(Number(lb.dataset.scale) > 1.2);
  key("keydown", "0");
  assert.equal(Number(lb.dataset.scale), 1, "0 resets to fit");

  // 6. Small image (smaller than viewport) toggles to 2x on 1:1 button.
  key("keydown", "ArrowRight");
  assert.equal(lb.querySelector(".sv-lb-counter").textContent, "2 / 2");
  img = wireImg(300, 200, 300, 200);
  zoomBtn.click();
  assert.equal(Number(lb.dataset.scale), 2, "small image toggles to 2x");
  assert.equal(zoomBtn.textContent, "适配");

  // 7. Error state + cache-busted Retry recovery.
  key("keydown", "ArrowLeft");
  const failImg = lb.querySelector(".sv-lb-img");
  failImg.fire("error");
  const errPanel = lb.querySelector(".sv-lb-error");
  assert.equal(errPanel.hidden, false, "error panel shown on load failure");
  assert.equal(lb.querySelector(".sv-lb-error-name").textContent, "Wide");
  assert.equal(lb.querySelector(".sv-lb-error-open").getAttribute("href"), IMG(a));
  assert.equal(zoomBtn.disabled, true, "zoom button disabled while in error state");
  assert.equal(failImg.hidden, true);
  // Clicking inside the error panel must NOT close the lightbox.
  errPanel.click();
  assert.equal(core.isImageViewerOpen(), true);
  // Clicking Retry triggers a fresh cache-busted reload and recovers on load.
  lb.querySelector(".sv-lb-error-retry").click();
  assert.equal(errPanel.hidden, true, "retry hides error panel");
  assert.equal(lb.querySelector(".sv-lb-spinner").hidden, false, "retry shows spinner");
  const retryImg = lb.querySelector(".sv-lb-img");
  assert.match(retryImg.src, /[?&]_r=/, "retry uses cache-safe reload URL");
  retryImg.naturalWidth = 1200;
  retryImg.naturalHeight = 800;
  retryImg.complete = true;
  retryImg.fire("load");
  assert.equal(lb.querySelector(".sv-lb-spinner").hidden, true);
  assert.equal(errPanel.hidden, true);
  assert.equal(zoomBtn.disabled, false);

  core.closeImageViewer();
  assert.equal(document.body.querySelector(".sv-lb"), null);
});

test("native lightbox touch interactions: pinch-to-zoom, zoomed pan isolation, double-tap, horizontal swipe, and vertical swipe-down dismiss", () => {
  let fakeNow = 1000;
  const { core, document, ctx } = loadCoreWithParsingDOM();
  ctx.Date = { now: () => fakeNow };
  core.setImageRoots([`${ROOT}/threads`]);

  const a = `${ROOT}/threads/t300.d/one.png`;
  const b = `${ROOT}/threads/t300.d/two.png`;
  const scope = document.createElement("div");
  scope.className = "sv-md sv-media-scope";
  scope.innerHTML = core.renderSafeMarkdown(`![One](${a}) ![Two](${b})`);
  document.body.appendChild(scope);
  core.hydrateMedia(scope, {});

  scope.querySelectorAll("a.sv-img")[0].click();
  const lb = document.body.querySelector(".sv-lb");
  const stage = lb.querySelector(".sv-lb-stage");
  const canvas = lb.querySelector(".sv-lb-canvas");
  stage.getBoundingClientRect = () => ({ left: 0, top: 0, width: 400, height: 800 });

  const wireTouchImg = (w = 400, h = 300, natW = 1200, natH = 900) => {
    const img = lb.querySelector(".sv-lb-img");
    img.getBoundingClientRect = () => ({ left: (400 - w) / 2, top: (800 - h) / 2, width: w, height: h });
    img.naturalWidth = natW;
    img.naturalHeight = natH;
    img.complete = true;
    img.fire("load");
    return img;
  };
  let img = wireTouchImg();

  // 1. Two-finger pinch-to-zoom (distance 100 -> 250 = 2.5x).
  stage.fire("touchstart", { touches: [{ clientX: 150, clientY: 400 }, { clientX: 250, clientY: 400 }] });
  const pinchEv = stage.fire("touchmove", { touches: [{ clientX: 75, clientY: 400 }, { clientX: 325, clientY: 400 }] });
  assert.equal(pinchEv.defaultPrevented, true);
  assert.equal(Number(lb.dataset.scale), 2.5, "two-finger pinch scales cleanly around midpoint");
  stage.fire("touchend", { touches: [] });

  // 2. Single-finger pan while zoomed stays clamped and does NOT navigate slides or dismiss.
  stage.fire("touchstart", { touches: [{ clientX: 200, clientY: 400 }] });
  const panEv = stage.fire("touchmove", { touches: [{ clientX: 50, clientY: 600 }] });
  assert.equal(panEv.defaultPrevented, true);
  stage.fire("touchend", { touches: [] });
  assert.equal(core.isImageViewerOpen(), true, "zoomed pan does not dismiss");
  assert.equal(lb.querySelector(".sv-lb-counter").textContent, "1 / 2", "zoomed pan does not swipe slides");
  assert.ok(Number(lb.dataset.tx) < 0, "zoomed single-finger pan translates horizontally");

  // 3. Double-tap resets zoomed image to fit, and another double-tap zooms back in!
  fakeNow += 500;
  img.fire("touchstart", { touches: [{ clientX: 200, clientY: 400 }] });
  img.fire("touchend", { touches: [] });
  fakeNow += 120;
  img.fire("touchstart", { touches: [{ clientX: 202, clientY: 402 }] });
  img.fire("touchend", { touches: [] });
  assert.equal(Number(lb.dataset.scale), 1, "double-tap while zoomed resets to fit");

  fakeNow += 500;
  img.fire("touchstart", { touches: [{ clientX: 220, clientY: 400 }] });
  img.fire("touchend", { touches: [] });
  fakeNow += 100;
  img.fire("touchstart", { touches: [{ clientX: 222, clientY: 400 }] });
  img.fire("touchend", { touches: [] });
  assert.equal(Number(lb.dataset.scale), 3, "double-tap while fit zooms to naturalScale (3x)");

  // Reset to fit for unzoomed swipe tests.
  lb.querySelector(".sv-lb-zoom-btn").click();
  assert.equal(Number(lb.dataset.scale), 1);

  // 4. Unzoomed horizontal swipe below threshold snaps back without navigating.
  stage.fire("touchstart", { touches: [{ clientX: 240, clientY: 400 }] });
  stage.fire("touchmove", { touches: [{ clientX: 200, clientY: 402 }] });
  assert.match(canvas.style.transform, /translate3d\(-40px/, "gives live horizontal drag feedback");
  stage.fire("touchend", { touches: [] });
  assert.equal(lb.querySelector(".sv-lb-counter").textContent, "1 / 2", "short swipe stays on slide 1");
  assert.equal(canvas.style.transform, "", "snaps canvas back after short swipe");

  // 5. Unzoomed horizontal swipe > 55px advances to next slide, then swipe right goes back.
  stage.fire("touchstart", { touches: [{ clientX: 260, clientY: 400 }] });
  stage.fire("touchmove", { touches: [{ clientX: 160, clientY: 405 }] });
  stage.fire("touchend", { touches: [] });
  assert.equal(lb.querySelector(".sv-lb-counter").textContent, "2 / 2", "left swipe > 55px navigates to next slide");
  wireTouchImg();

  stage.fire("touchstart", { touches: [{ clientX: 120, clientY: 400 }] });
  stage.fire("touchmove", { touches: [{ clientX: 220, clientY: 404 }] });
  stage.fire("touchend", { touches: [] });
  assert.equal(lb.querySelector(".sv-lb-counter").textContent, "1 / 2", "right swipe > 55px navigates to previous slide");
  wireTouchImg();

  // 6. Unzoomed vertical downward swipe < 90px snaps back; > 90px dismisses lightbox cleanly.
  stage.fire("touchstart", { touches: [{ clientX: 200, clientY: 300 }] });
  stage.fire("touchmove", { touches: [{ clientX: 202, clientY: 350 }] });
  assert.match(canvas.style.transform, /translate3d\(0, 50px/, "gives live vertical drag feedback");
  assert.ok(Number(lb.querySelector(".sv-lb-backdrop").style.opacity) < 1, "dims backdrop during swipe-down");
  stage.fire("touchend", { touches: [] });
  assert.equal(core.isImageViewerOpen(), true, "short downward swipe snaps back without closing");
  assert.equal(canvas.style.transform, "");

  stage.fire("touchstart", { touches: [{ clientX: 200, clientY: 300 }] });
  stage.fire("touchmove", { touches: [{ clientX: 204, clientY: 430 }] });
  stage.fire("touchend", { touches: [] });
  assert.equal(core.isImageViewerOpen(), false, "vertical downward swipe > 90px dismisses lightbox");
  assert.equal(document.body.querySelector(".sv-lb"), null, "overlay removed completely on swipe dismiss");
});

test("composer autosize avoids collapsing flex layout during multi-paragraph edits and preserves bottom-pin/history scroll", async () => {
  // 1. Unit-level autosize checks: stillCapped fast-path + composer-box minHeight lock + column-flex safety.
  const { core, document } = loadCoreWithParsingDOM({
    getComputedStyle: (node) => {
      if (node && node.className === "col-flex") {
        return { display: "flex", flexDirection: "column" };
      }
      return { lineHeight: "20px", paddingTop: "6px", paddingBottom: "6px", borderTopWidth: "0px", borderBottomWidth: "0px" };
    },
  });

  const composerForm = document.createElement("form");
  composerForm.className = "sv-composer";
  const composerBox = document.createElement("div");
  composerBox.className = "sv-composer-box";
  composerBox.getBoundingClientRect = () => ({ height: 124 });
  composerForm.appendChild(composerBox);
  const ta = document.createElement("textarea");
  Object.defineProperty(ta, "clientWidth", { value: 400, configurable: true });
  composerBox.appendChild(ta);
  document.body.appendChild(composerForm);

  // Track every assignment to ta.style.height and composerBox.style.minHeight while measuring scrollHeight.
  const heightWrites = [];
  let lockMinHeightDuringAuto = null;
  let _taHeight = "";
  let _measuredScrollH = 260;
  Object.defineProperty(ta.style, "height", {
    get: () => _taHeight,
    set: (v) => {
      _taHeight = String(v);
      heightWrites.push(_taHeight);
    },
    configurable: true,
  });
  Object.defineProperty(ta, "scrollHeight", {
    get: () => {
      if (_taHeight === "auto") lockMinHeightDuringAuto = composerBox.style.minHeight;
      return _measuredScrollH;
    },
    configurable: true,
  });

  // Seed multi-paragraph draft exceeding maxRows=5 (max = 5*20 + 12 = 112px).
  ta.value = "第一段\n\n第二段\n\n第三段\n\n第四段\n\n第五段\n\n第六段";
  ta.scrollTop = 120;
  core.autosize(ta, 5);
  assert.equal(ta.style.height, "112px");
  assert.equal(ta.style.overflowY, "auto");
  assert.equal(composerBox.style.minHeight, "", "minHeight lock restored after initial autosize");

  // Mid-text edit while already capped & still overflowing: must hit stillCapped fast-path (ZERO height='auto'!).
  heightWrites.length = 0;
  lockMinHeightDuringAuto = null;
  ta.value = "第一段修改\n\n第二段\n\n第三段\n\n第四段\n\n第五段\n\n第六段";
  ta.scrollTop = 120;
  const cappedResized = core.autosize(ta, 5);
  assert.equal(cappedResized, false, "capped mid-text edit does not resize textarea");
  assert.deepEqual(heightWrites, [], "stillCapped fast-path never writes height='auto'");
  assert.equal(ta.scrollTop, 120, "internal textarea scrollTop preserved");

  // Mid-text edit on a 4-line draft (< max = 112px): must lock .sv-composer-box minHeight during height='auto'.
  _measuredScrollH = 92;
  composerBox.getBoundingClientRect = () => ({ height: 104 });
  ta.value = "第一行\n第二行\n第三行\n第四行";
  core.autosize(ta, 5);
  assert.equal(ta.style.height, "92px");

  heightWrites.length = 0;
  lockMinHeightDuringAuto = null;
  ta.value = "第一行\n中段插入\n第三行\n第四行";
  const fourLineResized = core.autosize(ta, 5);
  assert.equal(fourLineResized, false);
  assert.equal(lockMinHeightDuringAuto, "104px", "locks .sv-composer-box minHeight while textarea is height='auto'");
  assert.equal(composerBox.style.minHeight, "", "restores .sv-composer-box minHeight immediately after measurement");
  assert.equal(ta.style.height, "92px");

  // Shrinking from 4 lines (92px) to 3 lines (72px) still measures and shrinks accurately.
  _measuredScrollH = 72;
  lockMinHeightDuringAuto = null;
  ta.value = "第一行\n第二行\n第三行";
  const shrank = core.autosize(ta, 5);
  assert.equal(shrank, true, "shrinking from 4 lines to 3 lines reports resize");
  assert.equal(lockMinHeightDuringAuto, "104px");
  assert.equal(composerBox.style.minHeight, "");
  assert.equal(ta.style.height, "72px");

  // Column-flex parent safety: skips direct column-flex parent and locks its outer container instead.
  const outerWrap = document.createElement("div");
  outerWrap.getBoundingClientRect = () => ({ height: 180 });
  const colFlex = document.createElement("div");
  colFlex.className = "col-flex";
  colFlex.getBoundingClientRect = () => ({ height: 180 });
  const ta2 = document.createElement("textarea");
  Object.defineProperty(ta2, "clientWidth", { value: 360, configurable: true });
  let outerMinDuringAuto = null;
  let colMinDuringAuto = null;
  let _ta2H = "";
  Object.defineProperty(ta2.style, "height", {
    get: () => _ta2H,
    set: (v) => { _ta2H = String(v); },
    configurable: true,
  });
  Object.defineProperty(ta2, "scrollHeight", {
    get: () => {
      if (_ta2H === "auto") {
        outerMinDuringAuto = outerWrap.style.minHeight;
        colMinDuringAuto = colFlex.style.minHeight;
      }
      return 72;
    },
    configurable: true,
  });
  colFlex.appendChild(ta2);
  outerWrap.appendChild(colFlex);
  document.body.appendChild(outerWrap);
  ta2.value = "a\nb\nc";
  core.autosize(ta2, 6);
  assert.equal(colMinDuringAuto || "", "", "never locks direct column-flex parent");
  assert.equal(outerMinDuringAuto, "180px", "locks outer non-column-flex wrapper instead");
  assert.equal(outerWrap.style.minHeight, "");

  // 2. Full board integration: syncComposerState keeps pinned stream at bottom when composer grows/shrinks,
  //    and leaves unpinned history scrollTop untouched.
  const board = fakeBoard([
    {
      id: "th-001",
      title: "多段编辑测试",
      working: false,
      done: false,
      updated_at: "2026-12-08T06:00:00Z",
      messages: [
        { id: "m-1", role: "user", text: "第一条消息", ts: "2026-12-08T05:50:00Z" },
        { id: "m-2", role: "super", text: "最后一条消息", ts: "2026-12-08T06:00:00Z" },
      ],
    },
  ]);
  const app = loadSuperApp("super.js", {
    html: pageBodyHTML(),
    narrow: false,
    fetch: board.fetch,
  });
  await flush();
  await flush();

  const detailScroll = app.$("detail-scroll");
  const replyInput = app.$("reply-input");
  let scrollerClientH = 600;
  let scrollerTop = 2400;
  const scrollerScrollH = 3000;
  Object.defineProperty(detailScroll, "clientHeight", { get: () => scrollerClientH, configurable: true });
  Object.defineProperty(detailScroll, "scrollHeight", { get: () => scrollerScrollH, configurable: true });
  Object.defineProperty(detailScroll, "scrollTop", {
    get: () => scrollerTop,
    set: (v) => {
      const maxTop = Math.max(0, scrollerScrollH - scrollerClientH);
      scrollerTop = Math.max(0, Math.min(maxTop, Number(v) || 0));
    },
    configurable: true,
  });
  Object.defineProperty(replyInput, "clientWidth", { value: 600, configurable: true });

  // Pin at exact bottom (dist = 0).
  detailScroll.scrollTop = scrollerScrollH;
  detailScroll.fire("scroll");
  assert.equal(detailScroll.dataset.pinned, "true");
  assert.equal(detailScroll.scrollTop, 2400);

  // Paste multi-paragraph text: composer grows by +80px -> scrollerClientH shrinks 600 -> 520.
  // syncComposerState must synchronously advance scrollTop to new max (2480) and keep pinned='true'.
  replyInput.scrollHeight = 240;
  scrollerClientH = 520;
  replyInput.value = "第一段\n\n第二段\n\n第三段\n\n第四段\n\n第五段\n\n第六段";
  replyInput.fire("input");
  assert.equal(detailScroll.dataset.pinned, "true", "pasting multi-paragraph text stays pinned");
  assert.equal(detailScroll.scrollTop, 2480, "scrollTop synchronously advances to exact bottom");

  // Mid-text edit while capped: scrollTop stays at 2480, pinned stays true.
  replyInput.value = "第一段改字\n\n第二段\n\n第三段\n\n第四段\n\n第五段\n\n第六段";
  replyInput.fire("input");
  assert.equal(detailScroll.dataset.pinned, "true");
  assert.equal(detailScroll.scrollTop, 2480);

  // Scroll up to read history (unpinned): editing/pasting must NOT move scrollTop or re-pin.
  detailScroll.scrollTop = 700;
  detailScroll.fire("scroll");
  assert.equal(detailScroll.dataset.pinned, "false");
  replyInput.scrollHeight = 92;
  scrollerClientH = 540;
  replyInput.value = "第一行\n第二行\n第三行\n第四行";
  replyInput.fire("input");
  assert.equal(detailScroll.dataset.pinned, "false", "editing while reading history stays unpinned");
  assert.equal(detailScroll.scrollTop, 700, "history reading scrollTop stays completely unchanged");
});

test("file browser inline edit: edit/save, Tab indent, expand/shrink draft preservation, 409 conflict, readonly badge, and unsaved guards", async () => {
  const { core, document, window, ctx: fbRealm } = loadCoreWithParsingDOM();
  fbRealm.URLSearchParams = URLSearchParams;
  const pane = document.createElement("div");
  const backdrop = document.createElement("div");
  const toggleBtn = document.createElement("button");
  const confirms = [];
  window.confirm = (msg) => {
    confirms.push(msg);
    return confirms._next !== false;
  };
  document.body.appendChild(pane);

  let noteContent = "# Notes\nline 2";
  let noteVersion = "v1";
  let nextPutBehavior = "ok"; // "ok" | "conflict"
  const putRequests = [];

  const fetchStub = async (url, opts = {}) => {
    const u = new URL(String(url), "http://localhost");
    const method = (opts.method || "GET").toUpperCase();
    if (u.pathname.endsWith("/files")) {
      return jsonResponse(200, {
        thread_id: "th-edit",
        scope: u.searchParams.get("scope") || "cwd",
        available: true,
        path: "proj",
        current_path: "/work/proj",
        default_path: "proj",
        entries: [
          { name: "notes.md", path: "proj/notes.md", is_dir: false, kind: "markdown", size: noteContent.length },
          { name: "ro.txt", path: "proj/ro.txt", is_dir: false, kind: "text", size: 9 },
          { name: "pic.png", path: "proj/pic.png", is_dir: false, kind: "image", size: 120 },
        ],
        roots: { cwd: { scope: "cwd", available: true, path: "/work/proj" }, artifacts: { scope: "artifacts", available: true, path: "/art" } },
      });
    }
    if (u.pathname.endsWith("/file") && method === "GET") {
      const path = u.searchParams.get("path");
      if (path === "proj/notes.md") {
        return jsonResponse(200, {
          thread_id: "th-edit",
          scope: "cwd",
          path,
          abs_path: "/work/proj/notes.md",
          name: "notes.md",
          kind: "markdown",
          content: noteContent,
          line_count: noteContent.split("\n").length,
          size: noteContent.length,
          writable: true,
          version: noteVersion,
        });
      }
      if (path === "proj/ro.txt") {
        return jsonResponse(200, {
          thread_id: "th-edit",
          scope: "cwd",
          path,
          abs_path: "/work/proj/ro.txt",
          name: "ro.txt",
          kind: "text",
          content: "read-only",
          line_count: 1,
          size: 9,
          writable: false,
          readonly_reason: "文件为只读，没有写入权限",
          version: "ro1",
        });
      }
      if (path === "proj/pic.png") {
        return jsonResponse(200, {
          thread_id: "th-edit",
          scope: "cwd",
          path,
          abs_path: "/work/proj/pic.png",
          name: "pic.png",
          kind: "image",
          size: 120,
          mime: "image/png",
          raw_url: "/api/threads/th-edit/raw?path=proj%2Fpic.png",
        });
      }
    }
    if (u.pathname.endsWith("/file") && method === "PUT") {
      const payload = JSON.parse(opts.body);
      putRequests.push(payload);
      if (nextPutBehavior === "conflict") {
        return textResponse(409, "文件已被其他进程修改，请刷新后重试");
      }
      noteContent = payload.content;
      noteVersion = `v${putRequests.length + 1}`;
      return jsonResponse(200, {
        ok: true,
        thread_id: "th-edit",
        scope: payload.scope,
        path: payload.path,
        abs_path: "/work/proj/notes.md",
        name: "notes.md",
        kind: "markdown",
        content: noteContent,
        line_count: noteContent.split("\n").length,
        size: noteContent.length,
        writable: true,
        version: noteVersion,
      });
    }
    return jsonResponse(404, {});
  };

  const fb = core.createFileBrowser({
    pane,
    backdrop,
    toggleBtn,
    apiBase: "/api",
    fetch: fetchStub,
    storage: memoryStorage(),
    isNarrow: () => false,
  });
  fb.setThread({ id: "th-edit", title: "可编辑测试" });
  toggleBtn.click();
  await flush();
  await flush();

  // 1. Readonly file shows 只读 badge without 编辑 button; image shows neither.
  await fb.openFile("proj/ro.txt");
  assert.equal(pane.querySelector(".sv-report-ro").hidden, false, "readonly badge visible");
  assert.equal(pane.querySelector(".sv-report-edit").hidden, true, "edit button hidden for readonly");
  await fb.openFile("proj/pic.png");
  assert.equal(pane.querySelector(".sv-report-edit"), null, "images have no edit controls");

  // 2. Writable markdown file renders 编辑 button and enters inline editor on click.
  await fb.openFile("proj/notes.md");
  const editBtn = pane.querySelector(".sv-report-edit");
  assert.equal(editBtn.hidden, false, "writable file shows edit button");
  assert.equal(pane.querySelector(".sv-report-ro").hidden, true);
  editBtn.click();
  const sidebarPreview = pane.querySelector(".sv-fb-preview");
  assert.equal(sidebarPreview.classList.contains("is-editing"), true);
  assert.equal(pane.querySelector(".sv-fb-mode-btn").hidden, true, "markdown mode button hidden while editing");
  assert.equal(pane.querySelector(".sv-fb-copy-btn").hidden, true, "copy button hidden while editing");
  assert.equal(pane.querySelector(".sv-fb-expand-btn").hidden, false, "expand button remains available while editing");

  let editor = pane.querySelector("textarea.sv-report-editor");
  assert.equal(editor.value, "# Notes\nline 2");
  editor.selectionStart = 0;
  editor.selectionEnd = 0;
  editor.fire("keydown", { key: "Tab" });
  assert.equal(editor.value, "  # Notes\nline 2", "Tab inserts 2 spaces");
  assert.equal(sidebarPreview.classList.contains("is-dirty"), true, "editing marks preview dirty");
  assert.equal(pane.querySelector(".sv-report-save").classList.contains("is-primary"), true);
  assert.equal(pane.querySelector(".sv-report-editor-status").dataset.tone, "warn");

  // 3. Expanding into modal & shrinking back preserves unsaved edits!
  pane.querySelector(".sv-fb-expand-btn").click();
  const modal = document.body.querySelector(".sv-fb-modal");
  assert.ok(modal, "expanded modal opened");
  assert.equal(modal.classList.contains("is-editing"), true);
  assert.equal(modal.classList.contains("is-dirty"), true);
  const modalEditor = modal.querySelector("textarea.sv-report-editor");
  assert.equal(modalEditor.value, "  # Notes\nline 2", "modal editor retains unsaved draft");
  modalEditor.value = "# Saved From Modal\nbody";
  modalEditor.fire("input");
  fb.closeExpanded();
  editor = pane.querySelector("textarea.sv-report-editor");
  assert.equal(editor.value, "# Saved From Modal\nbody", "shrinking preserves modal edits in sidebar");
  assert.equal(fb.hasUnsavedEdits(), true);

  // 4. Unsaved navigation guard asks confirmation and cancels navigation when declined.
  confirms._next = false;
  pane.querySelector(".sv-fb-back-btn").click();
  assert.equal(confirms.length, 1);
  assert.equal(fb.isEditorOpen(), true, "declining discard keeps editor open");

  // 5. Cmd/Ctrl+S sends PUT and updates preview + 已保存 badge.
  editor.fire("keydown", { key: "s", ctrlKey: true });
  await flush();
  await flush();
  assert.equal(putRequests.length, 1);
  assert.deepEqual(putRequests[0], {
    scope: "cwd",
    base: "boundary",
    path: "proj/notes.md",
    content: "# Saved From Modal\nbody",
    version: "v1",
  });
  assert.equal(fb.isEditorOpen(), false, "successful save exits edit mode");
  assert.equal(fb.hasUnsavedEdits(), false);
  assert.equal(pane.querySelector(".sv-report-saved").hidden, false, "saved badge flashes");
  assert.match(pane.querySelector(".sv-fb-md").innerHTML, /Saved From Modal/);

  // 6. 409 conflict retains edits with error tone, and Escape discards + forces reload.
  nextPutBehavior = "conflict";
  pane.querySelector(".sv-report-edit").click();
  editor = pane.querySelector("textarea.sv-report-editor");
  editor.value = "# Conflict Draft";
  editor.fire("input");
  pane.querySelector(".sv-report-save").click();
  await flush();
  await flush();
  assert.equal(fb.isEditorOpen(), true, "409 keeps editor open with draft intact");
  assert.equal(pane.querySelector(".sv-report-editor-status").dataset.tone, "error");
  assert.match(pane.querySelector(".sv-report-editor-status").textContent, /保存失败：/);

  confirms._next = true;
  assert.equal(fb.handleEscape(), true, "Escape cancels preview edit");
  await flush();
  await flush();
  assert.equal(fb.isEditorOpen(), false);
  assert.match(pane.querySelector(".sv-fb-md").innerHTML, /Saved From Modal/, "discarding conflict reloads server content");
});

test("local video, audio, and arbitrary file links render native players & download chips with strict root/security guards", () => {
  const {
    resolveVideoPath,
    resolveAudioPath,
    resolveLocalFilePath,
    fileStreamURL,
    fileDownloadURL,
    stripMarkdown,
  } = require("./super-core.js");
  const vid = `${ROOT}/threads/t126.d/glb_explorer_actions.mp4`;
  const vid2 = `${ROOT}/threads/t126.d/glb_monsters_bosses_actions.mp4`;
  const aud = `${ROOT}/threads/t126.d/bgm.mp3`;
  const glb = `${ROOT}/threads/t126.d/hero.glb`;
  const zip = `${ROOT}/threads/t126.d/导出 包.zip`;

  // 1. Path resolvers: arbitrary readable local paths pass (outside super/ too!), while sensitive / remote / app-route paths stay blocked.
  const extVid = "/home/alice/work/out/render-demo/compare_v1.mp4";
  const extVid2 = "/rc/runs/demo-spike/turn.mp4";
  const extFile = "/tmp/build-output/model.glb";
  assert.equal(resolveVideoPath(`file://${vid}`), vid);
  assert.equal(resolveVideoPath(`file://${extVid}`), extVid);
  assert.equal(resolveVideoPath(extVid2), extVid2);
  assert.equal(resolveVideoPath("threads/t126.d/glb_explorer_actions.mp4"), vid);
  assert.equal(resolveAudioPath(`file://localhost${aud}`), aud);
  assert.equal(resolveLocalFilePath(`file://${ROOT}/threads/t126.d/%E5%AF%BC%E5%87%BA%20%E5%8C%85.zip`), zip);
  assert.equal(resolveLocalFilePath(`file://${extFile}`), extFile);
  assert.equal(resolveLocalFilePath(`file://${extFile}#L10-L20`), extFile);
  assert.equal(resolveLocalFilePath("/terminal"), "");
  assert.equal(resolveLocalFilePath("/api/threads"), "");
  assert.equal(resolveLocalFilePath(`file:///etc/passwd`), "");
  assert.equal(resolveLocalFilePath(`file:///proc/self/environ`), "");
  assert.equal(resolveLocalFilePath(`file://${ROOT}/threads/.ssh/id_ed25519`), "");
  assert.equal(resolveLocalFilePath(`file:///home/alice/.aws/credentials`), "");
  assert.equal(resolveLocalFilePath(`file://evil.example${glb}`), "");
  assert.equal(resolveLocalFilePath(`file://${ROOT}/threads/t126.d/`), "");
  assert.equal(resolveVideoPath(`file://${ROOT}/threads/../../.ssh/x.mp4`), "");

  // 2. Real t126 + arbitrary non-super/ workspace links render video chips, native <video controls>, download buttons, and deduplicate players.
  const md = [
    `- 主角演练：[glb_explorer_actions.mp4](file://${vid})`,
    `*（原始视频：[glb_explorer_actions.mp4](file://${vid}) 与 [怪物动作](file://${vid2})）*`,
    `外部项目：[compare_v1.mp4](file://${extVid}) 与 ${extVid2}，模型：[model.glb](file://${extFile})`,
    `音频：[配乐](file://${aud})，模型：[hero.glb](file://${glb})，打包：file://${ROOT}/threads/t126.d/%E5%AF%BC%E5%87%BA%20%E5%8C%85.zip`,
    `![纯视频嵌入](file://${ROOT}/threads/t126.d/demo.webm)`,
    `危险链接：[passwd](file:///etc/passwd) [ssh](file://${ROOT}/threads/.ssh/id_rsa) [aws](file:///home/alice/.aws/credentials) [remote](file://evil.example${vid}) [xss](javascript:alert(1))`,
  ].join("\n\n");
  const html = renderSafeMarkdown(md);

  // Video players: glb_explorer_actions.mp4 deduplicated to 1 player, plus vid2, extVid, extVid2, and demo.webm = 5 <video> tags.
  const videos = [...html.matchAll(/<video\b[^>]*\bsrc="([^"]+)"/g)].map((m) => m[1].replaceAll("&amp;", "&"));
  assert.deepEqual(videos, [
    fileStreamURL(vid),
    fileStreamURL(vid2),
    fileStreamURL(extVid),
    fileStreamURL(extVid2),
    fileStreamURL(`${ROOT}/threads/t126.d/demo.webm`),
  ]);
  const escRe = (s) => s.replaceAll("&", "&amp;").replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  assert.match(html, /<video class="sv-video-el" controls playsinline preload="metadata" src="\/api\/file\?path=/);
  assert.match(html, new RegExp(`class="sv-media-dl" href="${escRe(fileDownloadURL(vid))}" download="glb_explorer_actions\\.mp4"`));
  assert.match(html, new RegExp(`class="sv-media-dl" href="${escRe(fileDownloadURL(extVid))}" download="compare_v1\\.mp4"`));

  // Audio player rendered with <audio controls> + download button.
  assert.match(html, new RegExp(`<audio class="sv-audio-el" controls preload="metadata" src="${escRe(fileStreamURL(aud))}">`));

  // Arbitrary readable local files (.glb inside/outside super and bare file:// .zip) render clickable download chips.
  assert.match(html, new RegExp(`<a class="sv-fileref" href="${escRe(fileDownloadURL(extFile))}" download="model\\.glb"`));
  assert.match(html, new RegExp(`<a class="sv-fileref" href="${escRe(fileDownloadURL(glb))}" download="hero\\.glb"`));
  assert.match(html, new RegExp(`<a class="sv-fileref" href="${escRe(fileDownloadURL(zip))}" download="导出 包\\.zip"`));

  // Security: blocked targets never turn into links or media.
  assert.doesNotMatch(html, /href="[^"]*(?:\/etc\/passwd|\.ssh|\.aws|evil\.example|javascript:)/i);
  assert.match(html, /危险链接：passwd ssh aws remote xss/);

  // 3. Plain-text rich renderer detects bare video & file:// attachment links too.
  const rich = renderSafeRichText(`视频 ${vid}，模型 file://${glb}，越界 file:///etc/passwd`);
  assert.match(rich, /<video class="sv-video-el" controls playsinline preload="metadata"/);
  assert.match(rich, /download="hero\.glb"/);
  assert.doesNotMatch(rich, /href="[^"]*\/etc\/passwd/);

  // 4. stripMarkdown labels embedded video/audio cleanly while preserving image behavior.
  assert.equal(stripMarkdown("看 ![动作](threads/t126.d/a.mp4) 和 ![音频](threads/t126.d/a.mp3)"), "看 [视频] 动作 和 [音频] 音频");

  // 5. bindExternalLinks does NOT hijack local file download chips or media download buttons.
  const { core, document } = loadCoreWithParsingDOM();
  const box = document.createElement("div");
  box.innerHTML = core.renderSafeMarkdown(`[hero.glb](file://${glb})`);
  document.body.appendChild(box);
  core.bindExternalLinks(box);
  const dlLink = box.querySelector("a.sv-fileref");
  assert.ok(dlLink, "rendered .sv-fileref link");
  const ev = { type: "click", button: 0, target: dlLink, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() {} };
  box.fire("click", ev);
  assert.equal(ev.defaultPrevented, false, "clicking local file download chip must not open external-link dialog");
  assert.equal(core.isLinkDialogOpen(), false);
});
