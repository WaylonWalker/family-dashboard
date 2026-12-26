(() => {
  if (window !== window.top) return;
  const launcher = location.hostname === "tauri.localhost" || location.protocol === "tauri:";
  const supported = ["https://family.waylonwalker.com", "https://tv.wayl.one"].includes(location.origin);
  if (!launcher && !supported) return;
  let snapshot = {};
  let expires = 0;
  let strip;

  let previousFocus, priorPadding;
  function toggleSidebar() {
    if (!document.body || location.hostname === "tv.wayl.one") return;
    let rail = document.querySelector("#family-rail");
    if (!rail) {
      rail = document.createElement("aside");
      rail.id = "family-rail";
      rail.hidden = true;
      rail.setAttribute("aria-label", "Family HQ sidebar");
      Object.assign(rail.style, {
        position:"fixed", inset:"0 auto 0 0", width:"min(34vw, 300px)", overflow:"auto",
        zIndex:"2147483644", background:"#1c2821", color:"#f1f1e4", padding:"16px",
        boxSizing:"border-box", font:"16px system-ui"
      });
      const clock = document.createElement("time");
      clock.className = "family-rail-clock";
      const title = document.createElement("h2");
      title.textContent = "⌂ Family HQ";
      title.style.margin = "0 0 .35em";
      clock.style.fontSize = "1.5em";
      clock.style.color = "#b4d28d";
      const alert = document.createElement("p");
      alert.id = "family-rail-alerts";
      alert.setAttribute("aria-live", "polite");
      rail.append(title, clock, alert);
      const close = document.createElement("button");
      close.type = "button";
      close.textContent = "‹ Close sidebar";
      Object.assign(close.style,{width:"100%",padding:"10px",borderRadius:"8px",background:"#304136",color:"#f1f1e4",border:"1px solid #60745f"});
      close.onclick = toggleSidebar;
      rail.append(close);
      document.body.append(rail);
    }
    if (rail.hidden) {
      previousFocus = document.activeElement;
      priorPadding = document.body.style.paddingLeft;
      document.body.style.paddingLeft = rail.style.width;
      rail.hidden = false;
      renderSchedule(snapshot.rail);
      rail.querySelector("button").focus();
    } else {
      rail.hidden = true;
      document.body.style.paddingLeft = priorPadding;
      if (previousFocus?.isConnected) previousFocus.focus();
    }
    draw();
  }
  window.__familyHQDeckSidebar = toggleSidebar;

  function draw() {
    if (!document.body) return;
    const now = Date.now();
    const messages = [];
    if (now < expires && snapshot.sensor) messages.push(...(snapshot.rail?.sensors?.length ? snapshot.rail.sensors : ["Sensor warning"]));
    if (now < expires && snapshot.rail?.doorUntil > now) messages.push("Person at the door");
    if (now < expires && snapshot.rail?.announcement) messages.push(snapshot.rail.announcement);
    const readings = now < expires ? snapshot.rail?.readings || [] : [];
    if (now < expires && snapshot.leave > now - 60000 && snapshot.leave <= now + 20 * 60000) {
      const minutes = Math.ceil((snapshot.leave - now) / 60000);
      messages.push(minutes > 0 ? `Leave in ${minutes} min` : "Leave now");
    }
    const rail = document.querySelector("#family-rail");
    const clocks = rail && location.hostname !== "tv.wayl.one" ? rail.querySelector(".family-rail-clock") : null;
    if (clocks) clocks.textContent = new Date(now).toLocaleTimeString([], {hour:"numeric",minute:"2-digit"});
    const browserStatus = document.querySelector("[data-display-alerts]");
    const dashboard = document.querySelector("#pane-sensor-alert");
    const railReadings = rail && rail.querySelector("[data-family-readings]");
    if (railReadings) {
      railReadings.textContent = readings.join(" · ");
      railReadings.hidden = !readings.length;
    }
    const railAlerts = document.querySelector("#family-rail-alerts");
    if (railAlerts) {
      const message = messages.join(" · ");
      if (railAlerts.textContent !== message) railAlerts.textContent = message;
      railAlerts.hidden = !message;
    }
    if (launcher) {
      strip = document.querySelector("#brief");
    } else if (!browserStatus && !dashboard && !strip && messages.length) {
      strip = document.createElement("aside");
      strip.setAttribute("aria-live", "polite");
      Object.assign(strip.style, {
        position: "fixed", zIndex: "2147483645", top: "1rem", right: "1rem", padding: ".4rem .75rem", borderRadius: "8px",
        background: "var(--surface, #1c2821)", color: "var(--ink, #f1f1e4)", borderLeft: "3px solid #ffbd74", maxWidth: "min(38rem, 80vw)", overflowWrap: "anywhere", font: "600 15px system-ui", pointerEvents: "none"
      });
      (document.fullscreenElement || document.body).append(strip);
    }
    const homeReadings = launcher && document.querySelector("#home-readings");
    if (homeReadings) {
      const text = readings.join("  ·  ");
      if (homeReadings.textContent !== text) homeReadings.textContent = text;
      homeReadings.hidden = !text;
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
    const readings = document.createElement("p");
    readings.dataset.familyReadings = "";
    section.append(readings);
    if (rail.temp || rail.condition || rail.wear) {
      const weather = document.createElement("strong");
      weather.textContent = "☀ " + [rail.temp, rail.condition].filter(Boolean).join(" · ");
      const wear = document.createElement("p");
      wear.textContent = rail.wear ? "Wear: " + rail.wear : "";
      section.append(weather, wear);
    }
    const today = document.createElement("h3");
    today.textContent = "▦ Today";
    section.append(today);
    const list = document.createElement("ul");
    Object.assign(list.style, { paddingLeft: "1.2em", margin: "0" });
    for (const event of (Array.isArray(rail.events) ? rail.events : []).slice(0, 12)) {
      const item = document.createElement("li");
      item.textContent = [event.time, event.title].filter(Boolean).join(" · ");
      Object.assign(item.style,{padding:".35em 0",borderBottom:"1px solid #60745f66"});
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
    if (document.querySelector("[data-display-alerts]")) {
      window.dispatchEvent(new CustomEvent("family-hq-display-status", { detail: value }));
    }
    expires = Date.now() + 75000;
    draw();
  };
  document.addEventListener("fullscreenchange", () => {
    if (!launcher && strip) (document.fullscreenElement || document.body).append(strip);
  });
  setInterval(draw, 1000);
})();
