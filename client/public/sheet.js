// The sheets: the one overlay guard has. client/ui/components/sheet.templ draws
// them and explains why there is only one; this file opens and closes them.
//
// Everything is bound on document, by delegation. The dialogs live in the outlet
// and are replaced by every navigation, so a listener on one of them is a
// listener on an element that is gone.

export const sheet = (name) => document.querySelector(`dialog[data-sheet="${name}"]`);

export function sheetOpen(name) {
  return Boolean(sheet(name)?.open);
}

// openSheet closes any other sheet first. Two docked sheets are one on top of the
// other, and the one underneath is a form nobody can see and Escape goes back to.
// The confirmation is the exception, because being on top of the thing it asks
// about is the point of it.
export function openSheet(name) {
  const target = sheet(name);
  if (!target) return null;
  if (!("confirm" in target.dataset)) {
    for (const other of document.querySelectorAll("dialog[data-sheet][open]")) {
      if (other !== target) other.close();
    }
  }
  if (!target.open) {
    target.showModal();
    // For what fills a sheet only while it is on screen — see the note on closed
    // panels in the guard-ui skill.
    target.dispatchEvent(new CustomEvent("guard:sheet", { bubbles: true, detail: { name } }));
  }
  return target;
}

export function closeSheet(name) {
  const target = sheet(name);
  if (target?.open) target.close();
}

document.addEventListener("click", (event) => {
  const opener = event.target.closest?.("[data-sheet-open]");
  if (opener) {
    openSheet(opener.dataset.sheetOpen);
    return;
  }
  if (event.target.closest?.("[data-sheet-close]")) {
    event.target.closest("dialog")?.close();
  }
});

// A press beside the sheet closes it. The backdrop belongs to the dialog, so a
// click on it arrives with the dialog itself as the target — but so does one on
// the dialog's own padding, and so does a drag that selected text in a field and
// let go outside. Hence the box check, and hence pointerdown: where the press
// began is what somebody meant.
document.addEventListener("pointerdown", (event) => {
  const dialog = event.target;
  if (!(dialog instanceof HTMLDialogElement) || !("sheet" in dialog.dataset) || !dialog.open) return;
  const box = dialog.getBoundingClientRect();
  const outside = event.clientX < box.left || event.clientX > box.right || event.clientY < box.top || event.clientY > box.bottom;
  // A wizard half filled in is work. Beside it is not the way out of one; its
  // Cancel, its cross and Escape are.
  if (outside && !("keep" in dialog.dataset) && !dialog.querySelector("form[data-wizard][data-touched]")) dialog.close();
});

// Escape, for the one sheet whose contents cannot be asked for again. `cancel`
// does not bubble, so this listens on the way down.
document.addEventListener("cancel", (event) => {
  if (event.target instanceof HTMLDialogElement && "keep" in event.target.dataset) event.preventDefault();
}, true);

// --- the menu behind a row's three dots -----------------------------------
//
// popovertarget opens it, light dismiss and Escape close it: that is the
// platform's. What it cannot do yet, everywhere guard runs, is sit beside the
// button that opened it, so that is what is here.
document.addEventListener("toggle", (event) => {
  const menu = event.target;
  if (!(menu instanceof HTMLElement) || !("menu" in menu.dataset) || event.newState !== "open") return;
  const button = document.querySelector(`[popovertarget="${CSS.escape(menu.id)}"]`);
  if (!button) return;
  const from = button.getBoundingClientRect();
  const box = menu.getBoundingClientRect();
  const gap = 4;
  const below = from.bottom + gap + box.height <= window.innerHeight - 8;
  menu.style.top = `${Math.max(8, below ? from.bottom + gap : from.top - gap - box.height)}px`;
  menu.style.left = `${Math.max(8, Math.min(from.right - box.width, window.innerWidth - box.width - 8))}px`;
}, true);

// attachMenu names a cloned row's menu to its button. The popover needs an id for
// that, and one written in the template would be the same id on every row.
export function attachMenu(row, id) {
  row.querySelector("[data-menu]").id = id;
  row.querySelector("[data-menu-open]").setAttribute("popovertarget", id);
}

// Choosing something is done with the menu.
document.addEventListener("click", (event) => {
  const menu = event.target.closest?.("[data-menu]");
  if (menu && event.target.closest("button, a")) menu.hidePopover();
});
