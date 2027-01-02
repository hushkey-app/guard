// The volumes of a machine: disks made in the provider's console, put on one
// machine and taken off it from here.
//
// Which volumes a machine has arrives with the machine, out of guard's reading of
// the account (internal/fleet). The sheet that offers the rest of them asks for
// the account whole, which is the same reading.
import { adminHeaders, el, qs, request } from "./core.js";
import { ask, nodeById } from "./cluster.js";
import { cloudMachines, providerName } from "./cloud.js";
import { closeWizard, openWizard, submitLabel, wizard } from "./wizard.js";

// The presses that have not come true yet. The provider answers one before the
// disk has moved, and a row drawn as it was would offer the press again.
const moves = new Map(); // volume id -> { nodeID, volume, attaching, until }
const patience = 60_000;
// What the last press was refused with, by machine: the card it was pressed on
// has been drawn again by the time the answer comes.
const problems = new Map();

// The cards are cluster.js's to draw.
const redraw = () => document.dispatchEvent(new CustomEvent("guard:cloud-updated"));

const describe = (volume) => [
  volume.size_gb ? `${volume.size_gb} GB` : "",
  volume.kind,
  volume.region,
  volume.monthly_cost ? `$${volume.monthly_cost} a month` : "",
  volume.bootable ? "bootable" : "",
].filter(Boolean).join(" · ");

// pending is the moves of one machine still on their way, and forgets the ones
// that have arrived or are not going to.
function pending(node) {
  const has = new Set((node.cloud?.volumes || []).map((volume) => volume.id));
  const out = new Map();
  for (const [id, move] of moves) {
    if (move.nodeID !== node.id) continue;
    if (has.has(id) === move.attaching || Date.now() > move.until) moves.delete(id);
    else out.set(id, move);
  }
  return out;
}

// fillVolumes is called by cloud.js for every open card with a linked machine.
export function fillVolumes(item, node) {
  const host = qs("[data-volumes]", item);
  if (!host) return;
  const cloud = node.cloud;
  host.hidden = !cloud?.power_status;
  if (host.hidden) return;

  const moving = pending(node);
  const attached = cloud.volumes || [];
  const arriving = [...moving.values()].filter((move) => move.attaching).map((move) => move.volume);
  qs("[data-volume-rows]", host).replaceChildren(...[...attached, ...arriving].map((volume) => {
    const row = qs("template[data-volume-row]").content.firstElementChild.cloneNode(true);
    const move = moving.get(volume.id);
    row.dataset.volume = volume.id;
    qs("[data-name]", row).textContent = volume.name;
    qs("[data-line]", row).textContent = [move ? (move.attaching ? "attaching…" : "detaching…") : "", describe(volume)].filter(Boolean).join(" · ");
    const detach = qs("[data-volume-detach]", row);
    detach.disabled = Boolean(move) || node.locked;
    detach.title = node.locked ? "This machine is locked" : "";
    return row;
  }));

  const attach = qs("[data-volume-attach]", host);
  attach.disabled = node.locked;
  attach.title = node.locked ? "This machine is locked" : "";
  const note = qs("[data-volume-note]", host);
  const problem = problems.get(node.id);
  note.textContent = problem
    || (cloud.volumes_error ? `The volumes could not be read: ${cloud.volumes_error}` : "")
    || (attached.length || arriving.length ? "" : "None attached.");
  note.classList.toggle("text-destructive", Boolean(problem));
}

// ---- attaching ----

let machine = null;
let offered = [];

async function openAttach(node) {
  const form = openWizard("volume");
  if (!form) return;
  form.reset();
  machine = node;
  offered = [];
  problems.delete(node.id);
  qs("[data-volume-title]").textContent = `Attach a volume to ${node.name}`;
  submitLabel("volume", "Attach");
  const host = qs("[data-volume-choices]", form);
  const say = (words, tone = "text-muted-foreground") => host.replaceChildren(el("p", `text-sm wrap-anywhere ${tone}`, words));
  say("Reading the account's volumes…");
  let account;
  try {
    account = (await cloudMachines()).find((entry) => entry.account_id === node.provider_account_id);
  } catch (failure) {
    say(failure.message, "text-destructive");
    return;
  }
  // Another machine's sheet, opened while this one was being read.
  if (machine !== node) return;
  if (!account?.read || (account.volumes_error && !account.volumes.length)) {
    say(account?.volumes_error || account?.error || "This account has not answered yet. Try again in a moment.", "text-destructive");
    return;
  }
  const choices = account.volumes.map((volume) => ({ volume, why: whyNot(volume, node, account) }));
  // The ones that can be chosen first, each half in the order it came.
  choices.sort((a, b) => Boolean(a.why) - Boolean(b.why));
  offered = choices.filter((choice) => !choice.why).map((choice) => choice.volume);
  if (!choices.length) {
    say(`${account.name} has no volumes. Make one at ${providerName(node)}, in ${node.cloud.region || "this machine's region"}, and it is listed here.`);
    return;
  }
  host.replaceChildren(...choices.map(({ volume, why }) => {
    const choice = qs("template[data-volume-choice]").content.firstElementChild.cloneNode(true);
    const radio = qs("input", choice);
    radio.value = volume.id;
    radio.disabled = Boolean(why);
    // With one answer there is nothing to choose between.
    radio.checked = offered.length === 1 && !why;
    qs("[data-name]", choice).textContent = volume.name;
    qs("[data-line]", choice).textContent = describe(volume);
    qs("[data-why]", choice).textContent = why;
    return choice;
  }));
  nameSubmit(form);
}

// whyNot is why a volume cannot be put on this machine, or nothing.
function whyNot(volume, node, account) {
  if (volume.instance_id === node.provider_instance_id) return "Already attached to this machine.";
  if (volume.instance_id) {
    const on = account.instances.find((instance) => instance.id === volume.instance_id);
    return `Attached to ${on?.node_name || on?.name || volume.instance_name || "another machine"}. Detach it there first.`;
  }
  if (volume.status && volume.status !== "active") return `Not ready yet: ${providerName(node)} says it is ${volume.status}.`;
  if (node.cloud.region && volume.region !== node.cloud.region) return `It is in ${volume.region} and this machine is in ${node.cloud.region}. A volume stays in its region.`;
  return "";
}

// Asked of the checked one by name: form.elements hands back a lone radio whether
// or not it is checked.
const chosen = (form) => offered.find((volume) => volume.id === qs('input[name="volume"]:checked', form)?.value);

function nameSubmit(form) {
  const volume = chosen(form);
  submitLabel("volume", volume ? `Attach ${volume.name}` : "Attach");
}

wizard("volume", {
  check(step, form) {
    if (!offered.length) return "There is no volume here that can be attached to this machine.";
    return chosen(form) ? "" : "Choose a volume.";
  },
  async submit(form) {
    await move("attach", machine.id, chosen(form));
    closeWizard("volume");
  },
});

// move asks for it, and then draws the row as on its way until the reading says
// it is there. Throws what the provider said when it refused.
async function move(verb, nodeID, volume) {
  await request(`/api/cluster/provider/${verb}`, {
    method: "POST", headers: adminHeaders(),
    body: JSON.stringify({ node_id: nodeID, volume_id: volume.id }),
  });
  moves.set(volume.id, { nodeID, volume, attaching: verb === "attach", until: Date.now() + patience });
  problems.delete(nodeID);
  redraw();
  // For the one that never came true.
  setTimeout(redraw, patience + 500);
}

// ---- detaching ----

async function detach(node, volume) {
  // Its name, typed: guard cannot see whether the disk is mounted, and pulling
  // out one that is loses what had not been written to it yet.
  if (!await ask({
    title: `Detach ${volume.name} from ${node.name}?`,
    body: `The disk leaves while ${node.name} is running. Stop what uses it and unmount it first: guard does not check, and what was not written yet is lost. What is on the volume stays on it, and ${providerName(node)} keeps billing for it.`
      + (volume.bootable ? " This one is bootable: if the machine started from it, the machine stops working." : ""),
    confirm: "Detach it",
    phrase: volume.name,
  })) return;
  try {
    await move("detach", node.id, volume);
  } catch (failure) {
    problems.set(node.id, failure.message);
    redraw();
  }
}

document.addEventListener("click", (event) => {
  const strip = event.target.closest("[data-volumes]");
  const node = strip && nodeById(Number(strip.closest("[data-node-id]")?.dataset.nodeId));
  if (!node) return;
  if (event.target.closest("[data-volume-attach]")) { openAttach(node); return; }
  const row = event.target.closest("[data-volume-detach]")?.closest("[data-volume]");
  const volume = row && node.cloud?.volumes?.find((entry) => entry.id === row.dataset.volume);
  if (volume) detach(node, volume);
});

document.addEventListener("change", (event) => {
  const form = event.target.closest('form[data-wizard="volume"]');
  if (form) nameSubmit(form);
});
