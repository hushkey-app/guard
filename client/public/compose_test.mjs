// What the template wizard says about a compose file, held to the same cases as
// the server that is about to read it (internal/telemetry/model/deploy_compose_test.go).
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { composeProblem, newestFirst, publishedPort, registryFor, slug, taggedImages, taggedService, undelivered, unsetVariables, validTag } from "./compose.js";

const cases = JSON.parse(await readFile(new URL("../../internal/telemetry/model/testdata/compose.json", import.meta.url), "utf8"));
assert.ok(cases.length > 0);
for (const c of cases) {
  assert.deepEqual(taggedImages(c.compose), c.images, `${c.name}: images`);
  assert.equal(taggedService(c.compose), c.service, `${c.name}: service`);
  assert.deepEqual(undelivered(c.compose, c.vars), c.undelivered, `${c.name}: undelivered`);
  assert.equal(composeProblem(c.compose) === "", c.images.length === 1, `${c.name}: whether it can be deployed`);
}
assert.notEqual(composeProblem("  \n"), "");

// The directory is a path on somebody's machine: the same answer as model.Slug.
assert.equal(slug("  Pack API (staging) "), "pack-api-staging");
assert.equal(slug("***"), "");

const asks = "x: ${REDIS_URL}\ny: ${PORT:-80}\nz: $HOST\n# ${COMMENTED}\nw: $${SHELL_VAR} ${TAG}\nv: ${MUST:?say}\n";
assert.deepEqual(unsetVariables(asks, []), ["REDIS_URL", "HOST", "MUST"]);
assert.deepEqual(unsetVariables(asks, ["REDIS_URL", " HOST "]), ["MUST"]);

assert.deepEqual(
  ["1.9.0", "latest", "1.10.0-rc.2", "v1.10.0", "1.10.0-rc.10", "main", "1.9"].sort(newestFirst),
  ["v1.10.0", "1.10.0-rc.10", "1.10.0-rc.2", "1.9.0", "1.9", "latest", "main"],
);
assert.ok(validTag("1.4.2") && validTag("_x"));
assert.ok(!validTag("") && !validTag("-x") && !validTag("a b") && !validTag("a\nb"));

const accounts = [
  { account: { id: 7 }, registries: [{ id: "r1", name: "acme", urn: "https://Registry.example.com/acme/" }] },
  { account: { id: 8 }, registries: [{ id: "r2", name: "bare" }] },
];
assert.deepEqual(registryFor("registry.example.com/acme/api", accounts), { account: 7, registry: "r1", repo: "acme/api", held: ["registry.example.com/acme"] });
assert.equal(registryFor("other.example.com/bare/web", accounts).registry, "r2");
// A prefix of a name is not the name.
assert.equal(registryFor("registry.example.com/acme-two/api", accounts).registry, undefined);
assert.deepEqual(registryFor("caddy", accounts).held, ["registry.example.com/acme"]);

console.log("ok — compose.js reads a compose file the way the server does");

// The port the health check is filled in with: the tagged service's, on the host.
const published = (ports) => `services:\n  db:\n    image: postgres\n    ports:\n      - "5432:5432"\n  app:\n    image: r/app:\${TAG}\n${ports}  worker:\n    image: r/app:\${TAG}\n`;
assert.equal(publishedPort(published(`    ports:\n      - "9000:8000"\n`)), "9000");
assert.equal(publishedPort(published(`    ports:\n    - 0.0.0.0:9000:8000/tcp\n`)), "9000");
assert.equal(publishedPort(published(`    ports:\n      - target: 8000\n        published: "9000"\n`)), "9000");
// Loopback first is skipped: nothing outside the box can ask it.
assert.equal(publishedPort(published(`    ports:\n      - "127.0.0.1:7000:8000"\n      - "9000:8000"\n`)), "9000");
// A container port alone is published wherever docker likes, and the database's
// port is not the application's.
assert.equal(publishedPort(published(`    ports:\n      - "8000"\n`)), "");
assert.equal(publishedPort(published(`    environment:\n      PORT: "9000"\n`)), "");
assert.equal(publishedPort(published(`    ports:\n      - "\${PORT:-9000}:8000"\n`)), "");
