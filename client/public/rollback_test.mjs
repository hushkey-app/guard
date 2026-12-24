// When a row of the deploy history offers the way back, and to which machines.
import assert from "node:assert/strict";
import { machinesToGoBack } from "./rollback.js";

const at = (node_id, status = "healthy") => ({ node_id, status });
const run = (id, tag, instances, more = {}) => ({
  id, tag, template_version: 1, service_name: "api", instances,
  status: instances.every((instance) => instance.status === "healthy") ? "healthy" : "failed", ...more,
});
const nodes = [{ node_id: 1 }, { node_id: 2 }];
const proved = (states) => (id, service) => states[`${id}/${service}`];
const on = (tag, version = 1) => ({ current_tag: tag, current_version: version });

const old = run(1, "1.0", [at(1), at(2)]);
const now = run(2, "1.1", [at(1), at(2)]);
const settled = proved({ "1/api": on("1.1"), "2/api": on("1.1") });

assert.deepEqual(machinesToGoBack(old, { nodes, stateOf: settled, runs: [old, now] }), [1, 2], "an earlier version is the way back");
assert.deepEqual(machinesToGoBack(now, { nodes, stateOf: settled, runs: [old, now] }), [], "what is running is not");

// The clean-up removed the image since, so there is nothing to pull.
assert.deepEqual(machinesToGoBack({ ...old, image_gone: true }, { nodes, stateOf: settled, runs: [old, now] }), [], "a removed image is no way back");

// The rolling deploy that stopped at the first machine: that one is no longer on
// what guard last proved, and the second was never touched.
const failed = run(3, "1.2", [at(1, "failed"), at(2, "skipped")]);
assert.deepEqual(machinesToGoBack(failed, { nodes, stateOf: settled, runs: [old, now, failed] }), [], "a failed run is never the way back");
assert.deepEqual(machinesToGoBack(now, { nodes, stateOf: settled, runs: [failed, now, old] }), [1], "only the machine the failure touched");
const cut = run(3, "1.2", [at(1, "interrupted"), at(2, "pending")], { status: "cancelled" });
assert.deepEqual(machinesToGoBack(now, { nodes, stateOf: settled, runs: [old, now, cut] }), [1], "stopped by hand is not proved either");

// Tried again and healthy: the failure is over.
const again = run(4, "1.2", [at(1), at(2)]);
const moved = proved({ "1/api": on("1.2"), "2/api": on("1.2") });
assert.deepEqual(machinesToGoBack(again, { nodes, stateOf: moved, runs: [old, now, failed, again] }), []);
assert.deepEqual(machinesToGoBack(now, { nodes, stateOf: moved, runs: [old, now, failed, again] }), [1, 2]);

// The same tag under an edited compose file is a different deploy.
const edited = proved({ "1/api": on("1.1", 2), "2/api": on("1.1", 1) });
assert.deepEqual(machinesToGoBack(now, { nodes, stateOf: edited, runs: [now] }), [1]);

// Another service failing on the same machine says nothing about this one.
const worker = run(5, "9.0", [at(1, "failed")], { service_name: "worker" });
assert.deepEqual(machinesToGoBack(now, { nodes, stateOf: settled, runs: [now, worker] }), []);

// A machine that has left the group, and one this run never reached.
assert.deepEqual(machinesToGoBack(old, { nodes: [{ node_id: 2 }, { node_id: 3 }], stateOf: settled, runs: [old, now] }), [2]);

console.log("ok — the way back is offered where there is one");
