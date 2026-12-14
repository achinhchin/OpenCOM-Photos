// Admin photo grid (Part 7): filters, keyset paging, tick tiles, bulk bar.
"use strict";
(() => {
  const meta = OCP.data("admin-meta") || { events: [], floors: [], authors: [], cameras: [] };
  const $ = (id) => document.getElementById(id);
  const form = $("filters");
  const grid = $("grid");
  const more = $("more");
  const bar = $("bulkbar");
  const BULK_MAX = 1000;
  const statusName = { published: "เผยแพร่", hidden: "ซ่อน", removed: "นำออก" };

  let photos = [];       // loaded, in order
  let next = "";         // cursor of the next page
  let loading = false;
  let gen = 0;           // bumps on every reset so stale responses are dropped
  let lastIdx = -1;      // for shift-click ranges
  const picked = new Set();

  // ---- filters ----
  const opt = (value, text) => OCP.el("option", { value: String(value), text });
  for (const e of meta.events) form.event.append(opt(e.id, e.floor ? `${e.name} (ชั้น ${e.floor})` : e.name));
  for (const f of meta.floors) form.floor.append(opt(f, `ชั้น ${f}`));
  for (const a of meta.authors) form.author.append(opt(a.id, a.name));
  for (const c of meta.cameras) form.camera.append(opt(c, c));

  // Start from the URL (dashboard links use ?status=, ?untagged=1, ?author=none ...).
  const params = new URLSearchParams(location.search);
  for (const el of form.elements) {
    if (!el.name || !params.has(el.name)) continue;
    if (el.type === "checkbox") el.checked = params.get(el.name) === el.value;
    else el.value = params.get(el.name);
  }

  const query = () => {
    const q = new URLSearchParams();
    for (const el of form.elements) {
      if (!el.name) continue;
      if (el.type === "checkbox") { if (el.checked) q.set(el.name, el.value); }
      else if (el.value !== "") q.set(el.name, el.value);
    }
    return q;
  };

  form.addEventListener("change", () => {
    history.replaceState(null, "", "?" + query().toString());
    reset();
  });
  form.addEventListener("submit", (e) => e.preventDefault());

  // ---- tiles ----
  const fmtWhen = (p) => p.time || "ไม่ทราบเวลา";
  const faceBadge = (p) => {
    if (p.facesDone === 1) return OCP.el("span", { class: "badge", text: `☺ ${p.faces}`, title: "ใบหน้า (faces)" });
    if (p.facesDone === 0) return OCP.el("span", { class: "badge", text: "☺ รอคิว", title: "queued" });
    if (p.facesDone === -1) return OCP.el("span", { class: "badge f-fail", text: "☺ ล้มเหลว", title: "failed" });
    return OCP.el("span", { class: "badge f-off", text: "☺ ปิด", title: "indexing off" });
  };

  const tile = (p, i) => {
    const kids = [];
    const ev = p.event ? OCP.el("span", { class: "ev", text: p.eventName || p.event }) : OCP.el("span", { class: "ev none", text: "ยังไม่ระบุกิจกรรม" });
    const sugg = (p.suggest || []).slice(0, 3).map((s) => OCP.el("button", {
      class: "sugg", type: "button", text: `→ ${s.name}`, title: "ใช้กิจกรรมที่แนะนำ (apply suggestion)",
      onclick: (e) => { e.stopPropagation(); apply({ ids: [p.id], action: "event", value: s.id }, e.currentTarget); },
    }));
    kids.push(
      OCP.el("div", { class: "ph" }, [
        OCP.el("img", { src: ADM.thumb(p.id, 400), alt: "", loading: "lazy", decoding: "async", width: String(p.w), height: String(p.h) }),
        OCP.el("span", { class: "tick", "aria-hidden": "true", text: "✓" }),
        OCP.el("button", { class: "zoom", type: "button", "aria-label": "ดูรูปใหญ่ (view)", text: "⤢", onclick: (e) => { e.stopPropagation(); view(p); } }),
        OCP.el("span", { class: `badge s-${p.status}`, text: statusName[p.status] || p.status }),
      ]),
      OCP.el("div", { class: "meta" }, [
        OCP.el("div", { class: "meta-row" }, [OCP.el("time", { class: "t", text: fmtWhen(p) }), p.floor ? OCP.el("span", { class: "sub", text: `ชั้น ${p.floor}` }) : null, faceBadge(p)]),
        OCP.el("div", { class: "meta-row" }, [ev, ...sugg]),
        OCP.el("div", { class: "meta-row" }, [OCP.el("span", { class: p.author ? "sub" : "sub none", text: p.author || "ไม่มีช่างภาพ" })]),
        p.camera ? OCP.el("div", { class: "meta-row" }, [OCP.el("span", { class: "sub", text: p.camera })]) : null,
      ]),
    );
    const li = OCP.el("li", {
      class: "tile", role: "checkbox", tabindex: "0", "aria-checked": picked.has(p.id) ? "true" : "false",
      "aria-label": `${fmtWhen(p)} ${p.eventName || ""}`, "data-i": String(i),
    }, kids);
    li.addEventListener("click", (e) => toggle(i, e.shiftKey));
    li.addEventListener("keydown", (e) => {
      if (e.target !== li) return;
      if (e.key === " " || e.key === "Enter") { e.preventDefault(); toggle(i, e.shiftKey); }
    });
    return li;
  };

  const skeletons = (n) => {
    const out = [];
    for (let i = 0; i < n; i++) out.push(OCP.el("li", { class: "tile sk skeleton", "aria-hidden": "true" }));
    return out;
  };

  const animate = (els) => {
    // ui1 appear: staggered blur in; tiles past the first ~60 just fade.
    els.forEach((el, k) => {
      const blur = k < 60;
      el.animate(
        blur ? [{ opacity: 0, transform: "translateY(10px)", filter: "blur(7px)" }, { opacity: 1, transform: "none", filter: "blur(0px)" }] : [{ opacity: 0 }, { opacity: 1 }],
        { duration: 280, delay: Math.min(k * 30, 120), easing: "cubic-bezier(0.32, 0.72, 0, 1)", fill: "backwards" },
      );
    });
  };

  const load = async () => {
    if (loading) return;
    loading = true;
    const my = gen;
    const sk = skeletons(photos.length ? 4 : 12);
    grid.append(...sk);
    more.hidden = true;
    const q = query();
    if (next) q.set("cursor", next);
    try {
      const r = await OCP.json("/admin/api/photos?" + q.toString());
      if (my !== gen) return;
      const start = photos.length;
      photos.push(...r.photos);
      next = r.next;
      const els = r.photos.map((p, k) => tile(p, start + k));
      sk.forEach((s) => s.remove());
      grid.append(...els);
      animate(els);
      $("empty").hidden = photos.length > 0;
      $("ph-count").textContent = `${photos.length}${next ? "+" : ""} รูป`;
      more.hidden = !next;
    } catch (err) {
      sk.forEach((s) => s.remove());
      if (my === gen) {
        ADM.toast(err.message === "401" ? "หมดเวลาเข้าสู่ระบบ (session expired)" : "โหลดไม่สำเร็จ (load failed)", true);
        more.hidden = !next;
      }
    } finally {
      if (my === gen) loading = false;
    }
  };

  const reset = () => {
    gen++;
    loading = false;
    photos = [];
    next = "";
    lastIdx = -1;
    picked.clear();
    grid.replaceChildren();
    updateBar();
    load();
  };

  more.addEventListener("click", load);
  new IntersectionObserver((es) => { if (es[0].isIntersecting && next && !loading) load(); }, { rootMargin: "600px" }).observe(more.parentElement);

  // ---- selection ----
  const tileAt = (i) => grid.querySelector(`.tile[data-i="${i}"]`);
  const setPicked = (i, on) => {
    const id = photos[i].id;
    if (on) picked.add(id); else picked.delete(id);
    tileAt(i)?.setAttribute("aria-checked", on ? "true" : "false");
  };
  const toggle = (i, range) => {
    const on = !picked.has(photos[i].id);
    if (range && lastIdx >= 0) {
      const [a, b] = lastIdx < i ? [lastIdx, i] : [i, lastIdx];
      for (let k = a; k <= b; k++) setPicked(k, true);
    } else {
      setPicked(i, on);
    }
    lastIdx = i;
    updateBar();
  };
  const updateBar = () => {
    $("bb-n").textContent = picked.size;
    bar.hidden = picked.size === 0;
  };
  $("sel-page").addEventListener("click", () => {
    const all = photos.length > 0 && photos.every((p) => picked.has(p.id));
    photos.forEach((_, i) => setPicked(i, !all));
    updateBar();
  });
  $("bb-clear").addEventListener("click", () => {
    photos.forEach((_, i) => setPicked(i, false));
    updateBar();
  });

  // ---- bulk actions ----
  const dlg = $("dlg-bulk");
  const fields = $("bulk-fields");
  const label = (text, el) => OCP.el("label", { class: "field" }, [text, el]);
  const select = (name, options) => {
    const s = OCP.el("select", { name });
    for (const [v, t] of options) s.append(opt(v, t));
    return s;
  };
  const floorOptions = (keep) => [...(keep ? [["", "คงเดิม (keep)"]] : []), ["0", "ไม่ทราบ (unknown)"], ...meta.floors.map((f) => [String(f), `ชั้น ${f}`])];

  const titles = {
    event: "ตั้งกิจกรรม (set event)", floor: "ตั้งชั้น (set floor)", author: "ตั้งช่างภาพ (set author)",
    hide: "ซ่อนรูป (hide)", publish: "เผยแพร่รูป (publish)", requeue: "ทำดัชนีใบหน้าใหม่ (re-index faces)", delete: "ลบรูปถาวร (delete for good)",
  };
  const notes = {
    event: "กิจกรรมที่มีชั้นประจำจะตั้งชั้นให้ด้วย (events with a fixed floor also set the floor)",
    hide: "เฉพาะรูปที่เผยแพร่อยู่ (only published photos change)",
    publish: "เฉพาะรูปที่ซ่อนอยู่ รูปที่นำออกตามคำขอจะไม่เปลี่ยน (only hidden photos; removed ones stay removed)",
    requeue: "ลบใบหน้าเดิมและเข้าคิวใหม่ (old faces are dropped and the photos re-queued)",
    delete: "ลบไฟล์ต้นฉบับ รูปย่อ และใบหน้า ย้อนกลับไม่ได้ (originals, thumbnails and faces; cannot be undone)",
  };

  const build = (action) => {
    fields.replaceChildren();
    const okBtn = $("bulk-ok");
    okBtn.className = action === "delete" ? "btn btn-bad" : "btn btn-main";
    if (action === "event") {
      const ev = select("value", [["", "— ไม่ระบุ (untag) —"], ...meta.events.map((e) => [e.id, e.floor ? `${e.name} · ชั้น ${e.floor}` : e.name])]);
      const fl = select("floor", floorOptions(true));
      const flLabel = label("ชั้น (floor)", fl);
      const sync = () => { const e = meta.events.find((x) => x.id === ev.value); flLabel.hidden = !!(e && e.floor); };
      ev.addEventListener("change", sync);
      fields.append(label("กิจกรรม (event)", ev), flLabel);
      sync();
    } else if (action === "floor") {
      fields.append(label("ชั้น (floor)", select("value", floorOptions(false))));
    } else if (action === "author") {
      const a = select("value", [["new", "+ ชื่อใหม่ (new name)"], ["none", "— ไม่มี (clear) —"], ...meta.authors.map((x) => [String(x.id), x.name])]);
      const name = OCP.el("input", { name: "name", maxlength: "80", autocomplete: "off" });
      const nameLabel = label("ชื่อใหม่ (new name)", name);
      a.addEventListener("change", () => (nameLabel.hidden = a.value !== "new"));
      if (meta.authors.length) { a.value = String(meta.authors[0].id); nameLabel.hidden = true; }
      fields.append(label("ช่างภาพ (author)", a), nameLabel);
    }
  };

  const body = (action) => {
    const ids = [...picked];
    const f = $("bulk-form");
    if (action === "event") {
      const b = { ids, action, value: f.elements.namedItem("value").value };
      if (f.elements.namedItem("floor").value !== "" && !f.elements.namedItem("floor").closest("label").hidden) b.floor = +f.elements.namedItem("floor").value;
      return b;
    }
    if (action === "floor") return { ids, action, value: +f.elements.namedItem("value").value };
    if (action === "author") {
      const v = f.elements.namedItem("value").value;
      if (v === "none") return { ids, action, value: null };
      if (v === "new") {
        const n = f.elements.namedItem("name").value.trim();
        if (!n) return null;
        return { ids, action, value: n };
      }
      return { ids, action, value: +v };
    }
    return { ids, action };
  };

  const apply = async (req, btn) => {
    ADM.busy(btn, true);
    try {
      const r = await ADM.post("/admin/api/photos/bulk", req);
      ADM.toast(`เปลี่ยนแล้ว ${r.changed} รูป (${r.changed} changed)`);
      if (req.action === "author" && typeof req.value === "string") location.reload(); // new author: refresh the lists
      else reset();
    } catch (err) {
      ADM.toast(err.message, true);
    } finally {
      ADM.busy(btn, false);
    }
  };

  for (const b of bar.querySelectorAll("[data-act]")) {
    b.addEventListener("click", async () => {
      const action = b.dataset.act;
      if (picked.size > BULK_MAX) { ADM.toast(`เลือกได้ครั้งละไม่เกิน ${BULK_MAX} รูป (max ${BULK_MAX})`, true); return; }
      $("bulk-title").textContent = `${titles[action]} · ${picked.size} รูป`;
      $("bulk-note").textContent = notes[action] || "";
      build(action);
      if ((await ADM.open(dlg)) !== "ok") return;
      const req = body(action);
      if (!req) { ADM.toast("กรุณาใส่ชื่อ (enter a name)", true); return; }
      apply(req, b);
    });
  }

  // ---- viewer ----
  const view = (p) => {
    const img = $("view-img");
    img.src = ADM.thumb(p.id, 1600);
    const m = $("view-meta");
    const item = (k, v) => OCP.el("span", {}, [k + " ", OCP.el("b", { text: v })]);
    m.replaceChildren(
      item("เวลา", p.time || "–"), item("กิจกรรม", p.eventName || "–"), item("ชั้น", p.floor ? String(p.floor) : "–"),
      item("ช่างภาพ", p.author || "–"), item("กล้อง", p.camera || "–"), item("EXIF Artist", p.artist || "–"),
      item("ไฟล์", p.name || "–"), item("สถานะ", statusName[p.status] || p.status), item("ใบหน้า", String(p.faces)),
    );
    ADM.open($("dlg-view"));
  };

  load();
})();
