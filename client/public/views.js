// The views page: saved panels, and the builder that makes them.
//
// guard.js owns the signal pages and the live tick; this owns everything under
// /views and is imported by it, so the code only runs where it applies. The
// division is the same one the server makes — a view is a stored query, and
// this file is the only place that knows what a query looks like as a form.

import { adminHeaders, duration, el, qs, qsa, request, text } from "./core.js";
import { ensure, get as recall, set as remember } from "./store.js";
import { bodyKind, describe, draw } from "./charts.js";
import { ask } from "./cluster.js";
import { closeSheet, openSheet } from "./sheet.js";

// The catalogue is the running binary's own answer to "what can be built" —
// panels it can compile, aggregations it implements, fields it has seen. Cached
// for the session because the first two only change with the binary, and the
// third is refreshed whenever the builder opens.
let catalogue = null;
let views = [];
let editing = null;
let previewTimer;
let previewToken = 0;
let renderedSignature = "";

const panelSpec = (panel) => catalogue?.panels.find((item) => item.panel === panel);

async function loadCatalogue(force = false) {
  if (catalogue && !force) return catalogue;
  catalogue = await request("/api/views/catalogue");
  return catalogue;
}

// ---------------------------------------------------------------------------
// The dashboard
// ---------------------------------------------------------------------------

const signatureOf = (list) => list.map((view) => `${view.id}:${view.updated_at}:${view.width}`).join(",");

export async function refreshViews() {
  const grid = qs("[data-view-grid]");
  if (!grid) return;
  // The live tick keeps running while the layout is being changed, and
  // rebuilding the grid under a card someone is holding would drop it.
  if (dragging) return;
  // A refresh that was already in flight when the layout changed is answering
  // a question about the old order. Applying it would put the card back where
  // it was, a moment after it was moved — so the revision it started under is
  // checked against the one in force when it lands.
  const revision = layoutRevision;
  // The panel *chrome* comes from the last visit so the dashboard's shape is
  // on screen in the same frame as the navigation — the titles, the widths,
  // the order. The numbers inside never come from a cache: every panel runs
  // its query below, and a chart drawn from a remembered frame would be a
  // chart quietly showing yesterday.
  const cached = revision === layoutRevision ? recall("views.list") : undefined;
  if (cached && !renderedSignature) {
    views = cached;
    qs("[data-view-empty]")?.toggleAttribute("hidden", views.length > 0);
    renderedSignature = signatureOf(views);
    grid.replaceChildren(...views.map((view) => buildPanel(qs("[data-panel-template]"), view)));
  }
  const fetched = await request("/api/views");
  if (revision !== layoutRevision) return;
  views = fetched;
  remember("views.list", views);
  qs("[data-view-empty]")?.toggleAttribute("hidden", views.length > 0);

  // The panels are rebuilt only when the set of them changes. A live tick
  // redraws bodies, and rebuilding the cards underneath would throw away the
  // scroll position of every waterfall on the page every three seconds.
  const signature = signatureOf(views);
  if (signature !== renderedSignature) {
    renderedSignature = signature;
    const template = qs("[data-panel-template]");
    grid.replaceChildren(...views.map((view) => buildPanel(template, view)));
  }
  await Promise.allSettled(views.map((view) => loadPanel(view)));
}

function buildPanel(template, view) {
  const node = template.content.firstElementChild.cloneNode(true);
  node.dataset.panelId = view.id;
  node.style.cssText = gridSpan(view.width);
  qs("[data-panel-title]", node).textContent = view.name;
  qs("[data-panel-meta]", node).textContent = view.description || describe(view.query, view.panel);

  const body = qs("[data-panel-body]", node);
  body.appendChild(bodyFor(view.panel));
  return node;
}

// Written here rather than as a Tailwind class because the span comes from the
// database: `lg:col-span-7` assembled from a variable is a class the compiler
// never sees and therefore never emits.
function gridSpan(width) {
  const span = Math.min(Math.max(width || 6, 1), 12);
  return window.matchMedia("(min-width: 1024px)").matches ? `grid-column: span ${span} / span ${span};` : "";
}

export function bodyFor(panel) {
  const kind = bodyKind(panel);
  const template = qs(`[data-panel-body-template="${kind}"]`);
  return template ? template.content.firstElementChild.cloneNode(true) : el("div", "h-full");
}

async function loadPanel(view) {
  const node = qs(`[data-panel-id="${view.id}"]`);
  if (!node) return;
  const error = qs("[data-panel-error]", node);
  const notes = qs("[data-panel-notes]", node);
  const params = new URLSearchParams({ id: String(view.id) });
  const range = qs('[data-builder="dashboard_range"]')?.value || "";
  if (range) params.set("range", range);
  try {
    const frame = await request(`/api/views/data?${params}`);
    error.textContent = "";
    frameUnit = frame.unit || "";
    applyAlertUnit();
    notes.textContent = (frame.notes || []).join(" ");
    const body = qs("[data-panel-body]", node).firstElementChild || qs("[data-panel-body]", node);
    // The drill has to be against the window that was drawn, not the one that
    // was saved — the dashboard picker may have overridden it, and a list of
    // events from a different hour than the bar is worse than no list.
    const drawn = { ...view, query: range ? { ...view.query, range } : view.query };
    const legend = draw(body, frame, { view: drawn, ...interactions(drawn) });
    renderLegend(qs("[data-panel-legend]", node), legend);
  } catch (failure) {
    error.textContent = failure.message;
  }
}

// What a mark does when it is hovered or clicked. One event opens directly;
// anything summarising several opens the list of them. guard.js owns the
// drawer both go to.
function interactions(view) {
  return {
    onEvent: (id) => globalThis.guardOpenDetail?.(id),
    onSelect: (selection, datum) => globalThis.guardOpenDrill?.(
      { panel: view.panel, query: view.query, selection: selection || {} },
      { title: datum?.title ? `${view.name || "Panel"} · ${datum.title}` : view.name },
    ),
  };
}

export function renderLegend(host, entries) {
  if (!host) return;
  if (!entries?.length) return host.replaceChildren();
  // These class strings are literal so Tailwind can find them; the colour is
  // inline for the same reason it cannot be.
  host.replaceChildren(...entries.slice(0, 12).map((entry) => {
    const node = el("span", "inline-flex items-center gap-2 text-xs text-muted-foreground");
    const dot = el("span", "size-2 shrink-0 rounded-full");
    dot.style.background = entry.colour;
    node.append(dot, text(entry.label));
    return node;
  }));
}

// ---------------------------------------------------------------------------
// The builder
// ---------------------------------------------------------------------------

// openBuilder edits a saved panel, or starts one from `from`: a recipe, or a
// panel the assistant drafted.
async function openBuilder(id, from = null) {
  // The shell opens before the catalogue is fetched, on purpose. If that
  // request fails there is nothing to populate the pickers from — and a button
  // that silently does nothing is the hardest kind of failure to report, so the
  // panel opens and says what went wrong instead.
  const shell = qs("[data-builder-shell]");
  editing = id ? views.find((view) => String(view.id) === String(id)) : null;
  qs("[data-builder-title]").textContent = editing ? editing.name : "New panel";
  qs("[data-builder-status]").textContent = "";
  shell.classList.add("open");
  document.body.classList.add("overflow-hidden");

  try {
    await loadCatalogue(true);
  } catch (failure) {
    qs("[data-builder-status]").textContent = `Could not load the field catalogue: ${failure.message}`;
    return;
  }

  populateChoices();
  const start = from || editing;
  const query = start?.query || (({ signal, filters }) => ({ signal, filters: filters?.filter(isServer) }))(startingSignal());
  setValue("name", start?.name || "");
  setValue("panel", start?.panel || "timeseries");
  setValue("width", String(start?.width || 6));
  const requests = query.signal === "traces" && query.filters?.some(isServer);
  setValue("signal", requests ? "requests" : query.signal || "");
  setValue("range", query.range || "24h");
  setValue("agg", query.agg || "count");
  setValue("value", query.value || "");
  setValue("group_by", query.group_by || "");
  setValue("x", query.x || "timestamp");
  setValue("bucket", query.bucket || "auto");
  setValue("buckets", query.buckets || 24);
  setValue("limit", query.limit || 12);
  setValue("order", query.order === "slowest" || query.order === "latest" ? "value_desc" : query.order || "value_desc");
  setValue("max", query.max || "");
  setValue("warn", query.warn || "");
  setValue("critical", query.critical || "");
  setValue("trace_id", query.trace_id || "");
  setValue("trace_pick", query.order === "slowest" ? "slowest" : "latest");

  // A metrics panel is about one metric, and that is asked as a question of its
  // own. In the stored query it is the filter it always was.
  const conditions = (query.filters || []).filter((filter) => !requests || !isServer(filter));
  const named = query.signal === "metrics" ? conditions.findIndex((filter) => filter.field === "name" && filter.op === "eq") : -1;
  const metric = named >= 0 ? conditions.splice(named, 1)[0].value : "";
  qs("[data-filters]").replaceChildren(...conditions.map(addFilterRow));
  qs("[data-builder-more]").open = false;

  await Promise.all([fillAlert(start), fillMetrics(metric, !start)]);
  applyNeeds();
  preview();
}

// What a blank panel starts on: whatever this guard receives, requests first.
function startingSignal() {
  return recall("views.recipes")?.[0]?.view.query || {};
}

// A request is a span its server made. Two words for the picker, one filter in the
// stored query: "Requests" is what somebody means, and counting every span counts
// one request once for each step it took.
const isServer = (filter) => filter.field === "kind" && filter.op === "eq" && filter.value === "SERVER";
const chosenSignal = () => { const chosen = readValue("signal"); return chosen === "requests" ? "traces" : chosen; };

// openDraft opens the builder on a panel nobody has saved. Asked for from another
// page, it goes to Views first and opens there.
let waitingDraft = null;

export function openDraft(view) {
  if (qs("[data-builder-shell]")) {
    openBuilder(view.id || null, view).catch((failure) => console.error(failure));
    return;
  }
  waitingDraft = view;
  if (globalThis.howl?.navigate) globalThis.howl.navigate("/views");
  else location.href = "/views";
}

// ---------------------------------------------------------------------------
// New panel
// ---------------------------------------------------------------------------

// The recipes are worked out from what has arrived, so they are read again each
// time the sheet opens, over the ones already on screen.
async function openNewPanel() {
  if (!openSheet("new-panel")) return;
  say("");
  try {
    const recipes = await ensure("views.recipes", () => request("/api/views/recipes"), drawRecipes);
    // Not part of the drawing: it follows the panels on the page, which can have
    // changed while the suggestions have not.
    qs("dialog [data-recipes-starters]").hidden = !missingStarters(recipes).length;
  } catch (failure) {
    qs("[data-recipes]").replaceChildren(el("p", "text-sm text-destructive", failure.message));
  }
}

const say = (words) => { const node = qs("[data-recipes-status]"); if (node) node.textContent = words; };

function drawRecipes(recipes) {
  const host = qs("[data-recipes]");
  if (!host) return;
  if (!recipes.length) {
    host.replaceChildren(el("p", "text-sm text-muted-foreground", "Nothing has arrived yet, so there is nothing to suggest. Send some telemetry and this fills in."));
    return;
  }
  const groups = new Map();
  for (const [index, recipe] of recipes.entries()) {
    if (!groups.has(recipe.group)) {
      const group = qs("[data-recipe-group-template]").content.firstElementChild.cloneNode(true);
      qs("h3", group).textContent = recipe.group;
      groups.set(recipe.group, group);
    }
    const button = qs("[data-recipe-template]").content.firstElementChild.cloneNode(true);
    button.dataset.recipe = index;
    qs("[data-recipe-name]", button).textContent = recipe.view.name;
    qs("[data-recipe-line]", button).textContent = recipe.line;
    qs("div", groups.get(recipe.group)).append(button);
  }
  host.replaceChildren(...groups.values());
}

// The ones that make a first dashboard, less the ones that are on it already.
function missingStarters(recipes) {
  const have = new Set(views.map((view) => view.name));
  return recipes.filter((recipe) => recipe.starter && !have.has(recipe.view.name));
}

async function addStarters(button) {
  const label = qs("[data-label]", button);
  const words = label.textContent;
  button.disabled = true;
  try {
    const starters = missingStarters(await request("/api/views/recipes"));
    // One after another: the order they arrive in is the order they are laid out.
    for (const [index, recipe] of starters.entries()) {
      label.textContent = `Adding ${index + 1} of ${starters.length}`;
      await request("/api/views", { method: "POST", headers: adminHeaders(), body: JSON.stringify(recipe.view) });
    }
    closeSheet("new-panel");
    renderedSignature = "";
    await refreshViews();
    if (!starters.length) emptySays("Nothing has arrived yet, so there is nothing to draw. Send some telemetry first.");
  } catch (failure) {
    if (button.closest("dialog")) say(failure.message);
    else emptySays(failure.message);
  } finally {
    label.textContent = words;
    button.disabled = false;
  }
}

function emptySays(words) {
  const line = qs("[data-view-empty] [data-slot=empty-description]") || qs("[data-view-empty]");
  if (line) line.textContent = words;
}

function closeBuilder() {
  qs("[data-builder-shell]")?.classList.remove("open");
  document.body.classList.remove("overflow-hidden");
  editing = null;
}

function setValue(name, value) {
  const node = qs(`[data-builder="${name}"]`);
  if (node) node.value = value ?? "";
}

function readValue(name) {
  return qs(`[data-builder="${name}"]`)?.value ?? "";
}

// The pickers are populated from the catalogue rather than hardcoded: a panel
// this binary cannot compile can then never be offered, and a field nothing has
// ever sent cannot be grouped by.
function populateChoices() {
  const kinds = new Map();
  for (const spec of catalogue.panels) {
    const kind = kindOf[spec.shape] || "Other";
    if (!kinds.has(kind)) kinds.set(kind, []);
    kinds.get(kind).push([spec.panel, spec.label]);
  }
  const drawings = qs('[data-builder="panel"]');
  drawings.replaceChildren(...[...kinds].map(([kind, options]) => {
    const group = document.createElement("optgroup");
    group.label = kind;
    group.append(...options.map(([value, words]) => new Option(words, value)));
    return group;
  }));
  fillSelect(qs('[data-builder="agg"]'), catalogue.aggregations.map((agg) => [agg, aggLabel(agg)]));

  const columns = catalogue.fields.columns || [];
  const attributes = catalogue.fields.attributes || [];
  const all = [...columns, ...attributes];
  // Any of these can be measured, and three of them nearly always are.
  const numeric = [...columns.filter((field) => field.type === "number"), ...attributes];

  fillSelect(qs('[data-builder="value"]'), numeric.map(fieldOption));
  fillSelect(qs('[data-builder="group_by"]'), [["", "Everything together"], ...all.map(fieldOption)]);
  fillSelect(qs('[data-builder="x"]'), all.map(fieldOption));
  for (const select of qsa('[data-builder="filter_field"]')) fillSelect(select, all.map(fieldOption));
}

const kindOf = {
  timeseries: "Over time", heatmap: "Over time", ohlc: "Over time",
  categorical: "Compared", distribution: "Compared", single: "One number",
  scatter: "Event by event", span_tree: "Event by event",
};

// An indexed attribute is a generated column with an index behind it; grouping
// by anything else means a JSON extract over every candidate row. The
// difference is worth a word in the picker.
function fieldOption(field) {
  return [field.ref, field.indexed ? `${field.label} · fast` : field.label];
}

function aggLabel(agg) {
  return {
    count: "How many there are", sum: "The total", avg: "The average", min: "The smallest", max: "The largest",
    p50: "The middle one (p50)", p75: "What 75% stay under (p75)", p90: "What 90% stay under (p90)",
    p95: "What 95% stay under (p95)", p99: "What 99% stay under (p99)",
  }[agg] || agg;
}

// The metrics that have reported lately, commonest first. `wanted` is kept even
// when it is not one of them: a metric that has gone quiet is the one a saved
// panel is about. `pick` chooses the commonest one, for a panel being started; a
// saved one that names no metric really is about all of them.
let metricsFilled = Promise.resolve();
let metricsAsked = 0;

function fillMetrics(wanted, pick) {
  return (metricsFilled = readMetrics(wanted, pick, ++metricsAsked));
}

async function readMetrics(wanted = "", pick = false, asked = 0) {
  const on = readValue("signal") === "metrics";
  qs("[data-builder-metric]").hidden = !on;
  if (!on) return;
  fillSelect(qs('[data-builder="metric"]'), [["", "Looking for metrics…"]]);
  let names = [];
  try {
    names = (await request("/api/views/values?field=name&signal=metrics")).map((entry) => entry.value);
  } catch { /* the box says so by having nothing in it */ }
  const select = qs('[data-builder="metric"]');
  if (!select || asked !== metricsAsked) return;
  if (wanted && !names.includes(wanted)) names.unshift(wanted);
  fillSelect(select, names.length ? [["", "Every metric, together"], ...names.map((name) => [name, name])] : [["", "No metric has arrived yet"]]);
  select.value = wanted || (pick && names[0]) || "";
}

// Requests are timed, metrics have a value and log lines are counted. Choosing
// what to look at sets the measure that goes with it, so the next thing on screen
// is a chart and not a mistake to be found.
async function signalChanged() {
  const signal = readValue("signal");
  if (signal === "metrics") {
    if (readValue("agg") === "count") setValue("agg", "avg");
    setValue("value", "value");
  } else {
    if (readValue("value") === "value") setValue("value", "duration_ms");
    if (signal === "logs") setValue("agg", "count");
  }
  applyNeeds();
  await fillMetrics("", true);
  preview();
}

// What the field beside this box has been, offered as it is typed into.
async function offerValues(input) {
  const row = input.closest("[data-filter-row]");
  const list = qs("[data-filter-values]", row);
  const field = qs('[data-builder="filter_field"]', row).value;
  const asked = `${field}\n${chosenSignal()}`;
  if (!list || list.dataset.asked === asked) return;
  list.dataset.asked = asked;
  list.id ||= `filter-values-${++valueLists}`;
  input.setAttribute("list", list.id);
  try {
    const values = await request(`/api/views/values?${new URLSearchParams({ field, signal: chosenSignal() })}`);
    if (list.dataset.asked !== asked) return;
    list.replaceChildren(...values.map((entry) => new Option("", entry.value)));
  } catch {
    // Suggestions are a kindness. The box takes anything either way.
    list.replaceChildren();
  }
}
let valueLists = 0;

function fillSelect(select, options) {
  if (!select) return;
  const current = select.value;
  select.replaceChildren(...options.map(([value, labelText]) => {
    const option = document.createElement("option");
    option.value = value;
    option.textContent = labelText;
    return option;
  }));
  if (options.some(([value]) => value === current)) select.value = current;
}

// Show the controls this panel actually reads. The list comes from the panel's
// own spec on the server, so a form control and the compiler cannot disagree
// about whether a bucket size matters.
function applyNeeds() {
  const spec = panelSpec(readValue("panel"));
  const needs = new Set(spec?.needs || []);
  // What the split is called depends on what it splits.
  const split = qs('[data-needs="group"] span');
  if (split) split.textContent = { timeseries: "One line per", categorical: "One bar per", scatter: "Coloured by" }[spec?.shape] || "Split by";
  // A count needs no field to count, so the value picker follows the
  // aggregation rather than the panel alone.
  const countOnly = readValue("agg") === "count" && !["distribution", "heatmap", "ohlc", "scatter"].includes(spec?.shape);
  for (const node of qsa("[data-needs]")) {
    const need = node.dataset.needs;
    const wanted = needs.has(need) && !(need === "value" && countOnly);
    node.toggleAttribute("hidden", !wanted);
  }
  qs("[data-builder-hint]").textContent = spec?.hint || "";
  applyAlertShape();
}

function addFilterRow(condition = {}) {
  const template = qs("[data-filter-row-template]");
  const row = template.content.firstElementChild.cloneNode(true);
  const fields = [...(catalogue.fields.columns || []), ...(catalogue.fields.attributes || [])];
  fillSelect(qs('[data-builder="filter_field"]', row), fields.map(fieldOption));
  if (condition.field) qs('[data-builder="filter_field"]', row).value = condition.field;
  if (condition.op) qs('[data-builder="filter_op"]', row).value = condition.op;
  if (condition.value) qs('[data-builder="filter_value"]', row).value = condition.value;
  return row;
}

// collect turns the form into the object the API takes. Numbers are sent as
// numbers and blanks as absent, because the Go side distinguishes "zero" from
// "not set" — a gauge with max 0 scales itself, a gauge with max unset does too,
// but a gauge with max 100 does not.
function collect() {
  const panel = readValue("panel");
  const spec = panelSpec(panel);
  const needs = new Set(spec?.needs || []);
  const query = {
    signal: chosenSignal() || undefined,
    range: readValue("range") || undefined,
    filters: qsa("[data-filter-row]").map((row) => ({
      field: qs('[data-builder="filter_field"]', row).value,
      op: qs('[data-builder="filter_op"]', row).value,
      value: qs('[data-builder="filter_value"]', row).value,
    // A row somebody is still filling in is not a condition yet. Sent as one it
    // means "is empty", and the chart goes blank under them.
    })).filter((condition) => condition.field && (condition.value || condition.op === "exists" || condition.op === "missing")),
  };
  if (needs.has("agg")) query.agg = readValue("agg");
  if (needs.has("value") && !(query.agg === "count" && !["distribution", "heatmap", "ohlc", "scatter"].includes(spec?.shape))) {
    query.value = readValue("value") || undefined;
  }
  if (needs.has("group")) query.group_by = readValue("group_by") || undefined;
  if (needs.has("x")) query.x = readValue("x") || undefined;
  if (needs.has("bucket")) query.bucket = readValue("bucket") || undefined;
  if (needs.has("buckets")) query.buckets = Number(readValue("buckets")) || undefined;
  if (needs.has("limit")) {
    query.limit = Number(readValue("limit")) || undefined;
    query.order = readValue("order") || undefined;
  }
  if (needs.has("thresholds")) {
    query.max = Number(readValue("max")) || undefined;
    query.warn = Number(readValue("warn")) || undefined;
    query.critical = Number(readValue("critical")) || undefined;
  }
  if (needs.has("trace")) {
    query.trace_id = readValue("trace_id") || undefined;
    query.order = readValue("trace_pick");
  }
  if (readValue("signal") === "requests") query.filters.unshift({ field: "kind", op: "eq", value: "SERVER" });
  if (query.signal === "metrics" && readValue("metric")) {
    query.filters.unshift({ field: "name", op: "eq", value: readValue("metric") });
  }
  const view = {
    id: editing?.id || 0,
    name: readValue("name").trim() || described(query, panel),
    panel,
    width: Number(readValue("width")) || 6,
    query,
  };
  // The alert rides on the view because it is the view's own question. A panel
  // that cannot produce a reading sends none at all rather than an enabled rule
  // that could never fire.
  if (alertable(panel)) {
    const enabled = qs('[data-builder="alert_enabled"]')?.checked || false;
    const webhook = Number(readValue("alert_webhook")) || 0;
    if (enabled || webhook) {
      view.alert = {
        enabled: enabled && webhook > 0,
        op: readValue("alert_op") || "above",
        threshold: Number(readValue("alert_threshold")) || 0,
        // Typed in minutes, stored in seconds, like every other hold in guard.
        for_seconds: Math.round(Number(readValue("alert_for") || 0) * 60),
        webhook_id: webhook,
      };
    }
  }
  return view;
}

// A panel nobody named is called what it shows, and the box says so before it is
// saved. The window is left off: it is the part of it that gets changed.
function described(query, panel) {
  return describe({ ...query, range: "" }, panel).slice(0, 120);
}

// Which panels produce a number a rule could watch. The same three shapes the
// server will accept — a waterfall or a heatmap has no single reading, and
// offering a threshold box for one would be offering a rule that never fires.
// A scatter is in the list: the number a person reads off one dot per event is
// the worst dot — the slowest request in the window — which is the whole reason
// to have that panel on a dashboard at all.
const ALERTABLE_SHAPES = ["timeseries", "categorical", "single", "scatter"];

function alertable(panel) {
  return ALERTABLE_SHAPES.includes(panelSpec(panel)?.shape);
}

// The unit the panel currently draws in, learned from the preview frame — the
// alert threshold is typed in it, and says what it means in words underneath.
let frameUnit = "";

// A threshold in milliseconds is a threshold people mistype. 15000 is fifteen
// seconds, and the form should say so rather than leaving it to be worked out
// during the incident that follows.
function applyAlertUnit() {
  const unit = qs("[data-alert-unit]");
  if (unit) unit.textContent = frameUnit;
  const hint = qs("[data-alert-threshold-hint]");
  if (!hint) return;
  const typed = Number(readValue("alert_threshold"));
  hint.textContent = frameUnit === "ms" && Number.isFinite(typed) && typed >= 1000
    ? `= ${duration(typed)}`
    : "";
}

// The destinations come from the same list the machine rules use, so a channel
// is typed once and pointed at from anywhere.
let destinations = null;

async function fillAlert(view) {
  const alert = view?.alert || {};
  if (destinations === null) {
    try {
      destinations = await request("/api/webhooks", { headers: adminHeaders() });
    } catch {
      // Not an admin, or nothing configured. The section still renders — it
      // says there is nowhere to send instead of vanishing, which is the
      // difference between "not for you" and "broken".
      destinations = [];
    }
  }
  const select = qs('[data-builder="alert_webhook"]');
  if (select) {
    fillSelect(select, destinations.length
      ? destinations.map((hook) => [String(hook.id), hook.name])
      : [["", "no destinations yet — add one in Settings → Alerts"]]);
  }
  const box = qs('[data-builder="alert_enabled"]');
  if (box) box.checked = !!alert.enabled;
  setValue("alert_op", alert.op || "above");
  setValue("alert_threshold", alert.threshold ?? "");
  setValue("alert_for", alert.for_seconds ? Math.round(alert.for_seconds / 60) : "");
  if (select && alert.webhook_id) select.value = String(alert.webhook_id);

  const state = qs("[data-alert-state]");
  applyAlertUnit();
  if (state) {
    state.textContent = alert.firing
      ? `firing since ${new Date(alert.since).toLocaleString()} · last read ${alert.value}${alert.series ? ` (${alert.series})` : ""}`
      : (view?.alert ? `ok · last read ${alert.value ?? "—"}` : "");
    state.className = alert.firing
      ? "text-xs text-destructive empty:hidden"
      : "text-xs text-muted-foreground empty:hidden";
  }
  applyAlertShape();
}

// The threshold controls appear only when the box is ticked, and the whole
// section only for panels that can be read as a number.
function applyAlertShape() {
  const panel = readValue("panel");
  const usable = alertable(panel);
  qs("[data-alert-section]")?.toggleAttribute("hidden", !usable);
  qs("[data-alert-unavailable]")?.toggleAttribute("hidden", usable);
  const enabled = qs('[data-builder="alert_enabled"]')?.checked;
  qs("[data-alert-fields]")?.toggleAttribute("hidden", !enabled);
}

// The preview is the whole point of the builder: the panel on screen is drawn
// by the same renderer, from the same compiler, as the panel you would save.
async function preview() {
  const view = collect();
  const host = qs("[data-preview-body]");
  const status = qs("[data-preview-status]");
  const error = qs("[data-preview-error]");
  const notes = qs("[data-preview-notes]");
  if (!host) return;

  qs('[data-builder="name"]').placeholder = described(view.query, view.panel);
  host.replaceChildren(bodyFor(view.panel));
  status.textContent = "Drawing…";
  const token = ++previewToken;
  try {
    const frame = await request("/api/views/preview", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ panel: view.panel, query: view.query }),
    });
    // A slower earlier preview must not overwrite a faster later one.
    if (token !== previewToken) return;
    error.textContent = "";
    frameUnit = frame.unit || "";
    applyAlertUnit();
    notes.textContent = (frame.notes || []).join(" ");
    status.textContent = frame.rows.length ? "" : "Nothing matches yet";
    // The preview is clickable too: checking that a bar contains what you
    // meant it to is most of what building a panel is.
    renderLegend(qs("[data-preview-legend]"), draw(host.firstElementChild || host, frame, { view, ...interactions(view) }));
  } catch (failure) {
    if (token !== previewToken) return;
    status.textContent = "";
    notes.textContent = "";
    error.textContent = failure.message;
    qs("[data-preview-legend]").replaceChildren();
  }
}

function schedulePreview() {
  clearTimeout(previewTimer);
  previewTimer = setTimeout(preview, 250);
}

async function saveView(form) {
  const status = qs("[data-builder-status]", form);
  status.textContent = "Saving…";
  // Pressed before the metrics had arrived, it would save a panel about all of
  // them at once.
  await metricsFilled;
  const view = collect();
  try {
    const path = view.id ? `/api/views/${view.id}` : "/api/views";
    await request(path, { method: view.id ? "PUT" : "POST", headers: adminHeaders(), body: JSON.stringify(view) });
    closeBuilder();
    renderedSignature = "";
    await refreshViews();
  } catch (failure) {
    status.textContent = failure.message;
  }
}

async function deleteView(id) {
  const view = views.find((item) => String(item.id) === String(id));
  if (!view || !await ask({
    title: `Delete ${view.name}?`,
    body: view.alert?.enabled ? "Its alert goes with it, so nobody will be told about this any more." : "The telemetry it draws is kept. Only the panel goes.",
    confirm: "Delete panel",
  })) return;
  await request(`/api/views/${id}`, { method: "DELETE", headers: adminHeaders() });
  renderedSignature = "";
  await refreshViews();
}

// ---------------------------------------------------------------------------
// Wiring
// ---------------------------------------------------------------------------

// One set of document-level listeners, installed once. The views page can be
// navigated away from and back to — this module is imported once per document,
// so binding on mount would add a second copy of every handler each visit.
document.addEventListener("click", (event) => {
  const open = event.target.closest("[data-builder-open]");
  if (open) {
    if (open.dataset.builderOpen === "new") return void openNewPanel();
    closeSheet("new-panel");
    openBuilder(null).catch((failure) => console.error(failure));
    return;
  }
  const recipe = event.target.closest("[data-recipe]");
  if (recipe) {
    const chosen = recall("views.recipes")?.[Number(recipe.dataset.recipe)];
    if (!chosen) return;
    closeSheet("new-panel");
    openBuilder(null, chosen.view).catch((failure) => console.error(failure));
    return;
  }
  const starters = event.target.closest("[data-recipes-starters]");
  if (starters) return void addStarters(starters);
  if (event.target.closest("[data-builder-close]")) {
    closeBuilder();
    return;
  }
  const edit = event.target.closest("[data-panel-edit]");
  if (edit) {
    openBuilder(edit.closest("[data-panel-id]").dataset.panelId).catch((failure) => console.error(failure));
    return;
  }
  const remove = event.target.closest("[data-panel-delete]");
  if (remove) {
    deleteView(remove.closest("[data-panel-id]").dataset.panelId).catch((failure) => {
      qs("[data-panel-error]", remove.closest("[data-panel-id]")).textContent = failure.message;
    });
    return;
  }
  if (event.target.closest("[data-filter-add]")) {
    qs("[data-filters]")?.appendChild(addFilterRow({ field: "service" }));
    return;
  }
  const removeFilter = event.target.closest("[data-filter-remove]");
  if (removeFilter) {
    removeFilter.closest("[data-filter-row]").remove();
    schedulePreview();
    return;
  }
  if (event.target.closest("[data-views-refresh]")) refreshViews().catch(() => {});
  const samples = event.target.closest("[data-views-samples]");
  if (samples) {
    samples.disabled = true;
    addSamples().finally(() => { samples.disabled = false; });
  }
});

// One panel per visualisation, built from this instance's own telemetry. The
// difference between a state timeline and a status history is obvious once you
// have seen both drawn from your own data, and unclear in any number of words.
async function addSamples() {
  say("Adding them…");
  try {
    const created = await request("/api/views/samples", { method: "POST", headers: adminHeaders() });
    renderedSignature = "";
    await refreshViews();
    if (created.length) closeSheet("new-panel");
    else say("One of every kind is on the page already.");
  } catch (failure) {
    say(failure.message);
  }
}

document.addEventListener("keydown", (event) => {
  if (event.key === "Escape" && qs("[data-builder-shell]")?.classList.contains("open")) closeBuilder();
});

document.addEventListener("input", (event) => {
  if (!event.target.closest("[data-builder-form]")) return;
  if (event.target.matches("[data-builder]")) schedulePreview();
});

document.addEventListener("change", (event) => {
  if (event.target.matches('[data-builder="dashboard_range"]')) {
    Promise.allSettled(views.map((view) => loadPanel(view)));
    return;
  }
  if (!event.target.closest("[data-builder-form]")) return;
  if (event.target.matches('[data-builder="signal"]')) {
    signalChanged().catch(() => {});
    return;
  }
  if (event.target.matches('[data-builder="panel"]') || event.target.matches('[data-builder="agg"]')) applyNeeds();
  // Ticking the alert box opens its fields. It changes nothing about the
  // query, so it does not re-run the preview.
  if (event.target.matches('[data-builder="alert_enabled"]')) {
    applyAlertShape();
    return;
  }
  if (event.target.id?.startsWith("builder-alert")) {
    applyAlertUnit();
    return;
  }
  if (event.target.matches("[data-builder]")) schedulePreview();
});

document.addEventListener("focusin", (event) => {
  if (event.target.matches?.('[data-builder="filter_value"]')) offerValues(event.target);
});

document.addEventListener("submit", (event) => {
  if (!event.target.matches("[data-builder-form]")) return;
  event.preventDefault();
  saveView(event.target);
});

// ---------------------------------------------------------------------------
// Reordering
// ---------------------------------------------------------------------------
//
// Native drag and drop, driven from the handle. The alternative — pointer
// events and a floating clone — is a few hundred lines to reimplement what the
// platform already does, including the drag image, the cursor, and the escape
// key cancelling the whole thing.
//
// The order is applied to the DOM as you drag and sent once on drop. Sending
// per-move would be a request per pixel; waiting for the response to move the
// card would be a card that lags the pointer.

let dragging = null;
// Bumped whenever the layout changes locally, so a refresh that crosses a
// reorder can tell that its answer is out of date.
let layoutRevision = 0;

function panelOf(node) {
  return node?.closest("[data-panel-id]");
}

document.addEventListener("dragstart", (event) => {
  const handle = event.target.closest("[data-panel-drag]");
  if (!handle) return;
  dragging = panelOf(handle);
  if (!dragging) return;
  dragging.classList.add("opacity-40");
  event.dataTransfer.effectAllowed = "move";
  // Firefox will not start a drag without data on the transfer.
  event.dataTransfer.setData("text/plain", dragging.dataset.panelId);
});

document.addEventListener("dragover", (event) => {
  if (!dragging) return;
  const over = panelOf(event.target);
  event.preventDefault();
  event.dataTransfer.dropEffect = "move";
  if (!over || over === dragging) return;
  // Compare against the midpoint of the card the pointer is over, so a card
  // swaps once you are past half of it rather than the moment you touch it.
  const box = over.getBoundingClientRect();
  const after = event.clientX > box.left + box.width / 2;
  over.parentNode.insertBefore(dragging, after ? over.nextSibling : over);
});

document.addEventListener("drop", (event) => {
  if (dragging) event.preventDefault();
});

document.addEventListener("dragend", () => {
  if (!dragging) return;
  dragging.classList.remove("opacity-40");
  dragging = null;
  saveOrder();
});

// Arrow keys on a focused handle. Same operation, no pointer.
document.addEventListener("keydown", (event) => {
  const handle = event.target.closest?.("[data-panel-drag]");
  if (!handle) return;
  const step = { ArrowRight: 1, ArrowDown: 1, ArrowLeft: -1, ArrowUp: -1 }[event.key];
  if (!step) return;
  event.preventDefault();
  const panel = panelOf(handle);
  const sibling = step > 0 ? panel.nextElementSibling : panel.previousElementSibling;
  if (!sibling) return;
  panel.parentNode.insertBefore(step > 0 ? sibling : panel, step > 0 ? panel : sibling);
  // Moving a node detaches it, and a detached node loses focus — which would
  // end the keyboard interaction after one press.
  handle.focus();
  saveOrder();
});

async function saveOrder() {
  const ids = qsa("[data-panel-id]").map((node) => Number(node.dataset.panelId));
  if (!ids.length) return;
  // The grid already shows the new order, so nothing here re-renders on
  // success — only a failure has anything to say.
  layoutRevision++;
  views = ids.map((id) => views.find((view) => view.id === id)).filter(Boolean);
  renderedSignature = signatureOf(views);
  try {
    views = await request("/api/views/order", {
      method: "PUT",
      headers: adminHeaders(),
      body: JSON.stringify({ ids }),
    });
    renderedSignature = signatureOf(views);
  } catch (failure) {
    // Put the dashboard back the way the server still has it, rather than
    // leaving a layout on screen that will not survive a reload.
    layoutRevision++;
    renderedSignature = "";
    await refreshViews();
    const empty = qs("[data-view-empty]");
    if (empty) empty.textContent = failure.message;
  }
}

export function mountViews() {
  renderedSignature = "";
  const draft = waitingDraft;
  waitingDraft = null;
  if (draft) openBuilder(draft.id || null, draft).catch((failure) => console.error(failure));
  return refreshViews();
}

export function unmountViews() {
  clearTimeout(previewTimer);
  previewTimer = undefined;
  // Any preview still in flight belongs to a page that is gone.
  previewToken++;
  closeBuilder();
}
