// Admin shared behaviour (Part 7): ui1 dialogs, gliding tabs, confirmations,
// clock-shift preview, worker health. Server data only via textContent.
"use strict";
(() => {
  const ADM = (window.ADM = {});

  // Admin file URLs (any status, session cookie).
  ADM.thumb = (id, size) => `/admin/p/${encodeURIComponent(id)}/${size}.jpg`;

  // POST JSON to an admin API; throws Error with the server's message.
  ADM.post = async (url, body) => {
    const r = await fetch(url, {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
    let data = null;
    try { data = await r.json(); } catch { /* not JSON */ }
    if (!r.ok) throw new Error((data && data.message) || `HTTP ${r.status}`);
    return data;
  };

  // Popups blur away before they close; a tap outside closes them.
  ADM.wireDialog = (dialog) => {
    if (dialog.dataset.wired) return;
    dialog.dataset.wired = "1";
    let timer;
    let outside = false;
    const leave = (value) => {
      if (!dialog.open || dialog.dataset.leaving) return;
      dialog.dataset.leaving = "1";
      timer = setTimeout(() => dialog.close(value), 180);
    };
    dialog.leave = leave;
    const missed = (e) => {
      const r = dialog.getBoundingClientRect();
      return e.target === dialog && (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom);
    };
    dialog.addEventListener("pointerdown", (e) => (outside = missed(e)));
    dialog.addEventListener("click", (e) => outside && missed(e) && leave("no"));
    dialog.addEventListener("cancel", (e) => { e.preventDefault(); leave("no"); });
    for (const b of dialog.querySelectorAll("[data-close]")) b.addEventListener("click", () => leave("no"));
    // method="dialog" forms: animate out, then close with the submitter's value.
    for (const f of dialog.querySelectorAll('form[method="dialog"]')) {
      f.addEventListener("submit", (e) => { e.preventDefault(); leave(e.submitter?.value ?? "ok"); });
    }
    dialog.addEventListener("close", () => { clearTimeout(timer); delete dialog.dataset.leaving; });
  };
  ADM.open = (dialog) => new Promise((resolve) => {
    ADM.wireDialog(dialog);
    dialog.returnValue = "";
    dialog.addEventListener("close", () => resolve(dialog.returnValue), { once: true });
    dialog.showModal();
  });
  document.querySelectorAll("dialog").forEach(ADM.wireDialog);
  for (const b of document.querySelectorAll("[data-open]")) {
    b.addEventListener("click", () => ADM.open(document.getElementById(b.dataset.open)));
  }

  // Toast that blurs in and out.
  let toastTimer;
  ADM.toast = (msg, bad = false) => {
    const t = document.getElementById("toast");
    if (!t) return;
    t.textContent = msg;
    t.classList.toggle("bad", bad);
    t.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => (t.hidden = true), bad ? 6000 : 3000);
  };

  // Spinner inside the pressed button.
  ADM.busy = (btn, on) => { if (btn) { btn.classList.toggle("busy", on); btn.disabled = on; } };

  // Gliding highlight behind the current section tab.
  const nav = document.querySelector(".subnav");
  const glide = () => {
    const tab = nav.querySelector("a[aria-current]");
    if (!tab) return;
    nav.style.setProperty("--x", `${tab.offsetLeft}px`);
    nav.style.setProperty("--w", `${tab.offsetWidth}px`);
    if (!nav.dataset.set) requestAnimationFrame(() => (nav.dataset.set = "1"));
  };
  if (nav) {
    glide();
    new ResizeObserver(glide).observe(nav);
    nav.querySelector("a[aria-current]")?.scrollIntoView({ block: "nearest", inline: "center" });
    for (const a of nav.querySelectorAll("a")) {
      a.addEventListener("click", () => {
        nav.querySelector("a[aria-current]")?.removeAttribute("aria-current");
        a.setAttribute("aria-current", "page");
        glide();
      });
    }
  }

  // Drop the ?m= flash code from the address bar so a reload doesn't repeat it.
  if (location.search.includes("m=")) {
    const u = new URL(location.href);
    u.searchParams.delete("m");
    history.replaceState(null, "", u);
  }

  // Forms with data-confirm ask in a glass dialog first.
  const confirmDlg = document.getElementById("dlg-confirm");
  for (const f of document.querySelectorAll("form[data-confirm]")) {
    f.addEventListener("submit", async (e) => {
      if (f.dataset.ok || !confirmDlg) return;
      e.preventDefault();
      document.getElementById("confirm-text").textContent = f.dataset.confirm;
      if ((await ADM.open(confirmDlg)) === "ok") { f.dataset.ok = "1"; f.requestSubmit(); }
    });
  }

  // Typed confirmation: the submit button stays off until the word matches.
  for (const f of document.querySelectorAll("form[data-typed]")) {
    const input = f.querySelector('input[name="confirm"]');
    const btn = f.querySelector('button[type="submit"]');
    input.addEventListener("input", () => (btn.disabled = input.value !== f.dataset.typed));
    f.addEventListener("submit", () => ADM.busy(btn, true));
  }

  // Camera clocks: preview the first/last time with the typed shift.
  const parseShift = (v) => {
    v = v.trim().toLowerCase().replace(/\s+/g, "");
    let sign = 1;
    if (v[0] === "+" || v[0] === "-") { if (v[0] === "-") sign = -1; v = v.slice(1); }
    if (!v) return null;
    let m = v.match(/^(\d{1,5}):(\d{1,2})(?::(\d{1,2}))?$/);
    if (m) {
      if (+m[2] > 59 || +(m[3] || 0) > 59) return null;
      return sign * (+m[1] * 3600 + +m[2] * 60 + +(m[3] || 0));
    }
    if (/^\d+$/.test(v)) return sign * +v;
    m = v.match(/^(?:(\d{1,5})d)?(?:(\d{1,6})h)?(?:(\d{1,7})m)?(?:(\d{1,9})s)?$/);
    if (m) return sign * (+(m[1] || 0) * 86400 + +(m[2] || 0) * 3600 + +(m[3] || 0) * 60 + +(m[4] || 0));
    return null;
  };
  const bkk = (unix) => new Date((unix + 7 * 3600) * 1000).toISOString().slice(0, 19).replace("T", " ");
  for (const f of document.querySelectorAll(".shift-form")) {
    const input = f.querySelector(".shift-in");
    const out = f.querySelector(".preview");
    const first = +f.dataset.first;
    const last = +f.dataset.last;
    const show = () => {
      const s = parseShift(input.value);
      if (s === null) { out.textContent = "รูปแบบไม่ถูกต้อง (invalid)"; return; }
      out.textContent = first ? `→ ${bkk(first + s)} … ${bkk(last + s)}` : "";
    };
    input.addEventListener("input", show);
    show();
    f.addEventListener("submit", (e) => {
      if (parseShift(input.value) === null) { e.preventDefault(); input.focus(); return; }
      ADM.busy(f.querySelector("button"), true);
    });
  }

  // Dashboard: face worker health without blocking the page.
  const dot = document.getElementById("worker-dot");
  if (dot) {
    const label = document.getElementById("worker-state");
    const names = { ok: "พร้อม (ready)", busy: "กำลังทำงาน (busy)", down: "ไม่ทำงาน (down)" };
    OCP.json("/admin/api/health").then((h) => {
      dot.dataset.state = h.worker;
      label.textContent = names[h.worker] || h.worker;
      document.getElementById("queue-n").textContent = h.queue;
    }).catch(() => { dot.dataset.state = "down"; label.textContent = "ตรวจไม่ได้ (unknown)"; });
  }
})();

// Show / hide password (login and change-password pages).
document.addEventListener("click", (e) => {
  const b = e.target.closest(".pw-toggle");
  if (!b) return;
  const input = b.parentElement.querySelector("input");
  const show = input.type === "password";
  input.type = show ? "text" : "password";
  b.setAttribute("aria-pressed", String(show));
  b.setAttribute("aria-label", show ? "ซ่อนรหัสผ่าน (hide password)" : "แสดงรหัสผ่าน (show password)");
  input.focus();
});

// Show / hide password (login and change-password pages).
document.addEventListener("click", (e) => {
  const b = e.target.closest(".pw-toggle");
  if (!b) return;
  const input = b.parentElement.querySelector("input");
  const show = input.type === "password";
  input.type = show ? "text" : "password";
  b.setAttribute("aria-pressed", String(show));
  b.setAttribute("aria-label", show ? "ซ่อนรหัสผ่าน (hide password)" : "แสดงรหัสผ่าน (show password)");
  input.focus();
});
