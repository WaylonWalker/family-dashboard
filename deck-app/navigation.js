/* Shared keyboard/controller navigation for the local launcher and approved kiosks. */
(() => {
  "use strict";

  // Choose an element in the requested half-plane, preferring the same row/column.
  function directional(from, candidates, direction) {
    const vertical = direction === "up" || direction === "down";
    const sign = direction === "up" || direction === "left" ? -1 : 1;
    const center = (r, v) => v ? (r.top + r.bottom) / 2 : (r.left + r.right) / 2;
    let best = null, score = Infinity;
    for (const candidate of candidates) {
      const r = candidate.rect;
      const along = sign * (center(r, vertical) - center(from, vertical));
      if (along <= 1) continue;
      const cross = Math.abs(center(r, !vertical) - center(from, !vertical));
      const separated = vertical
        ? Math.max(0, r.left - from.right, from.left - r.right)
        : Math.max(0, r.top - from.bottom, from.top - r.bottom);
      const cost = along + cross * 0.5 + separated * 3;
      if (cost < score) { best = candidate.element; score = cost; }
    }
    return best;
  }

  if (typeof module !== "undefined" && module.exports) {
    module.exports = { directional };
    return;
  }
  const launcher = (location.protocol === "tauri:" && location.hostname === "localhost")
    || (["http:", "https:"].includes(location.protocol) && location.hostname === "tauri.localhost");
  const tv = location.origin === "https://tv.wayl.one" && location.pathname === "/kiosk";
  const kiosk = ["https://family.waylonwalker.com", "https://tv.wayl.one"].includes(location.origin);
  if (window !== window.top || (!launcher && !kiosk) || window.__familyHQDeckInput) return;

  const selector = "a[href],button,input:not([type=hidden]),select,textarea,summary,[contenteditable=true],[tabindex],[role=button],[role=link],[role=checkbox],[role=menuitem]";
  const textInput = el => el && (
    el.matches("textarea,[contenteditable=true]") ||
    (el.matches("input") && ["text","search","url","tel","email","password","number"].includes(el.type))
  );
  let keyboard = null;
  let menu = null;
  let updateStatus = "";
  let checkingUpdate = false;
  window.__familyHQDeckUpdateStatus = (status) => {
    const messages = {
      ready: "Update ready. Reopen Family HQ Deck to apply it.",
      current: "No newer release available.",
      failed: "Could not check for updates. Check your connection and try again."
    };
    if (!Object.hasOwn(messages, status)) return;
    checkingUpdate = false;
    updateStatus = messages[status];
    const message = menu?.querySelector("[role=status]");
    if (message) message.textContent = updateStatus;
    const button = menu?.querySelector("[data-deck-update]");
    if (button) button.removeAttribute("aria-busy");
  };
  let highlighted = null;

  function active() {
    return keyboard ? keyboard.root.activeElement : document.activeElement;
  }
  function tvPanel() {
    return document.querySelector("#family-rail:not([hidden])");
  }
  function visible(el) {
    if (!el?.isConnected || el.closest("[hidden],[inert],[aria-hidden=true]")) return false;
    const details = el.closest("details:not([open])");
    if (details && !details.querySelector(":scope > summary")?.contains(el)) return false;
    const box = el.getBoundingClientRect();
    const style = getComputedStyle(el);
    return box.width > 0 && box.height > 0 && style.visibility === "visible" &&
      style.display !== "none" && Number(style.opacity) !== 0;
  }
  function pageDialog() {
    const native = [...document.querySelectorAll("dialog:modal")].filter(dialog => dialog !== menu);
    if (native.length) return native.at(-1);
    // A door alert can interrupt the display settings drawer.
    return [...document.querySelectorAll('[aria-modal="true"]:is([role="dialog"],[role="alertdialog"]),#uninstall-confirm')]
      .filter(visible)
      .sort((a, b) => (Number(getComputedStyle(a).zIndex) || 0) - (Number(getComputedStyle(b).zIndex) || 0))
      .at(-1);
  }
  function scope() {
    return keyboard?.root || menu || pageDialog() || tvPanel() ||
      document.querySelector("#remote-camera-overlay:not([hidden])") || document;
  }
  function candidates(root = scope()) {
    return [...root.querySelectorAll(selector)].filter(el => visible(el) &&
      !el.closest(":disabled,[aria-disabled=true]") &&
      (el === active() && el.matches('[role="tab"]') || el.tabIndex >= 0 ||
        (!el.hasAttribute("tabindex") && (el.isContentEditable || el.matches("summary")))));
  }
  function clearHighlight() {
    if (highlighted) {
      highlighted.el.style.outline = highlighted.outline;
      highlighted.el.style.outlineOffset = highlighted.offset;
      highlighted = null;
    }
  }
  function highlight(el) {
    if (highlighted?.el === el) return;
    clearHighlight();
    highlighted = { el, outline: el.style.outline, offset: el.style.outlineOffset };
    el.style.outline = "3px solid #60a5fa";
    el.style.outlineOffset = el.closest("#grid,#viewport") ? "-3px" : "3px";
  }
  function focus(el) {
    if (!el) return;
    el.focus({ preventScroll: true });
    if (active() !== el) return;
    highlight(el);
    el.scrollIntoView({ block: "nearest", inline: "nearest" });
  }
  document.addEventListener("pointerdown", clearHighlight, true);
  document.addEventListener("focusin", () => {
    if (highlighted && active() !== highlighted.el) clearHighlight();
  });

  function scroll(direction, root) {
    const vertical = direction === "up" || direction === "down";
    const amount = direction === "up" || direction === "left" ? -140 : 140;
    let el = root.contains(active()) ? active() : root;
    while (el && el !== document && el !== document.body) {
      if (el === keyboard?.root) el = keyboard.host;
      const style = getComputedStyle(el);
      const extent = vertical ? el.scrollHeight - el.clientHeight : el.scrollWidth - el.clientWidth;
      const at = vertical ? el.scrollTop : el.scrollLeft;
      if (["auto", "scroll"].includes(vertical ? style.overflowY : style.overflowX)
        && extent > 1 && (amount < 0 ? at > 0 : at < extent - 1)) {
        el.scrollBy(vertical ? { top: amount } : { left: amount });
        return;
      }
      if (el === root || el === keyboard?.host) return;
      el = el.parentNode;
    }
    if (root === document) window.scrollBy(vertical ? { top: amount } : { left: amount });
  }
  function change(el) {
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
  }
  let lastTile;
  function move(direction, root) {
    const items = candidates(root);
    const current = active();
    if (!items.includes(current)) { focus(items[0]); return; }
    if (launcher && root === document && document.querySelector("#settings").hidden) {
      if (current.matches("[data-mode]") && direction === "down") {
        lastTile = current;
        focus(document.querySelector("#update"));
        return;
      }
      if (current.closest("footer") && direction === "up") {
        focus(lastTile || document.querySelector("[data-mode]"));
        return;
      }
    }
    if (["left", "right"].includes(direction) && current.matches('[role="tab"]')) {
      const key = direction === "left" ? "ArrowLeft" : "ArrowRight";
      if (!current.dispatchEvent(new KeyboardEvent("keydown", { key, cancelable: true }))) return;
    }
    if (current.matches("select,input[type=range]") && ["left", "right"].includes(direction)) {
      const delta = direction === "left" ? -1 : 1;
      if (current.matches("select")) {
        let next = current.selectedIndex + delta;
        while (current.options[next]?.matches(":disabled")) next += delta;
        if (!current.options[next]) return;
        current.selectedIndex = next;
      } else if (delta < 0) current.stepDown(); else current.stepUp();
      change(current);
      return;
    }
    const next = directional(current.getBoundingClientRect(), items
      .filter(el => el !== current).map(el => ({ element: el, rect: el.getBoundingClientRect() })), direction);
    if (next) focus(next);
    else scroll(direction, root);
  }
  function sequential(delta, root) {
    const items = candidates(root);
    if (!items.length) return;
    const i = items.indexOf(active());
    focus(items[i < 0 ? (delta > 0 ? 0 : items.length - 1) : (i + delta + items.length) % items.length]);
  }

  function closeKeyboard(restore = true) {
    if (!keyboard) return;
    const { host, target } = keyboard;
    clearHighlight();
    keyboard = null;
    host.remove();
    if (restore && visible(target)) focus(target);
  }
  function insert(target, value) {
    if (!target.isConnected || target.readOnly || target.disabled) return;
    if (target.isContentEditable) {
      const key = active();
      target.focus();
      try {
        const selection = window.getSelection();
        if (keyboard.range && target.contains(keyboard.range.commonAncestorContainer)) {
          selection.removeAllRanges();
          selection.addRange(keyboard.range);
        }
        document.execCommand(value === "⌫" ? "delete" : "insertText", false, value === "⌫" ? null : value);
        keyboard.range = selection.rangeCount ? selection.getRangeAt(0).cloneRange() : null;
      } finally {
        focus(key);
      }
      return;
    }
    let start = target.selectionStart ?? target.value.length;
    let end = target.selectionEnd ?? start;
    if (value === "⌫" && start === end) {
      // Delete a Unicode code point rather than leaving half a surrogate pair.
      start -= [...target.value.slice(0, start)].at(-1)?.length ?? 0;
    }
    const replacement = value === "⌫" ? "" : value;
    const next = target.value.slice(0, start) + replacement + target.value.slice(end);
    if (target.maxLength >= 0 && next.length > target.maxLength) return;
    const setter = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(target), "value")?.set;
    if (setter) setter.call(target, next);
    else target.value = next;
    try { target.setSelectionRange(start + replacement.length, start + replacement.length); } catch {}
    change(target);
  }
  function openKeyboard(target) {
    if (keyboard || !textInput(target) || target.readOnly || target.disabled || !document.body) return;
    const owner = pageDialog();
    const host = document.createElement("div");
    Object.assign(host.style, { position: "fixed", zIndex: "2147483647", inset: "0",
      background: "#000a", display: "grid", alignItems: "end", padding: "12px", overflow: "auto" });
    const root = host.attachShadow({ mode: "open" });
    const panel = document.createElement("div");
    panel.setAttribute("role", "dialog");
    panel.setAttribute("aria-modal", "true");
    panel.setAttribute("aria-label", "On-screen keyboard");
    Object.assign(panel.style, { background: "#182538", color: "#fff", padding: "12px",
      borderRadius: "12px", width: "min(100%, 850px)", margin: "0 auto",
      boxSizing: "border-box", font: "18px system-ui", boxShadow: "0 0 24px #000b" });
    const heading = document.createElement("div");
    heading.textContent = "On-screen keyboard · B / Esc to close";
    heading.style.marginBottom = "8px";
    panel.append(heading);
    root.append(panel);
    const selection = window.getSelection();
    const range = target.isContentEditable && selection?.rangeCount &&
      target.contains(selection.getRangeAt(0).commonAncestorContainer)
      ? selection.getRangeAt(0).cloneRange() : null;
    keyboard = { host, root, target, owner, upper: false, range };
    function addRow(values) {
      const row = document.createElement("div");
      Object.assign(row.style, { display: "flex", gap: "5px", margin: "5px 0" });
      for (const value of values) {
        const key = document.createElement("button");
        key.type = "button";
        key.dataset.key = value;
        key.textContent = value === " " ? "Space" : value;
        Object.assign(key.style, { flex: value === " " ? "4" : "1", minWidth: "0",
          height: "42px", background: "#334155", border: "1px solid #64748b",
          color: "#fff", borderRadius: "6px", font: "inherit", cursor: "pointer" });
        key.addEventListener("click", () => {
          if (value === "Done") closeKeyboard();
          else if (value === "Shift") {
            keyboard.upper = !keyboard.upper;
            for (const other of root.querySelectorAll("[data-key]"))
              if (/^[a-z]$/.test(other.dataset.key)) other.textContent = keyboard.upper ? other.dataset.key.toUpperCase() : other.dataset.key;
          } else insert(target, keyboard.upper ? value.toUpperCase() : value);
        });
        row.append(key);
      }
      panel.append(row);
    }
    addRow([...("1234567890")]);
    addRow([...("qwertyuiop")]);
    addRow([...("asdfghjkl")]);
    addRow([...("zxcvbnm")]);
    addRow(["@", ".", "-", "_", "+", "/", ":", "?", "!", "#"]);
    addRow(["$", "%", "^", "&", "*", "(", ")", "=", "'", '"']);
    addRow(["[", "]", "{", "}", ";", ",", "\\", "|", "<", ">"]);
    addRow(["Shift", " ", "⌫", "Done"]);
    (target.closest("dialog:modal") || document.fullscreenElement || document.body).append(host);
    focus(root.querySelector("button"));
  }
  function activate(root) {
    const current = active();
    const items = candidates(root);
    if (!items.includes(current)) { focus(items[0]); return; }
    if (textInput(current)) { openKeyboard(current); return; }
    // Native click semantics for buttons, links, checkboxes, etc.
    current.click();
  }
  function playPause() {
    const media = [...document.querySelectorAll("video,audio")];
    const player = media.find(el => !el.paused && !el.ended)
      || media.find(el => el.readyState > 0);
    if (player) {
      if (!player.paused) player.pause();
      else player.play().catch(() => {});
    }
  }
  function closeMenu() {
    if (!menu) return;
    const dialog = menu;
    menu = null;
    if (dialog.open) dialog.close();
    dialog.remove();
  }
  function toggleMenu() {
    if ((!kiosk && !launcher) || !document.body) return;
    if (keyboard) closeKeyboard();
    if (menu) { closeMenu(); return; }
    const dialog = document.createElement("dialog");
    dialog.setAttribute("aria-labelledby", "family-deck-menu-title");
    Object.assign(dialog.style, {
      background: "var(--deck-panel, var(--tv-surface, var(--surface, #24272c)))",
      color: "var(--deck-ink, var(--tv-ink, var(--ink, #f2f3f5)))",
      border: "1px solid var(--deck-line, var(--tv-line, var(--line, #51565f)))",
      borderRadius: "12px", padding: "clamp(14px, 3vh, 24px)", width: "min(88vw, 416px)",
      maxHeight: "86vh", overflow: "auto", boxSizing: "border-box",
      font: "16px/1.35 system-ui", boxShadow: "0 0 0 100vmax #0009"
    });
    const title = document.createElement("h2");
    title.id = "family-deck-menu-title";
    title.textContent = "Family HQ Deck";
    Object.assign(title.style, { margin: 0, fontSize: "1.35em", letterSpacing: "-.03em" });
    dialog.append(title);
    const version = document.createElement("p");
    version.textContent = `Version ${window.__familyHQDeckVersion || document.querySelector("#version")?.textContent.replace(/^Version /, "") || "unavailable"}`;
    Object.assign(version.style, { margin: "3px 0 12px", fontSize: ".8em", color: "var(--deck-muted, var(--tv-muted, var(--muted, #aeb4bd)))" });
    dialog.append(version);
    const brief = window.__familyHQDeckTVBrief;
    if (brief?.until > Date.now() && brief.alert) {
      const alert = document.createElement("p");
      alert.textContent = brief.alert;
      dialog.append(alert);
    }
    const options = launcher ? [["Resume", closeMenu]] : [
      ["Resume", closeMenu],
      [location.hostname === "tv.wayl.one" ? "Switch to Family HQ" : "Switch to Background TV",
        () => location.assign(location.origin + "/__family_hq_deck_switch")],
      ...(!window.__familyHQDeckCameras ? [["Cameras", () => location.assign(location.origin + "/__family_hq_deck_cameras")]] : []),
      ["Start menu", () => location.assign(location.origin + "/__family_hq_deck_back")]
    ];
    options.push(["◉ Alerts & events", () => {
      closeMenu();
      if (tv) window.dispatchEvent(new CustomEvent("family-hq-deck-tv-control", {detail:{action:"panel"}}));
      else if (!tvPanel()) window.__familyHQDeckSidebar?.();
    }]);
    let confirmExit = false;
    const exitLabel = "⏻ Exit Family HQ Deck";
    options.push([exitLabel, event => {
      if (!confirmExit) {
        confirmExit = true;
        event.currentTarget.textContent = "⏻ Confirm exit";
        return;
      }
      if (launcher) window.__TAURI__.core.invoke("exit_deck").catch(() => {});
      else location.assign(location.origin + "/__family_hq_deck_exit");
    }]);
    for (const [label, choose] of options) {
      const button = document.createElement("button");
      button.type = "button";
      button.textContent = label;
      Object.assign(button.style, {
        display: "block", width: "100%", minHeight: "42px", marginTop: "6px",
        background: "var(--deck-raised, var(--tv-raised, var(--soft, #33373f)))",
        color: "inherit", border: "1px solid var(--deck-line, var(--tv-line, var(--line, #51565f)))",
        borderRadius: "7px", padding: "7px 12px", textAlign: "left", font: "inherit"
      });
      button.addEventListener("click", choose);
      if (label === exitLabel) button.addEventListener("blur", () => {
        confirmExit = false;
        button.textContent = exitLabel;
      });
      dialog.append(button);
    }
    const update = document.createElement("button");
    update.type = "button";
    update.dataset.deckUpdate = "";
    update.textContent = "↻ Check for updates";
    update.setAttribute("aria-busy", String(checkingUpdate));
    update.style.cssText = dialog.querySelector("button").style.cssText;
    const message = document.createElement("p");
    message.setAttribute("role", "status");
    message.textContent = updateStatus;
    message.style.margin = "0";
    update.addEventListener("click", async () => {
      if (checkingUpdate) return;
      checkingUpdate = true;
      update.setAttribute("aria-busy", "true");
      updateStatus = "Checking for updates…";
      message.textContent = updateStatus;
      if (!launcher) {
        location.assign(location.origin + "/__family_hq_deck_update");
        return;
      }
      try {
        updateStatus = await window.__TAURI__.core.invoke("check_update");
      } catch (error) {
        updateStatus = String(error);
      } finally {
        checkingUpdate = false;
        update.removeAttribute("aria-busy");
        message.textContent = updateStatus;
      }
    });
    dialog.insertBefore(update, dialog.querySelector("button").nextSibling);
    update.after(message);

    const changelog = document.createElement("details");
    const summary = document.createElement("summary");
    summary.textContent = "Changelog";
    changelog.append(summary);
    const releases = [
      ["0.1.13", "Quieter surfaces, matching menu colors, and Steam artwork repair."],
      ["0.1.12", "Steam artwork, shared house alerts, and more consistent controller focus."],
      ["0.1.11", "DualSense positions, vim-style navigation and a single visible app window."],
      ["0.1.10", "Named sensor alerts on Deck home and Background TV."],
      ["0.1.9", "Trackpad pan, camera cycling, and quick menu with alerts, events and exit."],
      ["0.1.8", "Camera activity, history grids, shared sidebar, zoom, and playback speed."],
      ["0.1.7", "Faster Frigate review, tighter camera layouts, and dark startup."],
      ["0.1.6", "Dedicated camera history and weather and events in the TV sidebar."],
      ["0.1.5", "Put update checks on Home and near the top of the quick menu. Improved controller back and focus."],
      ["0.1.4", "Added TV transport controls, Cameras, and shared sensor and departure alerts."],
      ["0.1.3", "Added the kiosk menu, direct app switching, and in-app update checks."],
      ["0.1.2", "Added the launcher version, shared palettes, and darker kiosk loading screens."],
      ["0.1.1", "Fixed reopening a paired Background TV kiosk."]
    ];
    const notes = document.createElement("ul");
    for (const [version, change] of releases) {
      const entry = document.createElement("li");
      entry.textContent = `${version} — ${change}`;
      notes.append(entry);
    }
    changelog.append(notes);
    dialog.append(changelog);
    dialog.addEventListener("close", () => {
      if (menu === dialog) closeMenu();
    }, { once: true });
    document.body.append(dialog);
    menu = dialog;
    dialog.showModal();
    focus(dialog.querySelector("button"));
  }
  function back(dialog) {
    if (keyboard) { closeKeyboard(); return; }
    if (menu) { closeMenu(); return; }
    if (dialog) {
      const close = dialog.querySelector("#door-alert-close,#close-settings,#close-appearance,#cancel-uninstall");
      if (visible(close)) close.click();
      else if (dialog.matches("dialog:modal") && dialog.dispatchEvent(new Event("cancel", { cancelable: true }))) dialog.close();
      return;
    }
    if (tvPanel() && !tv) { window.__familyHQDeckSidebar?.(); return; }
    if (launcher) window.__familyHQDeckLauncherBack?.();
    else if (kiosk) location.assign(location.origin + "/__family_hq_deck_back");
  }
  const directions = ["up", "down", "left", "right"];
  function action(name, strength, fromKeyboard = false) {
    const dialog = pageDialog();
    if (keyboard && (!visible(keyboard.target) || dialog !== keyboard.owner)) closeKeyboard(false);
    const root = scope();
    const panel = tvPanel();
    const camera = window.__familyHQDeckCameras;
    // Camera transport shortcuts still apply to playback. Focused controls use
    // ordinary spatial navigation when driven by the controller.
    const movingInControls = camera && !fromKeyboard && directions.includes(name) &&
      document.querySelector("#player:not([hidden])") &&
      active()?.closest("header,#transport");
    if (camera && !menu && !keyboard && !dialog && !panel && !movingInControls &&
        !window.dispatchEvent(new CustomEvent("family-hq-deck-camera-control", { cancelable: true, detail: { action: name, strength } }))) return;
    if (tv && !fromKeyboard && !menu && !keyboard && !panel) {
      const tune = { previous: "channeldown", next: "channelup", pan: "guide" }[name];
      const canTune = !dialog || (dialog.id === "channel-guide" && name === "pan");
      if (tune && canTune && !window.dispatchEvent(new CustomEvent("family-hq-deck-tv-control", {
        cancelable: true, detail: { action: tune, strength }
      }))) return;
    }
    if (tv && !menu && !keyboard && !dialog && (name === "panel" || (name === "back" && panel) ||
        (!panel && ["activate", "playpause", "mute", ...directions, "scrubleft", "scrubright"].includes(name)))) {
      window.dispatchEvent(new CustomEvent("family-hq-deck-tv-control", {
        cancelable: true, detail: { action: name === "activate" ? "playpause" : name, strength }
      }));
      return;
    }
    if (name === "panel") {
      if (!menu && !keyboard && !dialog) window.__familyHQDeckSidebar?.();
      return;
    }
    if (directions.includes(name)) move(name, root);
    else if (["scrollup","scrolldown","scrollleft","scrollright"].includes(name)) scroll(name.slice(6), root);
    else if (name === "activate") activate(root);
    else if (name === "back") back(dialog);
    else if (name === "menu" && !dialog) toggleMenu();
    else if (name === "previous") sequential(-1, root);
    else if (name === "next") sequential(1, root);
    else if (name === "keyboard" && !menu) {
      if (keyboard) closeKeyboard();
      else if (textInput(active()) && candidates(root).includes(active())) openKeyboard(active());
      else if (!dialog) toggleMenu();
    }
    else if (name === "playpause" && root === document) playPause();
  }
  function input(name, strength = 1, fromKeyboard = false) {
    const previous = active();
    action(name, strength, fromKeyboard);
    const current = active();
    if (current !== previous && candidates().includes(current)) highlight(current);
  }
  window.__familyHQDeckInput = input;
  // Keep keyboard handling inside the same overlay as controller input, even
  // when a page's own focus trap is also listening for Escape and Tab.
  document.addEventListener("keydown", event => {
    if (event.defaultPrevented || event.ctrlKey || event.altKey || event.metaKey || event.isComposing) return;
    const root = scope();
    if (root === document) return;
    let name;
    if (event.key === "Escape") name = "back";
    else if (event.key === "Tab") name = event.shiftKey ? "previous" : "next";
    else if (["Enter", " "].includes(event.key) && !root.contains(active())) name = "activate";
    else if (event.repeat && ["Enter", " "].includes(event.key) && active()?.matches("button,summary,a[href]")) {
      event.preventDefault();
    }
    if (!name) return;
    event.preventDefault();
    event.stopImmediatePropagation();
    if (!event.repeat || !["activate", "back"].includes(name)) input(name, 1, true);
  }, true);
  document.addEventListener("keydown", event => {
    if (event.defaultPrevented || event.ctrlKey || event.altKey || event.metaKey || event.isComposing) return;
    const current = active();
    let name;
    if (event.key === "Escape") name = "back";
    else if (event.key === "F1") name = "menu";
    else if (event.key === "F2") name = "keyboard";
    else if (event.key === "F3") name = "panel";
    else if (event.key === "MediaPlayPause" || (tv && (event.key === "Enter" || event.key === " ") && scope() === document)) name = "playpause";
    else if (tv && !textInput(current) && event.key.toLowerCase() === "m") name = "mute";
    else if (!keyboard && !textInput(current) && ["h","j","k","l"].includes(event.key))
      name = {h:"left", j:"down", k:"up", l:"right"}[event.key];
    else if (window.__familyHQDeckCameras && scope() === document && !textInput(current) && event.key === "v") name = "keyboard";
    else if (event.key.startsWith("Arrow") && (keyboard ||
      !current?.matches("input, textarea, select, [contenteditable=true]"))) name = event.key.slice(5).toLowerCase();
    else if (event.key === "Enter" && !candidates().includes(current) && !textInput(current)) name = "activate";
    if (!name || (event.repeat && ["back","menu","panel","keyboard","playpause"].includes(name))) return;
    event.preventDefault();
    input(name, 1, true);
  });
})();
