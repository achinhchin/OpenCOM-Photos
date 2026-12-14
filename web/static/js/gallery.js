// Part 4: gallery page. Filters (timeline, floor/event/author chips) in the URL,
// justified grid with infinite scroll, viewer dialog with deep link #p=<id>.
// Data comes from <script type="application/json" id="gallery-data"> and
// /api/photos; it reaches the DOM only through OCP.el / textContent.
"use strict";
(() => {
  const OCP = window.OCP;
  const boot = OCP.data("gallery-data");
  if (!boot) return;
  const $ = (id) => document.getElementById(id);
  const facets = boot.facets;

  const T0 = 8 * 60, T1 = 17 * 60 + 30, SPAN = T1 - T0, STEP = 10; // timeline 08:00–17:30
  const PAGE = 60;
  const FLOORS = facets.floors.map((f) => f.floor);
  const EVENTS = new Map(facets.events.map((e) => [e.id, e]));
  const AUTHORS = new Map(facets.authors.map((a) => [String(a.id), a]));

  const grid = $("grid"), empty = $("empty"), status = $("result-count");
  const clearBtn = $("filter-clear"), countBadge = $("filter-n");

  // ---------- state ----------
  const filter = { from: null, to: null, floor: new Set(), event: new Set(), author: new Set() };
  const state = { photos: [], next: "", total: 0, loading: false, ctrl: null, error: false };

  const hhmm = (m) => String(Math.floor(m / 60)).padStart(2, "0") + ":" + String(m % 60).padStart(2, "0");
  const clockMin = (v) => {
    const m = /^(\d\d):(\d\d)$/.exec(v || "");
    if (!m || +m[1] > 23 || +m[2] > 59) return null;
    return +m[1] * 60 + +m[2];
  };

  // Read the URL's filters, keeping only known values. Returns true when the
  // URL had something the server-rendered first page did not use.
  function readURL() {
    const q = new URLSearchParams(location.search);
    let dirty = q.has("cursor");
    const keep = (k, ok, set) => {
      for (const v of q.getAll(k)) { if (ok(v)) set.add(v); else if (v !== "") dirty = true; }
    };
    keep("floor", (v) => FLOORS.includes(+v) && String(+v) === v, filter.floor);
    keep("event", (v) => EVENTS.has(v), filter.event);
    keep("author", (v) => AUTHORS.has(v), filter.author);
    filter.from = clockMin(q.get("from"));
    filter.to = clockMin(q.get("to"));
    if ((q.get("from") && filter.from == null) || (q.get("to") && filter.to == null)) dirty = true;
    if (filter.from != null && filter.to != null && filter.from >= filter.to) { filter.from = filter.to = null; dirty = true; }
    return dirty;
  }

  function query() {
    const q = new URLSearchParams();
    if (filter.from != null) q.set("from", hhmm(filter.from));
    if (filter.to != null) q.set("to", hhmm(filter.to));
    for (const k of ["floor", "event", "author"]) for (const v of filter[k]) q.append(k, v);
    return q;
  }

  const activeCount = () => (filter.from != null || filter.to != null ? 1 : 0) + filter.floor.size + filter.event.size + filter.author.size;

  function syncURL() {
    const q = query().toString();
    history.replaceState(history.state, "", location.pathname + (q ? "?" + q : "") + location.hash);
  }

  // ---------- grid ----------
  function tile(p) {
    const alt = "รูป" + (p.time ? " เวลา " + p.time : "") + (p.eventName ? " · " + p.eventName : "");
    const a = OCP.el("a", { class: "tile", href: OCP.thumb(p.id, 1600), "data-id": p.id }, [
      OCP.el("img", { src: OCP.thumb(p.id, 400), width: p.w, height: p.h, loading: "lazy", decoding: "async", alt }),
    ]);
    setAR(a, p.w, p.h);
    return a;
  }

  function setAR(el, w, h) {
    if (w > 0 && h > 0) el.style.setProperty("--ar", Math.min(4, Math.max(0.25, w / h)).toFixed(4));
  }

  function skeletons(n) {
    const ars = [1.5, 0.667, 1.333, 1.5, 1, 1.5, 0.75];
    const out = [];
    for (let i = 0; i < n; i++) {
      const s = OCP.el("div", { class: "tile skeleton", "aria-hidden": "true" });
      s.style.setProperty("--ar", ars[i % ars.length]);
      out.push(s);
    }
    grid.append(...out);
    return out;
  }

  // Motion (docs/DESIGN.md): tiles enter in batches as they scroll in; only
  // the first ~60 per result set get the blur rise, later ones just fade.
  let triggers = [], animated = 0;
  function animateIn(tiles) {
    const g = window.gsap;
    if (!g || !tiles.length) return;
    const run = (els) => {
      const fancy = animated < 60;
      animated += els.length;
      if (fancy) {
        g.fromTo(els, { opacity: 0, y: 28, scale: 0.96, filter: "blur(14px)" },
          { opacity: 1, y: 0, scale: 1, filter: "blur(0px)", duration: 1.1, stagger: Math.min(0.07, 0.6 / els.length), ease: "expo.out", clearProps: "filter,transform" });
      } else {
        g.to(els, { opacity: 1, duration: 0.5, ease: "power1.out" });
      }
    };
    const ST = window.ScrollTrigger;
    if (ST && ST.batch) {
      g.registerPlugin(ST);
      g.set(tiles, { opacity: 0 });
      triggers.push(...ST.batch(tiles, { start: "top 98%", once: true, onEnter: run }));
    } else {
      run(tiles);
    }
  }

  function resetMotion() {
    for (const t of triggers) t.kill();
    triggers = [];
    animated = 0;
  }

  function renderStatus() {
    status.textContent = "";
    if (state.error) {
      status.append("โหลดไม่สำเร็จ ลองใหม่อีกครั้ง");
      return;
    }
    const n = OCP.el("span", { class: "num", text: state.total.toLocaleString("th-TH") });
    if (activeCount()) status.append("พบ ", n, " รูป จาก " + facets.total.toLocaleString("th-TH"));
    else status.append("ทั้งหมด ", n, " รูป");
    const c = activeCount();
    clearBtn.hidden = c === 0;
    countBadge.hidden = c === 0;
    countBadge.textContent = String(c);
  }

  async function fetchPage(cursor) {
    const q = query();
    q.set("limit", String(PAGE));
    if (cursor) q.set("cursor", cursor);
    if (state.ctrl) state.ctrl.abort();
    state.ctrl = new AbortController();
    return OCP.json("/api/photos?" + q.toString(), { signal: state.ctrl.signal });
  }

  let seq = 0; // the newest request wins; older answers are dropped
  async function reload() {
    syncURL();
    resetMotion();
    const my = ++seq;
    state.loading = true;
    state.error = false;
    grid.textContent = "";
    grid.setAttribute("aria-busy", "true");
    empty.hidden = true;
    skeletons(18);
    let r = null;
    try {
      r = await fetchPage("");
    } catch (e) {
      if (my !== seq) return;
      state.error = true;
    }
    if (my !== seq) return;
    grid.textContent = "";
    if (r) {
      state.photos = r.photos;
      state.next = r.next;
      state.total = r.total;
      const tiles = r.photos.map(tile);
      grid.append(...tiles);
      empty.hidden = r.photos.length > 0;
      animateIn(tiles);
    } else {
      state.photos = [];
      state.next = "";
    }
    state.loading = false;
    grid.setAttribute("aria-busy", "false");
    renderStatus();
    renderChips();
    renderTimeline();
    checkSentinel();
  }

  let reloadTimer = 0;
  const apply = () => {
    renderStatus();
    renderChips();
    renderTimeline();
    clearTimeout(reloadTimer);
    reloadTimer = setTimeout(reload, 120);
  };

  async function loadMore() {
    if (!state.next || state.loading || state.error) return false;
    const my = seq;
    state.loading = true;
    grid.setAttribute("aria-busy", "true");
    const sk = skeletons(12);
    let r = null;
    try {
      r = await fetchPage(state.next);
    } catch (e) {
      if (my === seq && e.name !== "AbortError") { state.error = true; renderStatus(); }
    }
    if (my !== seq) return false; // a filter change replaced the grid meanwhile
    sk.forEach((s) => s.remove());
    state.loading = false;
    grid.setAttribute("aria-busy", "false");
    if (!r) return false;
    state.photos.push(...r.photos);
    state.next = r.next;
    const tiles = r.photos.map(tile);
    grid.append(...tiles);
    animateIn(tiles);
    if (r.photos.length) checkSentinel();
    return r.photos.length > 0;
  }

  const sentinel = $("sentinel");
  let sentinelVisible = false;
  const io = new IntersectionObserver((es) => {
    sentinelVisible = es.some((e) => e.isIntersecting);
    if (sentinelVisible) loadMore();
  }, { rootMargin: "1200px 0px" });
  io.observe(sentinel);
  // After a page arrives the sentinel may still be in view: keep loading.
  function checkSentinel() {
    requestAnimationFrame(() => { if (sentinelVisible) loadMore(); });
  }

  // ---------- chips ----------
  const chipsBox = $("chips");
  function chip(label, count, on, onClick) {
    const b = OCP.el("button", { type: "button", class: "chip", "aria-pressed": on ? "true" : "false", onclick: onClick }, [
      OCP.el("span", { text: label }),
      count != null ? OCP.el("span", { class: "num", text: String(count) }) : null,
    ]);
    return b;
  }
  function group(label, kids) {
    if (!kids.length) return null;
    return OCP.el("div", { class: "chip-group", role: "group", "aria-label": label }, [OCP.el("span", { class: "chip-label", text: label }), ...kids]);
  }
  const toggle = (set, v) => () => { set.has(v) ? set.delete(v) : set.add(v); apply(); };

  function renderChips() {
    const focused = document.activeElement && chipsBox.contains(document.activeElement) ? document.activeElement.dataset.key : null;
    chipsBox.textContent = "";
    const floors = facets.floors.map((f) => chip("ชั้น " + f.floor, f.count, filter.floor.has(String(f.floor)), toggle(filter.floor, String(f.floor))));
    const evs = facets.events.filter((e) => e.count > 0 || filter.event.has(e.id))
      .map((e) => chip(e.name, e.count, filter.event.has(e.id), toggle(filter.event, e.id)));
    const aus = facets.authors.filter((a) => a.count > 0 || filter.author.has(String(a.id)))
      .map((a) => chip(a.id === 0 ? "ไม่ระบุช่างภาพ" : a.name, a.count, filter.author.has(String(a.id)), toggle(filter.author, String(a.id))));
    floors.forEach((b, i) => (b.dataset.key = "f" + facets.floors[i].floor));
    evs.forEach((b) => (b.dataset.key = "e" + b.firstChild.textContent));
    aus.forEach((b) => (b.dataset.key = "a" + b.firstChild.textContent));
    for (const g of [group("ชั้น", floors), group("กิจกรรม", evs), group("ช่างภาพ", aus)]) if (g) chipsBox.append(g);
    if (focused) {
      const again = chipsBox.querySelector(`[data-key="${CSS.escape(focused)}"]`);
      if (again) again.focus();
    }
  }

  clearBtn.addEventListener("click", () => {
    filter.from = filter.to = null;
    filter.floor.clear(); filter.event.clear(); filter.author.clear();
    apply();
  });

  // ---------- timeline ----------
  const tl = $("timeline");
  const pct = (m) => ((m - T0) / SPAN) * 100 + "%";
  const snap = (m) => Math.max(T0, Math.min(T1, Math.round(m / STEP) * STEP));
  let range = null; // [a, b] while dragging, before commit
  const cur = () => range || [filter.from ?? T0, filter.to ?? T1];

  const plot = OCP.el("div", { class: "tl-plot" });
  const out = OCP.el("div", { class: "tl-out", "aria-hidden": "true" });
  const hist = OCP.el("div", { class: "tl-hist" });
  const bars = [];
  {
    const max = Math.max(1, ...facets.hist.map((h) => h.count));
    for (const h of facets.hist) {
      const m = clockMin(h.t);
      const b = OCP.el("div", { class: "tl-bar", title: h.t + " · " + h.count + " รูป" });
      b.style.left = pct(m);
      b.style.width = `calc(${(STEP / SPAN) * 100}% - 2px)`;
      b.style.height = h.count ? Math.max(6, (h.count / max) * 100) + "%" : "0";
      b.dataset.m = m;
      bars.push(b);
      hist.append(b);
    }
  }
  const lanes = OCP.el("div", { class: "tl-lanes" });
  const bands = [];
  for (const fl of FLOORS) {
    const lane = OCP.el("div", { class: "tl-lane" }, [OCP.el("span", { class: "tl-lane-label", text: "ชั้น " + fl })]);
    // Events with the same slot on a floor share one band (Registration · Showcase).
    const slots = new Map();
    for (const e of facets.events) {
      if (e.floor !== fl || !e.start) continue;
      const k = e.start + "-" + e.end;
      if (!slots.has(k)) slots.set(k, []);
      slots.get(k).push(e);
    }
    for (const evs of slots.values()) {
      const s = clockMin(evs[0].start), en = clockMin(evs[0].end);
      const name = evs.map((e) => e.name).join(" · ");
      const band = OCP.el("div", { class: "tl-band", title: name + " " + evs[0].start + "–" + evs[0].end, text: name });
      band.style.left = pct(s);
      band.style.width = ((en - s) / SPAN) * 100 + "%";
      band.dataset.events = evs.map((e) => e.id).join(",");
      bands.push(band);
      lane.append(band);
    }
    lanes.append(lane);
  }
  const axis = OCP.el("div", { class: "tl-axis", "aria-hidden": "true" });
  for (let h = 8; h <= 17; h++) {
    const t = OCP.el("span", { class: "tl-tick", text: String(h).padStart(2, "0") });
    t.style.left = pct(h * 60);
    axis.append(t);
    const r = OCP.el("div", { class: "tl-rule" });
    r.style.left = pct(h * 60);
    plot.append(r);
  }
  const shadeL = OCP.el("div", { class: "tl-shade" }), shadeR = OCP.el("div", { class: "tl-shade" });
  const sel = OCP.el("div", { class: "tl-sel" });
  shadeL.style.left = "0";
  shadeR.style.right = "0";
  const handle = (label) => OCP.el("button", { type: "button", class: "tl-handle", role: "slider", "aria-label": label, "aria-valuemin": T0, "aria-valuemax": T1 });
  const hA = handle("เวลาเริ่ม"), hB = handle("เวลาสิ้นสุด");
  plot.prepend(hist);
  plot.append(lanes, axis, shadeL, shadeR, sel, hA, hB);
  tl.append(out, plot);

  function renderTimeline() {
    const [a, b] = cur();
    const ranged = a > T0 || b < T1;
    tl.classList.toggle("ranged", ranged);
    shadeL.style.width = pct(a);
    shadeR.style.width = ((T1 - b) / SPAN) * 100 + "%";
    sel.style.left = pct(a);
    sel.style.width = ((b - a) / SPAN) * 100 + "%";
    hA.style.left = pct(a);
    hB.style.left = pct(b);
    for (const [h, v] of [[hA, a], [hB, b]]) {
      h.setAttribute("aria-valuenow", v);
      h.setAttribute("aria-valuetext", hhmm(v));
    }
    for (const bar of bars) bar.classList.toggle("on", ranged && +bar.dataset.m >= a && +bar.dataset.m < b);
    for (const band of bands) band.classList.toggle("on", band.dataset.events.split(",").some((id) => filter.event.has(id)));
    out.textContent = ranged ? hhmm(a) + "\n–" + hhmm(b) : "ทั้งวัน";
  }

  function commit(a, b) {
    range = null;
    filter.from = a > T0 ? a : null;
    filter.to = b < T1 ? b : null;
    apply();
  }

  const toMin = (x) => {
    const r = plot.getBoundingClientRect();
    return T0 + ((x - r.left) / r.width) * SPAN;
  };

  // Drag on the strip selects a range; drag a handle moves that end; a tap on
  // an event band toggles that event.
  let drag = null;
  plot.addEventListener("pointerdown", (e) => {
    if (e.button !== 0) return;
    const [a, b] = cur();
    const which = e.target === hA ? "a" : e.target === hB ? "b" : null;
    drag = { id: e.pointerId, x: e.clientX, y: e.clientY, start: snap(toMin(e.clientX)), which, a, b, moved: false, target: e.target };
    if (which) { plot.setPointerCapture(e.pointerId); drag.moved = true; e.preventDefault(); }
  });
  plot.addEventListener("pointermove", (e) => {
    if (!drag || e.pointerId !== drag.id) return;
    if (!drag.moved) {
      const dx = Math.abs(e.clientX - drag.x), dy = Math.abs(e.clientY - drag.y);
      if (dx < 6) { if (dy > 10) drag = null; return; }
      drag.moved = true;
      plot.setPointerCapture(e.pointerId);
    }
    const m = snap(toMin(e.clientX));
    if (drag.which === "a") range = [Math.min(m, drag.b - STEP), drag.b];
    else if (drag.which === "b") range = [drag.a, Math.max(m, drag.a + STEP)];
    else range = [Math.min(drag.start, m), Math.max(drag.start, m)];
    if (range[1] - range[0] < STEP) range = [range[0], Math.min(T1, range[0] + STEP)];
    renderTimeline();
  });
  const endDrag = (e) => {
    if (!drag || e.pointerId !== drag.id) return;
    const d = drag;
    drag = null;
    if (d.moved && range) { commit(range[0], range[1]); return; }
    range = null;
    if (e.type === "pointerup") {
      const band = d.target.closest && d.target.closest(".tl-band");
      if (band) {
        const ids = band.dataset.events.split(",");
        const on = ids.some((id) => filter.event.has(id));
        for (const id of ids) on ? filter.event.delete(id) : filter.event.add(id);
        apply();
      }
    }
    renderTimeline();
  };
  plot.addEventListener("pointerup", endDrag);
  plot.addEventListener("pointercancel", endDrag);

  for (const [h, end] of [[hA, "a"], [hB, "b"]]) {
    h.addEventListener("keydown", (e) => {
      let [a, b] = cur();
      const step = e.shiftKey ? 60 : STEP;
      let v = end === "a" ? a : b;
      if (e.key === "ArrowLeft" || e.key === "ArrowDown") v -= step;
      else if (e.key === "ArrowRight" || e.key === "ArrowUp") v += step;
      else if (e.key === "Home") v = T0;
      else if (e.key === "End") v = T1;
      else return;
      e.preventDefault();
      v = snap(v);
      if (end === "a") a = Math.min(v, b - STEP); else b = Math.max(v, a + STEP);
      commit(a, b);
    });
  }

  // ---------- phone bottom sheet ----------
  const fpanel = $("fpanel"), fbar = $("fbar"), sheet = $("filter-sheet"), sheetBody = $("sheet-body");
  const phone = matchMedia("(max-width: 640px)");
  function place() {
    if (phone.matches) { if (fpanel.parentNode !== sheetBody) sheetBody.append(fpanel); }
    else {
      if (fpanel.parentNode !== fbar) fbar.append(fpanel);
      if (sheet.open) sheet.close();
    }
  }
  phone.addEventListener("change", place);
  place();

  // Close with the ui1 blur-out, then close() (so Safari shows it).
  function closeAnimated(d, after) {
    if (!d.open || d.classList.contains("closing")) return;
    d.classList.add("closing");
    let done = false;
    const fin = () => {
      if (done) return;
      done = true;
      d.classList.remove("closing");
      d.close();
      if (after) after();
    };
    d.addEventListener("animationend", fin, { once: true });
    setTimeout(fin, 250);
  }
  const outside = (d, fn) => d.addEventListener("click", (e) => { if (e.target === d) fn(); });

  $("filter-open").addEventListener("click", () => sheet.showModal());
  $("sheet-close").addEventListener("click", () => closeAnimated(sheet));
  $("sheet-done").addEventListener("click", () => closeAnimated(sheet));
  sheet.addEventListener("cancel", (e) => { e.preventDefault(); closeAnimated(sheet); });
  outside(sheet, () => closeAnimated(sheet));

  // ---------- viewer ----------
  const viewer = $("viewer"), vImg = $("viewer-img"), vPrev = $("viewer-prev"), vNext = $("viewer-next");
  const vRemove = $("viewer-remove"), vDownload = $("viewer-download");
  let vi = -1, single = null; // single: a deep-linked photo not in the loaded list
  const vlist = () => (single ? [single] : state.photos);

  function fillViewer() {
    const p = vlist()[vi];
    if (!p) return;
    vImg.classList.add("loading");
    vImg.width = p.w;
    vImg.height = p.h;
    vImg.src = OCP.thumb(p.id, 400);
    vImg.alt = "รูป" + (p.time ? " เวลา " + p.time : "") + (p.eventName ? " · " + p.eventName : "");
    const big = new Image();
    big.onload = () => { if (vlist()[vi] === p) { vImg.src = big.src; vImg.classList.remove("loading"); } };
    big.src = OCP.thumb(p.id, 1600);
    $("viewer-time").textContent = p.time || "ไม่ทราบเวลา";
    $("viewer-event").textContent = p.eventName || "—";
    $("viewer-floor").textContent = p.floor ? "ชั้น " + p.floor : "—";
    $("viewer-author").textContent = p.author || "—";
    vDownload.href = OCP.original(p.id);
    vPrev.disabled = single != null || vi <= 0;
    vNext.disabled = single != null || (vi >= state.photos.length - 1 && !state.next);
    vRemove.hidden = !(window.OCPRemoval && typeof window.OCPRemoval.open === "function");
    history.replaceState(history.state, "", location.pathname + location.search + "#p=" + p.id);
    // Warm the neighbours.
    for (const n of [vlist()[vi + 1], vlist()[vi - 1]]) if (n) new Image().src = OCP.thumb(n.id, 1600);
  }

  function openViewer(i, one) {
    single = one || null;
    vi = i;
    fillViewer();
    if (!viewer.open) viewer.showModal();
  }

  function closeViewer() {
    closeAnimated(viewer, () => {
      vImg.removeAttribute("src");
      single = null;
      history.replaceState(history.state, "", location.pathname + location.search);
      const t = vi >= 0 && grid.querySelector(`.tile[data-id="${vlist()[vi]?.id || ""}"]`);
      if (t) t.focus({ preventScroll: true });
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
  vRemove.addEventListener("click", () => {
    const p = vlist()[vi];
    if (p && window.OCPRemoval) window.OCPRemoval.open([p.id]);
  });
  { // swipe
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
    const i = state.photos.findIndex((p) => p.id === a.dataset.id);
    if (i < 0) return;
    e.preventDefault();
    openViewer(i);
  });

  async function openFromHash() {
    const m = /^#p=([a-z2-7]{16})$/.exec(location.hash);
    if (!m) return;
    const i = state.photos.findIndex((p) => p.id === m[1]);
    if (i >= 0) { openViewer(i); return; }
    try {
      const r = await OCP.json("/api/photos?id=" + m[1]);
      if (r.photos.length) openViewer(0, r.photos[0]);
    } catch (e) { /* unknown or unpublished photo: stay on the grid */ }
  }
  addEventListener("hashchange", openFromHash);

  // ---------- header height for the sticky filter bar ----------
  const top = document.querySelector(".top");
  if (top) {
    const setTop = () => document.documentElement.style.setProperty("--top-h", top.offsetHeight + "px");
    setTop();
    new ResizeObserver(setTop).observe(top);
  }

  // ---------- start ----------
  const dirty = readURL();
  if (dirty) {
    reload();
  } else {
    state.photos = boot.page.photos;
    state.next = boot.page.next;
    state.total = boot.page.total;
    // Hydrate the server-rendered tiles.
    const tiles = [...grid.querySelectorAll(".tile[data-id]")];
    const byID = new Map(state.photos.map((p) => [p.id, p]));
    for (const t of tiles) { const p = byID.get(t.dataset.id); if (p) setAR(t, p.w, p.h); }
    renderStatus();
    renderChips();
    renderTimeline();
    animateIn(tiles);
    syncURL();
  }
  openFromHash();
})();
