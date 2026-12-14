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

// ---- Part 8: motion (owner's /motion + /ui1 styles) ----
(() => {
  const root = document.documentElement;
  const nav = document.getElementById("nav");
  const pill = document.getElementById("pill");

  // Gliding highlight behind the current nav item (desktop) and the dock pill (phones).
  function glide() {
    if (!nav) return;
    const tabs = [...nav.querySelectorAll("a")];
    const cur = nav.querySelector("a[aria-current]");
    nav.style.setProperty("--n", tabs.length);
    if (!cur) return;
    nav.style.setProperty("--i", tabs.indexOf(cur));
    nav.style.setProperty("--x", cur.offsetLeft + "px");
    nav.style.setProperty("--w", cur.offsetWidth + "px");
    if (!nav.dataset.set) requestAnimationFrame(() => (nav.dataset.set = "1"));
  }
  glide();
  if (nav) new ResizeObserver(glide).observe(nav);
  document.fonts && document.fonts.ready.then(glide);

  // Tapping another tab: move the highlight first (pill squashes on phones), and
  // tell the next page which way to slide (tab order).
  if (nav) {
    const tabs = [...nav.querySelectorAll("a")];
    const from = tabs.findIndex((a) => a.hasAttribute("aria-current"));
    nav.addEventListener("click", (e) => {
      const a = e.target.closest("a");
      if (!a || e.metaKey || e.ctrlKey || e.shiftKey) return;
      const to = tabs.indexOf(a);
      if (to === from) return;
      sessionStorage.setItem("ocp-way", to > from ? "1" : "-1");
      tabs.forEach((t) => t.removeAttribute("aria-current"));
      a.setAttribute("aria-current", "page");
      glide();
      if (pill && pill.animate) pill.animate([{ scale: "1 1" }, { scale: "1.22 0.8", offset: 0.35 }, { scale: "0.9 1.1", offset: 0.7 }, { scale: "1 1" }], { duration: 360, easing: "ease-in-out" });
    });
  }
  // Page change (cross-document view transition): name the header and dock only
  // while it runs (class "vt"), so they stay put; at rest a named element would be
  // a backdrop root and break the header's glass blur.
  window.addEventListener("pageswap", (e) => {
    if (e.viewTransition) root.classList.add("vt");
  });
  window.addEventListener("pagereveal", (e) => {
    const way = sessionStorage.getItem("ocp-way");
    if (way) root.dataset.way = way;
    sessionStorage.removeItem("ocp-way");
    if (e.viewTransition) {
      root.classList.add("vt");
      e.viewTransition.finished.finally(() => root.classList.remove("vt"));
    }
  });
  // Coming back from the bfcache with the class still set.
  window.addEventListener("pageshow", () => root.classList.remove("vt"));

  // Everything below needs GSAP; without it, just show the content.
  function showAll() {
    document.querySelectorAll(".reveal, [data-split]").forEach((el) => (el.style.opacity = "1"));
  }
  window.addEventListener("DOMContentLoaded", () => {
    const g = window.gsap, ST = window.ScrollTrigger;
    if (!g || !ST) return showAll();
    g.registerPlugin(ST);

    // No smooth scroll (Lenis removed): the owner found the wheel glide laggy;
    // the browser's own scroll is used (2026-12-14).

    // Word-by-word headings.
    document.querySelectorAll("[data-split]").forEach((el) => {
      const walk = (node) => {
        for (const n of [...node.childNodes]) {
          if (n.nodeType === 3) {
            const frag = document.createDocumentFragment();
            n.textContent.split(/(\s+)/).forEach((part) => {
              if (!part) return;
              if (/^\s+$/.test(part)) frag.append(part);
              else frag.append(Object.assign(document.createElement("span"), { className: "w", textContent: part }));
            });
            n.replaceWith(frag);
          } else if (n.nodeType === 1 && n.classList.contains("wordmark")) {
            n.classList.add("w"); // gradient text: animate as one piece (splitting breaks background-clip)
          } else if (n.nodeType === 1 && n.tagName !== "BR") walk(n);
        }
      };
      walk(el);
      el.classList.add("ready");
      g.fromTo(el.querySelectorAll(".w"), { opacity: 0, y: "0.35em", filter: "blur(14px)" },
        { opacity: 1, y: 0, filter: "blur(0px)", duration: 1.3, stagger: 0.08, ease: "expo.out", clearProps: "filter",
          scrollTrigger: { trigger: el, start: "top 92%", once: true } });
    });

    // Blur reveal for blocks.
    g.utils.toArray(".reveal").forEach((el) => g.fromTo(el,
      { opacity: 0, y: 20, filter: "blur(12px)" },
      { opacity: 1, y: 0, filter: "blur(0px)", duration: 1.2, ease: "expo.out", clearProps: "filter",
        delay: Number(el.dataset.delay || 0), scrollTrigger: { trigger: el, start: "top 92%", once: true } }));

    document.fonts && document.fonts.ready.then(() => ST.refresh());
  });
})();
