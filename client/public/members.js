// The members page: who may sign in, and the presses that change it.
//
// Small on purpose. The list is guard's own SQLite rather than anybody's API,
// so there is no cache and no throttle here — it is fetched on a mount and
// after every change, and that is the whole of its state.
//
// Two rows are drawn without a menu, and both are load-bearing. The super admin
// is named in guard's settings and is not a row in the table, so removing them
// would look like it worked and change nothing; your own address is a row, and
// removing it is how somebody locks themselves out of their own dashboard. The
// server refuses both as well — this is the half of the rule that is visible,
// not the half that enforces it.
import { adminHeaders, ago, el, muted, qs, qsa, request } from "./core.js";
import { ensure, forget } from "./store.js";
import { ask } from "./cluster.js";
import { attachMenu, openSheet } from "./sheet.js";
import { closeWizard, wizard } from "./wizard.js";

// The last answer, for what a press needs to know that its row does not say.
let roster = { members: [], providers: [] };

const roleWord = { super_admin: "Super admin", admin: "Admin", member: "Member" };
const accountWord = { google: "Google", apple: "Apple" };

// Never signed in, and could have: the addresses named in guard's settings have
// no row to remember a date on, so for those a missing one says nothing.
const waiting = (member) => !member.last_seen && !member.fixed;

// The same letters model.Viewer.Initials draws in the top bar.
function initials(member) {
  const words = (member.name || member.email).trim().split(/\s+/);
  const letters = words.length > 1 ? [words[0], words.at(-1)] : [words[0]];
  return letters.map((word) => [...word][0] || "").join("").toUpperCase();
}

function note(member) {
  if (waiting(member)) return [member.name && member.email, `Invited ${ago(member.added_at)}${member.added_by ? ` by ${member.added_by}` : ""}`].filter(Boolean).join(", ");
  return [member.name && member.email, accountWord[member.provider] && `signs in with ${accountWord[member.provider]}`].filter(Boolean).join(", ");
}

function memberRow(template, member, index) {
  const row = template.content.firstElementChild.cloneNode(true);
  row.dataset.member = member.email;
  const you = member.email === roster.you?.email;
  const avatar = qs("[data-avatar]", row);
  qs("[data-avatar-initials]", avatar).textContent = initials(member);
  // Only an address a browser would fetch as a picture: this came from somebody
  // else's identity provider.
  if (member.picture?.startsWith("https://")) {
    const picture = el("img", "absolute inset-0 size-full object-cover");
    picture.alt = "";
    picture.referrerPolicy = "no-referrer";
    picture.src = member.picture;
    avatar.append(picture);
  }
  const name = qs("[data-member-name]", row);
  name.textContent = member.name || member.email;
  name.title = member.email;
  qs("[data-member-you]", row).hidden = !you;
  qs("[data-member-invited]", row).hidden = !waiting(member);
  qs("[data-member-note]", row).textContent = note(member);
  for (const role of qsa("[data-member-role]", row)) role.textContent = roleWord[member.role] || member.role;
  qs("[data-member-seen]", row).textContent = member.last_seen ? `Signed in ${ago(member.last_seen)}` : waiting(member) ? "Not signed in yet" : "";

  const menu = qs("[data-member-menu]", row);
  if (member.fixed || you) {
    menu.replaceChildren();
    return row;
  }
  attachMenu(row, `menu-member-${index}`);
  qs('[data-act="role"] [data-label]', menu).textContent = member.role === "admin" ? "Make member" : "Make admin";
  if (waiting(member)) qs('[data-act="remove"] [data-label]', menu).textContent = "Withdraw invitation";
  else qs('[data-act="invitation"]', menu).remove();
  return row;
}

export async function refreshMembers() {
  const host = qs("[data-member-rows]");
  const template = qs("[data-member-row-template]");
  if (!host || !template) return;
  try {
    // Through the store, like every other page: the list is small, but the
    // point is that walking back to it never shows an empty table.
    await ensure("members", () => request("/api/members", { headers: adminHeaders() }), (answer) => {
      roster = answer;
      qs("[data-members-disabled]")?.toggleAttribute("hidden", roster.enabled);
      qs("[data-members-headless]")?.toggleAttribute("hidden", !roster.enabled || roster.super_admin);
      // The server's order, with the invitations nobody has answered last.
      const members = [...roster.members].sort((a, b) => waiting(a) - waiting(b));
      host.replaceChildren(...(members.length
        ? members.map((member, index) => memberRow(template, member, index))
        : [el("li", `px-4 py-3 text-sm ${muted}`, "Nobody has been invited yet.")]));
    });
  } catch (failure) {
    host.replaceChildren(el("li", `px-4 py-3 text-sm ${muted}`, failure.status === 403
      ? "Only an admin can see who has been invited."
      : failure.message));
  }
}

function status(message) {
  const node = qs("[data-member-status]");
  if (node) node.textContent = message;
}

const find = (email) => roster.members.find((member) => member.email === email);

async function save(email, role) {
  const member = await request("/api/members", {
    method: "POST", headers: adminHeaders(), body: JSON.stringify({ email, role }),
  });
  forget("members");
  await refreshMembers();
  return member;
}

wizard("invite", {
  check(step, form) {
    const control = qs("[data-invite-email]", form);
    const email = control.value.trim().toLowerCase();
    // Said rather than saved: inviting somebody again would change their role to
    // whatever this form opened with, which is Member.
    const already = find(email);
    if (!already) return "";
    return { control, message: waiting(already)
      ? `${email} has been invited already. Their row has the link and their role.`
      : `${email} is here already. Their role is changed from their row.` };
  },
  async submit(form) {
    const email = qs("[data-invite-email]", form).value.trim();
    const member = await save(email, form.elements["invite-role"].value);
    closeWizard("invite");
    if (roster.enabled) showInvitation(member);
    else status(`${member.email} is invited, and will be let in once sign-in is switched on.`);
  },
});

const words = (list) => (list.length < 2 ? list.join("") : `${list.slice(0, -1).join(", ")} or ${list.at(-1)}`);

function showInvitation(member) {
  const dialog = openSheet("invitation");
  if (!dialog) return;
  const accounts = words((roster.providers || []).map((provider) => accountWord[provider.id]).filter(Boolean));
  const link = roster.login_url || `${location.origin}/login`;
  qs("[data-invitation-for]", dialog).textContent = `${member.email} is invited. They sign in with ${accounts || "their account"}, as that address.`;
  qs("[data-invitation-link]", dialog).textContent = link;
  qs("[data-invitation-copy] [data-label]", dialog).textContent = "Copy link";
  qs("[data-invitation-mail]", dialog).href = `mailto:${encodeURIComponent(member.email)}?subject=${encodeURIComponent("You are invited to Guard")}&body=${
    encodeURIComponent(`You can now sign in to Guard here:\n\n${link}\n\nUse ${accounts || "the account"} with this address, ${member.email}. Another one will be turned away.\n`)}`;
}

async function copyInvitation(button) {
  const label = qs("[data-label]", button);
  const link = qs("[data-invitation-link]");
  try {
    await navigator.clipboard.writeText(link.textContent);
    label.textContent = "Copied";
  } catch {
    // Refused, or a page served without TLS, where there is no clipboard at all.
    getSelection().selectAllChildren(link);
    label.textContent = "Selected, press Ctrl C";
  }
}

async function changeRole(member) {
  const admin = member.role !== "admin";
  const who = member.name || member.email;
  if (!await ask(admin ? {
    title: `Make ${who} an admin?`,
    body: "They will be able to change everything here: machines, deploys, secrets, settings, and who is invited.",
    confirm: "Make admin",
  } : {
    title: `Make ${who} a member?`,
    body: "They keep reading the dashboard and stop being able to change it, from their next click.",
    confirm: "Make member",
  })) return;
  try {
    await save(member.email, admin ? "admin" : "member");
    status(`${who} is ${admin ? "an admin" : "a member"} now.`);
  } catch (failure) {
    status(failure.message);
  }
}

async function removeMember(member) {
  const pending = waiting(member);
  if (!await ask(pending ? {
    title: "Withdraw the invitation?",
    body: `${member.email} will be turned away at the login page. The link they were sent holds no secret and stops being worth anything.`,
    confirm: "Withdraw it",
  } : {
    title: `Remove ${member.name || member.email}?`,
    body: "They stop being able to sign in, and every dashboard they have open stops working on its next request.",
    confirm: "Remove",
  })) return;
  try {
    const removed = await request(`/api/members/${encodeURIComponent(member.email)}`, { method: "DELETE", headers: adminHeaders() });
    forget("members");
    await refreshMembers();
    status(pending ? `${member.email} is no longer invited.`
      : `${member.email} is removed${removed.sessions > 0 ? `, and signed out of ${removed.sessions} browser${removed.sessions === 1 ? "" : "s"}` : ""}.`);
  } catch (failure) {
    status(failure.message);
  }
}

document.addEventListener("click", (event) => {
  const copy = event.target.closest?.("[data-invitation-copy]");
  if (copy) return void copyInvitation(copy);
  const button = event.target.closest?.("[data-member] [data-act]");
  const member = button && find(button.closest("[data-member]").dataset.member);
  if (!member) return;
  if (button.dataset.act === "invitation") showInvitation(member);
  if (button.dataset.act === "role") changeRole(member);
  if (button.dataset.act === "remove") removeMember(member);
});
