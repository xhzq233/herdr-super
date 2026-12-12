// This runs in an opaque, sandboxed frame with no network permissions.
(() => {
  "use strict";

  let renderQueue = Promise.resolve();
  window.addEventListener("message", (event) => {
    const { id, source, theme } = event.data || {};
    if (event.source !== window.parent || !Number.isSafeInteger(id) ||
        typeof source !== "string" || source.length > 50000) return;
    const send = (result) => event.source.postMessage({ id, ...result }, event.origin);
    renderQueue = renderQueue.then(async () => {
      const container = document.createElement("div");
      document.body.append(container);
      try {
        const renderer = window.mermaid;
        renderer.initialize({
          startOnLoad: false,
          securityLevel: "strict",
          suppressErrorRendering: true,
          htmlLabels: false,
          theme: theme === "light" ? "default" : "dark",
          themeVariables: { fontFamily: "system-ui, sans-serif" },
          secure: ["secure", "startOnLoad", "securityLevel", "suppressErrorRendering",
            "maxTextSize", "maxEdges", "htmlLabels", "theme", "themeCSS", "themeVariables",
            "fontFamily", "altFontFamily", "dompurifyConfig"],
        });
        const { svg } = await renderer.render(`super-diagram-${id}`, source, container);
        const drawing = new DOMParser().parseFromString(svg, "image/svg+xml").documentElement;
        const bounds = drawing.getAttribute("viewBox")?.trim().split(/[\s,]+/).map(Number);
        const width = bounds?.[2];
        const height = bounds?.[3];
        if (drawing.localName !== "svg" || !Number.isFinite(width) || !Number.isFinite(height) ||
            width <= 0 || height <= 0) throw new Error("Invalid Mermaid SVG");
        drawing.setAttribute("width", width);
        drawing.setAttribute("height", height);
        drawing.style.removeProperty("max-width");
        if (theme === "dark") {
          // Sequence highlights can specify pale fills that obscure the dark palette’s light text.
          for (const rect of drawing.querySelectorAll("rect.rect")) rect.style.fillOpacity = "0.24";
        }
        const alt = drawing.querySelector("title")?.textContent.trim() || "Mermaid 图表";
        send({ svg: new XMLSerializer().serializeToString(drawing), alt });
      } catch {
        send({});
      } finally {
        container.remove();
      }
    });
  });
})();
