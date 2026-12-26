(() => {
  const readings = document.querySelector("[data-display-readings]");
  const alerts = document.querySelector("[data-display-alerts]");
  if (!alerts || !readings) return;
  const endpoint = location.pathname.startsWith("/kiosk/") ? "/kiosk/api/display-status" : "/api/display-status";
  let snapshot, expires = 0, lastNative = 0, loading = false;

  function setText(element, values) {
    const text = values.join("  ·  ");
    if (element.textContent !== text) element.textContent = text;
    element.hidden = !text;
  }
  function draw() {
    const now = Date.now();
    const rail = now < expires ? snapshot?.rail : null;
    const messages = [...(rail?.sensors ?? [])];
    if (rail?.doorUntil > now) messages.push("Person at the door");
    if (rail?.announcement) messages.push(rail.announcement);
    if (rail && snapshot.leave > now - 60000 && snapshot.leave <= now + 20 * 60000) {
      const minutes = Math.ceil((snapshot.leave - now) / 60000);
      messages.push(minutes > 0 ? `Leave in ${minutes} min` : "Leave now");
    }
    setText(readings, rail?.readings ?? []);
    setText(alerts, messages);
  }
  function receive(value) {
    snapshot = value;
    expires = Date.now() + 75000;
    draw();
  }
  window.addEventListener("family-hq-display-status", ({ detail }) => {
    if (!detail?.rail) return;
    lastNative = Date.now();
    receive(detail);
  });
  async function refresh() {
    if (loading || document.hidden || Date.now() - lastNative < 75000) return;
    loading = true;
    const request = new AbortController();
    const deadline = setTimeout(() => request.abort(), 10000);
    try {
      const response = await fetch(endpoint, {signal: request.signal});
      if (response.ok) {
        const value = await response.json();
        if (Date.now() - lastNative >= 75000) receive(value);
      } else if (response.status === 401 || response.status === 403) receive(null);
    } catch {
      // The last snapshot remains visible until it expires.
    } finally {
      clearTimeout(deadline);
      loading = false;
    }
  }
  document.addEventListener("visibilitychange", refresh);
  refresh();
  setInterval(refresh, 15000);
  setInterval(draw, 1000);
})();
