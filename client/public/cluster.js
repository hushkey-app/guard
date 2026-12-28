// The cluster: machines guard watches from the outside, and — for the ones that
// gave guard a way in — the commands somebody keeps for them.
//
// Two surfaces, one renderer. The settings page lists them with controls; the
// overview shows the same rows with the controls hidden by CSS, because a
// second near-identical template drifts the first time a column is added.

import { adminHeaders, cross, el, number, qs, qsa, relativeTime, request, setOutput, text } from "./core.js";
import { ensure as swr, forget, set as remember } from "./store.js";
// The cloud half of a machine — the provider strip, the link, the snapshots.
// It imports `ask` back from here, which is a cycle ES modules are fine with
// so long as nothing is called while the modules are still evaluating: both
// sides only ever reach across inside a function.
import { openSheet, sheet, sheetOpen } from "./sheet.js";
import { closeWizard, submitLabel, wizard } from "./wizard.js";
import { fillCloudCard, fillCloudDetail, powerStatus, providerName } from "./cloud.js";

const tones = {
  up: "border-primary/40 bg-primary/15 text-primary",
  down: "cn-badge-variant-destructive",
  unknown: "cn-badge-variant-secondary",
  paused: "border-warning/40 bg-warning/15 text-warning",
  running: "border-primary/40 bg-primary/15 text-primary",
  stopped: "cn-badge-variant-destructive",
  pending: "cn-badge-variant-secondary",
  unlinked: "cn-badge-variant-secondary",
  missing: "cn-badge-variant-destructive",
};

const colours = {
  up: "var(--primary)",
  down: "var(--destructive)",
  unknown: "var(--muted-foreground)",
  running: "var(--primary)",
  stopped: "var(--destructive)",
  pending: "var(--muted-foreground)",
  unlinked: "var(--muted-foreground)",
  missing: "var(--destructive)",
};

function fillPowerStatus(item, node) {
  const status = powerStatus(node);
  const dot = qs("[data-node-dot]", item);
  if (dot) {
    dot.style.background = colours[status.state] || colours.unknown;
    dot.title = status.label;
  }
  const badge = qs("[data-node-badge]", item);
  if (badge) {
    badge.className = `cn-badge inline-flex w-fit shrink-0 items-center justify-center whitespace-nowrap ${tones[status.state] || tones.unknown}`;
    badge.textContent = status.label;
    badge.title = status.why || "";
  }
  return status;
}

// What a stored password looks like. It is not the password and it is not its
// length — the server never sends either — so the count of dots says nothing
// except "there is one".
const MASK = "••••••••••••";

// The ten tag colours, in the order they are offered. The names are what is
// stored — internal/telemetry/model.TagColours is the same list, and the
// server refuses anything else — and this is the one place they become
// pixels, so a theme that moves changes them here rather than in the
// database. Chosen to stay apart on the dark surface: no two blues, no two
// greens, and nothing so dim that a chip reads as disabled.
const TAG_COLOURS = {
  slate: "#94a3b8",
  red: "#f87171",
  orange: "#fb923c",
  amber: "#fbbf24",
  green: "#4ade80",
  teal: "#2dd4bf",
  blue: "#60a5fa",
  indigo: "#818cf8",
  violet: "#c084fc",
  pink: "#f472b6",
};

const tagColour = (name) => TAG_COLOURS[name] || TAG_COLOURS.slate;

// Which machines are opened out, remembered across navigations.
//
// Open is what gets stored, and shut is the default: the page is a list, and a
// list is for finding the machine you want among twenty. Everything needed to
// find one is in the row — state, name, tags, address, five numbers — and
// everything needed to act on it is one click away. Storing the *open* ones
// also means a machine added later arrives shut, which is the right way round:
// a new row should lengthen the list by one line, not by a screenful.
const opened = new Set(JSON.parse(localStorage.getItem("guard.cluster.open") || "[]"));

function rememberOpened() {
  localStorage.setItem("guard.cluster.open", JSON.stringify([...opened]));
}

let nodes = [];
// What the telemetry says runs on each machine, keyed by node id. Read with the
// cluster on the operational page and empty everywhere else.
let instancesByNode = new Map();
let nodesRequest = null;

// Which machines have their panel open, which have edits that have not been
// saved, and what the last command printed.
//
// The page refreshes every three seconds. Without the first two sets, opening a
// panel would close it a moment later and typing into it would be thrown away
// mid-word by a redraw that has no idea anybody is typing.
const expanded = new Set();
const dirty = new Set();
const outputs = new Map();

// How often each machine is sampled, while that is being changed: what was typed
// until guard has stored it, and what came of it. The field saves itself, so it
// is not one of the edits `dirty` holds a row back for.
const cadences = new Map();

// The node list, for the pages that choose among machines rather than draw them.
// Always asked for: it used to be kept for fifteen seconds, which is exactly as
// long as it takes to add a machine here and go looking for it there.
export async function clusterNodes() {
  if (!nodesRequest) {
    nodesRequest = request("/api/cluster")
      .then((list) => {
        nodes = list;
        return list;
      })
      .catch(() => nodes)
      .finally(() => { nodesRequest = null; });
  }
  return nodesRequest;
}

// What a machine carries that a save does not answer with: the store attaches it
// to the list as it goes out. Kept from the row on screen, so a renamed machine
// does not lose its CPU figure until the next read.
const measured = ["stats", "cpu_history", "history", "env", "actions", "has_icon"];

// adopt puts one machine on screen as the server just answered with it: watched,
// added, copied or saved. Waiting for the next read to show it is what made
// people reach for the reload button.
//
// settled is a save of what was in the machine's own row, which is then drawn
// again from the answer even though somebody had changed something in it.
export function adopt(saved, { settled = false } = {}) {
  if (!saved?.id) return;
  if (settled) dirty.delete(saved.id);
  const at = nodes.findIndex((node) => node.id === saved.id);
  const node = { ...saved };
  for (const key of measured) node[key] ??= nodes[at]?.[key];
  nodes = at < 0 ? [...nodes, node] : nodes.with(at, node);
  publish(saved.id);
}

// publish makes `nodes` the answer every page holds. Forgotten first: a list
// already on its way was read before the change, and drawing it would take the
// machine off the page again.
function publish(id) {
  forget("cluster.fleet");
  forget("cluster.nodes");
  if (id) forget(`cluster.machine.${id}`);
  if (qs("[data-cluster-cards]")) {
    remember("cluster.fleet", {
      list: nodes,
      groups: [...instancesByNode].map(([node, instances]) => ({ node: { id: node }, instances })),
    });
  }
  render();
}

export async function refreshCluster() {
  if (qs("[data-topology]")) {
    const topology = await request("/api/cluster/topology");
    nodes = topology.groups.map((group) => group.node);
    renderTopology(topology);
    renderStat();
    return;
  }
  if (!qs("[data-cluster-rows]") && !qs("[data-cluster-cards]")) return;
  if (qs("[data-cluster-cards]")) {
    // Two reads for the operational page: the machines, and what the telemetry
    // says runs on each. Together, because the question a card answers is "is
    // this box fine and is the thing on it still reporting" — and the second
    // half of that used to live on a different page.
    //
    // Through swr, so walking back to this page draws the fleet from the last
    // visit in the same frame as the navigation and then corrects it. The
    // status dots are the one thing that must not be trusted stale, which is
    // why the live pass follows immediately rather than on the next tick.
    await swr("cluster.fleet", async () => {
      const [list, topology] = await Promise.all([
        request("/api/cluster"),
        request("/api/cluster/topology").catch(() => ({ groups: [] })),
      ]);
      return { list, groups: topology.groups || [] };
    }, ({ list, groups }, cached) => {
      nodes = list;
      instancesByNode = new Map(groups
        .filter((group) => group.node)
        .map((group) => [group.node.id, group.instances || []]));
      render();
      const summary = qs("[data-cluster-summary]");
      if (summary && cached) summary.textContent = "from your last visit — checking…";
    });
    // Said again now that it has been checked. An answer that is the same one is
    // never drawn twice, and the line would go on saying it was still checking.
    renderSummary();
    return;
  }
  nodes = await swr("cluster.nodes", () => request("/api/cluster"), (list) => {
    nodes = list;
    render();
  });
}

// What runs where. Each machine heads a group of the services whose telemetry
// says it served them; anything guard could not place is listed apart, under
// its own heading, because a service filed under the wrong machine would be
// worse than one filed under none.
function renderTopology(topology) {
  const host = qs("[data-topology]");
  const groupTemplate = qs("[data-topology-group-template]");
  if (!host || !groupTemplate) return;

  const sections = topology.groups.map((group) => {
    const section = groupTemplate.content.firstElementChild.cloneNode(true);
    const node = group.node;
    const status = node.enabled ? node.status : "paused";
    qs("[data-node-dot]", section).style.background = node.enabled ? colours[node.status] : "var(--warning)";
    qs("[data-node-name]", section).textContent = node.name;

    const badge = qs("[data-node-badge]", section);
    badge.className = `cn-badge inline-flex w-fit shrink-0 items-center justify-center whitespace-nowrap ${tones[status]}`;
    badge.textContent = node.checked_at ? `${status} · ${Math.round(node.latency_ms)}ms` : status;

    const icon = qs("[data-node-icon]", section);
    if (node.has_icon) {
      icon.src = `/api/cluster/icon/${node.id}`;
      icon.hidden = false;
      icon.onerror = () => { icon.hidden = true; };
    }
    // The evidence, not just the verdict: a grouping that looks wrong should be
    // arguable rather than only disbelievable.
    qs("[data-node-hosts]", section).textContent = group.hosts?.length ? group.hosts.join(" · ") : hostOf(node.url);
    qs("[data-node-count]", section).textContent = count(group.instances.length);
    fillInstances(qs("[data-group-instances]", section), group.instances,
      "Nothing has reported from this machine yet.");
    return section;
  });

  if (topology.unassigned?.length) {
    const section = groupTemplate.content.firstElementChild.cloneNode(true);
    qs("[data-node-dot]", section).style.background = "var(--muted-foreground)";
    qs("[data-node-name]", section).textContent = "Not placed";
    qs("[data-node-badge]", section).remove();
    qs("[data-node-hosts]", section).textContent = "their telemetry names no host guard is watching";
    qs("[data-node-count]", section).textContent = count(topology.unassigned.length);
    fillInstances(qs("[data-group-instances]", section), topology.unassigned, "");
    sections.push(section);
  }

  host.replaceChildren(...sections);
  const empty = qs("[data-cluster-empty]");
  if (empty) empty.hidden = sections.length > 0;
}

function fillInstances(host, instances, emptyMessage) {
  const template = qs("[data-topology-instance-template]");
  if (!host || !template) return;
  if (!instances.length) {
    host.replaceChildren(el("p", "px-4 py-3 text-xs text-muted-foreground", emptyMessage));
    return;
  }
  host.replaceChildren(...instances.map((instance) => {
    const row = template.content.firstElementChild.cloneNode(true);
    row.dataset.service = instance.service;
    row.dataset.instance = instance.instance || "";
    qs("[data-instance-service]", row).textContent = instance.service;
    qs("[data-instance-id]", row).textContent = instance.instance || "default";
    qs("[data-instance-counts]", row).textContent = [
      instance.spans ? `${number.format(instance.spans)} spans` : "",
      instance.logs ? `${number.format(instance.logs)} logs` : "",
      instance.errors ? `${number.format(instance.errors)} errors` : "",
    ].filter(Boolean).join(" · ");
    qs("[data-instance-seen]", row).textContent = relativeTime(instance.last_seen);

    const select = qs("[data-instance-node]", row);
    if (select) {
      select.replaceChildren(...[
        ["0", "Work it out"],
        ...nodes.map((node) => [String(node.id), node.name]),
      ].map(([value, label]) => {
        const option = document.createElement("option");
        option.value = value;
        option.textContent = label;
        return option;
      }));
      // Only a hand-made placement preselects a machine. A guessed one leaves
      // the box on "Work it out", so the control shows what was *decided*
      // rather than what was merely inferred.
      select.value = instance.placement === "assigned" ? String(instance.node_id) : "0";
    }
    const placement = qs("[data-instance-placement]", row);
    if (placement) {
      placement.textContent = { assigned: "pinned", host: "by host" }[instance.placement] || "";
      placement.title = instance.placement === "host"
        ? "Worked out from the hosts in its telemetry"
        : instance.placement === "assigned" ? "Set by hand" : "";
    }
    return row;
  }));
}

const count = (n) => `${n} ${n === 1 ? "service" : "services"}`;

function hostOf(raw) {
  try {
    return new URL(raw).host;
  } catch {
    return raw;
  }
}

function renderStat() {
  for (const stat of qsa('[data-stat="cluster"]')) {
    const linked = nodes.filter((node) => node.provider_instance_id);
    stat.textContent = linked.length
      ? `${linked.filter((node) => powerStatus(node).state === "running").length}/${linked.length}`
      : "—";
  }
}

// The rows are behind a button, and a shut sheet still answers every
// querySelector: without asking, render() rebuilt one large row per machine every
// three seconds into a sheet nobody had opened. A page with no sheet — anything
// that shows the rows directly — always renders.
const MACHINES_PANEL = "machines";

function machinesPanelOpen() {
  return !sheet(MACHINES_PANEL) || sheetOpen(MACHINES_PANEL);
}

export const nodeById = (id) => nodes.find((node) => node.id === id);

// openLogin is the way from anywhere on the page to one machine's login.
export function openLogin(id) {
  expanded.add(id);
  if (!openSheet(MACHINES_PANEL)) return;
  const row = qs(`[data-cluster-rows] [data-node-id="${id}"]`);
  if (!row) return;
  const address = qs('[data-node-field="ssh_address"]', row);
  const password = qs("[data-node-password]", row);
  // The address guard has been told, as the user a new machine has. What is left
  // to type is the one thing nobody but the person knows.
  const ip = nodeById(id)?.cloud?.public_ip;
  if (!address.value && ip) address.value = `root@${ip}`;
  (address.value ? password : address).focus({ preventScroll: true });
  address.closest("section").scrollIntoView({ block: "center" });
}

// Opening it cannot wait for the next tick: the panel would come up holding
// whatever the last render left, or nothing at all on a first open.
document.addEventListener("guard:sheet", (event) => {
  if (event.detail.name === MACHINES_PANEL) render();
});

// Something was not redrawn because somebody was in the way of it. The store
// thinks it was — it handed the value over — so nobody else will ever draw it.
let owed = false;

function render() {
  owed = false;
  // The editable rows live in a sheet that is shut almost all the time. Each one
  // is a large subtree, this runs every three seconds, and a row built into a
  // display:none panel is work that can only ever cost. Opening the sheet
  // renders at once, so nothing on screen is ever stale.
  if (machinesPanelOpen()) renderRows();
  for (const node of qsa("[data-cluster-empty]")) node.hidden = nodes.length > 0;
  renderCards();

  renderSummary();
  // The overview's stat tile is powered-on over provider-linked machines.
  // Unlinked machines have no power claim to include in either side.
  for (const stat of qsa('[data-stat="cluster"]')) {
    const linked = nodes.filter((node) => node.provider_instance_id);
    stat.textContent = linked.length
      ? `${linked.filter((node) => powerStatus(node).state === "running").length}/${linked.length}`
      : "—";
  }
}

function renderSummary() {
  const summary = qs("[data-cluster-summary]");
  if (!summary) return;
  const states = nodes.map((node) => powerStatus(node).state);
  const running = states.filter((state) => state === "running").length;
  const stopped = states.filter((state) => state === "stopped").length;
  const unlinked = states.filter((state) => state === "unlinked").length;
  const missing = states.filter((state) => state === "missing").length;
  const unreadable = states.length - running - stopped - unlinked - missing;
  summary.textContent = nodes.length ? [
    `${running} running`,
    stopped ? `${stopped} stopped` : "",
    missing ? `${missing} gone at the provider` : "",
    unreadable ? `${unreadable} not read yet` : "",
    unlinked ? `${unlinked} not linked` : "",
  ].filter(Boolean).join(" · ") : "No machines yet";
}

// The rows of the Machines sheet. One being edited keeps its element — rebuilding
// it would replace the box mid-word — and the others are drawn again around it:
// holding all of them for the sake of one is how a password half typed and left
// used to stop this page dead until it was reloaded.
//
// A focused button is not typing. It used to count as one, which meant that
// pressing Lock left the focus on the Lock button and held the row at its old
// state — the write had gone through, and the only thing missing was the redraw
// that would have shown it.
function renderRows() {
  if (typing()) {
    owed = true;
    return;
  }
  for (const host of qsa("[data-cluster-rows]")) {
    const kept = new Map(qsa("[data-node-row]", host)
      .filter((item) => dirty.has(Number(item.dataset.nodeId)))
      .map((item) => [Number(item.dataset.nodeId), item]));
    host.replaceChildren(...nodes.map((node) => kept.get(node.id) || row(node)).filter(Boolean));
  }
}

// Whoever was in the way has gone.
function settleUp() {
  if (owed) render();
}
document.addEventListener("focusout", () => setTimeout(settleUp));
document.addEventListener("selectionchange", () => { if (owed && getSelection()?.isCollapsed) setTimeout(settleUp); });

// Snapshots and transfer are read by the cloud module on a press, and it says so
// when an answer lands. Redrawing from here keeps one renderer for the cards
// rather than two writing into the same nodes.
document.addEventListener("guard:cloud-updated", () => {
  render();
  const host = qs("[data-machine-card]");
  const node = host && nodes.find((candidate) => String(candidate.id) === host.dataset.drawn);
  if (node) drawMachine(host, node, false);
});

// Whether the cursor is in something that holds text. Buttons, links and the
// page at large are not, so a click that changes a machine is free to redraw it.
function typing() {
  const focused = document.activeElement;
  if (!focused || !focused.matches) return false;
  if (!focused.matches("input, textarea, select")) return false;
  return !!focused.closest("[data-node-row]");
}

function row(node) {
  const template = qs("[data-cluster-row-template]");
  if (!template) return null;
  const item = template.content.firstElementChild.cloneNode(true);
  item.dataset.nodeId = node.id;

  fillPowerStatus(item, node);
  qs("[data-node-name]", item).textContent = node.name;
  for (const badge of qsa("[data-node-paused]", item)) badge.hidden = node.enabled;
  const pause = qs("[data-node-pause]", item);
  pause.toggleAttribute("data-paused", !node.enabled);
  pause.title = node.enabled ? "Pause: guard stops reading it and running its schedules" : "Resume";
  pause.setAttribute("aria-label", node.enabled ? "Pause this machine" : "Resume this machine");

  const lockBadge = qs("[data-node-lock-badge]", item);
  if (lockBadge) {
    lockBadge.hidden = !node.locked;
    lockBadge.textContent = "locked";
    lockBadge.title = "Locked: the login is frozen and no command can be added, edited or removed";
  }

  const icon = qs("[data-node-icon]", item);
  if (icon && node.has_icon) {
    icon.src = `/api/cluster/icon/${node.id}`;
    icon.hidden = false;
    // The bytes were an image when guard stored them; a broken one now means
    // the node changed under us, and an alt box is worse than the dot alone.
    icon.onerror = () => { icon.hidden = true; };
  }

  fillTags(item, node.tags);

  detail(item, node);
  return item;
}

// The panel under a row: where the machine is, how to get in, and what to run.
// Filled from the server's answer every time, which is why an unsaved edit
// holds off the redraw rather than being merged into one.
function detail(item, node) {
  const panel = qs("[data-node-detail]", item);
  if (!panel) return;
  const open = expanded.has(node.id);
  panel.hidden = !open;
  turn(item, open);

  const field = (name) => qs(`[data-node-field="${name}"]`, panel);
  fillName(panel, node);
  field("group").value = node.group || "";
  field("ssh_address").value = node.ssh_address || "";
  field("stats_interval").value = cadences.get(node.id)?.value ?? node.stats_interval_seconds ?? 0;
  noteCadence(panel, node.id);

  // Dots for a stored password, and the box is read-only until somebody asks to
  // change it: the value here is not the password, and letting it be edited in
  // place would mean saving the dots.
  const password = qs("[data-node-password]", panel);
  password.value = node.has_password ? MASK : "";
  password.readOnly = node.has_password;
  password.placeholder = node.has_password ? "" : "not set";
  delete password.dataset.changed;

  const fingerprint = qs("[data-node-fingerprint]", panel);
  if (fingerprint) {
    fingerprint.textContent = node.ssh_fingerprint
      ? `host key ${node.ssh_fingerprint}`
      : node.ssh_address ? "no host key pinned yet — the first connection pins one" : "";
  }

  // Locked is drawn here as well as enforced in the store — a control that is
  // going to be refused should not look like a control that will work.
  const locked = !!node.locked;
  field("ssh_address").readOnly = locked;
  password.readOnly = locked || node.has_password;
  const change = qs("[data-node-password-edit]", panel);
  if (change) change.hidden = locked;
  const lock = qs("[data-node-lock]", panel);
  if (lock) lock.hidden = locked;
  const note = qs("[data-node-lock-note]", panel);
  if (note) note.hidden = !locked;
  // On a locked machine the list is finished, so the controls that would change
  // it are gone rather than disabled: there is nothing to try.
  const add = qs("[data-action-add]", panel);
  if (add) add.hidden = locked;
  const saveActions = qs("[data-actions-save]", panel);
  if (saveActions) saveActions.hidden = locked;

  fillTagEditor(panel, node);
  fillActions(panel, node);
  fillEnv(panel, node);
  // Only for an open row: the picker asks the provider what the account runs,
  // and a closed row is not a question anybody asked.
  if (open) fillCloudDetail(panel, node).catch(() => {});

  drawOutput(qs("[data-node-output]", panel), outputs.get(node.id));
}

// The name, and whose it is. A machine that is an instance somewhere is called
// what it is called there, and goes on being: somebody renaming it at the
// provider was the whole reason to have it say something else here. The box is
// read-only while it follows, because typing into it would be undone in seconds.
function fillName(panel, node) {
  const name = qs('[data-node-field="name"]', panel);
  if (!name) return;
  const follow = qs("[data-name-follow]", panel);
  const linked = !!node.provider_instance_id;
  name.value = node.name;
  qs("[data-name-follow-wrap]", panel).hidden = !linked;
  qs("[data-name-provider]", panel).textContent = providerName(node);
  follow.checked = linked && !!node.name_follows;
  settleName(panel, node);
}

function settleName(panel, node) {
  const name = qs('[data-node-field="name"]', panel);
  const follows = qs("[data-name-follow]", panel).checked;
  name.readOnly = follows;
  // What it will be called, now rather than after the save.
  if (follows) name.value = node.cloud?.label || node.name;
  qs("[data-name-note]", panel).textContent = nameNote({ ...node, name_follows: follows });
}

// What there is to know about a machine's name beyond the name.
function nameNote(node) {
  if (!node.provider_instance_id) return "";
  const at = providerName(node);
  if (node.name_follows) return `Changes with the name at ${at}.${node.name_was ? ` It was ${node.name_was} here before.` : ""}`;
  const label = node.cloud?.label;
  return label && label !== node.name ? `Its own name. It is ${label} at ${at}.` : "Its own name.";
}

// The chevron points down when the machine is closed and up when it is open,
// which is the only thing on the row that says a row can be opened at all.
function turn(item, open) {
  const chevron = qs("[data-node-chevron]", item);
  if (chevron) chevron.style.transform = open ? "rotate(180deg)" : "";
  qs("[data-node-toggle]", item)?.setAttribute("aria-expanded", open ? "true" : "false");
}

// The editor: the chips as they will be saved, and the ten colours to pick
// the next one from.
//
// The chips are the state. Adding one appends an element and removing one
// deletes it, exactly as the action rows work, so what gets written is what
// is on screen — and the panel is marked dirty, which holds off the
// three-second redraw that would otherwise throw the edit away mid-thought.
// Tags stay editable on a locked machine: a label cannot run anything.
function fillTagEditor(panel, node) {
  const chips = qs("[data-tag-chips]", panel);
  if (chips) chips.replaceChildren(...(node.tags || []).map((tag) => tagChip(tag, { removable: true })));

  fillTagEditorSwatches(panel);
}

// Separate from the chips on purpose: picking a colour must not redraw the
// list, because the list may hold tags that have been added and not yet
// saved — and rebuilding it from the server's answer would throw them away.
function fillTagEditorSwatches(panel) {
  const swatches = qs("[data-tag-swatches]", panel);
  if (!swatches) return;
  if (!panel.dataset.tagColour) panel.dataset.tagColour = "slate";
  swatches.replaceChildren(...Object.entries(TAG_COLOURS).map(([name, colour]) => {
    const swatch = el("button", "size-5 cursor-pointer rounded-full border border-border");
    swatch.type = "button";
    swatch.dataset.tagSwatch = name;
    swatch.title = name;
    swatch.setAttribute("aria-label", `Use ${name}`);
    swatch.setAttribute("aria-pressed", String(panel.dataset.tagColour === name));
    swatch.style.background = colour;
    // The chosen one wears a ring drawn in the page's own foreground, so the
    // selection stays visible whichever of the ten it is.
    swatch.style.outline = panel.dataset.tagColour === name ? "2px solid var(--foreground)" : "";
    swatch.style.outlineOffset = "1px";
    return swatch;
  }));
}

// What the panel would save: the chips as they stand.
function readTags(panel) {
  return qsa("[data-tag-chips] [data-card-tag]", panel).map((chip) => ({
    label: chip.dataset.tagLabel,
    colour: chip.dataset.tagColour,
  }));
}

function addTag(panel) {
  const input = qs("[data-tag-input]", panel);
  const label = input.value.trim();
  if (!label) return;
  const chips = qs("[data-tag-chips]", panel);
  // Same label twice is the same tag: recolouring it here would be a second
  // way to say something the palette already says once.
  if (readTags(panel).some((tag) => tag.label.toLowerCase() === label.toLowerCase())) {
    input.value = "";
    return;
  }
  if (readTags(panel).length >= 8) {
    say(panel, "Eight tags is the limit — past that the chips are the card.");
    return;
  }
  chips.appendChild(tagChip({ label, colour: panel.dataset.tagColour || "slate" }, { removable: true }));
  input.value = "";
  input.focus();
  dirty.add(Number(panel.closest("[data-node-id]").dataset.nodeId));
}

function fillActions(panel, node) {
  const host = qs("[data-action-rows]", panel);
  const template = qs("[data-action-row-template]");
  if (!host || !template) return;
  const actions = node.actions || [];
  host.replaceChildren(...actions.map((action) => actionRow(template, action, !!node.locked)));
  const empty = qs("[data-action-empty]", panel);
  if (empty) empty.hidden = actions.length > 0;
}

function actionRow(template, action, locked) {
  const row = template.content.firstElementChild.cloneNode(true);
  row.dataset.actionId = action.id || 0;
  const name = qs('[data-action-field="name"]', row);
  const command = qs('[data-action-field="command"]', row);
  const schedule = qs('[data-action-field="schedule"]', row);
  const stale = qs('[data-action-field="stale"]', row);
  name.value = action.name || "";
  command.value = action.command || "";
  schedule.value = action.schedule || "";
  // Stored in seconds and typed in minutes: seven hours is 420, and a field
  // measured in seconds is one people put 7 in.
  stale.value = action.stale_after_seconds ? Math.round(action.stale_after_seconds / 60) : "";
  // On a locked machine the list is closed: read-only, and the remove button
  // is taken away rather than left there to be refused.
  if (locked) {
    name.readOnly = true;
    command.readOnly = true;
    schedule.readOnly = true;
    stale.readOnly = true;
    name.title = command.title = "Locked. This command cannot be changed or removed — only run.";
    qs("[data-action-remove]", row)?.remove();
  }
  // When it is next due, and — the part worth reading — when it last worked,
  // which is a different question from when it last ran.
  const next = qs("[data-action-next]", row);
  if (next) next.textContent = scheduleLine(action);
  // Go's zero time serialises as year one rather than as nothing, and an
  // action that has never run would otherwise claim to have run some seventeen
  // million hours ago.
  const ranAt = action.last_run_at && !action.last_run_at.startsWith("0001") ? action.last_run_at : "";
  const last = qs("[data-action-last]", row);
  if (last && ranAt) {
    last.textContent = action.last_error
      ? `${relativeTime(ranAt)} · ${action.last_error}`
      : `${relativeTime(ranAt)} · ok`;
    last.className = action.last_error
      ? "mr-1 text-xs text-destructive empty:hidden"
      : "mr-1 text-xs text-muted-foreground empty:hidden";
  }
  // An action that has never been saved cannot be run: the server takes an id,
  // on purpose, so that everything it runs was written down first.
  const run = qs("[data-action-run]", row);
  if (run && !action.id) {
    run.disabled = true;
    run.title = "Save this action before running it";
  }
  return row;
}

// Go's zero time serialises as year one rather than as nothing, so every
// timestamp on this page passes through here first: an action that has never
// run must not claim to have run seventeen million hours ago.
function realStamp(value) {
  return value && !value.startsWith("0001") ? value : "";
}

// relativeTime only looks backwards, and the entire point of a next run is
// that it has not happened yet.
function untilTime(value) {
  const seconds = Math.max(0, Math.round((new Date(value).getTime() - Date.now()) / 1000));
  if (seconds < 60) return `in ${seconds}s`;
  if (seconds < 3600) return `in ${Math.floor(seconds / 60)}m`;
  return `in ${Math.floor(seconds / 3600)}h`;
}

// What a command says about itself when nobody is pressing it: the cadence, the
// next fire, and when it last *worked* — which is a different question from
// when it last ran, and the one a backup is judged on.
function scheduleLine(action) {
  const parts = [];
  if (action.schedule) {
    parts.push(action.schedule);
    const next = realStamp(action.next_run_at);
    if (next) parts.push(`next ${untilTime(next)}`);
  }
  if (action.stale_after_seconds) {
    const ok = realStamp(action.last_ok_at);
    parts.push(ok ? `last ok ${relativeTime(ok)}` : "never succeeded");
  }
  return parts.join(" · ");
}

// Whether the staleness budget somebody set on this command has been blown.
// Computed here rather than sent, because the answer changes every minute and
// the page is redrawn every three seconds anyway.
function isStale(action) {
  if (!action.stale_after_seconds) return false;
  const since = realStamp(action.last_ok_at) || realStamp(action.created_at);
  if (!since) return false;
  return (Date.now() - new Date(since).getTime()) / 1000 > action.stale_after_seconds;
}

// One tag, drawn. The three tones come from one hex with an alpha suffix
// rather than three stored values: a tag is a colour, and a border that
// disagrees with its own fill is a thing to get wrong later.
function tagChip(tag, { removable = false } = {}) {
  // Built here rather than cloned from a <template>: the chips appear on
  // three surfaces, only one of which had the template, and a chip that
  // silently loses its marker attribute on the other two is a chip nothing
  // can read back. The class string is a literal, which is all Tailwind asks.
  const chip = el("span", "cn-badge inline-flex w-fit shrink-0 items-center whitespace-nowrap border");
  chip.dataset.cardTag = "";
  const colour = tagColour(tag.colour);
  chip.style.borderColor = `${colour}66`;
  chip.style.background = `${colour}26`;
  chip.style.color = colour;
  chip.dataset.tagLabel = tag.label;
  chip.dataset.tagColour = tag.colour || "slate";
  chip.replaceChildren(text(tag.label));
  if (removable) {
    const remove = el("button", "ml-1 -mr-0.5 inline-flex cursor-pointer items-center opacity-70 hover:opacity-100");
    remove.append(cross("size-3"));
    remove.type = "button";
    remove.dataset.tagRemove = tag.label;
    remove.setAttribute("aria-label", `Remove the ${tag.label} tag`);
    chip.appendChild(remove);
  }
  return chip;
}

// The chips on a row or a card. Read-only here: this is the surface people
// scan, and a delete control on it is a delete waiting to be misclicked.
function fillTags(item, tags) {
  const host = qs("[data-node-tags]", item);
  if (!host) return;
  host.replaceChildren(...(tags || []).map((tag) => tagChip(tag)));
}

// What is running on this machine, as chips: the service, and how much it has
// sent. Derived from the telemetry — a span naming this host was served by it —
// so a machine nothing has reported from shows nothing rather than an empty
// promise.
function fillCardInstances(item, node) {
  const wrap = qs("[data-card-instances-wrap]", item);
  const host = qs("[data-card-instances]", item);
  if (!wrap || !host) return;
  const instances = instancesByNode.get(node.id) || [];
  wrap.hidden = instances.length === 0;
  if (!instances.length) return;
  qs("[data-card-instances-count]", item).textContent =
    `${instances.length} service${instances.length === 1 ? "" : "s"}`;
  host.replaceChildren(...instances.map((instance) => {
    const chip = el("span",
      "cn-badge cn-badge-variant-secondary inline-flex w-fit items-center gap-1 whitespace-nowrap",
      instance.service);
    const counts = [
      instance.spans ? `${number.format(instance.spans)} spans` : "",
      instance.logs ? `${number.format(instance.logs)} logs` : "",
      instance.metrics ? `${number.format(instance.metrics)} metrics` : "",
    ].filter(Boolean).join(" · ");
    chip.title = [instance.instance || "default", counts].filter(Boolean).join(" — ");
    return chip;
  }));
}

// How the page is laid out: by the private network each machine is on, or by the
// group somebody typed. Only a choice when both would say something.
let layout = localStorage.getItem("guard.cluster.by") === "group" ? "group" : "network";

const networkOf = (node) => node.cloud?.networks?.[0];
const typedGroup = (node) => (node.group || "").trim();

// The /cluster page: one card per machine, the stored commands laid out to
// run. The status fields reuse the row's data attributes, so the writers
// below serve both surfaces; what a card does not have is any input, which
// is why nothing here waits for somebody to stop typing.
function renderCards() {
  const host = qs("[data-cluster-cards]");
  const template = qs("[data-cluster-card-template]");
  if (!host || !template) return;
  // The one thing on a card a redraw can take away is a selection: somebody
  // halfway through copying a line out of a command's output.
  const selection = getSelection();
  if (selection && !selection.isCollapsed && host.contains(selection.anchorNode)) {
    owed = true;
    return;
  }

  // Laid out by where the machines are, because that is how somebody holds a
  // fleet in their head: "the Sydney network", not "the twenty machines". A wall
  // of rows in id order is one you have to read to navigate; the same wall under
  // three headings is one you can skip past.
  const byNetwork = settleLayout();
  const sections = [];
  for (const section of sectionsOf(nodes, byNetwork)) {
    const block = el("section", "space-y-3");
    block.append(sectionHeading(section));
    // One list per group, full width: rows divided by a line, so twenty
    // machines are twenty lines rather than ten cards and a scroll.
    const list = el("div", "divide-y divide-border overflow-hidden rounded-xl border border-border");
    list.append(...section.members.map((node) => cardFor(template, node)));
    block.append(list);
    sections.push(block);
  }
  host.replaceChildren(...sections);
  const empty = qs("[data-cluster-cards-empty]");
  if (empty) empty.hidden = nodes.length > 0;
  fillGroupSuggestions();
}

// The switch between the two, shown only while there is something to switch to:
// a machine on a network that somebody has also put in a group.
function settleLayout() {
  const both = nodes.some((node) => networkOf(node) && typedGroup(node));
  const control = qs("[data-cluster-by]");
  if (control) {
    control.hidden = !both;
    for (const button of qsa("[data-by]", control)) button.setAttribute("aria-pressed", String(button.dataset.by === layout));
  }
  return !both || layout === "network";
}

// The networks first, by name, then the groups somebody typed, for the machines
// that are on none. What is in neither is last: a machine nobody has filed yet
// belongs at the bottom rather than jumping the queue on an empty string.
//
// A machine on two networks is under the first the provider lists, and says both
// when it is opened. Two rows for one machine is two of everything.
function sectionsOf(list, byNetwork) {
  const sections = new Map();
  for (const node of list) {
    const network = byNetwork ? networkOf(node) : null;
    const group = network ? "" : typedGroup(node);
    const key = network ? `vpc/${node.provider_account_id}/${network.id}` : `group/${group}`;
    if (!sections.has(key)) sections.set(key, { network, account: node.cloud?.account, title: network?.name || group, members: [] });
    sections.get(key).members.push(node);
  }
  const found = [...sections.values()];
  for (const section of found) {
    if (!section.title) section.title = found.some((other) => other.network) ? "No private network" : "Ungrouped";
  }
  const rank = (section) => (section.network ? 0 : typedGroup(section.members[0]) ? 1 : 2);
  return found.sort((a, b) => rank(a) - rank(b) || a.title.localeCompare(b.title));
}

// One line per group: what it is, how many machines, and how they are doing.
// The count of what is *wrong* leads, because a heading that says "6 machines"
// and a heading that says "6 machines · 1 down" are read differently from
// across a room.
function sectionHeading({ title, network, account, members }) {
  const row = el("div", "flex flex-wrap items-baseline gap-x-3 gap-y-1 border-b border-border pb-2");
  const states = members.map((node) => powerStatus(node).state);
  const running = states.filter((state) => state === "running").length;
  const stopped = states.filter((state) => state === "stopped").length;
  const missing = states.filter((state) => state === "missing").length;
  const unlinked = states.filter((state) => state === "unlinked").length;
  row.append(el("h2", "text-sm font-semibold tracking-tight", title));
  if (network) {
    // The account only when there are two to tell apart: both may have a network
    // of the same name.
    const several = new Set(nodes.map((node) => node.cloud?.account).filter(Boolean)).size > 1;
    const where = el("span", "font-mono text-xs text-muted-foreground",
      [network.subnet, network.region, several ? account : ""].filter(Boolean).join(" · "));
    where.title = `A private network in ${account}`;
    row.append(where);
  }
  row.append(el("span", "text-xs text-muted-foreground",
    `${members.length} machine${members.length === 1 ? "" : "s"}`));
  if (stopped) row.append(el("span", "text-xs font-medium text-destructive", `${stopped} stopped`));
  if (missing) row.append(el("span", "text-xs font-medium text-destructive", `${missing} gone at the provider`));
  if (unlinked && unlinked < members.length) row.append(el("span", "text-xs text-muted-foreground", `${unlinked} not linked`));
  if (running === members.length) row.append(el("span", "text-xs text-muted-foreground", "all running"));
  // The network's own count, so a box somebody added at the provider is one
  // press away from being watched rather than something to notice is missing.
  const unwatched = (network?.machines || 0) - members.length;
  if (unwatched > 0) {
    const more = el("button", "ml-auto cursor-pointer rounded-sm text-xs font-medium text-foreground underline underline-offset-4 hover:text-nav-current-foreground", `${unwatched} more not watched`);
    more.type = "button";
    more.dataset.sheetOpen = "networks";
    row.append(more);
  }
  return row;
}

// The groups that already exist, offered to the group boxes on the settings
// page. Typed rather than chosen — guard cannot know whether somebody's
// boundary is a VPC, a region or a floor — but suggesting the ones in use is
// what stops "VPC-1" and "vpc-1" from becoming two groups.
function fillGroupSuggestions() {
  const list = qs("#cluster-groups");
  if (!list) return;
  const names = [...new Set(nodes.map((node) => (node.group || "").trim()).filter(Boolean))].sort();
  list.replaceChildren(...names.map((name) => {
    const option = document.createElement("option");
    option.value = name;
    return option;
  }));
}

function cardFor(template, node, open = opened.has(node.id)) {
  const item = template.content.firstElementChild.cloneNode(true);
  item.dataset.nodeId = node.id;

  fillPowerStatus(item, node);
  for (const said of qsa("[data-node-paused]", item)) said.hidden = node.enabled;
  // The name is the way in to the machine's own page. A link rather than the
  // whole row, because the row is a disclosure — clicking it opens the fold, and
  // a row that navigated instead would take away the quick look.
  const name = qs("[data-node-name]", item);
  name.replaceChildren();
  const nameLink = el("a", "truncate font-medium hover:underline", node.name);
  nameLink.href = `/cluster/${node.id}`;
  // data-nav-link is what closes the mobile drawer on navigation, and what marks
  // this as one of guard's own links rather than an outbound one.
  nameLink.dataset.navLink = "true";
  name.append(nameLink);

  const lockBadge = qs("[data-node-lock-badge]", item);
  lockBadge.hidden = !node.locked;
  lockBadge.textContent = "locked";
  lockBadge.title = "Locked: the commands can only be run, never changed";

  const icon = qs("[data-node-icon]", item);
  if (node.has_icon) {
    icon.src = `/api/cluster/icon/${node.id}`;
    icon.hidden = false;
    icon.onerror = () => { icon.hidden = true; };
  }

  fillTags(item, node.tags);

  const actions = node.actions || [];
  showBody(item, open);
  const actionsHost = qs("[data-card-actions]", item);
  const actionTemplate = qs("[data-card-action-template]");
  actionsHost.replaceChildren(...actions.map((action) => {
    const chip = actionTemplate.content.firstElementChild.cloneNode(true);
    chip.dataset.actionId = action.id;
    qs("[data-card-action-name]", chip).textContent = action.name || "unnamed";
    qs("[data-card-action-command]", chip).textContent = action.command || "";
    const ranAt = realStamp(action.last_run_at);
    const last = qs("[data-card-action-last]", chip);
    if (ranAt) {
      last.textContent = action.last_error ? `${relativeTime(ranAt)} · failed` : `${relativeTime(ranAt)} · ok`;
      last.className = action.last_error
        ? "shrink-0 text-xs text-destructive empty:hidden"
        : "shrink-0 text-xs text-muted-foreground empty:hidden";
    }
    // The unattended half, on the card that gets scanned: the cadence, the
    // next fire, and — in the destructive tone, because it is the thing this
    // whole feature exists to surface — a budget that has been blown.
    const schedule = qs("[data-card-action-schedule]", chip);
    if (schedule) {
      schedule.textContent = scheduleLine(action);
      schedule.className = isStale(action)
        ? "truncate text-xs text-destructive empty:hidden"
        : "truncate text-xs text-muted-foreground empty:hidden";
    }
    // A machine without a stored login has nothing to run as. The commands
    // still show — they are part of what this machine *is* — but the button
    // says why it will not work instead of failing on the click.
    const runControl = qs("[data-card-run]", chip);
    if (!node.has_password || !node.ssh_address) {
      runControl.disabled = true;
      runControl.title = "This machine has no stored SSH login";
    }
    return chip;
  }));
  qs("[data-card-actions-empty]", item).hidden = actions.length > 0;

  fillCardEnv(item, node);
  fillCardInstances(item, node);
  fillHost(item, node);
  fillWhere(item, node);
  if (open) fillFacts(item, node);
  fillCloudCard(item, node, open);

  // The last output survives the three-second redraw: it lives in the
  // outputs map, and the card is rebuilt around it.
  // What was said about saving its settings belongs with the settings.
  const output = outputs.get(node.id);
  drawOutput(qs("[data-node-output]", item), output?.settings && !output.body ? null : output);
  return item;
}

// The head on its own when there is only something to say: an empty box under
// "Saved." reads as output that has not arrived.
function drawOutput(pane, output) {
  if (!pane) return;
  pane.hidden = !output;
  if (!output) return;
  qs("[data-node-output-head]", pane).textContent = output.head;
  const body = qs("[data-node-output-body]", pane);
  body.hidden = !output.body;
  setOutput(body, output.body);
}

// Where a machine is, in the row: its public address, its private one, and the
// firewall group in front of it. In columns where there is room, so a list can be
// read down; on a line under the name where there is not.
//
// The columns are the page's rather than the row's. A page where nothing is
// linked has none of them, and a machine that is not linked on a page where
// others are keeps them empty, or its CPU would stand under somebody's address.
function fillWhere(item, node) {
  const columns = nodes.some((other) => other.provider_instance_id);
  const cloud = node.cloud || {};
  const known = !!node.cloud && !cloud.missing && !!cloud.power_status;
  const inside = cloud.networks?.map((network) => network.ip).filter(Boolean) || [];
  if (!inside.length && cloud.private_ip) inside.push(cloud.private_ip);
  const cells = {
    public: cloud.public_ip ? [address(cloud.public_ip)] : [],
    private: inside.slice(0, 1).map(address),
    firewall: cloud.firewall ? [cloud.firewall.name] : [],
  };
  if (inside.length > 1) cells.private.push(` +${inside.length - 1}`);
  for (const cell of qsa("[data-head-where]", item)) {
    cell.classList.toggle("xl:flex", columns);
    const value = qs("[data-value]", cell);
    const said = cells[cell.dataset.headWhere];
    value.replaceChildren(...said);
    // "None" is an answer, and only a provider that was asked can give it.
    if (!said.length) value.append(known ? "none" : "—");
    value.classList.toggle("text-muted-foreground", !said.length);
    cell.title = cell.dataset.headWhere === "firewall" && known
      ? cloud.firewall ? firewallLine(cloud.firewall) : `No firewall group at ${providerName(node)}`
      : "";
  }
  const line = qs("[data-node-where]", item);
  if (line) {
    line.replaceChildren(...[
      cloud.public_ip && address(cloud.public_ip),
      inside[0] && address(inside[0]),
      cloud.firewall && el("span", "truncate font-sans", cloud.firewall.name),
    ].filter(Boolean));
  }
}

const firewallLine = (group) => [group.name, group.rules === undefined ? "" : `${group.rules} rule${group.rules === 1 ? "" : "s"}`].filter(Boolean).join(", ");

// An address is pressed to be copied: what it is for is the next terminal.
export function address(ip) {
  const button = el("button", "cursor-pointer truncate rounded-sm font-mono tabular-nums hover:text-nav-current-foreground hover:underline", ip);
  button.type = "button";
  button.dataset.copy = ip;
  button.title = `Copy ${ip}`;
  return button;
}

document.addEventListener("click", async (event) => {
  const button = event.target.closest("[data-copy]");
  if (!button) return;
  try {
    await navigator.clipboard.writeText(button.dataset.copy);
    button.textContent = "Copied";
    setTimeout(() => { button.textContent = button.dataset.copy; }, 1200);
  } catch {
    // Refused, or a page served without TLS, where there is no clipboard at all.
    // Selected is one keypress short of copied.
    getSelection().selectAllChildren(button);
  }
});

// Everything the provider says about where a machine is, once it is open: every
// address, every network, and what stands in front of it.
function fillFacts(item, node) {
  const host = qs("[data-cloud-facts]", item);
  if (!host) return;
  const cloud = node.cloud;
  host.hidden = !cloud || !cloud.power_status;
  if (host.hidden) return;
  const facts = [];
  const add = (term, ...said) => facts.push([term, said.filter(Boolean)]);
  const note = (value) => el("span", "text-muted-foreground", value);

  add("Public address", cloud.public_ip ? address(cloud.public_ip) : note("None"), cloud.public_ipv6 && address(cloud.public_ipv6));
  for (const network of cloud.networks || []) {
    add("Private network", network.ip ? address(network.ip) : note("Its address is on its way"),
      note(`${[network.name, network.subnet].filter(Boolean).join(", ")}, ${network.machines === 1 ? "alone on it" : `with ${network.machines - 1} other${network.machines === 2 ? "" : "s"}`}`));
  }
  if (cloud.private_ip) add("Private address", address(cloud.private_ip));
  else if (!cloud.networks?.length) add("Private network", note("None"));
  add("Firewall group", cloud.firewall ? firewallLine(cloud.firewall) : note(`None. ${providerName(node)} filters nothing in front of this machine.`));

  const name = [node.name_follows ? "" : node.name, note(nameNote(node))];
  if (node.name_follows && node.name_was) name.push(nameButton("own", `Use ${node.name_was}`));
  if (!node.name_follows && cloud.label && cloud.label !== node.name) name.push(nameButton("follow", `Use ${cloud.label}`));
  add("Name", ...name);

  host.replaceChildren(...facts.map(([term, said]) => {
    const row = el("div", "min-w-0");
    row.append(el("dt", "text-xs text-muted-foreground", term));
    const value = el("dd", "flex min-w-0 flex-wrap items-baseline gap-x-2 text-[.8125rem] leading-[1.25rem] wrap-anywhere");
    value.append(...said);
    row.append(value);
    return row;
  }));
}

function nameButton(which, label) {
  const button = el("button", "cursor-pointer rounded-sm font-medium underline underline-offset-4 hover:text-nav-current-foreground", label);
  button.type = "button";
  button.dataset.nameUse = which;
  return button;
}

// What the machine says about itself. Hidden entirely when sampling is off,
// because three empty bars on every card would be a page mostly about a
// feature nobody turned on.
//
// The numbers come with the node — the store attaches the latest sample the
// same way it attaches the latest check — so this draws and never fetches.
function fillHost(item, node) {
  const host = qs("[data-host]", item);
  if (!host) return;
  // The three meters live in the card's one metric grid and hide themselves;
  // this block is what is left — the load line, the hour of CPU, the
  // containers — and it goes when nothing is being sampled.
  // A machine with no login cannot answer CPU, memory or disk at all, so its
  // tiles go rather than standing empty — the same rule the monitors follow,
  // where unmeasurable is silence and not zero. A machine that has a login but
  // has not been sampled yet keeps them and shows a dash: guard is about to
  // fill them in.
  const sampled = !!node.stats_interval_seconds && !!node.ssh_address && !!node.has_password;
  for (const tile of qsa("[data-host-tile]", item)) tile.hidden = !sampled;
  // The columns are the page's, like the ones about where it is: one machine
  // without a login must not move every figure on its line sideways.
  const columns = nodes.some((other) => other.stats_interval_seconds && other.ssh_address && other.has_password);
  for (const cell of qsa("[data-head-stat]", item)) cell.classList.toggle("lg:flex", columns);
  for (const cell of qsa("[data-head-value]", item)) cell.textContent = "—";
  if (!sampled) { host.hidden = true; return; }
  host.hidden = false;

  const stats = node.stats;
  const error = qs("[data-host-error]", item);
  const note = qs("[data-host-note]", item);
  error.textContent = stats?.error || "";
  qs("[data-host-uptime]", item).textContent = stats?.uptime_seconds
    ? `up ${uptimeText(stats.uptime_seconds)}`
    : "";
  qs("[data-host-load]", item).textContent = stats && !stats.error
    ? `load ${stats.load_1.toFixed(2)} ${stats.load_5.toFixed(2)} ${stats.load_15.toFixed(2)}` +
      (stats.cpu_count ? ` · ${stats.cpu_count} vCPU` : "")
    : "";

  // A first sample has no CPU percentage: the kernel counts since boot, so a
  // rate needs two readings. A dash says that; 0% would say "idle", which is
  // a different and wrong thing.
  meter(item, "cpu", stats?.has_cpu ? stats.cpu_percent : null, stats?.has_cpu ? `${Math.round(stats.cpu_percent)}%` : "—");
  meter(item, "mem", percent(stats?.mem_used_kb, stats?.mem_total_kb),
    stats?.mem_total_kb ? `${kb(stats.mem_used_kb)} / ${kb(stats.mem_total_kb)}` : "—");
  meter(item, "disk", percent(stats?.disk_used_kb, stats?.disk_total_kb),
    stats?.disk_total_kb ? `${kb(stats.disk_used_kb)} / ${kb(stats.disk_total_kb)}` : "—");

  // The row head says the same three numbers as percentages, because a list is
  // scanned down a column: "94" three rows apart is a comparison, and "7.7 GB /
  // 29 GB" is a sentence you have to read. The full figure is one click away,
  // and is the title here.
  headStat(item, "cpu", stats?.has_cpu ? stats.cpu_percent : null,
    stats?.has_cpu ? `${Math.round(stats.cpu_percent)}% of ${stats.cpu_count || "?"} vCPU` : "not measured yet");
  headStat(item, "mem", percent(stats?.mem_used_kb, stats?.mem_total_kb),
    stats?.mem_total_kb ? `${kb(stats.mem_used_kb)} / ${kb(stats.mem_total_kb)}` : "no reading");
  headStat(item, "disk", percent(stats?.disk_used_kb, stats?.disk_total_kb),
    stats?.disk_total_kb ? `${kb(stats.disk_used_kb)} / ${kb(stats.disk_total_kb)}` : "no reading");

  cpuStrip(qs("[data-host-strip]", item), node.cpu_history || []);

  const containers = qs("[data-host-containers]", item);
  containers.replaceChildren(...(stats?.containers || []).map((container) => {
    const chip = el("span",
      `cn-badge inline-flex w-fit items-center gap-1 whitespace-nowrap ${container.up ? "border-primary/40 bg-primary/15 text-primary" : "cn-badge-variant-destructive"}`,
      container.name);
    chip.title = `${container.image || ""} · ${container.status}`.trim();
    return chip;
  }));
  // "No docker here" and "this login cannot reach the socket" are different
  // sentences, and the second one is a thing to go and fix.
  note.textContent = stats && !stats.error && !stats.containers?.length ? stats.docker_error || "" : "";
}

// One of the three machine figures in the row head. A machine that cannot
// answer keeps the column and shows a dash, or every figure after it on the line
// would sit under somebody else's heading.
function headStat(item, key, value, detail) {
  const cell = qs(`[data-head-stat="${key}"]`, item);
  if (!cell) return;
  const node = qs(`[data-head-value="${key}"]`, cell);
  if (value === null || value === undefined) {
    node.textContent = "—";
  } else {
    node.textContent = `${Math.round(value)}%`;
    // The one colour on the row: at nine tenths of anything, the number is the
    // reason somebody opened this page.
    node.className = value >= 90
      ? "font-mono text-sm tabular-nums text-destructive"
      : "font-mono text-sm tabular-nums";
  }
  cell.title = detail || "";
}

function percent(used, total) {
  if (!total) return null;
  return (used / total) * 100;
}

function meter(item, key, share, label) {
  const value = qs(`[data-host-value="${key}"]`, item);
  const bar = qs(`[data-host-bar="${key}"]`, item);
  if (!value || !bar) return;
  value.textContent = label;
  bar.style.width = share === null ? "0%" : `${Math.min(100, Math.max(0, share))}%`;
  // Past four fifths the bar stops being decoration: what happens next is the
  // machine running out of the thing it is measuring.
  bar.className = share !== null && share >= 80
    ? "h-full rounded-full bg-destructive"
    : share !== null && share >= 60
      ? "h-full rounded-full bg-warning"
      : "h-full rounded-full bg-primary";
}

function kb(value) {
  if (!value) return "0";
  const units = ["KB", "MB", "GB", "TB"];
  let size = value;
  let unit = 0;
  while (size >= 1024 && unit < units.length - 1) { size /= 1024; unit++; }
  return `${size >= 10 || unit === 0 ? Math.round(size) : size.toFixed(1)} ${units[unit]}`;
}

function uptimeText(seconds) {
  const days = Math.floor(seconds / 86400);
  if (days >= 1) return `${days}d`;
  const hours = Math.floor(seconds / 3600);
  if (hours >= 1) return `${hours}h`;
  return `${Math.max(1, Math.floor(seconds / 60))}m`;
}

// The last hour of CPU. A gap — a sample with no percentage, or one guard
// could not take — draws as an empty slot rather than a zero-height bar,
// because "nothing was measured" and "the machine was idle" are the two
// answers this strip most needs to keep apart.
function cpuStrip(host, history) {
  if (!host) return;
  host.replaceChildren(...history.slice(-60).map((percent) => {
    const bar = el("span", "w-full rounded-[1px]");
    if (percent < 0) {
      bar.style.height = "100%";
      bar.style.background = "var(--muted)";
      return bar;
    }
    bar.style.height = `${Math.max(6, Math.min(100, percent))}%`;
    bar.style.background = percent >= 80 ? "var(--destructive)" : "var(--primary)";
    return bar;
  }));
}

async function sampleNow(card, nodeID) {
  const note = qs("[data-host-note]", card);
  if (note) note.textContent = "Asking the machine…";
  try {
    await request("/api/cluster/stats", {
      method: "POST", headers: adminHeaders(),
      body: JSON.stringify({ node_id: nodeID }),
    });
    // The answer is already stored against the node, so the ordinary refresh
    // is what draws it — one path to the numbers rather than two.
    await refreshCluster();
  } catch (failure) {
    const error = qs("[data-host-error]", card);
    if (error) error.textContent = failure.message;
    if (note) note.textContent = "";
  }
}

// Open or shut one card's command list. Only that: the status, the address,
// the uptime and the tags are why the card is on screen, and folding them
// away would leave a row of names.
// Open or shut one row. The chevron turns, and the state is on the button for
// anything reading the page rather than looking at it.
function showBody(item, open) {
  const body = qs("[data-card-body]", item);
  if (body) body.hidden = !open;
  const toggle = qs("[data-card-toggle]", item);
  if (toggle) {
    toggle.setAttribute("aria-expanded", open ? "true" : "false");
    const chevron = qs("svg", toggle);
    if (chevron) chevron.style.transform = open ? "rotate(180deg)" : "";
  }
}

// The last sixty checks, oldest first. A single "up" badge cannot show a node
// that has been flapping all morning; sixty bars can.
function strip(host, history) {
  if (!host) return;
  host.replaceChildren(...history.slice(-60).map((ok) => {
    const bar = el("span", "w-full rounded-[1px]");
    bar.style.height = ok ? "100%" : "45%";
    bar.style.background = ok ? colours.up : colours.down;
    bar.style.opacity = ok ? "0.65" : "1";
    return bar;
  }));
  if (!history.length) host.replaceChildren(el("span", "text-xs text-muted-foreground", "no history"));
}

function readForm(form) {
  const node = {
    name: qs('[data-node="name"]', form).value.trim(),
    group: qs('[data-node="group"]', form).value.trim(),
    ssh_address: qs('[data-node="ssh"]', form).value.trim(),
  };
  // Only when there is one. An empty string means "forget the password", which
  // is a different request from "there was never one".
  const password = qs('[data-node="password"]', form).value;
  if (password) node.password = password;
  return node;
}

// Adding a machine is a wizard. A login is proved before the machine is stored,
// so this can take a few seconds, and the button says which of the two it is
// doing: one that looks idle meanwhile is one somebody presses twice.
wizard("machine-new", {
  check(step, form) {
    const password = qs('[data-node="password"]', form);
    const address = qs('[data-node="ssh"]', form);
    if (step === 1 && password.value && !address.value.trim()) {
      return { control: address, message: "A password needs an address to go with it." };
    }
    return null;
  },
  async submit(form) {
    const node = readForm(form);
    submitLabel("machine-new", node.ssh_address ? "Connecting…" : "Saving…");
    let saved;
    try {
      saved = await request("/api/cluster", { method: "POST", headers: adminHeaders(), body: JSON.stringify(node) });
    } finally {
      submitLabel("machine-new", "Add machine");
    }
    form.reset();
    closeWizard("machine-new");
    adopt(saved);
  },
});

// One save of a machine at a time. Each carries the whole machine, so two at once
// would each put back what the other had just changed: leaving the cadence field
// by pressing Save login is exactly that.
const saves = new Map();

function updateNode(id, changes, options) {
  const before = saves.get(String(id)) || Promise.resolve();
  const save = before.catch(() => {}).then(() => putNode(id, changes, options));
  saves.set(String(id), save);
  return save;
}

async function putNode(id, changes, { settled = true } = {}) {
  const node = nodes.find((item) => String(item.id) === String(id));
  if (!node) return;
  const saved = await request(`/api/cluster/${id}`, {
    method: "PUT",
    headers: adminHeaders(),
    body: JSON.stringify({
      name: node.name,
      // Sent with it, always: a name that is not the stored one reads as typed
      // by somebody, and one the provider changed a second ago is not.
      name_follows: node.name_follows,
      domain: node.domain || "",
      internal_url: node.internal_url || "",
      health_path: node.health_path || "",
      ssh_address: node.ssh_address || "",
      url: node.url,
      enabled: node.enabled,
      locked: node.locked,
      interval_seconds: node.interval_seconds,
      // Zero is an answer here, not a gap: it means "do not sample". Left out,
      // locking a machine turned its CPU, memory and disk readings off.
      stats_interval_seconds: node.stats_interval_seconds || 0,
      // Always sent, because the store writes both columns on every save:
      // left out, pausing a machine would quietly strip its labels and drop it
      // out of its group.
      tags: node.tags || [],
      group: node.group || "",
      // Sent for the same reason as tags and group: the store writes the
      // column on every save, so a pause that left it out would quietly
      // unpublish the machine.
      public_name: node.public_name || "",
      public: !!node.public,
      ...changes,
    }),
  });
  // Now and not before: until the server has said yes, what was typed is the only
  // copy of it, and an address it could not connect to is one to correct rather
  // than one to type again.
  adopt(saved, { settled });
}

// How often to sample a machine saves itself when it is changed. It is one number
// in the middle of a sentence, and the button that used to save it says "login".
//
// The first change goes at once. One made while that is on its way waits for it,
// and only the last of them is sent: an arrow held down is one answer, not ten.
async function saveCadence(id, value) {
  const saving = cadences.get(id)?.saving;
  cadences.set(id, { value, saving: true, note: "Saving…" });
  noteCadenceOf(id);
  if (saving) return;
  for (let wanted = cadences.get(id); wanted; wanted = cadences.get(id)) {
    let refused = "";
    try {
      // Not settled: a password half typed in the same panel is still unsaved.
      await updateNode(id, { stats_interval_seconds: wanted.value }, { settled: false });
    } catch (failure) {
      refused = failure.message;
    }
    if (cadences.get(id) !== wanted) continue;
    cadences.set(id, refused ? { value: wanted.value, note: refused, refused: true } : { note: "Saved." });
    noteCadenceOf(id);
    return;
  }
}

function noteCadence(panel, id) {
  const { note = "", refused = false } = cadences.get(id) || {};
  const said = qs("[data-cadence-note]", panel);
  said.textContent = note;
  said.classList.toggle("text-destructive", refused);
  said.classList.toggle("text-muted-foreground", !refused);
  qs('[data-node-field="stats_interval"]', panel).setAttribute("aria-invalid", String(refused));
}

function noteCadenceOf(id) {
  const panel = qs(`[data-cluster-rows] [data-node-id="${id}"] [data-node-detail]`);
  if (panel) noteCadence(panel, id);
}

// Save the panel: the addresses, the login, and the password only if somebody
// actually typed one. A save that always sent the password field would send the
// dots, which is how a stored password becomes the literal string "••••".
async function saveDetail(panel) {
  const item = panel.closest("[data-node-id]");
  const id = item.dataset.nodeId;
  const field = (name) => qs(`[data-node-field="${name}"]`, panel).value.trim();
  const changes = {
    group: field("group"),
    ssh_address: field("ssh_address"),
    tags: readTags(panel),
  };
  const node = nodes.find((candidate) => String(candidate.id) === id);
  if (node?.provider_instance_id) changes.name_follows = qs("[data-name-follow]", panel).checked;
  if (!changes.name_follows) changes.name = field("name");
  if (!changes.name_follows && !changes.name) throw new Error("Give the machine a name.");
  const password = qs("[data-node-password]", panel);
  if (password.dataset.changed) changes.password = password.value;
  if (changes.ssh_address && changes.password !== undefined) say(panel, "Connecting over SSH…");
  await updateNode(id, changes);
  say(panel, "Saved.");
}

async function saveActions(panel) {
  const item = panel.closest("[data-node-id]");
  const id = Number(item.dataset.nodeId);
  const actions = qsa("[data-action]", panel).map((row) => ({
    id: Number(row.dataset.actionId) || 0,
    name: qs('[data-action-field="name"]', row).value.trim(),
    command: qs('[data-action-field="command"]', row).value.trim(),
    schedule: qs('[data-action-field="schedule"]', row).value.trim(),
    // Typed in minutes, stored in seconds. Empty is not zero-with-a-meaning:
    // it is nobody watching this command, which is the default.
    stale_after_seconds: Math.round(Number(qs('[data-action-field="stale"]', row).value || 0) * 60),
  })).filter((action) => action.name || action.command);
  dirty.delete(id);
  const saved = await request("/api/cluster/actions", {
    method: "PUT",
    headers: adminHeaders(),
    body: JSON.stringify({ node_id: id, actions }),
  });
  // Refilled from the answer, here and now, rather than left to the next
  // three-second redraw. That redraw is skipped while the cursor is inside the
  // panel — which it always is, because saving is the click after typing — so
  // a new action would otherwise sit there with its Run button disabled until
  // somebody reloaded the page. Now it has its id, so it can be run.
  const node = nodes.find((candidate) => candidate.id === id);
  if (node) {
    node.actions = saved;
    fillActions(panel, node);
    publish(id);
  }
  say(panel, "Saved.");
}

// Run one stored action, or test the connection. Both come back as the same
// shape — output, exit code, how long it took — because to the person reading
// it they are the same question asked twice.
async function run(panel, body, path, label) {
  const item = panel.closest("[data-node-id]");
  const id = Number(item.dataset.nodeId);
  show(panel, id, `${label} — running…`, "");
  try {
    const result = await request(path, { method: "POST", headers: adminHeaders(), body: JSON.stringify(body) });
    const took = `${number.format(Math.round(result.duration_ms))} ms`;
    const ending = result.error
      ? `failed · ${result.error}`
      : result.exit_code === 0 ? `exit 0 · ${took}` : `exit ${result.exit_code} · ${took}`;
    show(panel, id, `${label} — ${ending}`,
      (result.output || "(no output)") + (result.truncated ? "\n… output truncated" : ""));
    await refreshCluster();
  } catch (failure) {
    show(panel, id, `${label} — ${failure.message}`, "");
  }
}

// What has run on this machine lately — scheduled or pressed — on the same
// pane a run's output lands on. The tracker is a list, not a dashboard: a
// scheduled command that has been failing since Tuesday says so in the fifth
// column of five lines, which is the whole thing anybody needs from it.
async function runHistory(card, id) {
  show(card, id, "History — loading…", "");
  const runs = await request(`/api/cluster/runs?node=${id}&limit=25`, { headers: adminHeaders() });
  if (!runs.length) {
    show(card, id, "History — nothing has run on this machine yet", "");
    return;
  }
  const lines = runs.map((entry) => {
    const when = new Date(entry.ran_at).toLocaleString();
    const outcome = entry.outcome || (entry.error || entry.exit_code ? "failed" : "ok");
    // A skip took no time, and a run that never connected took none worth
    // printing: "0 ms" reads as a command that finished instantly.
    const took = entry.duration_ms ? `${number.format(Math.round(entry.duration_ms))} ms` : "—";
    const why = entry.error ? ` · ${entry.error}` : "";
    return [
      when,
      entry.action_name || "(removed command)",
      entry.trigger || "manual",
      outcome,
      took,
    ].join("  ") + why;
  });
  show(card, id, `History — the last ${runs.length} run${runs.length === 1 ? "" : "s"}`, lines.join("\n"));
}

function show(panel, id, head, body) {
  const output = { head, body, settings: Boolean(panel.closest("[data-node-row]")) };
  outputs.set(id, output);
  // A save draws the row again, and what it has to say belongs on the new one.
  const live = panel.isConnected ? panel
    : qs(`[data-cluster-rows] [data-node-id="${id}"], [data-cluster-cards] [data-node-id="${id}"], [data-machine-card] [data-node-id="${id}"]`);
  if (live) drawOutput(qs("[data-node-output]", live), output);
}

// Whatever a panel has to say goes on its own output pane rather than the
// status line at the top of the page: with five machines listed, a message
// about one of them printed above all five is a message about none of them.
function say(panel, message) {
  const item = panel.closest("[data-node-id]");
  show(panel, Number(item.dataset.nodeId), message, outputs.get(Number(item.dataset.nodeId))?.body || "");
}

// Pin an instance to a machine, or hand it back to the automatic match.
// The server answers with the whole new arrangement, so the page settles on
// what was stored rather than on its own guess at the consequence.
async function assign(service, instance, nodeID) {
  const topology = await request("/api/cluster/assign", {
    method: "PUT",
    headers: adminHeaders(),
    body: JSON.stringify({ service, instance, node_id: nodeID }),
  });
  nodes = topology.groups.map((group) => group.node);
  renderTopology(topology);
  renderStat();
}

async function deleteNode(id) {
  const node = nodes.find((item) => String(item.id) === String(id));
  if (!node) return;
  const locked = node.locked;
  const yes = await ask({
    title: `Stop watching ${node.name}?`,
    body: locked
      ? "This machine is locked, so deleting it is the only way to change its login or its commands — and it takes the uptime history, the pinned host key and every saved command with it."
      : "Its uptime history and its saved commands go with it.",
    confirm: "Delete",
    phrase: locked ? node.name : "",
  });
  if (!yes) return;
  await request(`/api/cluster/${id}`, { method: "DELETE", headers: adminHeaders() });
  expanded.delete(Number(id));
  dirty.delete(Number(id));
  outputs.delete(Number(id));
  cadences.delete(Number(id));
  nodes = nodes.filter((item) => item !== node);
  publish(node.id);
}

// Enter in the tag box adds the tag. Typing a word and pressing return is
// what everybody does to a field like this, and the alternative is a trip to
// a button two controls away for every label.
document.addEventListener("keydown", (event) => {
  if (event.key !== "Enter" || !event.target.matches?.("[data-tag-input]")) return;
  event.preventDefault();
  const panel = event.target.closest("[data-node-detail]");
  if (panel) addTag(panel);
});

// Anything typed inside a panel holds off the three-second redraw until it is
// saved or the panel is closed. Without it, a password half-typed at the wrong
// moment is a password thrown away.
document.addEventListener("input", (event) => {
  const panel = event.target.closest?.("[data-node-detail]");
  if (!panel || event.target.matches('[data-node-field="stats_interval"]')) return;
  dirty.add(Number(panel.closest("[data-node-id]").dataset.nodeId));
  if (event.target.matches("[data-node-password]")) event.target.dataset.changed = "1";
});

document.addEventListener("change", (event) => {
  const select = event.target.closest?.("[data-instance-node]");
  if (select) {
    const row = select.closest("[data-service]");
    assign(row.dataset.service, row.dataset.instance, Number(select.value)).catch(reportOn(select));
  }
});

document.addEventListener("change", (event) => {
  if (!event.target.matches?.('[data-node-field="stats_interval"]')) return;
  const id = Number(event.target.closest("[data-node-id]").dataset.nodeId);
  // Emptied is not zero, which means "stop sampling": put back what is stored.
  if (event.target.value === "") {
    if (!cadences.get(id)?.saving) cadences.delete(id);
    event.target.value = cadences.get(id)?.value ?? nodeById(id)?.stats_interval_seconds ?? 0;
    noteCadenceOf(id);
    return;
  }
  saveCadence(id, Math.round(Number(event.target.value)));
});

// Whose name a machine carries, from the machine itself.
async function useName(id, which) {
  const node = nodes.find((candidate) => candidate.id === id);
  if (!node) return;
  await updateNode(id, which === "follow" ? { name_follows: true } : { name: node.name_was, name_follows: false });
}

document.addEventListener("change", (event) => {
  const follow = event.target.closest?.("[data-name-follow]");
  if (!follow) return;
  const panel = follow.closest("[data-node-detail]");
  const node = nodes.find((candidate) => String(candidate.id) === panel.closest("[data-node-id]").dataset.nodeId);
  if (!node) return;
  settleName(panel, node);
  if (!follow.checked) qs('[data-node-field="name"]', panel).select();
});

document.addEventListener("click", (event) => {
  const by = event.target.closest("[data-cluster-by] [data-by]");
  if (by) {
    layout = by.dataset.by;
    localStorage.setItem("guard.cluster.by", layout);
    render();
    return;
  }
  const use = event.target.closest("[data-name-use]");
  if (use) {
    use.disabled = true;
    useName(Number(use.closest("[data-node-id]").dataset.nodeId), use.dataset.nameUse).catch((failure) => {
      use.disabled = false;
      reportOn(use)(failure);
    });
    return;
  }

  // Ask one machine now rather than waiting out its cadence. No confirmation:
  // it is a fixed read-only command that changes nothing, which is the same
  // reason it is allowed on a locked machine.
  const sample = event.target.closest("[data-host-sample]");
  if (sample && !sample.disabled) {
    const card = sample.closest("[data-node-id]");
    sampleNow(card, Number(card.dataset.nodeId));
    return;
  }

  // A run from a card: the same confirmation and the same endpoint as the
  // settings panel, with the output landing on the card that asked.
  const cardRun = event.target.closest("[data-card-run]");
  if (cardRun && !cardRun.disabled) {
    const card = cardRun.closest("[data-node-id]");
    const chip = cardRun.closest("[data-card-action]");
    const actionID = Number(chip.dataset.actionId);
    const node = nodes.find((candidate) => String(candidate.id) === card.dataset.nodeId) || {};
    const name = qs("[data-card-action-name]", chip).textContent;
    const command = qs("[data-card-action-command]", chip).textContent;
    ask({
      title: `Run ${name} on ${node.name}?`,
      body: "This runs on the machine now, as the user in its SSH address.",
      detail: command,
      confirm: "Run it",
    }).then((yes) => {
      if (yes) run(card, { action_id: actionID }, "/api/cluster/run", name);
    });
    return;
  }

  // What has run on this machine lately.
  const historyButton = event.target.closest("[data-card-history]");
  if (historyButton) {
    const card = historyButton.closest("[data-node-id]");
    runHistory(card, Number(card.dataset.nodeId)).catch(reportOn(historyButton));
    return;
  }

  // Opening one row. The whole head line is the target, chevron included — a
  // 28-pixel arrow is a small thing to ask somebody to hit twenty times — but
  // not the controls inside it, or opening a machine and pressing a button on
  // it would be the same gesture.
  const cardHead = event.target.closest("[data-card-head]");
  if (cardHead && !event.target.closest("a, input, select, label, button:not([data-card-toggle])")) {
    const card = cardHead.closest("[data-node-id]");
    const id = Number(card.dataset.nodeId);
    const open = opened.delete(id) ? false : (opened.add(id), true);
    rememberOpened();
    showBody(card, open);
    // Filled on the way open rather than on every row of every redraw, and the
    // transfer behind it is a request to the provider.
    const node = nodes.find((candidate) => candidate.id === id);
    if (open && node) {
      fillFacts(card, node);
      fillCloudCard(card, node, true);
    }
    return;
  }

  // The chevron, or anywhere on the row that is not itself a control: a
  // 28-pixel arrow is a small target, and on a narrow card it is the first
  // thing to be pushed out of reach.
  const head = event.target.closest("[data-node-head]");
  const toggle = head && !event.target.closest("button:not([data-node-toggle]), input, a, label, select")
    ? head
    : null;
  if (toggle) {
    const item = toggle.closest("[data-node-id]");
    const id = Number(item.dataset.nodeId);
    const panel = qs("[data-node-detail]", item);
    if (expanded.delete(id)) {
      // Closing drops whatever was typed and not saved — which is why it is a
      // deliberate click rather than something a refresh can do.
      dirty.delete(id);
      if (!cadences.get(id)?.saving) cadences.delete(id);
      panel.hidden = true;
      turn(item, false);
      const node = nodes.find((candidate) => candidate.id === id);
      if (node) detail(item, node);
    } else {
      expanded.add(id);
      panel.hidden = false;
      turn(item, true);
      // Filled on the way open, not only on the next redraw. Most of the panel
      // is written on every render whether it is showing or not, but the parts
      // that cost a request — the cloud account's instances — are asked for
      // only when somebody is looking, and this is the moment they start.
      const node = nodes.find((candidate) => candidate.id === id);
      if (node) detail(item, node);
    }
    return;
  }

  const panel = event.target.closest("[data-node-detail]");
  if (panel) {
    handlePanel(event, panel);
    return;
  }

  const pause = event.target.closest("[data-node-pause]");
  if (pause) {
    const { nodeId } = pause.closest("[data-node-id]").dataset;
    const node = nodes.find((candidate) => String(candidate.id) === nodeId);
    pause.disabled = true;
    updateNode(nodeId, { enabled: !node?.enabled }).catch((failure) => {
      pause.disabled = false;
      reportOn(pause)(failure);
    });
    return;
  }

  const copy = event.target.closest("[data-node-duplicate]");
  if (copy) {
    duplicateNode(copy.closest("[data-node-id]").dataset.nodeId).catch(reportOn(copy));
    return;
  }
  const remove = event.target.closest("[data-node-delete]");
  if (remove) {
    deleteNode(remove.closest("[data-node-id]").dataset.nodeId).catch(reportOn(remove));
  }
});

// Copy a machine's shape onto a new one — the address, the cadence, the
// commands. Not the login: a password proved against one box proves nothing
// about another, and every stored login here is one that worked at least once.
async function duplicateNode(id) {
  const node = nodes.find((item) => String(item.id) === String(id));
  const copied = await request("/api/cluster/duplicate", {
    method: "POST",
    headers: adminHeaders(),
    body: JSON.stringify({ node_id: Number(id) }),
  });
  // Opened straight away, because a copy is not finished: it is paused, it has
  // no login, and it is pointing at the machine it was copied from.
  expanded.add(copied.id);
  adopt(copied);
  const status = qs("[data-cluster-status]");
  if (status) {
    status.textContent = `Copied ${node?.name || "that machine"} to ${copied.name}. It is paused, and it has no login yet.`;
  }
}

function handlePanel(event, panel) {
  const item = panel.closest("[data-node-id]");
  const id = Number(item.dataset.nodeId);
  const node = nodes.find((candidate) => candidate.id === id) || {};

  if (event.target.closest("[data-node-save]")) {
    saveDetail(panel).catch((failure) => say(panel, failure.message));
    return;
  }

  // Changing a password means typing the new one in full. There is nothing to
  // edit in place: the box is showing dots, not a value.
  const change = event.target.closest("[data-node-password-edit]");
  if (change) {
    const password = qs("[data-node-password]", panel);
    password.readOnly = false;
    password.value = "";
    password.placeholder = "the new password";
    password.dataset.changed = "1";
    password.focus();
    dirty.add(id);
    return;
  }

  const swatch = event.target.closest("[data-tag-swatch]");
  if (swatch) {
    panel.dataset.tagColour = swatch.dataset.tagSwatch;
    fillTagEditorSwatches(panel);
    return;
  }

  if (event.target.closest("[data-tag-add]")) {
    addTag(panel);
    return;
  }

  const removeTag = event.target.closest("[data-tag-remove]");
  if (removeTag) {
    removeTag.closest("[data-card-tag]").remove();
    dirty.add(id);
    say(panel, "Removed — press Save tags to keep it that way.");
    return;
  }

  if (event.target.closest("[data-node-ssh-test]")) {
    run(panel, { node_id: id }, "/api/cluster/ssh", "Connection test");
    return;
  }

  const lock = event.target.closest("[data-node-lock]");
  if (lock) {
    // Typed, because this one cannot be undone from anywhere in the product —
    // not this page, not another tab, not the API — and the only way past it is
    // deleting the machine.
    ask({
      title: `Lock ${node.name}?`,
      body: "The SSH address, the password and the list of commands are frozen for good: nothing can be added, edited or removed, here or through the API. The commands that exist can still be run. The only way back is deleting this machine.",
      confirm: "Lock forever",
      phrase: node.name,
    }).then((yes) => {
      if (yes) updateNode(id, { locked: true }).catch((failure) => say(panel, failure.message));
    });
    return;
  }

  if (event.target.closest("[data-action-add]")) {
    const template = qs("[data-action-row-template]");
    qs("[data-action-rows]", panel).append(actionRow(template, {}, false));
    const empty = qs("[data-action-empty]", panel);
    if (empty) empty.hidden = true;
    dirty.add(id);
    return;
  }

  if (event.target.closest("[data-actions-save]")) {
    saveActions(panel).catch((failure) => say(panel, failure.message));
    return;
  }

  const runner = event.target.closest("[data-action-run]");
  if (runner) {
    const row = runner.closest("[data-action]");
    const actionID = Number(row.dataset.actionId);
    const name = qs('[data-action-field="name"]', row).value.trim() || "this action";
    const command = qs('[data-action-field="command"]', row).value.trim();
    if (!actionID) {
      say(panel, "Save this action before running it.");
      return;
    }
    // The command in full, because "Reboot" is a label somebody chose and the
    // line underneath it is what actually happens.
    ask({
      title: `Run ${name} on ${node.name}?`,
      body: "This runs on the machine now, as the user in its SSH address.",
      detail: command,
      confirm: "Run it",
    }).then((yes) => {
      if (yes) run(panel, { action_id: actionID }, "/api/cluster/run", name);
    });
  }
}

// ask opens the one dialog on this page and resolves true if it was confirmed.
//
// A native <dialog>, so Escape, the focus trap and the inert background come
// from the browser. `phrase` makes it a typed confirmation: the button stays
// disabled until the machine's name is typed in full, which is what turns an
// irreversible act from something you click into something you notice.
export function ask({ title, body, detail = "", confirm: label = "Confirm", phrase = "" }) {
  const dialog = qs("[data-confirm]");
  // No dialog on this page — the overview draws the same rows without it — so
  // fall back rather than silently doing nothing.
  if (!dialog) return Promise.resolve(window.confirm(`${title}\n\n${body}`));

  qs("[data-confirm-title]", dialog).textContent = title;
  qs("[data-confirm-body]", dialog).textContent = body;
  qs("[data-confirm-detail]", dialog).textContent = detail;
  const ok = qs("[data-confirm-ok]", dialog);
  ok.textContent = label;

  const typed = qs("[data-confirm-typed]", dialog);
  const input = qs("[data-confirm-input]", dialog);
  typed.hidden = !phrase;
  input.value = "";
  qs("[data-confirm-phrase]", dialog).textContent = phrase;
  ok.disabled = !!phrase;
  input.oninput = () => { ok.disabled = input.value.trim() !== phrase; };

  // A dialog keeps the last answer it was given, and dismissing one with Escape
  // gives it none — so without this, confirming anything once made Escape mean
  // "yes" to the next question, whatever that was.
  dialog.returnValue = "";
  dialog.showModal();
  if (phrase) input.focus();
  else qs("[data-confirm-cancel]", dialog)?.focus();
  return new Promise((resolve) => {
    dialog.addEventListener("close", () => {
      // returnValue is the value of the button that submitted the form, and is
      // "" when the dialog was dismissed with Escape.
      resolve(dialog.returnValue === "ok" && (!phrase || input.value.trim() === phrase));
    }, { once: true });
  });
}

// A failed write has to say so somewhere the reader is already looking — most
// often it is a missing admin token, which is fixable but invisible.
function reportOn(node) {
  return (failure) => {
    const status = qs("[data-cluster-status]") || qs("[data-cluster-summary]");
    if (status) status.textContent = failure.message;
    else node.title = failure.message;
  };
}

// A machine's environment: a box of KEY=value lines, saved here and injected onto
// the machine.
//
// Two presses, and the difference between them is the whole feature. **Save**
// stores the variables in guard and touches nothing — it is somebody's intent,
// typed once, and a locked machine can still be edited. **Inject** writes them to
// the box: /etc/environment and a systemd drop-in, so everything on that machine
// that takes an environment takes the same one. That press is the one the lock
// refuses, and the one that asks first.
//
// The text is parsed on the server with the same dialect the vault's .env import
// uses, so nothing here has to know what a quoted multi-line value looks like.
function fillEnv(panel, node) {
  const box = qs("[data-env-text]", panel);
  if (!box) return;
  const state = node.env || {};
  const line = qs("[data-env-state]", panel);
  if (line) {
    const saved = realStamp(state.saved_at);
    const injected = realStamp(state.injected_at);
    line.textContent = !state.count
      ? "nothing saved yet"
      : [
        `${state.count} ${state.count === 1 ? "variable" : "variables"}`,
        saved ? `saved ${relativeTime(saved)}` : "",
        // The one thing this line exists to say: what is stored is not what the
        // machine has.
        injected ? `on the machine ${relativeTime(injected)}` : "never injected",
      ].filter(Boolean).join(" · ");
    line.className = envPending(state)
      ? "text-xs text-warning empty:hidden"
      : "text-xs text-muted-foreground empty:hidden";
  }
  // Loaded once per open row and then left alone: the values are not in the
  // machine list, and refetching under somebody typing would replace the box
  // mid-word.
  if (box.dataset.loaded === String(node.id)) return;
  box.dataset.loaded = String(node.id);
  box.value = "";
  request(`/api/cluster/env?node_id=${node.id}`, { headers: adminHeaders() })
    .then((answer) => {
      if (box.dataset.dirty === "true") return;
      // The server renders it: a value with a comment marker or a quote in it
      // has to come back the way a save will read it, and that is the same
      // function that writes the file.
      box.value = answer.text || "";
    })
    .catch((failure) => { qs("[data-env-skipped]", panel).textContent = failure.message; });
  const inject = qs("[data-env-inject]", panel);
  if (inject) inject.hidden = !!node.locked;
}

function envPending(state) {
  if (!state.count) return false;
  const injected = realStamp(state.injected_at);
  const saved = realStamp(state.saved_at);
  return !injected || (saved && injected < saved);
}

async function saveEnv(panel) {
  const item = panel.closest("[data-node-id]");
  const id = Number(item.dataset.nodeId);
  const box = qs("[data-env-text]", panel);
  const skipped = qs("[data-env-skipped]", panel);
  dirty.delete(id);
  box.dataset.dirty = "false";
  const answer = await request("/api/cluster/env", {
    method: "PUT",
    headers: adminHeaders(),
    body: JSON.stringify({ node_id: id, text: box.value }),
  });
  // Redrawn from what was stored, not from what was typed: a line guard could
  // not read is named here rather than silently dropped, and the box then shows
  // exactly what the machine will be given.
  box.value = answer.text || "";
  skipped.textContent = (answer.skipped || []).length
    ? `Not saved: ${answer.skipped.map((line) => `line ${line.line} (${line.reason})`).join(", ")}`
    : "";
  const node = nodes.find((candidate) => candidate.id === id);
  if (node) adopt({ ...node, env: answer.state });
  say(panel, `Saved ${answer.vars.length} ${answer.vars.length === 1 ? "variable" : "variables"} — press Inject to put them on the machine.`);
}

// Put them on the machine. The request carries a node id and nothing else: the
// variables come from the database and the paths are fixed in the server, so there
// is no shape of this call that writes chosen content to a chosen place.
async function injectEnv(panel, node) {
  const count = node.env?.count || 0;
  const yes = await ask({
    title: `Inject the environment on ${node.name}?`,
    body: "Writes /etc/environment and a systemd drop-in, keeping the previous copies as .guard-bak. Services already running keep their old environment until they are restarted.",
    detail: `${count} ${count === 1 ? "variable" : "variables"}`,
    confirm: "Inject it",
  });
  if (!yes) return;
  say(panel, "Injecting…");
  const answer = await request("/api/cluster/env/inject", {
    method: "POST",
    headers: adminHeaders(),
    body: JSON.stringify({ node_id: node.id }),
  });
  adopt({ ...node, env: answer.state });
  show(panel, node.id, `Injected ${answer.count} ${answer.count === 1 ? "variable" : "variables"} — restart a service to pick them up`, answer.output || "");
}

// One line on the operational card: what the machine's environment is, and the
// same press. Editing it stays in settings, where things are declared.
function fillCardEnv(item, node) {
  const wrap = qs("[data-card-env-wrap]", item);
  if (!wrap) return;
  const state = node.env || {};
  wrap.hidden = !state.count;
  if (!state.count) return;
  const note = qs("[data-card-env-note]", item);
  const injected = realStamp(state.injected_at);
  note.textContent = [
    `${state.count} ${state.count === 1 ? "variable" : "variables"}`,
    injected ? `on the machine ${relativeTime(injected)}` : "never injected",
    envPending(state) ? "· saved since" : "",
  ].filter(Boolean).join(" · ");
  note.className = envPending(state) ? "truncate text-xs text-warning" : "truncate text-xs text-muted-foreground";
  const inject = qs("[data-env-inject]", item);
  if (inject) {
    // A machine with no login has nothing to write with, and a locked one takes
    // nothing: the button says why rather than failing on the press.
    const why = node.locked ? "This machine is locked" : !node.has_password || !node.ssh_address ? "This machine has no stored SSH login" : "";
    inject.disabled = !!why;
    inject.title = why;
  }
}

document.addEventListener("input", (event) => {
  const box = event.target.closest("[data-env-text]");
  if (!box) return;
  box.dataset.dirty = "true";
  dirty.add(Number(box.closest("[data-node-id]").dataset.nodeId));
});

document.addEventListener("click", (event) => {
  const save = event.target.closest("[data-env-save]");
  if (save) {
    const panel = save.closest("[data-node-id]");
    saveEnv(panel).catch((failure) => say(panel, failure.message));
    return;
  }
  const inject = event.target.closest("[data-env-inject]");
  if (inject && !inject.disabled) {
    const item = inject.closest("[data-node-id]");
    const node = nodes.find((candidate) => String(candidate.id) === item.dataset.nodeId);
    if (node) injectEnv(item, node).catch((failure) => say(item, failure.message));
  }
});

// The machine page: /cluster/{id}.
//
// It draws the same card the list draws — from the same template, through the same
// fillers — so a section added to a machine appears here without being written
// twice. What this page adds is what a list has no room for: a command line for
// this machine and a terminal under it.
//
// One machine is one request. The list endpoint could be filtered in the browser,
// but a page somebody keeps open on one box should not be re-reading forty
// machines, their host stats and their tags every three seconds.
export async function refreshMachine() {
  const host = qs("[data-machine-card]");
  const page = qs("[data-machine]");
  if (!host || !page) return;
  const id = Number(page.dataset.machine);
  if (!id) return;
  try {
    await swr(`cluster.machine.${id}`, () => request(`/api/cluster/${id}`), (node, cached) => {
      // The one machine this page is about lives in the same array every renderer
      // here reads, so Run, Inject and the cloud strip find it without being told.
      nodes = nodes.filter((candidate) => candidate.id !== node.id).concat(node);
      drawMachine(host, node, cached);
    });
    noteMachine(nodes.find((node) => node.id === id), false);
  } catch (failure) {
    host.replaceChildren(el("p", "p-4 text-sm text-destructive", failure.message));
  }
}

// The bar over the page: which machine this is, and how it is.
function noteMachine(node, cached) {
  if (!node) return;
  const title = qs("[data-machine-name]");
  if (title) title.textContent = node.name;
  const note = qs("[data-machine-note]");
  if (note) {
    const power = powerStatus(node).label;
    note.textContent = [
      networkOf(node)?.name || typedGroup(node),
      power,
      node.locked ? "locked" : "",
      cached ? "from your last visit" : "",
    ].filter(Boolean).join(" · ");
  }
}

function drawMachine(host, node, cached) {
  const template = qs("[data-cluster-card-template]");
  if (!template) return;
  // Typing guard, the same one the list has: this card carries an environment box
  // and a cadence field, and rebuilding it under somebody mid-word is the one
  // thing a three-second refresh must not do.
  if (host.dataset.drawn === String(node.id) && (typing() || dirty.size)) return;

  // Always open. A page about one machine that starts folded is a page that makes
  // you click to see what you came for.
  const card = cardFor(template, node, true);
  const toggle = qs("[data-card-toggle]", card);
  if (toggle) toggle.hidden = true;
  const head = qs("[data-card-head]", card);
  if (head) head.classList.remove("cursor-pointer", "hover:bg-muted/30");
  host.replaceChildren(card);
  host.dataset.drawn = String(node.id);

  noteMachine(node, cached);
  const hint = qs("[data-machine-hint]");
  if (hint) {
    hint.textContent = node.locked
      ? "Locked — only this machine's stored commands can be run."
      : !node.has_password || !node.ssh_address
        ? "This machine has no stored SSH login."
        : "Connects as the user in this machine's SSH address. Session start and end are logged.";
  }
  const refused = !!node.locked || !node.has_password || !node.ssh_address;
  for (const control of qsa("[data-machine-interactive-open]")) {
    control.dataset.refused = refused ? "1" : "0";
    control.disabled = refused;
  }
  // The card's own output pane is redundant here — this page has a terminal — and
  // two panes showing different things is worse than one.
  const pane = qs("[data-node-output]", card);
  if (pane) pane.remove();
}

// ---------------------------------------------------------------------------
// The interactive terminal on /cluster/{id}.
// ---------------------------------------------------------------------------

// xterm is large enough that loading it on Home, Logs, or even the machine page
// before this button is pressed would be paying for a feature nobody used.
let interactiveTerminal = null;

function terminalStyles() {
  if (document.querySelector('link[data-xterm-styles]')) return Promise.resolve();
  return new Promise((resolve, reject) => {
    const link = document.createElement("link");
    link.rel = "stylesheet";
    link.href = "/static/xterm.css";
    link.dataset.xtermStyles = "";
    link.addEventListener("load", resolve, { once: true });
    link.addEventListener("error", () => reject(new Error("the terminal stylesheet could not be loaded")), { once: true });
    document.head.append(link);
  });
}

async function terminalModules() {
  await terminalStyles();
  const [{ Terminal }, { FitAddon }] = await Promise.all([
    import("/static/xterm.mjs"),
    import("/static/xterm-fit.mjs"),
  ]);
  return { Terminal, FitAddon };
}

function websocketProtocols() {
  const protocols = ["guard-terminal"];
  const auth = adminHeaders().Authorization || "";
  const token = auth.startsWith("Bearer ") ? auth.slice(7) : "";
  if (!token) return protocols;
  const bytes = new TextEncoder().encode(token);
  let binary = "";
  for (const byte of bytes) binary += String.fromCharCode(byte);
  protocols.push(`guard-token.${btoa(binary).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "")}`);
  return protocols;
}

function interactiveStatus(text, failed = false) {
  const status = qs("[data-machine-interactive-status]");
  if (!status) return;
  status.textContent = text;
  status.classList.toggle("text-destructive", failed);
  status.classList.toggle("text-muted-foreground", !failed);
}

function sendTerminal(frame) {
  const socket = interactiveTerminal?.socket;
  if (socket?.readyState === WebSocket.OPEN) socket.send(JSON.stringify(frame));
}

async function openInteractiveTerminal(node) {
  const panel = qs("[data-machine-interactive]");
  const container = qs("[data-machine-xterm]");
  const open = qs("[data-machine-interactive-open]");
  if (!panel || !container || !open || open.dataset.refused === "1") return;
  if (interactiveTerminal?.socket?.readyState === WebSocket.OPEN) {
    interactiveTerminal.term.focus();
    return;
  }
  closeInteractiveTerminal(false);
  panel.hidden = false;
  open.disabled = true;
  open.textContent = "Connecting…";
  interactiveStatus("Connecting…");
  container.replaceChildren();

  try {
    const { Terminal, FitAddon } = await terminalModules();
    // The dashboard tokens are valid CSS colours, including oklch(). xterm
    // accepts the same strings and therefore follows the active Guard theme.
    const styles = getComputedStyle(document.documentElement);
    const colour = (name, fallback) => styles.getPropertyValue(name).trim() || fallback;
    const term = new Terminal({
      cursorBlink: true,
      convertEol: false,
      scrollback: 5000,
      fontFamily: "ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace",
      fontSize: 12,
      theme: {
        background: colour("--background", "#09090b"),
        foreground: colour("--foreground", "#fafafa"),
        cursor: colour("--primary", "#a78bfa"),
        selectionBackground: colour("--accent", "#27272a"),
      },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(container);
    fit.fit();

    const scheme = location.protocol === "https:" ? "wss:" : "ws:";
    const socket = new WebSocket(`${scheme}//${location.host}/api/cluster/terminal/${node.id}`, websocketProtocols());
    socket.binaryType = "arraybuffer";
    const input = term.onData((data) => sendTerminal({ type: "input", data }));
    const resized = term.onResize(({ rows, cols }) => sendTerminal({ type: "resize", rows, cols }));
    const observer = new ResizeObserver(() => fit.fit());
    observer.observe(container);
    interactiveTerminal = { socket, term, fit, input, resized, observer };

    socket.addEventListener("open", () => {
      if (interactiveTerminal?.socket !== socket) return;
      fit.fit();
      sendTerminal({ type: "resize", rows: term.rows, cols: term.cols });
      interactiveStatus("Connected — live SSH PTY");
      open.textContent = "Terminal open";
      term.focus();
    });
    socket.addEventListener("message", (event) => {
      if (interactiveTerminal?.socket !== socket) return;
      if (event.data instanceof ArrayBuffer) term.write(new Uint8Array(event.data));
      else term.write(String(event.data));
    });
    socket.addEventListener("error", () => {
      if (interactiveTerminal?.socket === socket) interactiveStatus("Terminal connection failed", true);
    });
    socket.addEventListener("close", (event) => {
      if (interactiveTerminal?.socket !== socket) return;
      const detail = event.reason ? ` — ${event.reason}` : event.code !== 1000 ? ` — code ${event.code}` : "";
      interactiveStatus(`Disconnected${detail}`, event.code !== 1000);
      open.textContent = "Reconnect terminal";
      open.disabled = open.dataset.refused === "1";
    });
  } catch (failure) {
    interactiveStatus(failure.message || "Terminal could not start", true);
    open.textContent = "Interactive terminal";
    open.disabled = open.dataset.refused === "1";
  }
}

// hide=false is used before reconnecting: dispose the old emulator without
// folding the panel between two frames. Page unmount and Disconnect both hide.
export function closeInteractiveTerminal(hide = true) {
  const current = interactiveTerminal;
  interactiveTerminal = null;
  if (current) {
    current.observer?.disconnect();
    current.input?.dispose();
    current.resized?.dispose();
    if (current.socket?.readyState === WebSocket.OPEN || current.socket?.readyState === WebSocket.CONNECTING) current.socket.close(1000, "terminal closed");
    current.term?.dispose();
  }
  const panel = qs("[data-machine-interactive]");
  if (panel && hide) panel.hidden = true;
  const open = qs("[data-machine-interactive-open]");
  if (open) {
    open.textContent = "Interactive terminal";
    open.disabled = open.dataset.refused === "1";
  }
}

function machineNode() {
  const page = qs("[data-machine]");
  if (!page) return null;
  return nodes.find((candidate) => candidate.id === Number(page.dataset.machine)) || null;
}

document.addEventListener("click", (event) => {
  if (!qs("[data-machine]")) return;
  if (event.target.closest("[data-machine-interactive-open]")) {
    const node = machineNode();
    if (node) openInteractiveTerminal(node);
    return;
  }
  if (event.target.closest("[data-machine-interactive-close]")) {
    closeInteractiveTerminal();
    return;
  }
});
