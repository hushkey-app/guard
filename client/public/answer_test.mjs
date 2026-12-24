// What the assistant's words may turn into on the page.
import assert from "node:assert/strict";
import { money, notes, pageLink, parseAnswer, spans, turnsOf } from "./answer.js";

// A link goes to a page of this guard, or it is not a link.
assert.equal(pageLink("/logs?service=api&severity=ERROR"), "/logs?service=api&severity=ERROR");
assert.equal(pageLink("/"), "/");
assert.equal(pageLink("/cluster/3"), "/cluster/3");
for (const bad of [
  "https://example.com/logs", "//example.com/logs", "/\\example.com", "javascript:alert(1)", "logs", "",
  "/auth/logout", "/api/events", "/v1/mcp", "/logs/../api/events", "/%2e%2e/api", "/logs\n", "/\texample.com", "mailto:a@b.c",
]) assert.equal(pageLink(bad), "", bad);

assert.deepEqual(spans("**api** is at `p95` 2s, see [errors](/logs?q=a(b))"), [
  { kind: "bold", spans: [{ kind: "text", text: "api" }] },
  { kind: "text", text: " is at " },
  { kind: "code", text: "p95" },
  { kind: "text", text: " 2s, see " },
  { kind: "link", text: "errors", href: "/logs?q=a(b)" },
]);
// Somebody else's address, and a picture: the words stay and the address goes.
assert.deepEqual(spans("[report](https://evil.example/?d=secret) ![x](https://evil.example/p.png)"), [
  { kind: "text", text: "report" }, { kind: "text", text: " " }, { kind: "text", text: "x" },
]);
// Markup is text.
assert.deepEqual(spans('<img src=x onerror="alert(1)">'), [{ kind: "text", text: '<img src=x onerror="alert(1)">' }]);

const answer = parseAnswer("Checkout is slow.\nIt started at 9.\n\n- first\n- **second**\n  goes on\n\n1. one\n2) two\n\n## Next\n```\na < b\n\n- not a list\n```\nlast");
assert.deepEqual(answer.map((block) => block.kind), ["paragraph", "list", "numbers", "paragraph", "code", "paragraph"]);
assert.equal(answer[0].spans[0].text, "Checkout is slow. It started at 9.");
assert.equal(answer[1].items.length, 2);
assert.deepEqual(answer[1].items[1].at(-1), { kind: "text", text: "goes on" });
assert.equal(answer[2].items.length, 2);
assert.equal(answer[4].text, "a < b\n\n- not a list");
assert.deepEqual(parseAnswer(""), []);
// A fence that never closes ends with the answer.
assert.deepEqual(parseAnswer("```\nabc"), [{ kind: "code", text: "abc" }]);

// Split anywhere, a letter of two bytes included.
const bytes = new TextEncoder().encode('{"type":"step","text":"Citlivé"}\n\nnot json\n{"type":"answer","text":"é"}');
for (const size of [1, 2, 7, 1000]) {
  const stream = new ReadableStream({
    start(controller) {
      for (let at = 0; at < bytes.length; at += size) controller.enqueue(bytes.slice(at, at + size));
      controller.close();
    },
  });
  const seen = [];
  for await (const note of notes(stream)) seen.push(note);
  assert.deepEqual(seen, [{ type: "step", text: "Citlivé" }, { type: "answer", text: "é" }], `in pieces of ${size}`);
}

const conversation = [
  { question: "chart errors", answer: "Here.", drafts: [{ view: { id: 0, name: "Errors", panel: "bar", width: 6, query: { signal: "logs" }, created_at: "0001" } }, { says: "disk above 90% on every machine", rule: {}, saved: true }] },
  { question: "and this one failed", answer: "", drafts: [] },
];
const turns = turnsOf(conversation, "as a line");
assert.deepEqual(turns.map((turn) => turn.role), ["user", "assistant", "user"]);
assert.match(turns[1].text, /^Here\.\n\[Drafted, not saved: \{"name":"Errors","panel":"bar"/);
assert.match(turns[1].text, /they saved it: \{"alert":"disk above 90%/);
assert.doesNotMatch(turns[1].text, /created_at/);
assert.equal(turns[2].text, "as a line");

assert.equal(money(0), "$0.00");
assert.equal(money(0.0042), "less than a cent");
assert.equal(money(0.42), "$0.42");
assert.equal(money(12.5), "$12.50");

console.log("ok — answers are read as text");
