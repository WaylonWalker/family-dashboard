const { test } = require("node:test");
const assert = require("node:assert/strict");
const { directional } = require("../deck-app/navigation.js");
const rect = (left, top, width = 40, height = 40) => ({ left, top, right: left + width, bottom: top + height });
const candidate = (element, left, top) => ({ element, rect: rect(left, top) });
test("directional navigation stays in the intended row", () => {
  const items = [candidate("left", 0, 100), candidate("diagonal", 150, 0), candidate("right", 220, 100)];
  assert.equal(directional(rect(100, 100), items, "right"), "right");
  assert.equal(directional(rect(100, 100), items, "left"), "left");
});
test("vertical navigation selects the nearest aligned candidate", () => {
  const items = [candidate("diagonal", 250, 140), candidate("below", 100, 200), candidate("above", 100, 0)];
  assert.equal(directional(rect(100, 100), items, "down"), "below");
  assert.equal(directional(rect(100, 100), items, "up"), "above");
});
test("no candidate on the requested side returns null for scrolling", () => {
  assert.equal(directional(rect(100, 100), [candidate("left", 0, 100)], "right"), null);
});
