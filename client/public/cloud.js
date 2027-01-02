// The cloud account behind a machine: what the provider says, and the three
// things guard can ask it to do.
//
// Where a machine is, whether it is powered and what it is called arrive with the
// machine: guard keeps a reading of each account (internal/fleet) and attaches it
// to the list, so nothing here asks the provider for them and a state is as old
// as the server's reading rather than as old as this tab. What is asked for from
// here is the two things only an open card shows — the month's transfer and the
// snapshots — and what is done from here is the switch, a snapshot and the link.
//
// The networks sheet, which is an account whole, is networks.js, and a machine's
// volumes are volumes.js.
import { adminHeaders, el, muted, qs, qsa, relativeTime, request } from "./core.js";
import { ensure, forget, get as stored } from "./store.js";
import { adopt, ask } from "./cluster.js";
import { attachMenu } from "./sheet.js";
import { fillVolumes } from "./volumes.js";
import { askText, closeWizard, openWizard, submitLabel, wizard } from "./wizard.js";

// The month's transfer of one machine, and when it was read. Kept per node so a
// card drawn again on the tick draws from memory instead of asking the provider.
const transfers = new Map(); // nodeID -> { at, data, error }
const inFlight = new Map(); // nodeID -> promise
const snapshots = new Map(); // nodeID -> { at, rows, error }
// The power presses that have not come true yet: what is expected, and when to
// stop waiting for it.
const powerChanges = new Map(); // nodeID -> { expected, since, until }
// What the last press on a card was refused with. Kept here, because the card it
// was pressed on has been drawn again by the time the answer comes.
const problems = new Map(); // nodeID -> message
const askAgain = 60_000;

// Which cards have their snapshot list open. A fold is a reading position,
// and a redraw that closed it would be a redraw that argued with the reader.
const openSnapshots = new Set();

// The accounts, for the two selects that need them. One request, cached: it
// is guard's own database and it changes when somebody adds a key.
let accounts = null;
let accountsRequest = null;

// The providers guard can talk to, and what each one can be asked for. Also
// one request, cached harder: this is the shape of the binary rather than
// anybody's data, and it cannot change without a restart.
//
// Every difference between providers on these pages is read from here. What
// the secret is called, whether the form needs an account id, whether an
// account has machines to link a row to — all of it is the server's answer,
// derived from what each provider package implements, so a button that would
// fail is never drawn.
let providers = null;
let providersRequest = null;

const states = {
  running: "cn-badge-variant-default",
  stopped: "cn-badge-variant-destructive",
  pending: "cn-badge-variant-secondary",
};

const powerTitles = {
  start: "Power the instance on",
  reboot: "Power-cycle the instance — not the same as a reboot over SSH",
  halt: "Stop the instance. It keeps its disk, its address and its bill.",
};

// What this machine's provider is called in a sentence. The id is the name in
// lower case for both of the two there are.
export function providerName(node) {
  const id = node?.provider || "";
  return (providers || []).find((entry) => entry.id === id)?.label || (id ? id[0].toUpperCase() + id.slice(1) : "the provider");
}

// The provider is the authority for whether a linked machine exists and is
// powered. Every surface asks here, so the row, its card and the count at the top
// cannot disagree about one machine.
export function powerStatus(node) {
  if (!node?.provider_instance_id) return { state: "unlinked", label: "not linked" };
  const cloud = node.cloud;
  if (!cloud) return { state: "pending", label: "reading…", why: "Guard is asking the provider about this account" };
  if (cloud.missing) return { state: "missing", label: `not in ${cloud.account}`, why: "The instance this machine was linked to is not in its account any more" };
  if (!cloud.power_status) return { state: "unknown", label: "unreadable", why: cloud.error };
  // An instance can be powered and still be installing, which is a different
  // answer to "why is it not serving".
  if (cloud.status && cloud.status !== "active") return { state: "pending", label: cloud.status === "pending" ? "installing" : cloud.status };
  return {
    state: cloud.power_status, label: cloud.power_status,
    why: cloud.error ? `As of ${relativeTime(cloud.read_at)}. The last read failed: ${cloud.error}` : "",
  };
}

// Whether a press on the switch is still on its way to being true. A provider
// acknowledges one long before the machine gets there, and an old state drawn as
// though it were the new one offers the press again.
function changing(node) {
  const change = powerChanges.get(node.id);
  if (!change) return false;
  const now = Date.now();
  // A reboot never looks like anything but running from here, so it is given the
  // time one takes.
  const there = node.cloud?.power_status === change.expected && now - change.since > (change.expected === "stopped" ? 0 : 6_000);
  if (!there && now < change.until) return true;
  powerChanges.delete(node.id);
  return false;
}

// The provider's power state is the authority for the switches too, not just
// for the badge beside them. Apart from preventing no-op requests, this makes
// the available action legible at a glance: a stopped box can only be started;
// a running box can be restarted or stopped.
function fillPowerControls(item, nodeID, power, unavailable) {
  for (const control of qsa("[data-cloud-power]", item)) {
    const action = control.dataset.cloudPower;
    let reason = "";
    if (powerChanges.has(nodeID)) reason = "A power change is in progress";
    else if (unavailable) reason = unavailable;
    else if (power === "running" && action === "start") reason = "This instance is already running";
    else if (power === "stopped" && action !== "start") reason = "This instance is stopped";
    else if (power !== "running" && power !== "stopped") reason = `Power state is ${power}`;
    control.disabled = !!reason;
    control.title = reason || powerTitles[action];
  }
}

function bytes(value) {
  if (!value) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let size = value;
  let unit = 0;
  while (size >= 1024 && unit < units.length - 1) { size /= 1024; unit++; }
  return `${size >= 10 || unit === 0 ? Math.round(size) : size.toFixed(1)} ${units[unit]}`;
}

// The stored accounts, held in the session's store rather than in a variable
// this module owns: three pages read them, and walking between those pages
// should not re-ask. `force` is what a save uses — the answer changed, and the
// store should hear about it now rather than on somebody's next navigation.
export async function cloudAccounts(force = false) {
  if (!force) {
    const known = stored("cloud.accounts");
    if (known) {
      accounts = known;
      // Answer from the store and confirm behind the caller's back, so the
      // next page to ask has a current list without this one having waited.
      // Nothing is redrawn here: the caller already drew, and the store only
      // wakes anybody if the answer actually moved.
      ensure("cloud.accounts", () => request("/api/cloud/accounts").catch(() => []), (list) => {
        accounts = list || [];
      }).catch(() => {});
      return accounts;
    }
  }
  return ensure("cloud.accounts", () => request("/api/cloud/accounts").catch(() => []), (list) => {
    accounts = list || [];
  });
}

export async function cloudProviders() {
  if (providers) return providers;
  if (!providersRequest) {
    providersRequest = request("/api/cloud/providers")
      .then((list) => { providers = list || []; return providers; })
      .catch(() => { providers = []; return providers; })
      .finally(() => { providersRequest = null; });
  }
  return providersRequest;
}

// can answers "may this account be asked for this?" for one capability. An
// account whose provider guard no longer knows answers no to everything,
// which is the safe way for a row from an older database to behave.
export function can(account, capability) {
  const provider = (providers || []).find((entry) => entry.id === account?.provider);
  return !!provider?.capabilities?.[capability];
}

// ---- the card strip, on /cluster ----

// fillCloudCard is called by cluster.js for every card it draws. A machine
// with no link keeps the section hidden and nothing is fetched: linking is
// opt-in, and an unlinked machine is a perfectly ordinary thing to watch.
export function fillCloudCard(item, node, open) {
  const host = qs("[data-cloud]", item);
  if (!host) return;
  host.hidden = !node.provider_instance_id;
  if (host.hidden) return;

  const cloud = node.cloud || {};
  const power = powerStatus(node);
  const waiting = changing(node);
  const state = qs("[data-cloud-state]", item);
  state.className = `cn-badge inline-flex w-fit shrink-0 items-center justify-center whitespace-nowrap ${states[power.state] || states.pending}`;
  state.textContent = waiting
    ? powerChanges.get(node.id).words
    : cloud.server_status && cloud.server_status !== "ok" && power.state === "running" ? `${power.label} · ${cloud.server_status}` : power.label;
  qs("[data-cloud-meta]", item).textContent = [
    cloud.account,
    cloud.plan,
    cloud.region,
    cloud.vcpu_count ? `${cloud.vcpu_count} vCPU` : "",
    cloud.ram_mb ? `${Math.round(cloud.ram_mb / 1024)} GB` : "",
    cloud.monthly_cost ? `$${cloud.monthly_cost} a month` : "",
  ].filter(Boolean).join(" · ");
  qs("[data-cloud-error]", item).textContent = problems.get(node.id) || (power.state === "pending" ? "" : power.why) || "";
  fillPowerControls(item, node.id, cloud.power_status || "", node.cloud ? power.state === "missing" || !cloud.power_status ? power.why || "Power state unavailable" : "" : "Reading power state…");
  // The rest of it is behind the fold, and costs a request to the provider.
  if (!open) return;

  fillTransfer(item, node);
  fillVolumes(item, node);
  const shown = openSnapshots.has(node.id);
  qs("[data-cloud-snapshots]", item).hidden = !shown;
  qs("[data-cloud-snapshots-toggle]", item)?.setAttribute("aria-expanded", shown ? "true" : "false");
  if (shown) fillSnapshots(item, node);

  // A locked machine can be read and powered, and refuses everything that
  // takes something away. The buttons say so rather than failing on click.
  for (const control of qsa("[data-snapshot-restore],[data-snapshot-delete]", item)) {
    if (node.locked) { control.disabled = true; control.title = "This machine is locked"; }
  }
}

function fillTransfer(item, node) {
  const said = qs("[data-cloud-transfer]", item);
  const bar = qs("[data-cloud-transfer-bar]", item);
  const allowed = (node.cloud?.allowed_bandwidth_gb || 0) * 1024 ** 3;
  qs("[data-cloud-transfer-wrap]", item).hidden = !allowed;
  if (!allowed) return;
  readTransfer(node.id);
  const entry = transfers.get(node.id);
  const problem = entry?.error || entry?.data?.transfer_error;
  if (!entry || problem) {
    bar.style.width = "0%";
    said.textContent = problem ? "This month's transfer could not be read." : "Reading this month's transfer…";
    return;
  }
  const used = (entry.data.bandwidth?.in_bytes || 0) + (entry.data.bandwidth?.out_bytes || 0);
  const share = Math.min(100, Math.round((used / allowed) * 100));
  bar.style.width = `${share}%`;
  // Past four fifths the bar stops being decoration: the next thing that
  // happens is an overage nobody chose.
  bar.className = share >= 80 ? "h-full rounded-full bg-destructive" : "h-full rounded-full bg-primary";
  said.textContent = `${bytes(used)} of ${node.cloud.allowed_bandwidth_gb} GB this month`;
}

function fillSnapshots(item, node) {
  const host = qs("[data-cloud-snapshots]", item);
  if (!host) return;
  const entry = snapshots.get(node.id);
  if (!entry) {
    host.replaceChildren(el("p", `text-xs ${muted}`, "Reading snapshots…"));
    loadSnapshots(node.id).catch(() => {});
    return;
  }
  if (entry.error) {
    host.replaceChildren(el("p", "text-xs text-destructive", entry.error));
    return;
  }
  const rows = entry.rows;
  if (!rows.length) {
    host.replaceChildren(el("p", `text-xs ${muted}`, "No snapshots on this account yet."));
    return;
  }
  host.replaceChildren(...rows.map((row) => {
    const chip = el("div");
    chip.dataset.snapshot = row.snapshot.id;
    // Guard's own snapshots of this machine first and plainly; the rest of
    // the account is listed dimmer, because it is still restorable and
    // hiding it would send somebody to another website to find it.
    chip.className = row.ours
      ? "flex items-center gap-3 rounded-lg bg-muted/40 px-3 py-2"
      : "flex items-center gap-3 rounded-lg bg-muted/20 px-3 py-2 opacity-70";
    const copy = el("div", "min-w-0 flex-1");
    copy.append(el("p", "truncate text-xs font-medium", row.name || row.snapshot.description || row.snapshot.id));
    const parts = [row.ours ? "this machine" : "elsewhere in the account"];
    if (row.snapshot.created) parts.push(relativeTime(row.snapshot.created));
    if (row.snapshot.size_bytes) parts.push(bytes(row.snapshot.size_bytes));
    const status = row.status || row.snapshot.status;
    if (status) parts.push(status);
    if (row.error) parts.push(row.error);
    copy.append(el("p", `truncate text-xs ${status === "failed" ? "text-destructive" : muted}`, parts.join(" · ")));
    chip.append(copy);

    const rename = el("button", "cn-button cn-button-variant-ghost cn-button-size-sm shrink-0", row.ours ? "Rename" : "Name & link");
    rename.type = "button";
    rename.dataset.snapshotRename = "";
    rename.title = row.ours ? "Rename this snapshot" : "Assign this snapshot to this machine";
    chip.append(rename);

    const restore = el("button", "cn-button cn-button-variant-outline cn-button-size-sm shrink-0", "Restore");
    restore.type = "button";
    restore.dataset.snapshotRestore = "";
    chip.append(restore);
    const remove = el("button", "cn-button cn-button-variant-ghost cn-button-size-sm shrink-0 text-destructive", "Delete");
    remove.type = "button";
    remove.dataset.snapshotDelete = "";
    chip.append(remove);
    if (status && status !== "complete") {
      restore.disabled = true;
      restore.title = status === "failed" ? "This snapshot failed" : "This image is still being written";
    }
    return chip;
  }));

  if (rows.some((row) => (row.status || row.snapshot.status) === "pending")) {
    setTimeout(() => loadSnapshots(node.id, true).catch(() => {}), 5000);
  }
}

function readTransfer(nodeID) {
  const entry = transfers.get(nodeID);
  if (inFlight.has(nodeID) || (entry && Date.now() - entry.at < askAgain)) return;
  inFlight.set(nodeID, request(`/api/cluster/provider?node=${nodeID}`)
    .then((data) => ({ at: Date.now(), data }), (failure) => ({ at: Date.now(), error: failure.message }))
    .then((result) => {
      transfers.set(nodeID, result);
      inFlight.delete(nodeID);
      redraw();
    }));
}

async function loadSnapshots(nodeID, force = false) {
  const entry = snapshots.get(nodeID);
  if (!force && entry && Date.now() - entry.at < askAgain) return entry;
  const result = await request(`/api/cluster/provider/snapshots?node=${nodeID}`)
    .then((rows) => ({ at: Date.now(), rows: rows || [] }))
    .catch((failure) => ({ at: Date.now(), rows: [], error: failure.message }));
  snapshots.set(nodeID, result);
  redraw();
  return result;
}

// The cards are cluster.js's to draw. Asking it to redraw is one custom
// event rather than an import back the other way, which would be a cycle.
function redraw() {
  document.dispatchEvent(new CustomEvent("guard:cloud-updated"));
}

// ---- the link, on /cluster ----

// fillCloudDetail fills one row's cloud section. Called by cluster.js when a
// row is opened and on every redraw of an open row.
export async function fillCloudDetail(panel, node) {
  const section = qs("[data-node-cloud]", panel);
  if (!section) return;
  qs("[data-cloud-linked]", section).hidden = !node.provider_instance_id;
  const accountSelect = qs("[data-cloud-account]", section);
  const instanceSelect = qs("[data-cloud-instance]", section);
  const note = qs("[data-cloud-note]", section);

  // A locked machine keeps its link and cannot be repointed: a link is a new
  // way to act on a machine somebody finished configuring.
  const frozen = !!node.locked;
  qs("[data-cloud-link]", section).disabled = frozen;
  qs("[data-cloud-unlink]", section).disabled = frozen || !node.provider_instance_id;
  accountSelect.disabled = frozen;
  instanceSelect.disabled = frozen;
  if (frozen) note.textContent = "This machine is locked: its cloud link cannot be changed.";

  const list = await computeAccounts();
  if (!list.length) {
    accountSelect.replaceChildren(new Option("No accounts with machines", ""));
    instanceSelect.replaceChildren(new Option("—", ""));
    note.textContent = "Link a machine to an account at a provider that runs machines — add one under Settings → Cloud accounts.";
    return;
  }
  const chosen = Number(accountSelect.value) || node.provider_account_id || list[0].id;
  accountSelect.replaceChildren(...list.map((account) => {
    const option = new Option(account.name, String(account.id));
    option.selected = account.id === chosen;
    return option;
  }));
  await fillInstanceOptions(instanceSelect, chosen, node.provider_instance_id);
}

// computeAccounts is the accounts a machine can actually be linked to. A
// Cloudflare account has no instance to point a row at, and offering one
// would be offering a power switch for something that does not exist.
async function computeAccounts() {
  const [list] = await Promise.all([cloudAccounts(), cloudProviders()]);
  return list.filter((account) => can(account, "compute"));
}

async function fillInstanceOptions(select, accountID, selected) {
  // From the last answer at once, so a row drawn again while somebody is reading
  // it does not blink through an empty box.
  if (lastAccounts) drawInstanceOptions(select, accountID, selected);
  try {
    await cloudMachines();
  } catch (failure) {
    select.replaceChildren(new Option(failure.message, ""));
    return;
  }
  // Chosen from while the answer was on its way: theirs stands.
  if (document.activeElement !== select) drawInstanceOptions(select, accountID, selected);
}

function drawInstanceOptions(select, accountID, selected) {
  const account = lastAccounts.find((entry) => entry.account_id === accountID);
  if (!account?.read) {
    select.replaceChildren(new Option(account?.error || "This account has not answered yet", ""));
    return;
  }
  select.replaceChildren(new Option("Not linked", ""), ...account.instances.map((instance) => {
    const label = [instance.name || instance.id, instance.public_ip, instance.region].filter(Boolean).join(" · ");
    // An instance another machine already watches is listed and refused,
    // rather than hidden: "where is my box" is a worse question than "why is
    // this one greyed out".
    const taken = instance.node_id && instance.id !== selected;
    const option = new Option(taken ? `${label} — watched by ${instance.node_name}` : label, instance.id);
    option.disabled = Boolean(taken);
    option.selected = instance.id === selected;
    return option;
  }));
}

// Every account with machines in it, whole, out of guard's own reading rather
// than the provider's API: asking again costs nothing.
let lastAccounts = null;

export async function cloudMachines() {
  lastAccounts = await request("/api/cluster/cloud", { headers: adminHeaders() });
  return lastAccounts;
}

// ---- the accounts page, /settings/cloud ----

export async function refreshCloud(force = false) {
  if (qs("[data-cloud-accounts]")) await refreshAccountRows();
  if (force) {
    accounts = null;
    forget("cloud.accounts");
  }
}

// What an account at this provider opens, in the words of the pages it opens.
function opens(provider) {
  const can = provider.capabilities || {};
  const parts = [can.compute && "machines", can.registries && "registries", can.storage && "buckets"].filter(Boolean);
  const words = parts.length > 1 ? `${parts.slice(0, -1).join(", ")} and ${parts.at(-1)}` : parts[0] || "nothing yet";
  return `${words[0].toUpperCase()}${words.slice(1)}.`;
}

// openAccount draws the add-account form from what the server says exists. The
// provider list is the binary's shape, so it is asked for once per session.
async function openAccount() {
  const form = openWizard("account");
  if (!form) return;
  form.reset();
  const host = qs("[data-account-providers]", form);
  const template = qs("[data-provider-choice]");
  const list = await cloudProviders();
  if (!list.length) {
    host.replaceChildren(el("p", "text-sm text-destructive", "Guard could not say which providers it can talk to. Reload the page and try again."));
    return;
  }
  host.replaceChildren(...list.map((provider, at) => {
    const choice = template.content.firstElementChild.cloneNode(true);
    const radio = qs("input", choice);
    radio.value = provider.id;
    radio.checked = at === 0;
    qs("[data-name]", choice).textContent = provider.label;
    qs("[data-line]", choice).textContent = opens(provider);
    return choice;
  }));
  describeProvider(form);
}

const chosenProvider = (form) => (providers || []).find((entry) => entry.id === form.elements.provider?.value) || providers?.[0];

// describeProvider says what the chosen provider calls its own secret, and
// asks for an account id only where one is needed. Cloudflare's every
// endpoint hangs off an account id; Vultr's key names its own account, and a
// box for one there would be a box nobody can fill.
function describeProvider(form) {
  const provider = chosenProvider(form);
  if (!provider) return;
  qs("[data-account-key-label]", form).textContent = provider.key_label;
  qs("[data-account-key-hint]", form).textContent = provider.key_hint || "";

  const needed = !!provider.capabilities?.needs_account_id;
  qs("[data-account-external-field]", form).hidden = !needed;
  const external = qs('[data-account="external_id"]', form);
  external.required = needed;
  if (!needed) external.value = "";
  qs("[data-account-external-label]", form).textContent = provider.account_label || "Account ID";
  qs("[data-account-external-hint]", form).textContent = provider.account_hint || "";

  // The S3 pair is optional and only for the providers that need one stored.
  // Vultr reads its own per subscription, so asking for one there would be a
  // box that does nothing.
  const wanted = !!provider.s3_label;
  qs("[data-account-s3-field]", form).hidden = !wanted;
  if (!wanted) {
    qs('[data-account="s3_access_key"]', form).value = "";
    qs('[data-account="s3_secret_key"]', form).value = "";
  }
  qs("[data-account-s3-label]", form).textContent = provider.s3_label || "S3 access key";
  // The heading already says it is optional; saying it twice in two lines reads
  // as a form that is not sure.
  qs("[data-account-s3-hint]", form).textContent = (provider.s3_hint || "").replace(/^Optional\.\s*/, "");
}

wizard("account", {
  check(step, form) {
    if (step === 0 && !form.elements.provider) return "Still reading the providers. Try again in a moment.";
    const access = qs('[data-account="s3_access_key"]', form);
    const secret = qs('[data-account="s3_secret_key"]', form);
    if (step === 1 && !access.value.trim() !== !secret.value.trim()) {
      return { control: access.value.trim() ? secret : access, message: "The two halves go together, or leave both empty." };
    }
    return "";
  },
  async submit(form) {
    const value = (name) => qs(`[data-account="${name}"]`, form)?.value || "";
    submitLabel("account", "Asking the provider…");
    try {
      await request("/api/cloud/accounts", {
        method: "POST", headers: adminHeaders(),
        body: JSON.stringify({
          name: value("name").trim(),
          provider: form.elements.provider.value,
          external_id: value("external_id").trim(),
          s3_access_key: value("s3_access_key").trim(),
          s3_secret_key: value("s3_secret_key"),
          api_key: value("api_key"),
        }),
      });
    } finally {
      submitLabel("account", "Check and add");
    }
    const name = value("name").trim();
    closeWizard("account");
    // The key was in that form. It is stored now, so nothing here keeps it.
    form.reset();
    accounts = null;
    await refreshAccountRows();
    accountStatus(`The key works. ${name} is stored.`);
  },
});

function accountStatus(message) {
  const note = qs("[data-cloud-account-status]");
  if (note) note.textContent = message;
}

async function refreshAccountRows() {
  const host = qs("[data-cloud-accounts]");
  if (!host) return;
  try {
    const [list] = await Promise.all([cloudAccounts(true), cloudProviders()]);
    host.replaceChildren(...list.map(accountRow));
    qs("[data-cloud-accounts-empty]").hidden = list.length > 0;
  } catch (failure) {
    accountStatus(failure.message);
  }
}

function accountRow(account) {
  const row = qs("[data-cloud-account-row]").content.firstElementChild.cloneNode(true);
  const provider = (providers || []).find((entry) => entry.id === account.provider);
  row.dataset.accountRow = account.id;
  qs("[data-name]", row).textContent = account.name;
  qs("[data-provider]", row).textContent = provider?.label || account.provider;
  // The account id is not a secret, and seeing which account a key points at is
  // half of knowing whether it is the right key.
  qs("[data-external]", row).textContent = account.external_id || "";
  // A stored S3 pair is worth saying out loud: it is the difference between an
  // account whose buckets can be opened and one whose cannot.
  qs("[data-line]", row).textContent = [
    provider ? `Opens ${opens(provider)[0].toLowerCase()}${opens(provider).slice(1)}` : "This guard no longer talks to that provider.",
    provider?.s3_label ? (account.has_s3_keys ? "Bucket keys are stored." : "Buckets are listed but cannot be opened yet.") : "",
  ].filter(Boolean).join(" ");
  // Offered only where the provider needs a pair stored, and the word changes
  // with what is there: adding and replacing are different decisions.
  const keys = qs('[data-act="s3"]', row);
  keys.hidden = !provider?.s3_label;
  qs("[data-label]", keys).textContent = account.has_s3_keys ? "Replace bucket keys" : "Add bucket keys";
  attachMenu(row, `menu-account-${account.id}`);
  return row;
}

// ---- the S3 pair on an existing account ----

let s3For = null;

function openS3(account) {
  const form = openWizard("account-s3");
  if (!form) return;
  form.reset();
  s3For = account;
  qs("[data-s3-title]").textContent = `Bucket keys for ${account.name}`;
  qs("[data-s3-forget]", form).hidden = !account.has_s3_keys;
}

const pair = (name) => qs(`[data-s3="${name}"]`);

wizard("account-s3", {
  check() {
    const access = pair("access").value.trim();
    const secret = pair("secret").value.trim();
    if (!access !== !secret) return { control: access ? pair("secret") : pair("access"), message: "The two halves go together." };
    if (!access && !s3For.has_s3_keys) return { control: pair("access"), message: "Paste the pair." };
    return "";
  },
  async submit(form) {
    await request("/api/cloud/accounts/s3", {
      method: "PUT", headers: adminHeaders(),
      body: JSON.stringify({ account_id: s3For.id, s3_access_key: pair("access").value.trim(), s3_secret_key: pair("secret").value.trim() }),
    });
    const forgot = !pair("access").value.trim();
    closeWizard("account-s3");
    form.reset();
    accounts = null;
    await refreshAccountRows();
    accountStatus(forgot ? `Guard no longer has bucket keys for ${s3For.name}.` : `The pair works. ${s3For.name} can open its buckets.`);
  },
});

// ---- what the presses do ----

document.addEventListener("click", (event) => {
  if (event.target.closest("[data-account-new]")) { openAccount(); return; }
  const row = event.target.closest("[data-account-row]");
  const act = event.target.closest("[data-act]");
  if (!row || !act) return;
  const account = (accounts || []).find((entry) => String(entry.id) === row.dataset.accountRow);
  if (!account) return;
  if (act.dataset.act === "s3") openS3(account);
  if (act.dataset.act === "remove") removeAccount(account.id, account.name);
});

document.addEventListener("change", (event) => {
  const providerSelect = event.target.closest('[data-account="provider"]');
  if (providerSelect) {
    describeProvider(providerSelect.closest("[data-cloud-account-form]"));
    return;
  }
  const accountSelect = event.target.closest("[data-cloud-account]");
  if (accountSelect) {
    const panel = accountSelect.closest("[data-node-cloud]");
    fillInstanceOptions(qs("[data-cloud-instance]", panel), Number(accountSelect.value), "");
    return;
  }
});

document.addEventListener("click", (event) => {
  const link = event.target.closest("[data-cloud-link]");
  if (link) { saveLink(link.closest("[data-node-cloud]"), false); return; }
  const unlink = event.target.closest("[data-cloud-unlink]");
  if (unlink) { saveLink(unlink.closest("[data-node-cloud]"), true); return; }

  const card = event.target.closest("[data-node-id]");
  if (!card) return;
  const nodeID = Number(card.dataset.nodeId);

  const toggle = event.target.closest("[data-cloud-snapshots-toggle]");
  if (toggle) {
    if (openSnapshots.has(nodeID)) openSnapshots.delete(nodeID);
    else { openSnapshots.add(nodeID); loadSnapshots(nodeID).catch(() => {}); }
    redraw();
    return;
  }
  const power = event.target.closest("[data-cloud-power]");
  if (power) { powerNode(nodeID, power.dataset.cloudPower, card); return; }
  if (event.target.closest("[data-cloud-snapshot]")) { takeSnapshot(nodeID, card); return; }
  const remove2 = event.target.closest("[data-snapshot-delete]");
  if (remove2) { deleteSnapshot(nodeID, remove2.closest("[data-snapshot]").dataset.snapshot, card); return; }
  const restore = event.target.closest("[data-snapshot-restore]");
  if (restore) { restoreSnapshot(nodeID, restore.closest("[data-snapshot]").dataset.snapshot, card); }
  const rename = event.target.closest("[data-snapshot-rename]");
  if (rename) { nameSnapshot(nodeID, rename.closest("[data-snapshot]").dataset.snapshot, card); }
});

function nameOf(card) {
  return qs("[data-node-name]", card)?.textContent || "this machine";
}

function cardError(nodeID, message) {
  if (message) problems.set(nodeID, message);
  else problems.delete(nodeID);
  redraw();
}

async function powerNode(nodeID, action, card) {
  const name = nameOf(card);
  const words = {
    start: { title: `Start ${name}?`, body: "The instance powers on. It answers again once it has booted.", confirm: "Yes, start" },
    reboot: { title: `Reboot ${name}?`, body: "This is a power-cycle at the provider, not a reboot over SSH. Anything running on the machine stops now.", confirm: "Yes, reboot" },
    halt: { title: `Stop ${name}?`, body: "The instance stops. It keeps its disk, its address and its bill — and answers nothing until it is started again.", confirm: "Yes, stop" },
  }[action];
  if (!await ask(words)) return;
  const now = Date.now();
  problems.delete(nodeID);
  powerChanges.set(nodeID, {
    expected: action === "halt" ? "stopped" : "running", since: now, until: now + 90_000,
    words: { start: "starting…", reboot: "rebooting…", halt: "stopping…" }[action],
  });
  redraw();
  try {
    await request("/api/cluster/provider/power", {
      method: "POST", headers: adminHeaders(),
      body: JSON.stringify({ node_id: nodeID, action }),
    });
    // Guard reads the account every few seconds for a while after one of these,
    // and the machine list brings the answer. This is for the reboot, which looks
    // the same before and after.
    setTimeout(redraw, 6_500);
    // And this for the one that never came true.
    setTimeout(redraw, 90_500);
  } catch (failure) {
    powerChanges.delete(nodeID);
    cardError(nodeID, failure.message);
  }
}

async function takeSnapshot(nodeID, card) {
  const name = nameOf(card);
  const defaultLabel = `${name}_${new Date().toLocaleDateString("en-GB").replaceAll("/", "-")}`;
  // One sheet, not a name and then an "are you sure": what it costs is said where
  // the button is.
  const label = await askText({
    title: `Snapshot ${name}`,
    lede: "The provider copies the machine's disk. It takes minutes, the machine keeps running, and the copy is billed for as long as it exists.",
    label: "Name", value: defaultLabel, confirm: "Take snapshot", missing: "Give the snapshot a name.",
  });
  if (!label) return;
  try {
    await request("/api/cluster/provider/snapshots", {
      method: "POST", headers: adminHeaders(),
      body: JSON.stringify({ node_id: nodeID, description: label }),
    });
    cardError(nodeID, "");
    openSnapshots.add(nodeID);
    await loadSnapshots(nodeID, true);
  } catch (failure) {
    cardError(nodeID, failure.message);
  }
}

async function nameSnapshot(nodeID, snapshotID, card) {
  const row = snapshots.get(nodeID)?.rows?.find((candidate) => candidate.snapshot.id === snapshotID);
  const suggested = row?.name || row?.snapshot?.description || `${nameOf(card)}_${new Date().toLocaleDateString("en-GB").replaceAll("/", "-")}`;
  const name = await askText({ title: "Name this snapshot", label: "Name", value: suggested, missing: "Give the snapshot a name." });
  if (!name) return;
  try {
    await request("/api/cluster/provider/snapshots", {
      method: "PATCH", headers: adminHeaders(),
      body: JSON.stringify({ node_id: nodeID, snapshot_id: snapshotID, name }),
    });
    cardError(nodeID, "");
    await loadSnapshots(nodeID, true);
  } catch (failure) {
    cardError(nodeID, failure.message);
  }
}

async function deleteSnapshot(nodeID, snapshotID, card) {
  if (!await ask({
    title: "Delete this snapshot?",
    body: "The image is gone at the provider. Anything restored from it has to come from a different one.",
    confirm: "Delete it",
  })) return;
  try {
    await request(`/api/cluster/provider/snapshots?node=${nodeID}&snapshot=${encodeURIComponent(snapshotID)}`,
      { method: "DELETE", headers: adminHeaders() });
    cardError(nodeID, "");
    await loadSnapshots(nodeID, true);
  } catch (failure) {
    cardError(nodeID, failure.message);
  }
}

async function restoreSnapshot(nodeID, snapshotID, card) {
  const name = nameOf(card);
  // The machine's name, typed. The same confirmation locking and deleting
  // take, and for the same reason: a dialog with a yes button is a dialog
  // people click without reading, and this one overwrites a disk.
  if (!await ask({
    title: `Restore ${name} from a snapshot?`,
    body: "Everything on the machine that is not in the image is gone. The instance reboots into the restored disk, and the only undo is a snapshot taken before this one.",
    confirm: "Restore it",
    phrase: name,
  })) return;
  try {
    await request("/api/cluster/provider/restore", {
      method: "POST", headers: adminHeaders(),
      body: JSON.stringify({ node_id: nodeID, snapshot_id: snapshotID }),
    });
    cardError(nodeID, "");
  } catch (failure) {
    cardError(nodeID, failure.message);
  }
}

async function saveLink(section, clear) {
  const nodeID = Number(section.closest("[data-node-id]")?.dataset.nodeId || section.closest("[data-node-row]")?.dataset.nodeId);
  const note = qs("[data-cloud-note]", section);
  const accountID = Number(qs("[data-cloud-account]", section).value);
  const instanceID = clear ? "" : qs("[data-cloud-instance]", section).value;
  if (!clear && !instanceID) { note.textContent = "Choose an instance, or press Unlink."; return; }
  note.textContent = clear ? "Unlinking…" : "Checking the instance against the provider…";
  try {
    const node = await request("/api/cluster/provider/link", {
      method: "PUT", headers: adminHeaders(),
      body: JSON.stringify({ node_id: nodeID, account_id: accountID, instance_id: instanceID, provider: "vultr" }),
    });
    note.textContent = clear ? "Unlinked." : "Linked.";
    transfers.delete(nodeID);
    snapshots.delete(nodeID);
    adopt(node, { settled: true });
  } catch (failure) {
    note.textContent = failure.message;
  }
}

async function removeAccount(id, name) {
  if (!await ask({
    title: `Delete ${name}?`,
    body: "Guard forgets the key. Nothing at the provider is touched, but every machine linked into this account is unlinked.",
    confirm: "Delete account",
  })) return;
  try {
    await request(`/api/cloud/accounts/${id}`, { method: "DELETE", headers: adminHeaders() });
    accounts = null;
    await refreshAccountRows();
    accountStatus(`${name} is gone.`);
  } catch (failure) {
    accountStatus(failure.message);
  }
}
