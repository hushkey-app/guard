# client/public — the dashboard's JavaScript

**Scoped gate:** `make css && make test`
(`make test` runs `store_test.mjs`, `changes_test.mjs`, `editor_test.mjs`,
`compose_test.mjs`, `rollback_test.mjs`, `answer_test.mjs`, `charts_test.mjs` and
`modules_test.mjs`.)

**Two build steps here silently do nothing when skipped.**

1. **A new `*.js` file needs its own `@source` line in the Makefile's `css`
   target.** Tailwind only emits classes it finds in the `@source` globs, so
   without that line every class the module names is simply absent from
   `client/public/app.css`.
2. **`make css` must run before `make`**, not after — the binary embeds
   `client/public`, so a stylesheet rebuilt after the Go build is one the
   server does not serve. It needs Node and network; it is the only target that
   does.

A class assembled from a variable (`` `col-span-${n}` ``) is **never** emitted.
Those go in inline styles.

`store.js` is the data path and lives outside the outlet, so it is evaluated
once per session. Every page goes through `ensure`/`set`/`subscribe`; a page
that fetches on its own is the one still saying "Loading…" on the way back.
A background refresh that changes nothing must redraw nothing, or it eats a
half-typed threshold and the scroll position.

**A form is a wizard**: `wizard("name", { start, enter, check, submit })` once at
module level, `openWizard("name")` to show it. `check` answers with what is wrong
and which control it is about; `submit` throws to say why it failed. One question
is `askText`, one yes-or-no is `ask` in `cluster.js`. Never `prompt()` or
`confirm()`. Bind by delegation on `document`: every dialog is in the outlet and is
replaced by the next navigation.

A list whose key depends on a choice (`secrets.values.${env}`) passes its place to
`ensure` as the fourth argument, and rows that belong to the last choice go before
the new ones arrive: their Save writes to whatever is open now.

After a save, `forget(key)` before reading again: it also drops an answer that was
already on its way, which would otherwise draw the row as it was.

Panels are cloned from `<template>` elements in `client/ui/components`, so the
chrome stays real shadcn markup and every class stays where Tailwind looks.

A button with `data-ask` and a `data-question` opens Ask on that question, with
`data-event` or `data-trace` for the row it is about. It is on the page only when
an OpenAI key is stored (`data-ask-ready` on `<html>`), so nothing has to check.
What a model wrote never goes through `innerHTML`: `answer.js` makes the nodes.

Files under `internal/ingest/` (the tracker) are **not** dashboard JavaScript
and get no `@source` line.
