// The secrets page: what your applications boot with.
//
// One module, three panels, because configuring this is one job — a group, the
// pairs in it, and a key that reads them. Everything here writes; nothing here
// is what an application talks to. That is `guard-vault`, a second process on
// the same database, and the reason this page can be down while production
// keeps booting.
//
// Two rules shape the interaction:
//
//   - **Every row saves itself.** No page-wide save, the same as the alerts
//     page: these are independent values, and one button that writes all of
//     them is how a half-typed password reaches production beside the change
//     somebody meant to make.
//   - **Values arrive but stay masked.** Reading them back is the point of the
//     page — a store you can only write to means the real copy lives in a file
//     on a laptop — but a screen full of live credentials is a screenshot and a
//     screen share waiting to happen. So a value is shown when it is asked for,
//     one press at a time, or all at once by somebody who meant to.

import { adminHeaders, el, qs, qsa, relativeTime, request } from "./core.js";
import { cleared, ensure, forget } from "./store.js";
import { ask } from "./cluster.js";
import { openSheet } from "./sheet.js";
import { askText, closeWizard, openWizard, submitLabel, wizard } from "./wizard.js";

let workspaces = [];
let envs = [];
let secrets = [];
let keys = [];
// Which application and which of its stages are open. Kept in the module rather
// than the URL: they survive navigating away and back, and "hushkey/production"
// in the address bar is one more place it gets copied into a chat.
let space = 0;
let current = 0;
// Which values are unmasked, by secret id. Cleared on every environment change,
// because "show" was asked about one screen and not about the next.
const shown = new Set();

export async function refreshSecrets() {
  if (!qs("[data-secret-envs]")) return;
  try {
    await ensure("secrets.workspaces", () => request("/api/secrets", { headers: adminHeaders() }), (answer) => {
      workspaces = answer || [];
      if (!workspaces.some((entry) => entry.id === space)) space = workspaces[0]?.id || 0;
      renderWorkspaces();
    });
    await loadEnvs();
    await Promise.all([loadValues(), loadKeys()]);
  } catch (failure) {
    status(failure.message);
  }
}

async function loadEnvs() {
  if (!space) {
    envs = [];
    current = 0;
    cleared("secrets.envs");
    renderEnvs();
    return;
  }
  await ensure(`secrets.envs.${space}`,
    () => request(`/api/secrets/envs?workspace=${space}`, { headers: adminHeaders() }),
    (answer) => {
      envs = answer || [];
      if (!envs.some((env) => env.id === current)) current = envs[0]?.id || 0;
      renderEnvs();
      // Now, rather than once this list has been confirmed: the heading has just
      // changed, and the rows under it are still the last environment's.
      if (!rowsAreCurrent()) loadValues().catch((failure) => status(failure.message));
    }, "secrets.envs");
}

// status is the line over the page. `quiet` is for something that went right: in
// the colour of a failure, "copied" reads as one.
function status(message, quiet = false) {
  const note = qs("[data-secret-status]");
  if (!note) return;
  note.textContent = message || "";
  note.hidden = !message;
  note.toggleAttribute("data-quiet", quiet);
}

// ---------------------------------------------------------------------------
// Workspaces
// ---------------------------------------------------------------------------

function renderWorkspaces() {
  const picker = qs("[data-secret-workspaces]");
  if (!picker) return;
  picker.replaceChildren(...workspaces.map((entry) => {
    const option = el("option", "", entry.name);
    option.value = entry.id;
    option.selected = entry.id === space;
    return option;
  }));
  const counts = qs("[data-workspace-counts]");
  const open = workspaces.find((entry) => entry.id === space);
  if (counts) {
    counts.textContent = open
      ? `${open.envs} environment${open.envs === 1 ? "" : "s"} · ${open.secrets} secret${open.secrets === 1 ? "" : "s"} · ${open.keys} key${open.keys === 1 ? "" : "s"}`
      : "No application yet — add one to start.";
  }
}

async function addWorkspace() {
  const name = await askText({
    title: "Add an application",
    lede: "It starts with four environments: local, develop, staging and production.",
    label: "Name", placeholder: "api", confirm: "Add application", missing: "Give the application a name.",
  });
  if (!name) return;
  try {
    const saved = await request("/api/secrets", {
      method: "POST", headers: adminHeaders(), body: JSON.stringify({ name }),
    });
    // It arrives with the four stages in it, so open the first one rather than
    // leaving somebody looking at an empty right-hand column.
    space = saved.id;
    current = 0;
    shown.clear();
    await reload();
  } catch (failure) {
    status(failure.message);
  }
}

async function removeWorkspace() {
  const open = workspaces.find((entry) => entry.id === space);
  if (!open) return;
  // Typing the name, like locking a machine: this takes every environment,
  // every secret and every key underneath it.
  const agreed = await ask({
    title: `Delete ${open.name}?`,
    body: `Its ${open.envs} environment(s), ${open.secrets} secret(s) and ${open.keys} key(s) go with it. Anything still holding one of those keys stops booting.`,
    detail: "Type the application's name to confirm.",
    confirm: "Delete application",
    phrase: open.name,
  });
  if (!agreed) return;
  try {
    await request(`/api/secrets/${space}`, { method: "DELETE", headers: adminHeaders() });
    space = 0;
    current = 0;
    await reload();
  } catch (failure) {
    status(failure.message);
  }
}

// ---------------------------------------------------------------------------
// Environments
// ---------------------------------------------------------------------------

function renderEnvs() {
  const host = qs("[data-secret-envs]");
  if (!host) return;
  host.replaceChildren(...envs.map((env) => envRow(env)));
  const name = qs("[data-secret-env-name]");
  const note = qs("[data-secret-env-note]");
  const open = envs.find((env) => env.id === current);
  // Qualified, because "production" alone on a page with eight applications is
  // the one heading somebody should never have to guess at.
  if (name) name.textContent = open ? `${open.workspace} / ${open.name}` : "No environment";
  if (note) {
    note.textContent = open
      ? `${open.secrets} secret${open.secrets === 1 ? "" : "s"} · ${open.keys} key${open.keys === 1 ? "" : "s"}`
      : "Add one to start.";
  }
}

function envRow(env) {
  const row = qs("[data-secret-env-template]").content.firstElementChild.cloneNode(true);
  row.dataset.envId = env.id;
  row.toggleAttribute("data-current", env.id === current);
  qs("[data-env-pick]", row).setAttribute("aria-pressed", String(env.id === current));
  qs("[data-name]", row).textContent = env.name;
  qs("[data-line]", row).textContent =
    `${env.secrets} secret${env.secrets === 1 ? "" : "s"}${env.keys ? ` · ${env.keys} key${env.keys === 1 ? "" : "s"}` : ""}`;
  const remove = qs("[data-env-remove]", row);
  remove.dataset.envRemove = env.id;
  remove.dataset.envName = env.name;
  remove.setAttribute("aria-label", `Delete ${env.name}`);
  remove.title = `Delete ${env.name}`;
  return row;
}

async function addEnv() {
  if (!space) { status("Add an application first."); return; }
  const app = workspaces.find((entry) => entry.id === space)?.name || "this application";
  const name = await askText({
    title: "Add an environment", lede: `One more stage of ${app}, with nothing in it.`,
    label: "Name", placeholder: "preview", confirm: "Add environment", missing: "Give the environment a name.",
  });
  if (!name) return;
  try {
    const saved = await request("/api/secrets/envs", {
      method: "POST", headers: adminHeaders(),
      body: JSON.stringify({ workspace_id: space, name }),
    });
    current = saved.id;
    await reload();
  } catch (failure) {
    status(failure.message);
  }
}

async function removeEnv(id, name) {
  const env = envs.find((entry) => entry.id === id);
  // Typing the name, like locking a machine — this takes the secrets and the
  // keys with it, and a key pointing at a deleted environment is a token
  // nobody thinks to revoke.
  const agreed = await ask({
    title: `Delete ${name}?`,
    body: `Its ${env?.secrets || 0} secret(s) and ${env?.keys || 0} key(s) go with it. Anything still holding one of those keys stops booting.`,
    detail: "Type the environment's name to confirm.",
    confirm: "Delete environment",
    phrase: name,
  });
  if (!agreed) return;
  try {
    await request(`/api/secrets/envs/${id}`, { method: "DELETE", headers: adminHeaders() });
    if (current === id) current = 0;
    await reload();
  } catch (failure) {
    status(failure.message);
  }
}

// reload drops what the store is holding and asks again — after a write, where
// the counts, the rows and the keys have all moved at once.
async function reload() {
  forget("secrets.workspaces");
  forget(`secrets.envs.${space}`);
  forget("secrets.values." + current);
  forget("secrets.keys");
  await refreshSecrets();
}

// ---------------------------------------------------------------------------
// The pairs
// ---------------------------------------------------------------------------

const rowsAreCurrent = () => qs("[data-secret-rows]")?.dataset.env === String(current);

async function loadValues() {
  // Left while this was being got ready: there is nothing here to draw into, and
  // the store would remember it as drawn.
  if (!qs("[data-secret-rows]")) return;
  // Another environment's rows go at once. Save writes into the one that is open,
  // so rows left up until the answer lands are one press from the wrong place.
  if (!rowsAreCurrent()) {
    secrets = [];
    cleared("secrets.values");
    renderSecrets();
    // Not known to be empty yet.
    const empty = qs("[data-secret-empty]");
    if (empty) empty.hidden = true;
  }
  if (!current) return;
  await ensure(`secrets.values.${current}`,
    () => request(`/api/secrets/values?env=${current}`, { headers: adminHeaders() }),
    (answer) => {
      secrets = answer || [];
      renderSecrets();
    }, "secrets.values");
}

function renderSecrets() {
  const host = qs("[data-secret-rows]");
  const template = qs("[data-secret-row-template]");
  if (!host || !template) return;
  // What is half typed stays typed. Saving one row reads the list again, and the
  // list being read again used to throw away whatever was in the other rows. Only
  // for the environment it was typed into: carried across, it would be one press
  // from being saved into the wrong one.
  const typing = new Map();
  const unsaved = [];
  if (host.dataset.env === String(current)) {
    for (const row of qsa("[data-secret-id][data-changed]", host)) {
      if (row.dataset.secretId === "0") unsaved.push(row);
      else typing.set(row.dataset.secretId, row);
    }
  }
  host.dataset.env = current;
  host.replaceChildren(
    ...unsaved,
    ...secrets.map((secret) => typing.get(String(secret.id)) || secretRow(template, secret)),
  );
  const empty = qs("[data-secret-empty]");
  if (empty) empty.hidden = host.childElementCount > 0 || !current;
  sayReveal();
}

// The menu's own line says which of the two it would do now.
function sayReveal() {
  const label = qs("[data-secret-reveal-all] [data-label]");
  const all = secrets.length > 0 && secrets.every((secret) => shown.has(secret.id));
  if (label) label.textContent = all ? "Hide every value" : "Show every value";
}

function changed(row, yes) {
  row.toggleAttribute("data-changed", yes);
  qs("[data-secret-save]", row).hidden = !yes;
}

function secretRow(template, secret) {
  const row = template.content.firstElementChild.cloneNode(true);
  row.dataset.secretId = secret.id || 0;
  qs("[data-secret-key]", row).value = secret.key || "";
  const value = qs("[data-secret-value]", row);
  value.value = secret.value || "";
  value.type = shown.has(secret.id) ? "text" : "password";
  qs("[data-secret-unreadable]", row).hidden = !secret.unreadable;
  if (secret.unreadable) {
    // Nothing to show and nothing to copy: what is in the box is not the
    // value, and pretending otherwise would have somebody paste an empty
    // string into production.
    value.value = "";
    value.placeholder = "sealed with a different key — set it again";
  }
  const updated = qs("[data-secret-updated]", row);
  if (updated && secret.updated_at && !secret.updated_at.startsWith("0001")) {
    updated.textContent = relativeTime(secret.updated_at);
  }
  return row;
}

// A new row is a row, not a dialog: the page is a table of pairs, and adding
// one should look like the thing next to it.
function addSecret() {
  if (!current) return;
  const host = qs("[data-secret-rows]");
  const template = qs("[data-secret-row-template]");
  if (!host || !template) return;
  const row = secretRow(template, { id: 0, key: "", value: "" });
  qs("[data-secret-value]", row).type = "text";
  changed(row, true);
  // At the top, beside the button that made it: at the end of forty rows it was
  // off the bottom of the screen.
  host.prepend(row);
  qs("[data-secret-empty]").hidden = true;
  qs("[data-secret-key]", row).focus();
}

async function saveSecret(row) {
  const key = qs("[data-secret-key]", row).value.trim();
  const value = qs("[data-secret-value]", row).value;
  if (!key) {
    status("a secret needs a key");
    return;
  }
  try {
    await request("/api/secrets/values", {
      method: "PUT", headers: adminHeaders(),
      body: JSON.stringify({ env_id: current, key, value }),
    });
    status("");
    changed(row, false);
    await reload();
  } catch (failure) {
    status(failure.message);
  }
}

async function removeSecret(row) {
  const id = Number(row.dataset.secretId);
  const key = qs("[data-secret-key]", row).value.trim();
  // An unsaved row is just markup — nothing to confirm and nothing to call.
  if (!id) {
    row.remove();
    qs("[data-secret-empty]").hidden = Boolean(qs("[data-secret-id]", qs("[data-secret-rows]")));
    return;
  }
  const agreed = await ask({
    title: `Delete ${key}?`,
    body: "Anything reading this environment gets one fewer variable on its next fetch.",
    confirm: "Delete secret",
  });
  if (!agreed) return;
  try {
    await request(`/api/secrets/values/${id}`, { method: "DELETE", headers: adminHeaders() });
    await reload();
  } catch (failure) {
    status(failure.message);
  }
}

// ---------------------------------------------------------------------------
// Import and export
// ---------------------------------------------------------------------------

// What is being imported into, and what the server said it would do. Held rather
// than read off the page at the press, so the environment that was checked is the
// one that is written.
let importing = { env: 0, plan: null };

function openImport() {
  const form = openWizard("secret-import");
  if (!form) return;
  form.reset();
  importing = { env: current, plan: null };
  const env = envs.find((entry) => entry.id === current);
  qs("[data-secret-import-title]").textContent = `Import into ${env.workspace} / ${env.name}`;
}

const importCall = (dryRun) => request("/api/secrets/import", {
  method: "POST", headers: adminHeaders(),
  body: JSON.stringify({
    env_id: importing.env,
    text: qs("[data-secret-import-text]").value,
    prune: qs("[data-secret-import-prune]").checked,
    dry_run: dryRun,
  }),
});

const plural = (n, one, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;

// The check: the same call with dry_run, asked again every time the step is
// opened, so going back and changing the file cannot leave an old answer up.
async function checkImport() {
  const host = qs("[data-secret-import-report]");
  const asked = importing = { env: importing.env, plan: null };
  submitLabel("secret-import", "Import");
  host.replaceChildren(el("p", "text-muted-foreground", "Reading the file…"));
  try {
    const plan = await importCall(true);
    // Somebody went back and changed the file while this was being read.
    if (importing !== asked) return;
    importing.plan = plan;
  } catch (failure) {
    if (importing !== asked) return;
    host.replaceChildren(el("p", "text-destructive", failure.message));
    return;
  }
  const { added, changed: moved, unchanged, pruned, skipped } = importing.plan;
  const groups = [
    ["Lines guard cannot read", (skipped || []).map((skip) => `line ${skip.line}: ${skip.reason} — ${skip.text}`), true],
    ["Deleted", pruned, true],
    ["Changed", moved],
    ["New", added],
    ["Already the same", unchanged],
  ].filter(([, names]) => names?.length);
  host.replaceChildren(...groups.map(([label, names, danger]) => {
    const group = qs("[data-secret-import-group]").content.firstElementChild.cloneNode(true);
    qs("[data-name]", group).textContent = label;
    qs("[data-count]", group).textContent = names.length;
    const items = qs("[data-items]", group);
    items.toggleAttribute("data-danger", Boolean(danger));
    // Named rather than counted: "3 lines skipped" sends somebody back to a
    // hundred-line file to work out which three.
    items.replaceChildren(...names.map((name) => el("li", "", name)));
    return group;
  }));
  if (!groups.length) host.replaceChildren(el("p", "text-muted-foreground", "There is nothing in this file guard can use."));
  const writes = added.length + moved.length;
  submitLabel("secret-import", [writes && `Import ${plural(writes, "value")}`, pruned.length && `delete ${pruned.length}`].filter(Boolean).join(" and ") || "Import");
}

wizard("secret-import", {
  enter(step) { if (step === 1) checkImport(); },
  check(step) {
    if (step !== 1) return "";
    if (!importing.plan) return "Guard has not read the file yet.";
    const { added, changed: moved, pruned } = importing.plan;
    return added.length + moved.length + pruned.length ? "" : "This would change nothing.";
  },
  async submit(form) {
    const done = await importCall(false);
    closeWizard("secret-import");
    // Forty live values were in that box.
    form.reset();
    await reload();
    status([
      done.added.length && `${done.added.length} added`,
      done.changed.length && `${done.changed.length} changed`,
      done.pruned.length && `${done.pruned.length} deleted`,
      done.skipped?.length && `${plural(done.skipped.length, "line")} skipped`,
    ].filter(Boolean).join(", ") + ".", true);
  },
});

async function exportEnv() {
  try {
    const answer = await request(`/api/secrets/export?env=${current}`, { headers: adminHeaders() });
    await navigator.clipboard?.writeText(answer.text);
    status(`${answer.env} is on your clipboard as .env text, every value readable.`, true);
  } catch (failure) {
    status(failure.message);
  }
}

// ---------------------------------------------------------------------------
// Compare, and copy across
// ---------------------------------------------------------------------------
//
// One dialog, two modes. Compare reads several environments and writes
// nothing; Duplicate reads exactly two and puts an arrow beside every key that
// disagrees. They share a table because they are the same question — which
// keys do not match — and two tables would eventually answer it differently.
//
// The colours come down decided (`GET /api/secrets/compare`), which is what
// makes the table readable with every value still masked: three states answer
// "is production configured like staging" without putting production on a
// screen somebody is sharing. Show values is for the moment the difference
// itself is the thing needed, and it is off every time the dialog opens.
//
// Copying is the PUT the row's own Save button uses, once per key. No bulk
// write endpoint: a second way to write a secret is a second thing to get
// wrong, and this one is exercised every day.

// Matches model.MaxCompare. Eight fixed columns is where a row stops being
// readable at a glance, and reading it at a glance is the point.
const MAX_COMPARE = 8;

// Which mode the dialog is in, which environments it is showing (in column
// order) and the last answer drawn. Everything here is rebuilt on open, so a
// closed dialog costs nothing on the page's tick — the rows are only ever
// touched by a press.
let compareMode = "";
let comparePick = [];
let comparison = null;

// The three states, as the three colours already in the palette. Enumerated
// literally rather than assembled, because Tailwind only emits classes it can
// find in the source.
const CELL_TONE = {
  same: "border-success/40 bg-success/10 text-success",
  different: "border-warning/40 bg-warning/15 text-warning",
  missing: "border-destructive/40 bg-destructive/10 text-destructive",
  unreadable: "border-destructive/40 bg-destructive/10 text-destructive",
};

function comparePanel() { return qs("[data-secret-compare]"); }

function envName(id) {
  const env = envs.find((entry) => entry.id === id);
  return env ? env.name : "—";
}

function openCompare(mode) {
  const panel = comparePanel();
  if (!panel) return;
  // Within one application, always. Two workspaces' environments hold
  // unrelated keys, so a table comparing hushkey/production against
  // auth/production is a page of red boxes that means nothing.
  if (envs.length < 2) {
    status("This application has one environment — there is nothing to compare it with.");
    return;
  }
  compareMode = mode;
  comparison = null;
  const from = envs.some((env) => env.id === current) ? current : envs[0].id;
  comparePick = mode === "duplicate"
    ? [from, envs.find((env) => env.id !== from).id]
    : envs.slice(0, MAX_COMPARE).map((env) => env.id);
  qs("[data-compare-reveal]", panel).checked = false;
  qs("[data-compare-only-diff]", panel).checked = false;
  qs("[data-compare-status]", panel).textContent = "";
  qs("[data-compare-pair]", panel).hidden = mode !== "duplicate";
  qs("[data-compare-picker]", panel).hidden = mode === "duplicate";
  qs("[data-compare-copy-all]", panel).hidden = mode !== "duplicate";
  qs("[data-compare-title]", panel).textContent = mode === "duplicate"
    ? "Copy values to another environment"
    : "Compare environments";
  qs("[data-compare-blurb]", panel).textContent = mode === "duplicate"
    ? "The arrow copies one value into the environment on the right. The bin deletes it from there."
    : "The colours answer without showing a value, so this is safe on a shared screen.";
  renderComparePair();
  renderComparePicker();
  openSheet("secret-compare");
  loadComparison();
}

function renderComparePair() {
  const panel = comparePanel();
  for (const [selector, chosen] of [["[data-compare-from]", comparePick[0]], ["[data-compare-to]", comparePick[1]]]) {
    const picker = qs(selector, panel);
    picker.replaceChildren(...envs.map((env) => {
      const option = el("option", "", env.name);
      option.value = env.id;
      option.selected = env.id === chosen;
      return option;
    }));
  }
}

function renderComparePicker() {
  const host = qs("[data-compare-picker]", comparePanel());
  host.replaceChildren(...envs.map((env) => {
    const chip = qs("[data-compare-pick-template]").content.firstElementChild.cloneNode(true);
    const box = qs("[data-compare-env]", chip);
    box.checked = comparePick.includes(env.id);
    box.dataset.compareEnv = env.id;
    qs("[data-name]", chip).textContent = env.name;
    return chip;
  }));
}

async function loadComparison() {
  const panel = comparePanel();
  if (!panel?.open) return;
  const note = qs("[data-compare-status]", panel);
  try {
    comparison = await request(`/api/secrets/compare?envs=${comparePick.join(",")}`, { headers: adminHeaders() });
  } catch (failure) {
    comparison = null;
    note.textContent = failure.message;
  }
  renderComparison();
}

// The action beside a row, in duplicate mode. The rule the buttons draw:
// there is something to copy until the two agree, and once they do the only
// thing left to do to that key is take it away.
function duplicateAction(row) {
  const [from, into] = row.cells;
  const agreed = from.state === "same" && into.state === "same";
  if (into.present && (!from.present || agreed)) return "drop";
  // Nothing readable to send: a value sealed with a key this instance no
  // longer has would be copied across as an empty string.
  if (from.present && from.state !== "unreadable") return "copy";
  return "none";
}

function renderComparison() {
  const panel = comparePanel();
  const host = qs("[data-compare-rows]", panel);
  const head = qs("[data-compare-head]", panel);
  const template = qs("[data-compare-row-template]");
  const empty = qs("[data-compare-empty]", panel);
  const summary = qs("[data-compare-summary]", panel);
  if (!host || !head || !template) return;
  if (!comparison) {
    head.replaceChildren();
    host.replaceChildren();
    summary.textContent = "";
    empty.hidden = true;
    return;
  }

  const names = comparison.envs.map((env) => env.name);
  // A track per environment, plus one for the two presses where there are
  // presses. Assembled as a style because a class built from a variable is
  // one Tailwind never emits.
  const columns = `minmax(8rem,14rem) repeat(${names.length}, minmax(0,1fr))${
    compareMode === "duplicate" ? " 2.25rem" : ""}`;
  head.style.gridTemplateColumns = columns;
  head.replaceChildren(
    el("span", "", "Key"),
    ...names.map((name) => el("span", "truncate", name)),
    ...(compareMode === "duplicate" ? [el("span", "")] : []),
  );

  const revealed = qs("[data-compare-reveal]", panel).checked;
  const onlyDiff = qs("[data-compare-only-diff]", panel).checked;
  const rows = onlyDiff ? comparison.rows.filter((row) => row.state !== "same") : comparison.rows;
  host.replaceChildren(...rows.map((row) => comparisonRow(template, row, columns, names, revealed)));

  empty.hidden = rows.length > 0;
  empty.textContent = comparison.rows.length
    ? "Every key matches in all of these environments."
    : "None of these environments holds anything yet.";
  summary.textContent = `${comparison.rows.length} key${comparison.rows.length === 1 ? "" : "s"} across ` +
    `${names.length} environments — ${comparison.same} the same, ${comparison.different} differ, ` +
    `${comparison.missing} missing somewhere.`;
}

function comparisonRow(template, row, columns, names, revealed) {
  const node = template.content.firstElementChild.cloneNode(true);
  node.dataset.compareRow = row.key;
  node.style.gridTemplateColumns = columns;
  const key = qs("[data-compare-key]", node);
  key.textContent = row.key;
  key.title = row.key;
  const action = qs("[data-compare-action]", node);
  for (const cell of row.cells) node.insertBefore(compareCell(cell, revealed), action);
  if (compareMode !== "duplicate") {
    action.hidden = true;
    return node;
  }
  const verdict = duplicateAction(row);
  const copy = qs("[data-compare-copy]", node);
  const drop = qs("[data-compare-drop]", node);
  copy.hidden = verdict !== "copy";
  drop.hidden = verdict !== "drop";
  copy.title = `Copy into ${names[1]}`;
  drop.title = `Delete from ${names[1]}`;
  return node;
}

function compareCell(cell, revealed) {
  const box = el("input", `cn-input h-9 w-full min-w-0 border font-mono text-xs ${CELL_TONE[cell.state] || ""}`);
  box.readOnly = true;
  box.spellcheck = false;
  if (cell.state === "missing") {
    box.placeholder = "not set";
    return box;
  }
  if (cell.state === "unreadable") {
    box.placeholder = "unreadable";
    box.title = "sealed with a different key — set it again";
    return box;
  }
  box.value = cell.value;
  box.type = revealed ? "text" : "password";
  return box;
}

// The write side. One PUT per key — the same call the row's Save button makes
// — and then the whole comparison is read again, so what is on screen after a
// press is the database rather than an assumption about it.
async function copyAcross(rows) {
  if (!rows.length) return;
  const panel = comparePanel();
  const note = qs("[data-compare-status]", panel);
  const target = comparePick[1];
  try {
    for (const row of rows) {
      await request("/api/secrets/values", {
        method: "PUT", headers: adminHeaders(),
        body: JSON.stringify({ env_id: target, key: row.key, value: row.cells[0].value }),
      });
    }
    await afterCompareWrite(`${rows.length} value${rows.length === 1 ? "" : "s"} copied into ${envName(target)}.`);
  } catch (failure) {
    note.textContent = failure.message;
    await loadComparison();
  }
}

async function dropAcross(key) {
  const row = comparison?.rows.find((entry) => entry.key === key);
  const cell = row?.cells[1];
  if (!cell?.secret_id) return;
  const target = envName(comparePick[1]);
  const agreed = await ask({
    title: `Delete ${row.key} from ${target}?`,
    body: `Anything reading ${target} gets one fewer variable on its next fetch. The copy in ${envName(comparePick[0])} is untouched.`,
    confirm: "Delete secret",
  });
  if (!agreed) return;
  try {
    await request(`/api/secrets/values/${cell.secret_id}`, { method: "DELETE", headers: adminHeaders() });
    await afterCompareWrite(`${row.key} deleted from ${target}.`);
  } catch (failure) {
    qs("[data-compare-status]", comparePanel()).textContent = failure.message;
  }
}

async function copyEveryDifference() {
  if (!comparison) return;
  const pending = comparison.rows.filter((row) => duplicateAction(row) === "copy");
  const target = envName(comparePick[1]);
  if (!pending.length) {
    qs("[data-compare-status]", comparePanel()).textContent = `Nothing to copy — ${target} already matches.`;
    return;
  }
  const replacing = pending.filter((row) => row.cells[1].present).length;
  const agreed = await ask({
    title: `Copy ${pending.length} value${pending.length === 1 ? "" : "s"} into ${target}?`,
    body: replacing
      ? `${pending.length - replacing} new, ${replacing} replacing a different value. Nothing is deleted — a key ${target} has and ${envName(comparePick[0])} does not is left alone.`
      : `All ${pending.length} are new. Nothing is replaced and nothing is deleted.`,
    confirm: "Copy them",
  });
  if (!agreed) return;
  await copyAcross(pending);
}

// After a write: the counts moved, one of these environments is the one the
// page behind the dialog is showing, and the comparison itself is now out of
// date. All three, rather than only the visible one — a stale row underneath
// is how somebody presses Save on a value that has already changed.
async function afterCompareWrite(message) {
  forget("secrets.workspaces");
  forget(`secrets.envs.${space}`);
  for (const id of comparePick) forget(`secrets.values.${id}`);
  await loadComparison();
  qs("[data-compare-status]", comparePanel()).textContent = message;
  await loadEnvs();
  await loadValues();
}

// ---------------------------------------------------------------------------
// Keys
// ---------------------------------------------------------------------------

async function loadKeys() {
  if (!qs("[data-secret-keys]")) return;
  await ensure("secrets.keys", () => request("/api/secrets/keys", { headers: adminHeaders() }), (answer) => {
    keys = answer || [];
    renderKeys();
  });
}

function renderKeys() {
  const host = qs("[data-secret-keys]");
  const template = qs("[data-secret-key-row-template]");
  if (!host || !template) return;
  host.replaceChildren(...keys.map((key) => keyRow(template, key)));
  const empty = qs("[data-secret-keys-empty]");
  if (empty) empty.hidden = keys.length > 0;
}

function keyRow(template, key) {
  const row = template.content.firstElementChild.cloneNode(true);
  row.dataset.keyId = key.id;
  qs("[data-key-name]", row).textContent = key.name;
  qs("[data-key-scope]", row).textContent = [key.workspace, key.env_name].filter(Boolean).join(" / ");
  qs("[data-key-prefix]", row).textContent = `${key.prefix}…`;
  // A key that can change an environment says so in the list, because "which
  // of these eleven tokens could have rewritten production" is the question
  // asked on the bad afternoon and a prefix cannot answer it.
  qs("[data-key-write]", row).hidden = !key.can_write;
  const revoked = !!key.revoked_at && !key.revoked_at.startsWith("0001");
  qs("[data-key-revoked]", row).hidden = !revoked;
  qs("[data-key-revoke]", row).hidden = revoked;
  if (revoked) row.classList.add("opacity-60");
  // Never used is a sentence, not a blank: a key nobody has spent since March
  // is one that can go, and an empty column cannot say that.
  const used = key.last_used_at && !key.last_used_at.startsWith("0001");
  qs("[data-key-used]", row).textContent = used ? `Used ${relativeTime(key.last_used_at)}` : "Never used";
  return row;
}

// What a key may do is a question of its own rather than a checkbox: it is fixed
// when the key is made — there is no endpoint that promotes one later, because a
// token already pasted into three deployments quietly gaining the ability to
// empty an environment is not a thing to make possible. The wizard opens on read
// every time, and the button on its last step says which of the two it is making.
function openKey() {
  if (!current) { status("Add an environment first."); return; }
  const form = openWizard("secret-key");
  if (!form) return;
  form.reset();
  const where = qs("[data-secret-key-env]", form);
  where.replaceChildren(...envs.map((env) => new Option(`${env.workspace} / ${env.name}`, env.id)));
  where.value = String(current);
  sayAccess(form);
}

const mayWrite = (form) => form.elements["secret-key-access"].value === "write";

function sayAccess(form) {
  qs("[data-secret-key-note]", form).hidden = !mayWrite(form);
  submitLabel("secret-key", mayWrite(form) ? "Create a key that can write" : "Create key");
}

wizard("secret-key", {
  async submit(form) {
    const where = qs("[data-secret-key-env]", form);
    const minted = await request("/api/secrets/keys", {
      method: "POST", headers: adminHeaders(),
      body: JSON.stringify({
        env_id: Number(where.value),
        name: qs("[data-secret-key-name]", form).value.trim(),
        can_write: mayWrite(form),
      }),
    });
    showToken(minted.token, where.selectedOptions[0].text, mayWrite(form));
    forget("secrets.keys");
    forget("secrets.workspaces");
    forget(`secrets.envs.${space}`);
    await refreshSecrets();
  },
});

// openSheet closes the wizard on its way: one sheet at a time.
function showToken(token, scope, canWrite) {
  qs("[data-secret-token-value]").textContent = token;
  qs("[data-secret-token-for]").textContent = `It ${canWrite ? "reads and changes" : "reads"} ${scope}, and nothing else.`;
  qs("[data-secret-token-copy] [data-label]").textContent = "Copy key";
  openSheet("secret-token");
}

async function copyTokenFrom(label) {
  try {
    await navigator.clipboard.writeText(qs("[data-secret-token-value]").textContent);
    label.textContent = "Copied";
  } catch {
    // Refused, or a page served without TLS, where there is no clipboard at all.
    // The key is on screen and one press selects the whole of it.
    label.textContent = "Select it and copy";
  }
}

// Closed is gone: nothing on the page keeps a live key.
document.addEventListener("close", (event) => {
  if (event.target.matches?.("[data-secret-token]")) qs("[data-secret-token-value]").textContent = "";
}, true);

async function revokeKey(id) {
  const key = keys.find((entry) => entry.id === id);
  const agreed = await ask({
    title: `Revoke ${key?.name || "this key"}?`,
    body: "Whatever holds it stops reading secrets on its very next fetch. The row stays, marked and dated.",
    confirm: "Revoke key",
  });
  if (!agreed) return;
  try {
    await request(`/api/secrets/keys/${id}`, { method: "DELETE", headers: adminHeaders() });
    forget("secrets.keys");
    await refreshSecrets();
  } catch (failure) {
    status(failure.message);
  }
}

// ---------------------------------------------------------------------------
// What the presses do
// ---------------------------------------------------------------------------

document.addEventListener("click", (event) => {
  if (!qs("[data-secret-envs]")) return;

  if (event.target.closest("[data-workspace-add]")) { addWorkspace(); return; }
  if (event.target.closest("[data-workspace-remove]")) { removeWorkspace(); return; }
  if (event.target.closest("[data-env-add]")) { addEnv(); return; }
  const removeEnvButton = event.target.closest("[data-env-remove]");
  if (removeEnvButton) {
    removeEnv(Number(removeEnvButton.dataset.envRemove), removeEnvButton.dataset.envName);
    return;
  }
  const envRowNode = event.target.closest("[data-env-id]");
  if (envRowNode) {
    const id = Number(envRowNode.dataset.envId);
    if (id !== current) {
      current = id;
      // The mask is per screen: "show" was asked about the environment that
      // was open, not about the one being opened.
      shown.clear();
      renderEnvs();
      loadValues().catch((failure) => status(failure.message));
    }
    return;
  }

  if (event.target.closest("[data-secret-add]")) { addSecret(); return; }
  if (event.target.closest("[data-secret-export]")) { exportEnv(); return; }
  if (event.target.closest("[data-secret-reveal-all]")) {
    const hide = secrets.length > 0 && secrets.every((secret) => shown.has(secret.id));
    for (const box of qsa("[data-secret-value]")) box.type = hide ? "password" : "text";
    for (const secret of secrets) if (hide) shown.delete(secret.id); else shown.add(secret.id);
    sayReveal();
    return;
  }

  if (event.target.closest("[data-secret-import-open]")) {
    if (!current) { status("Add an environment first."); return; }
    openImport();
    return;
  }

  if (event.target.closest("[data-secret-compare-open]")) { openCompare("compare"); return; }
  if (event.target.closest("[data-secret-duplicate-open]")) { openCompare("duplicate"); return; }
  if (event.target.closest("[data-compare-copy-all]")) { copyEveryDifference(); return; }
  if (event.target.closest("[data-compare-swap]")) {
    comparePick = [comparePick[1], comparePick[0]];
    renderComparePair();
    loadComparison();
    return;
  }
  const compareRow = event.target.closest("[data-compare-row]");
  if (compareRow) {
    const key = compareRow.dataset.compareRow;
    if (event.target.closest("[data-compare-copy]")) {
      copyAcross(comparison.rows.filter((row) => row.key === key));
      return;
    }
    if (event.target.closest("[data-compare-drop]")) { dropAcross(key); return; }
    return;
  }

  if (event.target.closest("[data-key-add]")) { openKey(); return; }
  const revoke = event.target.closest("[data-key-revoke]");
  if (revoke) { revokeKey(Number(revoke.closest("[data-key-id]").dataset.keyId)); return; }

  const copyToken = event.target.closest("[data-secret-token-copy]");
  if (copyToken) {
    copyTokenFrom(qs("[data-label]", copyToken));
    return;
  }

  const row = event.target.closest("[data-secret-id]");
  if (!row) return;
  if (event.target.closest("[data-secret-save]")) { saveSecret(row); return; }
  if (event.target.closest("[data-secret-remove]")) { removeSecret(row); return; }
  if (event.target.closest("[data-secret-show]")) {
    const box = qs("[data-secret-value]", row);
    const id = Number(row.dataset.secretId);
    box.type = box.type === "password" ? "text" : "password";
    if (box.type === "text") shown.add(id);
    else shown.delete(id);
    sayReveal();
    return;
  }
  if (event.target.closest("[data-secret-copy]")) {
    navigator.clipboard?.writeText(qs("[data-secret-value]", row).value);
  }
});

// The workspace picker. A change here is a different application's secrets, so
// everything below it is reloaded and nothing shown stays shown.
document.addEventListener("change", (event) => {
  // The compare dialog's own controls. Reveal and the filter are redraws of an
  // answer already in hand; the pickers are a different question, so they ask
  // it again.
  if (event.target.matches("[data-compare-reveal], [data-compare-only-diff]")) {
    renderComparison();
    return;
  }
  if (event.target.matches("[data-compare-from], [data-compare-to]")) {
    const from = Number(qs("[data-compare-from]").value);
    const into = Number(qs("[data-compare-to]").value);
    // An environment compared with itself is two identical columns proving
    // nothing, so the other select steps aside rather than refusing.
    comparePick = from === into
      ? (event.target.matches("[data-compare-from]")
        ? [from, envs.find((env) => env.id !== from).id]
        : [envs.find((env) => env.id !== into).id, into])
      : [from, into];
    renderComparePair();
    loadComparison();
    return;
  }
  const chosen = event.target.closest("[data-compare-env]");
  if (chosen) {
    const id = Number(chosen.dataset.compareEnv);
    const next = chosen.checked ? [...comparePick, id] : comparePick.filter((entry) => entry !== id);
    const note = qs("[data-compare-status]");
    if (next.length < 2 || next.length > MAX_COMPARE) {
      chosen.checked = !chosen.checked;
      note.textContent = next.length < 2
        ? "A comparison needs at least two environments."
        : `Compare up to ${MAX_COMPARE} at a time.`;
      return;
    }
    note.textContent = "";
    // Kept in the environment list's own order, so the columns do not
    // rearrange themselves as boxes are ticked.
    comparePick = envs.filter((env) => next.includes(env.id)).map((env) => env.id);
    renderComparePicker();
    loadComparison();
    return;
  }

  const picker = event.target.closest("[data-secret-workspaces]");
  if (!picker) return;
  space = Number(picker.value);
  shown.clear();
  renderWorkspaces();
  // The environment stays the one on screen until this application's are known,
  // which is what opens the first of them.
  loadEnvs().then(() => Promise.all([loadValues(), loadKeys()])).catch((failure) => status(failure.message));
});

// Save is on a row only once there is something in it to save.
document.addEventListener("input", (event) => {
  if (!event.target.matches("[data-secret-key], [data-secret-value]")) return;
  changed(event.target.closest("[data-secret-id]"), true);
});

document.addEventListener("change", (event) => {
  if (event.target.name === "secret-key-access") sayAccess(event.target.form);
});

// Enter saves the row it was typed in, because a table of one-line values is a
// form, and reaching for the mouse after every value is what makes people paste
// a whole file into a text editor instead.
document.addEventListener("keydown", (event) => {
  if (event.key !== "Enter") return;
  const row = event.target.closest("[data-secret-id]");
  if (row && event.target.matches("[data-secret-key], [data-secret-value]")) {
    event.preventDefault();
    saveSecret(row);
  }
});
