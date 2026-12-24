// Which machines a deploy in the history is a way back for.
//
// Rollback is offered in one place, on a row of the history, because that is
// where the thing being gone back to is: a tag and a template version that
// answered their health check together, on a day somebody can see the date of. A
// run that failed is not one of those. It never became what a machine runs, so
// it offers another try and its log, and the way back is the row underneath it.
//
// Pure, and in a file of its own, because the answer is not obvious and is held
// to its cases in rollback_test.mjs.

// A machine a run never got to is not one it changed.
const touched = (instance) => instance.status !== "pending" && instance.status !== "skipped";

// The newest of these runs that did something to this machine's copy of this
// service. Two services on one machine are two containers, and a failure of one
// says nothing about the other.
export function lastToTouch(nodeID, service, runs) {
  let last = null;
  for (const run of runs) {
    if (run.service_name !== service || (last && last.run.id >= run.id)) continue;
    const instance = (run.instances || []).find((other) => other.node_id === nodeID);
    if (instance && touched(instance)) last = { run, instance };
  }
  return last;
}

// machinesToGoBack answers with the ids of the machines going back to this run
// would change, and an empty list is why its row has no icon.
//
//   nodes    the group's machines now, that a deploy may reach
//   stateOf  what guard last proved on a machine: (nodeID, service) -> state
//   runs     every other run known about, in any order
//
// A machine already on this tag and version is left out, with one exception. A
// deploy that failed there afterwards replaced the container without proving
// what it put in its place, so what guard last proved is not what is running.
//
// A run whose image the registry clean-up has removed is a way back to nothing:
// the machine would be told to pull an image that is no longer anywhere.
export function machinesToGoBack(run, { nodes, stateOf, runs }) {
  if (run.status !== "healthy" || run.image_gone) return [];
  const proved = new Set((run.instances || []).filter((instance) => instance.status === "healthy").map((instance) => instance.node_id));
  return nodes.map((node) => node.node_id).filter((id) => {
    if (!proved.has(id)) return false;
    const last = lastToTouch(id, run.service_name, runs);
    if (last && last.run.id > run.id && last.instance.status !== "healthy") return true;
    const now = stateOf(id, run.service_name);
    return !now || now.current_tag !== run.tag || now.current_version !== run.template_version;
  });
}
