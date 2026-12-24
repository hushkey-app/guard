// What makes a page read something again, and what makes it wait. The rules, not
// the drawing: a document with only the parts changes.js looks at.
//
// Run with: node client/public/changes_test.mjs
import assert from "node:assert/strict";

const handlers = new Map();
const page = { activeElement: null, menus: [], touchedForm: null };
globalThis.document = {
  get activeElement() { return page.activeElement; },
  querySelector: () => page.touchedForm,
  querySelectorAll: () => page.menus,
  addEventListener: (kind, handler) => handlers.set(kind, [...(handlers.get(kind) || []), handler]),
};
const fire = (kind, target) => { for (const handler of handlers.get(kind) || []) handler({ target }); };

// A control that answers the selectors changes.js asks about. `chooses` is one
// that only decides what the page shows.
const control = ({ value = "", type = "text", checked = false, chooses = false } = {}) => ({
  value, checked, isConnected: true,
  matches(selector) {
    if (selector.startsWith("[data-filter]")) return chooses;
    if (selector === "[type=checkbox], [type=radio]") return type === "checkbox";
    if (selector.startsWith("input:not(")) return type !== "checkbox";
    return true;
  },
});

let answer = { boot: "1", areas: {} };
globalThis.fetch = async (path) => {
  assert.equal(path, "/api/changes");
  if (!answer) throw new TypeError("network");
  return { ok: true, status: 200, json: async () => structuredClone(answer) };
};

const { moved, changed, readEverything } = await import("./changes.js");
const wrote = (area) => { answer.areas[area] = (answer.areas[area] || 0) + 1; };
const areas = async () => [...await changed()].sort();

// --- what moved
assert.deepEqual(moved(null, answer), [], "the first answer is where counting starts");
assert.deepEqual(moved({ boot: "1", areas: { a: 1, b: 2 } }, { boot: "1", areas: { a: 1, b: 3, c: 1 } }), ["b", "c"]);
assert.deepEqual(moved({ boot: "1", areas: { a: 5 } }, { boot: "2", areas: { a: 5 } }), ["all"],
  "the same numbers from a server that restarted say nothing");

// --- read once, and only what moved
assert.deepEqual(await areas(), []);
wrote("cluster");
assert.deepEqual(await areas(), ["cluster"]);
assert.deepEqual(await areas(), [], "read again, and then left alone");

// --- held while somebody is in the middle of something, never dropped
const field = control({ value: "80" });
page.activeElement = field;
fire("focusin", field);
wrote("members");
assert.deepEqual(await areas(), [], "a list was redrawn under somebody typing");
wrote("cluster");
assert.deepEqual(await areas(), []);
page.activeElement = null;
assert.deepEqual(await areas(), ["cluster", "members"], "what moved meanwhile was forgotten");

page.menus = [{ matches: () => true }];
wrote("cluster");
assert.deepEqual(await areas(), [], "a row was redrawn under its own menu");
page.menus = [];
assert.deepEqual(await areas(), ["cluster"]);

page.touchedForm = {};
wrote("deploy");
assert.deepEqual(await areas(), [], "a wizard half filled in was read again behind itself");
page.touchedForm = null;
assert.deepEqual(await areas(), ["deploy"]);

// --- typed, left, and not saved
field.value = "90";
fire("input", field);
wrote("cluster");
assert.deepEqual(await areas(), [], "an unsaved threshold was thrown away");
field.value = "80";
assert.deepEqual(await areas(), ["cluster"], "put back as it was is not unsaved");

field.value = "95";
fire("input", field);
wrote("cluster");
assert.deepEqual(await areas(), []);
fire("guard:written", null);
assert.deepEqual(await areas(), ["cluster"], "saved, and still treated as unsaved");

const tick = control({ type: "checkbox", checked: true });
fire("change", tick);
wrote("cluster");
assert.deepEqual(await areas(), [], "an unsaved tick was undone");
tick.isConnected = false;
assert.deepEqual(await areas(), ["cluster"], "a field that is gone held the page up");

// --- choosing what to look at is not work
const filter = control({ value: "all", chooses: true });
page.activeElement = filter;
fire("focusin", filter);
filter.value = "api";
fire("change", filter);
wrote("cluster");
assert.deepEqual(await areas(), ["cluster"], "a filter somebody set froze the page");
page.activeElement = null;

// --- a page that has just been mounted read it all
page.activeElement = field;
wrote("cluster");
await changed();
readEverything();
page.activeElement = null;
assert.deepEqual(await areas(), []);

// --- the server not answering is not a change, and not an error either
answer = null;
assert.deepEqual(await areas(), []);
answer = { boot: "2", areas: {} };
assert.deepEqual(await areas(), ["all"]);

console.log("ok — what moved is read again once, and not while somebody is in the middle of something");
