// Runs only in the hidden, authenticated status window.
document.addEventListener("DOMContentLoaded", () => {
  if (location.origin !== "https://family.waylonwalker.com" || location.pathname !== "/kiosk/deck-status") return;
  const data = document.body.dataset;
  const query = new URLSearchParams({
    sensor: String(data.deckStatus === "1" && data.sensor === "true"),
    leave: data.deckStatus === "1" ? data.leaveAt : "0",
    rail: data.deckStatus === "1" && data.rail?.length <= 8192 ? data.rail : "{}"
  });
  location.assign(location.origin + "/__family_hq_deck_alerts?" + query);
  setTimeout(() => location.reload(), 25000);
});
