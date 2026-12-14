// Shared helpers (Part 1). Part 8 adds Lenis/GSAP motion here.
"use strict";
window.OCP = {
  // GET/POST JSON with same-origin credentials; throws Error(status) on failure.
  async json(url, opts = {}) {
    const r = await fetch(url, { credentials: "same-origin", ...opts });
    if (!r.ok) throw new Error(String(r.status));
    return r.json();
  },
  // Read data from <script type="application/json" id="...">.
  data(id) {
    const el = document.getElementById(id);
    return el ? JSON.parse(el.textContent) : null;
  },
  // Create an element: OCP.el("div", {class: "x", text: "hi"}, [children]).
  el(tag, attrs = {}, kids = []) {
    const e = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs)) {
      if (v == null || v === false) continue;
      if (k === "text") e.textContent = v;
      else if (k === "class") e.className = v;
      else if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
      else e.setAttribute(k, v === true ? "" : v);
    }
    for (const c of kids) if (c) e.append(c);
    return e;
  },
  thumb: (id, size) => `/p/${encodeURIComponent(id)}/${size}.jpg`,
  original: (id) => `/p/${encodeURIComponent(id)}/original`,
};
