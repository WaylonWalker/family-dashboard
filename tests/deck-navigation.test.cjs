const { test } = require("node:test");
const assert = require("node:assert/strict");
const { spawnSync } = require("node:child_process");
const { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } = require("node:fs");
const { tmpdir } = require("node:os");
const { join } = require("node:path");
const { pathToFileURL } = require("node:url");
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

const chromium = process.env.CHROMIUM || "/usr/bin/chromium";
const browserTest = (name, run) => test(name, { skip: !existsSync(chromium) && "Chromium unavailable" }, run);
const inputScript = readFileSync(require.resolve("../deck-app/navigation.js"), "utf8");

function checkPage(url, markup, run) {
  const directory = mkdtempSync(join(tmpdir(), "deck-navigation-"));
  const path = join(directory, "test.html");
  try {
    writeFileSync(path, `<!doctype html><meta charset="utf-8">${markup}<script>
      const locationStub = new URL(${JSON.stringify(url)});
      const routes = [];
      locationStub.assign = route => routes.push(route);
      const assert = (condition, message) => { if (!condition) throw new Error(message); };
      const byId = id => document.getElementById(id);
      const focused = id => assert(document.activeElement === byId(id), "Expected focus on " + id + ", got " + document.activeElement.id);
      const key = (key, options = {}) => !document.activeElement.dispatchEvent(new KeyboardEvent(
        "keydown", { key, bubbles: true, cancelable: true, ...options }));
      const result = document.createElement("pre");
      document.body.append(result);
      try {
        new Function("location", ${JSON.stringify(inputScript)})(locationStub);
        const input = window.__familyHQDeckInput;
        (${run})( { input, assert, byId, focused, key, routes } );
        result.textContent = "navigation passed";
      } catch (error) {
        result.textContent = error.stack;
      }
    </script>`);
    const result = spawnSync(chromium, [
      "--headless=new", "--no-sandbox", "--disable-gpu", "--no-first-run",
      "--user-data-dir=" + join(directory, "profile"), "--dump-dom", pathToFileURL(path).href
    ], { encoding: "utf8", timeout: 15000 });
    assert.ifError(result.error);
    assert.equal(result.status, 0, result.stderr);
    assert.equal(result.stdout.match(/<pre>([\s\S]*?)<\/pre>/)?.[1], "navigation passed");
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}

browserTest("Launcher keeps both controller and keyboard inside uninstall confirmation", () => {
  checkPage("tauri://localhost/", `
    <section id="settings"><button id="uninstall">Uninstall</button>
      <div id="uninstall-confirm" hidden><button id="cancel-uninstall">Cancel</button><button id="confirm-uninstall">Uninstall and close</button></div>
    </section>
    <footer><button id="update">Check for updates</button></footer>`,
  ({ input, assert, byId, focused, key }) => {
    let commits = 0;
    byId("uninstall").onclick = () => {
      byId("uninstall-confirm").hidden = false;
      byId("cancel-uninstall").focus();
    };
    byId("cancel-uninstall").onclick = () => {
      byId("uninstall-confirm").hidden = true;
      byId("uninstall").focus();
    };
    byId("confirm-uninstall").onclick = () => { commits++; };
    byId("uninstall").focus();
    input("activate");
    focused("cancel-uninstall");
    input("next");
    focused("confirm-uninstall");
    assert(key("Enter", { repeat: true }), "Held Enter should not confirm");
    assert(key("Tab"), "Tab should wrap to Cancel");
    focused("cancel-uninstall");
    input("back");
    focused("uninstall");
    assert(commits === 0 && byId("uninstall-confirm").hidden, "Back should cancel the confirmation");
  });
});

browserTest("Dashboard tabs and overlays keep focus and Back local", () => {
  checkPage("https://family.waylonwalker.com/kiosk", `
    <button id="settings-trigger">Settings</button>
    <div role="tablist"><button role="tab" id="weather">Weather</button><button role="tab" id="tasks" tabindex="-1">Tasks</button></div>
    <aside id="settings" role="dialog" aria-modal="true" style="position:relative;z-index:10" hidden>
      <button id="close-settings">Close settings</button><input id="name">
      <details><summary id="advanced">Advanced</summary><button id="reset">Reset</button></details>
    </aside>
    <section id="door-alert" role="dialog" aria-modal="true" style="position:relative;z-index:70" hidden>
      <button id="door-alert-close">Dismiss</button>
    </section>`, ({ input, assert, byId, focused, key, routes }) => {
    byId("weather").addEventListener("keydown", event => {
      if (event.key === "ArrowRight") {
        event.preventDefault();
        byId("tasks").focus();
      }
    });
    byId("weather").focus();
    input("right");
    focused("tasks");
    byId("close-settings").onclick = () => {
      byId("settings").hidden = true;
      byId("settings-trigger").focus();
    };
    byId("door-alert-close").onclick = () => { byId("door-alert").hidden = true; };
    byId("settings").hidden = false;
    byId("door-alert").hidden = false;
    input("activate");
    focused("door-alert-close");
    assert(key("Escape"), "Escape should close the upper dialog");
    assert(byId("door-alert").hidden && !byId("settings").hidden, "Settings should stay open");
    input("previous");
    focused("advanced");
    assert(key("Tab"), "Tab should wrap inside settings");
    focused("close-settings");
    input("next");
    focused("name");
    assert(!key("ArrowLeft"), "Text entry should retain native cursor movement");
    input("activate");
    const keyboard = document.activeElement.shadowRoot;
    assert(keyboard.activeElement.textContent === "1", "Keyboard should own focus");
    input("activate");
    assert(byId("name").value === "1", "Activate should enter the selected key");
    input("back");
    focused("name");
    input("back");
    focused("settings-trigger");
    assert(routes.length === 0, "Back should dismiss overlays before leaving");
  });
});

browserTest("Background TV gives the sidebar focus and resumes its transport shortcuts on Back", () => {
  checkPage("https://tv.wayl.one/kiosk", `
    <button id="outside">Outside</button>
    <aside id="family-rail" hidden><button id="dashboard">Dashboard</button><button id="close">Close panel</button></aside>`,
  ({ input, assert, byId, focused, routes }) => {
    const transport = [];
    window.addEventListener("family-hq-deck-tv-control", event => {
      const { action } = event.detail;
      if (action === "panel" || action === "back") {
        byId("family-rail").hidden = action === "back";
        byId(action === "back" ? "outside" : "dashboard").focus();
      } else {
        transport.push(action);
        if (["channeldown", "channelup", "guide"].includes(action)) event.preventDefault();
      }
    });
    byId("outside").focus();
    input("activate");
    input("panel");
    focused("dashboard");
    input("right");
    focused("close");
    input("menu");
    assert(document.activeElement.textContent === "Resume", "Menu should start on Resume");
    input("back");
    focused("close");
    input("back");
    focused("outside");
    input("left");
    input("previous");
    input("next");
    input("pan");
    assert(transport.join() === "playpause,left,channeldown,channelup,guide" && routes.length === 0,
      "Shoulder buttons tune channels and the right-stick click opens the guide");
  });
});

browserTest("Camera playback controls use controller focus and preserve keyboard shortcuts", () => {
  checkPage("https://family.waylonwalker.com/kiosk/cameras", `
    <section id="player"><div id="viewport"><video id="camera" tabindex="0"></video></div></section>
    <div id="transport"><button id="pause">Pause</button><button id="speed">Speed</button></div>`,
  ({ input, assert, byId, focused, key }) => {
    window.__familyHQDeckCameras = true;
    let changes = 0;
    window.addEventListener("family-hq-deck-camera-control", event => {
      if (event.detail.action !== "right") return;
      changes++;
      byId("camera").focus();
      event.preventDefault();
    });
    byId("pause").focus();
    input("right");
    focused("speed");
    assert(changes === 0, "Controller movement should stay in the transport");
    key("ArrowRight");
    focused("camera");
    input("right");
    assert(changes === 2, "Keyboard arrows and controller playback shortcuts should still change cameras");
  });
});
