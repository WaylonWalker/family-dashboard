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
  update.disabled = true;
  status.textContent = "Checking for updates…";
  try {
    status.textContent = await window.__TAURI__.core.invoke("check_update");
  } catch (error) {
    status.textContent = String(error);
  } finally {
    update.disabled = false;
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
