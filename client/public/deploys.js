// The deploys page: what is running, what is being put out, and what happened —
// and the three wizards that make a template, name a group and start a deploy.
//
// Four things about this file are deliberate:
//
//   - **The runs are polled on the live tick, everything else is not.** Groups
//     and templates move when somebody saves a form; a run moves by itself,
//     machine by machine, and watching it is the entire point of deploying from
//     here rather than from a terminal. So `refreshDeploys` reads the lists on a
//     mount and after a save, and asks about the *active* runs every tick — one
//     small query against guard's own SQLite.
//   - **The mode is never chosen for you.** The wizard opens on the gated mode
//     every time, and the other one is labelled with what it actually costs. A
//     remembered "all at once" is how a staging habit reaches production.
//   - **Rollback is the deploy wizard with the answers filled in.** There is no
//     rollback path in this file that does anything the ordinary press does not
//     — which is why it can be trusted on the day it is used. It is offered on a
//     healthy row of the history and nowhere else (rollback.js says which ones).
//   - **What is reviewed is what is sent.** The machines go by id, always, so a
//     group edited in another tab while the wizard was open cannot widen it.
import { adminHeaders, ago, bytes, el, muted, qs, qsa, request, setOutput } from "./core.js";
import { ensure, forget } from "./store.js";
import { ask, clusterNodes } from "./cluster.js";
import { cloudMachines } from "./cloud.js";
import { attachEditor, paintYAML } from "./editor.js";
import { lastToTouch, machinesToGoBack } from "./rollback.js";
import { attachMenu, openSheet, sheetOpen } from "./sheet.js";
import { closeWizard, goTo, openWizard, submitLabel, wizard } from "./wizard.js";
import { composeProblem, newestFirst, publishedPort, registryFor, slug, taggedImages, taggedService, undelivered, unsetVariables, validTag } from "./compose.js";

let groups = [];
let templates = [];
let webhooks = [];
// The cloud accounts whole, and the machines guard watches: between them, which
// private networks there are and who on one can be deployed to.
let clouds = [];
let watched = [];
// The runs still going or stopped at a failure, and one page of the ones that
// are over.
let active = [];
let history = [];
let runTotal = 0;
let runPage = 0;
const runsPerPage = 10;

// What has answered at least once. Until all three have, the page says it is
// reading rather than that there is nothing.
const seen = { groups: false, templates: false, runs: false };

// What is folded open, and which logs. Here rather than in the DOM, because the
// tick redraws the rows and a fold that closed itself every three seconds would
// be a fold nobody can use.
const open = { groups: new Set(), runs: new Set(), templates: new Set(), logs: new Set(), live: new Set() };

const machines = (n) => (n === 1 ? "1 machine" : `${n} machines`);
const activeStatus = (run) => run.status === "running" || run.status === "awaiting";

export async function refreshDeploys(force = false) {
  if (!qs("[data-deploy-rows]")) return;
  if (force) renderAll();
  const work = [refreshRuns(force), pollInstalls()];
  if (force) work.push(refreshLists());
  await Promise.allSettled(work);
}

// The networks. On their own, because an account nobody has read yet takes its
// provider's time to answer, and none of it is what this page says first.
async function readNetworks() {
  const before = places().map((place) => place.id).join();
  await Promise.allSettled([
    ensure("cluster.cloud", cloudMachines, (answer) => { clouds = answer || []; }),
    clusterNodes().then((answer) => { watched = answer || []; }),
  ]);
  renderAll();
  if (places().some(isFresh)) await refreshState();
  if (places().map((place) => place.id).join() === before) return;
  // Somebody got to the question first. A form they have started is left alone.
  if (sheetOpen("deploy") && qs('form[data-wizard="deploy"]').dataset.step === "0") renderChoices();
  if (sheetOpen("group") && grouping && !("touched" in qs('form[data-wizard="group"]').dataset)) fillNetworks(groups.find((group) => group.id === grouping.id));
}

async function refreshLists() {
  readNetworks();
  try {
    await Promise.all([
      ensure("deploy.groups", () => request("/api/deploy/groups", { headers: adminHeaders() }), (answer) => {
        groups = answer || [];
        seen.groups = true;
        renderAll();
      }),
      ensure("deploy.templates", () => request("/api/deploy/templates", { headers: adminHeaders() }), (answer) => {
        templates = answer || [];
        seen.templates = true;
        renderAll();
      }),
      request("/api/webhooks", { headers: adminHeaders() }).then((answer) => { webhooks = answer || []; }, () => {}),
    ]);
    status("");
    await refreshState();
  } catch (failure) {
    status(failure.message);
  }
}

// The runs, and only as much of them as can have moved. While something is
// going that is the active ones. While nothing is, it is the newest row — one,
// not a page, because a run carries everything its machines printed and
// re-reading ten of them every three seconds to learn that nothing happened is
// how a page gets throttled off.
let newest = "";
let proved = "";

async function refreshRuns(force = false) {
  try {
    const answer = await request("/api/deploy/runs?active=true", { headers: adminHeaders() });
    const going = answer?.runs || [];
    const ended = active.some((run) => !going.some((other) => other.id === run.id));
    active = going;
    for (const run of active) watch("run", run.id, onRunFrame);
    for (const run of answered.keys()) if (!active.some((other) => other.id === run && other.status === "awaiting")) answered.delete(run);

    let stale = force || ended || !seen.runs;
    if (!stale && !active.length) {
      const top = await request("/api/deploy/runs?limit=1", { headers: adminHeaders() });
      stale = markOf(top?.runs?.[0]) !== newest;
    }
    if (stale) await readHistory();
    seen.runs = true;
    renderAll();

    // A machine that just came back healthy is running a different tag, and the
    // table says what each one is running.
    const mark = active.map((run) => `${run.id}:${tally(run).healthy}`).join(" ");
    if (stale || mark !== proved) {
      proved = mark;
      await refreshState();
    }
  } catch (failure) {
    status(failure.message);
  }
}

const markOf = (run) => (run ? `${run.id}/${run.status}` : "none");

async function readHistory() {
  const answer = await request(`/api/deploy/runs?limit=${runsPerPage}&offset=${runPage * runsPerPage}`, { headers: adminHeaders() });
  history = answer?.runs || [];
  runTotal = answer?.total || 0;
  // A page that has emptied out — the last run on it was pruned — steps back
  // rather than showing nothing.
  if (!history.length && runPage > 0) {
    runPage = Math.max(0, Math.ceil(runTotal / runsPerPage) - 1);
    return readHistory();
  }
  if (runPage === 0) newest = markOf(history[0]);
  for (const run of history) if (!(latest.get(run.group_id)?.id > run.id)) latest.set(run.group_id, run);
}

// The last run each group had, as far as the pages read so far go. Kept, so
// turning to an older page does not make the table forget.
const latest = new Map(); // groupID -> run

// What each machine is running, per service. Read from the same place rollback
// reads it: guard writes it only when a health check has passed, so it is never
// the tag that was on its way.
const running = new Map(); // nodeID -> [state]

async function refreshState() {
  const wanted = new Set(places().flatMap((group) => (group.nodes || []).map((node) => node.node_id)));
  await Promise.allSettled([...wanted].map(async (nodeID) => {
    running.set(nodeID, (await request(`/api/deploy/state?node_id=${nodeID}`, { headers: adminHeaders() })) || []);
  }));
  renderAll();
}

// ------------------------------------------------------------------- networks

const networkKey = (vpc) => `vpc/${vpc.account_id}/${vpc.id}`;
const byName = (a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0);

// Everybody on one private network, as the provider lists it.
function onNetwork(vpc) {
  const account = clouds.find((entry) => entry.account_id === vpc.account_id);
  return (account?.instances || []).filter((instance) => (instance.networks || []).some((network) => network.id === vpc.id));
}

// The ones on it guard does not watch, which is why a deploy does not reach them.
const strangers = (vpc) => onNetwork(vpc).filter((instance) => !instance.node_id).map((instance) => instance.name || instance.public_ip || instance.id);

// The machines guard watches on a network, as a group lists its members and in
// the order the server puts them in.
function networkMembers(vpc) {
  return onNetwork(vpc).map((instance) => watched.find((node) => node.id === instance.node_id)).filter(Boolean).sort(byName)
    .map((node) => ({ node_id: node.id, name: node.name, locked: Boolean(node.locked), has_password: Boolean(node.has_password && node.ssh_address) }));
}

const allNetworks = () => clouds.flatMap((account) => account.networks.map((network) => ({
  account_id: account.account_id, id: network.id, name: network.name, subnet: network.subnet, account: account.name,
}))).sort(byName);

// Everywhere a deploy can go: the groups, and then every private network nobody
// has made a group of. Choosing one of those is all it takes — the group is made
// with the deploy, because a list of machines the provider already keeps is not
// a thing to ask somebody to type out first.
function places() {
  const taken = new Set(groups.filter((group) => group.vpc).map((group) => networkKey(group.vpc)));
  const fresh = allNetworks().filter((vpc) => !taken.has(networkKey(vpc)) && onNetwork(vpc).length)
    .map((vpc) => ({ id: networkKey(vpc), name: vpc.name, vpc, nodes: networkMembers(vpc) }));
  return [...groups, ...fresh];
}

// Which network it is, for a list where two may have one name: a name at the
// provider is a label, and "Default private network" is on every second one.
function whichNetwork(vpc) {
  const network = allNetworks().find((other) => networkKey(other) === networkKey(vpc));
  const several = new Set(allNetworks().map((other) => other.account_id)).size > 1;
  return ["Private network", network?.subnet, several ? network?.account : ""].filter(Boolean).join(" · ");
}

const isFresh = (group) => typeof group?.id === "string";

// What a group is made of, after its count.
function membership(group) {
  const count = machines((group.nodes || []).length);
  if (!group.vpc) return count;
  if (group.vpc.missing) return `${count}. Its network is gone at the provider`;
  return `${count} on ${group.vpc.name === group.name ? "the private network" : group.vpc.name}`;
}

function strangersLine(group) {
  const names = group.vpc ? strangers(group.vpc) : [];
  if (!names.length) return null;
  const line = el("p", `py-2 text-xs ${muted}`, `${list(names)} ${names.length === 1 ? "is" : "are"} on this network and not watched, so a deploy does not reach ${names.length === 1 ? "it" : "them"}. `);
  const link = el("a", "font-medium text-foreground underline underline-offset-4", "Watch on Cluster");
  link.href = "/cluster";
  line.append(link);
  return line;
}

const stateOf = (nodeID, service) => (running.get(nodeID) || []).find((state) => state.service_name === service);

function status(message) {
  const note = qs("[data-deploy-status]");
  if (!note) return;
  note.textContent = message || "";
  note.hidden = !message;
  if (message) show("[data-deploy-loading]", false);
}

// ---------------------------------------------------------------- drawing rows

function clone(name) {
  return qs(`template[data-tpl="${name}"]`).content.firstElementChild.cloneNode(true);
}

function show(selector, visible, root = document) {
  const node = qs(selector, root);
  if (node) node.hidden = !visible;
}

const fill = (row, name, value) => { qs(`[data-${name}]`, row).textContent = value ?? ""; };
const paint = (node, value) => { node.style.background = value; };

// Every button in a row that carries this act. More than one, because the same
// thing can be on the row and in its menu.
function on(row, act, handler) {
  for (const button of qsa(`[data-act="${act}"]`, row)) button.onclick = handler;
}

function act(row, name, label, handler) {
  const button = qs(`[data-act="${name}"]`, row);
  button.hidden = false;
  if (label) (qs("[data-label]", button) || button).textContent = label;
  button.onclick = handler;
  return button;
}

function fold(row, kind, id) {
  const button = qs("[data-fold]", row);
  const isOpen = open[kind].has(id);
  button.setAttribute("aria-expanded", String(isOpen));
  button.onclick = () => {
    toggle(open[kind], id);
    renderAll();
  };
  qs("[data-body]", row).hidden = !isOpen;
  return isOpen;
}

function toggle(set, key) {
  if (!set.delete(key)) set.add(key);
}

// place puts rows in a host, and leaves the host alone when they are the rows it
// already has. The tick lands every three seconds: a redraw that changes nothing
// would close the menu somebody has open, drop the text they are selecting out
// of a log, and take the focus off the button they are about to press.
//
// The comparison is the markup itself rather than a key kept beside it, so there
// is no list of fields to forget one of. The handlers left behind are still
// right, because every one of them looks its row up by id when it is pressed.
function place(host, rows) {
  if (!host) return;
  const next = document.createElement("div");
  next.append(...rows);
  if (host.innerHTML === next.innerHTML) return;
  if (qs("[data-menu]:popover-open", host)) return;
  const selection = getSelection();
  if (selection && !selection.isCollapsed && host.contains(selection.anchorNode) && selection.toString()) return;

  const focused = host.contains(document.activeElement) ? pathTo(document.activeElement, host) : null;
  const scrolls = new Map(qsa("[data-pane-key]", host).map((pane) => [pane.dataset.paneKey, {
    top: pane.scrollTop,
    // At the end is where somebody following a log is, so that is where the
    // next lines leave them.
    end: pane.scrollTop + pane.clientHeight >= pane.scrollHeight - 8,
  }]));
  host.replaceChildren(...next.childNodes);
  for (const pane of qsa("[data-pane-key]", host)) {
    const was = scrolls.get(pane.dataset.paneKey);
    pane.scrollTop = was && !was.end ? was.top : pane.scrollHeight;
  }
  if (focused) resolve(focused, host)?.focus({ preventScroll: true });
}

// Which button had the focus, said in a way that survives the row being drawn
// again: the row's own key, then the button's place among that row's buttons.
function pathTo(node, host) {
  const row = node.closest("[data-row]");
  if (!row || !host.contains(row)) return null;
  return { row: row.dataset.row, at: qsa("button, input", row).indexOf(node) };
}

function resolve(path, host) {
  const row = qsa("[data-row]", host).find((node) => node.dataset.row === path.row);
  return row && qsa("button, input", row)[path.at];
}

function renderAll() {
  if (!qs("[data-deploy-rows]")) return;
  const ready = seen.groups && seen.templates && seen.runs;
  // A cached list is enough to draw the table from; only the first-visit list
  // has to wait for all three, because it is the one that says "nothing".
  const started = active.length > 0 || runTotal > 0 || history.length > 0;
  show("[data-deploy-loading]", !ready && !groups.length);
  show("[data-deploy-first]", ready && !started);
  show("[data-deploy-running]", groups.length > 0 && (started || !ready));
  show("[data-deploy-history]", history.some((run) => !activeStatus(run)));
  if (ready && !started) renderFirst();
  renderLive();
  renderGroups();
  renderHistory();
  renderCount("templates", templates.length);
  renderCount("groups", groups.length);
  if (sheetOpen("templates")) renderTemplateSheet();
  if (sheetOpen("groups")) renderGroupSheet();
}

function renderCount(name, count) {
  const pill = qs(`[data-deploy-count="${name}"]`);
  if (!pill) return;
  pill.textContent = count;
  pill.hidden = !count;
}

document.addEventListener("guard:sheet", (event) => {
  if (event.detail.name === "templates") renderTemplateSheet();
  if (event.detail.name === "groups") renderGroupSheet();
});

// ------------------------------------------------------------ the first visit

function renderFirst() {
  const somewhere = places().find((place) => (place.nodes || []).length);
  const state = {
    template: templates.length ? "done" : "now",
    group: somewhere ? "done" : templates.length ? "now" : "later",
    deploy: templates.length && somewhere ? "now" : "later",
  };
  const said = {
    template: templates.length ? `${templates[0].name} v${templates[0].version}` : "",
    group: somewhere?.name || "",
    deploy: "",
  };
  for (const step of qsa("[data-first]")) {
    step.dataset.state = state[step.dataset.first];
    qs("[data-first-done]", step).textContent = said[step.dataset.first];
  }
}

// ------------------------------------------------------------------- the words

const runWord = {
  healthy: "healthy", running: "running", awaiting: "waiting on you", cancelled: "stopped by you",
  failed: "failed", abandoned: "gave up waiting", interrupted: "interrupted by a restart",
};
const instanceWord = {
  pending: "waiting its turn", deploying: "pulling and starting", health_check: "checking its health",
  healthy: "healthy", failed: "failed", skipped: "not touched", interrupted: "interrupted",
};
const colour = {
  healthy: "var(--success)", failed: "var(--destructive)", abandoned: "var(--destructive)", interrupted: "var(--destructive)",
  awaiting: "var(--wait)", running: "var(--primary)", deploying: "var(--primary)", health_check: "var(--primary)",
};
const idle = "var(--faint-foreground)";

function tally(run) {
  const count = { healthy: 0, failed: 0, waiting: 0, all: (run.instances || []).length };
  for (const { status: at } of run.instances || []) {
    if (at === "healthy") count.healthy++;
    else if (at === "failed" || at === "interrupted") count.failed++;
    else if (at !== "skipped") count.waiting++;
  }
  return count;
}

const list = (names) => (names.length < 2 ? names.join("") : `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`);

// ---------------------------------------------------- what is happening now

// What a status is worth on a machine's segment. A failed one is full rather
// than stuck at 70%: the work is over, and a bar still creeping along under the
// word "failed" reads as something still happening.
const progress = { deploying: 45, health_check: 75, healthy: 100, failed: 100, interrupted: 100, skipped: 100 };

// The wire is ahead of the row by up to a tick, so it wins where it has
// something to say. Same words either way, only sooner.
function seenAs(instance) {
  const wire = live.get(`run/${instance.run_id}/${instance.node_id}`);
  if (!wire?.output || instance.error) return instance;
  return { ...instance, output: wire.output, status: wire.status || instance.status, containers: wire.containers || [] };
}

// How a machine is getting on, in one line: why it failed, or while it is being
// proved, what the health check last heard and which containers are in trouble.
// A failure's reason names them already.
function sayingOf(instance) {
  if (!instance) return "";
  if (instance.error || instance.status === "healthy") return instance.error || instance.health || "";
  const wrong = (instance.containers || []).filter((one) => one.trouble).map((one) => `${one.service} ${one.trouble}`);
  return [instance.health, wrong.join("; ")].filter(Boolean).join(". ");
}

// The runs that have been answered and have not moved yet, so the buttons do not
// offer the same question twice in the second before the runner picks it up.
const answered = new Map(); // runID -> decision

function renderLive() {
  const waiting = active.filter((run) => run.status === "awaiting");
  show("[data-deploy-live]", active.length > 0);
  const title = qs("[data-deploy-live-title]");
  if (title) title.textContent = waiting.length ? "Waiting on you" : "Happening now";
  // The one that needs somebody is on top, whatever started later.
  place(qs("[data-deploy-live-rows]"), [...waiting, ...active.filter((run) => run.status !== "awaiting")].map(liveRun));
}

function liveRun(run) {
  const row = clone("live-run");
  row.dataset.row = `live-${run.id}`;
  const instances = (run.instances || []).map(seenAs);
  const waiting = run.status === "awaiting";
  const count = tally({ instances });
  const stuck = instances.find((instance) => instance.status === "failed");
  const current = instances.find((instance) => instance.status === "deploying" || instance.status === "health_check");
  const what = `${run.template_name} ${run.tag}`;

  if (waiting && stuck) {
    row.toggleAttribute("data-waiting", true);
    const untouched = instances.filter((instance) => instance.status === "pending").map((instance) => instance.node_name);
    const left = Math.max(0, Math.ceil((new Date(run.awaiting_since).getTime() + 30 * 60_000 - Date.now()) / 60_000));
    fill(row, "headline", `${stuck.node_name} did not come back healthy`);
    fill(row, "line", `${what} to ${run.group_name} stopped at machine ${instances.indexOf(stuck) + 1} of ${count.all}. `
      + (untouched.length ? `${list(untouched)} ${untouched.length === 1 ? "has" : "have"} not been touched. ` : "")
      + `Gives up in ${left} min.`);
    fill(row, "error", stuck.error || "failed");
  } else {
    fill(row, "headline", `${run.rollback ? "Rolling back" : "Deploying"} ${run.group_name} to ${run.tag}`);
    fill(row, "line", run.mode === "parallel"
      ? `All ${machines(count.all)} at once, ${count.healthy} healthy so far.`
      : current
        ? `Machine ${instances.indexOf(current) + 1} of ${count.all}: ${current.node_name}, ${instanceWord[current.status]}.`
        : `${count.healthy} of ${count.all} healthy.`);
    fill(row, "error", sayingOf(current));
  }

  // One segment per machine, in the order they are reached.
  const segments = qs("[data-segments]", row);
  segments.setAttribute("role", "img");
  segments.setAttribute("aria-label", instances.map((instance) => `${instance.node_name}: ${instanceWord[instance.status]}`).join(", "));
  for (const instance of instances) {
    const segment = el("span", "h-1.5 min-w-0 flex-1 overflow-hidden rounded-full bg-line-idle");
    segment.title = `${instance.node_name}: ${instanceWord[instance.status]}`;
    const bar = el("span", "block h-full rounded-full transition-[width] duration-300");
    // Inline styles rather than classes: a width assembled from a number is a
    // class Tailwind can never find.
    bar.style.width = `${progress[instance.status] ?? 0}%`;
    paint(bar, instance.status === "healthy" ? "var(--line)" : colour[instance.status] || idle);
    segment.appendChild(bar);
    segments.appendChild(segment);
  }

  const id = run.id;
  const again = () => active.find((other) => other.id === id) || run;
  if (waiting && stuck) {
    const busy = answered.has(id);
    act(row, "retry", busy ? "Going on…" : "Retry", () => answer(id, "retry")).disabled = busy;
    act(row, "skip", `Skip ${stuck.node_name}`, () => answer(id, "skip")).disabled = busy;
    on(row, "stop", () => answer(id, "stop"));
  } else {
    on(row, "stop", () => cancelRun(again()));
  }

  const shown = open.live.has(id);
  const focus = stuck || current || instances[0];
  act(row, "log", shown ? "Hide details" : "Show details", () => {
    toggle(open.live, id);
    // The machine it is about, with its log already open: that is the press.
    if (open.live.has(id) && focus) open.logs.add(`${id}/${focus.node_id}`);
    renderAll();
  });
  const host = qs("[data-instances]", row);
  host.hidden = !shown;
  if (shown) host.append(...instances.map((instance) => instanceRow(run, instance)));
  return row;
}

function instanceRow(run, instance) {
  const row = clone("instance");
  const key = `${instance.run_id}/${instance.node_id}`;
  row.dataset.row = `instance-${key}`;
  paint(qs("[data-dot]", row), colour[instance.status] || idle);
  fill(row, "name", instance.node_name);
  fill(row, "state", instanceWord[instance.status] || instance.status);
  fill(row, "note", sayingOf(instance));
  if (instance.output) {
    const isOpen = open.logs.has(key);
    act(row, "log", isOpen ? "Hide logs" : "Logs", () => { toggle(open.logs, key); renderAll(); });
    qs("[data-logs]", row).hidden = !isOpen;
    if (isOpen) drawLogs(row, key, instance, containersOf(run, instance));
  }
  return row;
}

// Which log somebody asked to see on a machine: a container's name, or "" for
// what docker printed. Until they have asked, it is the one worth reading.
const chosenLog = new Map(); // `${runID}/${nodeID}` -> name

function logToShow(key, instance, containers) {
  const chosen = chosenLog.get(key);
  if (chosen === "" || containers.some((one) => one.name === chosen)) return chosen;
  if (instance.status === "healthy") return "";
  const wrong = containers.find((one) => one.trouble);
  if (wrong) return wrong.name;
  // The deployed one is first. Before the health check there is nothing it is
  // being asked, and what docker is doing is the news.
  return instance.status === "deploying" ? "" : containers[0]?.name || "";
}

function drawLogs(row, key, instance, containers) {
  const shown = logToShow(key, instance, containers);
  const one = containers.find((other) => other.name === shown);
  const twice = (service) => containers.filter((other) => other.service === service).length > 1;

  const tabs = qs("[data-log-tabs]", row);
  tabs.hidden = !containers.length;
  const tab = (name, label, dot) => {
    const button = clone("log-tab");
    fill(button, "name", label);
    button.setAttribute("aria-selected", String(name === shown));
    const mark = qs("[data-dot]", button);
    mark.hidden = !dot;
    if (dot) paint(mark, dot);
    button.onclick = () => { chosenLog.set(key, name); renderAll(); };
    return button;
  };
  if (containers.length) {
    tabs.append(tab("", "Deploy"), ...containers.map((other) => tab(other.name,
      twice(other.service) ? other.name : other.service,
      other.trouble ? colour.failed : other.state === "running" ? colour.healthy : idle)));
  }

  const state = qs("[data-log-state]", row);
  state.hidden = !one;
  if (one) {
    state.textContent = `${one.name}: ${one.trouble || one.state}`;
    state.toggleAttribute("data-wrong", Boolean(one.trouble));
  }

  const pane = qs("[data-output]", row);
  pane.dataset.paneKey = `log-${key}/${shown}`;
  // Through the ANSI renderer: `docker compose` and most application loggers
  // colour their output, and printed raw it is escape codes.
  setOutput(pane, one ? one.log ?? "Reading…" : instance.output);
  if (one?.log === "") pane.textContent = "It has printed nothing.";
}

// What a finished run's containers printed. The history arrives without it, so
// opening a row's logs is what reads it, once: a run that is over does not
// change.
const whole = new Map(); // runID -> run, or null while it is on its way

function containersOf(run, instance) {
  const listed = instance.containers || [];
  if (activeStatus(run)) return listed.map((one) => ({ ...one, log: one.log || "" }));
  if (!listed.length) return listed;
  if (!whole.has(run.id)) {
    whole.set(run.id, null);
    request(`/api/deploy/runs/${run.id}`, { headers: adminHeaders() }).then((answer) => {
      whole.set(run.id, answer);
      renderAll();
    }, (failure) => {
      // Forgotten rather than kept, so the next tick asks again.
      whole.delete(run.id);
      status(failure.message);
    });
  }
  const read = whole.get(run.id)?.instances.find((other) => other.node_id === instance.node_id);
  if (!read) return listed.map(({ log, ...one }) => one);
  return (read.containers || []).map((one) => ({ ...one, log: one.log || "" }));
}

async function answer(runID, decision) {
  answered.set(runID, decision);
  renderLive();
  try {
    await request("/api/deploy/resolve", {
      method: "POST", headers: adminHeaders(), body: JSON.stringify({ run_id: runID, decision }),
    });
    status("");
  } catch (failure) {
    answered.delete(runID);
    status(failure.message);
  }
  await refreshRuns();
}

async function cancelRun(run) {
  const { waiting } = tally(run);
  const yes = await ask({
    title: `Stop deploying ${run.group_name}?`,
    body: "Guard stops here and touches nothing after the machine it is on. It does not undo anything: machines already "
      + "deployed to keep what they were given, and the one in flight may have a container running that guard never "
      + "proved. Going back is a deploy of the last good tag.",
    detail: `${run.image}:${run.tag}\n${machines(waiting)} not finished`,
    confirm: "Stop the deploy",
  });
  if (!yes) return;
  try {
    await request("/api/deploy/cancel", { method: "POST", headers: adminHeaders(), body: JSON.stringify({ run_id: run.id }) });
    await refreshRuns();
  } catch (failure) {
    status(failure.message);
  }
}

// --------------------------------------------------------- what is running

function renderGroups() {
  place(qs("[data-deploy-rows]"), groups.map((group) => {
    const row = clone("group");
    const members = group.nodes || [];
    row.dataset.row = `group-${group.id}`;
    fill(row, "name", group.name);
    fill(row, "count", membership(group));

    const { said, drift } = versionsOf(group);
    const now = qs("[data-running]", row);
    now.textContent = said || "nothing from guard yet";
    if (!said) now.className = `text-sm ${muted}`;
    const pill = qs("[data-drift]", row);
    pill.hidden = !drift;
    if (drift) pill.textContent = `${drift} versions`;

    const last = lastOf(group);
    paint(qs("[data-last-dot]", row), last.colour);
    fill(row, "last", last.words);

    on(row, "deploy", () => deployGroup(group.id));
    on(row, "edit", () => openGroup({ id: group.id }));
    on(row, "remove", () => removeGroup(group.id));
    attachMenu(row, `menu-group-${group.id}`);

    if (fold(row, "groups", group.id)) {
      const body = qs("[data-body]", row);
      if (!members.length) body.append(el("p", `py-2 text-sm ${muted}`, group.vpc ? "Nothing guard watches is on this network." : "No machines in this group."));
      body.append(...members.map((member) => memberRow(group, member)));
      body.append(...[strangersLine(group)].filter(Boolean));
      if (group.left_out?.length) {
        const names = watched.filter((node) => group.left_out.includes(node.id)).map((node) => node.name);
        if (names.length) body.append(el("p", `py-2 text-xs ${muted}`, `Left out on purpose: ${list(names)}.`));
      }
      const hook = webhooks.find((other) => other.id === group.webhook_id);
      body.append(el("p", `py-2 text-xs ${muted}`, hook
        ? `A stopped deploy tells ${hook.name}.`
        : "Nobody is told when a deploy stops: it waits thirty minutes in silence."));
    }
    return row;
  }));
}

// What a group is running, in one line, and whether its machines agree. Two tags
// of one service in one group is the thing worth seeing at a glance: it means a
// rolling deploy stopped halfway. Two services on one machine is not that.
function versionsOf(group) {
  const services = new Map();
  for (const node of group.nodes || []) {
    for (const state of running.get(node.node_id) || []) {
      if (!state.current_tag) continue;
      if (!services.has(state.service_name)) services.set(state.service_name, new Set());
      services.get(state.service_name).add(state.current_tag);
    }
  }
  const said = [...services].map(([service, tags]) => `${services.size > 1 ? `${service} ` : ""}${[...tags].sort(newestFirst).join(" · ")}`).join(", ");
  const drift = Math.max(0, ...[...services.values()].map((tags) => tags.size));
  // A version on one of two machines is not what the group is running, and the
  // bare number would say it was.
  const all = (group.nodes || []).length;
  const have = (group.nodes || []).filter((node) => (running.get(node.node_id) || []).some((state) => state.current_tag)).length;
  if (said && have < all) return { said: `${said} on ${have} of ${all}`, drift: drift > 1 ? drift : 0 };
  return { said, drift: drift > 1 ? drift : 0 };
}

function lastOf(group) {
  const now = active.find((run) => run.group_id === group.id);
  if (now) return { colour: colour[now.status], words: now.status === "awaiting" ? `stopped ${ago(now.awaiting_since)}` : "deploying now" };
  const run = latest.get(group.id);
  if (run) return { colour: colour[run.status] || idle, words: `${runWord[run.status] || run.status} ${ago(run.started_at)}` };
  // Pruned, or further back than anybody has read: what the machines themselves
  // last came back healthy from.
  // Go writes a time that was never set as the year 1, so that is not a date.
  const proof = (group.nodes || []).flatMap((node) => running.get(node.node_id) || []).map((state) => state.updated_at).filter((at) => at > "0002").sort().at(-1);
  return proof ? { colour: colour.healthy, words: `healthy ${ago(proof)}` } : { colour: "transparent", words: "" };
}

function memberRow(group, member) {
  const row = clone("member");
  row.dataset.row = `member-${group.id}-${member.node_id}`;
  fill(row, "name", member.name);
  const warn = qs("[data-warn]", row);
  warn.hidden = !refusal(member);
  warn.textContent = refusal(member);

  // Every service this machine runs, not just this group's: the machine is
  // where a tag actually lives, and a group is only one way of naming it.
  const states = running.get(member.node_id) || [];
  fill(row, "tag", states.length
    ? states.map((state) => `${state.service_name}:${state.current_tag}${state.current_version ? ` v${state.current_version}` : ""}`).join("  ")
    : "nothing from guard yet");

  // Docker, over the login guard already has. Offered on every machine rather
  // than only after a deploy has failed for want of it: the press is idempotent
  // and a box that is already fine answers in one round trip saying so.
  const install = qs('[data-act="prepare"]', row);
  const report = installs.get(member.node_id);
  if (refusal(member)) install.hidden = true;
  else if (installing.has(member.node_id)) {
    install.textContent = "Installing…";
    install.disabled = true;
  } else {
    install.textContent = report && !report.error ? "Docker is ready" : "Install docker";
    install.onclick = () => prepareMachine(member);
  }
  if (report && (report.output || report.error)) {
    const pane = qs("[data-output]", row);
    pane.hidden = false;
    pane.dataset.paneKey = `install-${member.node_id}`;
    setOutput(pane, report.error ? `${report.output || ""}\n${report.error}` : report.output);
  }
  return row;
}

const refusal = (member) => (member.locked ? "locked" : member.has_password ? "" : "no login");

async function removeGroup(id) {
  const group = groups.find((entry) => entry.id === id);
  if (!group) return;
  const yes = await ask({
    title: `Remove ${group.name}?`,
    body: "The machines stay in the cluster and keep running what they are running. The deploys already recorded keep this group's name.",
    confirm: "Remove group",
  });
  if (!yes) return;
  await change(`/api/deploy/groups/${id}`, "deploy.groups");
}

async function change(path, key) {
  try {
    await request(path, { method: "DELETE", headers: adminHeaders() });
    forget(key);
    await refreshLists();
  } catch (failure) {
    status(failure.message);
  }
}

// ----------------------------------------------------------- installing docker

const installing = new Set(); // nodeID, while one is going
// The last thing each machine's install said, kept so a finished one still shows
// its output instead of blinking away the moment it succeeds.
const installs = new Map(); // nodeID -> report

async function prepareMachine(member) {
  const yes = await ask({
    title: `Install docker on ${member.name}?`,
    body: "Guard runs its own fixed command over this machine's stored SSH login: the compose plugin from the distribution if docker is already there, or Docker's own get.docker.com installer if it is not. A machine that already has both is left alone.",
    confirm: "Install",
  });
  if (!yes) return;
  try {
    await request("/api/deploy/prepare", { method: "POST", headers: adminHeaders(), body: JSON.stringify({ node_id: member.node_id }) });
    installing.add(member.node_id);
    watch("prepare", member.node_id, (frame) => {
      installs.set(member.node_id, { ...(installs.get(member.node_id) || {}), output: frame.output, running: !frame.done });
      if (frame.done) installing.delete(member.node_id);
      renderGroups();
    });
    renderGroups();
  } catch (failure) {
    status(`${member.name}: ${failure.message}`);
  }
}

// One poll per machine still installing, on the page's own tick. The answer
// lives on the server, so a reload mid-install picks up where the pane was
// rather than starting again.
async function pollInstalls() {
  if (!installing.size) return;
  await Promise.allSettled([...installing].map(async (nodeID) => {
    try {
      const report = await request(`/api/deploy/prepare?node_id=${nodeID}`, { headers: adminHeaders() });
      installs.set(nodeID, report);
      if (!report.running) installing.delete(nodeID);
    } catch {
      installing.delete(nodeID);
    }
  }));
  renderGroups();
}

// ------------------------------------------------------------------- history

function renderHistory() {
  // A run still going is the panel above, not a second time down here.
  place(qs("[data-run-rows]"), history.filter((run) => !active.some((other) => other.id === run.id) && !activeStatus(run)).map((run) => {
    const row = clone("run");
    row.dataset.row = `run-${run.id}`;
    const count = tally(run);
    paint(qs("[data-dot]", row), colour[run.status] || idle);
    fill(row, "group", run.group_name || "a deleted group");
    fill(row, "tag", run.tag);
    fill(row, "template", `${run.template_name} v${run.template_version}${run.rollback ? ", rollback" : ""}`);
    const word = qs("[data-status]", row);
    word.textContent = runWord[run.status] || run.status;
    if (colour[run.status]) word.style.color = colour[run.status];
    fill(row, "tally", run.status === "healthy" ? machines(count.all) : `${count.healthy} of ${count.all} healthy`);
    fill(row, "when", ago(run.started_at));

    // One icon at the end of the line, and which one is the run's own answer: a
    // deploy that worked is somewhere to go back to, and one that did not is
    // something to try again.
    const back = wayBack(run);
    if (back) {
      const button = iconAct(row, "rollback", `Roll back to ${run.tag}`, () => goBack(run));
      if (back.busy) {
        button.disabled = true;
        button.title = `${run.group_name} is being deployed to right now`;
      }
    } else if (run.status !== "healthy" && !run.image_gone) {
      iconAct(row, "retry", `Retry ${run.tag}`, () => repeatRun(run));
    }

    if (fold(row, "runs", run.id)) {
      const gone = run.image_gone ? ". The registry clean-up has removed this image since, so it cannot be deployed again" : "";
      fill(row, "detail", `${run.image}:${run.tag}, ${run.mode === "parallel" ? "all at once" : "one at a time"}, ${new Date(run.started_at).toLocaleString()}${gone}`);
      // Not beside the way back: deploying an old version again is that, under
      // another name.
      if (!back && !run.image_gone) act(row, "again", run.status === "healthy" ? "Deploy again" : "Retry", () => repeatRun(run));
      qs("[data-instances]", row).append(...(run.instances || []).map((instance) => instanceRow(run, instance)));
    }
    return row;
  }));

  const pager = qs("[data-run-pager]");
  if (!pager) return;
  // One page of history is not a pager, it is two disabled buttons.
  pager.hidden = runTotal <= runsPerPage;
  const first = runPage * runsPerPage + 1;
  qs("[data-run-page-summary]", pager).textContent = `${first} to ${Math.min(first + history.length - 1, runTotal)} of ${runTotal}`;
  qs('[data-run-page="previous"]', pager).disabled = runPage === 0;
  qs('[data-run-page="next"]', pager).disabled = first + runsPerPage > runTotal;
}

const knownRuns = () => [...active, ...latest.values(), ...history];

function iconAct(row, name, label, handler) {
  const button = act(row, name, "", handler);
  button.title = label;
  button.setAttribute("aria-label", label);
  return button;
}

// What going back to this run would mean now: which machines it would change,
// the run standing in the way if one is waiting on somebody, and whether one is
// moving. Null where there is nothing to go back to — or nothing to go back
// with, because the template that says how has been deleted.
function wayBack(run) {
  const group = groups.find((entry) => entry.id === run.group_id);
  if (!group || !templates.some((entry) => entry.id === run.template_id)) return null;
  const nodes = machinesToGoBack(run, {
    nodes: (group.nodes || []).filter((node) => !refusal(node)),
    stateOf, runs: knownRuns(),
  });
  if (!nodes.length) return null;
  const holding = active.filter((other) => (other.instances || []).some((instance) => nodes.includes(instance.node_id)));
  return {
    group, nodes, busy: holding.some((other) => other.status !== "awaiting"),
    waiting: holding.find((other) => other.status === "awaiting")?.id || 0,
  };
}

// The ordinary wizard with every answer filled in, open on the review. The
// version is the one that run was proved with rather than the newest: the tag
// alone, put back under an edited compose file, is a pair nobody ever ran.
//
// A run stopped at a failure is holding its machines, so going back starts by
// letting go of them. Not until the last press, though: until then somebody is
// still deciding, and the stopped run is still their way on.
function goBack(run) {
  const back = wayBack(run);
  if (!back || back.busy) return;
  openDeploy({
    group: back.group.id, nodes: back.nodes, template: run.template_id, tag: run.tag, version: run.template_version,
    rollback: true, stops: back.waiting, step: 3,
  });
}

function turnPage(by) {
  runPage = Math.max(0, runPage + by);
  readHistory().then(renderAll, (failure) => status(failure.message));
}

// Retry is a new run, not a resurrection of the old one: the row that failed is
// a record of something that happened, and rewriting it would lose the only
// account of it. The same rule rollback follows — there is one deploy path, and
// everything else fills its answers in.
function repeatRun(run) {
  const group = groups.find((entry) => entry.id === run.group_id);
  const template = templates.find((entry) => entry.id === run.template_id);
  if (!group || !template) {
    status(`That ${group ? "template" : "group"} has been deleted, so there is nothing to deploy again.`);
    return;
  }
  // After a failure, only the machines that did not come back healthy:
  // redeploying the ones that passed their gate would be replacing working
  // containers to fix a different machine.
  const wanted = (run.instances || []).filter((instance) => run.status === "healthy" || instance.status !== "healthy");
  openDeploy({
    group: group.id, template: template.id, tag: run.tag, version: run.template_version,
    // The one place a remembered mode is right: this is repeating something
    // that already happened, not choosing afresh.
    mode: run.mode, rollback: Boolean(run.rollback), nodes: wanted.map((instance) => instance.node_id), step: 3,
  });
}

// ---------------------------------------------------------------- streaming
//
// The tick is what the page is built on and what it falls back to; this is the
// live wire on top. An EventSource per thing being watched, opened when
// something is actually happening and closed the moment it stops — a stream held
// open for a finished deploy is a socket doing nothing.
//
// Every frame is a superset of the last, so a dropped connection costs nothing:
// the browser reconnects on its own, and the tick has the row anyway.
const streams = new Map(); // `${kind}/${id}` -> EventSource
// What the wire has said, ahead of the row.
const live = new Map(); // `${kind}/${id}/${nodeID}` -> {status, output}

function onRunFrame(frame) {
  // A frame saying the run is over is a prompt to go and read the finished row,
  // not to draw the one in hand: the buttons are decided by the run's status,
  // and the copy held here still says it is running.
  if (frame.done) refreshRuns();
  else renderLive();
}

function watch(kind, id, onFrame) {
  const key = `${kind}/${id}`;
  if (streams.has(key)) return;
  const source = new EventSource(`/api/deploy/stream?${kind === "run" ? "run" : "node"}=${id}`);
  streams.set(key, source);
  source.addEventListener("frame", (event) => {
    let frame;
    try { frame = JSON.parse(event.data); } catch { return; }
    live.set(`${kind}/${id}/${frame.node_id}`, frame);
    onFrame(frame);
    if (frame.done) unwatch(kind, id);
  });
  // An error is a dropped connection, and EventSource reconnects by itself. It
  // is only worth closing when the thing being watched is over, which the tick
  // finds out anyway.
  source.onerror = () => {
    if (source.readyState === EventSource.CLOSED) streams.delete(key);
  };
}

function unwatch(kind, id) {
  const key = `${kind}/${id}`;
  streams.get(key)?.close();
  streams.delete(key);
}

// The outlet is about to throw this page away. Every open socket goes with it —
// a stream nobody is looking at is a stream that should not be open.
export function closeDeployStreams() {
  for (const source of streams.values()) source.close();
  streams.clear();
  live.clear();
  whole.clear();
}

// ---------------------------------------------------------- the deploy wizard

// What the wizard is about to do. The form holds what somebody typed; this holds
// what they chose, because a machine list is not a field.
let plan = null;

// deployGroup is the button on a group's row: where is already answered.
function deployGroup(id) {
  if (!templates.length) return openTemplate({ after: () => deployGroup(id) });
  openDeploy({ group: id, step: 1 });
}

// newDeploy is the button in the bar. With nothing set up yet it asks for what is
// missing first and carries on from there, rather than opening a wizard whose
// first question has no answers.
function newDeploy() {
  if (!templates.length) return openTemplate({ after: newDeploy });
  const all = places();
  if (!all.length) return openGroup({ after: newDeploy });
  openDeploy({ group: all.length === 1 ? all[0].id : 0 });
}

function openDeploy({ group = 0, nodes = null, template = 0, version = 0, tag = "", mode = "sequential", rollback = false, stops = 0, step = 0 }) {
  const form = qs('form[data-wizard="deploy"]');
  if (!form) return;
  form.reset();
  // picked is whether somebody chose the template or guard guessed it from the
  // group. A guess is made again when the group changes; a choice is kept.
  plan = { group, nodes: new Set(), template, version, rollback, stops, picked: Boolean(template) };
  chooseGroup(group, nodes);
  if (!template) plan.template = usualTemplate(group);
  qs("[data-deploy-tag]", form).value = tag;
  for (const radio of qsa('[name="deploy-mode"]', form)) radio.checked = radio.value === mode;
  const only = plan.nodes.size === 1 ? nodeName([...plan.nodes][0]) : "";
  qs("[data-deploy-title]").textContent = rollback ? `Roll back ${only || groupOf()?.name || ""}` : step === 0 ? "New deploy" : `Deploy to ${only && nodes ? only : groupOf()?.name || ""}`;
  tagFilter = "";
  renderChoices();
  fillTemplates();
  // A press on a group's row skips "Where", unless nothing in it can be deployed
  // to: then that step is the answer, and three more before it is a waste.
  const start = plan.nodes.size ? step : 0;
  openWizard("deploy", { step: start, free: start === 3 });
}

const groupOf = () => places().find((entry) => entry.id === plan?.group);
const templateOf = () => templates.find((entry) => entry.id === plan?.template);
const nodeName = (id) => groupOf()?.nodes?.find((node) => node.node_id === id)?.name || "";
const modeOf = () => qs('[name="deploy-mode"]:checked')?.value || "sequential";
const tagOf = () => qs("[data-deploy-tag]")?.value.trim() || "";
const chosen = () => (groupOf()?.nodes || []).filter((node) => plan.nodes.has(node.node_id));

// Why this machine cannot be in a deploy right now, in the words the server
// would refuse it with. A run being replaced by this one is not a reason.
function blocked(node) {
  if (node.locked) return "locked, so a deploy refuses it";
  if (!node.has_password) return "no SSH login, so guard cannot reach it";
  const holding = active.find((run) => run.id !== plan.stops && (run.instances || []).some((instance) => instance.node_id === node.node_id));
  if (!holding) return "";
  return holding.status === "awaiting" ? "held by the deploy that is waiting on you" : "being deployed to right now";
}

function chooseGroup(id, only = null) {
  plan.group = id;
  plan.nodes = new Set((groupOf()?.nodes || [])
    .filter((node) => !blocked(node) && (!only || only.includes(node.node_id)))
    .map((node) => node.node_id));
}

// The template this group was last deployed with, because it is nearly always the
// one it is about to be deployed with again.
function usualTemplate(groupID) {
  const last = latest.get(groupID)?.template_id
    || (places().find((entry) => entry.id === groupID)?.nodes || []).flatMap((node) => running.get(node.node_id) || []).find((state) => state.template_id)?.template_id;
  return templates.some((entry) => entry.id === last) ? last : templates[0]?.id || 0;
}

function renderChoices() {
  const host = qs("[data-deploy-choices]");
  if (!host) return;
  host.replaceChildren(...places().map((group) => {
    const row = clone("group-choice");
    const nodes = group.nodes || [];
    const radio = qs("[data-pick-group]", row);
    radio.value = group.id;
    radio.checked = group.id === plan.group;
    fill(row, "name", group.name);
    const others = group.vpc ? strangers(group.vpc).length : 0;
    qs("[data-network]", row).hidden = !group.vpc;
    if (group.vpc) qs("[data-network-is]", row).textContent = whichNetwork(group.vpc);
    fill(row, "line", [
      nodes.length ? `${machines(nodes.length)}: ${nodes.map((node) => node.name).join(", ")}` : group.vpc ? "Nothing on it is watched by guard yet" : "No machines in it yet",
      others && nodes.length ? `${others} more on it ${others === 1 ? "is" : "are"} not watched` : "",
    ].filter(Boolean).join(". "));
    const list = qs("[data-machines]", row);
    list.hidden = !radio.checked || !nodes.length;
    if (!list.hidden) list.append(...nodes.map(machineChoice));
    return row;
  }));
}

function machineChoice(node) {
  const row = clone("machine-choice");
  const box = qs("[data-pick]", row);
  const why = blocked(node);
  box.value = node.node_id;
  box.checked = plan.nodes.has(node.node_id);
  box.disabled = Boolean(why);
  fill(row, "name", node.name);
  const note = qs("[data-note]", row);
  note.toggleAttribute("data-warn", Boolean(why));
  note.textContent = why || (running.get(node.node_id) || []).map((state) => `${state.service_name}:${state.current_tag}`).join("  ");
  if (!why) note.classList.add("font-mono");
  return row;
}

function fillTemplates() {
  const picker = qs("[data-deploy-template]");
  picker.replaceChildren(...templates.map((entry) => new Option(entry.name, entry.id)));
  picker.value = String(plan.template);
  fillVersions();
}

function fillVersions() {
  const picker = qs("[data-deploy-version]");
  const template = templateOf();
  const versions = template?.versions?.length ? template.versions : template ? [{ version: template.version }] : [];
  picker.replaceChildren(...versions.map((entry, index) => new Option(index === 0 ? `v${entry.version} (newest)` : `v${entry.version}`, entry.version)));
  // A retry pins the version that actually ran, not the newest: repeating a run
  // against a template somebody edited since is not a repeat.
  if (!versions.some((entry) => entry.version === plan.version)) plan.version = versions[0]?.version || 0;
  picker.value = String(plan.version);
}

// --- the tags

// Behind these is somebody's provider API, not guard's database, so they are
// read when the step that needs them is reached and kept for the session.
let registries = null;
const tagLists = new Map(); // image -> {tags} | {problem}
let tagFilter = "";

async function loadTags(force = false) {
  const image = templateOf()?.image || "";
  if (!force && tagLists.has(image)) return renderTags();
  tagLists.set(image, { loading: true });
  renderTags();
  try {
    if (force || !registries) registries = await request("/api/registries", { headers: adminHeaders() });
    const found = registryFor(image, registries);
    if (!found.registry) {
      // Naming both sides, because the two strings being compared are the whole
      // of the problem and neither is on screen anywhere else.
      tagLists.set(image, { problem: `No registry here holds ${image || "that image"}${found.held.length ? ` (they hold ${found.held.join(", ")})` : ""}, so type the tag.` });
    } else {
      const tags = await request(`/api/registries/tags?account=${found.account}&registry=${encodeURIComponent(found.registry)}&repo=${encodeURIComponent(found.repo)}`, { headers: adminHeaders() });
      tagLists.set(image, { tags: (tags || []).sort((a, b) => newestFirst(a.name, b.name)) });
    }
  } catch (failure) {
    tagLists.set(image, { problem: `${failure.message} You can still type the tag.` });
  }
  renderTags();
}

function renderTags() {
  const host = qs("[data-deploy-tags]");
  const note = qs("[data-deploy-tags-note]");
  if (!host || !note || !plan) return;
  const template = templateOf();
  const image = template?.image || "";
  const { tags = [], problem = "", loading = false } = tagLists.get(image) || {};
  const picked = tagOf();
  const on = new Set(chosen().map((node) => stateOf(node.node_id, template?.service_name)?.current_tag).filter(Boolean));
  const matching = tags.filter((tag) => tag.name.toLowerCase().includes(tagFilter.toLowerCase()));
  host.replaceChildren(...matching.slice(0, 100).map((tag) => {
    const row = clone("tag-choice");
    row.dataset.tagChoice = tag.name;
    row.setAttribute("aria-pressed", String(tag.name === picked));
    fill(row, "name", tag.name);
    fill(row, "note", on.has(tag.name) ? "running now" : tag.size_bytes ? bytes(tag.size_bytes) : "");
    return row;
  }));
  if (loading) note.textContent = `Reading the tags of ${image}…`;
  else if (problem) note.textContent = problem;
  else if (!tags.length) note.textContent = `${image} has no tags yet.`;
  else if (!matching.length) note.textContent = `No tag of ${image} matches that. It can be deployed anyway if the registry has it.`;
  else if (matching.length > 100) note.textContent = `The first 100 of ${matching.length}, from ${image}. Type to narrow them.`;
  else note.textContent = `From ${image}. Not listed? Type it.`;
}

// --- the review

// A template at one version, which is what its health path has to be read from:
// an older version was proved by whatever it said then.
const contents = new Map(); // `${id}/${version}` -> template

async function templateAt(id, version) {
  const current = templates.find((entry) => entry.id === id);
  if (!version || current?.version === version) return current;
  const key = `${id}/${version}`;
  if (!contents.has(key)) contents.set(key, await request(`/api/deploy/templates/${id}?version=${version}`, { headers: adminHeaders() }));
  return contents.get(key);
}

// A template's health check is a full URL, asked as written; the same with
// {vpc} for its host, asked of each machine's private-network address; or a
// path asked of each machine's address. The port is only on versions saved
// before any of that.
const fullURL = (value) => /^https?:\/\//i.test(value || "");
const VPC = "{vpc}";
const perMachine = (value) => (value || "").includes(VPC);
// The URL one machine is asked at, with {vpc} filled in the way the server
// fills it (Node.VPCAddress, sent as vpc_address). Empty when it has none.
const askedAt = (url, member) => {
  if (!perMachine(url)) return url;
  const address = member?.vpc_address || "";
  return address ? url.replace(VPC, address.includes(":") ? `[${address}]` : address) : "";
};
const provedBy = (template) => {
  const target = template?.health_url || "";
  if (perMachine(target)) return `GET ${target}, ${VPC} being each machine's private-network address`;
  if (fullURL(target)) return `GET ${target}`;
  const port = template?.health_port ? `, on :${template.health_port}` : "";
  return target ? `GET ${target} on each machine's address${port}` : `Each machine's own health path${port}`;
};

// The same two spellings the server takes, said before the step is left
// rather than after the whole wizard is.
function healthProblem(value) {
  if (!value) return "";
  if (/[{}]/.test(value)) {
    // {vpc} is the one placeholder, and only as the whole host — the rule
    // model.ValidateHealthURL keeps.
    const swapped = value.replace(VPC, "vpc.invalid");
    let host = "";
    try {
      host = new URL(swapped).hostname;
    } catch {
      host = "";
    }
    if (/[{}]/.test(swapped) || host !== "vpc.invalid") return `${VPC} is the whole host, like http://${VPC}:9000/health.`;
    value = swapped;
  }
  if (value.startsWith("/")) return /[\s"'<>\\]|\/\//.test(value) ? "A path is plain, like /health." : "";
  if (!fullURL(value)) return `A URL, like http://${VPC}:9000/health, or a path, like /health.`;
  let parsed;
  try {
    parsed = new URL(value);
  } catch {
    return "That is not a URL guard can ask.";
  }
  if (parsed.username || parsed.password) return "Guard asks it without a login, so the URL cannot carry one.";
  return "";
}

function reviewRow(term, value, change) {
  const row = clone("review-row");
  fill(row, "term", term);
  fill(row, "value", value);
  if (change) {
    const button = qs("[data-change]", row);
    button.hidden = false;
    button.setAttribute("aria-label", `Change ${term.toLowerCase()}`);
    button.onclick = change;
  }
  return row;
}

async function renderReview() {
  const group = groupOf();
  const template = templateOf();
  if (!group || !template) return;
  const nodes = chosen();
  const tag = tagOf();
  const parallel = modeOf() === "parallel";

  const planRows = (exact) => qs("[data-deploy-plan]")?.replaceChildren(...nodes.map((node, index) => {
    const row = clone("plan-row");
    const now = stateOf(node.node_id, template.service_name);
    // The versions are said only where they are what changes: a deploy of the
    // tag already there is a deploy of the compose file.
    // And a machine whose last deploy failed is not on the tag it was last
    // proved with, so it says what was left there instead.
    const last = lastToTouch(node.node_id, template.service_name, knownRuns());
    const left = last && last.instance.status !== "healthy" ? `${last.run.tag}, not healthy` : "";
    const same = !left && now?.current_tag === tag;
    fill(row, "position", parallel ? "" : index + 1);
    fill(row, "name", node.name);
    fill(row, "from", left || (now?.current_tag ? `${now.current_tag}${same ? ` v${now.current_version}` : ""}` : "nothing"));
    fill(row, "to", `${tag}${same ? ` v${plan.version}` : ""}`);
    // Where this one is proved, when that differs machine to machine.
    if (perMachine(exact?.health_url)) {
      const probe = qs("[data-probe]", row);
      probe.hidden = false;
      probe.textContent = askedAt(exact.health_url, node) || `No private-network address guard can see, so ${VPC} has nowhere to ask`;
    }
    return row;
  }));

  const left = (group.nodes || []).filter((node) => !plan.nodes.has(node.node_id)).map((node) => node.name);
  const hook = webhooks.find((other) => other.id === group.webhook_id);
  const warning = qs("[data-deploy-warning]");
  const draw = (exact) => {
    planRows(exact);
    qs("[data-deploy-review]")?.replaceChildren(
      reviewRow("Where", `${group.name}${left.length ? `, without ${list(left)}` : ""}`, () => goTo("deploy", 0)),
      ...(isFresh(group) ? [reviewRow("Becomes", "A group that keeps up with this network, so next time it is one press")] : []),
      reviewRow("Template", `${template.name} v${plan.version}`, () => goTo("deploy", 1)),
      reviewRow("Image", `${template.image}:${tag}`),
      reviewRow("How", parallel ? "All at once, with nothing gating between them" : "One at a time, health-gated", () => goTo("deploy", 2)),
      reviewRow("Proved by", `${provedBy(exact)}, three times in a row`),
      reviewRow("If it stops", parallel ? "It does not: a failure is recorded and gates nothing" : hook ? `Tells ${hook.name} and waits 30 minutes for an answer` : "Nobody is told. It waits 30 minutes in silence"),
    );
    if (!warning) return;
    // One URL is one answer. Rolling through several machines, each would be
    // proved by whichever of them answers it.
    const shared = !parallel && nodes.length > 1 && fullURL(exact?.health_url) && !perMachine(exact?.health_url);
    // And {vpc} with nothing to stand for is refused at the press, so say so
    // before it.
    const nowhere = perMachine(exact?.health_url) ? nodes.filter((node) => !node.vpc_address).map((node) => node.name) : [];
    const says = [
      plan.stops ? "This stops the deploy that is waiting first, because it is holding this machine."
        : parallel && nodes.length > 1 && `All ${nodes.length} machines are replaced together. If this version does not start, the whole group is down.`,
      shared && `Every machine is proved by the same ${exact.health_url}, so one that did not start can pass on another's answer. ${VPC} in the template checks each on its own private-network address.`,
      nowhere.length && `${list(nowhere)} ${nowhere.length === 1 ? "has" : "have"} no private-network address guard can see, so the deploy will be refused. Link ${nowhere.length === 1 ? "it" : "them"} to the cloud account on the cluster page, or put the load balancer's or the app's URL in the template${parallel ? ", which is the one for a deploy to every machine at once" : ""}.`,
    ].filter(Boolean);
    warning.hidden = !says.length;
    warning.textContent = says.join(" ");
  };
  draw(template);

  submitLabel("deploy", plan.rollback
    ? `Roll back ${nodes.length === 1 ? nodes[0].name : machines(nodes.length)} to ${tag}`
    : `Deploy ${tag} to ${nodes.length === 1 ? nodes[0].name : machines(nodes.length)}`);

  const version = plan.version;
  const exact = await templateAt(template.id, version).catch(() => null);
  if (exact && exact !== template && plan?.version === version) draw(exact);
}

// The lock goes when the run has finished stopping, a moment after the answer.
async function letGo(runID) {
  await request("/api/deploy/resolve", { method: "POST", headers: adminHeaders(), body: JSON.stringify({ run_id: runID, decision: "stop" }) });
  for (let tries = 0; tries < 20; tries++) {
    await new Promise((done) => setTimeout(done, 250));
    const answer = await request("/api/deploy/runs?active=true", { headers: adminHeaders() });
    if (!(answer?.runs || []).some((run) => run.id === runID)) return;
  }
  throw new Error("The stopped deploy is still holding this machine. Give it a moment and press again.");
}

wizard("deploy", {
  enter(step) {
    if (step === 0) renderChoices();
    if (step === 1) loadTags();
    if (step === 3) renderReview();
  },
  check(step) {
    if (step === 0) {
      const group = groupOf();
      if (!group) return "Choose where this goes.";
      if (!(group.nodes || []).length) return group.vpc ? `Guard watches nothing on ${group.name}. Open Cluster, then Networks, and press Watch.` : `${group.name} has no machines in it. Edit the group first.`;
      if (!plan.nodes.size) return group.nodes.every(blocked) ? `Nothing in ${group.name} can be deployed to: ${list(group.nodes.map((node) => `${node.name} is ${blocked(node)}`))}.` : "Tick at least one machine.";
    }
    if (step === 1) {
      if (!templateOf()) return "Choose a template.";
      if (!validTag(tagOf())) return { control: qs("[data-deploy-tag]"), message: qs("[data-deploy-tag]").dataset.invalid };
    }
    return "";
  },
  async submit() {
    if (plan.stops) {
      await letGo(plan.stops);
      plan.stops = 0;
    }
    const nodeIDs = chosen().map((node) => node.node_id);
    const place = groupOf();
    if (isFresh(place)) {
      const saved = await request("/api/deploy/groups", {
        method: "POST", headers: adminHeaders(),
        body: JSON.stringify({ name: "", node_ids: [], vpc: { account_id: place.vpc.account_id, id: place.vpc.id } }),
      });
      // It is a group from here on, so a deploy refused below can be pressed
      // again without making another.
      forget("deploy.groups");
      groups = [...groups, saved];
      plan.group = saved.id;
    }
    await request("/api/deploy", {
      method: "POST", headers: adminHeaders(),
      body: JSON.stringify({
        group_id: plan.group, template_id: plan.template, template_version: plan.version,
        tag: tagOf(), mode: modeOf(), node_ids: nodeIDs, rollback: plan.rollback,
      }),
    });
    closeWizard("deploy");
    runPage = 0;
    await refreshRuns(true);
    renderAll();
    // The panel that says what is happening is at the top, and the button that
    // started it may have been a long way down.
    qs("[data-deploy-live]")?.scrollIntoView({ block: "nearest" });
  },
});

// ------------------------------------------------------------ the group wizard

// The group being edited, the machines in the order they are deployed to, and
// where to go once it is saved.
let grouping = null;

async function openGroup({ id = 0, after = null } = {}) {
  const form = qs('form[data-wizard="group"]');
  if (!form) return;
  const group = groups.find((entry) => entry.id === id);
  form.reset();
  grouping = {
    id, after, nodes: null, chosen: [...(group?.node_ids || [])],
    was: group?.vpc || null, left: new Set(group?.left_out || []),
  };
  qs("[data-group-title]").textContent = group ? `Edit ${group.name}` : "New group";
  // Named after its network is not a name anybody gave it, and stays that way.
  qs("[data-group-name]").value = group && group.name !== group.vpc?.name ? group.name : "";
  fillNetworks(group);
  const where = qs("[data-group-webhook]");
  where.replaceChildren(new Option("Nobody", "0"), ...webhooks.map((hook) => new Option(hook.name, hook.id)));
  where.value = String(group?.webhook_id || 0);
  explainWebhook();
  renderGroupMachines();
  openWizard("group", { free: Boolean(group) });

  const nodes = await clusterNodes();
  watched = nodes;
  if (!grouping || grouping.id !== id) return;
  // The ones already in it first and in their own order, because that is the
  // order a rolling deploy goes in.
  const place = (node) => { const at = grouping.chosen.indexOf(node.id); return at < 0 ? Infinity : at; };
  grouping.nodes = [...nodes].sort((a, b) => (place(a) === place(b) ? 0 : place(a) - place(b)));
  renderGroupMachines();
}

// What a group is made of: a private network, kept up with, or machines somebody
// ticked. Asked only where there is a network to be made of, and a new group
// starts on it, because that is the one with nothing to maintain.
function fillNetworks(group) {
  const networks = allNetworks();
  if (group?.vpc && !networks.some((vpc) => networkKey(vpc) === networkKey(group.vpc))) {
    networks.unshift({ ...group.vpc, name: `${group.vpc.name}${group.vpc.missing ? " (gone)" : ""}` });
  }
  const several = new Set(networks.map((vpc) => vpc.account_id)).size > 1;
  const picker = qs("[data-group-network]");
  picker.replaceChildren(...networks.map((vpc) => new Option(
    [vpc.name, vpc.subnet, several ? vpc.account : ""].filter(Boolean).join(" · "), networkKey(vpc))));
  if (group?.vpc) picker.value = networkKey(group.vpc);
  else {
    // The first one nobody has a group of yet.
    const free = places().find(isFresh);
    if (free) picker.value = free.id;
  }
  const network = networks.length > 0 && (group ? Boolean(group.vpc) : true);
  for (const radio of qsa('[name="group-by"]')) radio.checked = (radio.value === "network") === network;
  show("[data-group-by]", networks.length > 0);
  settleGroupBy();
}

const byNetwork = () => qs('[name="group-by"]:checked')?.value === "network";

function chosenNetwork() {
  const key = qs("[data-group-network]").value;
  return allNetworks().find((vpc) => networkKey(vpc) === key) || (grouping.was && networkKey(grouping.was) === key ? grouping.was : null);
}

function settleGroupBy() {
  const network = byNetwork();
  show("[data-group-network-field]", network);
  const name = qs("[data-group-name]");
  name.required = !network;
  name.placeholder = network ? chosenNetwork()?.name || "" : "api-production";
  name.toggleAttribute("data-wizard-focus", !qsa("[data-group-network] option").length);
  show("[data-group-name-note]", network);
  renderGroupMachines();
}

// The machines on a network, ticked unless somebody left them out. No order to
// put them in: it is by name, so one that joins has a place.
function renderNetworkMachines(host) {
  const vpc = chosenNetwork();
  const members = vpc ? networkMembers(vpc) : [];
  host.replaceChildren(...members.map((node) => {
    const row = clone("machine-choice");
    const box = qs("[data-pick]", row);
    box.value = node.node_id;
    box.checked = !grouping.left.has(node.node_id);
    fill(row, "name", node.name);
    const note = qs("[data-note]", row);
    note.textContent = refusal(node) ? `${refusal(node)}: a deploy will refuse it` : "";
    note.toggleAttribute("data-warn", Boolean(refusal(node)));
    return row;
  }));
  if (!members.length) host.append(el("p", `py-3 text-sm ${muted}`, "Guard watches nothing on this network yet."));
  const line = vpc && strangersLine({ vpc });
  if (line) host.append(line);
}

function renderGroupMachines() {
  const host = qs("[data-group-machines]");
  if (!host || !grouping) return;
  if (byNetwork()) return renderNetworkMachines(host);
  if (!grouping.nodes) {
    host.replaceChildren(el("p", `py-3 text-sm ${muted}`, "Reading the cluster…"));
    return;
  }
  if (!grouping.nodes.length) {
    const line = el("p", `py-3 text-sm ${muted}`, "No machines in the cluster yet. ");
    const link = el("a", "font-medium text-foreground underline underline-offset-4", "Add one on Cluster");
    link.href = "/cluster";
    line.append(link);
    host.replaceChildren(line);
    return;
  }
  const order = grouping.nodes.filter((node) => grouping.chosen.includes(node.id));
  host.replaceChildren(...grouping.nodes.map((node) => {
    const row = clone("group-machine");
    row.dataset.row = `pick-${node.id}`;
    const at = order.indexOf(node);
    const box = qs("[data-pick]", row);
    box.value = node.id;
    box.checked = at >= 0;
    fill(row, "position", at >= 0 && order.length > 1 ? at + 1 : "");
    fill(row, "name", node.name);
    // A machine that cannot be deployed to can be in a group. That is a normal
    // state on the day a box is added, and the deploy is what leaves it out.
    fill(row, "note", node.locked ? "locked: a deploy will refuse it" : node.has_password ? "" : "no login: a deploy will refuse it");
    qs("[data-act]", row).hidden = at < 1;
    on(row, "up", () => {
      const list = grouping.nodes;
      const above = list.indexOf(order[at - 1]);
      list.splice(list.indexOf(node), 1);
      list.splice(above, 0, node);
      renderGroupMachines();
      const moved = qs(`[data-row="pick-${node.id}"]`, host);
      (at - 1 > 0 ? qs("[data-act]", moved) : qs("[data-pick]", moved)).focus();
    });
    return row;
  }));
}

function explainWebhook() {
  const where = qs("[data-group-webhook]");
  const note = qs("[data-group-webhook-note]");
  note.textContent = where.value === "0"
    ? "Nobody is told. A deploy that stops waits thirty minutes in silence and then gives up."
    : "It is told the moment a deploy stops, again after fifteen minutes, and once more when it gives up.";
  note.classList.toggle("text-wait-text", where.value === "0");
}

wizard("group", {
  check(step) {
    // Until the cluster has answered there is no list to save, and saving without
    // one would empty a group that already has machines in it.
    if (step === 0 && !grouping.nodes) return "Still reading the cluster. Try again in a moment.";
    if (step === 0 && byNetwork()) return chosenNetwork() ? "" : "Choose a network.";
    if (step === 0 && !grouping.chosen.length) return "Tick at least one machine.";
    return "";
  },
  async submit() {
    const vpc = byNetwork() ? chosenNetwork() : null;
    const saved = await request("/api/deploy/groups", {
      method: "POST", headers: adminHeaders(),
      body: JSON.stringify({
        id: grouping.id, name: qs("[data-group-name]").value.trim(),
        ...(vpc ? { vpc: { account_id: vpc.account_id, id: vpc.id }, left_out: [...grouping.left] } : {}),
        node_ids: vpc ? [] : (grouping.nodes || []).filter((node) => grouping.chosen.includes(node.id)).map((node) => node.id),
        webhook_id: Number(qs("[data-group-webhook]").value) || 0,
      }),
    });
    await saveDone("group", "deploy.groups", grouping.after, saved);
  },
});

// saveDone is the end of both small wizards: close, read the list again, and go
// back to whatever sent somebody here.
async function saveDone(name, key, after, saved) {
  forget(key);
  await refreshLists();
  closeWizard(name);
  after?.(saved);
}

// --------------------------------------------------------- the template wizard

// The template being edited (id 0 for a new one) and where to go afterwards.
let drafting = null;

const example = `services:
  app:
    image: registry.example.com/team/app:\${TAG}
    restart: unless-stopped
    env_file: .env
    ports:
      - "8080:8080"
`;

const draft = (name) => qs(`[data-template-field="${name}"]`);

async function openTemplate({ id = 0, version = 0, duplicate = false, after = null } = {}) {
  const form = qs('form[data-wizard="template"]');
  if (!form) return;
  let from = null;
  try {
    from = id ? await templateAt(id, version) : null;
  } catch (failure) {
    status(failure.message);
    return;
  }
  const current = templates.find((entry) => entry.id === id);
  form.reset();
  drafting = { id: duplicate ? 0 : id, after, was: duplicate ? null : current, copy: duplicate, env: from?.secret_env_id || 0, suggested: "" };
  qs("[data-template-title]").textContent = drafting.was ? `Edit ${current.name}` : duplicate ? `Copy of ${current.name}` : "New template";
  submitLabel("template", drafting.was ? `Save version ${current.version + 1}` : "Save template");
  draft("name").value = from ? `${from.name}${duplicate ? "-copy" : ""}` : "";
  draft("compose_yaml").value = from?.compose_yaml || "";
  draft("health_url").value = from?.health_url || "";
  qs("[data-template-health-from]").hidden = true;
  // A version saved with a port put it on each machine's address. That is
  // filled in here as the same port on each machine's private-network address,
  // which is where a port beside the address was meant to be asked — said, so
  // it is checked rather than saved without a look.
  const note = qs("[data-template-port-note]");
  note.hidden = !from?.health_port;
  note.textContent = "";
  if (from?.health_port) {
    draft("health_url").value = `http://${VPC}:${from.health_port}${from.health_url || "/health"}`;
    note.textContent = `Version ${from.version} asked ${from.health_url || "the machine's own path"} on port ${from.health_port} of each machine's address. It is filled in as the same port on each machine's private-network address: check it before saving.`;
  }
  qs("[data-template-vars]").replaceChildren(...(from?.vars || []).map(varRow));
  openWizard("template", { free: Boolean(from) });
  // The markup outlives every opening, so this attaches once and repaints on the
  // rest: writing .value fires no input event, and the last template's
  // highlighting would otherwise stay under this one's text.
  attachEditor(draft("compose_yaml"))?.refresh();
  readCompose();
  fillEnvs();
}

// A new template starts proved on each machine's private-network address, on
// the port its compose file publishes the service on. Filled in, never forced:
// once somebody types in the box, the box is theirs — until then it follows the
// compose file, so going back and changing the port changes it here too.
function suggestHealth() {
  const box = draft("health_url");
  const said = qs("[data-template-health-from]");
  if (drafting.was || drafting.copy) return;
  if (box.value.trim() && box.value !== drafting.suggested) {
    said.hidden = true;
    return;
  }
  const compose = draft("compose_yaml").value;
  const service = taggedService(compose);
  const port = publishedPort(compose, service);
  drafting.suggested = `http://${VPC}${port ? `:${port}` : ""}/health`;
  box.value = drafting.suggested;
  said.hidden = false;
  said.textContent = port
    ? `Filled in from the compose file: ${service} is published on port ${port}.`
    : `The compose file publishes no port for ${service || "the service"}, so this asks port 80. Put in the one it answers on.`;
}

// What guard made of the file, as it is typed.
function readCompose() {
  const compose = draft("compose_yaml").value;
  const name = slug(draft("name").value);
  const images = taggedImages(compose);
  const row = (ok, term, value) => {
    const line = clone("read-row");
    line.toggleAttribute("data-ok", ok);
    fill(line, "term", term);
    fill(line, "value", value);
    return line;
  };
  qs("[data-template-reads]").replaceChildren(
    row(images.length === 1, "Uses ${TAG}", images.length > 1 ? "more than one image does" : images[0] || "not yet"),
    row(Boolean(taggedService(compose)), "Deploys the service", taggedService(compose) || "not yet"),
    row(Boolean(name), "Writes to", name ? `/guard/${name}` : "needs a name"),
  );
  // Over a file somebody has started it would be a way to lose it.
  qs("[data-template-example]").hidden = Boolean(compose.trim());
}

function varRow(entry) {
  const row = clone("var");
  qs("[data-key]", row).value = entry.key || "";
  qs("[data-source]", row).value = entry.source || "static";
  qs("[data-value]", row).value = entry.value || "";
  on(row, "remove", () => { row.remove(); settleVars(); });
  settleVar(row);
  return row;
}

// A vault variable has no value to type: the whole point is that guard reads it
// at deploy time and keeps no copy.
function settleVar(row) {
  const vault = qs("[data-source]", row).value === "vault";
  const value = qs("[data-value]", row);
  value.disabled = vault;
  value.placeholder = vault ? "read when you deploy" : "value";
  if (vault) value.value = "";
}

const readVars = () => qsa("[data-var]").map((row) => ({
  key: qs("[data-key]", row).value.trim(),
  source: qs("[data-source]", row).value,
  value: qs("[data-value]", row).value,
})).filter((entry) => entry.key);

const missing = () => unsetVariables(draft("compose_yaml").value, readVars().map((entry) => entry.key));

function settleVars() {
  qs("[data-template-unset]").replaceChildren(...missing().map((name) => {
    const row = clone("unset-var");
    fill(row, "line", `The file asks for ${name} and nothing sets it.`);
    act(row, "add", `Add ${name}`, () => {
      const added = varRow({ key: name, source: "static" });
      qs("[data-template-vars]").append(added);
      settleVars();
      qs("[data-value]", added).focus();
    });
    return row;
  }));
  show("[data-template-env-field]", readVars().some((entry) => entry.source === "vault") || qsa("[data-var] [data-source]").some((source) => source.value === "vault"));
}

async function fillEnvs() {
  const picker = qs("[data-template-env]");
  const wanted = drafting.env;
  try {
    const options = [new Option("Choose an environment", "0")];
    // A workspace carries a count of its environments, not the environments, so
    // each one is asked for. Only the workspaces that have any.
    const spaces = ((await request("/api/secrets", { headers: adminHeaders() })) || []).filter((space) => space.envs);
    const each = await Promise.all(spaces.map((space) => request(`/api/secrets/envs?workspace=${space.id}`, { headers: adminHeaders() }).catch(() => [])));
    spaces.forEach((space, index) => {
      for (const env of each[index] || []) options.push(new Option(`${space.name} / ${env.name}`, env.id));
    });
    picker.replaceChildren(...options);
    picker.value = String(wanted);
  } catch {
    // A vault that cannot be listed is not a reason to refuse to edit a
    // template: the typed variables are still worth saving.
  }
}

const describeVars = (vars, label) => {
  const vault = vars.filter((entry) => entry.source === "vault").length;
  const typed = vars.length - vault;
  if (!vars.length) return "Only TAG";
  return [typed && `${typed} typed`, vault && `${vault} from ${label || "the vault"}`].filter(Boolean).join(", ");
};

function renderTemplateReview() {
  const compose = draft("compose_yaml").value;
  const name = draft("name").value.trim();
  const picker = qs("[data-template-env]");
  const go = (step) => () => goTo("template", step);
  qs("[data-template-review]").replaceChildren(
    reviewRow("Name", name, go(0)),
    reviewRow("Deploys", `${taggedImages(compose)[0]}, as ${taggedService(compose) || slug(name)}`, go(0)),
    reviewRow("Writes to", `/guard/${slug(name)}`),
    reviewRow("Proved by", provedBy({ health_url: draft("health_url").value.trim() }), go(1)),
    reviewRow("Variables", describeVars(readVars(), picker.selectedOptions[0]?.text), go(2)),
    ...(drafting.was ? [reviewRow("Becomes", `Version ${drafting.was.version + 1}. Nothing already deployed changes until you deploy it.`)] : []),
  );
  const unset = missing();
  const moved = drafting.was && drafting.was.path !== `/guard/${slug(name)}`;
  const warning = qs("[data-template-warning]");
  warning.hidden = !unset.length && !moved;
  warning.textContent = [
    unset.length && `Nothing sets ${list(unset)}, so compose will start with ${unset.length === 1 ? "it" : "them"} empty.`,
    moved && `The new name moves it from ${drafting.was.path}. What is running out of the old directory stays there until somebody stops it.`,
  ].filter(Boolean).join(" ");
}

wizard("template", {
  enter(step) {
    if (step === 0) readCompose();
    if (step === 1) suggestHealth();
    if (step === 2) settleVars();
    if (step === 3) renderTemplateReview();
  },
  check(step) {
    if (step === 0) {
      const problem = composeProblem(draft("compose_yaml").value);
      if (problem) return { control: draft("compose_yaml"), message: problem };
      if (!slug(draft("name").value)) return { control: draft("name"), message: "The name needs a letter or a digit in it: it is the directory guard writes to." };
    }
    if (step === 1) {
      const problem = healthProblem(draft("health_url").value.trim());
      if (problem) return { control: draft("health_url"), message: problem };
    }
    if (step === 2) {
      const vars = readVars();
      const twice = vars.find((entry, at) => vars.findIndex((other) => other.key === entry.key) !== at);
      if (twice) return `${twice.key} is there twice.`;
      const nowhere = undelivered(draft("compose_yaml").value, vars.map((entry) => entry.key));
      if (nowhere.length) return `${list(nowhere)} would reach nothing: the compose file does not mention ${nowhere.length === 1 ? "it" : "them"} and has no env_file. Add env_file: .env to the service, or use it as \${${nowhere[0]}}.`;
      const picker = qs("[data-template-env]");
      if (vars.some((entry) => entry.source === "vault") && picker.value === "0") return { control: picker, message: "Choose the environment the vault variables are read from." };
    }
    return "";
  },
  async submit() {
    const saved = await request("/api/deploy/templates", {
      method: "POST", headers: adminHeaders(),
      body: JSON.stringify({
        id: drafting.id,
        name: draft("name").value.trim(),
        // No service, image or directory: the server derives all three from the
        // name and the compose file, and stores what it derived.
        compose_yaml: draft("compose_yaml").value,
        health_url: draft("health_url").value.trim(),
        secret_env_id: Number(qs("[data-template-env]").value) || 0,
        vars: readVars(),
      }),
    });
    await saveDone("template", "deploy.templates", drafting.after, saved);
  },
});

// ------------------------------------------------- the two sheets in the bar

let viewing = { id: 0, version: 0, text: "" };

function renderTemplateSheet() {
  const host = qs("[data-template-rows]");
  if (!host) return;
  const wanted = (qs("[data-template-search]")?.value || "").trim().toLowerCase();
  const matching = templates.filter((entry) => `${entry.name} ${entry.image} ${entry.service_name}`.toLowerCase().includes(wanted));
  show("[data-template-empty]", seen.templates && !templates.length);
  show("[data-template-nomatch]", templates.length > 0 && !matching.length);
  const back = () => openSheet("templates");
  place(host, matching.map((template) => {
    const { id } = template;
    const row = clone("template");
    row.dataset.row = `template-${id}`;
    fill(row, "name", template.name);
    fill(row, "version", `v${template.version}`);
    fill(row, "image", template.image);
    on(row, "deploy", () => deployTemplate(id));
    on(row, "edit", () => openTemplate({ id, after: back }));
    on(row, "duplicate", () => openTemplate({ id, duplicate: true, after: back }));
    on(row, "remove", () => removeTemplate(id));
    attachMenu(row, `menu-template-${id}`);
    if (fold(row, "templates", id)) templateBody(row, template, back);
    return row;
  }));
}

function templateBody(row, template, back) {
  const { id } = template;
  const facts = [
    ["Deploys", template.service_name],
    ["Writes to", template.path],
    ["Proved by", provedBy(template)],
    ["Variables", describeVars(template.vars || [], template.secret_env_label)],
  ];
  qs("[data-facts]", row).append(...facts.flatMap(([term, value]) => [el("dt", muted, term), el("dd", "min-w-0 wrap-anywhere", value)]));

  const versions = template.versions?.length ? template.versions : [{ version: template.version }];
  const shown = viewing.id === id ? viewing.version : 0;
  qs("[data-versions]", row).append(...versions.map((entry, index) => {
    const button = el("button", "cursor-pointer rounded-full bg-accent px-2.5 text-xs leading-6 font-medium text-muted-foreground outline-offset-2 hover:text-foreground focus-visible:outline-2 focus-visible:outline-ring aria-pressed:bg-nav-current aria-pressed:text-nav-current-foreground",
      `v${entry.version}${index === 0 ? " newest" : ""}`);
    button.type = "button";
    button.setAttribute("aria-pressed", String(entry.version === shown));
    if (entry.created_at) button.title = `Saved ${new Date(entry.created_at).toLocaleString()}${entry.in_use ? ", and deployed" : ""}`;
    button.onclick = () => viewVersion(id, entry.version === shown ? 0 : entry.version);
    return button;
  }));

  const view = qs("[data-version-view]", row);
  view.hidden = !shown;
  if (!shown) return;
  const code = qs("[data-version-code]", row);
  code.dataset.paneKey = `version-${id}-${shown}`;
  // paintYAML escapes what it is given; the spans are its own.
  if (viewing.text) code.innerHTML = paintYAML(viewing.text.trimEnd());
  else code.textContent = "Reading…";
  act(view, "version-deploy", `Deploy v${shown}`, () => deployTemplate(id, shown));
  act(view, "version-edit", shown === template.version ? `Edit v${shown}` : `Start version ${template.version + 1} from v${shown}`, () => openTemplate({ id, version: shown, after: back }));
}

async function viewVersion(id, version) {
  viewing = { id, version, text: "" };
  renderTemplateSheet();
  if (!version) return;
  let text;
  try {
    text = (await templateAt(id, version)).compose_yaml;
  } catch (failure) {
    text = `# ${failure.message}`;
  }
  if (viewing.id === id && viewing.version === version) {
    viewing.text = text;
    renderTemplateSheet();
  }
}

// From a template, what is known is what goes out and not where. The group is
// asked for first all the same, because a tag means nothing until it is known
// what it is about to replace.
function deployTemplate(id, version = 0) {
  const all = places();
  if (!all.length) return openGroup({ after: () => deployTemplate(id, version) });
  openDeploy({ template: id, version, group: all.length === 1 ? all[0].id : 0 });
}

async function removeTemplate(id) {
  const template = templates.find((entry) => entry.id === id);
  if (!template) return;
  const yes = await ask({
    title: `Delete ${template.name}?`,
    body: "Every version goes. The deploys that used it keep the name and version number they recorded, so the history stays readable.",
    confirm: "Delete template",
    phrase: template.name,
  });
  if (!yes) return;
  await change(`/api/deploy/templates/${id}`, "deploy.templates");
}

function renderGroupSheet() {
  const host = qs("[data-group-rows]");
  if (!host) return;
  show("[data-group-empty]", seen.groups && !groups.length);
  place(host, groups.map((group) => {
    const { id } = group;
    const row = clone("group-sheet");
    row.dataset.row = `group-sheet-${id}`;
    const nodes = group.nodes || [];
    const hook = webhooks.find((other) => other.id === group.webhook_id);
    fill(row, "name", group.name);
    fill(row, "machines", nodes.map((node) => node.name).join(", ") || "no machines");
    fill(row, "network", !group.vpc ? "" : group.vpc.missing
      ? `${group.vpc.name} is gone at the provider, so nothing joins this group any more`
      : `Everything guard watches on ${group.vpc.name === group.name ? "the private network of that name" : `the network ${group.vpc.name}`}`);
    const tells = qs("[data-tells]", row);
    tells.toggleAttribute("data-silent", !hook);
    tells.textContent = hook ? `Tells ${hook.name} when a deploy stops` : "Tells nobody: a stopped deploy waits in silence";
    on(row, "deploy", () => deployGroup(id));
    on(row, "edit", () => openGroup({ id, after: () => openSheet("groups") }));
    on(row, "remove", () => removeGroup(id));
    return row;
  }));
}

// ------------------------------------------------------------------ the wiring
//
// On document, by delegation: everything on this page is in the outlet and goes
// with every navigation.

document.addEventListener("click", (event) => {
  const at = (selector) => event.target.closest?.(selector);
  if (at("[data-deploy-new]")) return newDeploy();
  if (at("[data-deploy-tags-refresh]")) return loadTags(true);
  const page = at("[data-run-page]");
  if (page) return turnPage(page.dataset.runPage === "next" ? 1 : -1);

  const newGroup = at("[data-group-new]");
  if (newGroup) {
    // Asked for from inside the deploy wizard, or from the sheet: back there
    // afterwards, with the new one chosen.
    const template = plan?.template;
    if (newGroup.dataset.groupNew === "deploy") return openGroup({ after: (saved) => openDeploy({ group: saved.id, template }) });
    return openGroup({ after: sheetOpen("groups") ? () => openSheet("groups") : null });
  }
  if (at("[data-template-new]")) return openTemplate({ after: sheetOpen("templates") ? () => openSheet("templates") : null });

  const tag = at("[data-tag-choice]");
  if (tag) {
    const field = qs("[data-deploy-tag]");
    field.value = tag.dataset.tagChoice;
    // Chosen rather than searched for, so the list goes back to all of them
    // with this one marked.
    tagFilter = "";
    field.dispatchEvent(new CustomEvent("change", { bubbles: true }));
    renderTags();
    return;
  }
  if (at("[data-template-format]")) return attachEditor(draft("compose_yaml"))?.format();
  if (at("[data-template-example]")) {
    draft("compose_yaml").value = example;
    draft("compose_yaml").dispatchEvent(new Event("input", { bubbles: true }));
    draft("compose_yaml").focus();
    return;
  }
  if (at("[data-template-add-var]")) {
    const row = varRow({ source: "static" });
    qs("[data-template-vars]").append(row);
    qs("[data-key]", row).focus();
  }
});

document.addEventListener("input", (event) => {
  const field = event.target;
  if (field.matches?.("[data-deploy-tag]")) {
    tagFilter = field.value.trim();
    renderTags();
  }
  if (field.matches?.('[data-template-field="name"], [data-template-field="compose_yaml"]')) readCompose();
  if (field.matches?.("[data-template-search]")) renderTemplateSheet();
  if (field.closest?.("[data-var]") && field.matches("[data-key]")) settleVars();
});

document.addEventListener("change", (event) => {
  const field = event.target;
  if (field.matches?.("[data-pick-group]")) {
    chooseGroup(places().find((place) => String(place.id) === field.value)?.id || 0);
    if (!plan.picked) {
      // Another group is another application, and the last one's compose file on
      // its machines would be a deploy of the wrong thing.
      plan.template = usualTemplate(plan.group);
      plan.version = 0;
    }
    fillTemplates();
    // Only the machine lists move. Drawing the radios again would take the
    // focus off the one the arrow keys are on.
    for (const row of qsa("[data-deploy-choices] > *")) {
      const nodes = places().find((place) => String(place.id) === qs("[data-pick-group]", row).value)?.nodes || [];
      const list = qs("[data-machines]", row);
      list.hidden = !qs("[data-pick-group]", row).checked || !nodes.length;
      list.replaceChildren(...(list.hidden ? [] : nodes.map(machineChoice)));
    }
  } else if (field.matches?.("[data-deploy-choices] [data-pick]")) {
    toggle(plan.nodes, Number(field.value));
  } else if (field.matches?.("[data-deploy-template]")) {
    plan.template = Number(field.value);
    plan.picked = true;
    plan.version = 0;
    fillVersions();
    loadTags();
  } else if (field.matches?.("[data-deploy-version]")) {
    plan.version = Number(field.value);
  } else if (field.matches?.("[data-group-machines] [data-pick]")) {
    const id = Number(field.value);
    // Nothing to renumber: the machines of a network have no order to be put in.
    if (byNetwork()) return toggle(grouping.left, id);
    if (field.checked) grouping.chosen.push(id);
    else grouping.chosen = grouping.chosen.filter((other) => other !== id);
    renderGroupMachines();
    qs(`[data-group-machines] [data-pick][value="${id}"]`)?.focus();
  } else if (field.matches?.('[name="group-by"], [data-group-network]')) {
    settleGroupBy();
  } else if (field.matches?.("[data-group-webhook]")) {
    explainWebhook();
  } else if (field.matches?.("[data-var] [data-source]")) {
    settleVar(field.closest("[data-var]"));
    settleVars();
  }
});
