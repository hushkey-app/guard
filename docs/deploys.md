# Deploys

Guard puts a versioned image on the machines it already watches. Nothing here is
a new way to reach a box: the login is the one the cluster page stored, the
health check is the one the prober has been making all along, and the alert
leaves through the same `internal/notify` every other watcher uses.

The page is **/deploys**. The code is `internal/deploy` (the runner),
`internal/telemetry/deploy.go` (the store), `server/apis/deploy/` (the
endpoints) and `client/public/deploys.js` (the page).

## The page

It answers three questions, in the order somebody has them: what is **waiting on
you**, **what is running**, and what happened. The first is only there when there
is something in it. Each group is one line — the version it runs, whether its
machines agree, when it was last deployed — and opens into its machines.

Everything that is set up rather than watched is behind the top bar:

- **Templates** and **Groups** are two buttons, each a sheet with a list and one
  press per row. They used to be two cards above the runs, which put the things
  edited weekly on top of the thing read hourly.
- **New deploy** is a wizard: *where* (a private network or a group, and which of
  its machines),
  *what* (the template, its version, the tag), *how* (one at a time, or all at
  once), and a **review** that lists each machine with the tag it has now beside
  the one it is about to get. The review replaces the "are you sure": it is the
  same press, with the thing to be sure about on screen.
- **Deploy** on a group's row starts at *what*, with the template that group last
  used. If nothing in the group can be deployed to — locked, no login, held by a
  run — it starts at *where* instead, which is where the reason is written.
- **Roll back** is an icon on a row of the history, and **Retry** is the icon a
  failed row has instead. Both open on the review, already filled in.

A template is a wizard too: the compose file, the health check, the variables,
the review. Guard reads the file as it is typed and says which image, which
service and which directory it understood, and offers every `${NAME}` the file
uses and the template does not set. `client/public/compose.js` does that reading
and is held to the same cases as the Go that decides at the save
(`internal/telemetry/model/testdata/compose.json`).

## What a deploy actually does

For each machine, over SSH, in one command:

1. `mkdir -p <template path>`
2. write `docker-compose.yml` — 0644, from the template version being deployed
3. write `.env` — **0600**, `TAG=<tag>` first, then the template's variables
4. `docker compose pull <service>`
5. `docker compose up -d --no-deps <service>` — or `up -d --remove-orphans` over the
   whole file, when anything the file declares is not running
6. poll the health target until it passes or the deadline runs out

Both files are written to a temporary name beside the target and renamed over
it, with the previous one kept as `.guard-bak`. The content travels as base64 —
not because it is secret but because a compose file is full of colons, quotes
and dollars, and every bug in a thing like this is a quoting bug.

`docker compose` or `docker-compose`, whichever the box has; a machine with
neither says so and exits 127 rather than looking like a pull failure.

**Only the service the template names is recreated**, and that is step 5's whole
point. Guard rewrites the `.env` on every deploy, so its hash changes, so a
plain `up -d` recreates every service that reads it — including a reverse proxy
holding `:80`, which is then racing its own outgoing container for the port and
sometimes loses:

```
Bind for :::80 failed: port is already allocated
```

A deploy that changed one image has no business restarting a proxy. But
`--no-deps` cannot be the only shape either: a fresh box, or a compose file that
has grown a service, needs everything started. So the file is asked first —
`config --services` against `ps -q` — and a project with anything missing gets
the full `up`. The trade-off is stated rather than hidden: change a sidecar's
configuration and it applies on the next deploy that brings the project up, not
on the next deploy.

**A port that is still held is retried once, through compose.** `down
--remove-orphans` then `up -d --remove-orphans`, scoped to this project in this
directory. That cures the one case a retry can cure — docker not having released
the outgoing container's binding yet — and gives up rather than looping, because
a port held by something that is not ours never comes free.

What guard will **not** do is go looking for the process on the other end of
`lsof -ti :80` and kill it. On a docker host that process is usually
`docker-proxy`, and killing it leaves the daemon believing the mapping is still
live; on a box where it is somebody's nginx, it is an outage guard caused. The
port is a symptom, and the fix for it belongs in the compose file or on the box
— not in a deploy that guesses.

## Healthy means the health check passed, and nothing else

Three consecutive successes, five seconds apart, two minutes to do it in
(`model.HealthPasses`, `HealthInterval`, `HealthDeadline`). Consecutive, because
one pass is a process that has not fallen over yet. A deadline, because a check
that never resolves has to become a failure rather than a run sitting in
`health_check` forever.

**It is deliberately not an error-rate check.** A container twenty seconds old
has served nobody, and guard's rule everywhere else is that an empty window is
*silence*, not zero — so a rate-based gate would read "no traffic yet" as "no
errors" and pass a corpse. Reading it the other way, as a failure, would break
every low-traffic node. Error rates are worth alerting on; they are a monitor
rule on its own loop, after the deploy, not a gate.

**The health check belongs to the template, not to the machine.** The box's own
health path answers for whatever was there before, and a deploy has to be proved
by the thing it deployed. The template's one box takes three spellings
(`model.ValidateHealthURL`):

- **`{vpc}` as the host** — `http://{vpc}:9000/health` — is asked of each
  machine's address on its private network, filled in per machine when the
  deploy runs. **It is for the gate**: a sequential deploy proves each machine
  on its own address before it touches the next, and that is the only thing a
  per-machine address buys. This is the one a new template starts on, because
  sequential is the default: the wizard fills it in
  with the port the compose file publishes the tagged service on
  (`publishedPort` in `compose.js`) and leaves it editable — once somebody types
  in the box it is theirs, and until then it follows the compose file. It is the
  spelling that proves a group of several one machine at a time, and the one
  that survives a machine rebuilt with a new address, which a typed IP would not;
- **a full URL** — `http://10.1.96.3:9000/health` — is asked exactly as written,
  from guard's server. It needs no address on the machine. **This is the one
  for an app deployed all at once** — point it at the load balancer or at the
  app itself, since a parallel deploy gates nothing and what is worth knowing
  afterwards is whether the app answers, not which box did. A single URL is a
  single answer, though, so a *sequential* deploy checked by one would let a
  machine that never started pass on another's; the deploy review says so when
  that is the case;
- **a path** — `/health` — is asked of each machine's own address.

Empty falls back to the machine's own path.

**What `{vpc}` stands for** is `Node.VPCAddress`, private network first: the
machine's address on the deploy group's network when the group is one, then the
first private network it holds an address on, then a private address the
provider names without a network, and only then the host of an internal address
stored on the machine — how a box no cloud account knows about says the same
thing. **Never the public address**: a port meant for the private network is a
different question asked there. The addresses come from the fleet reader
(`internal/fleet`), which a deploy waits on if the account has never answered
(`Reader.Settled`), so a deploy pressed a moment after a restart is not refused
for guard not having looked yet. Groups are drawn with each member's address
(`vpc_address`), so the review lists every machine with the exact URL it will be
asked at — and names the ones with none before the press. **A machine `{vpc}`
has no address for refuses the whole deploy at the press**, before anything is
touched, for the same reason a locked machine does: a rolling deploy that finds
out at the third machine has already replaced two. Every instance row's health
line starts with the URL it asked, because "connection refused" is half a
sentence until it says of what.

Templates used to take a path and a port; a version saved that way keeps its
port (`health_port`, read and never written), so a rollback to it is checked
where it always was. Opening it in the wizard fills in `http://{vpc}:<port><path>`
and says so, because a port beside the machine's address was meant for its
private one. The URL lives in the `health_path` column, whose name stays because
a backup matches columns by name.

**Nowhere to check cannot pass.** No URL in the template and no address on the
machine is "cannot check", which is not "passed" — a gate that treated it as one
would be a gate in name only.

## Sequential, and what happens when it stops

Sequential is the default and the only mode that protects anything: one machine
at a time, each proved healthy before the next is touched.

On a failure the run **stops** — nothing after it is touched — and:

- it moves to `awaiting` and **tells the group's destination immediately**;
- it says so again after **fifteen minutes** (`model.AwaitingAlert`);
- it **gives up after thirty** (`model.AwaitingDeadline`), releasing its locks
  and recording that the machines it never reached were never reached.

That third line is the point. "Waits until resolved" with nobody watching is a
stuck deploy holding a lock nobody can clear. A group with no destination is
allowed — it is the same bargain a rule with no destination makes — but then a
stopped run waits in silence, so the log says so and so do the group wizard, the
Groups sheet and the review of every deploy to it.

The three answers are **retry**, **skip and continue**, and **stop**, with the
machine's log beside them. There is no fourth. A version that failed its health
check was never deployed as far as guard is concerned, so a stopped run does not
offer to roll one back; the version to go back to is a row of the history, and
its icon is there while the run waits. Pressing it says first that the stopped
run has to let go of the machine.

There is deliberately no autonomous rollback: guard surfaces what happened and a
person presses the next thing.

## Retrying one that is over

A run that ended anything other than healthy gets a **Retry** icon on its row, and
the same button in its fold. It starts
a **new run** rather than resurrecting the old one — the failed row is the only
account of what happened, and rewriting it would lose that — and it does it by
filling in the ordinary wizard and opening it on the review: same template
*version*, same tag, same mode, one press to confirm.

Two details it gets right that a person re-picking from the group would not:

- **the version is pinned to the one that ran**, not the newest. Repeating a run
  against a template somebody has edited since is not a repeat.
- **only the machines that did not come back healthy** are named. Redeploying
  the ones that already passed their gate would be replacing working containers
  to fix a different machine. If every machine failed, it is the whole group
  again, and the summary says so.

The mode is carried over too, and that is the one place a remembered "all at
once" is right: a retry repeats something that already happened rather than
choosing afresh. Everywhere else the wizard opens gated.

## Stopping one that is still going

**Stop** is on any run that is `running` or `awaiting`
(`POST /api/deploy/cancel`). Each run gets its own context, so pressing it
reaches the SSH session and the health gate rather than setting a flag nothing
is reading — a two-minute gate is cut immediately instead of running down its
clock.

What it does and does not do is the whole of the design, because it is a button
somebody presses during an incident:

- it stops guard **advancing** — no machine after the current one is touched;
- it stops guard **waiting** — the gate and the session are cut;
- it **undoes nothing**. A machine already deployed to keeps what it was given,
  and the machine in flight may have a container running that guard never
  proved.

So the run is recorded as `cancelled` rather than `failed` — nothing broke, a
person decided — and the machine in flight is `interrupted` with *"the container
may be running, guard stopped before it was proved"*. Calling that a failure is
how a healthy box gets restarted at 3am.

Going back is a deploy of the last known good tag: the ordinary press. There is
no undo, and there should not be one — the only honest way back is forward
through the same gate.

**Parallel gates nothing.** Every machine at once, health still checked and still
recorded, blocking nobody. The button says what that costs, because the option
labelled "fast" is the one that gets picked out of habit.

## Rollback is a deploy

There is no rollback mechanism. Rollback is the ordinary press with its answers
taken from a run in the history: one endpoint, one code path, the one that is
exercised every day. A separate path would be the one used least often and
tested least, on the worst day.

It is an icon on that run's row, and only on that. The row says which version,
which group and which day, which is everything somebody going back wants to
know, and any healthy run in the history will do rather than only the one before
last. `client/public/rollback.js` decides whether the icon is there:

- only on a run that came back **healthy**, whose template still exists;
- only while its image does. A registry clean-up that removed it
  ([cloud.md](cloud.md)) marks the run, and the row says so instead. The version
  each machine would go back to next is one the clean-up never removes;
- only for the machines it would change, so what is already running has none;
- including a machine a later run **failed** on. Guard still says that machine
  runs the version it last proved, but `compose up` replaced the container
  before the health check refused it, so the row underneath the failure is a
  real way back and not a no-op. The review says so: `0.9.6, not healthy`
  becoming `0.9.5`.

What is gone back to is a pair: the tag *and* the template version. A run is
healthy only when both answered together.

The pairing matters because what changes between two deploys is often the
compose file rather than the image — anybody deploying `latest`, or a fixed base
image with an edited template, changes only the version. A rollback that
restored the tag but not the file would put back a combination nobody ever ran.

The API still answers with each machine's `last_known_good_tag`, the deploy
before its current one, for whatever scripts against it. Stepping is what makes
that useful: on each success the old current becomes last good. The first
version of this moved both together, which made them permanently equal: a failed
deploy moves neither, and a successful one would name itself as its own way
back. Redeploying an identical tag and version does not shift last good, because
stepping back to an identical thing is not a step.

## A group is a network, or a list

A group used to be a list somebody ticked, and a machine added to a VPC was in no
deploy until somebody remembered to tick it. A group can now **be** a private
network: its machines are the ones guard watches on it, in name order, and one
that joins or leaves at the provider joins or leaves the group.

- **Every network is offered without making anything.** *Where* lists the ones no
  group is made of yet, and deploying to one makes the group then.
- **A machine can be left out**, by unticking it in the group's wizard. It is kept
  as who is out rather than who is in, so the next machine still joins.
- **The membership is stored** (`deploy_group_nodes`, as ever), and rewritten by
  `Store.SyncFleet` from each good reading. A deploy never waits on the provider,
  and a run already going keeps the machines it started with.
- **A machine on the network that guard does not watch** is counted beside it, not
  deployed to: there is no login for it.
- **A network deleted at the provider** leaves the group and its history, and the
  page says so. Nothing is guessed about where its machines went.

"Machines I pick" is still there, for the group that is not a network.

## The lock reaches deploys

A deploy writes files and runs docker. It is the command line wearing a
template's name, so a **locked machine refuses it** — enforced in
`Store.DeployTarget`, not in a handler, like every other lock check. A group may
still *hold* a locked machine or one with no login; that is a normal state on
the day a box is added, and the page marks it so nobody lines up a deploy that
cannot run.

The whole group is checked before anything is touched: a rolling deploy that
stops at the third machine because it is locked has already replaced two.

## Secrets

A template's variables come from one of two places, and the difference is where
the value is at rest:

- **static** — stored with the template, written into the `.env`. A port, a log
  level, a public URL. It travels in the backup and is readable on the page, so
  nothing here is secret.
- **vault** — a key in the template's secret environment, resolved **at deploy
  time** and written into the `.env` on the target. Guard keeps no second copy.
  The file is 0600 and owned by the account guard logs in as — but it is
  plaintext on that box, and the wizard says so.

**A variable has to be delivered, and the compose file is what delivers it.**
This is the sharpest edge here and it used to be silent. Guard writes the
variables into a `.env` beside the compose file — and docker compose reads that
file to fill in `${...}` **in the compose file itself**. It does not put those
values inside the container. A service that says neither `env_file:` nor
`environment:` starts with none of them, and an application written to fall back
on a default starts against the default: the wrong database, or none, while the
container is up and answering, so the health gate passes it.

So the service that is deployed needs one line:

```yaml
services:
  app:
    image: syd.vultrcr.com/hushkey/pack:${TAG}
    env_file: .env
```

A template that declares a variable the compose file never mentions and never
reads as a file is now **refused at the save**, naming each one — the same rule
as a compose file that never mentions `${TAG}`, and for the same reason: it
looks like a successful deploy of something it did not do. The check is
generous, so `env_file`, `${DATABASE_URL}` under `environment:`, and a bare
pass-through entry all pass.

**The third option is to declare nothing.** A variable your application fetches
from `guard-vault` itself with its own scoped key does not belong in the
template: the key is already on the machine (put there by the machine's
environment inject), the deploy never sees the value, and rotating it stops
being a redeploy. Where an application can do that, it is the better answer.

One environment per template, so a staging template cannot resolve a production
value — the same rule a vault key keeps. The values are resolved **once** for
the whole run, before any machine is touched: a key that is missing stops the
run at the press, and a key rotated mid-rollout cannot give the second half of
the fleet a different environment to the first.

## A template is three answers

A name, a compose file, and where to health-check. Everything else is derived at
the save and then stored:

- **the directory** is `/guard/<name>` — one directory guard owns, a subdirectory
  per template, so "what did guard put on this machine" is one `ls`;
- **the service name** — the key `deploy_state` is written under — is the name's
  slug;
- **the image** is the one the compose file tags with `${TAG}`.

The last one is worth more than the saved keystrokes. A separate image field can
disagree with the compose file — naming one repository while the file pulls
another — and nothing would notice, because guard never reads that field at
deploy time. Deriving it means the tag list in the deploy wizard is always the
tag list of the image that is actually going to be pulled.

A compose file that never mentions `${TAG}` is **refused**: deploying it would
pull whatever it already said and change nothing, which looks exactly like a
successful deploy of the wrong version. One that tags two different images is
refused too — a template deploys one image, and two of them is two templates.

All three are still accepted over the API when sent explicitly, for a template
that has to live somewhere specific. They are derived **once, at the save**, and
stored: a run months old has to say where it wrote and what it pulled, and
recomputing a path later would leave the old containers running in a directory
guard had forgotten about.

**The service comes off the compose file.** It is the one whose image carries
`${TAG}` — derived like the image itself, and for the same reason. The template's
name is what a person calls the deploy ("PACK-APP"); the service is what the file
calls the container ("app"), and nothing makes those the same string. Guard used
to slug the name, which was invisible while a deploy ran `up -d` over the whole
file and became `no such service: pack-app` the moment it addressed one. A
template naming a service its compose file does not declare is refused at the
save, and a template stored before this says so in its own deploy output and
deploys the tagged service instead.

## Making a machine deployable

A box with no `docker compose` fails a deploy with `docker exited 127: no docker
compose on this machine`. **Install docker** on the machine's row answers it,
over the login guard already proved.

It is `internal/deploy/prepare.go`, and it is `internal/envfile`'s shape: the
request carries a **node id and nothing else**, the command is a constant in
guard's source, so there is no version of the call that runs chosen text on a
chosen box. Three branches, in order: already working (one round trip, nothing
installed), docker present but no plugin (the distribution's
`docker-compose-plugin`), no docker at all (Docker's own `get.docker.com`
installer — a script run as root, downloaded to a file first, which is worth
saying out loud rather than hiding).

It goes through `DeployTarget`, so a **locked machine refuses it**: installing
packages as root is exactly what a lock is for. It is idempotent, so pressing it
on a machine that is fine is free.

It is deliberately **not part of a deploy**. A deploy that quietly installed a
package manager's worth of software the first time it ran would be doing
something nobody asked for on the worst possible day.

For a box that does not exist yet, `deploy/cloud-init-app.yaml` is the same
thing at creation time: docker from Docker's apt repository, `/guard` created,
keys-only SSH, and no application — because guard owns the compose file and
writes it on the first deploy.

## Output while it is happening

`docker compose pull` says nothing for a minute and then says a lot. So the SSH
runner streams (`remote.Runner.Stream`) and the deploy writes what it has so far
into the instance row about once a second — under the three the dashboard ticks
at, so the pane is never more than one tick behind.

There are two channels, and the layering is the point:

- **The row is the truth.** It is what a page reloading mid-deploy reads, what a
  second person sees, what is there tomorrow, and what a browser that never
  opened a stream falls back to. Written about once a second.
- **`GET /api/deploy/stream` is the fast path.** An event stream
  (`?run=<id>`, or `?node=<id>` for an install) carrying a frame per chunk of
  output, so a pull reads like a terminal instead of jumping once a second. A
  raw handler rather than an endpoint, because the typed layer answers with a
  value and this answers with a connection that stays open; `app.SSE` owns the
  wire format.

Nothing on the stream is authoritative, and that is what makes it safe to have
both. `internal/deploy/stream.go` sends **non-blocking and coalescing**: a
watcher that is behind gets the newest frame and misses the ones in between,
because every frame carries the whole output so far. The SSH reader must never
wait on a socket in somebody's browser — a deploy that stalled because a laptop
went to sleep with a tab open would be the worst bug this feature could have.
A dropped connection costs nothing: the browser reconnects on its own, and the
tick has the row either way. A frame marked `done` is the last one, so the page
closes the socket instead of holding one open for a finished deploy.

A frame's `done` is about the **run**, never a machine. A watcher closes its
connection when it hears it, so marking each machine done ended the stream at
the first one to finish and left the rest of a rolling deploy unwatched. The one
`done` frame is published after the run's final status is written, so a watcher
that reacts by re-reading the row gets the finished one — which is what makes
the Stop and Retry buttons settle the instant a run ends rather than on the next
tick.

There is a heartbeat every twenty seconds, because the interesting part of a
deploy is the two minutes where nothing is printed and every proxy in the world
closes an idle connection somewhere inside that.

### What the containers say

`compose up -d` returns the moment docker has started a process, which is when an
application that cannot start begins to say why. So guard goes on reading after
it. A machine's **Logs** are tabs: *Deploy* is what docker printed, and after it
is one per container of the project, the deployed one first. All of them, not
only the one that was deployed, because what is broken is as often the tunnel or
the database beside it.

- **Every two seconds**, from the line that says containers are being started
  until the health check settles (`internal/deploy/containers.go`): each
  container's state, exit code and restarts, and its last 200 lines or 16 KB.
  `logs -f` would say what was printed and not that the thing printing it has
  died and been started again.
- **On one login**, held open (`remote.Runner.Hold`). A login per reading is what
  `ufw limit ssh` exists to refuse, and the next thing refused would be the
  deploy.
- **What is wrong is said in words**: `app restarting after exit code 3, 4 times
  so far; tunnel stopped with exit code 1`. It is on the card while the health
  check is still going, beside what that check last heard, and it is added to the
  reason when the deploy fails. Restarts count from when guard began to look, so
  a proxy that was restarted twice last month is not blamed. A container that
  ended with a zero has finished, not failed.
- **It decides nothing.** Healthy is the health check and only that: an
  application that fell over twice and then answers is a deploy that worked.
- **No log line leaves guard.** The reason goes to the group's destination and
  names containers, states and exit codes; a log is where an application prints
  the password it could not log in with.

A container in trouble is the tab that opens, until somebody picks another. The
last reading stays on the run, so yesterday's failure still has its logs. The
list of runs leaves the lines out, because the page asks for its newest row every
three seconds; `GET /api/deploy/runs/{id}` has them, and opening a row reads it.
After a failure the reading stops: what is there is what was true when the health
check gave up.

A program that logs to a file rather than to its output has nothing here, and
neither does a container whose logging driver docker cannot read back.

**One framework fix went with this.** `mw.Coalesce` buffers a response to share
it between identical concurrent GETs, and an event stream has no end to buffer
up to — so on an instance with no sign-in (no cookie, no token) an `EventSource`
request was being recorded and the browser saw nothing until the stream closed,
which for SSE is never. `shareable` in howl-go now refuses `Accept:
text/event-stream`.

## How much history is kept

Fifty runs **per group** (`deployRunRetention`), trimmed at the moment a group
gains a run — which is the only moment its history can have grown too long. Per
group rather than overall, so a busy application cannot push a quiet one's
history out of the table.

An unfinished run is never pruned, whatever its age: a run still going, or still
waiting for somebody, is the one row that must not vanish from under the page
watching it.

The page shows ten at a time, each folded to one line: who, which tag, how it
ended, when. A run opens into its machines, their errors and their logs, because
that is a tall thing and a page of ten of them open is not a list. `GET /api/deploy/runs` takes `limit` and `offset` and answers with the
rows and the total, so the pager knows whether to enable a button without a
second request. The **active** runs are never paged: there are at most a handful,
and a pager over the thing somebody is watching would be absurd.

## Private registries

Guard's stored provider key is what **guard** uses to call the provider's API —
listing registries, repositories and tags for the wizard. It is not what the
*machine* uses to pull. A private image needs a `docker login` on the target
box; a public one needs nothing, which is why a Docker Hub image works with no
setup at all.

## Templates are versioned, and guard owns the file

Saving a template never overwrites. It writes the next version, and a run pins
the version it deployed — so "what did we actually deploy" is answerable months
later even if the template has moved on since.

The compose file lives **in guard**, not on the box. That is the opposite of how
a machine's environment works, and it buys one thing: the template travels in
the backup, so a replacement machine is provisioned by deploying to it rather
than by somebody remembering what was in `/srv` last year.

Guard still writes only what guard rendered. A deploy request carries a template
id and a tag — never file content — which is what stops this becoming a way to
run a chosen file on a chosen box. The directory is checked by
`model.ValidateDeployPath`: absolute, no traversal, nothing a shell would read,
and not one of the directories that would take the machine down with it.

## Locks, restarts and what is never resumed

One lock per machine, held in memory, taken for the whole run. A second deploy
at a machine already being deployed to **fails loud** — there is no queue,
because two people deploying different tags to one box is not something to
serialise.

In memory on purpose: a restart releases every lock, exactly like the
scheduler's `running` map. What a restart leaves in the database is made honest
at startup by `SweepDeployRuns` — machines mid-deploy become `interrupted`, ones
never reached become `skipped`, and the run becomes `interrupted`.

**Nothing is resumed.** Guard cannot know whether `compose up` finished, and a
resume that assumed either way would be guessing about somebody's production.
`current_tag` is untouched, so the dashboard keeps saying the last tag that
actually answered rather than the one that was on its way.

## Timeouts

`deploy.Timeout` is **ten minutes** for one machine's whole deploy — against the
two a pressed command gets and the thirty a scheduled dump gets. Pulling a fat
image over a slow link is a legitimately long thing to be doing, and the two
minutes a `remote.Runner` defaults to would have returned that as a spurious
failure.

A constant beside the code that reads it, like every other cadence in guard.

## What travels in a backup

`deploy_groups`, `deploy_group_nodes`, `deploy_templates` and `deploy_state` —
the configuration, and what each machine is running. `deploy_runs` and
`deploy_run_instances` do not: they are history about the instance that is gone,
the same reason `cluster_runs` stays behind.

## Endpoints

| | |
|---|---|
| `GET /api/deploy/groups` | groups with their machines |
| `POST /api/deploy/groups` | create or replace one, membership and all |
| `DELETE /api/deploy/groups/{id}` | remove one; the runs keep its name |
| `GET /api/deploy/templates` | newest version of each, with its history |
| `POST /api/deploy/templates` | write the next version |
| `GET /api/deploy/templates/{id}?version=` | one version, exactly as deployed |
| `DELETE /api/deploy/templates/{id}` | every version |
| `POST /api/deploy` | **start a run** — group, template version, tag, mode |
| `POST /api/deploy/resolve` | answer a stopped run: retry, skip, stop |
| `GET /api/deploy/runs?active=true` | what is going on now |
| `GET /api/deploy/runs/{id}` | one run, with a row per machine and what its containers printed |
| `GET /api/deploy/state?node_id=` | what one machine is running |

All admin. `POST /api/deploy` answers with the plan immediately rather than
holding the request open for a rolling deploy — a request that waited for five
machines would be a deploy that fails when somebody's laptop sleeps.
