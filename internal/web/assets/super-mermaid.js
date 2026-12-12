// Lazy Mermaid rendering keeps the escaped code block as a fallback.
(() => {
  "use strict";

  const selector = ".sv-mermaid";
  const blocks = new WeakMap();
  const cache = new Map();
  const pending = new Map();
  let frame;
  let ready;
  let nextID = 0;

  function openRenderer() {
    if (ready) return ready;
    frame = document.createElement("iframe");
    frame.className = "sv-mermaid-renderer";
    frame.title = "Mermaid";
    frame.tabIndex = -1;
    frame.setAttribute("aria-hidden", "true");
    frame.setAttribute("sandbox", "allow-scripts");
    const base = (document.documentElement.dataset.basePath || "").replace(/\/$/, "");
    frame.src = `${base}/assets/mermaid-frame`;
    ready = new Promise((resolve) => {
      const timeout = window.setTimeout(() => resolve(false), 12000);
      frame.addEventListener("load", () => {
        window.clearTimeout(timeout);
        resolve(true);
      }, { once: true });
    });
    document.body.append(frame);
    return ready;
  }

  window.addEventListener("message", (event) => {
    if (!frame || event.source !== frame.contentWindow || event.origin !== "null") return;
    const request = pending.get(event.data?.id);
    if (request) request(event.data);
  });

  async function render(source, theme) {
    if (!(await openRenderer())) return null;
    return new Promise((resolve) => {
      const id = ++nextID;
      const timeout = window.setTimeout(() => finish(null), 12000);
      const finish = (value) => {
        window.clearTimeout(timeout);
        pending.delete(id);
        resolve(value);
      };
      pending.set(id, finish);
      // The intended sandbox has an opaque origin, so target its window directly.
      frame.contentWindow.postMessage({ id, source, theme }, "*");
    });
  }

  async function enhance(block, theme) {
    if (blocks.get(block) === theme) return;
    const code = block.querySelector(".sv-code");
    const source = code?.querySelector("code")?.textContent;
    if (!source?.trim() || source.length > 50000) return;
    blocks.set(block, theme);
    const key = `${theme}:\n${source}`;
    if (!cache.has(key)) {
      if (cache.size >= 24) cache.delete(cache.keys().next().value);
      cache.set(key, render(source, theme));
    }
    const result = await cache.get(key);
    if (!block.isConnected || blocks.get(block) !== theme) return;
    const existing = block.querySelector(".sv-mermaid-viewport");
    if (!result?.svg) {
      existing?.remove();
      code.hidden = false;
      return;
    }
    const img = document.createElement("img");
    img.alt = result.alt;
    img.src = `data:image/svg+xml;charset=utf-8,${encodeURIComponent(result.svg)}`;
    try {
      await img.decode();
    } catch {
      return;
    }
    if (!block.isConnected || blocks.get(block) !== theme) return;
    img.style.minWidth = `${Math.min(700, Math.round(img.naturalWidth * 0.72))}px`;
    const viewport = existing || document.createElement("div");
    viewport.className = "sv-mermaid-viewport";
    viewport.tabIndex = 0;
    viewport.setAttribute("role", "region");
    viewport.setAttribute("aria-label", img.alt);
    viewport.replaceChildren(img);
    if (!existing) block.append(viewport);
    code.hidden = true;
  }

  function hydrate(scope) {
    const theme = document.documentElement.dataset.theme === "light" ? "light" : "dark";
    for (const block of scope.querySelectorAll(selector)) void enhance(block, theme);
  }

  window.HerdrSuperMermaid = { hydrate };
  hydrate(document);
  new MutationObserver(() => hydrate(document)).observe(document.documentElement, {
    attributes: true,
    attributeFilter: ["data-theme"],
  });
})();
