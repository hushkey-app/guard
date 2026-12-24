// Ask: a question in somebody's own words, and the answer as it is worked out.
//
// The sheet is in the document shell, so this conversation belongs to the session
// and not to a page. An answer that names a page is followed there, and it is
// still arriving when the sheet is opened again. Closing the tab ends it: the
// server keeps none of it.
//
// What the model wrote is read by answer.js and put on the page as text nodes.
// What it drafted is drawn by the same renderer a saved panel is, and saved only
// when somebody presses the button on it.

import { adminHeaders, el, qs, request, text } from "./core.js";
import { ensure, forget, get as recall } from "./store.js";
import { describe, draw } from "./charts.js";
import { bodyFor, openDraft, refreshViews, renderLegend } from "./views.js";
import { closeSheet, openSheet, sheetOpen } from "./sheet.js";
import { money, notes, pageLink, parseAnswer, turnsOf } from "./answer.js";

// { question, steps, answer, drafts: [{ view, rule, says, destination, saved }], node }
let conversation = [];
// The question being answered, as what stops it.
let running = null;
// The record a conversation is about. Kept for the questions that follow: "and who
// else was hit by it" is still about the same line.
let about = {};

const sheet = () => qs("[data-assistant]");
const setup = () => recall("assistant");
const clone = (name) => qs(`[data-ask-${name}-template]`).content.firstElementChild.cloneNode(true);

// refreshAsk learns whether there is anybody to ask. The buttons that ask about
// one row are on the page only when there is (app.css reads the attribute).
export async function refreshAsk() {
  if (!sheet()) return;
  try {
    await ensure("assistant", () => request("/api/assistant"));
  } catch { /* the sheet says so when it is opened */ }
  drawState();
}

function drawState() {
  const connected = Boolean(setup()?.connected);
  document.documentElement.toggleAttribute("data-ask-ready", connected);
  const host = sheet();
  if (!host?.open) return;
  const talking = conversation.length > 0;
  qs("[data-ask-setup]", host).hidden = connected || !setup();
  qs("[data-ask-start]", host).hidden = !connected || talking;
  qs("[data-ask-foot]", host).hidden = !connected;
  qs("[data-ask-new]", host).hidden = !talking;
  qs("[data-ask-send]", host).hidden = Boolean(running);
  qs("[data-ask-stop]", host).hidden = !running;
  const { spent = 0, limit_cents: limit = 0 } = setup() || {};
  const last = conversation.at(-1)?.cost;
  const month = `${spent ? money(spent) : "nothing"} of $${limit / 100} spent this month`;
  qs("[data-ask-cost]", host).textContent = last ? `This answer: ${money(last)} · ${month}` : month[0].toUpperCase() + month.slice(1);
}

// What somebody on this page is likely to want to know. Questions a reading of the
// telemetry can answer, and one that makes something.
const suggestions = {
  "/": ["What should I look at right now?", "What changed in the last hour?", "Which service fails most, and why?"],
  "/logs": ["Which errors are new today?", "What are the commonest errors, and what causes them?", "Chart errors by service over the last day"],
  "/traces": ["Which routes are slowest, and where does the time go?", "What is failing, and where does it break?", "Chart how long requests take, by route"],
  "/metrics": ["Is anything unusual in my metrics?", "Which metrics are worth an alert?", "What does each of these metrics tell me?"],
  "/views": ["Make me a dashboard for my busiest service", "Warn me when more requests fail than usual", "What am I not watching that I should be?"],
  "/cluster": ["Which machine needs attention first?", "Warn me when a disk is nearly full"],
  "/deploys": ["Did anything get worse after the last deploy?"],
  "/checks": ["Why did the last check fail?"],
};

function suggest() {
  const list = suggestions[location.pathname] || suggestions["/"];
  qs("[data-ask-suggestions]").replaceChildren(...list.map((words) => {
    const button = clone("suggestion");
    button.textContent = words;
    return button;
  }));
}

// askGuard opens the sheet and asks. With nobody connected the sheet explains
// that; with a question already being answered the words wait in the box.
export async function askGuard(question, row = null) {
  if (!openSheet("assistant")) return;
  if (row) about = row;
  if (!setup()) await refreshAsk();
  if (!setup()?.connected || running) {
    const box = qs("[data-ask-words]");
    if (setup()?.connected && box) { box.value = question; fit(box); }
    return;
  }
  send(question);
}

async function send(question) {
  question = question.trim();
  if (!question || running) return;
  const turn = { question, steps: [], answer: "", drafts: [], cost: 0, node: clone("turn") };
  const body = JSON.stringify({
    turns: turnsOf(conversation, question), page: location.pathname, search: location.search,
    zone: Intl.DateTimeFormat().resolvedOptions().timeZone, ...about,
  });
  conversation.push(turn);
  qs("[data-ask-question]", turn.node).textContent = question;
  qs("[data-ask-log]").append(turn.node);

  const stopper = running = new AbortController();
  drawState();
  // The question goes to the top and stays there. The last turn is as tall as the
  // sheet, so there is always room under it, and an answer is read from its first
  // line however much arrives below.
  turn.node.scrollIntoView({ block: "start" });
  let ended = false;
  try {
    const response = await fetch("/api/assistant/ask", { method: "POST", headers: adminHeaders(), body, signal: stopper.signal });
    if (!response.ok) {
      const refusal = await response.json().catch(() => ({}));
      throw new Error(response.status === 401 ? "You have been signed out. Reload the page to sign in again." : refusal.error || response.statusText);
    }
    for await (const note of notes(response.body)) {
      if (note.type === "step") step(turn, note.text);
      else if (note.type === "draft") drafted(turn, note.draft);
      else if (note.type === "answer") answered(turn, note.text);
      else if (note.type === "error") throw new Error(note.text);
      else if (note.type === "done") { ended = true; turn.cost = note.cost; }
    }
    if (!ended) throw new Error("The connection was cut before the answer arrived.");
  } catch (failure) {
    if (stopper.signal.aborted) finish(turn, "Stopped");
    else failed(turn, failure.message);
  } finally {
    if (running === stopper) running = null;
    finish(turn);
    forget("assistant");
    refreshAsk();
  }
}

function step(turn, words) {
  turn.steps.push(words);
  qs("[data-ask-doing]", turn.node).textContent = words;
  qs("[data-ask-step-list]", turn.node).append(el("li", "wrap-anywhere", words));
}

function answered(turn, words) {
  turn.answer = words;
  qs("[data-ask-answer]", turn.node).replaceChildren(...parseAnswer(words).map(block));
}

// The steps fold to a line once there is an answer to read instead.
function finish(turn, words = "") {
  qs("[data-ask-working]", turn.node).hidden = true;
  const doing = qs("[data-ask-doing]", turn.node);
  const count = turn.steps.length;
  if (words) turn.ended = words;
  doing.textContent = turn.ended || (count ? `Looked ${count === 1 ? "once" : `${count} times`}` : "Answered without looking");
  qs("[data-ask-steps]", turn.node).hidden = !count && !turn.ended;
  qs("[data-ask-all]", turn.node).hidden = turn.drafts.filter((draft) => draft.view && !draft.saved).length < 2;
}

function failed(turn, message) {
  const line = qs("[data-ask-error]", turn.node);
  line.textContent = message;
  line.hidden = false;
  turn.ended = turn.steps.length ? "Did not finish" : "";
  // Back in the box, so asking again is one press.
  const box = qs("[data-ask-words]");
  if (box && !box.value) { box.value = turn.question; fit(box); }
}

// --- an answer, as nodes -----------------------------------------------------

function block({ kind, spans, items, text: code }) {
  if (kind === "code") return el("pre", "overflow-x-auto rounded-lg border border-border bg-raised px-4 py-3 font-mono text-xs leading-6 whitespace-pre-wrap wrap-anywhere", code);
  if (kind === "list" || kind === "numbers") {
    const list = el(kind === "list" ? "ul" : "ol", kind === "list" ? "list-disc space-y-1 pl-5" : "list-decimal space-y-1 pl-5");
    for (const item of items) {
      const row = el("li");
      row.append(...item.map(span));
      list.append(row);
    }
    return list;
  }
  const paragraph = el("p");
  paragraph.append(...spans.map(span));
  return paragraph;
}

function span({ kind, text: words, spans, href }) {
  if (kind === "code") return el("code", "rounded bg-accent px-1 py-0.5 font-mono text-[.8125rem]", words);
  if (kind === "bold") {
    const strong = el("strong", "font-semibold");
    strong.append(...spans.map(span));
    return strong;
  }
  if (kind === "link") {
    const link = el("a", "underline underline-offset-2 hover:text-primary", words);
    link.href = pageLink(href);
    link.dataset.askLink = "";
    return link;
  }
  return text(words);
}

// --- what it drafted -----------------------------------------------------------

function drafted(turn, draft) {
  // Drafted again under the same name is that one, put right.
  const at = turn.drafts.findIndex((other) => other.view && draft.view && other.view.name === draft.view.name);
  const card = clone("draft");
  if (at >= 0) turn.drafts[at].node.replaceWith(card);
  else qs("[data-ask-drafts]", turn.node).append(card);
  const entry = { ...draft, node: card };
  if (at >= 0) turn.drafts[at] = entry;
  else turn.drafts.push(entry);

  const { view, rule } = draft;
  const alert = view?.alert;
  qs("[data-draft-name]", card).textContent = view ? view.name : "Alert";
  qs("[data-draft-line]", card).textContent = view ? describe(view.query, view.panel) : `${draft.says}.`;
  qs("[data-draft-edit]", card).hidden = !view;
  qs("[data-draft-save] [data-label]", card).textContent = rule ? "Add alert" : view.id ? "Update panel" : "Add to Views";
  if (alert) {
    const line = qs("[data-draft-alert]", card);
    line.hidden = false;
    qs("span", line).textContent = `Alerts when it is ${alert.op} ${alert.threshold}${alert.for_seconds ? ` for ${Math.round(alert.for_seconds / 60)} min` : ""}${draft.destination ? `, to ${draft.destination}` : ""}.`;
  }
  if ((rule || alert) && !draft.destination) chooseDestination(card, Boolean(view));
  if (view) drawDraft(card, view);
}

async function drawDraft(card, view) {
  const host = qs("[data-draft-body]", card);
  host.append(bodyFor(view.panel));
  try {
    const frame = await request("/api/views/preview", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ panel: view.panel, query: view.query }),
    });
    // Nothing to press in it: what a mark opens is behind this sheet.
    renderLegend(qs("[data-draft-legend]", card), draw(host.firstElementChild, frame, { view }));
  } catch (failure) {
    host.replaceChildren();
    qs("[data-draft-error]", card).textContent = failure.message;
  }
}

// An alert with nowhere to go. A panel can be saved without its alert, and a rule
// is nothing but one.
async function chooseDestination(card, optional) {
  const where = qs("[data-draft-where]", card);
  const select = qs("select", where);
  where.hidden = false;
  let hooks = [];
  try {
    hooks = await request("/api/webhooks", { headers: adminHeaders() });
  } catch { /* not an admin: saving says so */ }
  select.replaceChildren(...hooks.map((hook) => new Option(hook.name, hook.id)));
  if (optional) select.append(new Option(hooks.length ? "Nobody, save the panel without the alert" : "Nobody yet, save the panel without the alert", 0));
  if (!hooks.length && !optional) {
    where.hidden = true;
    qs("[data-draft-error]", card).textContent = "There is nowhere to send an alert yet. Add a destination under Settings, Alerts, then ask again.";
    qs("[data-draft-save]", card).disabled = true;
  }
}

async function saveDraft(draft) {
  const card = draft.node;
  const button = qs("[data-draft-save]", card);
  const problem = qs("[data-draft-error]", card);
  const where = qs("[data-draft-where]", card);
  const webhook = where.hidden ? 0 : Number(qs("select", where).value);
  button.disabled = true;
  problem.textContent = "";
  try {
    let saved;
    if (draft.rule) {
      saved = await request("/api/cluster/monitors", {
        method: "PUT", headers: adminHeaders(), body: JSON.stringify({ ...draft.rule, webhook_id: draft.rule.webhook_id || webhook }),
      });
      forget("alerts.catalogue");
    } else {
      const view = structuredClone(draft.view);
      if (view.alert && !view.alert.webhook_id) {
        if (webhook) view.alert.webhook_id = webhook;
        else delete view.alert;
      }
      saved = await request(view.id ? `/api/views/${view.id}` : "/api/views", {
        method: view.id ? "PUT" : "POST", headers: adminHeaders(), body: JSON.stringify(view),
      });
      draft.view = { ...draft.view, id: saved?.id || view.id };
      refreshViews().catch(() => {});
    }
    draft.saved = true;
    where.hidden = true;
    button.hidden = true;
    qs("[data-draft-edit]", card).hidden = true;
    const done = qs("[data-draft-done]", card);
    done.hidden = false;
    qs("span", done).textContent = draft.rule ? "Added." : "Saved.";
    const link = qs("a", done);
    link.href = draft.rule ? "/settings/alerts" : "/views";
    link.textContent = draft.rule ? "Open Alerts" : "Open Views";
  } catch (failure) {
    problem.textContent = failure.status === 403 ? "Only an admin can save this. Show them the panel, or ask them to." : failure.message;
    button.disabled = false;
  }
}

const turnOf = (node) => conversation.find((turn) => turn.node.contains(node));
const draftOf = (node) => turnOf(node)?.drafts.find((draft) => draft.node.contains(node));

// --- the box -------------------------------------------------------------------

function fit(box) {
  box.style.height = "auto";
  box.style.height = `${box.scrollHeight + 2}px`;
}

function sendBox() {
  const box = qs("[data-ask-words]");
  const words = box.value;
  if (!words.trim() || running) return;
  box.value = "";
  fit(box);
  send(words);
}

document.addEventListener("guard:sheet", (event) => {
  if (event.detail.name !== "assistant") return;
  suggest();
  drawState();
  refreshAsk();
  const box = qs("[data-ask-words]");
  // Not on a phone, where the keyboard would cover what is being read.
  if (box && matchMedia("(pointer: fine)").matches) box.focus();
});

document.addEventListener("submit", (event) => {
  if (event.target.matches("[data-ask-form]")) {
    event.preventDefault();
    sendBox();
  }
  // The new-panel sheet's own box asks here: what comes back is a draft.
  if (event.target.matches("[data-panel-words-form]")) {
    event.preventDefault();
    const box = qs("[data-panel-words]", event.target);
    const words = box.value.trim();
    box.value = "";
    if (words) askGuard(`Make me a panel: ${words}`);
  }
});

document.addEventListener("keydown", (event) => {
  if (!event.target.matches?.("[data-ask-words]") || event.key !== "Enter" || event.shiftKey || event.isComposing) return;
  event.preventDefault();
  sendBox();
});

document.addEventListener("input", (event) => {
  if (event.target.matches?.("[data-ask-words]")) fit(event.target);
});

document.addEventListener("click", (event) => {
  const asker = event.target.closest?.("[data-ask]");
  if (asker) {
    const row = {};
    if (Number(asker.dataset.event)) row.event_id = Number(asker.dataset.event);
    if (asker.dataset.trace) row.trace_id = asker.dataset.trace;
    askGuard(asker.dataset.question || "What is this, and does it need anything doing?", Object.keys(row).length ? row : null);
    return;
  }
  if (event.target.closest?.("[data-ask-link]")) { closeSheet("assistant"); return; }
  if (!sheetOpen("assistant")) return;
  const suggestion = event.target.closest("[data-ask-suggestion]");
  if (suggestion) return void send(suggestion.textContent);
  if (event.target.closest("[data-ask-stop]")) return void running?.abort();
  if (event.target.closest("[data-ask-new]")) {
    running?.abort();
    running = null;
    conversation = [];
    about = {};
    qs("[data-ask-log]").replaceChildren();
    suggest();
    drawState();
    return;
  }
  const save = event.target.closest("[data-draft-save]");
  if (save) return void saveDraft(draftOf(save)).then(() => finish(turnOf(save)));
  const edit = event.target.closest("[data-draft-edit]");
  if (edit) {
    const { view } = draftOf(edit);
    closeSheet("assistant");
    openDraft(view);
    return;
  }
  const all = event.target.closest("[data-draft-all]");
  if (all) saveAll(turnOf(all), all);
});

async function saveAll(turn, button) {
  button.disabled = true;
  // In order, so they are laid out the way the answer lists them.
  for (const draft of turn.drafts) if (draft.view && !draft.saved) await saveDraft(draft);
  button.disabled = false;
  finish(turn);
}
