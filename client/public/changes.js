// What on this page is out of date.
//
// The pages used to read once, when somebody arrived, and then again only if
// the telemetry tick covered them. So a machine watched in one tab was missing
// from the other, a member invited on a phone was missing from the laptop, and
// the answer to "did that work" was the reload button.
//
// The server keeps a number per area (internal/changes) and counts it up when
// something there is written. This asks for the numbers on the tick, and says
// which areas moved since it last asked. guard.js reads those again and nothing
// else: a page about something nobody touched is not read at all.
//
// What moved is not always read at once. Redrawing a list under somebody who is
// typing in it, or has a menu open on one of its rows, is worse than its being
// ten seconds old, so it is held until they have finished.

import { qs, qsa, request } from "./core.js";

let seen = null;
// What moved and has not been read again yet.
const held = new Set();

// moved compares two answers. Exported for its tests, which is where the rules
// are written down.
export function moved(before, now) {
  if (!before) return [];
  // The server restarted. Its numbers start over, so they say nothing about
  // these, and anything may have happened in between.
  if (before.boot !== now.boot) return ["all"];
  return Object.keys(now.areas).filter((area) => now.areas[area] !== before.areas[area]);
}

// changed answers with the areas to read again now, and keeps the rest.
export async function changed() {
  let now;
  try {
    now = await request("/api/changes");
  } catch {
    // Not knowing is not a reason to stop the page doing the rest of its tick.
    return new Set();
  }
  for (const area of moved(seen, now)) held.add(area);
  seen = now;
  if (!held.size || busy()) return new Set();
  const ready = new Set(held);
  held.clear();
  return ready;
}

// A page that has just been mounted reads everything it draws, so there is
// nothing left over from the page before it.
export function readEverything() {
  held.clear();
  edited.clear();
}

// Fields somebody has changed and not saved, with what was in them before, and
// what was in every field somebody has been in.
const edited = new Map();
const found = new WeakMap();

const field = "input, textarea, select, [contenteditable]";
const typed = "input:not([type=checkbox], [type=radio], [type=button], [type=submit]), textarea, select, [contenteditable]";

// The controls that choose what a page shows. What is in one of them is not work
// anybody can lose, and most of them are never put back to how they were.
const choosing = "[data-filter], [data-analytics-range], [data-secret-workspaces], [data-compare-picker], [data-tag-filter], [data-template-search], [data-select-all], [data-findings-range], [data-ask-words], [data-panel-words]";

function busy() {
  const focused = document.activeElement;
  if (focused?.matches?.(typed) && !focused.matches(choosing)) return true;
  if (qsa("[data-menu]").some((menu) => menu.matches(":popover-open"))) return true;
  if (qs("dialog[open] form[data-touched]")) return true;
  for (const [control, was] of edited) {
    if (!control.isConnected || valueOf(control) === was) edited.delete(control);
  }
  return edited.size > 0;
}

const ticks = (control) => control.matches("[type=checkbox], [type=radio]");
const valueOf = (control) => (ticks(control) ? control.checked : control.value ?? control.textContent);

document.addEventListener("focusin", (event) => {
  if (event.target.matches?.(field) && !found.has(event.target)) found.set(event.target, valueOf(event.target));
}, true);

for (const kind of ["input", "change"]) {
  document.addEventListener(kind, (event) => {
    const control = event.target;
    if (!control.matches?.(field) || control.matches(choosing) || edited.has(control)) return;
    // A tick is made by a press that may never have focused the box, and what it
    // was before is not a mystery.
    if (ticks(control)) edited.set(control, !control.checked);
    else if (found.has(control)) edited.set(control, found.get(control));
  }, true);
}

// A save took what was in the form with it: its fields are not unsaved work any
// more, whether or not the page draws them again.
document.addEventListener("guard:written", () => {
  for (const control of edited.keys()) found.set(control, valueOf(control));
  edited.clear();
});
