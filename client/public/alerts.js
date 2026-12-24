// The alerts page: where events go, and the rules that send them there.
//
// Two lists, one module, because they are one decision. A destination with no
// rule sends nothing; a rule needs a destination to exist before it can be
// saved. Splitting them across two pages would mean a feature nobody can
// finish configuring without navigating twice.
//
// The rows only say what is; the two sheets are where anything is changed, one
// rule or one destination at a time. These are independent things other people's
// machines are judged by, and a half-typed threshold should not be able to reach
// production alongside the change somebody meant to make.

import { adminHeaders, el, qs, relativeTime, request } from "./core.js";
import { ensure, forget } from "./store.js";
import { ask } from "./cluster.js";
import { attachMenu } from "./sheet.js";
import { closeWizard, openWizard, submitLabel, wizard } from "./wizard.js";

let webhooks = [];
let monitors = [];
let metrics = [];
let nodes = [];
let categories = [];
let jobs = [];
let viewRules = [];

export async function refreshAlerts() {
  if (!qs("[data-webhooks]")) return;
  // One request answers both lists and the vocabulary to read them with: the
  // rule editor cannot label a threshold box without knowing the metric's
  // unit, and a second round trip for eight constants is a second round trip
  // for eight constants.
  // Two keys, not one. The rules change when somebody edits them; the machines
  // change every three seconds, because a health check moved a latency by a
  // millisecond. Folding both into one value would mean this page rebuilt its
  // rows, and shut the menu open on one of them, every time the prober did its
  // job. So the machine half is reduced to what this page actually uses: an id
  // and a name.
  await Promise.all([
    ensure("alerts.catalogue",
      () => request("/api/cluster/monitors", { headers: adminHeaders() }),
      (catalogue) => {
        webhooks = catalogue.webhooks || [];
        monitors = catalogue.monitors || [];
        metrics = catalogue.metrics || [];
        categories = catalogue.categories || [];
        jobs = catalogue.jobs || [];
        viewRules = catalogue.views || [];
        loaded.catalogue = true;
        renderAll();
      }),
    ensure("cluster.names",
      async () => (await request("/api/cluster")).map((node) => ({ id: node.id, name: node.name })),
      (list) => {
        nodes = list || [];
        loaded.names = true;
        renderAll();
      }),
  ]);
}

// Both halves or neither: a rule is a sentence with a measurement and a machine
// in it, and drawing it with one of them would put "Machine 4" on screen and
// then change it.
const loaded = { catalogue: false, names: false };

function renderAll() {
  if (!loaded.catalogue || !loaded.names) return;
  renderWebhooks();
  renderMonitors();
}

// ---------------------------------------------------------------------------
// Destinations
// ---------------------------------------------------------------------------

function renderWebhooks() {
  const host = qs("[data-webhook-rows]");
  const template = qs("[data-webhook-row-template]");
  if (!host || !template) return;
  host.replaceChildren(...webhooks.map((hook) => webhookRow(template, hook)));
  qs("[data-webhook-empty]").hidden = webhooks.length > 0;
}

const when = (stamp) => (stamp && !stamp.startsWith("0001") ? relativeTime(stamp) : "");

function webhookRow(template, hook) {
  const row = template.content.firstElementChild.cloneNode(true);
  row.dataset.webhook = hook.id;
  qs("[data-webhook-name]", row).textContent = hook.name;
  qs("[data-webhook-url]", row).textContent = hook.url;
  const sent = when(hook.last_sent_at);
  webhookState(row, hook.last_error ? `The last delivery failed: ${hook.last_error}` : sent ? `Last sent ${sent}` : "", Boolean(hook.last_error));
  attachMenu(row, `menu-webhook-${hook.id}`);
  return row;
}

function webhookState(row, words, failed = false) {
  const state = qs("[data-webhook-state]", row);
  state.textContent = words;
  state.toggleAttribute("data-failed", failed);
}

const hookField = (name) => qs(`[data-webhook-field="${name}"]`);

// The destination being edited, and where to go once it is saved: the rule wizard
// sends somebody here from its last step and wants them back.
let editingHook = { id: 0, after: null };

function openWebhook({ id = 0, after = null } = {}) {
  const hook = webhooks.find((entry) => entry.id === id);
  const form = qs('form[data-wizard="webhook"]');
  if (!form) return;
  form.reset();
  editingHook = { id, after };
  qs("[data-webhook-title]").textContent = hook ? `Edit ${hook.name}` : "Add a destination";
  submitLabel("webhook", hook ? "Save destination" : "Add destination");
  hookField("name").value = hook?.name || "";
  hookField("url").value = hook?.url || "";
  hookField("header").value = hook?.header || "";
  // A stored token is dots and a Change button, the same bargain a machine's
  // password makes: what is on screen is not the token, so there is nothing to
  // edit in place — changing it means typing the new one in full.
  const token = hookField("token");
  token.readOnly = Boolean(hook?.has_token);
  token.value = hook?.has_token ? "••••••••••••" : "";
  qs("[data-webhook-change]").hidden = !hook?.has_token;
  openWizard("webhook");
}

wizard("webhook", {
  async submit() {
    const token = hookField("token");
    const body = {
      id: editingHook.id,
      name: hookField("name").value.trim(),
      url: hookField("url").value.trim(),
      header: hookField("header").value.trim(),
    };
    // Absent leaves the stored token alone; a value replaces it. The dots are
    // never sent back as a token — that is the one thing that would turn a
    // rename into a credential nobody can use.
    if (!token.readOnly) body.token = token.value;
    const { after } = editingHook;
    const saved = await request("/api/webhooks", { method: "PUT", headers: adminHeaders(), body: JSON.stringify(body) });
    await reload();
    closeWizard("webhook");
    after?.(saved?.id || webhooks.find((hook) => hook.name === body.name)?.id || 0);
  },
});

async function testWebhook(row, id, control) {
  webhookState(row, "Sending…");
  control.disabled = true;
  try {
    const result = await request("/api/webhooks/test", {
      method: "POST", headers: adminHeaders(), body: JSON.stringify({ id }),
    });
    // A refusal comes back as a 200 carrying the reason, because "the webhook
    // answered 401" is the answer to the question that was asked.
    webhookState(row, result.ok ? "The test was delivered." : `The test failed: ${result.error}`, !result.ok);
  } finally {
    control.disabled = false;
  }
}

async function removeWebhook(id) {
  const hook = webhooks.find((candidate) => candidate.id === id);
  const using = monitors.filter((monitor) => monitor.webhook_id === id).length;
  const yes = await ask({
    title: `Delete ${hook?.name || "this destination"}?`,
    body: using
      ? `${using} rule${using === 1 ? " points" : "s point"} here and ${using === 1 ? "goes" : "go"} with it. A rule with nowhere to send decides something is wrong and tells no one.`
      : "Nothing points at it.",
    confirm: "Delete destination",
  });
  if (!yes) return;
  await request(`/api/webhooks/${id}`, { method: "DELETE", headers: adminHeaders() });
  await reload();
}

async function reload() {
  forget("alerts.catalogue");
  await refreshAlerts();
}

// ---------------------------------------------------------------------------
// Rules
// ---------------------------------------------------------------------------

// The rules, under the heading each belongs to. A dozen rows reading
// "cpu_percent above 90" say nothing about which are watching the service and
// which are watching the box; grouped, they do — and the two categories guard
// edits elsewhere (a backup's budget, a panel's line) are listed here too, so
// "what is being watched" has one answer rather than three pages.
function renderMonitors() {
  const host = qs("[data-monitor-rows]");
  const template = qs("[data-monitor-row-template]");
  if (!host || !template) return;

  const sections = [];
  for (const category of categories) {
    const own = monitors.filter((monitor) => metricOf(monitor.metric)?.category === category
      || (!metricOf(monitor.metric) && category === "Service"));
    const foreign = category === "Jobs" ? jobs : category === "Views" ? viewRules : [];
    if (!own.length && !foreign.length) continue;
    const section = qs("[data-monitor-group-template]").content.firstElementChild.cloneNode(true);
    qs("[data-name]", section).textContent = category;
    qs("[data-hint]", section).textContent = CATEGORY_HINTS[category] || "";
    qs("[data-rows]", section).replaceChildren(
      ...own.map((monitor) => monitorRow(template, monitor)),
      ...foreign.map((rule) => foreignRow(category, rule)),
    );
    sections.push(section);
  }
  host.replaceChildren(...sections);
  qs("[data-monitor-empty]").hidden = sections.length > 0;
}

const metricOf = (key) => metrics.find((metric) => metric.key === key);

const CATEGORY_HINTS = {
  Service: "The health check, asked from outside with no login.",
  Machine: "The machine's own numbers, only where guard has a login.",
  Jobs: "Stored commands that stopped succeeding.",
  Views: "Saved panels with a line across them.",
};

function foreignRow(category, rule) {
  const row = qs("[data-foreign-row-template]").content.firstElementChild.cloneNode(true);
  const job = category === "Jobs";
  row.toggleAttribute("data-firing", Boolean(rule.firing));
  qs("[data-name]", row).textContent = job ? `${rule.node} · ${rule.action}` : rule.view;
  qs("[data-line]", row).textContent = job
    ? `No success in ${Math.round(rule.stale_after_seconds / 60)} minutes${rule.schedule ? `, runs ${rule.schedule}` : ""}`
    : `Goes ${rule.op} ${rule.threshold}${rule.value !== undefined ? `, reading ${round(rule.value)}` : ""}`;
  qs("[data-label]", row).textContent = job ? "Cluster" : "Views";
  qs("[data-link]", row).href = job ? "/cluster" : "/views";
  return row;
}

const measure = (value, unit) => (unit === "%" ? `${round(value)}%` : unit ? `${round(value)} ${unit}` : String(round(value)));

// The rule as somebody would say it. The same words are the row's name and the
// first half of the wizard's last step, so what was agreed to is what is listed.
function ruleWords(rule) {
  const metric = metricOf(rule.metric);
  const name = metric?.label || rule.metric;
  const hold = Math.round((rule.for_seconds || 0) / 60);
  const held = hold ? ` for ${hold} minute${hold === 1 ? "" : "s"}` : "";
  if (metric?.state) return `${name}${held}`;
  return `${name} ${rule.op} ${measure(rule.threshold, metric?.unit)}${held}`;
}

const machineWords = (id) => (id ? nodes.find((node) => node.id === id)?.name || "A machine that is gone" : "Every machine");

function monitorRow(template, monitor) {
  const row = template.content.firstElementChild.cloneNode(true);
  row.dataset.monitor = monitor.id;
  const unit = metricOf(monitor.metric)?.unit;
  const states = monitor.states || [];
  const firing = states.filter((state) => state.firing);
  row.toggleAttribute("data-firing", firing.length > 0);
  // Grey is "not saying anything": off, or nothing measured yet. A green dot on
  // a rule that is watching nothing is how an outage goes unnoticed.
  row.toggleAttribute("data-idle", !monitor.enabled || !states.length);
  qs("[data-monitor-name]", row).textContent = ruleWords(monitor);
  qs("[data-monitor-where]", row).textContent = [
    machineWords(monitor.node_id),
    `tells ${webhooks.find((hook) => hook.id === monitor.webhook_id)?.name || "nobody"}`,
    monitor.enabled ? "" : "turned off",
  ].filter(Boolean).join(", ");
  qs("[data-monitor-state]", row).textContent = firing.length
    ? `Firing on ${firing.map((state) => `${state.node_name || "?"} (${measure(state.value, unit)})`).join(", ")}`
    : "";
  qs("[data-monitor-reading]", row).textContent = monitor.enabled && !firing.length ? reading(monitor, states, unit) : "";
  qs('[data-act="toggle"] [data-label]', row).textContent = monitor.enabled ? "Turn off" : "Turn on";
  attachMenu(row, `menu-monitor-${monitor.id}`);
  return row;
}

// What the rule is currently reading, which is the only way to tell a rule that
// is watching from a rule that is watching nothing. The reading nearest the line
// is the one worth showing: the lowest for a rule about falling below it.
function reading(monitor, states, unit) {
  if (!states.length) return "nothing measured yet";
  if (metricOf(monitor.metric)?.state) return "passing";
  const worst = [...states].sort((a, b) => (monitor.op === "below" ? a.value - b.value : b.value - a.value))[0];
  return [states.length > 1 || !monitor.node_id ? worst.node_name : "", measure(worst.value, unit)].filter(Boolean).join(" ");
}

const round = (value) => (Number.isInteger(value) ? value : Number(Number(value).toFixed(1)));

// ------------------------------------------------------------- the rule wizard

const rule = (name) => qs(`[data-monitor-field="${name}"]`);
let editingRule = 0;

function openMonitor(id = 0) {
  const form = qs('form[data-wizard="monitor"]');
  if (!form) return;
  const monitor = monitors.find((entry) => entry.id === id);
  form.reset();
  editingRule = id;
  qs("[data-monitor-title]").textContent = monitor ? "Edit this rule" : "Add a rule";
  submitLabel("monitor", monitor ? "Save rule" : "Add rule");

  // Grouped in the picker for the same reason the list is: "CPU" and "Response
  // time" are answered by different things, and one of them is silent on a
  // machine with no login.
  const options = [...qs("[data-metric-options]").content.cloneNode(true).children];
  rule("metric").replaceChildren(...categories.flatMap((category) => {
    const own = options.filter((option) => option.dataset.category === category);
    if (!own.length) return [];
    const group = document.createElement("optgroup");
    group.label = category;
    group.append(...own);
    return [group];
  }));
  rule("metric").value = monitor?.metric || metrics[0]?.key || "";
  // Zero is not "none": it is every machine, including the ones added next
  // month, which is how one disk rule covers a fleet.
  rule("node").replaceChildren(new Option("Every machine", "0"), ...nodes.map((node) => new Option(node.name, node.id)));
  rule("node").value = String(monitor?.node_id || 0);
  rule("threshold").value = monitor?.threshold ?? "";
  rule("for").value = monitor ? Math.round((monitor.for_seconds || 0) / 60) : 5;
  rule("enabled").checked = monitor ? Boolean(monitor.enabled) : true;
  fillDestinations(monitor?.webhook_id);
  shapeForMetric(monitor?.op);
  openWizard("monitor", { free: Boolean(monitor) });
}

function fillDestinations(chosen) {
  rule("webhook").replaceChildren(...webhooks.map((hook) => new Option(hook.name, hook.id)));
  rule("webhook").value = String(chosen || webhooks[0]?.id || "");
  qs("[data-monitor-destination]").hidden = !webhooks.length;
  qs("[data-monitor-no-destination]").hidden = webhooks.length > 0;
}

// A state rule — "health check failing" — has nothing to put in a threshold box,
// so the box goes away rather than sitting there wanting a number.
function shapeForMetric(op = "") {
  const metric = metricOf(rule("metric").value);
  qs("[data-monitor-line]").hidden = Boolean(metric?.state);
  rule("op").value = op || metric?.op || "above";
  qs("[data-monitor-unit]").textContent = metric?.unit || "";
  qs("[data-monitor-metric-note]").textContent = metric?.category === "Machine"
    ? "Read from the machine over SSH. One with no login is skipped, never counted as zero."
    : "Asked from outside, so it needs no login on the machine.";
}

const drafted = () => ({
  id: editingRule,
  node_id: Number(rule("node").value) || 0,
  metric: rule("metric").value,
  op: rule("op").value,
  threshold: metricOf(rule("metric").value)?.state ? 0 : Number(rule("threshold").value) || 0,
  // Typed in minutes, stored in seconds — a hold measured in seconds is a
  // field people put 5 in.
  for_seconds: Math.round(Number(rule("for").value || 0) * 60),
  webhook_id: Number(rule("webhook").value) || 0,
  enabled: rule("enabled").checked,
});

function sayRule() {
  const body = drafted();
  const hook = webhooks.find((entry) => entry.id === body.webhook_id)?.name;
  const words = ruleWords(body);
  const node = body.node_id ? machineWords(body.node_id) : "any machine";
  qs("[data-monitor-sentence]").textContent = !hook
    ? "Nothing yet. Add a destination first."
    : `${words} on ${node}: guard tells ${hook}, and tells it again when that stops.${body.enabled ? "" : " Not until you turn it on."}`;
}

wizard("monitor", {
  enter(step) { if (step === 2) sayRule(); },
  check(step) { return step === 2 && !webhooks.length ? "Add a destination first." : ""; },
  async submit() {
    await request("/api/cluster/monitors", { method: "PUT", headers: adminHeaders(), body: JSON.stringify(drafted()) });
    await reload();
    closeWizard("monitor");
  },
});

async function toggleMonitor(id) {
  const monitor = monitors.find((entry) => entry.id === id);
  if (!monitor) return;
  const { node_id, metric, op, threshold, for_seconds, webhook_id } = monitor;
  await request("/api/cluster/monitors", {
    method: "PUT", headers: adminHeaders(),
    body: JSON.stringify({ id, node_id: node_id || 0, metric, op, threshold: threshold || 0, for_seconds: for_seconds || 0, webhook_id, enabled: !monitor.enabled }),
  });
  await reload();
}

async function removeMonitor(id) {
  const monitor = monitors.find((entry) => entry.id === id);
  if (!monitor) return;
  const yes = await ask({
    title: "Delete this rule?",
    body: `${ruleWords(monitor)}, on ${monitor.node_id ? machineWords(monitor.node_id) : "every machine"}. Guard stops watching for it straight away.`,
    confirm: "Delete rule",
  });
  if (!yes) return;
  await request(`/api/cluster/monitors/${id}`, { method: "DELETE", headers: adminHeaders() });
  await reload();
}

// ---------------------------------------------------------------------------

// A press that failed says so on the row it was about.
function reportOn(row) {
  return (failure) => {
    if (row.dataset.webhook) webhookState(row, failure.message, true);
    else qs("[data-monitor-state]", row).textContent = failure.message;
  };
}

document.addEventListener("click", (event) => {
  if (!qs("[data-webhooks]")) return;
  if (event.target.closest("[data-webhook-new]")) { openWebhook(); return; }
  if (event.target.closest("[data-monitor-new]")) { openMonitor(); return; }
  if (event.target.closest("[data-monitor-add-destination]")) {
    // There and back, with everything the rule already says still in it: the
    // form is in the document whether or not its sheet is open.
    openWebhook({ after: (id) => {
      openWizard("monitor", { step: 2 });
      fillDestinations(id);
      sayRule();
    } });
    return;
  }
  if (event.target.closest("[data-webhook-change]")) {
    const token = hookField("token");
    token.readOnly = false;
    token.value = "";
    token.focus();
    qs("[data-webhook-change]").hidden = true;
    return;
  }
  const act = event.target.closest("[data-act]");
  const row = act?.closest("[data-webhook], [data-monitor]");
  if (!row) return;
  const id = Number(row.dataset.webhook || row.dataset.monitor);
  const presses = row.dataset.webhook
    ? { edit: () => openWebhook({ id }), test: () => testWebhook(row, id, act), remove: () => removeWebhook(id) }
    : { edit: () => openMonitor(id), toggle: () => toggleMonitor(id), remove: () => removeMonitor(id) };
  Promise.resolve(presses[act.dataset.act]?.()).catch(reportOn(row));
});

// Changing the measurement reshapes the next step, because "health check
// failing" has no threshold and "disk above" does.
document.addEventListener("change", (event) => {
  const field = event.target.dataset?.monitorField;
  if (!field) return;
  if (field === "metric") shapeForMetric();
  if (field === "webhook" || field === "enabled") sayRule();
});
