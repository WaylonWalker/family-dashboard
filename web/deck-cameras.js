"use strict";
const $ = id => document.getElementById(id);
const video = $("video"), grid = $("grid"), timeline = $("timeline");
const cameras = [];
let selected = 0, target = null, paused = false, socket, mediaURL, request, pending, generation = 0;
let clipStart = null, clipEnd = null;
const preview = $("preview");
let scrubbing = false, previewAt = 0;
const layouts = [["quad","Quad",4],["single","Single",1],["stack","Main + stack",4],["filmstrip","Main + filmstrip",4]];
let layoutIndex = 0;
try { layoutIndex = Math.max(0, layouts.findIndex(([key]) => key === localStorage.getItem("deck.cameraLayout"))); } catch {}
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
function timestamp() { return clipStart === null ? target : clipStart + Math.floor(video.currentTime); }
function paint() {
  const time = timestamp(), behind = time === null ? 0 : Math.max(1, now() - time);
  $("position").textContent = $("player").hidden ? "Live grid" : cameras[selected] + (time === null
    ? " · LIVE" : " · " + new Date(time * 1000).toLocaleString() + " · " + Math.ceil(behind / 60) + " min behind");
  timeline.max = now() - 10;
  timeline.min = now() - 86400;
  if (!timeline.matches(":active")) timeline.value = time ?? timeline.max;
}
function stop() {
  generation++;
  clearTimeout(pending);
  request?.abort(); request = null;
  if (socket) { socket.onclose = null; socket.close(); socket = null; }
  video.pause();
  video.removeAttribute("src");
  video.load();
  if (mediaURL) URL.revokeObjectURL(mediaURL);
  mediaURL = null; clipStart = null; clipEnd = null;
}
function play() { if (!paused) video.play().catch(() => status("Press A to play")); }
function live() {
  stop();
  scrubbing = false; preview.hidden = true; preview.removeAttribute("src");
  target = null;
  status("Connecting to live camera…");
  video.poster = base() + "/snapshot?height=720&refresh=" + Date.now();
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
async function recording(at) {
  stop();
  scrubbing = false;
  target = at;
  const id = generation;
  const controller = request = new AbortController();
  status("Loading recording…");
  paint();
  try {
    const response = await fetch("/kiosk/api/recording/" + encodeURIComponent(cameras[selected]) + "?at=" + at, {signal:controller.signal});
    if (!response.ok) {
      preview.hidden = true;
      report(response.status === 404 ? "history_gap" : "history_failed");
      status(response.status === 404 ? "No recording at this time" : "Recording unavailable");
      return;
    }
    const blob = await response.blob();
    if (id !== generation) return;
    mediaURL = URL.createObjectURL(blob);
    clipStart = at;
    clipEnd = Number(response.headers.get("X-Recording-End"));
    video.poster = "";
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
}
function seek(time) {
  if (!scrubbing) { stop(); scrubbing = true; previewAt = 0; }
  clearTimeout(pending);
  target = Math.max(now()-86400, Math.min(now()-10, Math.round(time)));
  const clock = performance.now();
  if (!previewAt || clock - previewAt >= 180) {
    previewAt = clock;
    preview.src = "/kiosk/api/recording-preview/" + encodeURIComponent(cameras[selected]) + "?at=" + target;
  }
  status("Previewing selected time…");
  paint();
  pending = setTimeout(() => recording(target), 500);
}
preview.addEventListener("load", () => { if (scrubbing) preview.hidden = false; });
preview.addEventListener("error", () => { preview.hidden = true; });
function back() {
  stop(); target = null; scrubbing = false; preview.hidden = true; preview.removeAttribute("src");
  $("player").hidden = true; grid.hidden = false;
  renderGrid(true);
  status(""); paint();
}
function toggle() {
  paused = !video.paused;
  if (paused) {
    if (target === null) recording(now()-10);
    else video.pause();
  } else play();
  $("pause").textContent = paused ? "Play" : "Pause";
}
$("previous").onclick = () => select(selected-1);
$("next").onclick = () => select(selected+1);
$("pause").onclick = toggle;
$("live").onclick = () => { paused = false; live(); paint(); };
$("back").onclick = back;
timeline.oninput = () => seek(Number(timeline.value));
video.addEventListener("loadeddata", () => { preview.hidden = true; preview.removeAttribute("src"); status(""); report(target === null ? "live_started" : "history_started"); });
video.addEventListener("error", () => { if (video.getAttribute("src")) { report("video_decode_failed"); status("Video unavailable for this camera and time."); } });
video.addEventListener("ended", () => { if (clipEnd > clipStart && clipEnd < now()-10) recording(clipEnd); });
window.addEventListener("family-hq-deck-camera-control", event => {
  const { action, strength } = event.detail;
  if (action === "mute") {
    cycleLayout();
    event.preventDefault(); return;
  }
  if ($("player").hidden) {
    if (action === "previous" || action === "next") {
      pageBy(action === "previous" ? -1 : 1);
      event.preventDefault();
    }
    return;
  }
  if (action === "back") back();
  else if ((action === "left" || action === "right") && document.activeElement !== timeline) select(selected + (action === "left" ? -1 : 1));
  else if (action === "activate" && !document.activeElement.closest("#transport")) toggle();
  else if (action.startsWith("scrub")) seek((timestamp() ?? now()-10) + (action === "scrubleft" ? -1 : 1) * (1 + 12 * strength));
  else return;
  event.preventDefault();
});
window.addEventListener("pagehide", stop);
function snapshots() {
  if (!grid.hidden && !document.hidden) grid.querySelectorAll("img").forEach(img => {
    img.src = img.dataset.base + "?height=360&refresh=" + Date.now();
  });
}
function renderGrid(focus = false) {
  const [key, label, count] = layouts[layoutIndex];
  const start = Math.floor(selected / count) * count;
  const visible = cameras.slice(start, start + count);
  grid.dataset.layout = key;
  grid.dataset.count = visible.length;
  grid.toggleAttribute("data-many", visible.length > 1);
  $("layout").textContent = label + (cameras.length > count
    ? " · " + (Math.floor(start/count)+1) + "/" + Math.ceil(cameras.length/count) : "");
  grid.replaceChildren();
  visible.forEach((camera, slot) => {
    const index = start + slot;
    const button = document.createElement("button"), image = document.createElement("img");
    const caption = document.createElement("span");
    caption.textContent = camera;
    image.alt = "";
    image.dataset.base = "/kiosk/api/essentials/cameras/" + encodeURIComponent(camera) + "/snapshot";
    button.append(image, caption);
    button.onfocus = () => { selected = index; };
    button.onclick = () => { select(index); $("live").focus(); };
    grid.append(button);
  });
  snapshots();
  if (focus) grid.children[selected - start]?.focus();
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
  selected = ((Math.floor(selected / count) + delta + pages) % pages) * count;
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
