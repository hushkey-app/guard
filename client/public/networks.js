// The networks sheet on /cluster: a cloud account from the provider's side.
//
// The page lists what guard watches. This lists what there is — every private
// network, the machines on it, and the firewall groups — so a box somebody made
// at the provider is a press on Watch rather than an address to type.
//
// Read on the page's own tick while it is open and never while it is shut. It is
// guard's reading of the account (internal/fleet), so keeping up costs the
// provider nothing.
import { adminHeaders, ago, el, qs, request } from "./core.js";
import { address, adopt, nodeById, openLogin } from "./cluster.js";
import { cloudMachines } from "./cloud.js";
import { ensure } from "./store.js";
import { sheetOpen } from "./sheet.js";

const SHEET = "networks";
const colour = { running: "var(--primary)", stopped: "var(--destructive)" };

// What the last press said. Over the list, because the row it was about has been
// drawn again by the time the answer comes.
let said = "";
let drawn = [];
const joining = new Set(); // instance ids being watched right now

export async function refreshNetworks() {
  if (!sheetOpen(SHEET)) return;
  try {
    await ensure("cluster.cloud", cloudMachines, draw);
    status(said);
  } catch (failure) {
    status(failure.message);
  }
}

document.addEventListener("guard:sheet", (event) => {
  if (event.detail.name !== SHEET) return;
  said = "";
  // Drawn even if the accounts have not moved: whether a machine has a login is
  // the cluster's to say, and that is what somebody went away to add.
  if (drawn.length) draw();
  refreshNetworks();
});

function status(message) {
  const line = qs("[data-networks-status]");
  if (line) line.textContent = message;
}

const clone = (name) => qs(`template[data-network-${name}]`).content.firstElementChild.cloneNode(true);
const plural = (count, one) => `${count} ${one}${count === 1 ? "" : "s"}`;

function draw(accounts = drawn) {
  drawn = accounts || [];
  const host = qs("[data-networks]");
  if (!host) return;
  qs("[data-networks-none]").hidden = drawn.length > 0;
  host.replaceChildren(...drawn.flatMap((account) => drawAccount(account, drawn.length > 1)));
}

function drawAccount(account, named) {
  const out = [];
  if (named) out.push(el("h2", "border-b border-border pb-2 text-base font-bold tracking-tight", account.name));
  if (account.error) {
    out.push(el("p", "text-sm text-destructive wrap-anywhere", account.read
      ? `${account.name} could not be read just now, so this is from ${ago(account.read_at)}: ${account.error}`
      : `${account.name} could not be read: ${account.error}`));
  }
  if (!account.read) return out;
  if (account.networks_error) out.push(el("p", "text-sm text-muted-foreground wrap-anywhere", `The networks are not named, because the list of them was refused: ${account.networks_error}`));

  const on = (id) => account.instances.filter((instance) => (instance.networks || []).some((network) => network.id === id));
  // A network the account would not name still has machines on it.
  const networks = [...account.networks];
  for (const instance of account.instances) {
    for (const network of instance.networks || []) {
      if (!networks.some((known) => known.id === network.id)) networks.push({ id: network.id, name: `VPC ${network.id.split("-")[0]}` });
    }
  }
  networks.sort((a, b) => a.name.localeCompare(b.name));
  for (const network of networks) {
    const machines = on(network.id);
    out.push(section(network.name, [network.subnet, network.region].filter(Boolean).join(" · "), machines.length ? plural(machines.length, "machine") : "No machines",
      machines.map((instance) => instanceRow(account, instance, network.id))));
  }
  const loose = account.instances.filter((instance) => !instance.networks?.length);
  if (loose.length) {
    out.push(section(networks.length ? "On no private network" : "Machines", "", plural(loose.length, "machine"),
      loose.map((instance) => instanceRow(account, instance, ""))));
  }
  if (!account.instances.length) out.push(el("p", "text-sm text-muted-foreground", `${account.name} has no machines in it.`));
  if (account.firewalls_error) out.push(el("p", "text-sm text-muted-foreground wrap-anywhere", `The firewall groups could not be read: ${account.firewalls_error}`));
  if (account.firewalls.length || account.instances.some((instance) => instance.firewall_id)) out.push(firewalls(account));
  return out;
}

function section(title, range, count, rows) {
  const out = clone("section");
  qs("[data-title]", out).textContent = title;
  qs("[data-range]", out).textContent = range;
  qs("[data-count]", out).textContent = count;
  qs("[data-rows]", out).append(...rows);
  return out;
}

function instanceRow(account, instance, networkID) {
  const row = clone("instance");
  row.dataset.instance = instance.id;
  row.dataset.account = account.account_id;
  const installing = instance.status === "pending";
  const dot = qs("[data-dot]", row);
  dot.style.background = installing ? "var(--muted-foreground)" : colour[instance.power_status] || "var(--muted-foreground)";
  dot.title = installing ? "installing" : instance.power_status || "";
  qs("[data-name]", row).textContent = instance.name || instance.public_ip || instance.id;
  const node = instance.node_id ? nodeById(instance.node_id) : null;
  qs("[data-note]", row).textContent = [
    installing ? "installing" : instance.power_status === "stopped" ? "stopped" : "",
    // Somebody gave it a name of its own here, and both are worth knowing.
    instance.node_name && instance.node_name !== instance.name ? `${instance.node_name} here` : "",
  ].filter(Boolean).join(", ");

  const inside = (instance.networks || []).find((network) => network.id === networkID)?.ip || instance.private_ip;
  const group = account.firewalls.find((firewall) => firewall.id === instance.firewall_id);
  qs("[data-where]", row).append(...[
    inside && address(inside),
    instance.public_ip && address(instance.public_ip),
    el("span", "", group ? group.name : instance.firewall_id ? "In a firewall group" : "No firewall group"),
  ].filter(Boolean));

  const watched = qs("[data-watched]", row);
  watched.hidden = !instance.node_id;
  if (instance.node_id) watched.href = `/cluster/${instance.node_id}`;
  qs("[data-network-login]", row).hidden = !node || node.has_password || node.locked;
  const watch = qs("[data-network-watch]", row);
  watch.hidden = Boolean(instance.node_id);
  const busy = joining.has(instance.id);
  // The one thing guard needs of a machine before it can watch it.
  const early = !instance.public_ip && !inside;
  watch.disabled = busy || early;
  watch.textContent = busy ? "Adding…" : "Watch";
  watch.title = early ? "It has no address yet: the provider is still installing it" : "";
  return row;
}

function firewalls(account) {
  const groups = [...account.firewalls].sort((a, b) => a.name.localeCompare(b.name));
  const names = (machines) => machines.map((instance) => instance.name || instance.public_ip || instance.id).join(", ");
  const rows = groups.map((group) => {
    const row = clone("firewall");
    qs("[data-name]", row).textContent = group.name;
    qs("[data-note]", row).textContent = plural(group.rules, "rule");
    qs("[data-members]", row).textContent = names(account.instances.filter((instance) => instance.firewall_id === group.id)) || "In front of nothing";
    return row;
  });
  const open = account.instances.filter((instance) => !instance.firewall_id);
  if (open.length) {
    const row = clone("firewall");
    qs("[data-name]", row).textContent = "No group";
    qs("[data-members]", row).textContent = names(open);
    rows.push(row);
  }
  return section("Firewall groups", "", plural(groups.length, "group"), rows);
}

// watch declares a machine for an instance. The page behind has it before this
// sheet is told: adopt puts the answer in the list both of them read.
async function watch(instanceID, accountID) {
  joining.add(instanceID);
  draw();
  try {
    const node = await request("/api/cluster/provider/import", {
      method: "POST", headers: adminHeaders(),
      body: JSON.stringify({ account_id: accountID, instance_id: instanceID }),
    });
    adopt(node);
    for (const instance of drawn.flatMap((account) => account.instances)) {
      if (instance.id === instanceID) Object.assign(instance, { node_id: node.id, node_name: node.name });
    }
    said = `${node.name} is watched. Add its login and guard can read its CPU, memory and disk, and deploy to it.`;
  } catch (failure) {
    said = failure.message;
  }
  joining.delete(instanceID);
  draw();
  status(said);
}

document.addEventListener("click", (event) => {
  const row = event.target.closest("[data-instance]");
  if (!row || !row.closest("[data-networks]")) return;
  if (event.target.closest("[data-network-watch]")) watch(row.dataset.instance, Number(row.dataset.account));
  if (event.target.closest("[data-network-login]")) {
    const instance = drawn.flatMap((account) => account.instances).find((entry) => entry.id === row.dataset.instance);
    if (instance?.node_id) openLogin(instance.node_id);
  }
});
