// Admin upload (Part 7): one file per request, in order, with a progress row each.
"use strict";
(() => {
  const input = document.getElementById("files");
  const drop = document.getElementById("drop");
  const list = document.getElementById("up-list");
  const summary = document.getElementById("up-summary");
  const count = document.getElementById("up-count");
  const queue = [];
  const tally = { new: 0, dup: 0, error: 0 };
  let running = false;

  const states = { wait: "รอ (waiting)", up: "กำลังอัปโหลด (uploading)", proc: "กำลังประมวลผล (processing)", new: "ใหม่ (new)", dup: "ซ้ำ มีอยู่แล้ว (duplicate)" };

  const setState = (row, state, text) => {
    row.el.dataset.state = state;
    row.state.textContent = text || states[state];
  };

  const add = (files) => {
    for (const f of files) {
      const state = OCP.el("span", { class: "up-state" });
      const bar = OCP.el("progress", { max: "100", value: "0" });
      const el = OCP.el("li", { class: "up-row appear" }, [OCP.el("span", { class: "up-name", text: f.name }), state, bar]);
      const row = { file: f, el, state, bar };
      setState(row, "wait");
      list.append(el);
      if (!/\.jpe?g$/i.test(f.name) && f.type !== "image/jpeg") {
        setState(row, "error", "ไม่ใช่ไฟล์ JPEG (not a JPEG)");
        bar.remove();
        tally.error++;
        continue;
      }
      queue.push(row);
    }
    summary.hidden = false;
    render();
    run();
  };

  const render = () => {
    const left = queue.length + (running ? 1 : 0);
    count.textContent = `ใหม่ ${tally.new} · ซ้ำ ${tally.dup} · ผิดพลาด ${tally.error}` + (left ? ` · เหลือ ${left}` : " · เสร็จแล้ว (done)");
  };

  const send = (row) => new Promise((resolve) => {
    const x = new XMLHttpRequest();
    x.open("POST", "/admin/api/upload?name=" + encodeURIComponent(row.file.name));
    x.setRequestHeader("Content-Type", "image/jpeg");
    x.responseType = "json";
    x.upload.onprogress = (e) => {
      if (!e.lengthComputable) return;
      row.bar.value = (e.loaded / e.total) * 100;
      if (e.loaded === e.total) setState(row, "proc");
    };
    x.onload = () => resolve({ status: x.status, body: x.response });
    x.onerror = () => resolve({ status: 0, body: null });
    setState(row, "up");
    x.send(row.file);
  });

  const run = async () => {
    if (running) return;
    running = true;
    while (queue.length) {
      const row = queue.shift();
      render();
      const { status, body } = await send(row);
      row.bar.remove();
      if (status === 200 && body) {
        const st = body.dup ? "dup" : "new";
        tally[st]++;
        setState(row, st);
      } else {
        tally.error++;
        let msg = (body && body.message) || (status === 0 ? "เครือข่ายขัดข้อง (network error)" : `ผิดพลาด (error ${status})`);
        if (status === 401) msg = "หมดเวลาเข้าสู่ระบบ กรุณาเข้าสู่ระบบใหม่ (session expired)";
        setState(row, "error", msg);
      }
    }
    running = false;
    render();
  };

  input.addEventListener("change", () => { add([...input.files]); input.value = ""; });
  for (const ev of ["dragenter", "dragover"]) {
    drop.addEventListener(ev, (e) => { e.preventDefault(); drop.classList.add("over"); });
  }
  for (const ev of ["dragleave", "drop"]) drop.addEventListener(ev, () => drop.classList.remove("over"));
  drop.addEventListener("drop", (e) => { e.preventDefault(); add([...e.dataTransfer.files]); });
  // Dropping a file anywhere else must not navigate away from the page.
  window.addEventListener("dragover", (e) => e.preventDefault());
  window.addEventListener("drop", (e) => e.preventDefault());
  window.addEventListener("beforeunload", (e) => { if (running) e.preventDefault(); });
})();
