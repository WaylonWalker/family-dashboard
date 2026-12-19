const status = document.querySelector("#status");
document.querySelectorAll("button[data-mode]").forEach((button) => {
  button.addEventListener("click", async () => {
    status.textContent = "";
    try {
      await window.__TAURI__.core.invoke("open_mode", { mode: button.dataset.mode });
    } catch (error) {
      status.textContent = `Could not open app: ${error}`;
    }
  });
});
