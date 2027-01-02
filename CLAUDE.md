# Guard

An OTLP/HTTP telemetry receiver with a server-rendered dashboard. Logs, traces and metrics
land over OTLP, get stored in SQLite, and are explored from a howl-go UI.

```
main.go                       wiring: store, howl-go app, ingest routes
internal/ingest/otlp.go       OTLP/HTTP + the JSON API the dashboard reads
internal/ingest/analytics.go  the beacon door: guard's own JSON, not OTLP
internal/ingest/track.js      the two kilobytes somebody else's page runs
internal/telemetry/model.go   storage, retention, snapshots
internal/telemetry/cluster.go the machines watched from outside, and their commands
internal/telemetry/views.go   saved views: the query compiler and its CRUD
internal/telemetry/findings.go what is worth a look: this window against the one before it, no model asked
internal/telemetry/recipes.go  the panels New panel offers, filled in from what has arrived
internal/assistant/           Ask and /v1/mcp: one set of tools, OpenAI's half, the agents' half
internal/telemetry/analytics.go what a browser did: the rollup that outlives the raw feed
internal/telemetry/backup.go  the configuration as one file: what travels, what never does
internal/telemetry/deploy.go   the groups, the versioned templates, the runs, what is running
internal/telemetry/provider.go the stored cloud accounts and their sealed keys
internal/cloud/               the provider vocabulary: neutral types, the halves a provider may implement
internal/vultr/               one Vultr account: registries, compute, private networks, object storage
internal/fleet/               one reading of every cloud account's machines, for every page that shows them
internal/changes/             a counter per area, so an open page knows what to read again
internal/cloudflare/          one Cloudflare account: R2 buckets
internal/s3/                  the object half: SigV4, list a prefix, sign a download
internal/cluster/prober.go    the health polling — outbound HTTP
internal/cluster/stats.go     the host sampling — one fixed read-only command over SSH
internal/cluster/scheduler.go the stored commands that carry a schedule
internal/cluster/watchdog.go  "no successful run in too long" — its own loop, its own delivery
internal/cluster/monitors.go  the rules over what the cluster page measures
internal/retention/           keeping a container registry under its plan: what may go, and removing it
internal/deploy/              a versioned image onto the machines, one at a time, health-gated
internal/envfile/             a machine's environment, put on the machine
internal/notify/              one POST of JSON to a named destination — every watcher's way out
internal/viewalerts/          the saved views that carry a rule, run on a timer
internal/remote/ssh.go        running one stored command on one machine
internal/secrets/secrets.go   AES-GCM at rest, for the SSH passwords and the stored secrets
internal/telemetry/vault.go   the secrets: environments, values, the keys that read them
internal/vault/               the second binary's half: read the file, answer a key
internal/secretsapi/          the writing half, on guard's port: a key that may push and remove
cmd/vault/                    guard-vault — secrets served while guard is down
cmd/vault/mcp.go              the same secrets as tools an agent calls, over stdio
internal/hostinfo/            what the box guard runs on is: /proc, one statfs, nothing stored
internal/vaultproxy/          /v1/secrets on guard's port, forwarded to the vault
internal/config/config.go     every GUARD_* variable: the catalogue, stored, applied at startup
internal/auth/               sign in with Google or Apple, and who is allowed in
server/jobs/                  background jobs, one *.job.go each, on howl's queue
client/pages/                 the dashboard — howl-go filesystem routes
client/ui/ui.templ            shared page furniture (nav, stats, filter bar, pagination)
client/ui/masthead.go         each page's name and its one sentence, for the top bar
client/ui/components/         panel chrome, panel bodies, the view builder, the settings frame
client/ui/components/sheet.templ the one overlay: the sheet, the wizard, the question, the row menu
client/ui/components/page_actions.templ the top bar's buttons, per route
client/public/core.js         helpers shared by the client modules
client/public/sheet.js        opens and closes the sheets, and the row menus
client/public/wizard.js       a form that asks one thing at a time; askText for one question
client/public/charts.js       the panel renderers, hand-drawn SVG
client/public/views.js        the views page: panels, the New panel gallery, the builder and its live preview
client/public/ask.js          the Ask sheet: the conversation, the drafts and saving them
client/public/answer.js       what the model wrote, as nodes: text, and links to this guard only
client/public/findings.js     Worth a look: the overview's widget and the strip on the signal pages
client/public/assistant.js    Settings → Assistant: the OpenAI key, the limit, the agents' keys
client/public/guard.js        tables, filters, detail panel, the live tick
client/public/analytics.js    the analytics page: the strip, the grid, the fold, the two editors
client/public/registries.js   the registries drill
client/public/retention.js    a registry's clean-up: the wizard, the review, how it is going
client/public/changes.js      which counters moved, and when it is safe to redraw
client/public/networks.js     the Networks sheet: every machine at the provider, by private network
client/public/volumes.js      a machine's block storage: what is on it, the attach sheet, the detach
client/public/cloud.js        the cloud accounts, the machine link, the provider strip
client/public/storage.js      the object storage page
client/public/secrets.js      the secrets page: environments, pairs, keys, .env import
client/public/config.js       both settings forms: the catalogue, filtered per page
client/public/backup.js       the backup page: the sections, the download, the restore
client/public/deploys.js      the deploys page: what is running, the three wizards, the runs
client/public/rollback.js     which rows of the deploy history are a way back, held to its cases
client/public/compose.js      what the template wizard reads in a compose file, held to the Go's cases
client/public/editor.js       the compose box: YAML highlighting behind a textarea, ⌘/ comments
client/styles/app.css         stylesheet source — compiles to client/public/app.css
design/deploys-wizard.figcraft the screens /deploys was drawn from (opens in FigCraft)
```

## The framework

Guard is built on **howl-go**. Its conventions are not guessable — Go's toolchain rejects
`_layout.templ` and `[id].templ`, so the routing, page and shell rules look different from
any JS framework.

**Read `llms.txt` from the howl-go module before touching anything under `client/pages/`.**
It is in the module cache, at the version `go.mod` pins —
`$(go list -m -f '{{.Dir}}' github.com/mirairoad/howl-go)/llms.txt` — and served at
`/llms.txt` by the howl-go docs site.

`.mcp.json` in this repo wires up the framework's MCP server: `howl_conventions`,
`howl_check`, `howl_routes`, `howl_endpoints`, `howl_scaffold`. Call `howl_check` after
editing; run it from the shell with
`go run github.com/mirairoad/howl-go/core/cmd/howl check`.

The short version:

- `client/pages/**/index.templ` → routes; `*.client.templ` also renders through
  `client/public/views.wasm`; `app.templ` is the document shell; `layout.templ`
  wraps its directory. All reserved names.
- `fsroutes_gen.go`, `*_templ.go`, `views.wasm`, and `wasm_exec.js` are
  **generated** — `make` runs routes, templ, WASM, then the server build.
- Pages import `core/router` (never `core/app`), take no arguments, and read everything
  from `ctx`.
- Middleware is plain `func(http.Handler) http.Handler`.
- The JSON API lives in `server/apis/`, one file per endpoint, generated into
  `apis_gen.go` and a typed client at `client/api/`. OTLP stays raw in `internal/ingest`.
- Background jobs live in `server/jobs/`, one `*.job.go` each, generated into
  `jobs_gen.go` (`make jobs`). Read `server/jobs/CLAUDE.md` before adding one.

## The UI

The dashboard is **shadcn-templ v2** (`github.com/axadrn/shadcn-templ/v2`), imported
directly as Go packages. Read `docs/shadcn-templ.md` before changing it — it is the
offline digest of the exact beta pinned here; do not guess React shadcn APIs or fetch
the website first.

Two things are load-bearing and easy to break:

- **`<html class="dark style-nova">`.** `style-nova.css` nests every `cn-*` rule under
  `.style-nova`, so dropping that class silently unstyles every component.
- **`client/public/app.css` is a build artifact but is committed.** Tailwind only emits
  the classes it finds in the `@source` globs (pages, `client/ui`, and each JavaScript
  file by name — see the `css` target). Use a class nothing used before and you must run
  `make css`, which is the one target that needs Node. **A new file under
  `client/public/*.js` needs its own `@source` line**, and a class assembled from a
  variable (`` `col-span-${n}` ``) is never emitted at all — those go in inline styles.

Interactive shadcn components (select, dialog, popover) need the upstream JS bundle,
which the direct-import workflow does not serve. Guard uses static components only;
filter controls are native elements wearing `cn-native-select` / the Input component,
because `guard.js` drives them through `.value`.

The look is Factory's, and four rules carry it. Read `.claude/skills/guard-ui/SKILL.md`
before adding a page or an overlay.

- **The frame is a rail, a top bar and one pane that scrolls.** The bar says the page's
  name and one sentence (`client/ui/masthead.go`) and holds its buttons (`pageActions` in
  `layout.templ`), so a page starts with its content rather than with a heading. One
  filled button per bar: the thing the page is for.
- **There is one overlay to reach for**, a native `<dialog data-sheet>` docked to the
  right (`components.Sheet`). Not a checkbox, not a `prompt()`, not a form at the foot of
  a page. The signal detail drawer and the panel builder are older and only wear its look.
- **A form with more than one question is a wizard** (`components.Wizard`), split by
  meaning, with a last step that says what is about to happen where the act is worth
  being sure about. Editing opens every step at once, because nothing is unanswered.
- **Type is Inter at 14px, 16px for headings, 22px for a sheet's title**, weights 400 to
  700, sentence case. No uppercase eyebrow, no em-spaced label. Amber means *waiting on
  you* and nothing else.

## Views

A view is a stored query — filters, a grouping, an aggregation, a window — and running one
produces a `model.Frame`, which is a *result layout* rather than a chart. Panels declare
which layout they read (`model.Panels`), the compiler promises one (`model.ShapeOf`), and
the pair is checked in `ViewQuery.ValidateFor`. That seam is the whole design: adding a
panel that reads an existing shape is a renderer in `charts.js` and an entry in
`model.Panels` — no SQL, no endpoint, no migration.

- `internal/telemetry/views.go` compiles a query per shape. **Nothing there interpolates
  caller text into SQL** — a field is looked up in `model.Columns` or bound as a JSON path,
  and values are always parameters. Keep it that way; it is the only reason a dashboard
  user may compose queries at all.
- Grouping by an attribute is a `json_extract` over every candidate row. Six attributes
  (`http.route`, method, status, `client.address`, `db.system`, and `rum.session_id` — the
  browser session the tracker mints, which is what makes a path on `/analytics` walkable
  into `/traces`) have generated columns and indexes, and both OpenTelemetry spellings of
  each resolve to the same column on purpose. Adding a seventh means an entry in
  `indexedAttributes` and nothing else.
- Percentiles are exact nearest-rank, computed with window functions, because SQLite has
  no percentile function and a silently interpolated p95 is a number people act on.
- **A duration is drawn as a duration.** `model.AlertUnit` marks a query measuring
  `duration_ms`, the frame carries `unit: "ms"`, and `withUnit` in `core.js` turns
  that into `9.4s` / `2m 30s` everywhere — axis, tooltip, stat, gauge. "15,000 ms"
  is a number somebody converts in their head before it means anything.
- The panels are cloned from `<template>` elements declared in `client/ui/components`, so
  panel chrome stays real shadcn markup and every class stays where Tailwind looks. The
  package doc explains why. They are in the document shell, because Ask draws them on every
  page.
- **New panel starts from a chart, not from a form.** `Store.Recipes` offers panels already
  filled in from what has arrived, and pressing one opens the builder on it. The builder's
  words are for somebody who has never seen a span: *Requests* is stored as `traces` with
  `kind eq SERVER`, because counting `traces` counts a request once for every step in it.

## Asking

`internal/assistant`: **Ask** on every page, on an OpenAI key an admin stores, and `/v1/mcp`
for somebody's own agent with a key guard makes. One list of tools behind both. Read
`docs/assistant.md` before changing any of it.

- **A tool reads telemetry, or saves a panel or a rule, and nothing else.** No tool reaches a
  machine, a deploy, a secret or a setting, and there never can be one: log lines are written
  by strangers, and a prompt is not a permission.
- **The dashboard's half saves nothing.** It drafts, guard runs the draft on the real
  telemetry, and a person presses the button. It is not given the tools that save. An agent's
  key may be, decided when the key is made and never changed.
- **`scrub.go` runs over the finished text of every tool's answer**, once, in `Session.Call`.
  It knows shapes and not meanings, and the settings page says so.
- **The monthly limit is checked before every call to OpenAI**, not before every question.
- **What the model wrote is text.** `answer.js` makes the nodes, and a link that is not to a
  page of this guard is only its words.
- **Worth a look asks no model.** `Store.Findings` compares a window with the one before it,
  and the longer an answer took, the longer it is reused.
- No `GUARD_*` variable: the key, the limit and the agents' keys are rows, in the backup.

## The cluster

A machine is declared rather than discovered, so guard can say "VPS-1 has been
down for six minutes" about a box that stopped talking to anyone. Two pages
share one renderer (`client/public/cluster.js`). Both now live on `/cluster`:
the ops surface, laid out by private network and then by typed group — a **list**, one line per machine, with the stored
commands a click away — and, behind **Manage** and **Add machine**, the sheet that
edits and locks and the wizard that declares. `/settings/cluster` is a permanent redirect here; settings is
configuration only. The head is what a machine is *found* by —
status, name, tags, then public address, private address, firewall group, CPU,
memory and disk in fixed columns — and the fold
is what it is *acted on* by. Shut is the default; open is what is remembered.
A tag is a label
plus one of ten named colours (`model.TagColours`, mapped to pixels once in
`cluster.js`), stored as JSON on the node and written on every save — so any
caller that updates a machine has to send them back or lose them. It carries an
**address** (where the service answers), a **health path** that hangs off it,
and optionally an **SSH login** plus the commands somebody keeps for it — read
`docs/cluster.md` before changing any of it.

The three rules that are load-bearing:

- **The health path hangs off the address, never off the SSH host.** The
  address is a service (`http://localhost:8000`, later a domain); the SSH host
  is a machine. Guard dials the address from the server, so it may be one only
  the server can resolve — the row links it only when a browser could follow it.
- **A login is proved before it is stored.** Give SSH credentials and the add
  fails unless guard can connect; give none and the machine is watched anyway.
- **The password never comes back.** It is sealed with AES-GCM
  (`internal/secrets`, key from `GUARD_SECRET_KEY` or a 0600 file beside the
  database), the API answers `has_password`, and the dashboard draws dots.
  Changing it means typing the new one in full.
- **What a machine says about itself** comes from `internal/cluster/stats.go`:
  once a minute per machine, one **fixed read-only command** in guard's source
  (`/proc`, `df`, `docker ps`) over the same SSH login, parsed into CPU, memory,
  disk, load, uptime and containers. Never a stored action, which is why it is
  allowed on a locked machine. The health path answers for the service — often a
  container — and a provider API answers for the power switch; neither knows the
  disk is full. Memory is total minus *available*; CPU is a rate, so the first
  sample has none and says so rather than showing 0%. A login just saved or a
  machine just resumed is sampled at once and again three seconds later
  (`Collector.Wake(ids…)`), because somebody is looking at the row.
- **One machine has its own page**, `/cluster/{id}`
  (`client/pages/cluster/id.dyn/`, `GET /api/cluster/{id}`): the same card the
  list draws, always open, plus the two things a list has no room for — a command
  line and a terminal pane. **`POST /api/cluster/exec` is the one endpoint that
  takes a command rather than an action id** — a deliberate exception, because the
  lines people actually run start as lines they type once. It is admin, **refused
  on a locked machine** (whose stored commands still run), and logged into the same
  `cluster_runs` history, which now carries the command for rows no action backs.
  The pane keeps the last output, the exit code and the duration; it selects and
  copies like a terminal, and **History** shows the last runs in the same place.
- **A machine has an environment, and two presses.** A box of `KEY=value` lines
  per machine (`cluster_env`, sealed like the SSH passwords): **Save** stores it in
  guard and touches nothing, **Inject** writes it to the box. Fixed paths, no files
  to declare — `/etc/environment` and a systemd drop-in, then `daemon-reexec`, so
  everything on the machine that takes an environment takes the same one; services
  already running keep theirs until restarted, and guard says so. The inject
  request carries a node id and nothing else — variables from the database, paths
  from `internal/envfile`, login off the machine — so no call can write chosen
  content to a chosen place. Values go over as base64, each file is replaced
  atomically with the old one kept as `.guard-bak`, and the lock refuses the
  inject rather than the save. Read `docs/cluster.md` before changing any of it.
- **`POST /api/cluster/run` takes an action id, never a command**, and reads the
  machine off the action. (The command line on `/cluster/{id}` is the one
  exception, through its own endpoint — see above.) Everything that runs was stored first, and every run
  is logged. A machine can also be **locked**: one way, confirmed by typing its
  name, after which the login is frozen and the command list is closed — no
  adding, editing or removing, from the page or the API. The only way past it is
  deleting the machine. Enforced in the store, not in a handler.
- **A command can carry a schedule**, and then guard runs it —
  `internal/cluster/scheduler.go`, a fourth loop the same shape as the prober
  and the collector. Five cron fields in UTC or `@every 6h`, one column on
  `cluster_actions`, no job table: what runs on a timer is the command that was
  already there, through the same login and the same audit line. A run that is
  still going is **skipped** rather than started twice, and the skip is a row.
  A scheduled run gets half an hour (`GUARD_SCHEDULE_TIMEOUT`) against the two
  minutes a pressed one gets, because the jobs people schedule are dumps.
- **The staleness watch is a separate loop** (`internal/cluster/watchdog.go`),
  and that is the point of it: a check that ran inside the dump would never
  fire on the day the dump did not. It reads `last_ok_ns` from the database —
  the last *success*, not the last run — so it still speaks when the scheduler
  is wedged, and it delivers through its own HTTP client
  (a named destination, never the SSH runner) rather than the machinery it is
  reporting on. Every
  run lands in `cluster_runs`, fifty per command, read from **History** on the
  card. Read `docs/cluster.md` before changing any of it.

## Alerts

Everything guard tells the outside world leaves through `internal/notify`: one
POST of JSON to a **named destination** (`webhooks` table, token sealed like an
SSH password). There is no environment variable for one, on purpose: a second,
invisible destination no page could show would be a second answer to "where do
alerts go". A rule naming none is logged and nothing else.
Guard speaks no messaging app's API on purpose — read `docs/alerts.md` before
changing any of it.

- **A rule watches what the cluster page already shows** — health, latency,
  uptime share, and the machine's own CPU, memory, disk, host uptime and stopped
  containers (`model.MonitorMetrics`, read by `Node.Measure`). Adding a metric is
  a line in that list and a case in that switch; a rule can never invent a number
  the card does not have.
- **A condition has to hold, and recovery is its own event.** `for_seconds` is
  stored, so the hold survives a restart, and a rule that fired sends
  `state: resolved` when it stops so a receiver can close its incident.
- **Unmeasurable is silent, never zero.** No SSH login means no CPU reading, and
  a rule reading that as 0% is a rule that never fires. A paused machine is not
  down.
- **A rule with no machine covers every machine**, including ones added later.
- **A saved view can carry one too** (`internal/viewalerts`, the Alert section
  in the builder drawer): it reads the latest value the panel draws — worst
  series wins — and only the three shapes that have a single reading are
  offered. An empty window is silence, not a zero.
- **Editing a rule keeps "firing" and drops "already told them"**, so the next
  pass re-fires or resolves. Forgetting both would close an incident silently at
  the far end.
- **A refused delivery is not a delivery**: the alerted flag stays unset and the
  next pass retries, so a 401 cannot swallow an outage.

## The dashboard's data path

`client/public/store.js` is the store, and it lives **outside the outlet**: the
pages come and go through howl's client-side navigation, and this module is
evaluated once and stays. So the data belongs to the session rather than to a
page — navigating back is instant because the value is already in memory, and
two pages reading the machine list read the same list.

- `ensure(key, load, render)` draws what is known, then confirms it. `render`
  is told which of the two it is drawing, so a page can say "from your last
  visit" rather than quietly showing minute-old numbers.
- **A key that changes with what somebody chose needs a place**: `ensure(key, load,
  render, "secrets.values")`. What is on screen is remembered by place, so going
  back to an environment or a window draws it again, and a late answer for the one
  that was left is not drawn. A page that empties the place itself says
  `cleared(place)`.
- `set(key, value)` publishes, so a save that answers with the new row corrects
  every page holding it without a round trip. `subscribe` is the read side.
- Mirrored to `sessionStorage` for **cold** loads only — a reload or a new tab,
  where the module is evaluated fresh. It dies with the tab: a fleet that
  outlived its session would be a page confidently drawing yesterday.
- Nothing decides anything from it. Every read is followed by a revalidation,
  and a chart's numbers are never drawn from it — the views page caches panel
  *chrome* (titles, widths, order), never a frame.
- **A background refresh that changes nothing redraws nothing.** The store
  compares answers structurally and remembers what is on screen, so a repeat
  pass keeps the DOM — and a half-typed threshold, a text selection, a scroll
  position — intact. `guardPageUnmount` calls `screenCleared()`, because the
  outlet has just thrown the DOM away and the next page starts empty.
- **A page shows what changed without a reload.** Every write counts up its area
  (`internal/changes`, a middleware, so no handler can forget), and the tick asks
  for the numbers and reads again only what moved. Under somebody typing, or with
  a menu open, it is held until they have finished (`changes.js`). A new list goes
  in `refreshPage` with the areas it depends on, or it is the page that is stale.
  A save whose answer is the new row is drawn from that answer, not from a re-read.
- Every page goes through it: cluster, views, storage, registries, cloud
  accounts, members, alerts. A page that fetched on its own would be the one
  that still says "Loading…" on the way back. A restored backup calls
  `forgetAll()`, because every key in it describes an instance that is gone.
  `client/public/store_test.mjs` asserts the rules; `make test` runs it.

## Secrets

Guard stores what your applications boot with — key and value, per environment,
sealed with the same keeper the SSH passwords use — and a **second binary**
serves it. `internal/vault` + `cmd/vault` build `guard-vault`: no pages, no
ingest, no cluster loops, no import of any of them. Read `docs/secrets.md`
before changing any of it.

- **Two levels: a workspace is an application, its environments are its own.**
  pack, hushkey, auth — each with local, develop, staging and production,
  seeded when it is made. Flat naming (`hushkey-production`) is a convention
  doing a schema's job, and the first person to type it differently breaks it.
  A key scopes to one environment, which implies its workspace, and the token
  carries both names so a leaked one is actionable.
- **Guard writes, the vault reads.** They share a database file and a key file
  and nothing else, and they are deployed and restarted separately — an
  application asking for its database password at boot must not be waiting on
  the dashboard's release. That is a property of the build rather than a hope:
  the vault's store has no method that changes a secret, so no handler above it
  can grow one.
- **The value comes back, and that is the one rule here that differs.** An SSH
  password is a credential guard uses on somebody's behalf and is never read
  out; a secret is a value an application is going to be handed, and a store you
  can only write to just means the real copy lives in a file on a laptop. The
  page masks values until asked, because the person changing one should not have
  to expose forty.
- **A key may also write, and then it writes on guard's port**
  (`internal/secretsapi`, `GUARD_SECRETS_API=1`): `PUT` and `DELETE` one key,
  `POST` a whole set with `prune` for a deployment's cleanup. It is here rather
  than in the vault precisely because the vault's store has no method that could
  — deleting that would delete the reason the vault is a second binary — so
  pushing needs guard up and reading still does not, which is the half that runs
  at boot. The batch is `Store.ImportSecrets`, the same call the dashboard's
  import dialog makes, so `dry_run` cannot describe something other than what
  happens; pruning against an empty body is refused, because that is a bug in a
  script far more often than it is somebody meaning "empty production".
- **Write is a column, decided at minting, and never promoted.** `can_write` on
  `secret_keys`, off for every key that already existed, and there is no
  endpoint that turns it on later — a token already pasted into three
  deployments quietly gaining the ability to empty an environment is not worth
  making possible. The wizard asks it as a step of its own, never a checkbox. The
  prefix stays `gsk_` for both, so a secret scanner still has one string to look
  for, and the list draws a `write` badge because "which of these could have
  rewritten production" is a question a prefix cannot answer. A read key
  reaching a write route is `403` **in words**, not a 404: the caller holds this
  key and already knows what it names.
- **`guard-vault mcp` is the same secrets as tools an agent can call.** A
  subcommand on the binary a developer already has, sharing nothing else with
  the server half — it opens a socket and presents a bearer token like any
  application. Everything it can do is what the token can do: no tool takes a
  workspace or an environment and a test scans every schema to keep it that way,
  so an agent handed a develop key cannot be talked into production by any
  prompt. Listing withholds the values unless asked, because forty live
  credentials in a transcript should cost an extra word.
- **The workspace and the environment come from the key, never from the
  request.** No `?env=`, no `?workspace=`, and there never can be: a leaked
  staging token cannot be pointed at production, and no application's key can
  read another's. One key, one environment — which is what makes revoking one
  mean something.
- **A token is opaque, not signed.** 32 random bytes, stored as SHA-256, looked
  up every fetch — the same bargain guard's browser sessions make. Revocation is
  therefore instant, there is no signing key to distribute, and no claim can
  disagree with the database. `GUARD_TOKEN` and a session cookie open neither
  door here; a test pins that, because today it is true by omission.
- **Unknown, revoked and expired are one answer**, and **bookkeeping never fails
  a fetch**: last-used and the capped read log are written on a throttle, and a
  failed write still serves the secrets.
- **Comparing and copying are one table.** `GET /api/secrets/compare` lays a
  workspace's environments side by side — a row per key, up to eight columns —
  and every cell arrives with its state already decided: green where every
  environment here agrees, amber where they do not, red where it is absent or
  unreadable. The state is about the *row* rather than the value, which is what
  lets the table be read **with every value still masked**: three colours answer
  "is production configured like staging" on a shared screen. Duplicate is the
  same table over two environments with one press per row — an arrow while
  there is something to copy, a cross once the two agree — and the copy is
  `PUT /api/secrets/values` once per key, the same call the row's Save button
  makes, because a bulk-write endpoint would be a second way to write a secret
  and the rare path is the one that is wrong. Both stay inside one workspace:
  two applications' environments hold unrelated keys.
- **Import reports before it writes.** `model.ParseEnv` takes the dialect people
  actually paste — `export`, comments, quotes, and a double-quoted value running
  over several lines, which is how a PEM key ends up in a `.env` — and the same
  call runs with `dry_run` for the confirm and without it for the write, so the
  dialog cannot describe something other than what happens. Skipped lines are
  named with their line numbers.
- **It will not invent a key.** No `GUARD_SECRET_KEY` and no `<db>.key` is a
  startup error, because a vault that generated one would come up healthy and
  hand out values it cannot decrypt.

## The cloud account

Guard stores exactly one secret per cloud account — the provider API key — and
that one key answers for three pages: `/registries`, the cloud strip on
`/cluster`, and `/storage`. It is one credential at the provider, so it is typed
once, proved once and revoked once. Read `docs/cloud.md` before changing any of
it.

There are two providers, **Vultr** and **Cloudflare**, and they do not answer
for the same things. `internal/cloud` owns the vocabulary — neutral types, plus
the verbs split into halves a provider may implement (`Registries`,
`RegistryMaker`, `RegistryCleaner`, `Storages`, `StorageRenamer`, `StorageKeys`) — and each
provider package implements what its API actually has. **What a provider can do
is derived from what it implements, never declared beside it**: `cloud.Describe`
asks the interface questions, `GET /api/cloud/providers` answers them, and the
dashboard draws itself from that. So a Cloudflare account gets no power switch
and no Reveal button, and the endpoints refuse in words if asked anyway. Adding
a third provider is a package, one line of wiring in `server/apis/cloud`, and
one id in `model.Providers` — no new endpoints and no page edits.

Cloudflare needs a second, non-secret value: the account id every one of its
endpoints hangs off, stored in the clear as `provider_accounts.external_id` and
carried beside the key in `cloud.Credentials`. It has R2 and, for now, no
registries — its managed registry needs a Workers Paid plan, so the half is
simply not implemented.

The rules mirror the SSH passwords:

- **A key is proved before it is stored** — it has to answer the provider once —
  and it never comes back: the API answers `has_key`, the page draws dots.
  Rotation is delete-and-add, so the proof cannot be skipped. Removing an
  account unlinks every machine that pointed into it.
- **Nothing the key unlocks is stored.** Registries, tags, instances, snapshot
  state and storage subscriptions are read live on the page that shows them.
  The exceptions are associations guard made and nothing else can answer: a
  machine's `provider_instance_id`, and `cluster_snapshots`.
- **Every provider request leaves from the server**, and the credentials the
  provider hands back — a registry's docker login, an object storage's S3
  secret — never reach a neutral type: no listing struct in `internal/cloud` has
  a field one could land in, and the only way out is `cloud.StorageKeys`, whose
  two methods are reached from one `admin` endpoint each, both of which log.
- **One reader for the machines at the provider** (`internal/fleet`), at a pace set
  by whether anybody is looking: names, power, addresses, private networks,
  firewall groups, volumes. In memory, never stored. Out of it `Store.SyncFleet` writes the
  two things that are guard's: what a linked machine is called, and who is in a
  deploy group that is a network. **A read that failed changes neither** — a list
  the provider refused is not an empty one.
- **A linked machine is called what the provider calls it** (`name_follows`), until
  somebody types a name of its own. The old name is kept in `name_was` and is one
  press away. Every save of a machine sends `name_follows` back or loses it.
- **A machine's provider endpoints take a node id, never an instance id.** The
  instance is read from the link through `Store.ProviderTargetFor`, which also
  applies the lock — so a locked machine reads and refuses to change, and no
  handler can forget to ask.
- **A volume is attached and detached, never made, grown or deleted**, and always
  with `live: true`, because the provider restarts the machine without it. Its
  detach names a volume and no machine, so guard reads the volume first and refuses
  one that is not on the machine that was pressed. Mounting is the machine's.
- **Deleting a tag deletes the manifest behind it** — the registry API has no
  other delete — so every tag sharing the digest goes with it. The dashboard
  says so before confirming; repository deletes require typing the name.
- **A registry can be created and cancelled** where the provider implements
  `RegistryMaker`: name, region and plan come from the provider's live price
  list, creating bills from the moment it is accepted, and deleting takes every
  repository in it, so it asks for the name to be typed and logs either way.
- **A registry is kept under its plan by a job** (`internal/retention`, off until
  switched on per registry). Hourly; past the limit it removes the images no tag
  points at and then the oldest, and stops when the rest fits — age decides the
  order, never the amount. Never an image a machine runs, the one it would go
  back to, a kept tag, the newest few, or today's. **A picture with a hole in it
  removes nothing**: one unreadable repository or manifest fails the sweep. The
  wizard ends on the list the job's own plan would remove, and a preview or a
  sweep request can name rules and never an image. A deploy whose image went is
  marked `image_gone` and offers no way back.
- **Browsing a bucket is read-only, by construction.** Objects are S3 rather
  than any provider's API (`internal/s3`, SigV4 from the server), and
  `cloud.StorageObjects` has three verbs — list buckets, list a prefix, sign a
  link — and none that changes anything, so no endpoint can. Downloads are
  signed links that expire in five minutes, minted on a press and logged; the
  bytes never pass through guard. Vultr needs no stored S3 pair (its API hands
  one back per subscription); R2 does, sealed and optional, and an account
  without one simply cannot open a bucket. That pair is the **only** part of an
  account edited in place (`PUT /api/cloud/accounts/s3`, proved before storing)
  — everything else is delete-and-add, and deleting an account unlinks every
  machine that points into it.
- Every other provider read is fetched on mount, when an account changes and on
  explicit refresh only, throttled in `registries.js`, `cloud.js` and `storage.js`: behind them is somebody's API
  rate limit, not guard's SQLite.
- **`/registries` and `/storage` are lists, like `/cluster`.** One line per
  registry or bucket, grouped under the account key it came from, with the
  figures in fixed columns so they line up down the page — that alignment is
  the reason a list beats a wall of cards for finding the one that is unlike
  the others. A registry row opens its repositories; a storage row folds open,
  because the credentials and the five buttons are not what somebody scanning
  the page came to read.

## Signing in

Guard can be put behind Google or Apple — read `docs/auth.md` before touching
`internal/auth/`. Three rules carry the whole design:

- **Configured is on, unconfigured is off.** No OAuth credentials and guard is
  the open tool it has always been, because the usual instance is a container on
  a laptop. Google credentials draw the Google button, Apple's draw Apple's,
  both draw two — the login page renders the providers that could be *built*, so
  a button that cannot work is never on screen. Half a configuration is fatal at
  startup: somebody who set a client id and forgot the secret meant to close the
  door.
- **The provider says who you are; the members list says whether you were
  invited.** OAuth will happily prove a stranger owns their own Google account.
  Getting in takes a row in `auth_members` or an address in `GUARD_ADMIN_EMAIL`,
  which is checked beside the table rather than seeded into it, so it cannot be
  edited from the page. A member reads; an admin also changes things, which is
  what the `Roles: []string{"admin"}` every write endpoint already declared
  starts meaning. The member is read **per request**, so a removal takes effect
  on the next one.
- **There is one super admin**: the first address in `GUARD_ADMIN_EMAIL`. Never a
  row, never a role anybody gives, and only they may change that setting
  (`Service.MayNameSuperAdmin`). Sign-in cannot be switched on without one,
  because nobody has been invited yet on that day. An invitation is the row and a
  plain link to `/login`: guard sends no email and the link carries nothing.
  Whoever is signed in is the avatar at the end of the top bar; there is one
  instance and one list, so there is no switcher.
- **The session is guard's, not the provider's.** One id token, verified
  (signature against the published key set, issuer, audience, expiry, and the
  nonce this sign-in generated), then guard's own cookie. No access token, no
  refresh token, and the database stores a SHA-256 of the cookie rather than the
  cookie. The sign-in state lives in SQLite and is good for exactly one use,
  because Apple's callback is a cross-site form POST and a `Lax` cookie is not
  sent on one.

`/v1/…` stays outside all of it. An exporter holds a bearer token and cannot
sign in with Google, so a login screen there would break every collector pointed
at guard on the day it was switched on. `GUARD_TOKEN` still works everywhere and
still means "a machine, let it through". `/login` is a `.raw` route — its own
document, no shell — because the shell is the sidebar, and a login screen that
renders the navigation it is refusing is a login screen that leaks it.

## Browser telemetry

`/v1/rum/traces` and `/v1/rum/logs` are a second, narrower door for telemetry
from a browser — read `docs/browser-telemetry.md` before touching it. The rule
that matters: **the service identity is assigned by guard, never accepted from
the payload.** A browser holds no secret, so anything posted there is from a
stranger, and without that rule a visitor can write spans claiming to be your
API. Off unless `GUARD_RUM_ORIGINS` names an origin.

The recommended deployment relays through the application you already expose
rather than publishing guard: a server-to-server post carries no `Origin`,
which the intake allows for exactly that reason.

## Analytics

`/analytics` is the one signal that measures what a *person* did rather than
what a process did — read `docs/analytics.md` before changing any of it. One
sentence organises it: **the URL is the group, an action is a column.** A
two-kilobyte tracker (`internal/ingest/track.js`, served from
`/v1/rum/track.js`) posts guard's own JSON to `/v1/rum/events`, a third path on
the browser door — so it adds **no `GUARD_*` variable**: `GUARD_RUM_ORIGINS`
opens all of it, and the page's three bands (off, install, live) come from
`GET /api/analytics/health` rather than from an absence of rows.

- **Guard counts sessions, and says the word.** Not users, not visitors, not
  people — 16 random bytes in `sessionStorage`, thirty minutes of quiet ends
  one, no cookie and no address. One person in two tabs is two sessions, said
  out loud, because a number that is exactly what it says beats one that is
  approximately what somebody wanted.
- **The rollup is the truth and the raw feed is a courtesy.**
  `analytics_events` goes with the telemetry on `retention_hours`;
  `analytics_rollup` is one row per day, path and action, kept in days, because
  "versus last month" is the question analytics is actually asked.
  `analytics_seen` is what makes the session counts exact rather than a sketch
  — the `INSERT OR IGNORE` that changed nothing is the count — and it is purged
  behind the rollup, **after which the counts stand and cannot be recomputed**.
  The two retention numbers are rows in `settings`, typed on Settings → Data
  storage beside the two that were already there.
- **A ceiling is announced, never silent.** A thousand paths a day and a
  hundred campaigns per path roll into `(other)`, whose count is real; the
  two-hundredth action name is **refused whole**, because two teams' events in
  one column is a wrong number nobody can see is wrong where a missing one is a
  number on the health page. Every refusal is on `GET /api/analytics/health`,
  since a tracker being silently dropped is the failure mode people take weeks
  to notice.
- **Discovery is the machine's half, pinning is the person's.** Names are never
  declared in advance; a pinned action is a column, in a stored order, and the
  rest still count and still show when a path row is opened. `page_view` is
  reserved — it is the Views column. Deleting an action is a purge of what was
  counted under it, not a mute, and the next beacon rediscovers the name.
- **Path rules are applied at ingest**, glob rather than regex, first match
  wins — so a rule shapes what is stored, cannot rewrite the days already
  rolled up, and is what stops the path ceiling ever being reached. The preview
  runs the same call the save runs.
- **A dash, never a zero.** A cell is the sessions that did the action over the
  sessions that saw the page; an action never seen on a path has no cell, and
  `0.0%` beside a column that page has no button for is a lie in a fixed-width
  font.
- **Guard stores no CSS selector and autocaptures nothing.** The selector lives
  in the markup as `data-guard-track="signup_click"`, where whoever changes the
  markup can see it — a selector in guard's database reads zero on the day the
  markup changes.
- **The session id is a join key**, indexed as `rum.session_id`, so a bad rate
  walks into `/traces?rum_path=/pricing`: the link carries the path and the
  database turns it into the sessions, which reaches exactly as far back as
  `analytics_seen` is kept. The tracker publishes `guard.session()` for the
  OpenTelemetry web SDK beside it to tag spans with.

## Build and run

```bash
make            # generate + build WASM, server and guard-vault
make dev        # watch, rebuild, restart, reload the browser — use this, not `go run .`
make css        # rebuild client/public/app.css (needs Node; only after new classes)
./guard         # OTLP/HTTP + dashboard on :4318
./guard-vault   # the secrets server on :4319, reading the same database
go test ./...
```

`make dev` proxies :4318 in front of the restarting binary, so exporters posting
telemetry keep their connection target and a failed build keeps the last good binary
serving with the compiler error shown in the dashboard. It also starts
`guard-vault` on :4319 under its own watcher (`dev/vault`), sharing the
terminal — its lines carry `app=vault`, a failed build there leaves the running
vault alone, and `GUARD_VAULT_ADDR=` leaves it out. Two processes in develop
because the promise is that secrets keep being served while guard restarts, and
a setup where they only run when somebody remembered to start them never
exercises it.

`GUARD_DB_PATH` and `GUARD_TOKEN` configure it; flags of the same names override.
Retention and the event cap are rows in the `settings` table, edited on Settings →
Data storage — the store's own defaults are what a new database starts with. `GUARD_OTEL_SECRET` is the **collector's**
credential: it opens `/v1/logs`, `/v1/traces` and `/v1/metrics` and nothing else,
where `GUARD_TOKEN` opens those *and* every write endpoint in the API. Both are
accepted at ingest, so an exporter configured before the secret existed keeps
working; only the secret is safe to hand to a collector on somebody else's box.
Set neither and ingest is unauthenticated — those three routes sit outside
sign-in by construction, because a collector cannot authenticate with Google, so
guard says so at startup rather than leaving it to be found. Both can be
generated from Settings → Configuration, which stores them like every other
setting and restarts guard into them. `GUARD_SECRET_KEY` is the key the SSH passwords and the stored
secrets are sealed with — unset, guard generates `<db>.key` beside the database, which is
part of the backup and never part of the repository. **`guard-vault` will not generate
one**: without the key it refuses to start rather than answering with values it cannot
decrypt. `GUARD_VAULT_ADDR` (:4319) is where it listens; how often one key's use is
recorded is the server's own answer. `GUARD_VAULT_PROXY=1` also serves
`/v1/secrets` on guard's port, forwarded to the vault — one door for the VPC,
one for a caller that cannot reach it, and off by default because guard's port
is the published one. `GUARD_SECRETS_API=1` opens guard's own secrets door on
that port instead — the same reads, plus the writes the vault cannot do — and
supersedes the proxy, which then has nothing left to forward. Off by default for
the same reason and more so, since this one writes; a key still has to have been
minted with permission to use it. `GUARD_SSH_TIMEOUT` bounds one command run,
`GUARD_SCHEDULE_TIMEOUT` one scheduled run (30m). Alerts go to the destinations
named on Settings → Alerts and to no environment variable.
Every loop's cadence is a constant beside the loop — the budgets every 5m, the
machine rules every 30s, the watched views every minute, a firing rule quiet for 6h
between repeats. **Twenty-three `GUARD_*` variables, and that is the whole list**: the
catalogue on Settings → Configuration holds the seven somebody changes, Security holds
the ten about signing in, and the rest are the database, the key, the two tokens and
the two escape hatches. (`GUARD_SECRETS_URL` and `GUARD_VAULT_KEY` are not among
them — they are what an *application* holds to reach guard, and they are
configuration of the caller rather than of guard.) Anything that reads like a tuning knob was deleted rather
than made configurable — a number nobody has ever changed is a number with one right
answer, and the place for it is twenty lines from where it is read.

Sign-in adds `GUARD_GOOGLE_CLIENT_ID`/`GUARD_GOOGLE_CLIENT_SECRET`, the four
`GUARD_APPLE_*` values (`CLIENT_ID` is the Services ID; the key is
`GUARD_APPLE_PRIVATE_KEY` or `GUARD_APPLE_PRIVATE_KEY_FILE`), `GUARD_ADMIN_EMAIL`
(the super admin, and after commas any admins nobody can remove), `GUARD_AUTH_BASE_URL` (pin it behind a proxy —
the redirect URI is compared as a string at both providers) and `GUARD_AUTH_SESSION_TTL`.
All optional; set none and nobody is asked to sign in.

## Configuration

Everything guard reads from the environment is also a row in guard's own
database, editable from **Settings → Configuration** — read `docs/config.md`
before changing any of it. One rule carries it: **stored values are applied to
the process environment at startup, and nothing else changes.** Every reader
above `internal/config` still calls `os.Getenv` or takes a flag, so a deployment
that sets everything in its unit file behaves exactly as it did.

- **Precedence is decided once**: an explicit flag, then a stored value, then the
  environment, then the default. The flag wins because it is the escape hatch;
  the stored value outranks the environment because a button that silently loses
  to a line in a unit file is worse than no button. `main` re-derives only the
  flags nobody typed (`flag.Visit`), and the page names each value's source.
- **The catalogue is `config.Entries`**, and the page is drawn from
  `GET /api/config` — so adding a variable to guard is one entry there and
  nothing else. No template to edit, no endpoint to write, and no chance of a
  page that is wrong about what guard reads.
- **Two pages draw it, and the group says which** (`config.pageOf`): everything
  about signing in — Google, Apple, `GUARD_ADMIN_EMAIL`, the base URL, the session
  TTL, a card each per provider — is on **Settings → Security**, and the rest is on **Settings →
  Configuration**. One endpoint and one renderer (`config.js` filters on
  `data-config-page`), because a second endpoint per page would be a second place
  for the answer to be wrong. A group with no page named lands on the
  configuration page: a new variable is a setting until somebody decides it is a
  policy. The restart button is the process's, not the page's.
- **Two values go in and do not come back**: `GUARD_GOOGLE_CLIENT_SECRET` and
  `GUARD_APPLE_PRIVATE_KEY` are `Secret` in the catalogue — stored and applied,
  never sent to a browser, shown as `set`/`not set`, replaced by pasting. An empty
  box therefore means "unchanged" for them (or a neighbouring save would delete a
  client secret), so removing one is its own press — and it takes the provider's
  other half with it, since guard refuses to store half a sign-in configuration.
  Nothing else is masked: a team id or an admin address has to be readable to be
  worked with.
- **`GUARD_DB_PATH` and `GUARD_SECRET_KEY` can never be stored**: anything needed
  to open and decrypt the database cannot live inside it. Both are shown
  read-only, and the key's value is never sent to a browser at all — unlike the
  two tokens, which are shown in full and have a Generate button.
- **Retention and the event cap stay on the storage page.** They are rows in
  `settings`, applied when saved rather than at the next start; a second place to
  type them would be a second answer.
- **A save is all or nothing, and validated** — a duration that will not parse,
  an unknown name, or half a provider's sign-in credentials refuses the whole
  thing and writes nothing. Guard treats half a sign-in configuration as fatal at
  startup on purpose, so the moment to say so is while somebody is still looking
  at the field. Values are sealed at rest with the keeper the SSH passwords use.
- **Writing is not applying.** A process has its environment from its start, so
  a saved row says "restart to apply" and the restart is a second press. Guard
  restarts by **exiting** — unprivileged, `NoNewPrivileges`, no systemctl — and
  offers the button only where `INVOCATION_ID` says a supervisor will bring it
  back. `guard-vault` applies its own two settings the same way, from a read.
- **In development the environment is a `.env`.** A development build (the same
  `build.IsDevelopment` the update card uses) reads `.env` from the working
  directory at startup and rewrites guard's own lines there on every save, so
  `make dev` gives a real file that docker compose or direnv can read too. A real
  environment variable beats the file, lines guard does not own are preserved, it
  is 0600, and it is off for a released build. `GUARD_DOTENV` names another file or
  `0` turns it off.
- **`GUARD_CONFIG_IGNORE=1` is the way back**: guard starts from the environment
  alone, the page says so, and saving still works. Without it, a stored value
  that stops guard from starting could only be fixed from the dashboard that is
  not running. One unreadable stored value is skipped rather than fatal, for the
  same reason.

## Backup

Guard's configuration is one file, and the telemetry is never in it — read
`docs/backup.md` before changing any of it. **Settings → Backup** exports
machines, commands, machine environments, deploy groups, compose templates,
cloud accounts, saved views, alert rules, destinations, secrets, members,
analytics actions and path rules, the assistant's key and the agents' keys, and stored settings; logs, traces,
metrics, what analytics counted, health history, command runs, host samples and
open sessions stay behind, because none of them says how guard is configured and
all of them are the part that grows.

- **The catalogue is `backupTables`** in `internal/telemetry/backup.go`, with
  `backupExcluded` written out beside it — so "is my telemetry in this file" has
  a visible answer, and the page shows both lists rather than being trusted.
- **Columns are matched by name at both ends.** The exporter asks the database
  what the columns are and the importer asks its own; a backup from an older
  guard restores with the new columns at their defaults, and a column that has
  gone is a line in the report. Nothing has a hardcoded column list to forget.
- **Sealed values are opened on the way out and sealed on the way in**, never
  copied: ciphertext is bound to the key beside *that* database, so a copy of it
  restores as garbage — even on the same box, since the key belongs to the file
  rather than to the rows. A passphrase (scrypt, salt in the file) is what
  protects them in between; **without one the file holds them plainly**, which
  is the default, because a restore whose credentials are all blank is an
  instance that answers "no stored key" on every page. The importer decides per
  value from the cell's own type — text is a value, a blob is sealed — so no
  header can disagree with the body. A known phrase in the header means the
  wrong passphrase is refused before anything is read.
- **A restore replaces, ids and all**, in one transaction, after everything that
  can fail has already happened — so a refusal leaves the instance as it was,
  and a success is the instance the file describes. Typing `replace` is what the
  page asks for.
- **Alert state is cleared and stored settings need a restart.** What a rule has
  already told a receiver is about the machines this instance was watching a
  moment ago; a process has its environment from its start. Both are the same
  rules the alerts and configuration pages already keep.

## Deploys

Guard puts a versioned image on the machines it already watches — read
`docs/deploys.md` before changing any of it. Nothing about it is a new way to
reach a box: the login is the cluster's, the health check is the prober's, and
the alert leaves through `internal/notify` like every other watcher's.

- **Healthy means the health check passed, and nothing else.** Three
  consecutive successes, five seconds apart, two minutes to do it in.
  Deliberately not an error rate: a container twenty seconds old has served
  nobody, and guard's rule everywhere is that an empty window is silence rather
  than zero — so a rate-based gate would read "no traffic yet" as "no errors"
  and pass a corpse. **The health check belongs to the template**, not to the
  machine: the box's own path answers for whatever was there before, and a
  deploy has to be proved by the thing it deployed. A new template starts on
  `http://{vpc}:<published port>/health`: `{vpc}` is each machine's address on
  its private network (`Node.VPCAddress`, never the public one), filled in per
  machine at the deploy, and a machine with none refuses the whole deploy at the
  press. That is for the gate — a sequential deploy proving each machine before
  the next. An app deployed all at once points at its load balancer or its own
  URL, asked as written. A path hangs off each machine's address.
- **A stopped run says so, and gives up.** Sequential is the default and stops
  at the first failure with nothing after it touched. It tells the group's
  destination immediately, again after fifteen minutes, and **abandons after
  thirty** — releasing its locks and recording what it never reached. **Stop**
  is on any run still going: each run has its own context, so it cuts the SSH
  session and the health gate rather than setting a flag. It undoes nothing —
  the run reads `cancelled` rather than `failed`, and the machine in flight says
  its container may be running and was never proved, because calling that a
  failure is how a healthy box gets restarted at 3am. "Waits
  until resolved" with nobody watching is a stuck deploy holding a lock nobody
  can clear. Three answers, no fourth: retry, skip, stop. Parallel gates
  nothing, and the button says so in those words.
- **Rollback is a deploy, and an icon on the history.** The ordinary wizard with
  its answers filled in from a run that came back healthy — no second code path,
  so the one that runs on the worst day is the one exercised every day. It is on
  those rows and nowhere else: a run that failed never became what a machine
  runs, so it offers **Retry**, its log, skip and stop, and no way back. What is
  gone back to is a pair, the tag *and* the template version, because what
  changes is often the compose file rather than the image.
  `client/public/rollback.js` decides which machines it would change, and a row
  that would change none has no icon. After a failure that includes the machine
  the failure touched: the health check failed, but the container it was
  checking may still be there.
- **A group is a private network, or a list somebody ticked.** A network's machines
  join and leave by themselves; one can be left out, stored as who is out. The
  membership is still rows, so a deploy never waits on the provider. *Where* offers
  every network there is, and deploying to one makes its group.
- **The lock reaches deploys.** A deploy writes files and runs docker; it is
  the command line wearing a template's name. `Store.DeployTarget` refuses a
  locked machine, and the whole group is checked before anything is touched — a
  rolling deploy that stops at the third machine because it is locked has
  already replaced two.
- **A template is three answers: a name, a compose file, a health URL.** The
  directory (`/guard/<name>`), the service name and the image are derived at the
  save and stored — the image being the one the compose file tags with `${TAG}`,
  because a separate image field can name a different repository to the one that
  is actually pulled and nothing would notice. A compose file that never
  mentions `${TAG}` is refused: deploying it changes nothing while looking like
  a success.
- **Guard owns the compose file, and writes only what it rendered.** A template
  is versioned rather than edited in place, so a run months old still says what
  it deployed; the file lives in guard so it travels in the backup and a
  replacement machine is provisioned by deploying to it. The request carries a
  template id and a tag, never file content — the same rule `internal/envfile`
  keeps — and `model.ValidateDeployPath` decides where guard may write.
- **Secrets are the template author's choice, said out loud.** A variable is
  static (stored, in the backup, not secret) or from the vault (resolved at
  deploy time, never stored twice, written into a 0600 `.env` that is still
  plaintext on that box — and the dialog says so). The third option is to
  declare nothing and let the application read `guard-vault` itself with its own
  scoped key, which is the better answer where it is possible.
- **One lock per machine, in memory, failing loud.** No queue: two people
  deploying different tags to one box is not something to serialise. In memory
  like the scheduler's `running` map, so a restart releases them — and
  `SweepDeployRuns` makes the rows honest at startup. **Nothing is resumed**,
  because guard cannot know whether `compose up` finished.
- **A box with no docker is one press, not a terminal.** `internal/deploy/prepare.go`
  installs docker and the compose plugin over the login guard already proved —
  `internal/envfile`'s shape exactly: a node id and nothing else, a constant
  command, refused on a locked machine, idempotent. Separate from a deploy on
  purpose, because a deploy that installed software the first time it ran would
  be doing something nobody asked for on the worst day. `deploy/cloud-init-app.yaml`
  is the same thing for a box that does not exist yet.
- **Long output goes two ways, and only one of them is the truth.**
  `remote.Runner.Stream` feeds output into the instance row about once a second
  — that is what a reload, a second viewer and tomorrow all read — and
  `GET /api/deploy/stream` pushes the same thing per chunk to whoever is looking
  now. `internal/deploy/stream.go` sends non-blocking and coalescing, because a
  deploy must never wait on a socket in somebody's browser; a dropped frame
  costs nothing, since every frame carries the whole output and the tick has the
  row anyway.
- **The page is what is running; templates and groups are two buttons.** Three
  sections — what is waiting on somebody, what each group runs, what happened —
  and the top bar opens the **Templates** and **Groups** sheets, because those
  are edited weekly and read never. A deploy is a wizard of four questions
  (where, what, how, review), and the last one shows each machine's tag now
  beside the one it is about to get. Pressing **Deploy** on a group skips the
  first; rolling back and trying again open on the last.
- **A machine's logs are tabs: docker's, then one per container**
  (`internal/deploy/containers.go`). `compose up` goes quiet exactly when an
  application that cannot start begins to say why, so every container of the
  project is read every two seconds, on one held login, until the health check
  settles. It is for reading: the gate is still the health check and nothing else.
  `trouble` says what is wrong once, for the card, the failed row and the alert,
  and no log line ever reaches the alert.
- **Fifty runs per group, ten to a page, each folded to a line.** Trimmed when a group
  gains a run, which is the only moment it can have grown too long; an
  unfinished run is exempt, because a run still waiting for somebody must not
  vanish from under the page watching it. A deploy row is tall, so the history
  is paged where the active runs never are.
- `deploy.Timeout` is ten minutes against a pressed command's two, because
  pulling a fat image is a legitimately long thing to be doing.

## Deploying

Two static binaries, no runtime dependencies, and the box pulls rather than
being pushed to — read `docs/deploy.md`. A tag builds `guard` and `guard-vault`
for linux/amd64 and linux/arm64 in GitHub Actions and publishes them with a
`SHA256SUMS`; `deploy/guard-update` on a systemd timer verifies, installs and
restarts. `/etc/guard/version` pins a box (`latest`, or a tag).

- **The updater is a shell script**, because it has to work on the day the
  binaries do not: no build step, nothing to update itself, curl and systemctl.
- **Guard first, then the vault, and always the same version.** Guard owns the
  schema and migrates on start.
- **Each service is health-gated and rolls back on its own.** The previous
  binary is kept beside the new one, so going back is a rename; a running binary
  cannot be written over, so installing is a rename too. **Answering `/healthz`
  is not enough** — the installed binary is then asked `-version` and must say
  the wanted tag, because an install that did not land leaves the *old* binary
  answering, and that used to read as a successful deploy.
- **`deploy/cloud-init.yaml` is a whole box**, and it configures nothing: a user,
  two directories, the units and the updater fetched from this repository at a
  pinned ref, then the first install down the updater's own path. Everything else
  is the dashboard, which is only true because guard's configuration lives in
  guard's database. It touches no firewall — the perimeter is the provider's —
  and says in its header that :4318 is open until sign-in is configured.
- `-version` on both binaries is what the updater asks — never a state file
  that can drift from what is actually installed. A release stamps the tag; the
  Makefile stamps `git describe --tags --dirty` (and passes it through `GOFLAGS`
  for `make dev`), so a local build reports the commit it came from rather than
  impersonating a release. `internal/build.Version` defaults to `0.0.0-dev`, and
  `build.IsDevelopment` keeps the sidebar's update card quiet for anything that
  is not a published tag — that card compares by difference, and a working tree
  differs from every release by construction.
- **`GUARD_TOKEN` and `GUARD_OTEL_SECRET` are rotated from the configuration
  page**, not from an SSH session: they are the only two rows carrying a
  **Generate** button, because they are the only values guard itself issues — an
  OAuth secret comes from Google, an alert token from the receiver, and
  `GUARD_SECRET_KEY` must never be minted from a button because it orphans every
  sealed row. Generating stores like any other save and copies to the clipboard;
  the restart is the second press.
- **The sidebar's Update card** (`internal/release`, `ui.UpdateCard`) polls the
  releases API server-side every 15m and writes `/etc/guard/version` when
  pressed — it installs nothing, which is why the card says "requested" rather
  than claiming to be finished. Guard writes only a version it has actually
  seen from the API, because that file is read by something running as root
  that puts the value in a URL. No `/etc/guard` means a link and no button.

## The framework's version

`go.mod` pins howl-go to a commit on its `main` rather than to a tag, because guard uses
packages that are newer than the last one. There is no `replace`: `go build` fetches it like
anything else, so this repository builds on a machine that has never seen the framework. To
work on both at once, use a `go.work` beside the two checkouts and leave it uncommitted.
When the framework tags a release with that commit in it, pin the tag.

## Logging

`console.Setup` installs the tinted slog handler; the request logger tags `ip`/`ua` for
callers that are not one of guard's own pages — i.e. the exporters posting telemetry, which
is usually what you want to see. Log through `slog`, not `fmt.Printf`.
