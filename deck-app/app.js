const palette = document.querySelector("#palette");
try { palette.value = localStorage.getItem("deck.palette") || ""; } catch {}
document.documentElement.dataset.palette = palette.value;
palette.addEventListener("change", () => {
  document.documentElement.dataset.palette = palette.value;
  try { localStorage.setItem("deck.palette", palette.value); } catch {}
});
const status = document.querySelector("#status");
document.querySelectorAll("button[data-mode]").forEach((button) => {
  button.addEventListener("click", async () => {
    status.textContent = "";
    try {
      status.textContent = "Opening " + button.querySelector("span").textContent + "…";
      await window.__TAURI__.core.invoke("open_mode", { mode: button.dataset.mode, palette: palette.value });
    } catch (error) {
      status.textContent = `Could not open app: ${error}`;
    }
  });
});

window.__TAURI__.core.invoke("deck_version").then((version) => {
  document.querySelector("#version").textContent = `Version ${version}`;
}).catch(() => {});

const update = document.querySelector("#update");
update.addEventListener("click", async () => {
  if (update.getAttribute("aria-busy") === "true") return;
  update.setAttribute("aria-busy", "true");
  status.textContent = "Checking for updates…";
  try {
    status.textContent = await window.__TAURI__.core.invoke("check_update");
  } catch (error) {
    status.textContent = String(error);
  } finally {
    update.removeAttribute("aria-busy");
  }
});

const uninstall = document.querySelector("#uninstall");
const confirmation = document.querySelector("#uninstall-confirm");
const cancelUninstall = document.querySelector("#cancel-uninstall");
uninstall.addEventListener("click", () => {
  confirmation.hidden = false;
  cancelUninstall.focus();
});
cancelUninstall.addEventListener("click", () => {
  confirmation.hidden = true;
  uninstall.focus();
});
document.querySelector("#confirm-uninstall").addEventListener("click", async () => {
  try {
    await window.__TAURI__.core.invoke("uninstall");
  } catch (error) {
    status.textContent = String(error);
  }
});

const home = document.querySelector("#home");
const settings = document.querySelector("#settings");
const settingsToggle = document.querySelector("#settings-toggle");
settingsToggle.addEventListener("click", () => {
  const open = settings.hidden;
  home.hidden = open;
  settings.hidden = !open;
  settingsToggle.textContent = open ? "Back to home" : "Settings";
  if (open) palette.focus();
  else document.querySelector('[data-mode="family"]').focus();
});

window.__familyHQDeckLauncherBack = () => {
  if (!confirmation.hidden) cancelUninstall.click();
  else if (!settings.hidden) settingsToggle.click();
};
document.querySelector('[data-mode="family"]').focus();

const clock = document.querySelector("#clock");
const date = document.querySelector("#date");
function updateClock() {
  const now = new Date();
  clock.textContent = now.toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
  date.textContent = now.toLocaleDateString(undefined, { weekday: "short", month: "short", day: "numeric" });
}
updateClock();
setInterval(updateClock, 1000);

const themeFields = { bg: "bg", surface: "panel", soft: "raised", ink: "ink", muted: "muted", accent: "accent", line: "line" };
let latestBrief = null;
function applyBrief() {
  const root = document.documentElement;
  for (const [source, target] of Object.entries(themeFields)) {
    const token = "--deck-" + target;
    const value = latestBrief?.[source];
    if (!palette.value && /^#[0-9a-f]{6}$/i.test(value)) root.style.setProperty(token, value);
    else root.style.removeProperty(token);
  }

}
window.__familyHQDeckBrief = snapshot => {
  latestBrief = snapshot;
  applyBrief();
};
palette.addEventListener("change", applyBrief);
setInterval(applyBrief, 1000);
window.addEventListener("focus", () => { status.textContent = ""; });

window.__familyHQDeckLoadFailed = () => {
  status.textContent = "The kiosk took too long to load. Check your connection and try again.";
};
