// Part 5: face search page (/find). The selfie is resized and re-encoded as
// JPEG in the browser (also strips EXIF), sent once to /api/find, and kept
// only in this page's memory.
"use strict";
(() => {
  const $ = (id) => document.getElementById(id);
  const box = $("find-box");
  if (!box) return;
  const drop = $("find-drop"), pick = $("find-pick"), preview = $("find-preview"), img = $("find-img");
  const boxes = $("find-boxes"), go = $("find-go"), statusEl = $("find-status");
  const results = $("find-results"), grid = $("find-grid"), countEl = $("find-count"), tips = $("find-tips");
  const bulk = $("find-bulk"), bulkN = $("find-bulk-n");
  const el = window.OCP.el;
  const MAX_SIDE = 1280;

  let blob = null;      // the resized JPEG, kept for a "pick your face" resubmit
  let previewURL = null;
  let busy = false;
  const picked = new Set();

  const MSG = {
    no_face: "ไม่พบใบหน้าในรูปนี้ ลองใช้รูปที่เห็นหน้าชัด ๆ หันหน้าตรง และมีแสงพอ",
    many_pick: "พบหลายใบหน้าในรูป แตะที่หน้าของคุณในรูปด้านบน",
    many_faces: "พบหลายใบหน้าในรูป ลองใช้รูปที่มีแค่คุณคนเดียว",
    busy: "ระบบค้นหาไม่ว่าง ลองใหม่อีกครั้ง",
    rate_limit: "ค้นหาบ่อยเกินไป รอสักครู่แล้วลองใหม่อีกครั้ง",
    too_large: "รูปใหญ่เกินไป ลองใช้รูปอื่น",
    bad_image: "เปิดรูปนี้ไม่ได้ ลองใช้รูป JPEG หรือ PNG",
    decode: "เบราว์เซอร์นี้เปิดรูปนี้ไม่ได้ (เช่น HEIC) ลองถ่ายใหม่หรือใช้รูป JPEG/PNG",
    other: "เกิดข้อผิดพลาด ลองใหม่อีกครั้ง",
  };

  function say(text, error) {
    statusEl.textContent = text || "";
    statusEl.classList.toggle("is-error", !!error);
    statusEl.classList.remove("in");
    if (text) requestAnimationFrame(() => statusEl.classList.add("in"));
  }

  function setBusy(on) {
    busy = on;
    go.disabled = on || !blob;
    go.classList.toggle("is-busy", on);
    go.setAttribute("aria-busy", on ? "true" : "false");
  }

  // Decode (browser applies EXIF orientation), fit to MAX_SIDE, re-encode JPEG 0.9.
  async function resize(file) {
    let src, w, h, done = () => {};
    try {
      src = await createImageBitmap(file, { imageOrientation: "from-image" });
      w = src.width; h = src.height; done = () => src.close();
    } catch {
      const url = URL.createObjectURL(file);
      try {
        src = new Image();
        src.decoding = "async";
        src.src = url;
        await src.decode();
        w = src.naturalWidth; h = src.naturalHeight;
      } finally {
        URL.revokeObjectURL(url);
      }
    }
    if (!w || !h) throw new Error("decode");
    const k = Math.min(1, MAX_SIDE / Math.max(w, h));
    const c = document.createElement("canvas");
    c.width = Math.max(1, Math.round(w * k));
    c.height = Math.max(1, Math.round(h * k));
    const ctx = c.getContext("2d");
    ctx.imageSmoothingQuality = "high";
    ctx.drawImage(src, 0, 0, c.width, c.height);
    done();
    const out = await new Promise((res) => c.toBlob(res, "image/jpeg", 0.9));
    if (!out) throw new Error("decode");
    return out;
  }

  async function choose(file) {
    if (!file || busy) return;
    clearBoxes();
    hideResults();
    say("กำลังเตรียมรูป…");
    try {
      blob = await resize(file);
    } catch {
      blob = null;
      setBusy(false);
      say(MSG.decode, true);
      return;
    }
    if (previewURL) URL.revokeObjectURL(previewURL);
    previewURL = URL.createObjectURL(blob);
    img.src = previewURL;
    preview.hidden = false;
    pick.hidden = true;
    preview.classList.remove("in");
    img.decode().catch(() => {}).then(() => requestAnimationFrame(() => preview.classList.add("in")));
    search(null);
  }

  async function search(face) {
    if (!blob || busy) return;
    setBusy(true);
    clearBoxes();
    say("กำลังค้นหา… อาจใช้เวลาสักครู่");
    const fd = new FormData();
    if (face != null) fd.append("face", String(face));
    fd.append("selfie", blob, "selfie.jpg");
    let r, body = null;
    try {
      r = await fetch("/api/find", { method: "POST", body: fd, credentials: "same-origin", cache: "no-store" });
      body = await r.json().catch(() => null);
    } catch {
      setBusy(false);
      say(MSG.busy, true);
      return;
    }
    setBusy(false);
    if (r.ok && body && Array.isArray(body.photos)) {
      say("");
      showResults(body.photos);
      return;
    }
    const code = (body && body.error) || (r.status === 503 ? "busy" : r.status === 429 ? "rate_limit" : r.status === 413 ? "too_large" : "other");
    if (code === "many_faces" && Array.isArray(body.faces) && body.faces.length) {
      showBoxes(body.faces);
      say(MSG.many_pick, true);
      return;
    }
    say(MSG[code] || MSG.other, true);
  }

  function clearBoxes() {
    boxes.replaceChildren();
    preview.classList.remove("picking");
  }

  // Boxes are [x, y, w, h] as fractions of the (upright) image we sent.
  function showBoxes(faces) {
    clearBoxes();
    faces.forEach((f, i) => {
      if (!Array.isArray(f) || f.length !== 4) return;
      const b = el("button", { type: "button", class: "find-face", "aria-label": `ใบหน้าที่ ${i + 1}`, onclick: () => search(i) });
      b.style.setProperty("left", `${f[0] * 100}%`);
      b.style.setProperty("top", `${f[1] * 100}%`);
      b.style.setProperty("width", `${f[2] * 100}%`);
      b.style.setProperty("height", `${f[3] * 100}%`);
      b.style.setProperty("--i", i);
      boxes.append(b);
    });
    preview.classList.add("picking");
  }

  function hideResults() {
    results.hidden = true;
    grid.replaceChildren();
    picked.clear();
    updateBulk();
  }

  function showResults(photos) {
    grid.replaceChildren();
    picked.clear();
    updateBulk();
    const canRemove = !!(window.OCPRemoval && typeof window.OCPRemoval.open === "function");
    countEl.textContent = photos.length ? `พบ ${photos.length} รูปที่น่าจะมีคุณ` : "ไม่พบรูปที่ตรงกับใบหน้านี้";
    tips.hidden = photos.length > 0;
    photos.forEach((p, i) => {
      const thumb = el("img", { src: window.OCP.thumb(p.id, 400), alt: p.time ? `รูปเวลา ${p.time}` : "รูปในงาน", loading: i < 12 ? "eager" : "lazy", decoding: "async", width: p.w || null, height: p.h || null });
      const meta = [p.time, p.eventName].filter(Boolean).join(" · ");
      const link = el("a", { class: "find-tile-link", href: `/#p=${encodeURIComponent(p.id)}` }, [thumb, meta ? el("span", { class: "find-tile-meta", text: meta }) : null]);
      let tick = null;
      if (canRemove) {
        const cb = el("input", { type: "checkbox", class: "find-tick-input", "aria-label": "เลือกรูปนี้", onchange: (e) => {
          e.target.checked ? picked.add(p.id) : picked.delete(p.id);
          li.classList.toggle("is-picked", e.target.checked);
          updateBulk();
        } });
        tick = el("label", { class: "find-tick" }, [cb, el("span", { class: "find-tick-mark", "aria-hidden": "true" })]);
      }
      const li = el("li", { class: "find-tile" }, [link, tick]);
      li.style.setProperty("--i", Math.min(i, 12));
      grid.append(li);
    });
    results.hidden = false;
    requestAnimationFrame(() => results.classList.add("in"));
    if (photos.length) results.scrollIntoView({ behavior: "smooth", block: "start" });
  }

  function updateBulk() {
    const n = picked.size;
    if (!n) {
      if (!bulk.hidden && !bulk.classList.contains("out")) {
        bulk.classList.add("out");
        setTimeout(() => { bulk.hidden = true; bulk.classList.remove("out"); }, 140);
      }
      return;
    }
    bulkN.textContent = `เลือก ${n} รูป`;
    bulk.classList.remove("out");
    bulk.hidden = false;
  }

  $("find-bulk-go").addEventListener("click", () => {
    if (picked.size && window.OCPRemoval) window.OCPRemoval.open([...picked]);
  });
  $("find-bulk-clear").addEventListener("click", () => {
    picked.clear();
    grid.querySelectorAll(".find-tick-input").forEach((cb) => { cb.checked = false; });
    grid.querySelectorAll(".is-picked").forEach((li) => li.classList.remove("is-picked"));
    updateBulk();
  });

  for (const id of ["find-camera", "find-file"]) {
    const input = $(id);
    input.addEventListener("change", () => {
      const f = input.files && input.files[0];
      input.value = "";
      choose(f);
    });
  }
  go.addEventListener("click", () => search(null));

  // Drag and drop (desktop).
  let depth = 0;
  box.addEventListener("dragenter", (e) => { e.preventDefault(); depth++; drop.classList.add("over"); });
  box.addEventListener("dragover", (e) => { e.preventDefault(); });
  box.addEventListener("dragleave", () => { if (--depth <= 0) { depth = 0; drop.classList.remove("over"); } });
  box.addEventListener("drop", (e) => {
    e.preventDefault();
    depth = 0;
    drop.classList.remove("over");
    const f = e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files[0];
    if (f && /^image\//.test(f.type || "image/")) choose(f);
  });
  // Let a stray drop elsewhere on the page not navigate away.
  window.addEventListener("dragover", (e) => e.preventDefault());
  window.addEventListener("drop", (e) => e.preventDefault());
})();
