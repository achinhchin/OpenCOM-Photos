// Gallery (Parts 4, 5, 8): photo grid with a filter tree (floor > activity),
// photographers, "Find me" face filter, and a zoomable timeline. On wide
// screens the filters sit in a right sidebar; below 1024px they live in a
// bottom sheet opened by the floating "Filters" button.
"use strict";
(() => {
  const OCP = window.OCP;
  const boot = OCP.data("gallery-data");
  if (!boot) return;
  const $ = (id) => document.getElementById(id);
  const el = OCP.el;
  const facets = boot.facets;

  const T0 = 8 * 60, SPAN = facets.minutes.length, T1 = T0 + SPAN; // 08:00–17:30, per-minute counts
  const PAGE = 60;
  const FLOORS = facets.floors.map((f) => f.floor);
  const EVENTS = new Map(facets.events.map((e) => [e.id, e]));
  const REST = new Map(facets.rest.map((r) => [r.floor, r.count]));
  const AUTHORS = new Map(facets.authors.map((a) => [String(a.id), a]));

  const grid = $("grid"), empty = $("empty"), countEl = $("result-count");
  const clearBtn = $("filter-clear"), fabN = $("filter-n");

  const fmtN = (n) => n.toLocaleString("en-US");
  const hhmm = (m) => String(Math.floor(m / 60)).padStart(2, "0") + ":" + String(m % 60).padStart(2, "0");
  const clockMin = (v) => {
    const m = /^(\d\d):(\d\d)$/.exec(v || "");
    if (!m) return null;
    const n = +m[1] * 60 + +m[2];
    return n >= T0 && n <= T1 ? n : null;
  };
  const toggle = (set, v) => (set.has(v) ? set.delete(v) : set.add(v));

  // ---------- the tree: floors > leaves ----------
  // A leaf is an event ID or "rest:N" (photos on floor N without one of its
  // activities; rest:0 = no floor yet). The API ORs leaves.
  const floorLeaves = (fl) => {
    const out = facets.events.filter((e) => e.floor === fl).map((e) => e.id);
    if ((REST.get(fl) || 0) > 0) out.push("rest:" + fl);
    return out;
  };
  const leafCount = (leaf) => (leaf.startsWith("rest:") ? REST.get(+leaf.slice(5)) || 0 : EVENTS.get(leaf)?.count || 0);
  const leafName = (leaf) => {
    if (leaf === "rest:0") return "Not tagged yet";
    if (leaf.startsWith("rest:")) return "Other on floor " + leaf.slice(5);
    if (leaf === "other") return "Other activities";
    return EVENTS.get(leaf)?.name || leaf;
  };
  const ALL_LEAVES = new Set([...FLOORS.flatMap(floorLeaves), "rest:0", "other"]);

  // ---------- state ----------
  const filter = { from: null, to: null, places: new Set(), authors: new Set() };
  const face = { ids: null, blob: null, busy: false }; // ids: matched photo IDs (memory only)
  const state = { photos: [], next: "", total: 0, loading: false, ctrl: null, error: false };
  let selecting = false;
  const picked = new Set();

  function readURL() {
    const q = new URLSearchParams(location.search);
    filter.from = clockMin(q.get("from"));
    filter.to = clockMin(q.get("to"));
    if (filter.from != null && filter.to != null && filter.from >= filter.to) filter.from = filter.to = null;
    for (const v of q.getAll("place")) if (ALL_LEAVES.has(v) || EVENTS.has(v)) filter.places.add(v);
    // Old links: event= and floor=.
    for (const v of q.getAll("event")) if (EVENTS.has(v)) filter.places.add(v);
    for (const v of q.getAll("floor")) if (FLOORS.includes(+v)) floorLeaves(+v).forEach((l) => filter.places.add(l));
    for (const v of q.getAll("author")) if (AUTHORS.has(v)) filter.authors.add(v);
    return q.has("event") || q.has("floor");
  }
  function query() {
    const q = new URLSearchParams();
    if (filter.from != null) q.set("from", hhmm(filter.from));
    if (filter.to != null) q.set("to", hhmm(filter.to));
    for (const v of filter.places) q.append("place", v);
    for (const v of filter.authors) q.append("author", v);
    return q;
  }
  function syncURL() {
    const s = query().toString();
    history.replaceState(history.state, "", location.pathname + (s ? "?" + s : "") + location.hash);
  }
  const activeCount = () => (filter.from != null || filter.to != null ? 1 : 0) + filter.places.size + filter.authors.size + (face.ids ? 1 : 0);

  // ---------- grid ----------
  function setAR(t, w, h) {
    if (w > 0 && h > 0) t.style.setProperty("--ar", Math.min(4, Math.max(0.25, w / h)).toFixed(4));
  }
  function tile(p) {
    const alt = "Photo" + (p.time ? " at " + p.time : "") + (p.eventName ? " · " + p.eventName : "");
    const a = el("a", { class: "tile" + (picked.has(p.id) ? " is-picked" : ""), href: OCP.thumb(p.id, 1600), "data-id": p.id }, [
      el("img", { src: OCP.thumb(p.id, 400), width: p.w, height: p.h, loading: "lazy", decoding: "async", alt }),
      el("span", { class: "tick", "aria-hidden": "true" }),
    ]);
    setAR(a, p.w, p.h);
    return a;
  }
  function skeletons(n) {
    const ars = [1.5, 0.667, 1.333, 1.5, 1, 1.5, 0.75];
    const out = [];
    for (let i = 0; i < n; i++) {
      const s = el("div", { class: "tile skeleton", "aria-hidden": "true" });
      s.style.setProperty("--ar", ars[i % ars.length]);
      out.push(s);
    }
    grid.append(...out);
    return out;
  }

  function renderCount() {
    countEl.textContent = "";
    if (state.error) { countEl.textContent = "Couldn't load photos. Please try again."; return; }
    const n = el("span", { class: "num", text: fmtN(state.total) });
    if (activeCount()) countEl.append(n, ` of ${fmtN(facets.total)} photos`);
    else countEl.append(n, " photos");
    const c = activeCount();
    clearBtn.hidden = c === 0;
    fabN.hidden = c === 0;
    fabN.textContent = String(c);
  }

  async function fetchPage(cursor) {
    const q = query();
    q.set("limit", String(PAGE));
    if (face.ids) face.ids.forEach((id) => q.append("id", id)); // at most 100 (server findLimit <= id cap)
    if (cursor) q.set("cursor", cursor);
    if (state.ctrl) state.ctrl.abort();
    state.ctrl = new AbortController();
    return OCP.json("/api/photos?" + q.toString(), { signal: state.ctrl.signal });
  }

  let seq = 0; // the newest request wins
  async function reload() {
    syncURL();
    const my = ++seq;
    state.loading = true;
    state.error = false;
    grid.textContent = "";
    grid.setAttribute("aria-busy", "true");
    empty.hidden = true;
    let r = null;
    if (face.ids && face.ids.length === 0) {
      r = { photos: [], next: "", total: 0 };
    } else {
      skeletons(18);
      try { r = await fetchPage(""); } catch (e) { if (my !== seq) return; state.error = true; }
    }
    if (my !== seq) return;
    grid.textContent = "";
    if (r) {
      state.photos = r.photos; state.next = r.next; state.total = r.total;
      grid.append(...r.photos.map(tile));
      empty.hidden = r.photos.length > 0;
    } else { state.photos = []; state.next = ""; }
    state.loading = false;
    grid.setAttribute("aria-busy", "false");
    renderAll();
    checkSentinel();
  }
  let reloadTimer = 0;
  function apply() {
    renderAll();
    clearTimeout(reloadTimer);
    reloadTimer = setTimeout(reload, 120);
  }
  async function loadMore() {
    if (!state.next || state.loading || state.error) return false;
    const my = seq;
    state.loading = true;
    const sk = skeletons(12);
    let r = null;
    try { r = await fetchPage(state.next); } catch (e) { if (my === seq && e.name !== "AbortError") { state.error = true; renderCount(); } }
    if (my !== seq) return false;
    sk.forEach((s) => s.remove());
    state.loading = false;
    if (!r) return false;
    state.photos.push(...r.photos);
    state.next = r.next;
    grid.append(...r.photos.map(tile));
    if (r.photos.length) checkSentinel();
    return r.photos.length > 0;
  }
  const sentinel = $("sentinel");
  let sentinelVisible = false;
  new IntersectionObserver((es) => {
    sentinelVisible = es.some((e) => e.isIntersecting);
    if (sentinelVisible) loadMore();
  }, { rootMargin: "1200px 0px" }).observe(sentinel);
  const checkSentinel = () => requestAnimationFrame(() => { if (sentinelVisible) loadMore(); });

  // ---------- filter tree ----------
  const tree = $("tree"), authorsBox = $("authors");
  const open = new Set(FLOORS.map(String)); // expanded floors
  function check(label, count, st, onChange) {
    const cb = el("input", { type: "checkbox", onchange: onChange });
    cb.checked = st === true;
    cb.indeterminate = st === "mixed";
    return el("label", { class: "chk" + (count === 0 ? " is-zero" : "") }, [
      cb, el("span", { class: "chk-box", "aria-hidden": "true" }),
      el("span", { class: "chk-name", text: label }),
      el("span", { class: "chk-n num", text: fmtN(count) }),
    ]);
  }
  function renderTree() {
    tree.textContent = "";
    for (const fl of FLOORS) {
      const leaves = floorLeaves(fl);
      const on = leaves.filter((l) => filter.places.has(l)).length;
      const st = on === 0 ? false : on === leaves.length ? true : "mixed";
      const total = facets.floors.find((f) => f.floor === fl)?.count || 0;
      const isOpen = open.has(String(fl));
      const caret = el("button", { type: "button", class: "caret", "aria-expanded": String(isOpen), "aria-label": (isOpen ? "Collapse" : "Expand") + " floor " + fl, onclick: () => { isOpen ? open.delete(String(fl)) : open.add(String(fl)); renderTree(); } });
      const head = el("div", { class: "tree-row" }, [caret, check("Floor " + fl, total, st, () => {
        if (st === true) leaves.forEach((l) => filter.places.delete(l));
        else leaves.forEach((l) => filter.places.add(l));
        apply();
      })]);
      const kids = el("ul", { class: "tree-kids", hidden: !isOpen });
      for (const l of leaves) kids.append(el("li", {}, [check(leafName(l), leafCount(l), filter.places.has(l), () => { toggle(filter.places, l); apply(); })]));
      tree.append(el("li", { class: "tree-floor" + (isOpen ? " is-open" : "") }, [head, kids]));
    }
    const ev = EVENTS.get("other");
    if (ev && ev.count > 0) tree.append(el("li", { class: "tree-leaf" }, [check("Other activities", ev.count, filter.places.has("other"), () => { toggle(filter.places, "other"); apply(); })]));
    if ((REST.get(0) || 0) > 0) tree.append(el("li", { class: "tree-leaf" }, [check("Not tagged yet", REST.get(0), filter.places.has("rest:0"), () => { toggle(filter.places, "rest:0"); apply(); })]));
  }
  function renderAuthors() {
    authorsBox.textContent = "";
    for (const a of facets.authors) {
      const k = String(a.id);
      authorsBox.append(el("li", {}, [check(a.id === 0 ? "Not credited yet" : a.name, a.count, filter.authors.has(k), () => { toggle(filter.authors, k); apply(); })]));
    }
    if (!facets.authors.length) authorsBox.append(el("li", { class: "fp-note", text: "No photographers yet." }));
  }

  // ---------- active filter chips ----------
  const chipsBox = $("active-chips");
  function chip(label, onRemove) {
    return el("button", { type: "button", class: "achip", "aria-label": "Remove filter: " + label, onclick: onRemove }, [el("span", { text: label }), el("span", { class: "achip-x", "aria-hidden": "true", text: "✕" })]);
  }
  function renderChips() {
    chipsBox.textContent = "";
    if (face.ids) chipsBox.append(chip("Your face", clearFace));
    if (filter.from != null || filter.to != null) chipsBox.append(chip(hhmm(filter.from ?? T0) + "–" + hhmm(filter.to ?? T1), () => { filter.from = filter.to = null; apply(); }));
    const done = new Set();
    for (const fl of FLOORS) {
      const leaves = floorLeaves(fl);
      if (leaves.length && leaves.every((l) => filter.places.has(l))) {
        leaves.forEach((l) => done.add(l));
        chipsBox.append(chip("Floor " + fl, () => { leaves.forEach((l) => filter.places.delete(l)); apply(); }));
      }
    }
    for (const l of filter.places) if (!done.has(l)) chipsBox.append(chip(leafName(l), () => { filter.places.delete(l); apply(); }));
    for (const a of filter.authors) chipsBox.append(chip(a === "0" ? "Not credited" : AUTHORS.get(a)?.name || a, () => { filter.authors.delete(a); apply(); }));
  }
  clearBtn.addEventListener("click", () => {
    filter.from = filter.to = null;
    filter.places.clear();
    filter.authors.clear();
    clearFace();
  });

  // ---------- timeline (zoomable) ----------
  const scroller = $("tl-scroll"), track = $("tl-track");
  const tlRange = $("tl-range"), tlReset = $("tl-reset"), tlFit = $("tl-fit");
  let zoom = 1, drag = null, range = null;
  const ZMIN = 1, ZMAX = 16;
  const pct = (m) => ((m - T0) / SPAN) * 100 + "%";
  const cur = () => range || [filter.from ?? T0, filter.to ?? T1];
  const snapStep = () => (zoom < 3 ? 5 : 1);
  const snap = (m) => Math.max(T0, Math.min(T1, Math.round(m / snapStep()) * snapStep()));

  const bars = el("div", { class: "tl-bars", "aria-hidden": "true" });
  const lanes = el("div", { class: "tl-lanes" });
  const axis = el("div", { class: "tl-axis", "aria-hidden": "true" });
  const shadeL = el("div", { class: "tl-shade" }), shadeR = el("div", { class: "tl-shade" });
  const selBox = el("div", { class: "tl-sel" });
  const handle = (label) => el("button", { type: "button", class: "tl-handle", role: "slider", "aria-label": label, "aria-valuemin": T0, "aria-valuemax": T1 });
  const hA = handle("Start time"), hB = handle("End time");
  track.append(bars, lanes, axis, shadeL, shadeR, selBox, hA, hB);

  // Bands: one lane per floor. Events with the same floor and hours share one
  // band ("Registration · Showcase"); a tap toggles all of them.
  for (const fl of FLOORS) {
    const lane = el("div", { class: "tl-lane" });
    const groups = new Map();
    for (const e of facets.events.filter((x) => x.floor === fl && x.start)) {
      const k = e.start + "-" + e.end;
      if (!groups.has(k)) groups.set(k, []);
      groups.get(k).push(e);
    }
    for (const evs of groups.values()) {
      const s = clockMin(evs[0].start), en = clockMin(evs[0].end);
      if (s == null || en == null) continue;
      const name = evs.map((e) => e.name).join(" · ");
      const b = el("button", { type: "button", class: "tl-band", "data-ev": evs.map((e) => e.id).join(" "), title: `${name} · ${evs[0].start}–${evs[0].end}` }, [el("span", { text: name })]);
      b.style.setProperty("left", pct(s));
      b.style.setProperty("width", ((en - s) / SPAN) * 100 + "%");
      b.addEventListener("click", () => {
        if (lastDragMoved) return;
        const all = evs.every((e) => filter.places.has(e.id));
        evs.forEach((e) => (all ? filter.places.delete(e.id) : filter.places.add(e.id)));
        apply();
      });
      lane.append(b);
    }
    lanes.append(lane);
  }

  let drawnBin = 0, drawnTick = 0;
  function drawScale() {
    // Pick bar width and tick spacing from real pixels, so narrow phones stay readable.
    const pxMin = (track.offsetWidth || scroller.clientWidth || 600) / SPAN;
    const bin = [1, 2, 5, 10, 15, 30].find((b) => b * pxMin >= 5) || 30;
    const tick = [5, 15, 30, 60, 120].find((m) => m * pxMin >= 52) || 120;
    if (bin !== drawnBin) {
      drawnBin = bin;
      const sums = [];
      for (let i = 0; i < SPAN; i += bin) sums.push(facets.minutes.slice(i, i + bin).reduce((a, b) => a + b, 0));
      const max = Math.max(1, ...sums);
      bars.textContent = "";
      sums.forEach((n, i) => {
        if (!n) return;
        const b = el("span", { class: "tl-bar", title: `${hhmm(T0 + i * bin)} · ${n} photo${n === 1 ? "" : "s"}` });
        b.style.setProperty("left", pct(T0 + i * bin));
        b.style.setProperty("width", (bin / SPAN) * 100 + "%");
        b.style.setProperty("--h", Math.max(0.08, n / max).toFixed(3));
        bars.append(b);
      });
    }
    if (tick !== drawnTick) {
      drawnTick = tick;
      axis.textContent = "";
      for (let m = Math.ceil(T0 / tick) * tick; m <= T1; m += tick) {
        const t = el("span", { class: "tl-tick" + (m % 60 === 0 ? " is-hour" : ""), text: tick >= 60 ? String(m / 60).padStart(2, "0") : hhmm(m) });
        t.style.setProperty("left", pct(m));
        axis.append(t);
      }
    }
  }

  function renderTimeline() {
    const [a, b] = cur();
    const full = a === T0 && b === T1;
    shadeL.style.setProperty("width", full ? "0" : pct(a));
    shadeR.style.setProperty("left", pct(b));
    shadeR.style.setProperty("width", full ? "0" : ((T1 - b) / SPAN) * 100 + "%");
    selBox.style.setProperty("left", pct(a));
    selBox.style.setProperty("width", ((b - a) / SPAN) * 100 + "%");
    selBox.classList.toggle("is-full", full);
    hA.style.setProperty("left", pct(a));
    hB.style.setProperty("left", pct(b));
    hA.setAttribute("aria-valuenow", a); hA.setAttribute("aria-valuetext", hhmm(a));
    hB.setAttribute("aria-valuenow", b); hB.setAttribute("aria-valuetext", hhmm(b));
    tlRange.textContent = full ? "All day" : hhmm(a) + " – " + hhmm(b);
    tlReset.hidden = filter.from == null && filter.to == null;
    tlFit.hidden = zoom <= 1.01;
    tlVis.hidden = zoom <= 1.01;
    for (const band of lanes.querySelectorAll(".tl-band")) band.classList.toggle("is-on", band.dataset.ev.split(" ").every((id) => filter.places.has(id)));
  }

  function setZoom(z, clientX) {
    z = Math.max(ZMIN, Math.min(ZMAX, z));
    if (Math.abs(z - zoom) < 0.001) return;
    const r = scroller.getBoundingClientRect();
    const px = (clientX ?? r.left + r.width / 2) - r.left;
    const frac = (scroller.scrollLeft + px) / track.offsetWidth;
    zoom = z;
    track.style.setProperty("width", zoom * 100 + "%");
    scroller.scrollLeft = frac * track.offsetWidth - px;
    drawScale();
    renderTimeline();
  }
  $("tl-in").addEventListener("click", () => setZoom(zoom * 1.5));
  $("tl-out").addEventListener("click", () => setZoom(zoom / 1.5));
  tlFit.addEventListener("click", () => setZoom(1));
  // Touch: when zoomed the handles can be off screen, so offer the visible window.
  const tlVis = $("tl-vis");
  tlVis.addEventListener("click", () => {
    const w = track.offsetWidth, l = scroller.scrollLeft, v = scroller.clientWidth;
    const a = snap(T0 + (l / w) * SPAN), b = snap(T0 + ((l + v) / w) * SPAN);
    commit(a, b);
  });
  tlReset.addEventListener("click", () => { filter.from = filter.to = null; apply(); });

  // Zoom: Ctrl + wheel (also what a trackpad pinch sends) and Safari gestures.
  // A plain vertical wheel is never captured: it scrolls the page.
  scroller.addEventListener("wheel", (e) => {
    if (!e.ctrlKey) return;
    e.preventDefault();
    // Trackpad pinch sends small deltas; a mouse notch ~100. Cap each step at ~1.35x.
    setZoom(zoom * Math.exp(-Math.max(-30, Math.min(30, e.deltaY)) * 0.01), e.clientX);
  }, { passive: false });
  let gz = 1;
  scroller.addEventListener("gesturestart", (e) => { e.preventDefault(); gz = zoom; });
  scroller.addEventListener("gesturechange", (e) => { e.preventDefault(); setZoom(gz * e.scale, e.clientX); });
  // Two-finger pinch on touch screens (one finger pans natively).
  let pinch = null;
  const tdist = (t) => Math.hypot(t[0].clientX - t[1].clientX, t[0].clientY - t[1].clientY);
  scroller.addEventListener("touchstart", (e) => { if (e.touches.length === 2) pinch = { d: tdist(e.touches), z: zoom }; }, { passive: true });
  scroller.addEventListener("touchmove", (e) => {
    if (!pinch || e.touches.length !== 2) return;
    e.preventDefault();
    setZoom(pinch.z * tdist(e.touches) / pinch.d, (e.touches[0].clientX + e.touches[1].clientX) / 2);
  }, { passive: false });
  scroller.addEventListener("touchend", (e) => { if (e.touches.length < 2) pinch = null; });

  // Range: mouse drag on the strip; on touch only the handles (a finger pans).
  let lastDragMoved = false;
  const toMin = (x) => {
    const r = track.getBoundingClientRect();
    return T0 + Math.max(0, Math.min(1, (x - r.left) / r.width)) * SPAN;
  };
  function commit(a, b) {
    range = null;
    if (b - a < snapStep()) { renderTimeline(); return; }
    filter.from = a <= T0 ? null : a;
    filter.to = b >= T1 ? null : b;
    apply();
  }
  track.addEventListener("pointerdown", (e) => {
    lastDragMoved = false;
    const h = e.target.closest(".tl-handle");
    if (h) {
      e.preventDefault();
      h.setPointerCapture(e.pointerId);
      drag = { kind: h === hA ? "a" : "b", id: e.pointerId, moved: false };
      return;
    }
    if (e.pointerType !== "mouse" || e.button !== 0) return;
    drag = { kind: "new", id: e.pointerId, x: e.clientX, start: snap(toMin(e.clientX)), moved: false };
  });
  addEventListener("pointermove", (e) => {
    if (!drag || e.pointerId !== drag.id) return;
    const m = snap(toMin(e.clientX));
    const [a, b] = cur();
    if (drag.kind === "new") {
      if (!drag.moved && Math.abs(e.clientX - drag.x) < 5) return;
      drag.moved = true;
      range = [Math.min(drag.start, m), Math.max(drag.start, m)];
    } else {
      drag.moved = true;
      range = drag.kind === "a" ? [Math.min(m, b - snapStep()), b] : [a, Math.max(m, a + snapStep())];
    }
    renderTimeline();
  });
  const endDrag = (e) => {
    if (!drag || e.pointerId !== drag.id) return;
    lastDragMoved = drag.moved;
    drag = null;
    if (lastDragMoved && range) commit(range[0], range[1]);
  };
  addEventListener("pointerup", endDrag);
  addEventListener("pointercancel", (e) => { if (drag && e.pointerId === drag.id) { drag = null; range = null; renderTimeline(); } });
  for (const h of [hA, hB]) h.addEventListener("keydown", (e) => {
    const k = { ArrowLeft: -1, ArrowDown: -1, ArrowRight: 1, ArrowUp: 1 }[e.key];
    if (!k) return;
    e.preventDefault();
    const [a, b] = cur();
    const s = (e.shiftKey ? 30 : 5) * k;
    if (h === hA) commit(Math.max(T0, Math.min(a + s, b - 5)), b);
    else commit(a, Math.min(T1, Math.max(b + s, a + 5)));
  });

  // ---------- find me (face filter) ----------
  const faceIdle = $("face-idle"), faceWork = $("face-work"), faceImg = $("face-img");
  const faceBoxes = $("face-boxes"), faceStatus = $("face-status"), faceSelect = $("face-select");
  const MSG = {
    no_face: "No face found. Try a clear, front-facing photo in good light.",
    many_pick: "Several faces found. Tap your face in the photo.",
    many_faces: "Several faces found. Try a photo with only you in it.",
    busy: "Face search is busy right now. Please try again.",
    rate_limit: "Too many searches. Please wait a minute and try again.",
    too_large: "This photo is too large. Try another one.",
    bad_image: "We couldn't open this photo. Try a JPEG or PNG.",
    decode: "Your browser can't open this photo (for example HEIC). Try a JPEG or PNG.",
    other: "Something went wrong. Please try again.",
  };
  const say = (t, bad) => { faceStatus.textContent = t || ""; faceStatus.classList.toggle("is-bad", !!bad); };
  async function resize(file) {
    let src, w, h, done = () => {};
    try {
      src = await createImageBitmap(file, { imageOrientation: "from-image" });
      w = src.width; h = src.height; done = () => src.close();
    } catch {
      const url = URL.createObjectURL(file);
      try { src = new Image(); src.src = url; await src.decode(); w = src.naturalWidth; h = src.naturalHeight; } finally { URL.revokeObjectURL(url); }
    }
    if (!w || !h) throw new Error("decode");
    const k = Math.min(1, 1280 / Math.max(w, h));
    const c = document.createElement("canvas");
    c.width = Math.max(1, Math.round(w * k)); c.height = Math.max(1, Math.round(h * k));
    const ctx = c.getContext("2d");
    ctx.imageSmoothingQuality = "high";
    ctx.drawImage(src, 0, 0, c.width, c.height);
    done();
    const out = await new Promise((res) => c.toBlob(res, "image/jpeg", 0.9));
    if (!out) throw new Error("decode");
    return out;
  }
  let faceURL = null;
  async function chooseFace(file) {
    if (!file || face.busy) return;
    faceBoxes.textContent = "";
    faceIdle.hidden = true; faceWork.hidden = false;
    say("Preparing your photo…");
    try { face.blob = await resize(file); } catch { face.blob = null; say(MSG.decode, true); return; }
    if (faceURL) URL.revokeObjectURL(faceURL);
    faceURL = URL.createObjectURL(face.blob);
    faceImg.src = faceURL;
    searchFace(null);
  }
  async function searchFace(pick) {
    if (!face.blob || face.busy) return;
    face.busy = true;
    faceWork.classList.add("is-busy");
    faceBoxes.textContent = "";
    say("Searching… this can take a few seconds.");
    const fd = new FormData();
    if (pick != null) fd.append("face", String(pick));
    fd.append("selfie", face.blob, "selfie.jpg");
    let r = null, body = null;
    try {
      r = await fetch("/api/find", { method: "POST", body: fd, credentials: "same-origin", cache: "no-store" });
      body = await r.json().catch(() => null);
    } catch { /* network */ }
    face.busy = false;
    faceWork.classList.remove("is-busy");
    if (r && r.ok && body && Array.isArray(body.photos)) {
      face.ids = body.photos.map((p) => p.id);
      say(face.ids.length ? `Found ${face.ids.length} photo${face.ids.length === 1 ? "" : "s"} with you.` : "No photos found with this face yet.", !face.ids.length);
      faceSelect.hidden = !face.ids.length || !window.OCPRemoval;
      apply();
      return;
    }
    const code = (body && body.error) || (!r || r.status === 503 ? "busy" : r.status === 429 ? "rate_limit" : r.status === 413 ? "too_large" : "other");
    if (code === "many_faces" && Array.isArray(body.faces) && body.faces.length) {
      body.faces.forEach((f, i) => {
        const b = el("button", { type: "button", class: "face-box", "aria-label": `Face ${i + 1}`, onclick: () => searchFace(i) });
        ["left", "top", "width", "height"].forEach((k, j) => b.style.setProperty(k, f[j] * 100 + "%"));
        faceBoxes.append(b);
      });
      say(MSG.many_pick, true);
      return;
    }
    say(MSG[code] || MSG.other, true);
  }
  function clearFace() {
    face.ids = null; face.blob = null;
    if (faceURL) { URL.revokeObjectURL(faceURL); faceURL = null; }
    faceImg.removeAttribute("src");
    faceBoxes.textContent = "";
    faceWork.hidden = true; faceIdle.hidden = false;
    faceSelect.hidden = true;
    setSelecting(false);
    say("");
    apply();
  }
  for (const id of ["face-file", "face-cam", "face-file2"]) {
    $(id).addEventListener("change", (e) => { const f = e.target.files[0]; e.target.value = ""; chooseFace(f); });
  }
  $("face-clear").addEventListener("click", clearFace);

  // ---------- select photos for a removal request ----------
  const bulk = $("bulk"), bulkN = $("bulk-n");
  function setSelecting(on) {
    selecting = on;
    document.body.classList.toggle("is-selecting", on);
    if (!on) { picked.clear(); grid.querySelectorAll(".is-picked").forEach((t) => t.classList.remove("is-picked")); }
    renderBulk();
  }
  function renderBulk() {
    bulk.hidden = !selecting;
    bulkN.textContent = picked.size ? `${picked.size} selected` : "Tap the photos you want removed";
    $("bulk-go").disabled = picked.size === 0;
  }
  faceSelect.addEventListener("click", () => { setSelecting(true); closeSheet(); });
  $("bulk-cancel").addEventListener("click", () => setSelecting(false));
  $("bulk-go").addEventListener("click", () => { if (picked.size && window.OCPRemoval) window.OCPRemoval.open([...picked]); });
  document.addEventListener("ocp:removal-sent", () => setSelecting(false));

  // ---------- filters sheet (below 1024px) ----------
  const fpanel = $("fpanel"), side = $("side"), sheet = $("filter-sheet"), sheetBody = $("sheet-body");
  const narrow = matchMedia("(max-width: 1023px)");
  function placePanel() {
    if (narrow.matches) { if (fpanel.parentNode !== sheetBody) sheetBody.append(fpanel); }
    else { if (fpanel.parentNode !== side) side.append(fpanel); if (sheet.open) sheet.close(); }
  }
  narrow.addEventListener("change", placePanel);
  placePanel();
  function closeAnimated(d, after) {
    if (!d.open || d.classList.contains("closing")) return;
    d.classList.add("closing");
    let done = false;
    const fin = () => { if (done) return; done = true; d.classList.remove("closing"); d.close(); if (after) after(); };
    d.addEventListener("animationend", fin, { once: true });
    setTimeout(fin, 250);
  }
  function closeSheet() { if (sheet.open) closeAnimated(sheet); }
  const outside = (d, fn) => d.addEventListener("click", (e) => { if (e.target === d) fn(); });
  $("filter-open").addEventListener("click", () => sheet.showModal());
  $("sheet-close").addEventListener("click", closeSheet);
  $("sheet-done").addEventListener("click", closeSheet);
  sheet.addEventListener("cancel", (e) => { e.preventDefault(); closeSheet(); });
  outside(sheet, closeSheet);

  // ---------- viewer ----------
  const viewer = $("viewer"), vImg = $("viewer-img"), vPrev = $("viewer-prev"), vNext = $("viewer-next");
  const vRemove = $("viewer-remove"), vDownload = $("viewer-download");
  let vi = -1, single = null;
  const vlist = () => (single ? [single] : state.photos);
  function fillViewer() {
    const p = vlist()[vi];
    if (!p) return;
    vImg.classList.add("loading");
    vImg.width = p.w; vImg.height = p.h;
    vImg.src = OCP.thumb(p.id, 400);
    vImg.alt = "Photo" + (p.time ? " at " + p.time : "") + (p.eventName ? " · " + p.eventName : "");
    const big = new Image();
    big.onload = () => { if (vlist()[vi] === p) { vImg.src = big.src; vImg.classList.remove("loading"); } };
    big.src = OCP.thumb(p.id, 1600);
    $("viewer-time").textContent = p.time || "Unknown";
    $("viewer-event").textContent = p.eventName || "—";
    $("viewer-floor").textContent = p.floor ? "Floor " + p.floor : "—";
    $("viewer-author").textContent = p.author || "—";
    vDownload.href = OCP.original(p.id);
    vPrev.disabled = single != null || vi <= 0;
    vNext.disabled = single != null || (vi >= state.photos.length - 1 && !state.next);
    vRemove.hidden = !(window.OCPRemoval && typeof window.OCPRemoval.open === "function");
    history.replaceState(history.state, "", location.pathname + location.search + "#p=" + p.id);
    for (const n of [vlist()[vi + 1], vlist()[vi - 1]]) if (n) new Image().src = OCP.thumb(n.id, 1600);
  }
  function openViewer(i, one) { single = one || null; vi = i; fillViewer(); if (!viewer.open) viewer.showModal(); }
  function closeViewer() {
    closeAnimated(viewer, () => {
      vImg.removeAttribute("src");
      single = null;
      history.replaceState(history.state, "", location.pathname + location.search);
    });
  }
  async function step(d) {
    if (single) return;
    if (d < 0 && vi > 0) { vi--; fillViewer(); return; }
    if (d > 0) {
      if (vi < state.photos.length - 1) { vi++; fillViewer(); return; }
      if (state.next && (await loadMore()) && vi < state.photos.length - 1) { vi++; fillViewer(); }
    }
  }
  vPrev.addEventListener("click", () => step(-1));
  vNext.addEventListener("click", () => step(1));
  $("viewer-close").addEventListener("click", closeViewer);
  viewer.addEventListener("cancel", (e) => { e.preventDefault(); closeViewer(); });
  outside(viewer, closeViewer);
  viewer.addEventListener("keydown", (e) => {
    if (e.key === "ArrowLeft") { e.preventDefault(); step(-1); }
    else if (e.key === "ArrowRight") { e.preventDefault(); step(1); }
  });
  vRemove.addEventListener("click", () => { const p = vlist()[vi]; if (p && window.OCPRemoval) window.OCPRemoval.open([p.id]); });
  {
    const stage = $("viewer-stage");
    let sx = null, sy = 0;
    stage.addEventListener("pointerdown", (e) => { if (e.isPrimary) { sx = e.clientX; sy = e.clientY; } });
    stage.addEventListener("pointerup", (e) => {
      if (sx == null) return;
      const dx = e.clientX - sx, dy = e.clientY - sy;
      sx = null;
      if (Math.abs(dx) > 50 && Math.abs(dx) > Math.abs(dy) * 1.5) step(dx < 0 ? 1 : -1);
    });
    stage.addEventListener("pointercancel", () => { sx = null; });
  }

  grid.addEventListener("click", (e) => {
    const a = e.target.closest(".tile[data-id]");
    if (!a || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
    e.preventDefault();
    if (selecting) {
      toggle(picked, a.dataset.id);
      a.classList.toggle("is-picked", picked.has(a.dataset.id));
      renderBulk();
      return;
    }
    const i = state.photos.findIndex((p) => p.id === a.dataset.id);
    if (i >= 0) openViewer(i);
  });

  async function openFromHash() {
    if (location.hash === "#face") {
      if (narrow.matches && !sheet.open) sheet.showModal();
      $("face").scrollIntoView({ block: "start" });
      return;
    }
    const m = /^#p=([a-z2-7]{16})$/.exec(location.hash);
    if (!m) return;
    const i = state.photos.findIndex((p) => p.id === m[1]);
    if (i >= 0) { openViewer(i); return; }
    try { const r = await OCP.json("/api/photos?id=" + m[1]); if (r.photos.length) openViewer(0, r.photos[0]); } catch { /* not published */ }
  }
  addEventListener("hashchange", openFromHash);
  // Header "Find me": works on every tap (the hash may already be #face).
  for (const a of document.querySelectorAll('a[href="/#face"]')) a.addEventListener("click", (e) => {
    e.preventDefault();
    history.replaceState(history.state, "", location.pathname + location.search + "#face");
    if (narrow.matches) { if (!sheet.open) sheet.showModal(); }
    else { $("face").scrollIntoView({ block: "nearest", behavior: "smooth" }); }
    (faceIdle.hidden ? $("face-clear") : $("face-file").closest("label")).focus({ preventScroll: true });
  });

  // ---------- start ----------
  function renderAll() { renderCount(); renderTree(); renderAuthors(); renderChips(); renderTimeline(); }
  drawScale();
  new ResizeObserver(() => { drawnBin = drawnTick = 0; drawScale(); }).observe(scroller);
  const dirty = readURL();
  if (dirty) reload();
  else {
    state.photos = boot.page.photos; state.next = boot.page.next; state.total = boot.page.total;
    const byID = new Map(state.photos.map((p) => [p.id, p]));
    for (const t of grid.querySelectorAll(".tile[data-id]")) {
      const p = byID.get(t.dataset.id);
      if (p) setAR(t, p.w, p.h);
      t.append(el("span", { class: "tick", "aria-hidden": "true" }));
    }
    renderAll();
    syncURL();
  }
  openFromHash();
})();
