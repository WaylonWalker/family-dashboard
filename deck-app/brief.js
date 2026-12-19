// Only the native Family HQ window runs this bridge. The native navigation
// handler consumes the URL before it reaches the network.
(() => {
  if (window !== window.top || location.origin !== "https://family.waylonwalker.com" ||
      location.pathname !== "/kiosk") return;

  function snapshot() {
    const root = document.documentElement;
    if (!document.querySelector('body[data-kiosk="true"] #pane-sensor-alert')) return;
    const css = getComputedStyle(root);
    const params = new URLSearchParams();
    for (const name of ["bg", "surface", "soft", "ink", "muted", "accent", "line"]) {
      const value = css.getPropertyValue("--" + name).trim();
      if (/^#[0-9a-f]{6}$/i.test(value)) params.set(name, value);
    }
    const sensor = document.querySelector("#pane-sensor-alert");
    if (sensor && !sensor.hidden) {
      params.set("alert", "Sensor warning");
      params.set("until", String(Date.now() + 90000));
    } else {
      const event = document.querySelector(".next-up[data-leave-at]");
      const leave = Date.parse(event?.dataset.leaveAt || "");
      if (leave >= Date.now() && leave - Date.now() <= 20 * 60000) {
        params.set("alert", "Leave soon");
        params.set("until", String(leave + 60000));
      }
    }
    location.assign(location.origin + "/__family_hq_deck_brief?" + params);
  }

  document.addEventListener("DOMContentLoaded", () => {
    setTimeout(snapshot, 500);
    setInterval(snapshot, 10000);
  });
})();
