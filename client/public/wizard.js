// The wizard: a form that asks its questions one at a time. The markup and the
// rules are in client/ui/components/sheet.templ.
//
// A page describes its wizard once, at module level, by the name the markup
// carries:
//
//   wizard("deploy", {
//     start(form) {},                // opened by a plain button: empty it
//     enter(step, form) {},          // about to be shown: fill what it needs
//     check(step, form) {},          // "" to go on, or what is wrong
//     submit(form) {},               // the act; throw to say why it failed
//   });
//
// and opens it with openWizard("deploy"). It never binds to an element: the
// form is replaced by every navigation, and a listener on it would go with it.

import { openSheet, closeSheet } from "./sheet.js";

const definitions = new Map();

export function wizard(name, definition) {
  definitions.set(name, definition);
}

const find = (name) => document.querySelector(`form[data-wizard="${name}"]`);
const panels = (form) => [...form.querySelectorAll("[data-wizard-panel]")];
const steps = (form) => [...form.querySelectorAll("[data-wizard-goto]")];
const current = (form) => Number(form.dataset.step || 0);

// openWizard shows a wizard from the start, or from `step` when the answers
// before it are already known. `free` opens every step at once, which is what
// editing something means: nothing is unanswered.
export function openWizard(name, options = {}) {
  const form = find(name);
  if (!form) return null;
  opening = true;
  openSheet(name);
  opening = false;
  begin(form, options);
  return form;
}

// A [data-sheet-open] button opens a wizard without knowing that it is one, so
// that way in starts it at the first question with nothing answered.
let opening = false;
document.addEventListener("guard:sheet", (event) => {
  const form = opening ? null : find(event.detail.name);
  if (!form) return;
  form.reset();
  definitions.get(event.detail.name)?.start?.(form);
  begin(form, {});
});

function begin(form, { step = 0, free = false }) {
  delete form.dataset.touched;
  if (free) form.dataset.free = "true";
  else delete form.dataset.free;
  form.dataset.reached = String(step);
  setBusy(form, false);
  clearErrors(form);
  show(form, step);
}

export const closeWizard = closeSheet;

export function goTo(name, step) {
  const form = find(name);
  if (form) show(form, step);
}

// submitLabel writes what the last button will do.
export function submitLabel(name, words) {
  const label = find(name)?.querySelector("[data-wizard-submit-label]");
  if (label) label.textContent = words;
}

export function wizardError(name, message) {
  const form = find(name);
  if (form) sayError(form, message);
}

function show(form, step) {
  const all = panels(form);
  const index = Math.max(0, Math.min(step, all.length - 1));
  form.dataset.step = String(index);
  form.dataset.reached = String(Math.max(index, Number(form.dataset.reached || 0)));
  sayError(form, "");
  for (const [at, panel] of all.entries()) panel.hidden = at !== index;
  const free = form.dataset.free === "true";
  for (const [at, button] of steps(form).entries()) {
    const done = at < index || (free && at !== index);
    button.toggleAttribute("data-done", done);
    button.disabled = !free && at > Number(form.dataset.reached);
    if (at === index) {
      button.setAttribute("aria-current", "step");
      const lede = form.querySelector("[data-wizard-lede]");
      if (lede) lede.textContent = button.dataset.lede || "";
    } else {
      button.removeAttribute("aria-current");
    }
  }
  const last = index === all.length - 1;
  form.querySelector("[data-wizard-back]").hidden = index === 0;
  form.querySelector("[data-wizard-next]").hidden = last;
  form.querySelector("[data-wizard-submit]").hidden = !last;
  form.querySelector("[data-sheet-body]").scrollTop = 0;
  definitions.get(form.dataset.wizard)?.enter?.(index, form);
  // The field somebody is about to type into, on a machine with a keyboard. On a
  // phone focusing it throws the keyboard over the half of the step they have
  // not read yet, so there the step itself takes the focus.
  const field = matchMedia("(pointer: fine)").matches ? all[index].querySelector("[data-wizard-focus]") : null;
  (field || all[index]).focus({ preventScroll: true });
}

// --- errors, where the answer goes -----------------------------------------

export function fieldError(control, message) {
  if (!control) return;
  const box = control.closest("[data-field]")?.querySelector("[data-field-error]");
  if (message) control.setAttribute("aria-invalid", "true");
  else control.removeAttribute("aria-invalid");
  if (!box) return;
  box.textContent = message || "";
  box.hidden = !message;
  if (message) control.setAttribute("aria-describedby", box.id);
  else control.removeAttribute("aria-describedby");
}

function clearErrors(form) {
  sayError(form, "");
  for (const control of form.querySelectorAll("[aria-invalid]")) fieldError(control, "");
}

function sayError(form, message) {
  const box = form.querySelector("[data-wizard-error]");
  if (!box) return;
  box.textContent = message || "";
  box.hidden = !message;
}

// problems asks the browser first — required, pattern, type, min and max are
// already written on the fields — and the page second. The words are the
// field's own when it has some: "Please fill out this field" is true of every
// field there is.
function problems(form, index) {
  const panel = panels(form)[index];
  let first = null;
  for (const control of panel.querySelectorAll("input, select, textarea")) {
    if (control.disabled || control.closest("[hidden]:not([data-wizard-panel])") || !control.willValidate) continue;
    const wrong = control.validity.valid ? "" : control.dataset.invalid || control.validationMessage;
    fieldError(control, wrong);
    if (wrong) first ||= control;
  }
  if (first) return { control: first };
  const answer = definitions.get(form.dataset.wizard)?.check?.(index, form);
  if (!answer) return null;
  if (typeof answer === "string") return { message: answer };
  return answer;
}

function report(form, problem) {
  if (problem.control && problem.message) fieldError(problem.control, problem.message);
  if (problem.control) problem.control.focus();
  if (!problem.control || !problem.control.closest("[data-field]")) {
    sayError(form, problem.message || "Something on this step still needs an answer.");
  }
}

function next(form) {
  const index = current(form);
  sayError(form, "");
  const problem = problems(form, index);
  if (problem) return report(form, problem);
  show(form, index + 1);
}

function setBusy(form, busy) {
  const button = form.querySelector("[data-wizard-submit]");
  button.disabled = busy;
  if (busy) {
    form.dataset.busy = "true";
    button.setAttribute("aria-busy", "true");
  } else {
    delete form.dataset.busy;
    button.removeAttribute("aria-busy");
  }
}

async function submit(form) {
  if (form.dataset.busy) return;
  // Every step again: an answer that was right when it was given can be made
  // wrong by a later one, and an editor can arrive at the end without having
  // looked at any of them.
  for (const index of panels(form).keys()) {
    const problem = problems(form, index);
    if (!problem) continue;
    if (index !== current(form)) show(form, index);
    return report(form, problem);
  }
  setBusy(form, true);
  sayError(form, "");
  try {
    await definitions.get(form.dataset.wizard)?.submit?.(form);
  } catch (error) {
    sayError(form, error?.message || String(error));
  } finally {
    setBusy(form, false);
  }
}

document.addEventListener("click", (event) => {
  const form = event.target.closest?.("form[data-wizard]");
  if (!form) return;
  if (event.target.closest("[data-wizard-next]")) return next(form);
  if (event.target.closest("[data-wizard-back]")) return show(form, current(form) - 1);
  const step = event.target.closest("[data-wizard-goto]");
  if (!step || step.disabled) return;
  const index = Number(step.dataset.wizardGoto);
  // Forward past this step is still past this step's questions.
  if (index > current(form)) {
    const problem = problems(form, current(form));
    if (problem) return report(form, problem);
  }
  show(form, index);
});

// Enter in a field means "go on", and on the last step it means the act — which
// is what pressing the button that is on screen would do. Capture, and stopped
// here, so a page listening for submits never sees one a wizard is handling.
document.addEventListener("submit", (event) => {
  const form = event.target;
  if (!(form instanceof HTMLFormElement) || !("wizard" in form.dataset)) return;
  event.preventDefault();
  event.stopPropagation();
  if (current(form) < panels(form).length - 1) next(form);
  else submit(form);
}, true);

// With the submit button hidden the browser will not press it for a field's
// Enter in every engine, so the step before the last is handled by name.
document.addEventListener("keydown", (event) => {
  if (event.key !== "Enter" || event.isComposing || event.shiftKey || event.ctrlKey || event.metaKey) return;
  const form = event.target.closest?.("form[data-wizard]");
  if (!form || !event.target.matches("input:not([type=checkbox]):not([type=button])")) return;
  if (event.defaultPrevented) return;
  event.preventDefault();
  if (current(form) < panels(form).length - 1) next(form);
  else submit(form);
});

for (const kind of ["input", "change"]) {
  document.addEventListener(kind, (event) => {
    const form = event.target.closest?.("form[data-wizard]");
    if (!form) return;
    form.dataset.touched = "true";
    // Being told it is wrong while putting it right is what makes a form feel
    // like it is arguing. It is checked again on the next Continue.
    if (event.target.hasAttribute("aria-invalid")) fieldError(event.target, "");
    if (!form.dataset.busy) sayError(form, "");
  });
}

// --- one line for an answer -------------------------------------------------
//
// askText is window.prompt() with a title, a label, somewhere to say what the
// answer is for and somewhere to say what is wrong with it. It resolves to what
// was typed, trimmed, or null when somebody left without answering — the same two
// answers prompt() gave, so a caller reads the same.
let answered = null;

export function askText({ title, lede = "", label, hint = "", value = "", placeholder = "", confirm = "Save", missing = "" }) {
  const form = openWizard("ask");
  // No sheet on this page: fall back rather than silently doing nothing.
  if (!form) return Promise.resolve(window.prompt(title, value)?.trim() || null);
  const field = form.querySelector("[data-ask-value]");
  form.querySelector("[data-ask-title]").textContent = title;
  form.querySelector("[data-wizard-lede]").textContent = lede;
  form.querySelector("[data-ask-label]").textContent = label;
  form.querySelector("[data-ask-hint]").textContent = hint;
  field.placeholder = placeholder;
  field.dataset.invalid = missing || "This needs an answer.";
  field.value = value;
  field.select();
  submitLabel("ask", confirm);
  return new Promise((resolve) => {
    answered = resolve;
    // Resolving twice is resolving once, so a submit that has answered already is
    // not undone by the close that follows it.
    form.closest("dialog").addEventListener("close", () => resolve(null), { once: true });
  });
}

wizard("ask", {
  check(step, form) {
    const field = form.querySelector("[data-ask-value]");
    return field.value.trim() ? "" : { control: field, message: field.dataset.invalid };
  },
  submit(form) {
    answered?.(form.querySelector("[data-ask-value]").value.trim());
    closeWizard("ask");
  },
});
