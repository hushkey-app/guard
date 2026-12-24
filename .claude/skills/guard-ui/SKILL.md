---
name: guard-ui
description: Build or change Guard's dashboard UI — pages, layout, sidebar, shared components, icons, modals, drawers, wizards, Tailwind classes, shadcn-templ usage. Read this BEFORE editing anything under client/pages/ or client/ui/, adding a class to a .templ file, or building any overlay. Covers what belongs in the shell vs the layout vs a page (getting this wrong produces chrome that freezes on the first page loaded), how to build a modal with no JavaScript, why a CLOSED panel still costs full render work every tick unless you gate it, the icon registry, the aria-current rule, and the two build steps that silently do nothing if skipped.
---

# Guard UI

Go + templ + Tailwind v4 + shadcn-templ v2. No React, no bundler, no client
framework. `CLAUDE.md` covers the product; this covers the interface.

## Read first, in this order

1. `docs/shadcn-templ.md` — the offline digest of the **exact beta pinned here**.
   Do not guess React shadcn APIs and do not fetch the website. The Go API is
   different.
2. `howl_conventions` (MCP) section `"Routing conventions"` or
   `"Making a page interactive"` — the file-naming rules are not guessable,
   because Go rejects `_layout.templ` and `[id].templ`.

## Where a thing goes

This is the decision that goes wrong most, and it fails silently.

A client-side navigation swaps **`#outlet` and nothing else**. The document
shell is rendered once, by the server, on a cold load.

| put it in | when | file |
|---|---|---|
| **the page** | it is this route's content | `client/pages/<path>/index.client.templ` |
| **the layout** | it is chrome, and it depends on the route | `client/pages/layout.templ` |
| **the shell** | it must outlive a navigation and does NOT depend on the route | `client/pages/app.templ` |
| **shared** | two pages render it | `client/ui/ui.templ`, or `client/ui/components/` for a big one |

**Route-dependent markup in the shell freezes** on whichever page was loaded
first, and only a refresh corrects it. That is why the sidebar lives in
`layout.templ`. The shell keeps only the detail drawer, the tooltip, the
Ask sheet and the templates it draws with (`PanelBodies`, `SpanRow`, `DrillRow`,
`FindingTemplate`) — furniture that is deliberately outside the outlet because it must
survive a navigation.

The exceptions that legitimately stay in the shell are maintained by the client
runtime: `aria-current` on every same-origin link is re-applied after each
navigation, and `document` fires `howl:navigate` for anything else.

## Modifiers

- `index.client.templ` — server-rendered and browser-rendered. The default here.
- `*.raw.templ` — **its own document**: no shell, no layout, no sidebar. `/login`
  and `/status`. The client hands these to the browser rather than swapping them
  into the outlet, so a link to one is a full page load by design.
- `*.bare.templ` — keeps the shell, drops the layout chain.
- `id.dyn/` — a `{id}` path parameter. Read it with `router.Param(ctx, "id")`.

A raw route must never appear in the sidebar; `ui.NavGroups` drops them
automatically, so no list needs editing.

## Icons

One registry, not one templ per icon: `client/ui/icons.go`.

```templ
@ui.Icon("logs", "size-4")
```

Adding one is a row in `Icons`: the inner paths, plus only the attributes that
differ from the default (24×24, `stroke="currentColor"`, width 1.5, no fill). An
unknown name renders nothing — a missing icon should cost a missing icon.

Icons are `currentColor`, so they inherit the row's colour. Size them with the
class argument, never with a `width` attribute.

## The sidebar

`client/ui/nav.go` owns the order and the grouping; the route table owns the
labels, so renaming a page renames its row.

- `navOrder` — groups (`Watch`, `Signals`, `Infrastructure`). The heading is the
  divider, so the first group draws none: there is nothing above it to divide.
  Settings is the row at the foot, and its sections are a list inside the page.
- `navIcons` — pattern → icon name. No entry falls back to `dot`.
- A route in the table but not in `navOrder` joins the last group rather than
  vanishing. Dropping off the sidebar is the worse failure: the page still
  exists and is simply unreachable.

`ui.NavLink` marks the active row with `aria-current` and styles from it —
never with a class computed at render time. `router.Under`, not `==`, so `/logs`
stays lit on `/logs/42` — and the browser runtime keeps the same rule after a
navigation, so a link that must match exactly (the settings sections, which all
sit under `/settings`) carries `data-active="exact"`.

## The frame

A rail, a top bar, one pane that scrolls. All three are in `layout.templ`.

- **The bar names the page.** `client/ui/masthead.go` holds each route's title and
  one sentence (under sixty characters, starting with the verb). The page starts
  with its content: no heading, no lede, no eyebrow.
- **The bar holds the page's buttons.** `pageActions` in `layout.templ` picks them
  by route; `components/page_actions.templ` draws them, or the page's own file
  does (`DeployActions`, `AlertActions`). One filled button: what the page is for.
  Wrap a label in `@ActionLabel` and it folds to its icon on a phone — which is why
  every one of them has an icon.
- **The bar ends in the account**, when signing in is on: `profile` in
  `layout.templ`, a picture or initials (`ui.Avatar`) over a menu. It is there on
  every page, so a page's own buttons stop before it. What only an admin may do is
  left out for a member, not offered and refused: `viewer.IsAdmin()`.
- **A list is rows in one bordered box**, one line each, figures in fixed columns.
  One press on the row, the rest in its `⋯` menu (`rowMenu`, `menuItem`).

Type is Inter: 14px body, 13px for labels and help, 16px for a section heading,
22px for a sheet's title, 12px for metadata. Sentence case everywhere. The
colours are tokens in `client/styles/app.css`; amber (`wait-bg`, `wait-text`) means
"waiting on somebody" and nothing else.

## Overlays

There is one, `client/ui/components/sheet.templ`: a native `<dialog data-sheet>`
docked to the right. The focus trap, Escape, the inert page and the top layer are
the browser's.

Three things only wear its look, and are not examples to copy: the signal detail
drawer (in the shell, because it outlives a navigation), the panel builder (two
panes and a live preview), and the phone's navigation drawer.

| want | use | example |
|---|---|---|
| explanation, inline | `@ui.Note("title") { … }` — a `<details>` | the notes on `/cluster` |
| something to read or arrange | `Sheet` + `SheetBody` (+ `SheetFoot`) | `DeployTemplatesSheet` |
| something to answer | `Wizard` + one `WizardPanel` per step | `DeployWizard` |
| one question | `await askText({ title, label, … })` | naming a snapshot |
| yes or no | `await ask({ title, body, confirm })` in `cluster.js` | deleting a rule |
| what a row can do | `rowMenu` / `menuItem`, then `attachMenu(row, id)` | a template's row |

Open one with `@SheetOpen("name", …)` or `openSheet("name")`. Never `prompt()`,
never `confirm()`, never a checkbox with a sibling selector, never a form at the
foot of a page. `Wide` is for a table or an editor, `Full` for a column per
environment, `Keep` for something shown once (a token): only its own buttons
close it.

### Gate whatever fills a closed panel

This is the one that has already cost us. `guard.js` and `cluster.js` find their
work by asking whether the markup is present — `if (qs("[data-cluster-rows]"))`.
A closed sheet is `display:none`, and **`display:none` markup is still present**,
so it keeps answering yes.

Moving the machine list into a dialog meant `render()` rebuilt one large
row per machine every three seconds into a dialog nobody had opened. It read as
the whole page being slow, because it was.

```js
if (sheetOpen("machines")) { …rebuild the rows… }        // sheet.js

document.addEventListener("guard:sheet", (event) => {    // or it opens onto stale content
  if (event.detail.name === "machines") render();
});
```

Applies to anything conditionally hidden, not just modals: a tab that is not the
current tab, a shut `<details>`, an off-canvas drawer. All of them are present to
every `querySelector` in the app.

### Wizards

`wizard("deploy", { start, enter(step), check(step), submit })` once, at module
level; `openWizard("deploy", { step, free })` to show it. The markup and the module
share the name and nothing else.

- **Split by meaning, not by length.** Adding a machine is four fields and two
  steps, because the login is optional and the name is not. One question is one
  step, and then the step row hides itself.
- **End on a review when the act is worth being sure about.** It replaces the "are
  you sure": each line has a Change that goes back to its step.
- **Start where the first unanswered question is.** A press on a group's row
  already says where, so it opens on what — unless nothing there can be deployed
  to, and then the step with the reason on it is the answer. Editing passes
  `free: true`: every step is open, because nothing is unanswered.
- **`check` says what is wrong in words and names the control**, so the message is
  under the field and the focus is in it. `data-invalid` is that sentence for the
  plain cases (`required`, `pattern`, `min`).
- **The submit button says what it will do**: "Deploy 1.42.0 to 3 machines", not
  "Submit".

## Tailwind: the two things that silently do nothing

1. **`client/public/app.css` is a build artifact and is committed.** Tailwind
   only emits classes it can *find*. Use a class nothing used before and you
   must run `make css` — the one target that needs Node. Verify it landed:
   `grep -o '\.your-class' client/public/app.css`.
2. **A class assembled from a variable is never emitted at all.**
   `` `col-span-${n}` `` produces nothing. Use an inline style, or enumerate the
   variants literally.

A new file under `client/public/*.js` needs its own `@source` line in the `css`
target or nothing in it is scanned.

Load-bearing: `<html class="dark style-nova">`. `style-nova.css` nests every
`cn-*` rule under `.style-nova`, so dropping it unstyles every shadcn component
at once.

## JavaScript

`guard.js` binds by **delegation on `document`** (`event.target.closest("[data-…]")`),
which is why its controls keep working after the sidebar moved inside the
outlet and is re-rendered on every navigation. Keep it that way: a listener
bound to a specific element in the outlet dies on the next navigation.

Guard uses **static** shadcn components only. Interactive ones (select, dialog,
popover) need an upstream JS bundle the direct-import workflow does not serve;
filter controls are native elements wearing `cn-native-select` or the Input
component, because `guard.js` drives them through `.value`.

For state that must react in the shell, listen for `howl:navigate` on
`document` — nothing outside `#outlet` is re-rendered.

## Before you finish

```bash
make            # fsroutes -> templ generate -> build (in that order, always)
make css        # only if you used a class that did not exist before
go run github.com/mirairoad/howl-go/core/cmd/howl check
```

`howl check` reports the browser-side mistakes that fail silently: a `Mount`
that subscribes with no `Unmount`, a discarded `dom.On` release func, a
`@pkg.Component()` the package does not declare.

## House style

Comments explain **why**, not what: the reason a line exists, the bug it
prevents, the measurement behind a number. Match the density of the file you are
editing. When a claim is measurable, measure it and put the number in the text.
