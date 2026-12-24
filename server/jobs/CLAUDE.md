# server/jobs — the background jobs

**Scoped gate:** `make jobs && go build ./... && go test ./server/jobs/... ./internal/retention/`

`make jobs` regenerates `server/jobs/jobs_gen.go`, which is never hand-edited.
Forgetting it is a job that exists in a file and never runs.

- One job per `*.job.go`: `var Name = jobs.Define(jobs.Spec[Data]{...})`.
  `registries/` is the example: a cheap tick that emits, and a job per registry
  that works and carries the retries.
- **The work is a package under `internal/`** that knows nothing about queues,
  and the handler is three lines that call it. That is what lets the same plan
  answer the wizard's review.
- **The payload is the job's identity**: the same payload is the same job. So it
  is an id and nothing else, and the row is read when the job runs.
- `Queue` and the other fields of a Spec are literals; the generator reads the
  source and prints "default" for a constant.
- The queue is **in memory** (`main.go`). A restart forgets what was waiting, so
  a job has to be one the next tick would find again. What it did belongs in
  guard's database.
- A handler slower than the queue's `VisibilityTimeout` is handed out twice.
- Dependencies come through `state.Get[T](c.Context())`, put there in `main.go`.

A loop that asks a question every few seconds and has nothing to retry stays a
loop (the prober, the scheduler, the watchdog). A job is for work that takes
minutes, talks to somebody else's API, and is worth trying again.

The queue's own page is `/admin/jobs/`, admin only, linked from Settings, Info.
