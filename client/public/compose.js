// Reading a compose file, in the browser, the way the server is about to.
//
// The template wizard says what guard made of the file while it is being typed:
// which image it deploys, which service, which variables nothing sets. The
// server decides all of it again when the template is saved, and its answer is
// the one that is stored, so everything here is a preview — but a preview that
// disagrees with the save is worse than none. Hence one list of cases,
// internal/telemetry/model/testdata/compose.json, that both this file and
// internal/telemetry/model/deploy.go are tested against.
//
// No DOM and no imports: it is the part of the page that can be asserted without
// a browser (compose_test.mjs).

const imageLine = /^[ \t]*image:[ \t]*["']?([^\s"']+)["']?[ \t]*$/;
const tagRef = /\$\{TAG(:-[^}]*)?\}|\$TAG\b/;
const serviceName = /^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/;

// The repositories the file tags with ${TAG}, each once.
export function taggedImages(compose) {
  const found = [];
  for (const line of (compose || "").split("\n")) {
    const reference = imageLine.exec(line)?.[1];
    if (!reference || !tagRef.test(reference)) continue;
    // The variable first, because ${TAG:-latest} has a colon of its own; then the
    // last colon after the last slash, because a registry with a port has one too.
    let base = reference.slice(0, reference.search(tagRef));
    const at = base.lastIndexOf(":");
    if (at > base.lastIndexOf("/")) base = base.slice(0, at);
    if (!found.includes(base)) found.push(base);
  }
  return found;
}

// The service a deploy is about: the one whose image carries ${TAG}.
export function taggedService(compose) {
  let inside = false;
  let indent = -1;
  let current = "";
  for (const line of (compose || "").split("\n")) {
    const trimmed = line.trim();
    if (!trimmed || trimmed.startsWith("#")) continue;
    const width = line.length - line.replace(/^[ \t]+/, "").length;
    if (width === 0) {
      inside = trimmed.startsWith("services:");
      indent = -1;
      current = "";
      continue;
    }
    if (!inside) continue;
    if (indent === -1) indent = width;
    if (width === indent) {
      const name = trimmed.includes(":") ? trimmed.slice(0, trimmed.indexOf(":")).trim() : "";
      current = serviceName.test(name) ? name : "";
      continue;
    }
    if (current && imageLine.test(line) && tagRef.test(line)) return current;
  }
  return "";
}

// Why a template with this file could not be deployed, or nothing.
export function composeProblem(compose) {
  if (!(compose || "").trim()) return "Paste the compose file, or start from the example.";
  const images = taggedImages(compose);
  if (!images.length) return "The file never uses ${TAG}, so deploying it would change nothing. Put it on the image: line.";
  if (images.length > 1) return `This tags more than one image (${images.join(", ")}). A template deploys one, so split it in two.`;
  return "";
}

// A template's name as the directory guard writes to.
export function slug(name) {
  return (name || "").trim().toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "");
}

// The declared variables that would reach nothing. Compose reads .env to fill in
// the compose file, not to fill the container's environment, so a name that
// appears nowhere in a file with no env_file: is a value nobody will ever see.
export function undelivered(compose, keys) {
  if (/^[ \t]*env_file[ \t]*:/m.test(compose || "")) return [];
  return keys.map((key) => key.trim()).filter((key) => key && key !== "TAG" && !(compose || "").includes(key));
}

// The variables the file asks for that nothing sets: ${NAME} with no default of
// its own. $$ is compose's way of writing a dollar sign, so what follows one is
// text for the container's shell.
export function unsetVariables(compose, keys) {
  const set = new Set(["TAG", ...keys.map((key) => key.trim())]);
  const found = [];
  for (const line of (compose || "").split("\n")) {
    const code = line.replace(/(^|\s)#.*$/, "");
    for (const match of code.matchAll(/\$\$|\$\{([A-Za-z_][A-Za-z0-9_]*)([^}]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)/g)) {
      const name = match[1] || match[3];
      if (!name || set.has(name) || found.includes(name)) continue;
      if (/^:?[-+]/.test(match[2] || "")) continue;
      found.push(name);
    }
  }
  return found;
}

// What a registry will accept as a tag.
export const validTag = (tag) => /^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$/.test(tag);

// Tags with the newest version first. The registry answers in alphabetical
// order, which puts 1.10 under 1.9 and what somebody came to deploy at the
// bottom. Versions compare as numbers, a release before its own candidates, and
// anything that is not a version — latest, a branch, a hash — goes after.
export function newestFirst(a, b) {
  const one = version(a);
  const two = version(b);
  if (one && two) {
    for (let i = 0; i < Math.max(one.numbers.length, two.numbers.length); i++) {
      const by = (two.numbers[i] ?? 0) - (one.numbers[i] ?? 0);
      if (by) return by;
    }
    if (!one.rest !== !two.rest) return one.rest ? 1 : -1;
    return two.rest.localeCompare(one.rest, "en", { numeric: true });
  }
  if (one || two) return one ? -1 : 1;
  return a.localeCompare(b, "en", { numeric: true });
}

function version(tag) {
  const match = /^v?(\d+(?:\.\d+)+|\d{1,8})((?:[-+._].*)?)$/.exec(tag);
  return match && { numbers: match[1].split(".").map(Number), rest: match[2] };
}

// The registry an image belongs to, among the ones guard holds an account for.
//
// Matched by the prefix the registry itself reports, so a template's image string
// is enough and no account id has to be stored beside it. Two things have to be
// exactly right, and both are silent when wrong: a registry is addressed by its
// id, and a repository by the full name the registry knows (acme/api) rather
// than the part after the URN.
export function registryFor(image, accounts) {
  const wanted = (image || "").toLowerCase();
  const [host, ...path] = wanted.split("/");
  const repo = path.join("/");
  const held = [];
  for (const { account, registries } of accounts || []) {
    for (const registry of registries || []) {
      // No scheme, no trailing slash, lower case: providers are not consistent
      // about the first two and a hostname does not care about the third.
      const prefix = String(registry.urn || "").replace(/^[a-z][a-z0-9+.-]*:\/\//i, "").replace(/\/+$/, "").toLowerCase();
      if (prefix) held.push(prefix);
      // A registry that reports no URN is still findable: an image is
      // host/registry/repository, so the segment after the host is its name.
      const owns = prefix ? wanted.startsWith(`${prefix}/`) : Boolean(host) && path[0] === String(registry.name || "").toLowerCase();
      if (owns) return { account: account.id, registry: registry.id, repo, held };
    }
  }
  return { held };
}
