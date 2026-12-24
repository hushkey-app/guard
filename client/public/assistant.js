// Settings → Assistant: the OpenAI key, what it may cost, and the keys other
// people's agents hold. Asking is ask.js; this is how it is set up.

import { adminHeaders, ago, qs, request } from "./core.js";
import { ensure, forget, get as recall } from "./store.js";
import { ask } from "./cluster.js";
import { openSheet } from "./sheet.js";
import { askText, closeWizard, openWizard, submitLabel, wizard } from "./wizard.js";
import { money } from "./answer.js";
import { refreshAsk } from "./ask.js";

let keys = [];

export async function refreshAssistant() {
  if (!qs("[data-assistant-card]")) return;
  await Promise.allSettled([refreshSetup(), refreshKeys()]);
}

async function refreshSetup() {
  try {
    // The same key ask.js reads, drawn here as well, so the drawing is not left to
    // whichever of the two got there first.
    draw(await ensure("assistant", () => request("/api/assistant")));
  } catch (failure) {
    status(failure.message);
  }
}

function draw(setup) {
  if (!qs("[data-assistant-card]")) return;
  qs("[data-openai-on]").hidden = !setup.connected;
  qs("[data-openai-off]").hidden = setup.connected;
  qs("[data-openai-connect]")?.toggleAttribute("hidden", setup.connected);
  const limit = setup.limit_cents / 100;
  qs("[data-openai-spent]").textContent = `${setup.spent ? money(setup.spent) : "Nothing"} of $${limit}`;
  qs("[data-openai-bar]").style.width = `${Math.min(100, limit ? (setup.spent / limit) * 100 : 0)}%`;
  qs("[data-openai-count]").textContent = setup.spent >= limit
    ? "The limit is reached. Guard asks nothing more until next month, or until the limit is raised."
    : `${setup.questions === 1 ? "1 question" : `${setup.questions || "No"} questions`} so far. Guard stops asking at the limit.`;
}

function status(words) {
  const line = qs("[data-assistant-status]");
  if (line) line.textContent = words;
}

async function save(body) {
  const setup = await request("/api/assistant", { method: "PUT", headers: adminHeaders(), body: JSON.stringify(body) });
  forget("assistant");
  await refreshSetup();
  refreshAsk();
  return setup;
}

const limitOf = (words) => Math.round(Number(String(words).replace(/^\$/, "")) * 100);

wizard("openai", {
  start() {
    qs("[data-openai-title]").textContent = "Connect OpenAI";
    submitLabel("openai", "Check and connect");
  },
  async submit(form) {
    const key = qs("[data-openai-key]", form);
    await save({ api_key: key.value.trim(), limit_cents: limitOf(qs("[data-openai-limit-value]", form).value) });
    key.value = "";
    closeWizard("openai");
    status("Connected. Ask is at the top of every page.");
  },
});

// The key does not stay in a form nobody finished.
document.addEventListener("close", (event) => {
  if (event.target.matches?.('dialog[data-sheet="openai"]')) qs("[data-openai-key]").value = "";
  if (event.target.matches?.("[data-agent-token]")) { minted = ""; qs("[data-agent-setup]").textContent = ""; }
}, true);

function replaceKey() {
  const form = openWizard("openai");
  if (!form) return;
  qs("[data-openai-title]").textContent = "Replace the key";
  submitLabel("openai", "Check and replace");
  qs("[data-openai-limit-value]", form).value = recall("assistant").limit_cents / 100;
}

async function changeLimit() {
  const typed = await askText({
    title: "Monthly limit", lede: "Guard stops asking OpenAI when the month has cost this much.",
    label: "Dollars a month", value: String(recall("assistant").limit_cents / 100), confirm: "Save limit", missing: "Between $1 and $1,000.",
  });
  if (typed === null) return;
  const cents = limitOf(typed);
  if (!Number.isFinite(cents)) return status(`${typed} is not an amount.`);
  try {
    await save({ limit_cents: cents });
    status(`The limit is $${cents / 100} a month.`);
  } catch (failure) {
    status(failure.message);
  }
}

async function disconnect() {
  if (!await ask({
    title: "Disconnect OpenAI?",
    body: "Guard forgets the key, and Ask stops working for everybody. Agents and Worth a look keep working. The key itself still works until it is deleted at OpenAI.",
    confirm: "Disconnect",
  })) return;
  try {
    await request("/api/assistant", { method: "DELETE", headers: adminHeaders() });
    forget("assistant");
    status("Disconnected.");
    await refreshSetup();
    refreshAsk();
  } catch (failure) {
    status(failure.message);
  }
}

// --- agents ----------------------------------------------------------------

async function refreshKeys() {
  const host = qs("[data-agent-rows]");
  try {
    await ensure("assistant.keys", () => request("/api/assistant/keys", { headers: adminHeaders() }), (answer) => {
      keys = answer;
      const live = keys.filter((key) => !gone(key));
      host.replaceChildren(...live.map(keyRow));
      qs("[data-agent-empty]").hidden = live.length > 0;
    });
  } catch (failure) {
    host.replaceChildren();
    qs("[data-agent-empty]").hidden = false;
    if (failure.status === 403) status("Only an admin can see and change this.");
    else status(failure.message);
  }
}

// Go writes a time nobody has set as year one.
const never = (time) => !time || time.startsWith("0001-");
const gone = (key) => !never(key.revoked_at);

function keyRow(key) {
  const row = qs("[data-agent-row-template]").content.firstElementChild.cloneNode(true);
  row.dataset.agent = key.id;
  qs("[data-agent-name]", row).textContent = key.name;
  qs("[data-agent-write]", row).hidden = !key.can_write;
  qs("[data-agent-prefix]", row).textContent = `${key.prefix}…`;
  qs("[data-agent-seen]", row).textContent = never(key.last_used_at) ? `, made ${ago(key.created_at)}, never used` : `, last used ${ago(key.last_used_at)}`;
  return row;
}

wizard("agent-key", {
  async submit(form) {
    const made = await request("/api/assistant/keys", {
      method: "POST", headers: adminHeaders(),
      body: JSON.stringify({ name: qs("[data-agent-key-name]", form).value.trim(), can_write: form.elements["agent-key-access"].value === "write" }),
    });
    minted = made.token;
    openSheet("agent-token");
    qs('[name="agent-client"][value="claude"]').checked = true;
    showSetup();
    forget("assistant.keys");
    forget("assistant");
    await refreshKeys();
  },
});

// The key, for as long as the sheet that shows it is open.
let minted = "";

// setups is how each client is told, as its own documentation has it.
const setups = {
  claude: (url, key) => ["Run this once in a terminal. Add --scope user to have it in every project.",
    `claude mcp add --transport http guard ${url} --header "Authorization: Bearer ${key}"`],
  codex: (url, key) => ["Run both in a terminal. Codex reads the key from the environment when it starts, so keep the first line in your shell's profile.",
    `export GUARD_AGENT_KEY="${key}"\ncodex mcp add guard --url ${url} --bearer-token-env-var GUARD_AGENT_KEY`],
  other: (url, key) => ["Anything that speaks MCP over HTTP needs this address and this header. Many take them as JSON, in this shape.",
    JSON.stringify({ mcpServers: { guard: { url, headers: { Authorization: `Bearer ${key}` } } } }, null, 2)],
};

function showSetup() {
  const chosen = qs('[name="agent-client"]:checked')?.value || "claude";
  const [how, lines] = setups[chosen](`${location.origin}/v1/mcp`, minted);
  qs("[data-agent-how]").textContent = how;
  qs("[data-agent-setup]").textContent = lines;
  qs("[data-agent-copy] [data-label]").textContent = "Copy";
  const warning = qs("[data-agent-warning]");
  const open = location.protocol !== "https:" && !["localhost", "127.0.0.1", "[::1]"].includes(location.hostname);
  warning.hidden = !open;
  warning.textContent = open ? "This address is not encrypted, so the key can be read on its way here. Use it on a private network, or put guard behind HTTPS first." : "";
}

async function copySetup(button) {
  const label = qs("[data-label]", button);
  const lines = qs("[data-agent-setup]");
  try {
    await navigator.clipboard.writeText(lines.textContent);
    label.textContent = "Copied";
  } catch {
    // Refused, or a page served without TLS, where there is no clipboard at all.
    getSelection().selectAllChildren(lines);
    label.textContent = "Selected, press Ctrl C";
  }
}

async function revoke(id) {
  const key = keys.find((entry) => entry.id === id);
  if (!key || !await ask({
    title: `Revoke ${key.name}?`,
    body: "Whatever holds it stops reading this guard on its very next call.",
    confirm: "Revoke key",
  })) return;
  try {
    await request(`/api/assistant/keys/${id}`, { method: "DELETE", headers: adminHeaders() });
    forget("assistant.keys");
    forget("assistant");
    status(`${key.name} is revoked.`);
    await refreshKeys();
  } catch (failure) {
    status(failure.message);
  }
}

document.addEventListener("click", (event) => {
  const on = (selector) => event.target.closest?.(selector);
  if (on("[data-openai-replace]")) return replaceKey();
  if (on("[data-openai-limit]")) return void changeLimit();
  if (on("[data-openai-disconnect]")) return void disconnect();
  if (on("[data-agent-copy]")) return void copySetup(on("[data-agent-copy]"));
  if (on("[data-agent-revoke]")) return void revoke(Number(on("[data-agent]").dataset.agent));
});

document.addEventListener("change", (event) => {
  if (event.target.name === "agent-client") showSetup();
});
