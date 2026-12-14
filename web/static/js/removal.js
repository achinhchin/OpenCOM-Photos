// Part 6: removal request sheet.
// Contract for other parts: window.OCPRemoval.open(ids) opens the sheet for
// those photo IDs (deduplicated, max 50). After a request is stored the
// document gets a "ocp:removal-sent" CustomEvent, detail {id, photos}, so a
// page can clear its selection. Needs app.js (window.OCP) loaded first.
// Built with OCP.el / textContent only (no innerHTML); styles live in
// removal.css, which this file links once by itself.
"use strict";
(() => {
  const CSS = "/static/css/removal.css?v=" + (document.documentElement.dataset.v || "");
  const MAX = 50;
  const MAX_REASON = 500;
  const MAX_CONTACT = 200;
  const LEAVE_MS = 140;

  if (!document.querySelector(`link[rel="stylesheet"][href="${CSS}"]`)) {
    document.head.append(OCP.el("link", { rel: "stylesheet", href: CSS }));
  }

  const el = (...a) => OCP.el(...a);
  let ui = null; // built once, on first open
  let ids = [];
  let sending = false;
  let leaveTimer = 0;
  let session = 0; // bumped by open(); a late response from an older session is ignored

  function build() {
    const title = el("h2", { id: "rm-title", class: "rm-title", text: "Request photo removal" });
    const x = el("button", { type: "button", class: "rm-close", "aria-label": "Close", onclick: () => leave() }, [
      el("span", { "aria-hidden": "true", text: "✕" }),
    ]);
    const count = el("p", { class: "rm-count", "aria-live": "polite" });
    const list = el("ul", { class: "rm-thumbs", "aria-label": "Selected photos" });

    const reason = el("textarea", {
      id: "rm-reason", name: "reason", rows: "3", maxlength: String(MAX_REASON),
      placeholder: "For example: I don't want this photo published",
    });
    const reasonCount = el("span", { class: "rm-counter num", "aria-hidden": "true", text: `0/${MAX_REASON}` });
    reason.addEventListener("input", () => (reasonCount.textContent = `${[...reason.value].length}/${MAX_REASON}`));
    const contact = el("input", {
      id: "rm-contact", name: "contact", type: "text", maxlength: String(MAX_CONTACT),
      autocomplete: "off", "aria-describedby": "rm-contact-hint",
    });
    const err = el("p", { class: "rm-error", role: "alert", hidden: true });
    const send = el("button", { type: "submit", class: "btn btn-main rm-send" }, [
      el("span", { class: "rm-spin", "aria-hidden": "true" }),
      el("span", { class: "rm-send-label", text: "Send request" }),
    ]);
    const form = el("form", { class: "rm-form", novalidate: true }, [
      el("div", { class: "rm-field" }, [
        el("label", { for: "rm-reason" }, [el("span", { text: "Reason " }), el("span", { class: "rm-opt", text: "(optional)" }), reasonCount]),
        reason,
      ]),
      el("div", { class: "rm-field" }, [
        el("label", { for: "rm-contact", text: "Contact" }),
        contact,
        el("p", { id: "rm-contact-hint", class: "rm-hint", text: "Email, IG or LINE (optional). Used only to reply, and deleted once handled." }),
      ]),
      err,
      el("div", { class: "rm-actions" }, [send]),
    ]);
    form.addEventListener("submit", (e) => {
      e.preventDefault();
      submit();
    });

    const done = el("div", { class: "rm-done", hidden: true, tabindex: "-1" }, [
      el("span", { class: "rm-done-mark", "aria-hidden": "true", text: "✓" }),
      el("p", { class: "rm-done-title", text: "Request sent. Thank you." }),
      el("p", { class: "rm-hint", text: "The organisers will review it and remove the photos as soon as possible." }),
      el("button", { type: "button", class: "btn", text: "Close", onclick: () => leave() }),
    ]);

    const body = el("div", { class: "rm-body" }, [
      el("p", { class: "rm-note", text: "An admin reviews each request" }),
      count, list, form, done,
    ]);
    // Focus lands on the sheet itself, not the close button (no stray focus ring,
    // no keyboard popping up on phones); Tab then walks the controls.
    const inner = el("div", { class: "rm-in", "data-lenis-prevent": true, tabindex: "-1", autofocus: true }, [
      el("header", { class: "rm-head" }, [title, x]),
      body,
    ]);
    const dlg = el("dialog", { class: "rm-sheet", "aria-labelledby": "rm-title" }, [inner]);

    // Tap outside = cancel. The inner wrapper fills the dialog, so a click
    // whose target is the dialog itself landed on the backdrop. A press that
    // starts inside (e.g. selecting text) and ends outside does not count.
    let downOutside = false;
    dlg.addEventListener("pointerdown", (e) => (downOutside = e.target === dlg));
    dlg.addEventListener("click", (e) => {
      if (downOutside && e.target === dlg) leave();
      downOutside = false;
    });
    dlg.addEventListener("cancel", (e) => {
      e.preventDefault(); // Escape: blur out first
      leave();
    });
    dlg.addEventListener("close", () => {
      clearTimeout(leaveTimer);
      delete dlg.dataset.leaving;
    });
    document.body.append(dlg);
    return { dlg, count, list, form, reason, reasonCount, contact, err, send, done };
  }

  function thumb(id, i) {
    const img = el("img", { src: OCP.thumb(id, 400), alt: "", loading: "lazy", decoding: "async", width: "400", height: "400" });
    img.addEventListener("error", () => img.classList.add("rm-broken"), { once: true });
    const li = el("li", { class: "rm-thumb" }, [
      img,
      el("button", {
        type: "button", class: "rm-drop", "aria-label": "Remove from request",
        onclick: () => drop(id, li),
      }, [el("span", { "aria-hidden": "true", text: "✕" })]),
    ]);
    li.style.animationDelay = `${Math.min(i * 30, 120)}ms`;
    return li;
  }

  function drop(id, li) {
    if (sending) return;
    ids = ids.filter((v) => v !== id);
    li.classList.add("rm-leaving");
    setTimeout(() => li.remove(), LEAVE_MS);
    if (ids.length) {
      // keep focus inside the list after the button disappears
      const next = li.nextElementSibling || li.previousElementSibling;
      next?.querySelector("button")?.focus();
    } else {
      ui.reason.focus();
    }
    sync();
  }

  function sync() {
    ui.count.textContent = ids.length ? `${ids.length} photo${ids.length === 1 ? "" : "s"} to remove` : "No photos selected";
    ui.send.disabled = sending || ids.length === 0;
  }

  function setError(msg) {
    ui.err.hidden = !msg;
    ui.err.textContent = msg || "";
  }

  function reset() {
    sending = false;
    ui.form.reset();
    ui.reasonCount.textContent = `0/${MAX_REASON}`;
    ui.form.hidden = false;
    ui.done.hidden = true;
    ui.list.hidden = false;
    ui.count.hidden = false;
    ui.send.classList.remove("is-busy");
    ui.send.removeAttribute("aria-busy");
    setError("");
  }

  async function submit() {
    if (sending || !ids.length) return;
    sending = true;
    setError("");
    ui.send.classList.add("is-busy");
    ui.send.setAttribute("aria-busy", "true");
    sync();
    const photos = ids.slice();
    const mine = session;
    let status = 0;
    let data = null;
    try {
      const r = await fetch("/api/removal", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ photos, reason: ui.reason.value.trim(), contact: ui.contact.value.trim() }),
      });
      status = r.status;
      data = await r.json().catch(() => null);
    } catch {
      status = 0;
    }
    if (mine !== session) return; // the sheet was reopened for other photos
    sending = false;
    ui.send.classList.remove("is-busy");
    ui.send.removeAttribute("aria-busy");
    sync();
    if (status === 201 && data?.ok) {
      ui.form.hidden = true;
      ui.list.hidden = true;
      ui.count.hidden = true;
      ui.done.hidden = false;
      ui.done.focus();
      ids = [];
      document.dispatchEvent(new CustomEvent("ocp:removal-sent", { detail: { id: data.id, photos } }));
      return;
    }
    if (status === 429) setError("Too many requests. Please try again later.");
    else if (data?.error === "bad_photos") setError("Some photos no longer exist. Remove them and send again.");
    else setError("Couldn't send. Please try again.");
  }

  // Blur out (CSS, 140ms ease-in), then close() so Safari shows it too.
  function leave() {
    const d = ui?.dlg;
    if (!d?.open || d.dataset.leaving) return;
    d.dataset.leaving = "1";
    leaveTimer = setTimeout(() => {
      d.close();
      delete d.dataset.leaving;
    }, LEAVE_MS);
  }

  function open(list) {
    const want = [];
    for (const v of Array.isArray(list) ? list : [list]) {
      const id = String(v ?? "");
      if (/^[a-z2-7]{16}$/.test(id) && !want.includes(id)) want.push(id);
      if (want.length === MAX) break;
    }
    if (!want.length) return;
    ui ||= build();
    const d = ui.dlg;
    if (d.open && sending) return; // don't swap photos under a request in flight
    session++;
    if (d.dataset.leaving) { // reopened while closing
      clearTimeout(leaveTimer);
      delete d.dataset.leaving;
    }
    reset();
    ids = want;
    ui.list.replaceChildren(...ids.map(thumb));
    sync();
    if (!d.open) d.showModal();
    ui.dlg.querySelector(".rm-in").scrollTop = 0;
  }

  window.OCPRemoval = { open };
})();
