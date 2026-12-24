// The renderers.
//
// Every function here takes a host element and a Frame — the generic result
// layout the Go compiler produces (see internal/telemetry/model/view.go) — and
// draws into it. None of them knows what a view is, what SQL ran, or how the
// data was fetched, which is what makes adding a panel that reads an existing
// shape a matter of adding one function to `renderers` below.
//
// Everything is hand-drawn SVG. That is not stubbornness: the whole file is
// smaller than a charting library's stylesheet, it inherits the theme through
// currentColor and the cn-* tokens instead of fighting it, and it has no
// opinion about the DOM around it. The one rule is that a colour or a size
// computed at runtime goes in an inline style, never in a class name — Tailwind
// only emits classes it can see as literal strings.

import { axisTimeText, colourFor, coloursFor, compact, duration, el, niceScale, number, palette, svg, text, withUnit } from "./core.js";

// The map's canvas, and what a chart falls back on when its box has no size yet.
const WIDTH = 960;
const HEIGHT = 320;
const PAD = { left: 56, right: 16, top: 14, bottom: 28 };

// Public-IP locations are looked up only when a map is actually drawn, then
// kept for the life of the tab. A live dashboard refreshes every few seconds;
// without this cache it would turn one dot into hundreds of identical network
// calls and exhaust the geolocation service's daily allowance.
const ipLocationCache = new Map();

// Which body template a panel needs. The chart shapes all draw into one SVG
// host; the rest are markup with slots, declared in client/ui/components.
export function bodyKind(panel) {
  if (panel === "stat") return "stat";
  if (panel === "gauge") return "gauge";
  if (panel === "bar_gauge") return "bar_gauge";
  if (panel === "waterfall") return "waterfall";
  return "chart";
}

// draw renders a frame and returns the legend entries the caller should show.
// An unknown panel is a bug rather than a user error, so it says so in place
// instead of silently drawing nothing.
export function draw(host, frame, options = {}) {
  const render = renderers[frame.panel];
  if (!render) {
    host.replaceChildren(note(`No renderer for "${frame.panel}".`));
    return [];
  }
  if (!frame.rows?.length) {
    // The server explains empty results when it can — an empty store, a filter
    // that matches nothing, data that is simply older than the window. Prefer
    // its sentence to ours, which knows none of that.
    host.replaceChildren(note(frame.notes?.join(" ") || options.emptyMessage || "Nothing matched this window."));
    return [];
  }
  return render(host, frame, options) || [];
}

function note(message) {
  return el("div", "grid h-full min-h-40 place-items-center px-4 text-center text-sm text-muted-foreground", message);
}

// ---------------------------------------------------------------------------
// Plot furniture
// ---------------------------------------------------------------------------

function plot(host, description) {
  // The canvas is as wide as the box, so an 11px label is 11px in a third of the
  // page as well as across all of it. On one fixed canvas it was 960 units
  // squeezed into 350 pixels, and its labels were four. The height follows the
  // width and never the box: a card is as tall as its chart, and a chart as tall
  // as its card would only ever grow.
  const width = Math.max(300, Math.min(1600, Math.round(host.clientWidth) || WIDTH));
  const height = Math.round(Math.max(224, Math.min(400, width / 3)));
  // No preserveAspectRatio override: the viewBox keeps its ratio and the
  // drawing scales to fit. Stretching it to the host would be closer to a
  // "fills the box" ideal and would also turn every circle into an ellipse and
  // every label into condensed type, which is a worse trade than some unused
  // vertical space.
  const root = svg("svg", {
    viewBox: `0 0 ${width} ${height}`,
    class: "h-full w-full overflow-visible",
    role: "img",
    "aria-label": description,
  });
  host.replaceChildren(root);
  return {
    root,
    left: PAD.left,
    right: width - PAD.right,
    top: PAD.top,
    bottom: height - PAD.bottom,
    width: width - PAD.left - PAD.right,
    height: height - PAD.top - PAD.bottom,
  };
}

function label(x, y, value, anchor = "middle", extra = "") {
  const node = svg("text", {
    x, y,
    "text-anchor": anchor,
    class: `fill-muted-foreground text-xs ${extra}`,
    style: "font-size:11px",
  });
  node.appendChild(text(value));
  return node;
}

// How a frame's numbers are written on an axis: durations as durations, and
// everything else compacted. One function so a renderer cannot forget.
function axisFormat(frame) {
  return frame?.unit === "ms" ? duration : compact;
}

function yAxis(area, scale, format = compact) {
  const nodes = [];
  const ticks = Math.round((scale.max - scale.min) / scale.step);
  for (let i = 0; i <= ticks; i++) {
    const value = scale.min + i * scale.step;
    const y = area.bottom - ((value - scale.min) / (scale.max - scale.min)) * area.height;
    nodes.push(svg("line", { x1: area.left, x2: area.right, y1: y, y2: y, stroke: "currentColor", class: "text-border" }));
    nodes.push(label(area.left - 8, y + 4, format(value), "end"));
  }
  return nodes;
}

function xTimeAxis(area, minX, maxX) {
  const nodes = [];
  const span = maxX - minX;
  // As many as there is room to read. A time takes about sixty pixels.
  const count = Math.max(1, Math.min(4, Math.floor(area.width / 90)));
  for (let i = 0; i <= count; i++) {
    const value = minX + (span * i) / count;
    const x = area.left + (area.width * i) / count;
    nodes.push(label(x, area.bottom + 18, axisTimeText(value, span), i === 0 ? "start" : i === count ? "end" : "middle"));
  }
  return nodes;
}

// ---------------------------------------------------------------------------
// Marks: hover and click
// ---------------------------------------------------------------------------
//
// Every drawn thing goes through mark(). It carries what the thing means — a
// title, a few labelled rows — and what it stands for: either one event, or a
// selection describing which slice of the query it summarises.
//
// This replaced <title> children, which are free and accessible but appear
// after a second's delay, cannot be styled, and cannot say "217 events · click
// to list them". The <title> stays for anything a pointer never reaches.

let tip;

function tooltipLayer() {
  if (!tip) tip = document.querySelector("[data-chart-tooltip]");
  return tip;
}

function showTip(event, datum) {
  const layer = tooltipLayer();
  if (!layer) return;
  layer.querySelector("[data-tooltip-title]").textContent = datum.title || "";
  const body = layer.querySelector("[data-tooltip-rows]");
  body.replaceChildren(...(datum.rows || []).map(([label, value]) => {
    const row = el("div", "flex items-baseline justify-between gap-4");
    row.append(el("span", "text-muted-foreground", label), el("span", "font-mono tabular-nums", value));
    return row;
  }));
  const hint = layer.querySelector("[data-tooltip-hint]");
  hint.textContent = datum.hint || "";
  hint.classList.toggle("hidden", !datum.hint);
  layer.classList.remove("hidden");
  // An open sheet is in the browser's top layer, above everything whatever its
  // z-index. A chart drawn in one takes the tooltip in there with it.
  const home = event.target.closest?.("dialog[open]") || document.body;
  if (layer.parentNode !== home) home.appendChild(layer);
  moveTip(event);
}

function moveTip(event) {
  const layer = tooltipLayer();
  if (!layer || layer.classList.contains("hidden")) return;
  const box = layer.getBoundingClientRect();
  const pad = 14;
  // Flip rather than clamp: a tooltip pinned to the edge covers the mark that
  // opened it, which is the one thing the reader is trying to look at.
  const x = event.clientX + pad + box.width > window.innerWidth ? event.clientX - pad - box.width : event.clientX + pad;
  const y = event.clientY + pad + box.height > window.innerHeight ? event.clientY - pad - box.height : event.clientY + pad;
  layer.style.transform = `translate(${Math.max(4, x)}px, ${Math.max(4, y)}px)`;
}

export function hideTip() {
  tooltipLayer()?.classList.add("hidden");
}

// mark wires one drawn element. datum:
//
//	{ title, rows: [[label, value]], eventId, selection, hint }
//
// eventId opens that event directly — the mark is one event. selection opens
// the list of events the mark summarises. Neither means hover only.
function mark(node, datum, options = {}) {
  const clickable = (datum.eventId && options.onEvent) || (datum.selection && options.onSelect);
  if (clickable) {
    node.classList.add("cursor-pointer");
    node.addEventListener("click", (event) => {
      event.stopPropagation();
      hideTip();
      if (datum.eventId && options.onEvent) options.onEvent(datum.eventId);
      else options.onSelect(datum.selection, datum);
    });
    datum = { ...datum, hint: datum.hint ?? (datum.eventId ? "Click to open this event" : "Click to list these events") };
  }
  node.addEventListener("pointerenter", (event) => showTip(event, datum));
  node.addEventListener("pointermove", moveTip);
  node.addEventListener("pointerleave", hideTip);
  // Kept for pointerless readers and for the accessibility tree, which the
  // hover layer is invisible to.
  const title = svg("title");
  title.appendChild(text([datum.title, ...(datum.rows || []).map(([l, v]) => `${l}: ${v}`)].filter(Boolean).join(" · ")));
  node.appendChild(title);
  return node;
}

// The width of one time bucket, read back from the buckets themselves. The
// compiler knows it exactly; the frame does not carry it, and the difference
// between two adjacent buckets is the same number.
function stepOf(times) {
  if (times.length < 2) return 0;
  let step = Infinity;
  for (let i = 1; i < times.length; i++) step = Math.min(step, times[i] - times[i - 1]);
  return Number.isFinite(step) ? step : 0;
}

// A time selection covering the bucket that starts at `at`.
function bucketSelection(at, step, series) {
  const selection = { from: new Date(at).toISOString(), to: new Date(at + (step || 60_000)).toISOString() };
  if (series !== undefined && series !== null) {
    selection.series = series;
    selection.has_series = true;
  }
  return selection;
}

// Series in a frame arrive as flat rows. Every time-shaped renderer wants them
// grouped, in a stable order, with one colour each.
function seriesFrom(frame) {
  const keys = frame.series?.length ? frame.series : [...new Set(frame.rows.map((row) => row[1]))];
  const colours = coloursFor(keys);
  const byKey = new Map(keys.map((key, index) => [key, { key, index, colour: colours.get(key), points: [] }]));
  for (const [time, key, value] of frame.rows) {
    const series = byKey.get(key);
    if (series) series.points.push({ x: new Date(time).getTime(), y: value });
  }
  for (const series of byKey.values()) series.points.sort((a, b) => a.x - b.x);
  return [...byKey.values()];
}

function extent(values) {
  return [Math.min(...values), Math.max(...values)];
}

function legendFor(series) {
  return series.map((item) => ({ colour: item.colour, label: item.key || "all" }));
}

// ---------------------------------------------------------------------------
// Time series
// ---------------------------------------------------------------------------

function renderTimeseries(host, frame, options = {}) {
  const series = seriesFrom(frame);
  const points = series.flatMap((item) => item.points);
  if (!points.length) return [];
  const [minX, maxX] = extent(points.map((p) => p.x));
  const step = stepOf([...new Set(points.map((p) => p.x))].sort((a, b) => a - b));
  const scale = niceScale(...extent(points.map((p) => p.y)));
  const area = plot(host, "Time series");
  const x = (value) => (maxX === minX ? area.left + area.width / 2 : area.left + ((value - minX) / (maxX - minX)) * area.width);
  const y = (value) => area.bottom - ((value - scale.min) / (scale.max - scale.min)) * area.height;

  area.root.append(...yAxis(area, scale, axisFormat(frame)), ...xTimeAxis(area, minX, maxX));
  for (const item of series) {
    if (!item.points.length) continue;
    area.root.appendChild(svg("polyline", {
      fill: "none",
      stroke: item.colour,
      "stroke-width": 2,
      "stroke-linejoin": "round",
      "stroke-linecap": "round",
      "vector-effect": "non-scaling-stroke",
      points: item.points.map((p) => `${x(p.x)},${y(p.y)}`).join(" "),
    }));
    for (const point of item.points) {
      // Dots stop being helpful once they merge into the line, but the target
      // has to stay: an invisible circle keeps every point hoverable and
      // clickable at a size a pointer can actually hit.
      if (item.points.length <= 60) {
        area.root.appendChild(svg("circle", { cx: x(point.x), cy: y(point.y), r: 2.5, fill: item.colour }));
      }
      area.root.appendChild(mark(svg("circle", { cx: x(point.x), cy: y(point.y), r: 7, fill: "transparent" }), {
        title: item.key || "All events",
        rows: [
          [measureLabel(options), withUnit(point.y, frame.unit)],
          ["at", new Date(point.x).toLocaleString()],
        ],
        selection: bucketSelection(point.x, step, item.key || undefined),
      }, options));
    }
  }
  return legendFor(series);
}

// What the measured number is, in the words the panel was built with. The
// frame does not carry the query — it is a result, not a request — so this
// reads the view the caller is drawing.
function measureLabel(options = {}) {
  // A frame whose series are themselves the measure — one line of page views
  // beside one of sessions — is not a view, has no query, and would otherwise
  // read "events: 8" under a line counting sessions. The caller names it.
  if (options.measure) return options.measure;
  const query = options.view?.query || {};
  const agg = query.agg || "count";
  return agg === "count" ? "events" : `${agg} ${fieldLabel(query.value)}`.trim();
}

function renderBarTimeseries(host, frame, options = {}) {
  const series = seriesFrom(frame);
  const buckets = [...new Set(frame.rows.map((row) => new Date(row[0]).getTime()))].sort((a, b) => a - b);
  const points = series.flatMap((item) => item.points);
  if (!points.length || !buckets.length) return [];
  const scale = niceScale(0, Math.max(...points.map((p) => p.y)));
  const area = plot(host, "Bar time series");
  const slot = area.width / buckets.length;
  const barWidth = Math.max(1, (slot * 0.8) / series.length);
  const y = (value) => area.bottom - ((value - scale.min) / (scale.max - scale.min)) * area.height;

  area.root.append(...yAxis(area, scale, axisFormat(frame)), ...xTimeAxis(area, buckets[0], buckets.at(-1)));
  series.forEach((item, index) => {
    for (const point of item.points) {
      const slotIndex = buckets.indexOf(point.x);
      if (slotIndex < 0) continue;
      const x = area.left + slotIndex * slot + slot * 0.1 + index * barWidth;
      area.root.appendChild(mark(svg("rect", {
        x, y: y(point.y), width: barWidth, height: Math.max(0, area.bottom - y(point.y)),
        fill: item.colour, rx: 1,
      }), {
        title: item.key || "All events",
        rows: [[measureLabel(options), withUnit(point.y, frame.unit)], ["at", new Date(point.x).toLocaleString()]],
        selection: bucketSelection(point.x, stepOf(buckets), item.key || undefined),
      }, options));
    }
  });
  return legendFor(series);
}

// A state timeline is one lane per series, with runs of equal value merged into
// a single block. Merging is the point: twelve identical adjacent buckets are
// one state that lasted twelve buckets, and drawing them separately hides
// exactly the transition you opened the panel to find.
function renderStateTimeline(host, frame, options = {}) {
  const series = seriesFrom(frame);
  const points = series.flatMap((item) => item.points);
  if (!points.length) return [];
  const [minX, maxX] = extent(points.map((p) => p.x));
  const step = stepOf([...new Set(points.map((p) => p.x))].sort((a, b) => a - b));
  const area = plot(host, "State timeline");
  const laneHeight = Math.min(34, area.height / Math.max(series.length, 1));
  const x = (value) => (maxX === minX ? area.left : area.left + ((value - minX) / (maxX - minX)) * area.width);

  series.forEach((item, index) => {
    const top = area.top + index * laneHeight;
    area.root.appendChild(label(area.left - 8, top + laneHeight / 2 + 4, truncate(item.key || "all", 14), "end"));
    let run = null;
    const flush = (endX, endAt) => {
      if (!run) return;
      const left = x(run.from);
      area.root.appendChild(mark(svg("rect", {
        x: left, y: top + 3, width: Math.max(2, endX - left), height: laneHeight - 6,
        fill: colourFor(String(run.value)), rx: 3, opacity: 0.85,
      }), {
        title: item.key || "All events",
        rows: [
          [measureLabel(options), withUnit(run.value, frame.unit)],
          ["from", new Date(run.from).toLocaleString()],
          ["until", new Date(endAt).toLocaleTimeString()],
        ],
        // A run is many buckets that read the same, so its selection is the
        // whole run rather than the bucket the pointer happened to be over.
        selection: {
          from: new Date(run.from).toISOString(),
          to: new Date(endAt).toISOString(),
          ...(item.key ? { series: item.key, has_series: true } : {}),
        },
      }, options));
      run = null;
    };
    for (const point of item.points) {
      if (run && run.value === point.y) continue;
      flush(x(point.x), point.x);
      run = { value: point.y, from: point.x };
    }
    flush(area.right, maxX + (step || 60_000));
  });
  area.root.append(...xTimeAxis(area, minX, maxX));
  return [];
}

// Status history keeps every bucket as its own block — the opposite choice from
// the state timeline, and the right one for a periodic check, where "reported
// twelve times" and "reported once and stayed" are different facts.
function renderStatusHistory(host, frame, options = {}) {
  const series = seriesFrom(frame);
  const buckets = [...new Set(frame.rows.map((row) => new Date(row[0]).getTime()))].sort((a, b) => a - b);
  if (!series.length || !buckets.length) return [];
  const values = frame.rows.map((row) => row[2]);
  const [low, high] = extent(values);
  const area = plot(host, "Status history");
  const laneHeight = Math.min(30, area.height / series.length);
  const slot = area.width / buckets.length;

  series.forEach((item, index) => {
    const top = area.top + index * laneHeight;
    area.root.appendChild(label(area.left - 8, top + laneHeight / 2 + 4, truncate(item.key || "all", 14), "end"));
    for (const point of item.points) {
      const slotIndex = buckets.indexOf(point.x);
      if (slotIndex < 0) continue;
      area.root.appendChild(mark(svg("rect", {
        x: area.left + slotIndex * slot + 1, y: top + 3,
        width: Math.max(2, slot - 2), height: laneHeight - 6,
        fill: item.colour, rx: 2,
        opacity: high === low ? 0.85 : 0.35 + 0.6 * ((point.y - low) / (high - low)),
      }), {
        title: item.key || "All events",
        rows: [[measureLabel(options), withUnit(point.y, frame.unit)], ["at", new Date(point.x).toLocaleString()]],
        selection: bucketSelection(point.x, stepOf(buckets), item.key || undefined),
      }, options));
    }
  });
  area.root.append(...xTimeAxis(area, buckets[0], buckets.at(-1)));
  return legendFor(series);
}

// ---------------------------------------------------------------------------
// Categorical
// ---------------------------------------------------------------------------

// Horizontal, because the labels are route templates and service names. A
// vertical bar chart of "/api/v1/publishers/{id}/properties" is a chart of
// rotated text with some bars behind it.
function renderBar(host, frame, options = {}) {
  const rows = frame.rows;
  const max = Math.max(...rows.map((row) => row[1]), 0) || 1;
  const total = rows.reduce((sum, row) => sum + row[1], 0) || 1;
  const area = plot(host, "Bar chart");
  const rowHeight = Math.min(30, (area.height + PAD.bottom) / rows.length);
  const labelWidth = Math.min(150, Math.round(area.right * 0.4));
  // Room for the longest bar's own figure after the end of it.
  const longest = area.right - labelWidth - 44;

  rows.forEach(([category, value], index) => {
    const top = area.top + index * rowHeight;
    const width = Math.max(2, (value / max) * longest);
    area.root.appendChild(label(labelWidth - 8, top + rowHeight / 2 + 4, truncate(String(category), Math.floor((labelWidth - 12) / 6.2)), "end"));
    // The hit area is the whole row, not just the drawn bar: a category with
    // two events has a bar four pixels wide, and that is exactly the row
    // someone wants to click.
    area.root.appendChild(mark(svg("rect", {
      x: labelWidth, y: top, width: area.right - labelWidth, height: rowHeight, fill: "transparent",
    }), {
      title: String(category),
      rows: [[measureLabel(options), withUnit(value, frame.unit)], ["share", `${((value / total) * 100).toFixed(1)}%`]],
      selection: { series: String(category), has_series: true },
    }, options));
    area.root.appendChild(svg("rect", {
      x: labelWidth, y: top + 3, width, height: Math.max(4, rowHeight - 8),
      fill: colourFor(String(category), index), rx: 3, "pointer-events": "none",
    }));
    area.root.appendChild(label(labelWidth + width + 6, top + rowHeight / 2 + 4, withUnit(value, frame.unit), "start", "fill-foreground"));
  });
  return [];
}

function renderPie(host, frame, options = {}) {
  const rows = frame.rows;
  const total = rows.reduce((sum, row) => sum + row[1], 0);
  if (!total) return [];
  const size = 300;
  const root = svg("svg", { viewBox: `0 0 ${size} ${size}`, class: "h-full w-full", role: "img", "aria-label": "Pie chart" });
  host.replaceChildren(root);
  const centre = size / 2;
  const outer = 130;
  const inner = 70; // A donut: the hole is where the total goes.
  let angle = -Math.PI / 2;
  const colours = coloursFor(rows.map(([category]) => String(category)));

  rows.forEach(([category, value]) => {
    const sweep = (value / total) * Math.PI * 2;
    const colour = colours.get(String(category));
    root.appendChild(mark(svg("path", {
      d: arc(centre, centre, inner, outer, angle, angle + sweep),
      fill: colour,
      class: "stroke-card",
      "stroke-width": 2,
    }), {
      title: String(category),
      rows: [[measureLabel(options), withUnit(value, frame.unit)], ["share", `${((value / total) * 100).toFixed(1)}%`]],
      selection: { series: String(category), has_series: true },
    }, options));
    angle += sweep;
  });

  const totalNode = svg("text", { x: centre, y: centre, "text-anchor": "middle", class: "fill-foreground", style: "font-size:22px;font-weight:600" });
  totalNode.appendChild(text(compact(total)));
  const caption = svg("text", { x: centre, y: centre + 18, "text-anchor": "middle", class: "fill-muted-foreground", style: "font-size:11px" });
  caption.appendChild(text("total"));
  root.append(totalNode, caption);
  return rows.map(([category]) => ({ colour: colours.get(String(category)), label: String(category) }));
}

function arc(cx, cy, inner, outer, from, to) {
  // A full circle cannot be expressed as one arc — the start and end points
  // coincide and the renderer draws nothing at all.
  if (to - from >= Math.PI * 2 - 1e-6) to = from + Math.PI * 2 - 1e-4;
  const large = to - from > Math.PI ? 1 : 0;
  const p = (radius, a) => [cx + radius * Math.cos(a), cy + radius * Math.sin(a)];
  const [x1, y1] = p(outer, from);
  const [x2, y2] = p(outer, to);
  const [x3, y3] = p(inner, to);
  const [x4, y4] = p(inner, from);
  return `M${x1} ${y1} A${outer} ${outer} 0 ${large} 1 ${x2} ${y2} L${x3} ${y3} A${inner} ${inner} 0 ${large} 0 ${x4} ${y4} Z`;
}

// ---------------------------------------------------------------------------
// Public IP map
// ---------------------------------------------------------------------------

// The map intentionally consumes the categorical frame: the category is the
// public IP and the value is its count (or other chosen aggregate). That keeps
// IP lookup out of the query compiler and means no location is persisted as if
// it were telemetry the exporter actually sent.
function renderMap(host, frame, options = {}) {
  const rows = new Map();
  for (const [category, value] of frame.rows) {
    const original = String(category || "").trim();
    const ip = publicIP(original);
    if (!ip) continue;
    const existing = rows.get(ip);
    if (existing) existing.value += Number(value) || 0;
    else rows.set(ip, { ip, category: original, value: Number(value) || 0 });
  }

  if (!rows.size) {
    host.replaceChildren(note("No public IP addresses matched. Private, loopback and reserved ranges stay off the map."));
    return [];
  }

  const root = mapBase();
  const status = label(WIDTH / 2, HEIGHT / 2 + 4, `Locating ${rows.size} public IP${rows.size === 1 ? "" : "s"}…`);
  status.classList.add("fill-foreground");
  root.appendChild(status);
  host.replaceChildren(root);

  // A renderer normally completes synchronously. Location is the exception:
  // leave the base map on screen, then add its dots when the HTTPS lookups
  // settle. The containment check prevents an old preview response painting
  // into a builder that has already moved to another visualisation.
  locateRows([...rows.values()])
    .then((located) => {
      if (!root.isConnected || !host.contains(root)) return;
      status.remove();
      const points = located.filter((row) => row.location);
      if (!points.length) {
        const unavailable = label(WIDTH / 2, HEIGHT / 2 + 4, "IP locations are unavailable right now");
        unavailable.classList.add("fill-foreground");
        root.appendChild(unavailable);
        return;
      }

      const max = Math.max(...points.map((row) => row.value), 1);
      for (const row of points.sort((a, b) => b.value - a.value)) {
        const [cx, cy] = mapPoint(row.location.longitude, row.location.latitude);
        const radius = 4 + 9 * Math.sqrt(Math.max(0, row.value) / max);
        const colour = colourFor(row.ip);
        root.appendChild(svg("circle", { cx, cy, r: radius + 4, fill: colour, opacity: 0.12, "pointer-events": "none" }));
        root.appendChild(mark(svg("circle", {
          cx, cy, r: radius, fill: colour, opacity: 0.88,
          stroke: "var(--card)", "stroke-width": 2,
        }), {
          title: [row.location.city, row.location.country].filter(Boolean).join(", ") || row.ip,
          rows: [["public IP", row.ip], [measureLabel(options), withUnit(row.value, frame.unit)]],
          selection: { series: row.category, has_series: true },
        }, options));
      }

      const footer = label(18, HEIGHT - 8,
        `${points.length} of ${rows.size} public IP${rows.size === 1 ? "" : "s"} located · approximate`, "start");
      root.appendChild(footer);
    });
  return [];
}

function mapBase() {
  const root = svg("svg", {
    viewBox: `0 0 ${WIDTH} ${HEIGHT}`,
    class: "h-full w-full",
    role: "img",
    "aria-label": "World map of public IP locations",
  });

  root.appendChild(svg("rect", { x: 10, y: 8, width: WIDTH - 20, height: HEIGHT - 28, rx: 10, fill: "var(--muted)", opacity: 0.22 }));
  for (const longitude of [-120, -60, 0, 60, 120]) {
    const [x] = mapPoint(longitude, 0);
    root.appendChild(svg("line", { x1: x, x2: x, y1: 8, y2: HEIGHT - 20, stroke: "currentColor", class: "text-border", opacity: 0.45 }));
  }
  for (const latitude of [-30, 0, 30, 60]) {
    const [, y] = mapPoint(0, latitude);
    root.appendChild(svg("line", { x1: 10, x2: WIDTH - 10, y1: y, y2: y, stroke: "currentColor", class: "text-border", opacity: 0.45 }));
  }

  // A deliberately quiet, low-detail basemap: enough geography to read a dot
  // as Perth, California or western Europe, without competing with the data.
  const continents = [
    [[-168, 71], [-140, 72], [-112, 58], [-86, 52], [-52, 48], [-80, 24], [-98, 16], [-118, 29], [-132, 49], [-168, 60]],
    [[-82, 13], [-61, 10], [-35, -7], [-48, -25], [-68, -56], [-78, -34]],
    [[-11, 36], [8, 35], [30, 45], [40, 59], [23, 72], [-7, 61]],
    [[-17, 35], [14, 37], [51, 12], [40, -35], [18, -36], [-10, 5]],
    [[31, 70], [76, 78], [178, 66], [147, 45], [145, 5], [105, -10], [78, 9], [42, 31]],
    [[112, -11], [154, -10], [154, -39], [132, -45], [113, -27]],
    [[-55, 60], [-28, 76], [-42, 84], [-67, 76]],
  ];
  for (const points of continents) {
    root.appendChild(svg("polygon", {
      points: points.map(([longitude, latitude]) => mapPoint(longitude, latitude).join(",")).join(" "),
      fill: "var(--muted-foreground)", opacity: 0.26,
      stroke: "currentColor", class: "text-border", "stroke-width": 1,
    }));
  }
  return root;
}

function mapPoint(longitude, latitude) {
  const x = 10 + ((Number(longitude) + 180) / 360) * (WIDTH - 20);
  const y = 8 + ((82 - Number(latitude)) / 142) * (HEIGHT - 28);
  return [Math.max(10, Math.min(WIDTH - 10, x)), Math.max(8, Math.min(HEIGHT - 20, y))];
}

async function locateIP(ip) {
  if (ipLocationCache.has(ip)) return ipLocationCache.get(ip);
  const pending = fetch(`https://ipwho.is/${encodeURIComponent(ip)}?fields=success,message,ip,city,country,latitude,longitude`)
    .then((response) => {
      if (!response.ok) throw new Error(`IP lookup returned ${response.status}`);
      return response.json();
    })
    .then((location) => location.success && Number.isFinite(location.latitude) && Number.isFinite(location.longitude) ? location : null)
    .catch(() => null);
  ipLocationCache.set(ip, pending);
  const location = await pending;
  ipLocationCache.set(ip, location);
  return location;
}

async function locateRows(rows) {
  const located = new Array(rows.length);
  let next = 0;
  const worker = async () => {
    while (next < rows.length) {
      const index = next++;
      located[index] = { ...rows[index], location: await locateIP(rows[index].ip) };
    }
  };
  await Promise.all(Array.from({ length: Math.min(6, rows.length) }, worker));
  return located;
}

function publicIP(value) {
  let ip = value.trim();
  const bracketed = /^\[([^\]]+)\](?::\d+)?$/.exec(ip);
  if (bracketed) ip = bracketed[1];
  const withPort = /^(\d+(?:\.\d+){3}):\d+$/.exec(ip);
  if (withPort) ip = withPort[1];

  const octets = ip.split(".");
  if (octets.length === 4 && octets.every((part) => /^\d{1,3}$/.test(part) && Number(part) <= 255)) {
    const numeric = octets.map(Number);
    const [a, b, c] = numeric;
    const reserved = a === 0 || a === 10 || a === 127 || a >= 224 ||
      (a === 100 && b >= 64 && b <= 127) ||
      (a === 169 && b === 254) ||
      (a === 172 && b >= 16 && b <= 31) ||
      (a === 192 && (b === 168 || (b === 0 && (c === 0 || c === 2)) || (b === 88 && c === 99))) ||
      (a === 198 && (b === 18 || b === 19 || (b === 51 && c === 100))) ||
      (a === 203 && b === 0 && c === 113);
    return reserved ? "" : numeric.join(".");
  }

  const lower = ip.toLowerCase().split("%")[0];
  const mapped = /^::ffff:(\d+(?:\.\d+){3})$/.exec(lower);
  if (mapped) return publicIP(mapped[1]);
  const halves = lower.split("::");
  const parts = lower.split(":").filter(Boolean);
  if (halves.length > 2 || parts.some((part) => !/^[0-9a-f]{1,4}$/.test(part)) ||
      (halves.length === 1 && parts.length !== 8) || (halves.length === 2 && parts.length >= 8)) return "";
  if (lower === "::" || lower === "::1" || lower.startsWith("fc") || lower.startsWith("fd") ||
      /^fe[89ab]/.test(lower) || lower.startsWith("ff") || lower.startsWith("2001:db8")) return "";
  return lower;
}

// ---------------------------------------------------------------------------
// Distribution
// ---------------------------------------------------------------------------

function renderHistogram(host, frame, options = {}) {
  const rows = frame.rows;
  const counts = rows.map((row) => row[2]);
  const total = counts.reduce((sum, count) => sum + count, 0) || 1;
  const scale = niceScale(0, Math.max(...counts, 1));
  const area = plot(host, "Histogram");
  const slot = area.width / rows.length;
  const y = (value) => area.bottom - ((value - scale.min) / (scale.max - scale.min)) * area.height;

  area.root.append(...yAxis(area, scale, axisFormat(frame)));
  rows.forEach(([start, end, count], index) => {
    const x = area.left + index * slot;
    area.root.appendChild(svg("rect", {
      x: x + 1, y: y(count), width: Math.max(1, slot - 2), height: Math.max(0, area.bottom - y(count)),
      fill: palette[1], rx: 2, opacity: count ? 0.9 : 0.25, "pointer-events": "none",
    }));
    // Full-height target: a bucket holding three events is two pixels tall.
    area.root.appendChild(mark(svg("rect", {
      x: x + 1, y: area.top, width: Math.max(1, slot - 2), height: area.height, fill: "transparent",
    }), {
      title: `${withUnit(start, frame.unit)} – ${withUnit(end, frame.unit)}`,
      rows: [["events", number.format(count)], ["of total", `${((count / total) * 100).toFixed(1)}%`]],
      selection: count ? { min: start, max: end } : null,
    }, options));
    // Label every few bars, or the axis becomes a smear.
    if (index % Math.ceil(rows.length / 6) === 0) {
      area.root.appendChild(label(x + slot / 2, area.bottom + 18, compact(start)));
    }
  });
  const last = rows.at(-1);
  area.root.appendChild(label(area.right, area.bottom + 18, withUnit(last[1], frame.unit), "end"));
  return [];
}

// The latency heatmap: time across, value buckets up, colour by how many events
// landed in each cell. It is the panel that shows a slow tail as a band that
// was always there rather than as an average that moved a little.
function renderHeatmap(host, frame, options = {}) {
  const times = [...new Set(frame.rows.map((row) => new Date(row[0]).getTime()))].sort((a, b) => a - b);
  const bands = [...new Set(frame.rows.map((row) => row[1]))].sort((a, b) => a - b);
  if (!times.length || !bands.length) return [];
  const max = Math.max(...frame.rows.map((row) => row[3]), 1);
  const area = plot(host, "Heatmap");
  const cellWidth = area.width / times.length;
  const cellHeight = area.height / bands.length;

  for (const [time, start, end, count] of frame.rows) {
    if (!count) continue;
    const column = times.indexOf(new Date(time).getTime());
    const row = bands.indexOf(start);
    if (column < 0 || row < 0) continue;
    area.root.appendChild(mark(svg("rect", {
      x: area.left + column * cellWidth,
      y: area.bottom - (row + 1) * cellHeight,
      width: Math.max(1, cellWidth),
      height: Math.max(1, cellHeight),
      fill: palette[0],
      // Linear opacity would make everything but the busiest cell invisible;
      // the square root keeps a cell with three events visible next to one
      // with three hundred.
      opacity: 0.12 + 0.88 * Math.sqrt(count / max),
    }), {
      title: `${withUnit(start, frame.unit)} – ${withUnit(end, frame.unit)}`,
      rows: [["events", number.format(count)], ["at", new Date(time).toLocaleString()]],
      selection: { ...bucketSelection(new Date(time).getTime(), stepOf(times)), min: start, max: end },
    }, options));
  }
  const step = Math.ceil(bands.length / 5);
  bands.forEach((start, index) => {
    if (index % step) return;
    area.root.appendChild(label(area.left - 8, area.bottom - index * cellHeight - 2, compact(start), "end"));
  });
  area.root.append(...xTimeAxis(area, times[0], times.at(-1)));
  return [];
}

// ---------------------------------------------------------------------------
// Scatter
// ---------------------------------------------------------------------------

function renderScatter(host, frame, options = {}, connect = false) {
  const timeAxis = frame.fields?.[0]?.type === "time";
  const points = frame.rows.map(([x, y, seriesLabel, id]) => ({
    x: timeAxis ? new Date(x).getTime() : Number(x),
    y: Number(y),
    label: seriesLabel,
    id,
  })).filter((point) => Number.isFinite(point.x) && Number.isFinite(point.y));
  if (!points.length) return [];

  const [minX, maxX] = extent(points.map((p) => p.x));
  const scale = niceScale(...extent(points.map((p) => p.y)));
  const area = plot(host, connect ? "Trend" : "XY chart");
  const x = (value) => (maxX === minX ? area.left + area.width / 2 : area.left + ((value - minX) / (maxX - minX)) * area.width);
  const y = (value) => area.bottom - ((value - scale.min) / (scale.max - scale.min)) * area.height;

  area.root.append(...yAxis(area, scale, axisFormat(frame)));
  if (timeAxis) {
    area.root.append(...xTimeAxis(area, minX, maxX));
  } else {
    for (let i = 0; i <= 4; i++) {
      area.root.appendChild(label(area.left + (area.width * i) / 4, area.bottom + 18, compact(minX + ((maxX - minX) * i) / 4)));
    }
  }

  const labels = [...new Set(points.map((point) => point.label))];
  const colours = coloursFor(labels);
  if (connect) {
    for (const key of labels) {
      const line = points.filter((point) => point.label === key).sort((a, b) => a.x - b.x);
      area.root.appendChild(svg("polyline", {
        fill: "none", stroke: colours.get(key), "stroke-width": 1.5, opacity: 0.7,
        "vector-effect": "non-scaling-stroke",
        points: line.map((point) => `${x(point.x)},${y(point.y)}`).join(" "),
      }));
    }
  }
  for (const point of points) {
    // One dot is one event, so it opens that event rather than a list of them.
    area.root.appendChild(mark(svg("circle", {
      cx: x(point.x), cy: y(point.y), r: 3.5,
      fill: colours.get(point.label),
      opacity: 0.75,
    }), {
      title: point.label || "Event",
      rows: [
        [fieldLabel(options.view?.query?.value) || "value", withUnit(point.y, frame.unit)],
        [timeAxis ? "at" : fieldLabel(options.view?.query?.x) || "x", timeAxis ? new Date(point.x).toLocaleString() : compact(point.x)],
      ],
      eventId: point.id,
    }, options));
  }
  return labels.filter(Boolean).map((key) => ({ colour: colours.get(key), label: key }));
}

// ---------------------------------------------------------------------------
// OHLC
// ---------------------------------------------------------------------------

// Candlestick and box read the same four columns and differ in what those
// columns mean — open/high/low/close against min/p25/p75/max. Drawing them from
// one function keeps that relationship visible instead of duplicating the axis
// code twice and letting the two drift.
function renderOHLC(host, frame, options = {}, box) {
  const rows = frame.rows.filter((row) => row.slice(1).every((value) => Number.isFinite(value)));
  if (!rows.length) return [];
  const values = rows.flatMap((row) => row.slice(1));
  const scale = niceScale(...extent(values));
  const times = rows.map((row) => new Date(row[0]).getTime());
  const area = plot(host, box ? "Box plot" : "Candlestick");
  const slot = area.width / rows.length;
  const bodyWidth = Math.max(2, Math.min(26, slot * 0.6));
  const y = (value) => area.bottom - ((value - scale.min) / (scale.max - scale.min)) * area.height;

  area.root.append(...yAxis(area, scale, axisFormat(frame)), ...xTimeAxis(area, times[0], times.at(-1)));
  rows.forEach(([time, a, b, c, d], index) => {
    const centre = area.left + index * slot + slot / 2;
    const [low, high] = box ? [a, d] : [c, b];
    const [bodyLow, bodyHigh] = box ? [b, c] : [Math.min(a, d), Math.max(a, d)];
    // Green when the bucket closed at or above where it opened; for a box, the
    // spread has no direction, so it takes the neutral series colour.
    const colour = box ? palette[1] : d >= a ? palette[0] : palette[4];

    area.root.appendChild(svg("line", {
      x1: centre, x2: centre, y1: y(high), y2: y(low),
      stroke: colour, "stroke-width": 1.5, "vector-effect": "non-scaling-stroke",
    }));
    area.root.appendChild(svg("rect", {
      x: centre - bodyWidth / 2,
      y: y(bodyHigh),
      width: bodyWidth,
      height: Math.max(1.5, y(bodyLow) - y(bodyHigh)),
      fill: colour,
      opacity: box ? 0.45 : 0.9,
      stroke: colour,
      rx: 1,
      "pointer-events": "none",
    }));
    const unit = frame.unit;
    area.root.appendChild(mark(svg("rect", {
      x: centre - slot / 2, y: area.top, width: slot, height: area.height, fill: "transparent",
    }), {
      title: new Date(time).toLocaleString(),
      rows: box
        ? [["minimum", withUnit(a, unit)], ["p25", withUnit(b, unit)], ["p75", withUnit(c, unit)], ["maximum", withUnit(d, unit)]]
        : [["open", withUnit(a, unit)], ["high", withUnit(b, unit)], ["low", withUnit(c, unit)], ["close", withUnit(d, unit)]],
      selection: bucketSelection(new Date(time).getTime(), stepOf(times)),
    }, options));
  });
  return [];
}

// ---------------------------------------------------------------------------
// Single value
// ---------------------------------------------------------------------------

// The single-value panels are markup, not drawings — the templates in
// client/ui/components own their layout, and this only fills the slots.
export function fillSingle(body, frame, options = {}) {
  const view = options.view || {};
  const [value, previous] = frame.rows[0] ?? [0, null];
  const query = view.query || {};
  const unit = frame.unit;
  const valueNode = body.querySelector("[data-stat-value]");
  if (valueNode) valueNode.textContent = withUnit(value, unit);

  // The caption says what the number is being read against — not what the
  // number is. The panel subtitle already says that, and repeating it here
  // spends the one line under a stat saying nothing new.
  const caption = body.querySelector("[data-stat-caption]");
  if (caption) {
    if (query.critical || query.warn) {
      caption.textContent = [
        query.warn ? `warn at ${compact(query.warn)}` : "",
        query.critical ? `critical at ${compact(query.critical)}` : "",
      ].filter(Boolean).join(" · ");
    } else if (previous !== null && previous !== undefined) {
      caption.textContent = `against the previous ${query.range || "window"}`;
    } else {
      caption.textContent = "";
    }
  }

  const delta = body.querySelector("[data-stat-delta]");
  if (delta) {
    delta.className = "font-medium tabular-nums";
    if (previous === null || previous === undefined) {
      delta.textContent = "";
    } else if (previous === 0) {
      // A change from nothing has no percentage. Saying "+100%" would be a
      // number invented to fill the space.
      delta.textContent = value ? "new" : "no change";
      delta.classList.add("text-muted-foreground");
    } else {
      const change = ((value - previous) / Math.abs(previous)) * 100;
      delta.textContent = `${change >= 0 ? "▲" : "▼"} ${Math.abs(change).toFixed(1)}%`;
      delta.classList.add(change >= 0 ? "text-primary" : "text-muted-foreground");
      delta.title = `previous window: ${withUnit(previous, unit)}`;
    }
  }

  const spark = body.querySelector("[data-stat-spark]");
  if (spark) {
    if (frame.spark?.length) sparkline(spark, frame.spark);
    else spark.replaceChildren();
  }

  const fill = body.querySelector("[data-gauge-fill]");
  const arcNode = body.querySelector("[data-gauge-arc]");
  if (fill || arcNode) {
    // Without a declared ceiling the gauge has to invent one, and the obvious
    // candidate — the value itself — makes every gauge permanently full and
    // therefore useless. Scaling to a quarter above the larger of this window
    // and the last one keeps the needle moving: steady sits at 80%, and a
    // doubling visibly fills it.
    const reference = Math.max(value, previous || 0);
    const max = query.max || reference * 1.25 || 1;
    const fraction = Math.max(0, Math.min(1, value / max));
    const colour = thresholdColour(value, query);
    const maxLabel = body.querySelector("[data-gauge-max]");
    if (maxLabel) maxLabel.textContent = query.max ? `of ${withUnit(max, unit)}` : "no set ceiling";
    if (fill) {
      fill.style.width = `${(fraction * 100).toFixed(1)}%`;
      fill.style.background = colour;
    }
    if (arcNode) {
      // The arc path is 157 units long — half a circle of radius 50.
      const length = 157;
      arcNode.setAttribute("stroke-dashoffset", String(length * (1 - fraction)));
      arcNode.setAttribute("stroke", colour);
    }
  }

  // A single number summarises the whole window, so clicking it lists the
  // whole window. There is no smaller slice to offer.
  if (options.onSelect) {
    const target = valueNode || body;
    target.classList.add("cursor-pointer", "hover:text-primary");
    target.title = "Click to list these events";
    target.onclick = () => options.onSelect({}, { title: view.name || "Events" });
  }
  return [];
}

function thresholdColour(value, query) {
  if (query.critical && value >= query.critical) return "var(--destructive)";
  if (query.warn && value >= query.warn) return palette[3];
  return "var(--primary)";
}

function sparkline(host, values) {
  const width = 200;
  const height = 40;
  const root = svg("svg", { viewBox: `0 0 ${width} ${height}`, class: "h-full w-full", preserveAspectRatio: "none", "aria-hidden": "true" });
  const [low, high] = extent(values);
  const span = high - low || 1;
  const x = (index) => (index / Math.max(values.length - 1, 1)) * width;
  const y = (value) => height - 2 - ((value - low) / span) * (height - 4);
  const line = values.map((value, index) => `${x(index)},${y(value)}`).join(" ");
  root.appendChild(svg("polyline", {
    points: `0,${height} ${line} ${width},${height}`,
    fill: palette[0], opacity: 0.12, stroke: "none",
  }));
  root.appendChild(svg("polyline", {
    points: line, fill: "none", stroke: palette[0], "stroke-width": 1.5,
    "vector-effect": "non-scaling-stroke", "stroke-linejoin": "round",
  }));
  host.replaceChildren(root);
}

// ---------------------------------------------------------------------------
// Waterfall
// ---------------------------------------------------------------------------

// One trace as a Gantt chart: a row per span, indented by depth, each bar
// placed and sized as a percentage of the whole trace. That proportional
// reading — this span is a third of the request, and it started only after that
// one finished — is the entire reason to draw a trace rather than list it.
export function drawWaterfall(host, trace, options = {}) {
  const template = document.querySelector("[data-span-row-template]");
  if (!template) {
    host.replaceChildren(note("The span row template is missing from this page."));
    return;
  }
  if (!trace?.spans?.length) {
    host.replaceChildren(note("No spans in this trace."));
    return;
  }
  const total = trace.duration_ms || 1;
  host.replaceChildren(...trace.spans.map((span) => {
    const row = template.content.firstElementChild.cloneNode(true);
    const indent = row.querySelector("[data-span-indent]");
    // Indentation is inline because the depth is data — a class name built from
    // a number is one Tailwind never sees.
    indent.style.width = `${Math.min(span.depth, 8) * 12}px`;

    const colour = colourFor(span.service);
    const errored = /error|fatal/i.test(span.severity || "");
    row.querySelector("[data-span-dot]").style.background = errored ? "var(--destructive)" : colour;
    row.querySelector("[data-span-name]").textContent = span.name || "unnamed span";
    row.querySelector("[data-span-service]").textContent = span.service + (span.orphan ? " · detached" : "");
    row.querySelector("[data-span-duration]").textContent = duration(span.duration_ms);

    const bar = row.querySelector("[data-span-bar]");
    bar.style.left = `${Math.max(0, Math.min(100, (span.offset_ms / total) * 100))}%`;
    // A zero-duration span still has to be visible, so it gets a minimum width.
    bar.style.width = `${Math.max(0.6, Math.min(100, (span.duration_ms / total) * 100))}%`;
    bar.style.background = errored ? "var(--destructive)" : colour;
    bar.style.opacity = span.orphan ? "0.5" : "0.9";

    const datum = {
      title: span.name || "unnamed span",
      rows: [
        ["service", span.service],
        ["took", duration(span.duration_ms)],
        ["starts at", `+${duration(span.offset_ms)}`],
        ...(span.kind ? [["kind", span.kind]] : []),
        ...(span.orphan ? [["parent", "not in this trace"]] : []),
      ],
      eventId: span.id,
    };
    const open = options.onEvent || options.onSpan;
    if (open && span.id) {
      row.classList.add("cursor-pointer");
      row.addEventListener("click", () => {
        hideTip();
        open(span.id);
      });
      datum.hint = "Click to open this span";
    }
    row.addEventListener("pointerenter", (event) => showTip(event, datum));
    row.addEventListener("pointermove", moveTip);
    row.addEventListener("pointerleave", hideTip);
    return row;
  }));
}

// A waterfall panel carries a whole trace in one row rather than a table of
// numbers, so it renders through the same function the traces page uses.
function renderWaterfallPanel(host, frame, options) {
  const trace = frame.rows[0]?.[0];
  const root = host.closest("[data-panel-body]") || host;
  const id = root.querySelector("[data-trace-id]");
  const time = root.querySelector("[data-trace-duration]");
  const services = root.querySelector("[data-trace-services]");
  if (id) id.textContent = trace?.trace_id ? trace.trace_id.slice(0, 16) : "";
  if (time) time.textContent = trace ? duration(trace.duration_ms) : "";
  if (services) services.textContent = trace?.services?.join(" · ") || "";
  drawWaterfall(root.querySelector("[data-waterfall]") || host, trace, options);
  return [];
}

function truncate(value, max) {
  return value.length > max ? `${value.slice(0, max - 1)}…` : value;
}

// Panel name to renderer. The whole extensibility story: a new panel over an
// existing shape is one entry here.
const renderers = {
  timeseries: renderTimeseries,
  bar_timeseries: renderBarTimeseries,
  state_timeline: renderStateTimeline,
  status_history: renderStatusHistory,
  bar: renderBar,
  pie: renderPie,
  map: renderMap,
  histogram: renderHistogram,
  heatmap: renderHeatmap,
  scatter: (host, frame, options) => renderScatter(host, frame, options, false),
  trend: (host, frame, options) => renderScatter(host, frame, options, true),
  candlestick: (host, frame, options) => renderOHLC(host, frame, options, false),
  box: (host, frame, options) => renderOHLC(host, frame, options, true),
  stat: fillSingle,
  gauge: fillSingle,
  bar_gauge: fillSingle,
  waterfall: renderWaterfallPanel,
};

// describe puts a query into a sentence, for the subtitle of a panel. A
// dashboard of numbers whose definitions live only inside an edit dialog is a
// dashboard people misread.
//
// It needs the panel as well as the query, because the same query means
// different things under different panels: a histogram with agg "count" is not
// counting events, it is distributing a value, and saying otherwise would
// describe a chart nobody is looking at.
export function describe(query = {}, panel = "") {
  // Two filters say what is being looked at rather than which part of it, and
  // are written as the thing itself.
  const metric = query.signal === "metrics" ? (query.filters || []).find((filter) => filter.field === "name" && filter.op === "eq") : null;
  const servers = (query.filters || []).find((filter) => filter.field === "kind" && filter.op === "eq" && filter.value === "SERVER");
  const counted = servers ? "requests" : { traces: "steps of requests", logs: "log lines", metrics: "readings" }[query.signal] || "events";
  const value = metric ? metric.value : query.value === "duration_ms" ? `how long ${servers ? "requests" : "it"} took` : fieldLabel(query.value);

  const parts = [];
  switch (panel) {
    case "histogram":
    case "heatmap":
      parts.push(`Spread of ${value}`);
      break;
    case "candlestick":
      parts.push(`Open, high, low and close of ${value}`);
      break;
    case "box":
      parts.push(`Range of ${value}`);
      break;
    case "scatter":
    case "trend":
      parts.push(`${value} against ${fieldLabel(query.x || "timestamp")}`);
      break;
    case "waterfall":
      parts.push(query.trace_id ? "One request" : `The ${query.order === "slowest" ? "slowest" : "most recent"} request`);
      break;
    default: {
      const agg = query.agg || "count";
      const named = { sum: "Total", avg: "Average", min: "Smallest", max: "Largest", p50: "Middle (p50)" }[agg] || agg;
      parts.push(agg === "count" ? `Number of ${counted}` : `${named} of ${value}`);
    }
  }
  if (query.group_by && panel !== "waterfall") parts.push(`by ${fieldLabel(query.group_by)}`);
  let said = parts.join(" ");
  said = said[0].toUpperCase() + said.slice(1);
  // Two conditions fit on a card. More of them than that are counted.
  const rest = (query.filters || []).filter((filter) => filter !== metric && filter !== servers);
  if (rest.length > 2) said += `, ${rest.length} conditions`;
  else if (rest.length) said += `, where ${rest.map(condition).join(" and ")}`;
  if (query.range === "all") said += ", all that is kept";
  else if (query.range) said += `, last ${query.range}`;
  return said;
}

const opWords = { eq: "is", ne: "is not", contains: "contains", prefix: "starts with", gt: "is over", gte: "is at least", lt: "is under", lte: "is at most", exists: "is there", missing: "is missing" };

function condition(filter) {
  const name = filter.field === "severity" ? "status" : fieldLabel(filter.field);
  return [name, opWords[filter.op] || filter.op, ...(filter.op === "exists" || filter.op === "missing" ? [] : [filter.value])].join(" ");
}

export function fieldLabel(ref = "") {
  if (ref === "message_shape") return "message";
  return ref.startsWith("attr:") ? ref.slice(5) : ref.replace(/_/g, " ");
}
