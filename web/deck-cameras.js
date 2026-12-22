"use strict";
const $ = id => document.getElementById(id);
const video = $("video"), grid = $("grid"), timeline = $("activity");
const cameras = [];
let selected = 0, target = null, paused = false, socket, mediaURL, request, pending, generation = 0;
let clipStart = null, clipEnd = null;
let zoom = 1, panX = 0, panY = 0, master = 0, gridRequest;
const speed = $("speed"), rates = [.5, 1, 1.5, 2];
let playbackRate = 1;
function framing() {
  const viewport = $("viewport");
  const limitX = viewport.clientWidth * (zoom - 1) / 2;
  const limitY = viewport.clientHeight * (zoom - 1) / 2;
  panX = Math.max(-limitX, Math.min(limitX, panX));
  panY = Math.max(-limitY, Math.min(limitY, panY));
  viewport.style.setProperty("--zoom", zoom);
  viewport.style.setProperty("--pan-x", panX + "px");
  viewport.style.setProperty("--pan-y", panY + "px");
}
function zoomBy(delta) {
  zoom = Math.max(1, Math.min(4, zoom + delta));
  if (zoom === 1) { panX = 0; panY = 0; }
  framing();
}
$("zoom-in").onclick = () => zoomBy(.25);
$("zoom-out").onclick = () => zoomBy(-.25);
let drag, panMode = false, lastPointer;
const view = $("viewport");
function setPanMode(enabled) {
  panMode = enabled;
  lastPointer = null;
  $("pan").setAttribute("aria-pressed", String(enabled));
  $("pan").textContent = "✥";
  if (enabled) {
    if (zoom === 1) zoomBy(.5);
    video.focus();
    status("Pan with the right trackpad. Press B or R3 to stop.");
    try { view.requestPointerLock?.()?.catch?.(() => {}); } catch {}
  } else {
    if (document.pointerLockElement === view) document.exitPointerLock();
    status("");
  }
}
$("pan").onclick = () => setPanMode(!panMode);
document.addEventListener("pointerlockchange", () => {
  if (panMode && document.pointerLockElement !== view) setPanMode(false);
});
document.addEventListener("pointermove", event => {
  if ((!panMode && mode !== 1) || event.pointerType !== "mouse" || drag) return;
  const locked = document.pointerLockElement === view;
  const dx = locked ? event.movementX : lastPointer ? event.clientX - lastPointer.x : 0;
  const dy = locked ? event.movementY : lastPointer ? event.clientY - lastPointer.y : 0;
  lastPointer = {x:event.clientX,y:event.clientY};
  if (!dx && !dy) return;
  report(locked ? "input_pointer_locked" : "input_pointer_motion");
  panX += dx;
  panY += dy;
  framing();
});
view.addEventListener("pointerdown", event => {
  if (panMode || zoom === 1 || event.button !== 0) return;
  drag = {id:event.pointerId, x:event.clientX, y:event.clientY, panX, panY};
  view.setPointerCapture(event.pointerId);
});
view.addEventListener("pointermove", event => {
  if (drag?.id !== event.pointerId) return;
  panX = drag.panX + event.clientX - drag.x;
  panY = drag.panY + event.clientY - drag.y;
  framing();
});
view.addEventListener("lostpointercapture", () => { drag = null; });
speed.onclick = () => {
  playbackRate = rates[(rates.indexOf(playbackRate) + 1) % rates.length];
  speed.textContent = "Speed " + playbackRate + "×";
  speed.setAttribute("aria-label", "Playback speed " + playbackRate + "×");
  video.playbackRate = playbackRate;
};

const preview = $("preview"), prepared = $("prepared-preview");
let hls = null, preparedTarget, previewSerial = 0;
const previewIndexes = new Map();
let scrubbing = false, previewAt = 0, queuedPreview, previewBusy = false;
let imageLoading = false, queuedImage;
const layouts = [["quad","Quad",4],["single","Single",1],["stack","Main + stack",4],["filmstrip","Main + filmstrip",4]];
let gridPaused = false;
let layoutIndex = 0;
try { layoutIndex = Math.max(0, layouts.findIndex(([key]) => key === localStorage.getItem("deck.cameraLayout"))); } catch {}
const historySeconds = 30 * 86400;
const now = () => Math.floor(Date.now() / 1000);
const base = () => "/kiosk/api/essentials/cameras/" + encodeURIComponent(cameras[selected]);
const reported = new Map();
function report(event) {
  const time = Date.now();
  if (time - (reported.get(event) || 0) < 30000) return;
  reported.set(event, time);
  fetch("/kiosk/api/deck-camera-telemetry", {
    method:"POST", headers:{"Content-Type":"application/json"},
    body:JSON.stringify({event}), keepalive:true
  }).catch(() => {});
}
function status(text) { $("status").textContent = text; }
function timestamp() { return scrubbing || clipStart === null ? target : clipStart + Math.floor(video.currentTime); }
function paint() {
  const time = timestamp(), behind = time === null ? 0 : Math.max(1, now() - time);
  $("camera-clock").textContent = new Date().toLocaleTimeString([], {hour:"numeric",minute:"2-digit"});
  $("preview-label").hidden = !scrubbing;
  speed.disabled = time === null || !grid.hidden;
  const isPaused = grid.hidden ? paused : gridPaused;
  $("pause").textContent = isPaused ? "▶" : "Ⅱ";
  $("pause").setAttribute("aria-label", isPaused ? "Play" : "Pause");
  $("position").textContent = ($("player").hidden ? "Grid" : cameras[selected]) + (isPaused ? " · PAUSED" : "") + (time === null
    ? " · LIVE" : " · " + new Date(time * 1000).toLocaleString() + " · " + Math.ceil(behind / 60) + " min behind");
  paintTimeline(time ?? now()-10);
}
function stop() {
  generation++;
  clearTimeout(pending);
  request?.abort(); request = null;
  if (hls) { hls.destroy(); hls = null; }
  if (socket) { socket.onclose = null; socket.close(); socket = null; }
  video.pause();
  video.removeAttribute("src");
  video.load();
  if (mediaURL) URL.revokeObjectURL(mediaURL);
  mediaURL = null; clipStart = null; clipEnd = null;
}
function play() { video.playbackRate = target === null ? 1 : playbackRate; if (!paused) video.play().catch(() => status("Press A to play")); }
function live() {
  stop();
  scrubbing = false; hidePreview();
  target = null;
  status("Connecting to live camera…");
  video.poster = base() + "/snapshot?height=360";
  if (!window.MediaSource) { status("Live video unsupported. Showing a snapshot."); return; }
  const codecs = ["avc1.640029","avc1.64002A","avc1.640033","hvc1.1.6.L153.B0"]
    .filter(codec => MediaSource.isTypeSupported('video/mp4; codecs="' + codec + '"'));
  if (!codecs.length) { status("No supported live codec. Showing a snapshot."); return; }
  const source = new MediaSource();
  mediaURL = URL.createObjectURL(source);
  video.src = mediaURL;
  const ws = socket = new WebSocket((location.protocol === "https:" ? "wss://" : "ws://") + location.host + base() + "/live");
  ws.binaryType = "arraybuffer";
  let buffer, mime;
  const chunks = [];
  const append = () => {
    if (!buffer || buffer.updating || !chunks.length || ws !== socket) return;
    try { buffer.appendBuffer(chunks.shift()); }
    catch { ws.close(); }
  };
  function initialize() {
    if (buffer || !mime || source.readyState !== "open" || ws !== socket) return;
    try {
      buffer = source.addSourceBuffer(mime);
      buffer.addEventListener("updateend", () => {
        if (ws !== socket) return;
        const ranges = buffer.buffered;
        if (ranges.length) {
          const end = ranges.end(ranges.length - 1), start = ranges.start(0);
          if (end - start > 25) {
            if (video.currentTime < end - 12) video.currentTime = end - 4;
            buffer.remove(start, end - 12);
            return;
          }
          if (video.currentTime < start) video.currentTime = start;
        }
        append();
      });
      play(); append();
    } catch { ws.close(); }
  }
  source.addEventListener("sourceopen", initialize);
  ws.onopen = () => ws.send(JSON.stringify({type:"mse",value:codecs.join(",")}));
  ws.onmessage = ({data}) => {
    if (typeof data === "string") {
      try { const msg = JSON.parse(data); if (msg.type === "mse") { mime = msg.value; initialize(); } } catch {}
    } else {
      if (chunks.length > 80) { ws.close(); return; }
      chunks.push(data); append();
    }
  };
  ws.onclose = () => { if (ws === socket) { report("live_disconnected"); status("Live stream disconnected. Select Go live to reconnect."); } };
}
function hidePreview() {
  $("freeze-frame").hidden = true;
  previewSerial++;
  queuedPreview = queuedImage = undefined;
  preview.hidden = true;
  preview.removeAttribute("src");
  prepared.hidden = true;
}
function requestPreview(at) {
  queuedPreview = at;
  if (!previewBusy) drainPreviews();
}
async function drainPreviews() {
  previewBusy = true;
  try {
    while (scrubbing && queuedPreview !== undefined) {
      const at = queuedPreview;
      queuedPreview = undefined;
      await resolvePreview(at);
    }
  } finally {
    previewBusy = false;
  }
}
function showPreview(src) {
  if (preview.getAttribute("src") === src) { queuedImage = undefined; return; }
  queuedImage = src;
  if (imageLoading) return;
  const id = previewSerial;
  const image = new Image();
  queuedImage = undefined;
  imageLoading = true;
  image.onload = () => {
    if (scrubbing && id === previewSerial) {
      preview.src = src;
      prepared.hidden = true;
    }
    next();
  };
  image.onerror = next;
  function next() {
    imageLoading = false;
    if (scrubbing && queuedImage) showPreview(queuedImage);
  }
  image.src = src;
}
async function resolvePreview(at) {
  const id = previewSerial;
  const camera = encodeURIComponent(cameras[selected]);
  const key = camera + ":" + Math.floor(at / 3600);
  let entry = previewIndexes.get(key);
  if (!entry || entry.until < Date.now()) {
    entry = {
      until: Date.now() + 60000,
      index: fetch("/kiosk/api/camera-preview-index/" + camera + "?at=" + at)
        .then(r => r.ok ? r.json() : []).catch(() => [])
    };
    if (previewIndexes.size >= 12) previewIndexes.delete(previewIndexes.keys().next().value);
    previewIndexes.set(key, entry);
  }
    if (at >= Date.now() / 1000 - 7200) {
      if (!entry.frames || entry.framesUntil < Date.now()) {
        entry.framesUntil = Date.now() + 15000;
        entry.frames = fetch("/kiosk/api/camera-preview-frames/" + camera + "?at=" + at)
          .then(r => r.ok ? r.json() : []).catch(() => []);
      }
      const frames = await entry.frames;
      if (!scrubbing || id !== previewSerial) return;
      let closest, distance = 15;
      for (const frame of frames) {
        const delta = Math.abs(Number(frame) - at);
        if (delta < distance) {
          closest = frame;
          distance = delta;
        }
      }
      if (closest) {
        preparedTarget = undefined;
        const src = "/kiosk/api/camera-preview-frame/" + camera + "/" + closest;
        showPreview(src);
        return;
      }
    }
  const items = await entry.index;
  if (!scrubbing || id !== previewSerial) return;
  const item = items.find(x => x.start <= at && at < x.end);
  if (!item) {
    prepared.hidden = true;
    preparedTarget = undefined;
    showPreview("/kiosk/api/recording-preview/" + camera + "?at=" + at);
    return;
  }
  preparedTarget = Math.max(0, at-item.start);
  if (prepared.getAttribute("src") !== item.url) {
    prepared.hidden = true;
    prepared.src = item.url;
  } else if (prepared.readyState >= 1) seekPrepared();
}
function seekPrepared() {
  if (!scrubbing || !Number.isFinite(preparedTarget)) return;
  const time = Math.min(preparedTarget, Math.max(0, prepared.duration - .05));
  if (Number.isFinite(time) && Math.abs(prepared.currentTime - time) > .05) {
    prepared.currentTime = time;
  } else if (prepared.readyState >= 2) {
    const freeze = $("freeze-frame");
    if (!prepared.videoWidth) return;
    freeze.width = prepared.videoWidth;
    freeze.height = prepared.videoHeight;
    freeze.getContext("2d").drawImage(prepared, 0, 0);
    freeze.hidden = false;
    preview.hidden = true;
  }
}
prepared.addEventListener("loadedmetadata", seekPrepared);
prepared.addEventListener("loadeddata", seekPrepared);
prepared.addEventListener("seeked", () => {
  seekPrepared();
});
prepared.addEventListener("error", () => {
  prepared.hidden = true;
  if (scrubbing) showPreview("/kiosk/api/recording-preview/" + encodeURIComponent(cameras[selected]) + "?at=" + target);
});

async function recording(at, forceMP4 = false, reuse = false) {
  scrubbing = false;
  if (reuse && hls && clipStart !== null && at >= clipStart && at < clipEnd-1) {
    target = at;
    video.currentTime = at-clipStart;
    status("Loading recording…");
    if (!video.seeking) hidePreview();
    status(video.seeking ? "Loading recording…" : ""); play(); paint();
    return;
  }
  stop();
  target = at;
  video.poster = "/kiosk/api/recording-preview/" + encodeURIComponent(cameras[selected]) + "?at=" + at;
  const id = generation;
  const controller = request = new AbortController();
  status("Loading recording…");
  paint();
  try {
    const useHls = !forceMP4 && window.Hls?.isSupported();
    const response = await fetch("/kiosk/api/recording/" + encodeURIComponent(cameras[selected]) + "?at=" + at +
      (useHls ? "&format=hls" : ""), {signal:controller.signal});
    if (!response.ok) {
      hidePreview();
      report(response.status === 404 ? "history_gap" : "history_failed");
      status(response.status === 404 ? "No recording at this time" : "Recording unavailable");
      return;
    }
    if (useHls) {
      const manifest = await response.json();
      if (id !== generation) return;
      clipStart = manifest.start;
      clipEnd = manifest.end;
      const player = hls = new Hls({enableWorker:false, startPosition:at-clipStart, backBufferLength:60, maxBufferLength:30});
      player.on(Hls.Events.ERROR, (_, error) => {
        if (id === generation && error.fatal) {
          report("history_hls_fallback");
          recording(at, true);
        }
      });
      player.on(Hls.Events.MANIFEST_PARSED, () => { if (id === generation) play(); });
      player.loadSource(manifest.url);
      player.attachMedia(video);
      return;
    }
    const blob = await response.blob();
    if (id !== generation) return;
    mediaURL = URL.createObjectURL(blob);
    clipStart = at;
    clipEnd = Number(response.headers.get("X-Recording-End"));
    video.src = mediaURL;
    play();
  } catch (error) {
    if (id === generation) { report("history_failed"); status(error.message); }
  }
}
function select(index) {
  if (!cameras.length) return;
  const time = timestamp();
  selected = (index + cameras.length) % cameras.length;
  grid.hidden = true;
  $("player").hidden = false;
  if (time === null) live(); else recording(time);
  paint();
  activity();
}
function seek(time, hold = false) {
  browsingTimeline = false;
  if ($("player").hidden) {
    target = Math.max(now()-historySeconds, Math.min(now()-10, Math.round(time)));
    paint();
    gridRequest ??= setTimeout(() => { gridRequest = undefined; snapshots(true); activity(); }, 150);
    return;
  }
  if (!scrubbing) {
    if (video.readyState >= 2 && video.videoWidth) {
      const freeze = $("freeze-frame");
      freeze.width = Math.min(video.videoWidth, 960);
      freeze.height = Math.round(freeze.width * video.videoHeight / video.videoWidth);
      freeze.getContext("2d").drawImage(video, 0, 0, freeze.width, freeze.height);
      freeze.hidden = false;
    }
    video.pause();
    if (socket || clipStart === null) stop();
    scrubbing = true;
    previewAt = 0;
  }
  clearTimeout(pending);
  target = Math.max(now()-historySeconds, Math.min(now()-10, Math.round(time)));
  const clock = performance.now();
  if (!previewAt || clock - previewAt >= 70) {
    previewAt = clock;
    requestPreview(target);
  }
  status("Previewing selected time…");
  paint();
  if (!hold) pending = setTimeout(commitSeek, 500);
}
preview.addEventListener("load", () => { if (scrubbing) preview.hidden = false; });
function back() {
  if (panMode) setPanMode(false);
  const at = timestamp();
  stop(); target = at; scrubbing = false; hidePreview();
  $("player").hidden = true; grid.hidden = false;
  renderGrid(true);
  status(""); paint();
}
function toggle() {
  if (!grid.hidden) {
    gridPaused = !gridPaused;
    if (!gridPaused) snapshots();
    paint();
    return;
  }
  paused = !paused;
  if (paused) {
    if (target === null) {
      target = now()-10;
      paint();
      recording(target);
    } else video.pause();
  } else play();
  $("pause").textContent = paused ? "▶" : "Ⅱ";
  $("pause").setAttribute("aria-label", paused ? "Play" : "Pause");
  paint();
}
$("previous").onclick = () => select(selected-1);
$("next").onclick = () => select(selected+1);
$("pause").onclick = toggle;
$("live").onclick = () => { paused = gridPaused = false; if ($("player").hidden) { target=null; stop(); renderGrid(); } else live(); paint(); };
$("review").onclick = () => seek((timestamp() ?? now()) - 60);
$("back").onclick = back;
const modes = ["Navigation", "Pan / zoom", "Timeline"];
let mode = 0, timelineEnd = 0, draggingTimeline = false, browsingTimeline = false, wheelTimer;
const timeLabel = at => new Date(at * 1000).toLocaleTimeString([], {hour:"numeric", minute:"2-digit", second:"2-digit"});
function commitSeek() {
  if (scrubbing) recording(target, false, true);
}
function cycleMode() {
  commitSeek();
  lastPointer = null;
  mode = grid.hidden ? (mode + 1) % modes.length : mode === 2 ? 0 : 2;
  $("camera-mode").textContent = modes[mode];
  timeline.dataset.active = String(mode === 2);
  if (grid.hidden) video.focus();
  else $("camera-mode").focus();
  paint();
}
$("camera-mode").onclick = cycleMode;
function toggleTimeline() {
  timeline.hidden = !timeline.hidden;
  $("timeline-toggle").setAttribute("aria-pressed", String(!timeline.hidden));
  paint();
  if (!timeline.hidden) activity();
}
$("timeline-toggle").onclick = toggleTimeline;
function paintTimeline(at) {
  $("camera-hint").textContent = $("player").hidden ? (mode === 2 ? "Select Mode · D-pad Scrub · R3 Timeline" : "Select Mode · Y Layout · LB / RB Page") : [
    "Select Mode · ← / → Camera · A Play / pause",
    "Select Mode · D-pad Pan · Right stick ↑ / ↓ Zoom",
    "Select Mode · ↑ / ↓ 5 seconds · ← / → 1 minute · A Play here"
  ][mode];
  if (timeline.hidden) return;
  const end = browsingTimeline ? timelineEnd : Math.min(Math.ceil(now()/300)*300, Math.ceil((at + 900)/300)*300);
  if (timeline.dataset.end !== String(end) && (browsingTimeline || !timelineEnd || at > timelineEnd || at < timelineEnd-1800)) {
    timelineEnd = end;
    timeline.dataset.end = String(end);
    const scale = $("timeline-scale");
    scale.replaceChildren();
    for (let tick = Math.floor(timelineEnd/300)*300; tick > timelineEnd-1800; tick -= 300) {
      const label = document.createElement("span");
      label.style.top = (timelineEnd-tick)/18 + "%";
      label.textContent = new Date(tick * 1000).toLocaleTimeString([], {hour:"numeric",minute:"2-digit"});
      scale.append(label);
    }
    scheduleActivity();
  }
  const cursor = $("timeline-cursor");
  cursor.hidden = at > timelineEnd || at < timelineEnd-1800;
  cursor.style.top = Math.min(98, (timelineEnd-at)/18) + "%";
  cursor.textContent = timeLabel(at);
}
function scrubPointer(event) {
  const bounds = timeline.getBoundingClientRect();
  seek(timelineEnd - 1800 * Math.max(0, Math.min(1, (event.clientY-bounds.top)/bounds.height)), true);
}
timeline.onpointerdown = event => {
  if (event.button !== 0) return;
  draggingTimeline = true;
  timeline.setPointerCapture(event.pointerId);
  scrubPointer(event);
};
timeline.onpointermove = event => { if (draggingTimeline) scrubPointer(event); };
timeline.addEventListener("wheel", event => {
  if (!event.deltaY) return;
  event.preventDefault();
  browsingTimeline = true;
  timelineEnd = Math.max(now()-historySeconds+1800, Math.min(Math.ceil(now()/300)*300,
    timelineEnd - Math.sign(event.deltaY) * (event.shiftKey ? 1800 : 300)));
  paint();
  clearTimeout(activityTimer);
  clearTimeout(wheelTimer);
  wheelTimer = setTimeout(activity, 160);
}, {passive:false});
timeline.onlostpointercapture = () => { draggingTimeline = false; commitSeek(); };

let stalled;
video.addEventListener("waiting", () => {
  clearTimeout(stalled);
  if (!paused && !scrubbing) stalled = setTimeout(() => {
    status(target === null ? "Buffering live video…" : "Buffering recording…");
    if (target !== null) report("history_buffering");
  }, 350);
});
for (const name of ["playing", "pause", "seeking", "emptied"]) video.addEventListener(name, () => clearTimeout(stalled));

video.addEventListener("playing", () => { if (!scrubbing) status(""); });
video.addEventListener("seeked", () => { if (!scrubbing) { hidePreview(); status(""); } });
video.addEventListener("loadeddata", () => { if (!scrubbing) hidePreview(); status(""); report(target === null ? "live_started" : "history_started"); });
video.addEventListener("error", () => { if (video.getAttribute("src")) { report("video_decode_failed"); status("Video unavailable for this camera and time."); } });
video.addEventListener("ended", () => { if (clipEnd > clipStart && clipEnd < now()-10) recording(clipEnd); });
window.addEventListener("family-hq-deck-camera-control", event => {
  const { action, strength } = event.detail;
  if (action === "menu" || action === "keyboard") report(action === "menu" ? "input_menu" : "input_select");
  if (action.startsWith("scrub")) {
    report(strength < .35 ? "input_trigger_light" : strength < .8 ? "input_trigger_medium" : "input_trigger_full");
  }
  {
    const vertical = action === "up" || action === "down";
    const horizontal = action === "left" || action === "right";
    const direction = action === "up" || action === "left" ? 1 : -1;
    if (action === "keyboard") cycleMode();
    else if (mode === 2 && (vertical || horizontal)) seek((timestamp() ?? now()-10) + direction * (vertical ? 5 : 60), true);
    else if (mode === 2 && action === "activate" && scrubbing) { commitSeek(); event.preventDefault(); }
    else if (grid.hidden && mode === 1 && (vertical || horizontal)) {
      if (zoom === 1) zoomBy(.5);
      if (horizontal) panX += direction * 18;
      else panY += direction * 18;
      framing();
    }
    if (action === "keyboard" || ((mode === 2 || (grid.hidden && mode === 1)) && (vertical || horizontal)) ||
        (mode === 2 && action === "activate" && event.defaultPrevented)) {
      event.preventDefault();
      return;
    }
  }
  if (action === "pan") { toggleTimeline(); event.preventDefault(); return; }
  if (action === "mute") {
    cycleLayout();
    event.preventDefault(); return;
  }
  if (action.startsWith("scrub")) {
    const pressure = Math.min(1, Math.max(0, strength));
    const step = Math.round(1 + 59 * pressure ** 2 + 840 * Math.max(0, (pressure-.94)/.06) ** 2);
    seek((timestamp() ?? now()-10) + (action === "scrubleft" ? -step : step));
    event.preventDefault(); return;
  }
  if (!$("player").hidden && action.startsWith("scroll")) {
    if (action === "scrollup" || action === "scrolldown") {
      zoomBy(action === "scrollup" ? .15 : -.15);
    }
    event.preventDefault(); return;
  }
  if ($("player").hidden) {
    if (action === "previous" || action === "next") {
      pageBy(action === "previous" ? -1 : 1);
      event.preventDefault();
    }
    return;
  }
  if (action === "back" && panMode) setPanMode(false);
  else if (action === "back") back();
  else if (action === "previous" || action === "next" ||
    ((action === "left" || action === "right") && !document.activeElement.matches("select,input[type=range]"))) {
    select(selected + (action === "left" || action === "previous" ? -1 : 1));
    video.focus();
  }
  else if ((action === "up" || action === "down") && document.activeElement.closest("#transport")) {
    const controls = [...$("transport").querySelectorAll("button:not(:disabled),input:not(:disabled),select:not(:disabled)")];
    const index = controls.indexOf(document.activeElement);
    if (action === "up" && index <= 0) video.focus();
    else controls[(index + (action === "up" ? -1 : 1) + controls.length) % controls.length]?.focus();
  }
  else if (action === "activate" && !document.activeElement.closest("#transport,header,#activity")) toggle();
  else return;
  event.preventDefault();
});
window.addEventListener("pagehide", stop);
const gridFrameIndexes = new Map();
async function gridPreview(camera, at) {
  const fallback = "/kiosk/api/recording-preview/" + camera + "?at=" + at;
  if (at < now()-7200) return fallback;
  const key = camera + ":" + Math.floor(at/3600);
  let entry = gridFrameIndexes.get(key);
  if (!entry || entry.expires < Date.now()) {
    if (gridFrameIndexes.size >= 24) gridFrameIndexes.delete(gridFrameIndexes.keys().next().value);
    entry = {
      expires: Date.now()+15000,
      frames: fetch("/kiosk/api/camera-preview-frames/" + camera + "?at=" + at)
        .then(response => response.ok ? response.json() : []).catch(() => [])
    };
    gridFrameIndexes.set(key, entry);
  }
  let closest, distance = 15;
  for (const frame of await entry.frames) {
    const delta = Math.abs(Number(frame)-at);
    if (delta < distance) { closest = frame; distance = delta; }
  }
  return closest ? "/kiosk/api/camera-preview-frame/" + camera + "/" + closest : fallback;
}
function snapshots(force = false) {
  if ((force || !gridPaused) && !grid.hidden && !document.hidden) grid.querySelectorAll("img").forEach(async img => {
    if (img.dataset.pending) return;
    const at = target;
    img.dataset.pending = "true";
    const source = at === null ? img.dataset.base + "?height=360&refresh=" + Date.now()
      : await gridPreview(img.dataset.camera, at);
    if (!img.isConnected || grid.hidden || (at === null) !== (target === null) || img.getAttribute("src") === source) {
      delete img.dataset.pending;
      return;
    }
    const next = new Image();
    next.onload = () => { img.src = source; delete img.dataset.pending; };
    next.onerror = () => { delete img.dataset.pending; };
    next.src = source;
  });
}
function renderGrid(focus = false) {
  const [key, label, count] = layouts[layoutIndex];
  const start = Math.floor(selected / count) * count;
  const visible = cameras.slice(start, start + count).map((camera, slot) => ({camera,index:start+slot}));
  if (key === "stack" || key === "filmstrip") visible.sort((a,b) => Number(b.index === master) - Number(a.index === master));
  grid.dataset.layout = key;
  grid.dataset.count = visible.length;
  grid.toggleAttribute("data-many", visible.length > 1);
  $("layout").textContent = label + (cameras.length > count
    ? " · " + (Math.floor(start/count)+1) + "/" + Math.ceil(cameras.length/count) : "");
  grid.replaceChildren();
  visible.forEach(({camera,index}) => {
    const button = document.createElement("button"), image = document.createElement("img");
    const caption = document.createElement("span");
    caption.textContent = camera;
    image.alt = "";
    image.dataset.camera = encodeURIComponent(camera);
    button.dataset.index = index;
    image.dataset.base = "/kiosk/api/essentials/cameras/" + encodeURIComponent(camera) + "/snapshot";
    button.append(image, caption);
    button.onfocus = () => { selected = index; activity(); };
    button.onclick = () => {
      if ((key === "stack" || key === "filmstrip") && master !== index) {
        master = selected = index;
        renderGrid(true);
      } else { select(index); video.focus(); }
    };
    grid.append(button);
  });
  snapshots(true);
  if (focus) grid.querySelector(`[data-index="${selected}"]`)?.focus();
  activity();
}
function cycleLayout() {
  layoutIndex = (layoutIndex + 1) % layouts.length;
  try { localStorage.setItem("deck.cameraLayout", layouts[layoutIndex][0]); } catch {}
  if (!$("player").hidden) back();
  else renderGrid(true);
}
function pageBy(delta) {
  if (!cameras.length) return;
  const count = layouts[layoutIndex][2], pages = Math.ceil(cameras.length / count);
  master = selected = ((Math.floor(selected / count) + delta + pages) % pages) * count;
  renderGrid(true);
}
$("layout").onclick = cycleLayout;
fetch("/kiosk/api/essentials/cameras").then(response => {
  if (!response.ok) throw Error("Cameras unavailable");
  return response.json();
}).then(result => {
  cameras.push(...result.cameras);
  if (!cameras.length) status("No cameras configured.");
  renderGrid(true);
}).catch(error => status(error.message));
setInterval(snapshots, 4000);
setInterval(paint, 1000);
let activityKey, activityRequest, activityTimer;
function scheduleActivity() {
  clearTimeout(activityTimer);
  if (scrubbing || browsingTimeline) {
    activityRequest?.abort();
    activityTimer = setTimeout(activity, 180);
  } else activity();
}
async function activity() {
  if (!cameras.length) return;
  if (timeline.hidden || !timelineEnd) return;
  const end = timelineEnd;
  const at = Math.min(now(), end-900);
  const key = cameras[selected] + ":" + end;
  if (key === activityKey) return;
  activityKey = key;
  activityRequest?.abort();
  const request = activityRequest = new AbortController();
  const panel = $("timeline-marks");
  panel.textContent = "Loading events…";
  try {
    const response = await fetch("/kiosk/api/camera-activity/" + encodeURIComponent(cameras[selected]) + "?at=" + at, {signal: request.signal});
    if (!response.ok) throw Error("Activity unavailable");
    const items = await response.json();
    if (key !== activityKey) return;
    panel.replaceChildren();
    for (const item of items) {
      if (item.at < end-1800 || item.at > end) continue;
      const mark = document.createElement("span");
      mark.dataset.detection = String(item.detection);
      mark.dataset.motion = String(item.motion > 0);
      mark.style.setProperty("--motion-width", Math.min(54, 10 + Math.log2(1 + item.motion) * 5) + "px");
      mark.style.top = (end-item.at)/18 + "%";
      mark.title = (item.detection ? "Detection " : "Motion ") + timeLabel(item.at);
      panel.append(mark);
    }
    if (!panel.children.length) panel.textContent = "No events";
  } catch {
    if (activityRequest !== request) return;
    activityKey = undefined;
    if (!request.signal.aborted) panel.textContent = "Activity unavailable";
  }
}

async function refreshCameraAlerts() {
  try {
    const response = await fetch("/kiosk/deck-status");
    if (!response.ok) return;
    const data = new DOMParser().parseFromString(await response.text(), "text/html").body.dataset;
    const sensors = JSON.parse(data.rail || "{}").sensors || [];
    const minutes = Math.ceil((Number(data.leaveAt) - Date.now()) / 60000);
    if (minutes >= 0 && minutes <= 20) sensors.push(minutes ? "Departure · " + minutes + " min" : "Departure · Leave now");
    const available = $("camera-status-alerts");
    const message = sensors.join(" · ");
    if (available.textContent !== message) available.textContent = message;
    available.hidden = !message;
  } catch { /* Keep the last status when the network is temporarily unavailable. */ }
}
refreshCameraAlerts();
setInterval(refreshCameraAlerts, 25000);
