// The registry clean-up, on the registries page: how full a registry may get,
// what guard would remove to keep it there, and what it has removed.
//
// The work is a job on the server, so nothing here waits for it to finish. A
// press asks for a clean-up and then watches guard's own record of the last one
// until it moves; closing the page stops the watching and nothing else.
import { adminHeaders, ago, bytes, el, muted, qs, request } from "./core.js";
import { ensure, forget, get as stored } from "./store.js";
import { closeSheet, openSheet, sheetOpen } from "./sheet.js";
import { closeWizard, openWizard, submitLabel, wizard } from "./wizard.js";

const KEY = "registries.cleanups";
const RULES = "registry-cleanup-rules";
const SHEET = "registry-cleanup";
const path = "/api/registries/retention";

// Where the form starts for a registry that has never had one. The same numbers
// as model.RetentionDefaults.
const defaults = { max_percent: 80, keep_newest: 5, keep_tags: ["latest"], webhook_id: 0 };

export const readCleanups = (draw) => ensure(KEY, () => request(path), draw);

const rulesFor = (id) => (stored(KEY) || []).find((policy) => policy.registry_id === id);
// Go writes a time nobody set as the year 1.
const happened = (time) => Boolean(time) && !time.startsWith("0001-");
const post = (url, method, body) => request(url, { method, headers: adminHeaders(), body: JSON.stringify(body) });
const plural = (count, one, many = `${one}s`) => `${count} ${count === 1 ? one : many}`;
const limitOf = (registry, percent) => Math.floor((registry.storage_allowed_bytes || 0) / 100) * percent;

// The registry the open wizard or sheet is about.
let about = null;
// Called after anything that changed what the list says.
let redraw = () => {};
// The handler is told true when the registry itself has changed as well, which is
// a question for the provider and not only for guard.
export function onCleanupChange(handler) { redraw = handler; }

// Whether somebody has to do something. A registry nothing more may leave says
// so whether or not the destination it names could be told.
const needsSomebody = (rules) => rules?.last?.status === "short" || happened(rules?.alerted_at);

// --- the row ----------------------------------------------------------------

// What a row says about its clean-up: a figure for the column, whether somebody
// is needed, and the button.
export function cleanupOf(account, registry) {
  const rules = rulesFor(registry.id);
  const on = Boolean(rules?.enabled);
  // The open sheet is about this registry as it was when it was opened, and this
  // is what the provider says now.
  if (about?.registry.id === registry.id) about = { account, registry };
  const button = el("button", "cn-button inline-flex min-w-36 shrink-0 items-center justify-center cn-button-variant-outline cn-button-size-sm", on ? "Clean-up" : "Set up clean-up");
  button.type = "button";
  button.addEventListener("click", (event) => {
    // The row underneath opens the registry.
    event.stopPropagation();
    about = { account, registry };
    if (on) openStatus(); else openRules();
  });
  const last = rules?.last;
  const removed = last?.removed?.length || 0;
  const said = { short: "cannot make room", failed: "failed", waiting: "waiting for space" }[last?.status];
  return {
    button, on,
    needsYou: on && needsSomebody(rules),
    value: on ? `under ${bytes(limitOf(registry, rules.max_percent))}` : "Off",
    line: !on ? "" : !last ? "not checked yet" : said ? said : removed ? `removed ${removed}, ${ago(last.at)}` : `checked ${ago(last.at)}`,
  };
}

// --- the rules ----------------------------------------------------------------

const field = (name) => qs(`[data-cleanup-${name}]`, qs(`form[data-wizard="${RULES}"]`));

async function openRules() {
  const { registry } = about;
  const known = rulesFor(registry.id);
  const rules = known || defaults;
  const form = openWizard(RULES, { free: Boolean(known) });
  if (!form) return;
  look = null;
  qs("[data-cleanup-title]", form).textContent = `Clean-up of ${registry.name}`;
  field("percent").value = rules.max_percent;
  field("newest").value = rules.keep_newest;
  field("tags").value = (rules.keep_tags || []).join(" ");
  saySize();
  destinations([], rules.webhook_id || 0);
  const hooks = await request("/api/webhooks", { headers: adminHeaders() }).catch(() => []);
  if (about?.registry.id === registry.id) destinations(hooks || [], rules.webhook_id || 0);
}

function destinations(hooks, chosen) {
  const select = field("webhook");
  if (!select) return;
  select.replaceChildren(new Option("Nobody", "0"), ...hooks.map((hook) => new Option(hook.name, hook.id)));
  select.value = String(chosen);
  // A destination that is still being read, or has been removed.
  if (select.selectedIndex < 0) select.value = "0";
  sayDestination();
}

function sayDestination() {
  const select = field("webhook");
  const name = select.value === "0" ? "" : select.selectedOptions[0].text;
  field("webhook-note").textContent = name
    ? `${name} hears when everything the rules allow to go is not enough, or when the clean-up keeps failing, and hears again when that is over.`
    : "It is written to guard's log and shown on this page, and nobody is told. Destinations are added under Settings, Alerts.";
}

function saySize() {
  const { registry } = about;
  const percent = Number(field("percent").value);
  field("size").textContent = percent >= 50 && percent <= 95
    ? `${bytes(limitOf(registry, percent))} of the ${bytes(registry.storage_allowed_bytes)} it allows. ${bytes(registry.storage_used_bytes)} is used now.`
    : "";
}

function rulesInForm() {
  return {
    account_id: about.account.id, registry_id: about.registry.id, registry_name: about.registry.name, enabled: true,
    max_percent: Number(field("percent").value), keep_newest: Number(field("newest").value),
    keep_tags: field("tags").value.split(/[\s,]+/).filter(Boolean),
    webhook_id: Number(field("webhook").value) || 0,
  };
}

// The look at the registry the review is drawn from. Kept until the rules change,
// because it reads every image there and going back a step is not a reason to.
let look = null;

async function review() {
  const { webhook_id: _, ...rules } = rulesInForm();
  const asked = JSON.stringify(rules);
  if (look?.asked !== asked || look.problem) {
    const mine = look = { asked };
    drawReview();
    try {
      mine.answer = await post(`${path}/preview`, "POST", rules);
    } catch (failure) {
      mine.problem = failure.message;
    }
    if (look !== mine) return;
  }
  drawReview();
}

function drawReview() {
  const box = field("review");
  if (!box || !look) return;
  const { registry } = about;
  if (look.problem) {
    submitLabel(RULES, "Turn on");
    const again = el("button", "cn-button inline-flex items-center justify-center cn-button-variant-outline cn-button-size-sm mt-3", "Try again");
    again.type = "button";
    again.addEventListener("click", review);
    const words = el("div", "rounded-lg bg-destructive-bg px-4 py-3 text-sm text-destructive-ink wrap-anywhere");
    words.append(el("p", "", `Guard could not read ${registry.name}: ${look.problem}`), again);
    box.replaceChildren(words);
    return;
  }
  if (!look.answer) {
    submitLabel(RULES, "Turn on");
    box.replaceChildren(el("p", `text-sm ${muted}`, `Reading every image in ${registry.name}. This can take a minute the first time.`));
    return;
  }
  const answer = look.answer;
  const going = answer.remove.length;
  const on = Boolean(rulesFor(registry.id)?.enabled);
  submitLabel(RULES, going ? `${on ? "Save" : "Turn on"} and remove ${plural(going, "image")}` : on ? "Save rules" : "Turn on");

  const parts = [meter(answer)];
  if (answer.status === "short") {
    parts.push(note(going
      ? `That is everything these rules allow to go, and the ${bytes(answer.after_bytes)} left is still over ${bytes(answer.limit_bytes)}. Keep fewer images, or move to a bigger plan.`
      : `These rules keep every image here, and that is over ${bytes(answer.limit_bytes)}. Keep fewer images, or move to a bigger plan.`));
  }
  if (going) {
    parts.push(section(`Goes now, ${plural(going, "image")}`, imageList(answer.remove)));
  }
  if (answer.kept.length) {
    const list = el("dl", "divide-y divide-rule text-sm");
    for (const kept of answer.kept) {
      const row = el("div", "flex items-baseline justify-between gap-4 py-2");
      const why = el("dt", "min-w-0");
      why.append(el("span", "block", kept.reason),
        el("span", `block truncate font-mono text-xs ${muted}`, kept.examples.join(", ") + (kept.count > kept.examples.length ? ", …" : "")));
      row.append(why, el("dd", "shrink-0 tabular-nums", String(kept.count)));
      list.append(row);
    }
    parts.push(section("Stays whatever happens", list));
  }
  if (answer.later) {
    parts.push(el("p", `text-sm ${muted}`, `${plural(answer.later, "more image")} may go when room is needed, the ones without a tag first and then the oldest.`));
  }
  if (answer.blind.length) {
    parts.push(note(`Guard cannot see what is running on ${names(answer.blind)}, only what it deployed there. If you run anything else on ${answer.blind.length === 1 ? "it" : "them"} from this registry, add its tag to the tags to keep.`));
  }
  box.replaceChildren(...parts);
}

// How full it is, how full it will be, and the line it has to stay under.
function meter(answer) {
  const going = answer.remove.reduce((total, image) => total + image.freed_bytes, 0);
  const box = el("div");
  const say = {
    under: `${bytes(answer.used_bytes)} is used and ${bytes(answer.limit_bytes)} is the limit, so nothing goes now. Guard looks again every hour.`,
    waiting: `The images here add up to ${bytes(answer.held_bytes)}, which fits. The provider still counts ${bytes(answer.used_bytes)}, and gives the space of a removed image back when it next collects.`,
  }[answer.status];
  const line = el("p", "text-sm");
  if (say) line.textContent = say;
  else if (!going) line.append(el("span", "font-semibold", bytes(answer.held_bytes)), ` is used, and ${bytes(answer.limit_bytes)} is the limit.`);
  else line.append(el("span", "font-semibold", bytes(answer.held_bytes)), " now, ", el("span", "font-semibold", bytes(answer.after_bytes)), " after");

  const bar = el("div", "relative mt-3 h-2 rounded-full bg-muted");
  // Inline: a width made from a number is a class Tailwind never emits.
  const share = (value) => `${Math.min(100, 100 * value / answer.allowed_bytes)}%`;
  const now = answer.status === "under" || answer.status === "waiting" ? answer.used_bytes : answer.held_bytes;
  const goes = el("div", "absolute inset-y-0 left-0 rounded-full bg-destructive/45");
  goes.style.width = share(now);
  const stays = el("div", "absolute inset-y-0 left-0 rounded-full bg-primary");
  stays.style.width = share(now - going);
  const mark = el("div", "absolute -inset-y-1 w-0.5 rounded-full bg-foreground");
  mark.style.left = share(answer.limit_bytes);
  bar.append(goes, stays, mark);
  const under = el("div", `relative mt-2 h-4 text-xs ${muted}`);
  const limit = el("span", "absolute -translate-x-1/2 whitespace-nowrap", `limit ${bytes(answer.limit_bytes)}`);
  limit.style.left = share(answer.limit_bytes);
  under.append(el("span", "absolute left-0", "0"), limit);
  // The two would write over each other near the end of the bar.
  if (answer.limit_bytes < 0.8 * answer.allowed_bytes) under.append(el("span", "absolute right-0", bytes(answer.allowed_bytes)));
  box.append(line, bar, under);
  return box;
}

const note = (words) => el("p", "rounded-lg bg-wait-bg px-4 py-3 text-sm text-wait-text wrap-anywhere", words);
const names = (list) => list.length < 2 ? list.join("") : `${list.slice(0, -1).join(", ")} and ${list.at(-1)}`;

function section(title, content) {
  const box = el("section");
  content.classList.add("mt-2");
  box.append(el("h3", "text-sm font-semibold", title), content);
  return box;
}

// Images that go or went, the first few and the rest behind a press.
function imageList(images, first = 5) {
  const list = el("ul", "divide-y divide-border rounded-lg border border-border text-sm");
  const rows = images.map((image) => {
    const row = el("li", "flex items-baseline justify-between gap-4 px-4 py-2");
    const name = el("div", "min-w-0");
    name.append(
      el("p", "font-mono text-xs wrap-anywhere", image.tags.length ? `${image.repository}:${image.tags[0]}` : image.repository),
      el("p", `text-xs ${muted}`, [
        image.tags.length > 1 ? `also ${image.tags.slice(1).join(", ")}` : image.tags.length ? "" : `no tag, ${image.digest.slice(7, 19)}`,
        `pushed ${ago(image.pushed_at)}`,
      ].filter(Boolean).join(", ")),
    );
    const size = el("span", "shrink-0 text-xs tabular-nums", image.freed_bytes ? bytes(image.freed_bytes) : "shared");
    if (!image.freed_bytes) size.title = "Everything in it is also in an image that stays";
    row.append(name, size);
    return row;
  });
  list.append(...rows.slice(0, first));
  if (rows.length <= first) return list;
  const more = el("button", "w-full cursor-pointer px-4 py-2 text-left text-sm font-medium hover:bg-raised focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring", `Show ${rows.length - first} more`);
  more.type = "button";
  const item = el("li");
  item.append(more);
  more.addEventListener("click", () => item.replaceWith(...rows.slice(first)));
  list.append(item);
  return list;
}

wizard(RULES, {
  enter(step) { if (step === 2) review(); },
  check(step) {
    if (step === 0) {
      const bad = rulesInForm().keep_tags.find((tag) => !/^[A-Za-z0-9_.*?-]{1,128}$/.test(tag));
      return bad ? { control: field("tags"), message: `${bad} is not a tag, or a pattern such as v1.*` } : "";
    }
    if (step === 2 && !look?.answer) return look?.problem ? "Guard has to be able to read the registry before this can be turned on." : "Still reading the registry.";
    return "";
  },
  async submit() {
    const before = rulesFor(about.registry.id)?.last?.at || "";
    await post(path, "PUT", rulesInForm());
    closeWizard(RULES);
    await reread();
    openStatus();
    watch(before);
  },
});

// --- how it is going ----------------------------------------------------------

async function reread() {
  forget(KEY);
  await readCleanups(() => redraw());
}

let history = [];

async function openStatus() {
  const { registry } = about;
  if (!openSheet(SHEET)) return;
  history = [];
  sayError("");
  drawStatus();
  await readHistory();
  if (about?.registry.id === registry.id) drawStatus();
}

async function readHistory() {
  try {
    history = await request(`${path}/sweeps?registry=${encodeURIComponent(about.registry.id)}`) || [];
  } catch (failure) {
    sayError(failure.message);
  }
}

const part = (name) => qs(`[data-cleanup-${name}]`, qs(`dialog[data-sheet="${SHEET}"]`));

function sayError(message) {
  const box = part("error");
  box.textContent = message;
  box.hidden = !message;
}

// The clean-up being watched, so two presses watch one.
let watching = "";

function drawStatus() {
  const { registry } = about;
  const rules = rulesFor(registry.id);
  if (!rules || !part("state")) return;
  part("sheet-title").textContent = `Clean-up of ${registry.name}`;
  part("sheet-lede").textContent = `Kept under ${bytes(limitOf(registry, rules.max_percent))} of the ${bytes(registry.storage_allowed_bytes)} its plan allows.`;

  const last = rules.last;
  const busy = watching === registry.id;
  const needsYou = !busy && needsSomebody(rules);
  const state = part("state");
  state.textContent = busy ? "Cleaning up now. It carries on if you close this."
    : !last ? "Not checked yet."
    : last.status === "short" || last.status === "waiting" ? last.error
    : last.status === "failed" ? `The last clean-up failed: ${last.error}.${needsYou ? "" : " Guard tries it again by itself."}`
    : `Under the limit when guard last looked, ${ago(last.at)}.`;
  state.classList.toggle("bg-wait-bg", needsYou);
  state.classList.toggle("text-wait-text", needsYou);
  state.classList.toggle("bg-raised", !needsYou);
  const run = part("run");
  run.disabled = busy;
  run.textContent = busy ? "Cleaning up…" : "Clean up now";

  const row = (name, value) => {
    const line = el("div", "flex items-baseline justify-between gap-4 py-2");
    line.append(el("dt", muted, name), el("dd", "min-w-0 text-right wrap-anywhere", value));
    return line;
  };
  part("rules").replaceChildren(
    row("Limit", `${rules.max_percent} percent, ${bytes(limitOf(registry, rules.max_percent))}`),
    row("Always kept", `the newest ${rules.keep_newest} of each repository`),
    row("Tags kept", rules.keep_tags.length ? rules.keep_tags.join(", ") : "none by name"),
  );

  const box = part("history");
  if (!history.length) box.replaceChildren(el("p", `px-4 py-3 ${muted}`, last ? "Reading…" : "Nothing yet."));
  else box.replaceChildren(...history.map(sweepRow));
}

function sweepRow(sweep) {
  const removed = sweep.removed || [];
  const freed = removed.reduce((total, image) => total + image.freed_bytes, 0);
  const words = removed.length ? `Removed ${plural(removed.length, "image")}, ${bytes(freed)}`
    : { under: "Had room", waiting: "Waiting for the provider to give space back", short: "Nothing left that may go", failed: "Failed", cleaned: "Nothing to remove" }[sweep.status] || sweep.status;
  const line = el(removed.length ? "summary" : "div", "flex items-baseline justify-between gap-4 px-4 py-2.5");
  if (removed.length) line.classList.add("cursor-pointer", "hover:bg-raised");
  const left = el("span", "min-w-0");
  left.append(el("span", removed.length ? "font-medium" : "", words));
  if (sweep.status === "failed") left.append(el("span", `block text-xs wrap-anywhere ${muted}`, sweep.error));
  // One row can stand for days of finding the same thing.
  const same = ago(sweep.since) === ago(sweep.at);
  const when = el("span", `shrink-0 text-xs ${muted}`, same ? ago(sweep.at) : `since ${ago(sweep.since)}`);
  when.title = new Date(sweep.at).toLocaleString();
  line.append(left, when);
  if (!removed.length) return line;
  const fold = el("details");
  const inside = el("div", "px-4 pb-3");
  inside.append(imageList(removed, 20));
  fold.append(line, inside);
  return fold;
}

// watch follows one clean-up by the only thing that says it is over: the time of
// the last look moving. Two minutes, because past that somebody is not waiting
// for it any more, and the list says what it did whenever they come back.
async function watch(before) {
  const { registry } = about;
  if (watching === registry.id) return;
  watching = registry.id;
  drawIfOpen(registry);
  for (let tries = 0; tries < 60; tries++) {
    await new Promise((resolve) => setTimeout(resolve, 2000));
    // The page has been left. Nothing is on screen to keep up to date.
    if (!qs("[data-registry-overview]")) break;
    try {
      // Not reread: what is known is still true until this answers, and a look
      // that finds nothing new leaves the page as it is.
      await readCleanups(() => redraw());
    } catch {
      continue;
    }
    if ((rulesFor(registry.id)?.last?.at || "") !== before) break;
  }
  watching = "";
  if (!qs("[data-registry-overview]")) return;
  redraw(true);
  if (about?.registry.id === registry.id && sheetOpen(SHEET)) await readHistory();
  drawIfOpen(registry);
}

function drawIfOpen(registry) {
  if (about?.registry.id === registry.id && sheetOpen(SHEET)) drawStatus();
}

async function runNow() {
  const rules = rulesFor(about.registry.id);
  sayError("");
  try {
    await post(`${path}/run`, "POST", { id: rules.id });
    watch(rules.last?.at || "");
  } catch (failure) {
    sayError(failure.message);
  }
}

async function turnOff() {
  const { last: _, ...rules } = rulesFor(about.registry.id);
  sayError("");
  try {
    await post(path, "PUT", { ...rules, enabled: false });
    await reread();
    closeSheet(SHEET);
  } catch (failure) {
    sayError(failure.message);
  }
}

document.addEventListener("click", (event) => {
  if (event.target.closest?.("[data-cleanup-run]")) runNow();
  else if (event.target.closest?.("[data-cleanup-edit]")) openRules();
  else if (event.target.closest?.("[data-cleanup-off]")) turnOff();
});

document.addEventListener("input", (event) => {
  if (event.target.matches?.("[data-cleanup-percent]")) saySize();
  if (event.target.matches?.("[data-cleanup-webhook]")) sayDestination();
});
