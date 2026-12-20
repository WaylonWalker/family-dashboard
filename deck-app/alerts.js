(() => {
  if (window !== window.top) return;
  const launcher = location.hostname === "tauri.localhost" || location.protocol === "tauri:";
  const supported = ["https://family.waylonwalker.com", "https://tv.wayl.one"].includes(location.origin);
  if (!launcher && !supported) return;
  let snapshot = {};
  let expires = 0;
  let strip;

  function draw() {
    if (!document.body) return;
    const now = Date.now();
    const messages = [];
    if (now < expires && snapshot.sensor) messages.push("Sensor warning");
    if (now < expires && snapshot.leave > now - 60000 && snapshot.leave <= now + 20 * 60000) {
      const minutes = Math.ceil((snapshot.leave - now) / 60000);
      messages.push(minutes > 0 ? `Leave in ${minutes} min` : "Leave now");
    }
    const rail = document.querySelector("#family-rail");
    const railAlerts = document.querySelector("#family-rail-alerts");
    if (railAlerts) {
      const message = messages.join(" · ");
      if (railAlerts.textContent !== message) railAlerts.textContent = message;
      railAlerts.hidden = !message;
    }
    if (launcher) {
      strip = document.querySelector("#brief");
    } else if (!strip && messages.length) {
      strip = document.createElement("aside");
      strip.setAttribute("aria-live", "polite");
      Object.assign(strip.style, {
        position: "fixed", zIndex: "2147483645", top: "1rem", left: "50%",
        transform: "translateX(-50%)", padding: ".4rem .75rem", borderRadius: "8px",
        background: "#34291c", color: "#fff2d4", font: "600 15px system-ui", pointerEvents: "none"
      });
      (document.fullscreenElement || document.body).append(strip);
    }
    if (strip) {
      const message = messages.join(" · ");
      if (strip.textContent !== message) strip.textContent = message;
      strip.hidden = !messages.length || Boolean(rail && !rail.hidden);
    }
  }
  function renderSchedule(rail) {
    const sidebar = document.querySelector("#family-rail");
    if (!sidebar) return;
    let section = sidebar.querySelector("[data-family-schedule]");
    if (!section) {
      section = document.createElement("section");
      section.dataset.familySchedule = "";
      sidebar.querySelector(".family-rail-clock")?.after(section);
    }
    section.replaceChildren();
    if (!rail) return;
    if (rail.temp || rail.condition || rail.wear) {
      const weather = document.createElement("strong");
      weather.textContent = [rail.temp, rail.condition].filter(Boolean).join(" · ");
      const wear = document.createElement("p");
      wear.textContent = rail.wear ? "Wear: " + rail.wear : "";
      section.append(weather, wear);
    }
    const today = document.createElement("h3");
    today.textContent = "Today";
    section.append(today);
    const list = document.createElement("ul");
    Object.assign(list.style, { paddingLeft: "1.2em", margin: "0" });
    for (const event of (Array.isArray(rail.events) ? rail.events : []).slice(0, 12)) {
      const item = document.createElement("li");
      item.textContent = [event.time, event.title].filter(Boolean).join(" · ");
      list.append(item);
    }
    if (!list.children.length) {
      const empty = document.createElement("p");
      empty.textContent = "No events today";
      section.append(empty);
    } else section.append(list);
  }

  window.__familyHQDeckAlerts = value => {
    renderSchedule(value.rail);
    snapshot = value;
    expires = Date.now() + 75000;
    draw();
  };
  document.addEventListener("fullscreenchange", () => {
    if (!launcher && strip) (document.fullscreenElement || document.body).append(strip);
  });
  setInterval(draw, 1000);
})();
