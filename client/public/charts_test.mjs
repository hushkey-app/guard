// The sentence under a panel's name, and the colours that tell its lines apart.
import assert from "node:assert/strict";
import { colourFor, coloursFor, palette } from "./core.js";
import { describe } from "./charts.js";

const server = { field: "kind", op: "eq", value: "SERVER" };
const failed = { field: "severity", op: "contains", value: "error" };
for (const [panel, query, said] of [
  ["timeseries", { signal: "traces", agg: "count", group_by: "service", range: "24h", filters: [server] }, "Number of requests by service, last 24h"],
  ["timeseries", { signal: "traces", agg: "count", range: "1h" }, "Number of steps of requests, last 1h"],
  ["bar", { signal: "traces", agg: "p95", value: "duration_ms", group_by: "attr:http.route", filters: [server, failed] }, "P95 of how long requests took by http.route, where status contains error"],
  ["timeseries", { signal: "metrics", agg: "avg", value: "value", filters: [{ field: "name", op: "eq", value: "queue.depth" }], range: "all" }, "Average of queue.depth, all that is kept"],
  ["histogram", { signal: "traces", agg: "count", value: "duration_ms", filters: [server] }, "Spread of how long requests took"],
  ["bar", { signal: "logs", agg: "count", filters: [failed, failed, failed] }, "Number of log lines, 3 conditions"],
  ["bar", { signal: "logs", agg: "count", group_by: "message_shape" }, "Number of log lines by message"],
  ["waterfall", { signal: "traces", order: "slowest" }, "The slowest request"],
]) assert.equal(describe(query, panel), said);

// A name on its own keeps its colour in every chart. Two that would share one in
// the same chart do not, whichever arrives first.
assert.equal(coloursFor(["api"]).get("api"), colourFor("api"));
assert.equal(colourFor("/checkout"), colourFor("/health"));
const colours = coloursFor(["/health", "/checkout", "/health"]);
assert.notEqual(colours.get("/checkout"), colours.get("/health"));
assert.deepEqual([...coloursFor(["/checkout", "/health"])], [...colours]);
// Eight are all different, and a ninth still gets one.
const many = Array.from({ length: 9 }, (_, i) => `service-${i}`);
assert.equal(new Set(coloursFor(many.slice(0, 8)).values()).size, 8);
assert.ok([...coloursFor(many).values()].every((colour) => palette.includes(colour)));
assert.ok(palette.includes(coloursFor([""]).get("")));

console.log("ok — panels are described, and their lines told apart");
