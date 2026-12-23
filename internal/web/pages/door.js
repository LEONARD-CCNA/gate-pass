"use strict";
const $ = (id) => document.getElementById(id);
const form = $("scan"), box = $("code"), gate = $("gate"), verdict = $("verdict");
gate.value = localStorage.getItem("gate") || "Main";
gate.addEventListener("change", () => localStorage.setItem("gate", gate.value));

function show(kind, title, detail) {
  verdict.className = kind;
  verdict.querySelector("h2").textContent = title;
  verdict.querySelector("p").textContent = detail;
}

let busy = false;
async function check(code) {
  if (busy) return;
  busy = true;
  try {
    const res = await fetch(form.action, { method: "POST", body: new URLSearchParams({ code, gate: gate.value }) });
    if (res.status === 401) { location.href = "/login"; return; }
    if (!res.ok) throw new Error(res.status);
    const v = await res.json();
    show(v.result, v.title, v.detail);
    $("in").textContent = v.checked_in;
    $("issued").textContent = v.issued;
    if (navigator.vibrate) navigator.vibrate(v.result === "welcome" ? 80 : [120, 80, 120]);
  } catch {
    show("problem", "No connection", "The ticket was not checked. Scan it again.");
  } finally {
    busy = false;
  }
}

form.addEventListener("submit", async (e) => {
  e.preventDefault();
  const code = box.value;
  box.value = "";
  await check(code);
  box.focus();
});

// Browsers that can read QR codes themselves (Chrome on Android, for one) get a camera button.
async function setUpCamera() {
  if (!("BarcodeDetector" in window) || !navigator.mediaDevices) return;
  const kinds = await BarcodeDetector.getSupportedFormats();
  if (!kinds.includes("qr_code")) return;
  $("start").hidden = false;
  $("start").addEventListener("click", async () => {
    const video = $("camera");
    try {
      video.srcObject = await navigator.mediaDevices.getUserMedia({ video: { facingMode: "environment" } });
    } catch {
      show("problem", "No camera", "Allow the camera for this site, or type the code.");
      return;
    }
    video.hidden = false;
    $("start").hidden = true;
    await video.play();
    const reader = new BarcodeDetector({ formats: ["qr_code"] });
    let last = "", clearAt = 0;
    const look = async () => {
      const found = await reader.detect(video).catch(() => []);
      const now = Date.now();
      if (found.length) {
        // The same ticket held in view is checked once, until it has been away for two seconds.
        const code = found[0].rawValue;
        if (code !== last && !busy) { last = code; await check(code); }
        clearAt = now + 2000;
      } else if (now > clearAt) {
        last = "";
      }
      setTimeout(look, 150);
    };
    look();
  });
}
setUpCamera();
