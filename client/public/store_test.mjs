// A failed console.assert is a line on stderr and nothing more, and `make test`
// reads the exit code.
const said = console.assert;
console.assert = (ok, ...rest) => {
  if (!ok) process.exitCode = 1;
  said(ok, ...rest);
};

// A fake tab: the store only needs sessionStorage.
const bag = new Map();
globalThis.sessionStorage = {
  getItem: (k) => (bag.has(k) ? bag.get(k) : null),
  setItem: (k, v) => bag.set(k, v),
  removeItem: (k) => bag.delete(k),
};
Object.keys = ((original) => (target) => (target === globalThis.sessionStorage ? [...bag.keys()] : original(target)))(Object.keys);

const store = await import("./store.js");
const draws = [];
let fetches = 0;
const load = (value) => async () => { fetches++; return value; };
const draw = (value, stale) => draws.push(`${JSON.stringify(value)} stale=${stale}`);

// 1. First visit: nothing known, one draw of the fetched value.
await store.ensure("k", load({ a: 1 }), draw);
console.assert(draws.length === 1 && draws[0] === '{"a":1} stale=false', "first visit", draws);

// 2. Still on that page, refreshing: the answer has not changed and it is
//    already on screen, so nothing is drawn at all.
draws.length = 0;
await store.ensure("k", load({ a: 1 }), draw);
console.assert(draws.length === 0, "an unchanged answer already on screen is not redrawn", draws);

// 3. The answer moves: drawn once, with the new value.
draws.length = 0;
await store.ensure("k", load({ a: 2 }), draw);
console.assert(draws.length === 1 && draws[0] === '{"a":2} stale=false', "a changed answer is drawn", draws);

// 4. Navigating away throws the DOM out; coming back draws what is known
//    immediately, and does not draw again when the answer is the same.
draws.length = 0;
store.screenCleared();
await store.ensure("k", load({ a: 2 }), draw);
console.assert(draws.length === 1 && draws[0] === '{"a":2} stale=true',
  "a return visit paints from the store and stops there", draws);

// 5. And when it has moved while away: the known value first, then the new one.
draws.length = 0;
store.screenCleared();
await store.ensure("k", load({ a: 3 }), draw);
console.assert(draws.length === 2 && draws[1] === '{"a":3} stale=false',
  "a return visit corrects itself when the answer moved", draws);

// 6. Concurrent callers share one request.
fetches = 0;
store.forget("shared");
await Promise.all([
  store.ensure("shared", load({ b: 1 }), () => {}),
  store.ensure("shared", load({ b: 1 }), () => {}),
]);
console.assert(fetches === 1, "one fetch for concurrent callers", fetches);

// 6b. A save while the list is still on its way: the answer from before the save
//     is neither handed to the next caller nor drawn over it when it lands late.
const saves = [];
let land;
const slow = store.ensure("saved", () => new Promise((resolve) => { land = resolve; }), (value) => saves.push(value.row));
store.forget("saved");
await store.ensure("saved", async () => ({ row: "new" }), (value) => saves.push(value.row));
land({ row: "old" });
await slow;
console.assert(saves.join() === "new" && store.get("saved").row === "new",
  "a late answer from before a save is dropped", saves, store.get("saved"));

// 7. set() wakes subscribers only when something changed.
let woke = 0;
const off = store.subscribe("k", () => woke++);
store.set("k", { a: 3 });
console.assert(woke === 0, "an identical set wakes nobody", woke);
store.set("k", { a: 4 });
console.assert(woke === 1, "a real change wakes subscribers", woke);
off();

// 8. Cold start: a fresh module instance reads the mirror and knows it has
//    never been confirmed live.
const cold = await import("./store.js?cold=1");
console.assert(JSON.stringify(cold.get("k")) === '{"a":4}', "hydrated from sessionStorage", cold.get("k"));
console.assert(cold.freshness("k") === 0, "a hydrated value has never been confirmed live");

// 9. A restored backup: every key describes an instance that is gone, and the
//    mirror has to go with the memory or a reload would bring it all back.
store.set("k", { a: 5 });
store.forgetAll();
console.assert(store.get("k") === undefined, "forgetAll drops what is in memory", store.get("k"));
const afterRestore = await import("./store.js?cold=2");
console.assert(afterRestore.get("k") === undefined, "forgetAll drops the mirror too", afterRestore.get("k"));
let answer;
const late = store.ensure("late", () => new Promise((resolve) => { answer = resolve; }));
store.forgetAll();
answer({ from: "the old instance" });
await late;
console.assert(store.get("late") === undefined, "forgetAll drops an answer on its way", store.get("late"));

// 10. One place on the page, a different key for each choice made in it: an
//     environment's secrets, a window's figures. Going back to the choice before
//     draws it again, though its answer has not changed since it was last drawn.
const place = [];
const open = (key, value) => store.ensure(key, load(value), (drawn) => place.push(drawn), "place");
await open("place.a", "a");
await open("place.b", "b");
await open("place.a", "a");
console.assert(place.join() === "a,b,a", "going back to a choice draws it again", place);
await open("place.a", "a");
console.assert(place.join() === "a,b,a", "and refreshing it does not", place);

// 11. Two choices faster than the answers: the one that was left lands last, is
//     kept for next time, and is not drawn over the one that is open.
place.length = 0;
let landed;
const left = store.ensure("place.slow", () => new Promise((resolve) => { landed = resolve; }), (drawn) => place.push(drawn), "place");
await open("place.b", "b");
landed("slow");
await left;
console.assert(place.join() === "b" && store.get("place.slow") === "slow",
  "an answer for the choice that was left is not drawn", place, store.get("place.slow"));

// 12. A page emptied the place itself, so what was there has to be drawn again.
place.length = 0;
store.cleared?.("place");
await open("place.b", "b");
console.assert(place.join() === "b", "a place that was emptied is drawn again", place);

// 13. Forgetting a key forgets it wherever it was drawn.
place.length = 0;
store.forget("place.b");
await open("place.b", "b");
console.assert(place.join() === "b", "a forgotten key is drawn again", place);

// 14. The page went while its answer was on its way. That answer was drawn into
//     nothing, so the way back to the page still has everything to draw.
const visits = [];
let arrive;
const gone = store.ensure("visit", () => new Promise((resolve) => { arrive = resolve; }), () => {});
store.screenCleared();
arrive("v");
await gone;
await store.ensure("visit", load("v"), (drawn) => visits.push(drawn));
console.assert(visits.join() === "v", "an answer that missed its page is drawn on the way back", visits);

if (!process.exitCode) console.log("store: all checks passed");
