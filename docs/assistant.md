# Asking guard, and letting an agent ask

Four ways to find out what the telemetry says, for somebody who does not know where
to look. Only the third costs anything:

| | What it is | Needs |
|---|---|---|
| **Worth a look** | What changed against the time before it, worked out by guard | nothing |
| **New panel** | Panels already filled in from what this guard receives | nothing |
| **Ask** | A question in somebody's own words, answered from the telemetry | an OpenAI key |
| **Agents** | The same tools over MCP, for Claude Code, Codex and others | a key guard makes |

All of it is on **Settings → Assistant** except the first two, which are simply
there: on the overview and the three signal pages, and behind **New panel** on
Views.

## Worth a look

`internal/telemetry/findings.go`, `GET /api/findings?range=1h`. It compares a
window (15m, 1h, 6h, 24h) with the one before it and names at most eight things:
a service whose requests started failing, error lines that were not there before, a
route that got slower, a service that went quiet, a metric that left the range it
moved in, and whatever a check, a machine or an alert rule already says is wrong.

- **No model is asked.** This hour against the last one is arithmetic. It should
  not cost anything, need a key, or be different the second time.
- **Nothing before is not "new".** A guard that was not listening yet has nothing
  to compare with, and says that.
- **Error lines are grouped by their shape**: numbers and ids are taken out, so
  "order 31376 timed out" and "order 42662 timed out" are one line counted twice.
  Panels and the tools can group by the same thing, as `message_shape`.
- **An answer is reused** for 20 seconds, or for fifty times as long as it took to
  work out, up to five minutes. It reads every event in both windows: a
  third of a second at eight thousand records an hour, three seconds for a day of
  them. So an overview somebody left open costs a small share of one processor
  however much arrives.

## New panel

`internal/telemetry/recipes.go`, `GET /api/views/recipes`. The panels somebody
would want, filled in with what has arrived: no route panels when nothing sends a
route, one for each of the metrics that report most. Pressing one opens the builder
with its chart drawn. **Add a starting set** saves the ones marked as starters that
are not there yet.

In the builder, **Requests** is not the same as the `traces` signal. A request is
one span its server made, and `traces` holds every step inside it as well, so
counting `traces` counts one page load forty times. "Requests" is stored as
`traces` with `kind eq SERVER`, and drawn back as the word.

## Ask

`internal/assistant`. `POST /api/assistant/ask` answers as lines of JSON while it
works: `step`, `draft`, `answer`, then `done` with what it cost.

The model is **GPT-6 Luna**, a constant beside the code that calls it. It chooses
tools, reads what they answer and writes a few sentences, which is not work for a
larger one.

- **It reads, and it drafts. It saves nothing.** A panel or an alert is a draft:
  guard runs it on the real telemetry, shows it, and a person presses the button.
  That is not an instruction in the prompt. The dashboard's half is not given the
  tools that save.
- **No tool reaches a machine, a deploy, a secret or a setting.** Log lines are
  written by strangers and some of them will contain instructions. The most one
  can do is make an answer wrong.
- **A member asks with a member's eyes.** The alert rules and the deploys are for
  admins on their own pages, so those tools are not offered to anybody else.
- **An argument a tool does not know is refused**, with the ones it does. Left out
  in silence, `"measure": "p95"` draws a panel called Slowest routes that ranks
  them by how often they are used.
- **The answer is text.** `answer.js` turns bold, code, lists and links into nodes,
  and a link that is not to a page of this guard is only its words. An image is
  never fetched: that is how a log line would send something out.
- **The conversation lives in the tab.** It is sent back with each question and
  guard keeps none of it.

### What leaves

The question, the page it was asked from, and what the tools answered: log lines,
requests, numbers. Only when somebody asks. Requests are sent with `store: false`,
which OpenAI documents as not keeping them for the API's own use; its abuse
monitoring logs are its own policy, up to 30 days.

`scrub.go` runs over the finished text of every tool's answer, so a tool added
later cannot forget it. It takes out passwords, tokens, cookies, keys, card
numbers, email addresses and the end of public IP addresses. **It knows shapes, not
meanings**: a customer's name in a log line goes with the line. The page says so in
those words.

### What it costs

Worked out from the tokens each answer reports and the prices in `openai.go`:
$0.10 for a million tokens read, $0.01 for the ones OpenAI had cached, $0.50 for a
million written. A question that looks four or five times is a fraction of a cent.

The month has a limit, $5 until somebody changes it, and it is checked before
**every call**, not only before every question. When it is reached guard asks
nothing more until the first of the month or until an admin raises it. The figure
is guard's own sum: the bill is OpenAI's.

The key is sealed like an SSH password, proved with one small question before it is
stored, and never comes back. It travels in a backup, sealed again with the
backup's passphrase if there is one. What was spent does not travel.

## Agents, over MCP

`/v1/mcp`, streamable HTTP. It is under `/v1/` because an agent cannot sign in with
Google. **Connect an agent** makes a key, shows it once and prints the line to
paste:

```bash
claude mcp add --transport http guard https://guard.example.com/v1/mcp \
  --header "Authorization: Bearer gak_…"
```

```bash
export GUARD_AGENT_KEY="gak_…"
codex mcp add guard --url https://guard.example.com/v1/mcp \
  --bearer-token-env-var GUARD_AGENT_KEY
```

OpenAI is not involved: the agent brings its own model, and what it reads goes to
whoever runs that model, scrubbed the same way.

| Tool | |
|---|---|
| `overview` | Worth a look, and one line for each service. Where to start |
| `fields` | Which services, metrics and attributes there are, and what they hold |
| `query` | Counts and measures: over time, ranked, one number, or how values spread |
| `search` | The records themselves |
| `trace` | One request, step by step, with its log lines |
| `list_panels`, `list_alerts`, `list_machines`, `recent_deploys` | What the pages show |
| `save_view`, `save_machine_alert` | Only for a key that may save |

- **A key is not `GUARD_TOKEN`.** That one opens every write endpoint, commands on
  the machines included. An agent key opens these tools and nothing else: `/v1/mcp`
  is the only door that looks one up, and it does not take `GUARD_TOKEN`.
- **Reading, or reading and saving, is decided when the key is made** and has no
  endpoint that changes it.
- **Only the hash is stored.** Unknown and revoked are one answer, and a revoked
  key stops on its next call.

`guard-vault mcp` ([secrets.md](secrets.md)) is a different server with a different
key: secrets, over stdio, from the other binary. Nothing here can read one.

## Changing it

- **A new tool** goes in `tools.go`: a name, a description a model can choose by, a
  schema, and a function. Both ways in have it at once. Say `Admin` if a page would,
  and `Writes` if it saves.
- **A field guard did not have before** needs nothing: the tools read
  `model.Columns` and the attributes that arrive.
- **What the pretend OpenAI in `ask_test.go` cannot prove** is how well the real
  model chooses. When an answer is wrong, the steps under it say what it looked at.
