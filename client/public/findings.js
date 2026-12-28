// Worth a look: what guard found different about the last stretch of telemetry.
//
// The comparing is the server's (internal/telemetry/findings.go) and no model is
// asked, so this is here with nothing connected and nothing to pay. It draws in
// two places: the overview's card, and a strip above each signal's list with the
// ones that lead there.

import { el, qs, qsa, request } from "./core.js";
import { cleared, ensure } from "./store.js";

const rangeKey = "guard.findings.range";
const spoken = { "15m": "15 minutes", "1h": "hour", "6h": "6 hours", "24h": "day" };
// The tick is three seconds and this compares two whole windows. What it finds
// does not change that fast.
const pace = 20_000;
const readAt = new Map();

const range = () => localStorage.getItem(rangeKey) || "1h";

export async function refreshFindings(now = false) {
  const card = qs("[data-findings]");
  const strip = qs("[data-finding-strip]");
  if (!card && !strip) return;
  const window = card ? range() : "1h";
  const select = qs("[data-findings-range]");
  if (select) select.value = window;
  if (!now && Date.now() - (readAt.get(window) || 0) < pace) return;
  readAt.set(window, Date.now());
  try {
    // One key per place as well as per window, because the two draw differently.
    const place = `findings.${card ? "card" : strip.dataset.findingStrip}`;
    await ensure(`${place}.${window}`, () => request(`/api/findings?range=${window}`), card ? drawCard : drawStrip, place);
  } catch (failure) {
    if (card && !qs("[data-finding]", card)) card.replaceChildren(note(failure.message));
  }
}

const note = (words) => el("li", "px-4 py-5 text-sm text-muted-foreground", words);

function drawCard(found) {
  const card = qs("[data-findings]");
  if (!card || found.range !== range()) return;
  if (found.items.length) return card.replaceChildren(...found.items.map(row));
  card.replaceChildren(note(found.compared
    ? `Nothing stands out. The last ${spoken[found.range]} looks like the ${spoken[found.range]} before it.`
    : `Not enough telemetry yet. Guard needs the ${spoken[found.range]} before this one to compare with.`));
}

// Somebody who has narrowed the list is already looking at something.
const narrowed = () => ["service", "severity", "name", "group", "q", "rum_path"].some((key) => new URLSearchParams(location.search).get(key));

function drawStrip(found) {
  const strip = qs("[data-finding-strip]");
  if (!strip) return;
  const here = found.items.filter((item) => item.link.split("?")[0] === strip.dataset.findingStrip).slice(0, 3);
  strip.hidden = !here.length || narrowed();
  qs("[data-finding-rows]", strip).replaceChildren(...here.map(row));
}

function row(item) {
  const node = qs("[data-finding-template]").content.firstElementChild.cloneNode(true);
  qs("[data-finding-mark]", node).toggleAttribute("data-bad", Boolean(item.bad));
  qs("[data-finding-title]", node).textContent = item.title;
  qs("[data-finding-line]", node).textContent = item.line;
  qs("[data-finding-link]", node).href = item.link;
  const ask = qs("[data-finding-ask]", node);
  ask.dataset.question = item.ask;
  ask.setAttribute("aria-label", `Ask: ${item.ask}`);
  return node;
}

document.addEventListener("change", (event) => {
  if (!event.target.matches("[data-findings-range]")) return;
  localStorage.setItem(rangeKey, event.target.value);
  for (const card of qsa("[data-findings]")) card.replaceChildren(note("Comparing…"));
  cleared("findings.card");
  refreshFindings(true);
});
