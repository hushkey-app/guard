// What the assistant wrote, read as the few shapes it is allowed to write in.
//
// Pure, so that the rules can be written down as cases (answer_test.mjs) and
// because of what they are for: the words came from a model that has just been
// reading other people's log lines. Nothing here answers with markup. It answers
// with pieces, ask.js makes text nodes of them, and a link is only ever to a page
// of this guard, so there is no address an answer could carry something out to.

const pages = /^\/(logs|traces|metrics|views|checks|cluster(\/[\w-]+)?|deploys|analytics|registries|storage|secrets|settings(\/[\w-]+)?)?$/;

// pageLink is the address if it is a page here, and nothing if it is not.
export function pageLink(href) {
  // A browser reads /\example.com and //example.com as another site.
  if (!/^\/(?![/\\])/.test(href) || /[\\\s\u0000-\u001f]/.test(href)) return "";
  let url;
  try {
    url = new URL(href, "https://guard.invalid");
  } catch {
    return "";
  }
  return url.origin === "https://guard.invalid" && pages.test(url.pathname) ? url.pathname + url.search : "";
}

const inline = /`([^`]+)`|\*\*([^*]+(?:\*(?!\*)[^*]*)*)\*\*|!?\[([^\]]*)\]\(([^()\s]*(?:\([^()\s]*\)[^()\s]*)*)\)/g;

// spans is one line's worth of text, bold, code and links.
export function spans(line) {
  const out = [];
  let at = 0;
  const plain = (text) => { if (text) out.push({ kind: "text", text }); };
  for (const match of line.matchAll(inline)) {
    plain(line.slice(at, match.index));
    at = match.index + match[0].length;
    if (match[1] !== undefined) out.push({ kind: "code", text: match[1] });
    else if (match[2] !== undefined) out.push({ kind: "bold", spans: spans(match[2]) });
    else {
      const href = match[0].startsWith("!") ? "" : pageLink(match[4]);
      if (href) out.push({ kind: "link", text: match[3] || href, href });
      else plain(match[3]);
    }
  }
  plain(line.slice(at));
  return out;
}

// parseAnswer is the whole of it: paragraphs, lists and blocks of code. Anything
// else it was told not to write, a table or a heading, comes out as the text it is.
export function parseAnswer(source) {
  const blocks = [];
  let paragraph = [];
  const flush = () => {
    if (paragraph.length) blocks.push({ kind: "paragraph", spans: spans(paragraph.join(" ")) });
    paragraph = [];
  };
  const lines = String(source || "").replace(/\r\n?/g, "\n").split("\n");
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (/^\s*```/.test(line)) {
      flush();
      const code = [];
      while (++i < lines.length && !/^\s*```/.test(lines[i])) code.push(lines[i]);
      blocks.push({ kind: "code", text: code.join("\n") });
      continue;
    }
    const item = /^\s*(?:[-*•]|(\d{1,2})[.)])\s+(.*)$/.exec(line);
    if (item) {
      flush();
      const kind = item[1] ? "numbers" : "list";
      const last = blocks.at(-1);
      if (last?.kind === kind) last.items.push(spans(item[2]));
      else blocks.push({ kind, items: [spans(item[2])] });
      continue;
    }
    if (!line.trim()) { flush(); continue; }
    const heading = /^#{1,6}\s+(.*)$/.exec(line);
    if (heading) {
      flush();
      blocks.push({ kind: "paragraph", spans: [{ kind: "bold", spans: spans(heading[1]) }] });
      continue;
    }
    // A line indented under an item is the rest of that item.
    const last = blocks.at(-1);
    if (/^\s{2,}\S/.test(line) && !paragraph.length && (last?.kind === "list" || last?.kind === "numbers")) {
      last.items.at(-1).push({ kind: "text", text: " " }, ...spans(line.trim()));
      continue;
    }
    paragraph.push(line.trim());
  }
  flush();
  return blocks;
}

// notes reads the answer as it arrives: a line of JSON for each thing that
// happened (internal/assistant/http.go). A line that will not parse is dropped,
// because the one after it may be the answer.
export async function* notes(body) {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let rest = "";
  try {
    for (;;) {
      const { value, done } = await reader.read();
      rest += decoder.decode(value, { stream: !done });
      const lines = rest.split("\n");
      rest = done ? "" : lines.pop();
      for (const line of lines) {
        if (!line.trim()) continue;
        try { yield JSON.parse(line); } catch { /* half a line, from a connection that was cut */ }
      }
      if (done) return;
    }
  } finally {
    reader.cancel().catch(() => {});
  }
}

// turnsOf is the conversation as it is sent back. A question that got no answer
// is left out, and what was drafted goes with the answer it came with: "make that
// a bar chart" is about something the words on their own do not describe.
export function turnsOf(conversation, question) {
  const turns = [];
  for (const turn of conversation) {
    if (!turn.answer) continue;
    const drafted = turn.drafts.map((draft) => {
      const { id, name, panel, width, query, alert } = draft.view || {};
      const made = draft.view
        ? { id: id || undefined, name, panel, width, query, alert: alert && { when: alert.op, threshold: alert.threshold, for_minutes: alert.for_seconds / 60 } }
        : { alert: draft.says };
      return `[Drafted, ${draft.saved ? "and they saved it" : "not saved"}: ${JSON.stringify(made)}]`;
    });
    turns.push({ role: "user", text: turn.question }, { role: "assistant", text: [turn.answer, ...drafted].join("\n") });
  }
  turns.push({ role: "user", text: question });
  return turns;
}

// money is a sum the way somebody would say it. Most answers cost a fraction of a
// cent, and $0.00 reads as free.
export function money(dollars) {
  if (!dollars) return "$0.00";
  if (dollars < 0.01) return "less than a cent";
  return `$${dollars.toFixed(2)}`;
}
