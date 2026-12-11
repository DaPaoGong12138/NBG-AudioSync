"use strict";

let state = null;
let polling = null;
let interacting = false;
let interactTimer = null;
let pairEndpointsSignature = "";
let outputSignature = "";
let quitting = false;
const volumeTimers = {};

const $ = (sel) => document.querySelector(sel);
const devicesEl = $("#devices");
const bannerEl = $("#banner");
const engineEl = $("#engineStatus");
const memEl = $("#memStatus");
const scanEl = $("#scanStatus");
const outputSelect = $("#outputSelect");

function esc(v) {
  return String(v ?? "").replace(/[&<>"']/g, (c) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  }[c]));
}

function fmtBytes(n) {
  if (!n) return "0 MB";
  const mb = n / (1024 * 1024);
  return mb >= 1024 ? (mb / 1024).toFixed(1) + " GB" : mb.toFixed(1) + " MB";
}

function fmtTime(iso) {
  if (!iso) return "";
  const d = new Date(iso);
  if (isNaN(d.getTime())) return "";
  return d.toLocaleTimeString("zh-CN", { hour12: false });
}

async function api(path, opts = {}) {
  const res = await fetch(path, {
    ...opts,
    headers: { "Content-Type": "application/json", ...(opts.headers || {}) },
  });
  let data = {};
  try { data = await res.json(); } catch (e) { /* ignore */ }
  if (!res.ok) {
    const msg = data?.error?.message || `请求失败 (${res.status})`;
    throw new Error(msg);
  }
  return data;
}

function markInteract() {
  interacting = true;
  clearTimeout(interactTimer);
  // While a slider is held, polling must not replace the DOM under the cursor.
  interactTimer = setTimeout(() => {
    interacting = false;
    render();
  }, 10000);
}

function releaseInteractSoon(delay = 600) {
  clearTimeout(interactTimer);
  interactTimer = setTimeout(() => {
    interacting = false;
    render();
  }, delay);
}

function showBanner(text, kind = "warn") {
  if (!text) {
    bannerEl.classList.add("hidden");
    bannerEl.textContent = "";
    return;
  }
  bannerEl.classList.remove("hidden");
  bannerEl.textContent = text;
  bannerEl.dataset.kind = kind;
}

function setEngine(ok, text) {
  engineEl.className = "pill " + (ok ? "ok" : "bad");
  engineEl.textContent = text;
}

function statusChip(d) {
  if (d.status === "offline") return ["离线", "bad"];
  if (d.status === "unpaired") return ["未配对", "warn"];
  if (d.status === "pairing_available") return ["可配对", "warn"];
  if (d.status !== "online") return [d.status, "warn"];
  if (!d.supported) return ["系统不支持", "bad"];
  switch (d.syncState) {
    case "running": return ["同步中", "ok"];
    case "degraded": return ["部分异常", "warn"];
    case "error": return ["同步异常", "bad"];
    case "starting": return ["启动中", "warn"];
    default: return [d.desiredSync ? "准备中" : "在线", "ok"];
  }
}

function laneLabel(kind) {
  switch (kind) {
    case "playback": return "通话/回放";
    case "voice-call-downlink": return "通话";
    case "output": return "媒体/系统";
    default: return kind;
  }
}

function laneStateText(s) {
  switch (s) {
    case "running": return "运行中";
    case "starting": return "启动中";
    case "exited": return "已退出";
    case "failed": return "失败";
    case "stopped": return "已停止";
    default: return s;
  }
}

function render() {
  if (!state) return;

  const tools = state.tools || {};
  const audio = state.audio || {};
  const audioOk = !!audio.available;
  const adbOk = !!tools.adb?.ok;
  const scrOk = !!tools.scrcpy?.ok;
  setEngine(adbOk && scrOk, adbOk && scrOk ? "后台运行中" : "组件异常");
  const srv = state.server || {};
  memEl.textContent = `守护进程 ${fmtBytes(srv.memoryBytes)} · 同步进程 ${fmtBytes(srv.childrenMemoryBytes)} · 同步 ${state.syncing || 0} 台 · 设备 ${state.devices?.length || 0}`;
  scanEl.textContent = state.discovery?.lastScan ? `上次扫描 ${fmtTime(state.discovery.lastScan)}` : "";

  if (!audioOk) {
    showBanner("音频输出/音量组件未安装（Python venv 或 helper 缺失）。音频仍走系统默认设备，路由和音量不可用。");
  } else if (!adbOk || !scrOk) {
    showBanner("adb 或 scrcpy 组件异常，请检查日志。");
  } else {
    showBanner("");
  }

  renderOutputSelect(audio);
  renderDevices();

  if (!$("#pairModal").classList.contains("hidden")) {
    renderPairEndpoints();
  }
  if (!$("#logsPanel").classList.contains("hidden")) {
    // keep logs manual-refresh only
  }
}

function renderOutputSelect(audio) {
  if (!audio) return;
  if (document.activeElement === outputSelect) return;
  const devices = audio.devices || [];
  const sig = JSON.stringify([audio.selectedId, devices.map((d) => [d.id, d.name, d.isDefault])]);
  if (sig === outputSignature) return;
  outputSignature = sig;
  const selected = audio.selectedId || "";
  outputSelect.innerHTML = "";
  const optDefault = document.createElement("option");
  optDefault.value = "";
  optDefault.textContent = "跟随系统默认";
  outputSelect.appendChild(optDefault);
  for (const d of devices) {
    const opt = document.createElement("option");
    opt.value = d.id;
    opt.textContent = d.name + (d.isDefault ? "（默认）" : "");
    outputSelect.appendChild(opt);
  }
  outputSelect.value = selected;
  outputSelect.disabled = !audio.available;
  outputSelect.title = audio.available ? "" : (audio.error || "音频组件不可用");
}

function renderDevices() {
  if (interacting) return;
  const list = state.devices || [];
  if (!list.length) {
    devicesEl.innerHTML = `<div class="empty">正在扫描同一局域网内开启无线调试的设备…<br><span class="muted">请确认设备已打开「开发者选项 → 无线调试」</span></div>`;
    return;
  }
  const audioOk = !!state.audio?.available;
  devicesEl.innerHTML = list.map((d) => {
    const [chipText, chipKind] = statusChip(d);
    const busy = d.syncState === "starting";
    const running = d.desiredSync;
    const canSync = d.status === "online" && d.supported;
    const canAdjust = audioOk && d.desiredSync;
    const volTitle = canAdjust ? "只调整该设备同步声音的音量" : "开始同步后可调节";
    const lanes = (d.lanes || []).map((l) => `
      <div class="lane">
        <span><b>${esc(laneLabel(l.kind))}</b> ${esc(laneStateText(l.state))}${l.pid ? ` · PID ${l.pid}` : ""}</span>
        <span class="${l.state === "running" ? "state-running" : (l.state === "failed" || l.state === "exited") ? "state-failed" : ""}">
          ${l.lastError ? esc(l.lastError) : ""}
        </span>
      </div>`).join("");
    const pairEp = (d.pairingEndpoints || []);
    const chips = [
      `<span class="chip ${chipKind}">${esc(chipText)}</span>`,
      d.status === "online" ? `<span class="chip ok">已配对</span>` : "",
      d.androidVersion ? `<span class="chip">Android ${esc(d.androidVersion)}</span>` : "",
      d.sdk ? `<span class="chip">SDK ${d.sdk}</span>` : "",
      pairEp.length ? `<span class="chip warn">配对服务可用</span>` : "",
      !d.supported && d.status === "online" ? `<span class="chip bad">需要 Android 11+</span>` : "",
    ].filter(Boolean).join("");

    const warnings = (d.warnings || []).map((w) => `<div class="warn-text">${esc(w)}</div>`).join("");

    let actionBtn = "";
    if (canSync) {
      actionBtn = `<button class="btn ${running ? "danger" : "primary"}" data-action="sync" data-id="${esc(d.id)}" data-enabled="${running ? "0" : "1"}" ${busy ? "disabled" : ""}>${running ? "停止同步" : "开始同步"}</button>`;
    } else if (d.status === "unpaired" || d.status === "pairing_available") {
      actionBtn = `<button class="btn primary" data-action="pair">去配对</button>`;
    } else if (d.status === "offline" && d.paired) {
      actionBtn = `<button class="btn" data-action="connect" data-id="${esc(d.id)}">重连</button>`;
    }

    return `
      <article class="card ${running ? "running" : ""}">
        <div class="card-head">
          <div class="card-title">
            <b>${esc(d.label || d.model || "Android 设备")}</b>
            <span class="card-meta" title="${esc(d.serial || "")}">${esc(d.ip || "")}${d.model ? ` · ${esc(d.model)}` : ""}</span>
          </div>
          <div class="row">
            <button class="icon-btn" data-action="rename" data-id="${esc(d.id)}" title="修改设备名称">改名</button>
            ${actionBtn}
          </div>
        </div>
        <div class="chips">${chips}</div>
        ${warnings}
        <div class="row between">
          <div class="scope">
            <span>音频范围</span>
            <select disabled title="单应用采集需要额外的 Android MediaProjection 助手，且 YY 通话音频仍无法被抓取">
              <option>全部声音（推荐）</option>
              <option>单应用（暂不支持）</option>
            </select>
          </div>
          <div class="volume">
            <button class="icon-btn" data-action="mute" data-id="${esc(d.id)}" title="${canAdjust ? "静音同步声音" : volTitle}" ${canAdjust ? "" : "disabled"}>${d.muted ? "🔇" : "🔊"}</button>
            <input type="range" min="0" max="100" step="1" value="${Number(d.volume ?? 100)}"
              data-vol="${esc(d.id)}" ${canAdjust ? "" : "disabled"} title="${volTitle}">
            <span class="num" data-volnum="${esc(d.id)}">${Number(d.volume ?? 100)}%</span>
          </div>
        </div>
        ${pairEp.length ? `<div class="card-meta">配对服务：${pairEp.map((e) => esc(e)).join(" / ")}</div>` : ""}
        ${lanes ? `<div class="lanes">${lanes}</div>` : ""}
      </article>`;
  }).join("");
}

function renderPairEndpoints() {
  const list = state?.pairing || [];
  const sig = JSON.stringify(list);
  if (sig === pairEndpointsSignature) return;
  pairEndpointsSignature = sig;
  const box = $("#pairEndpoints");
  if (!list.length) {
    box.innerHTML = `<div class="pair-ep" style="color:var(--muted)">等待配对服务…请在设备上打开「无线调试 → 使用配对码配对设备」并保持弹窗。</div>`;
    $("#pairSubmit").disabled = true;
    return;
  }
  const prev = document.querySelector('input[name="pairEp"]:checked')?.value;
  box.innerHTML = list.map((p) => `
    <label class="pair-ep">
      <input type="radio" name="pairEp" value="${esc(p.endpoint)}" ${(prev ? prev === p.endpoint : false) ? "checked" : ""}>
      <span>${esc(p.ip || p.endpoint)} · <code>${esc(p.endpoint)}</code></span>
    </label>`).join("");
  const first = box.querySelector('input[name="pairEp"]');
  if (first && !box.querySelector('input[name="pairEp"]:checked')) first.checked = true;
  $("#pairSubmit").disabled = false;
}

function openPairModal() {
  $("#pairModal").classList.remove("hidden");
  $("#pairMsg").textContent = "";
  $("#pairMsg").className = "pair-msg";
  $("#pairCode").value = "";
  pairEndpointsSignature = "";
  renderPairEndpoints();
  setTimeout(() => $("#pairCode").focus(), 50);
}

function closePairModal() {
  $("#pairModal").classList.add("hidden");
  $("#pairCode").value = "";
  $("#pairLabel").value = "";
  $("#pairMsg").textContent = "";
}

async function submitPair() {
  const ep = document.querySelector('input[name="pairEp"]:checked')?.value;
  const code = $("#pairCode").value.trim();
  const label = $("#pairLabel").value.trim();
  const msg = $("#pairMsg");
  if (!ep) {
    msg.textContent = "请先在设备上打开配对弹窗";
    msg.className = "pair-msg bad";
    return;
  }
  if (!/^\d{6}$/.test(code)) {
    msg.textContent = "请输入设备上显示的 6 位配对码";
    msg.className = "pair-msg bad";
    return;
  }
  $("#pairSubmit").disabled = true;
  msg.textContent = "配对中…";
  msg.className = "pair-msg";
  try {
    await api("/api/pair", {
      method: "POST",
      body: JSON.stringify({ endpoint: ep, code, label }),
    });
    msg.textContent = "配对成功，正在连接并刷新设备…";
    msg.className = "pair-msg ok";
    setTimeout(() => {
      closePairModal();
      refresh();
    }, 1200);
  } catch (e) {
    msg.textContent = e.message;
    msg.className = "pair-msg bad";
    $("#pairSubmit").disabled = false;
  }
}

async function toggleSync(id, enabled) {
  try {
    await api(`/api/devices/${encodeURIComponent(id)}/sync`, {
      method: "POST",
      body: JSON.stringify({ enabled }),
    });
    setTimeout(refresh, 300);
  } catch (e) {
    alert(e.message);
  }
}

async function reconnect(id) {
  try {
    await api(`/api/devices/${encodeURIComponent(id)}/connect`, {
      method: "POST",
      body: JSON.stringify({}),
    });
    setTimeout(refresh, 500);
  } catch (e) {
    alert(e.message);
  }
}

async function patchDevice(id, patch) {
  try {
    await api(`/api/devices/${encodeURIComponent(id)}`, {
      method: "PATCH",
      body: JSON.stringify(patch),
    });
    setTimeout(refresh, 200);
  } catch (e) {
    alert(e.message);
  }
}

async function setVolume(id, value) {
  try {
    const res = await api(`/api/devices/${encodeURIComponent(id)}`, {
      method: "PATCH",
      body: JSON.stringify({ volume: Number(value) }),
    });
    if (res.warning) showBanner("音量调节失败：" + res.warning);
  } catch (e) {
    showBanner("音量调节失败：" + e.message);
  }
}

function queueVolume(id, value) {
  const d = (state?.devices || []).find((x) => x.id === id);
  if (d) d.volume = Number(value);
  markInteract();
  clearTimeout(volumeTimers[id]);
  volumeTimers[id] = setTimeout(() => setVolume(id, value), 180);
}

async function toggleMute(id) {
  const d = (state?.devices || []).find((x) => x.id === id);
  if (!d) return;
  await patchDevice(id, { muted: !d.muted });
}

async function renameDevice(id) {
  const d = (state?.devices || []).find((x) => x.id === id);
  if (!d) return;
  const current = d.label || d.model || "Android 设备";
  const name = prompt("修改设备名称（留空则恢复默认型号）", current);
  if (name === null) return;
  await patchDevice(id, { label: name.trim() });
}

async function changeOutput(value) {
  try {
    const res = await api("/api/audio", {
      method: "PATCH",
      body: JSON.stringify({ outputDeviceId: value }),
    });
    if (res.warning) {
      showBanner("输出路由失败：" + res.warning);
    } else {
      showBanner("");
    }
    setTimeout(refresh, 300);
  } catch (e) {
    alert(e.message);
  }
}

async function refresh() {
  if (quitting) return;
  try {
    state = await api("/api/state");
    render();
  } catch (e) {
    setEngine(false, "后台服务未响应");
    showBanner("后台服务未运行。请从桌面快捷方式「音频同步控制台」重新打开。");
  }
}

async function refreshLogs() {
  try {
    const data = await api("/api/logs");
    const logs = data.logs || [];
    $("#logsBody").textContent = logs.map((l) => `[${l.time}] ${l.level.toUpperCase()}  ${l.msg}`).join("\n");
  } catch (e) {
    $("#logsBody").textContent = e.message;
  }
}

function openLogs() {
  $("#logsPanel").classList.remove("hidden");
  refreshLogs();
}

function closeLogs() {
  $("#logsPanel").classList.add("hidden");
}

async function quitApp() {
  if (!confirm("退出后所有设备的音频同步都会停止。确定退出？")) return;
  quitting = true;
  try { await api("/api/quit", { method: "POST", body: "{}" }); } catch (e) { /* ignore */ }
  setEngine(false, "已退出");
  showBanner("AudioLink 已退出。可以关闭此页面；双击桌面「音频同步控制台」可重新启动。");
  if (polling) clearInterval(polling);
}

function startPolling() {
  refresh();
  polling = setInterval(() => {
    if (!document.hidden) refresh();
  }, 2000);
}

document.addEventListener("visibilitychange", () => {
  if (!document.hidden) refresh();
});

devicesEl.addEventListener("click", (e) => {
  const btn = e.target.closest("[data-action]");
  if (!btn) return;
  const action = btn.dataset.action;
  const id = btn.dataset.id;
  if (action === "sync") toggleSync(id, btn.dataset.enabled === "1");
  if (action === "connect") reconnect(id);
  if (action === "mute") toggleMute(id);
  if (action === "rename") renameDevice(id);
  if (action === "pair") openPairModal();
});

devicesEl.addEventListener("pointerdown", (e) => {
  if (e.target.matches("input[type=range]")) markInteract();
});
devicesEl.addEventListener("focusin", (e) => {
  if (e.target.matches("input[type=range]")) markInteract();
});
devicesEl.addEventListener("input", (e) => {
  const el = e.target;
  if (!el.matches("input[type=range]")) return;
  const id = el.dataset.vol;
  const num = devicesEl.querySelector(`[data-volnum="${CSS.escape(id)}"]`);
  if (num) num.textContent = el.value + "%";
  queueVolume(id, el.value);
});
devicesEl.addEventListener("change", (e) => {
  const el = e.target;
  if (!el.matches("input[type=range]")) return;
  const id = el.dataset.vol;
  clearTimeout(volumeTimers[id]);
  setVolume(id, el.value);
  releaseInteractSoon(700);
});

document.addEventListener("pointerup", () => {
  if (interacting) releaseInteractSoon(700);
});
document.addEventListener("pointercancel", () => {
  if (interacting) releaseInteractSoon(700);
});

outputSelect.addEventListener("focus", markInteract);
outputSelect.addEventListener("blur", () => {
  if (interacting) releaseInteractSoon(300);
});
outputSelect.addEventListener("change", () => {
  interacting = false;
  changeOutput(outputSelect.value);
});

$("#refreshBtn").addEventListener("click", async () => {
  try { await api("/api/discovery/refresh", { method: "POST", body: "{}" }); } catch (e) { /* ignore */ }
  setTimeout(refresh, 300);
});
$("#pairBtn").addEventListener("click", openPairModal);
$("#pairCancel").addEventListener("click", closePairModal);
$("#pairSubmit").addEventListener("click", submitPair);
$("#pairCode").addEventListener("keydown", (e) => {
  if (e.key === "Enter") submitPair();
});
$("#logsBtn").addEventListener("click", openLogs);
$("#logsClose").addEventListener("click", closeLogs);
$("#logsRefresh").addEventListener("click", refreshLogs);
$("#quitBtn").addEventListener("click", quitApp);
$("#pairModal").addEventListener("click", (e) => {
  if (e.target.id === "pairModal") closePairModal();
});
$("#logsPanel").addEventListener("click", (e) => {
  if (e.target.id === "logsPanel") closeLogs();
});

startPolling();
