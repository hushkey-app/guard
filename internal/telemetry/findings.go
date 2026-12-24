package telemetry

// What is worth a look, worked out from guard's own numbers.
//
// Every one of these is a comparison between a window and the one just before it,
// or a state guard already holds. No model is asked and nothing is configured:
// somebody who has just opened guard does not know which rule to write yet, and
// "errors in checkout went from 2 to 40" is arithmetic.
//
// The bar is deliberately high. A list that always has something in it is a list
// nobody reads, so each comparison wants enough events on the busy side and a
// change nobody would call noise, and an ordinary hour comes back empty.

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite"

	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// An answer is reused for findingsAge, or for fifty times as long as it took to work
// out when that is more, up to findingsOldest. It reads every event in two windows:
// a third of a second at eight thousand an hour, and seconds for a day of them. An overview
// left open should never keep a processor for itself.
const (
	findingsAge    = 20 * time.Second
	findingsOldest = 5 * time.Minute
)

// findingsLimit is how many are named. Past this it is not a list of what to look
// at, it is a list.
const findingsLimit = 8

// findingsCache is one answer for each window, each behind its own lock: a day that
// takes seconds to read does not hold up the hour.
type findingsCache struct {
	mu      sync.Mutex
	windows map[string]*findingsWindow
}

type findingsWindow struct {
	mu     sync.Mutex
	answer model.Findings
	until  time.Time
}

func (c *findingsCache) window(name string) *findingsWindow {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.windows == nil {
		c.windows = map[string]*findingsWindow{}
	}
	if c.windows[name] == nil {
		c.windows[name] = &findingsWindow{}
	}
	return c.windows[name]
}

// Findings answers "what should I look at" for the last 15m, 1h, 6h or 24h.
func (s *Store) Findings(rangeText string) (model.Findings, error) {
	if rangeText == "" {
		rangeText = "1h"
	}
	length, err := model.ParseDuration(rangeText)
	if err != nil {
		return model.Findings{}, err
	}
	// Held for the whole read, so ten open tabs are one pass rather than ten.
	known := s.findings.window(rangeText)
	known.mu.Lock()
	defer known.mu.Unlock()
	if time.Now().Before(known.until) {
		return known.answer, nil
	}
	started := time.Now()
	answer, err := s.findingsAt(started.UTC(), length, rangeText)
	if err != nil {
		return model.Findings{}, err
	}
	known.answer = answer
	known.until = started.Add(min(max(findingsAge, 50*time.Since(started)), findingsOldest))
	return answer, nil
}

// span is the two windows, as the SQL wants them.
type span struct {
	was, from, to int64
	text          string
}

func (s *Store) findingsAt(now time.Time, window time.Duration, rangeText string) (model.Findings, error) {
	from := now.Add(-window)
	at := span{was: from.Add(-window).UnixNano(), from: from.UnixNano(), to: now.UnixNano(), text: rangeText}
	answer := model.Findings{Range: rangeText, From: from, To: now, Items: []model.Finding{}, Services: []model.ServiceReading{}}

	// Something older than the earlier window has to exist, or "nothing before"
	// only means guard was not listening yet and everything would read as new.
	var older int
	if err := s.rdb.QueryRow(`SELECT count(*) FROM (SELECT 1 FROM events WHERE timestamp_ns < ? LIMIT 1)`,
		at.was+int64(window)/4).Scan(&older); err != nil {
		return answer, err
	}
	answer.Compared = older > 0

	var err error
	if answer.Services, err = s.serviceReadings(at); err != nil {
		return answer, err
	}
	for _, reading := range answer.Services {
		answer.Items = append(answer.Items, readingFindings(reading, at.text, answer.Compared)...)
	}
	for _, find := range []func(span, bool) ([]model.Finding, error){s.errorFindings, s.slowFindings, s.metricFindings} {
		found, err := find(at, answer.Compared)
		if err != nil {
			return answer, err
		}
		answer.Items = append(answer.Items, found...)
	}
	watched, err := s.watchedFindings()
	if err != nil {
		return answer, err
	}
	answer.Items = append(answer.Items, watched...)

	sort.SliceStable(answer.Items, func(i, j int) bool { return answer.Items[i].Weight() > answer.Items[j].Weight() })
	if len(answer.Items) > findingsLimit {
		answer.Items = answer.Items[:findingsLimit]
	}
	return answer, nil
}

// failed is how this package recognises an error in a row, the same way the
// overview's own count does. LIKE does not mind the case.
const failed = `(severity LIKE '%ERROR%' OR severity LIKE '%FATAL%')`

// request is a span that answers for a whole request: a server's, or one with no
// parent when the exporter does not say which kind it is. Counting every span
// would make one slow page look like forty requests.
const request = `(signal = 'traces' AND (kind COLLATE NOCASE IN ('SERVER','CONSUMER') OR (parent_span_id = '' AND kind COLLATE NOCASE IN ('','UNSPECIFIED','INTERNAL'))))`

// serviceReadings is one row per service, both windows side by side.
func (s *Store) serviceReadings(at span) ([]model.ServiceReading, error) {
	rows, err := s.rdb.Query(`SELECT service, timestamp_ns >= ? AS now,
SUM(`+request+`), SUM(`+request+` AND `+failed+`),
SUM(signal='logs'), SUM(signal='logs' AND `+failed+`), SUM(signal='metrics'), COUNT(*)
FROM events WHERE timestamp_ns >= ? AND timestamp_ns <= ? GROUP BY service, now`, at.from, at.was, at.to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[string]*model.ServiceReading{}
	for rows.Next() {
		var service string
		var now bool
		var requests, bad, logs, errorLogs, metrics, events int
		if err := rows.Scan(&service, &now, &requests, &bad, &logs, &errorLogs, &metrics, &events); err != nil {
			return nil, err
		}
		reading := found[service]
		if reading == nil {
			reading = &model.ServiceReading{Service: service}
			found[service] = reading
		}
		if now {
			reading.Requests, reading.Failed, reading.Logs = requests, bad, logs
			reading.ErrorLogs, reading.Metrics, reading.Events = errorLogs, metrics, events
			continue
		}
		reading.WasRequests, reading.WasFailed, reading.WasErrorLogs, reading.WasEvents = requests, bad, errorLogs, events
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slow, err := s.p95By("service", at)
	if err != nil {
		return nil, err
	}
	readings := make([]model.ServiceReading, 0, len(found))
	for name, reading := range found {
		if p95, ok := slow[[2]string{name, ""}]; ok {
			reading.P95MS, reading.WasP95MS = p95.now, p95.was
		}
		readings = append(readings, *reading)
	}
	sort.Slice(readings, func(i, j int) bool {
		if readings[i].Events != readings[j].Events {
			return readings[i].Events > readings[j].Events
		}
		return readings[i].Service < readings[j].Service
	})
	return readings, nil
}

type p95 struct {
	now, was   float64
	many, some int
}

// p95By is the exact 95th percentile of the requests, in both windows, for each
// service or for each route of each service.
func (s *Store) p95By(by string, at span) (map[[2]string]p95, error) {
	name := "''"
	if by == "route" {
		name = "COALESCE(NULLIF(attr_http_route,''), name)"
	}
	rows, err := s.rdb.Query(`WITH scoped AS (
SELECT service, `+name+` AS route, timestamp_ns >= ? AS now, duration_ms AS v FROM events
WHERE timestamp_ns >= ? AND timestamp_ns <= ? AND `+request+`),
ranked AS (SELECT service, route, now, v,
ROW_NUMBER() OVER (PARTITION BY service, route, now ORDER BY v) AS rn,
COUNT(*) OVER (PARTITION BY service, route, now) AS n FROM scoped)
SELECT service, route, now, v, n FROM ranked WHERE `+percentileFrom(.95), at.from, at.was, at.to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[[2]string]p95{}
	for rows.Next() {
		var key [2]string
		var now bool
		var value float64
		var count int
		if err := rows.Scan(&key[0], &key[1], &now, &value, &count); err != nil {
			return nil, err
		}
		entry := found[key]
		if now {
			entry.now, entry.many = value, count
		} else {
			entry.was, entry.some = value, count
		}
		found[key] = entry
	}
	return found, rows.Err()
}

// readingFindings is what one service's own row says.
func readingFindings(r model.ServiceReading, window string, compared bool) []model.Finding {
	var found []model.Finding
	add := func(weight float64, finding model.Finding) {
		finding.Service = r.Service
		finding.Weigh(weight)
		found = append(found, finding)
	}
	if r.Requests > 0 && r.Failed > 0 {
		now := share(r.Failed, r.Requests)
		was := share(r.WasFailed, r.WasRequests)
		// Five failures and one request in fifty, and either there was nothing to
		// compare with or it is clearly more than before.
		if r.Failed >= 5 && now >= 2 && (!compared || r.WasRequests == 0 || now >= was*1.5) {
			line := fmt.Sprintf("%s of %s requests in the last %s", count(r.Failed), count(r.Requests), spoken(window))
			if compared && r.WasRequests > 0 {
				line += fmt.Sprintf(", up from %s", percent(was))
			}
			add(100+now, model.Finding{Kind: "errors", Bad: true,
				Title: fmt.Sprintf("%s of requests to %s are failing", percent(now), r.Service),
				Line:  line + ".",
				Link:  pageLink("/traces", window, "service", r.Service, "severity", "ERROR"),
				Ask:   fmt.Sprintf("Why are requests to %s failing in the last %s?", r.Service, spoken(window))})
		}
	}
	if compared && r.WasEvents >= 20 && r.Events == 0 {
		add(90, model.Finding{Kind: "quiet", Bad: true,
			Title: r.Service + " has gone quiet",
			Line:  fmt.Sprintf("Nothing in the last %s, after %s events in the %s before.", spoken(window), count(r.WasEvents), spoken(window)),
			Link:  pageLink("/logs", "24h", "service", r.Service),
			Ask:   fmt.Sprintf("When did %s stop sending telemetry, and what was the last thing it said?", r.Service)})
	}
	return found
}

// numbersInside is what differs between two copies of one message: ids, counts,
// addresses, quoted values. Taken out, "user 81 not found" and "user 82 not found"
// are the same problem.
var numbersInside = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f-]{27}\b|\b0x[0-9a-f]+\b|\b[0-9a-f]{12,}\b|"[^"]{1,80}"|'[^']{1,80}'|\d+(?:[.:]\d+)*`)

func fingerprint(message string) string { return strings.ToLower(messageShape(message)) }

// messageShape is the first line of a message with its numbers taken out: what two
// copies of one error have in common, still readable.
func messageShape(message string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(message), "\n")
	if len(line) > 200 {
		line = strings.ToValidUTF8(line[:200], "")
	}
	return numbersInside.ReplaceAllString(line, "#")
}

// The same thing as a function in SQL, so a panel can group by it: the message_shape
// column. Read as it is asked for, and part of no index or table, so a database
// guard has written still opens in anything that has never heard of it.
func init() {
	sqlite.MustRegisterDeterministicScalarFunction("guard_message_shape", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		message, _ := args[0].(string)
		return messageShape(message), nil
	})
}

// errorFindings groups the error lines and names the ones that were not there
// before, or are there a great deal more.
func (s *Store) errorFindings(at span, compared bool) ([]model.Finding, error) {
	// The newest few thousand of each window. A service that logs more errors than
	// that has made the list already, by its first few.
	type group struct {
		service, example string
		now, was         int
	}
	groups := map[string]*group{}
	for _, half := range []struct {
		from, to int64
		now      bool
	}{{at.from, at.to, true}, {at.was, at.from, false}} {
		rows, err := s.rdb.Query(`SELECT service, CASE WHEN message <> '' THEN message ELSE name END
FROM events WHERE signal = 'logs' AND timestamp_ns >= ? AND timestamp_ns < ? AND `+failed+`
ORDER BY timestamp_ns DESC LIMIT 4000`, half.from, half.to+1)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var service, message string
			if err := rows.Scan(&service, &message); err != nil {
				rows.Close()
				return nil, err
			}
			key := service + "\x00" + fingerprint(message)
			entry := groups[key]
			if entry == nil {
				entry = &group{service: service, example: message}
				groups[key] = entry
			}
			if half.now {
				entry.now++
			} else {
				entry.was++
			}
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	var found []model.Finding
	for _, g := range groups {
		fresh := compared && g.was == 0 && g.now >= 2
		more := g.was > 0 && g.now >= 10 && g.now >= g.was*3
		loud := !compared && g.now >= 10
		if !fresh && !more && !loud {
			continue
		}
		example := firstLine(g.example, 120)
		finding := model.Finding{Kind: "new", Bad: true, Service: g.service,
			Title: example,
			Link:  pageLink("/logs", at.text, "service", g.service, "severity", "ERROR"),
			Ask:   fmt.Sprintf("What is behind this error in %s, and what happens around it: %q", g.service, example)}
		times := count(g.now) + " times"
		switch {
		case fresh:
			finding.Line = fmt.Sprintf("New in %s: %s in the last %s, never in the %s before.", g.service, times, spoken(at.text), spoken(at.text))
			finding.Weigh(70 + math.Log2(float64(g.now)))
		case more:
			finding.Kind = "errors"
			finding.Line = fmt.Sprintf("%s logged it %s in the last %s, up from %s.", g.service, times, spoken(at.text), count(g.was))
			finding.Weigh(60 + math.Log2(float64(g.now)))
		default:
			finding.Kind = "errors"
			finding.Line = fmt.Sprintf("%s logged it %s in the last %s.", g.service, times, spoken(at.text))
			finding.Weigh(50 + math.Log2(float64(g.now)))
		}
		found = append(found, finding)
	}
	return found, nil
}

// slowFindings is the routes whose slowest twentieth got a good deal slower.
func (s *Store) slowFindings(at span, compared bool) ([]model.Finding, error) {
	if !compared {
		return nil, nil
	}
	routes, err := s.p95By("route", at)
	if err != nil {
		return nil, err
	}
	var found []model.Finding
	for key, p := range routes {
		service, route := key[0], key[1]
		if p.many < 20 || p.some < 20 || p.now < 1.5*p.was || p.now-p.was < 100 {
			continue
		}
		finding := model.Finding{Kind: "slow", Service: service,
			Title: fmt.Sprintf("%s got slower", route),
			Line:  fmt.Sprintf("The slowest 5%% now take %s or more, up from %s, over %s requests to %s.", milliseconds(p.now), milliseconds(p.was), count(p.many), service),
			Link:  pageLink("/traces", at.text, "service", service, "q", route),
			Ask:   fmt.Sprintf("Why did %s on %s get slower in the last %s?", route, service, spoken(at.text))}
		finding.Weigh(55 + math.Min(p.now/p.was, 10))
		found = append(found, finding)
	}
	return found, nil
}

// metricFindings is the metrics whose average has left the range it moved in.
//
// Three standard deviations and a quarter of its own size, both: a flat metric
// has a deviation of nothing, and a wild one is always far from its average.
func (s *Store) metricFindings(at span, compared bool) ([]model.Finding, error) {
	if !compared {
		return nil, nil
	}
	rows, err := s.rdb.Query(`SELECT service, name, MAX(unit), timestamp_ns >= ? AS now,
COUNT(*), AVG(metric_value), AVG(metric_value * metric_value)
FROM events WHERE signal = 'metrics' AND metric_value IS NOT NULL AND timestamp_ns >= ? AND timestamp_ns <= ?
AND LOWER(metric_type) NOT LIKE '%sum%' AND LOWER(metric_type) NOT LIKE '%counter%'
GROUP BY service, name, now`, at.from, at.was, at.to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type pair struct {
		unit             string
		now, was, spread float64
		many, some       int
	}
	metrics := map[[2]string]*pair{}
	for rows.Next() {
		var key [2]string
		var unit string
		var now bool
		var points int
		var mean, square float64
		if err := rows.Scan(&key[0], &key[1], &unit, &now, &points, &mean, &square); err != nil {
			return nil, err
		}
		entry := metrics[key]
		if entry == nil {
			entry = &pair{unit: unit}
			metrics[key] = entry
		}
		if now {
			entry.now, entry.many = mean, points
		} else {
			entry.was, entry.some = mean, points
			entry.spread = math.Sqrt(math.Max(0, square-mean*mean))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var found []model.Finding
	for key, m := range metrics {
		moved := math.Abs(m.now - m.was)
		if m.many < 10 || m.some < 10 || moved < 3*m.spread || moved < math.Abs(m.was)/4 || moved == 0 {
			continue
		}
		way := "up"
		if m.now < m.was {
			way = "down"
		}
		finding := model.Finding{Kind: "metric", Service: key[0],
			Title: fmt.Sprintf("%s is %s", key[1], way),
			Line:  fmt.Sprintf("Averaging %s over the last %s, from %s before, in %s.", measured(m.now, m.unit), spoken(at.text), measured(m.was, m.unit), key[0]),
			Link:  pageLink("/metrics", at.text, "service", key[0], "name", key[1]),
			Ask:   fmt.Sprintf("Why did the metric %s in %s go %s in the last %s?", key[1], key[0], way, spoken(at.text))}
		finding.Weigh(30)
		found = append(found, finding)
	}
	return found, nil
}

// watchedFindings is what guard is already watching from outside: a machine that
// does not answer or is nearly full, and a service check that fails.
func (s *Store) watchedFindings() ([]model.Finding, error) {
	nodes, err := s.Nodes()
	if err != nil {
		return nil, err
	}
	var found []model.Finding
	for _, node := range nodes {
		link := "/cluster/" + strconv.FormatInt(node.ID, 10)
		if down, ok := node.Measure("down"); ok && down > 0 {
			finding := model.Finding{Kind: "machine", Bad: true, Title: node.Name + " is not answering its health check",
				Line: "Checked " + ago(node.CheckedAt) + ".", Link: link, Ask: "What was running on " + node.Name + " and what did it last report?"}
			finding.Weigh(120)
			found = append(found, finding)
		}
		for _, limit := range []struct {
			metric, name string
			over         float64
		}{{"disk_percent", "disk", 85}, {"mem_percent", "memory", 92}, {"cpu_percent", "CPU", 92}} {
			value, ok := node.Measure(limit.metric)
			if !ok || value < limit.over {
				continue
			}
			finding := model.Finding{Kind: "machine", Title: fmt.Sprintf("%s is at %.0f%% %s", node.Name, value, limit.name),
				Line: "From the machine's own reading.", Link: link,
				Ask: fmt.Sprintf("Which services run on %s, and is anything there busier than usual?", node.Name)}
			finding.Weigh(40 + value/10)
			found = append(found, finding)
		}
	}
	checks, err := s.HealthChecks()
	if err != nil {
		return nil, err
	}
	for _, check := range checks {
		if !check.Enabled || check.Status != model.StatusDown {
			continue
		}
		finding := model.Finding{Kind: "check", Bad: true, Title: check.Name + " is down",
			Line: "Its service check is failing.", Link: "/checks", Ask: "What do the logs and requests say about " + check.Name + " since it went down?"}
		finding.Weigh(130)
		found = append(found, finding)
	}
	return found, nil
}

// spoken is a window the way a sentence says it: "in the last hour".
func spoken(window string) string {
	switch window {
	case "15m":
		return "15 minutes"
	case "1h":
		return "hour"
	case "6h":
		return "6 hours"
	case "24h":
		return "day"
	}
	return window
}

// pageLink is a page narrowed to a window and whatever else is named.
func pageLink(page, window string, pairs ...string) string {
	values := url.Values{"range": {window}}
	for i := 0; i+1 < len(pairs); i += 2 {
		values.Set(pairs[i], pairs[i+1])
	}
	return page + "?" + values.Encode()
}

func share(part, whole int) float64 {
	if whole <= 0 {
		return 0
	}
	return 100 * float64(part) / float64(whole)
}

func percent(value float64) string {
	if value > 0 && value < 1 {
		return "under 1%"
	}
	return strconv.Itoa(int(math.Round(value))) + "%"
}

// count writes 12400 as 12,400.
func count(n int) string {
	text := strconv.Itoa(n)
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + "," + text[i:]
	}
	return text
}

func milliseconds(ms float64) string {
	switch {
	case ms >= 60_000:
		return strconv.FormatFloat(ms/60_000, 'f', 1, 64) + " min"
	case ms >= 1000:
		return strconv.FormatFloat(ms/1000, 'f', 2, 64) + "s"
	default:
		return strconv.Itoa(int(math.Round(ms))) + "ms"
	}
}

func measured(value float64, unit string) string {
	text := strconv.FormatFloat(value, 'g', 4, 64)
	if math.Abs(value) >= 1000 && math.Abs(value) < 1e9 {
		text = count(int(math.Round(value)))
	}
	if unit = strings.Trim(unit, "{}"); unit == "" || unit == "1" {
		return text
	}
	return text + " " + unit
}

func firstLine(text string, limit int) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if runes := []rune(line); len(runes) > limit {
		return strings.TrimSpace(string(runes[:limit])) + "…"
	}
	return line
}

func ago(at time.Time) string {
	if at.IsZero() {
		return "never"
	}
	return humaniseAge(time.Since(at)) + " ago"
}

// ---------------------------------------------------------------------------
// What a field holds
// ---------------------------------------------------------------------------

// FieldValues is the commonest values a field has had lately: what the panel
// builder offers under "Value", so nobody has to remember whether it is GET or
// get, and what an agent asks before it filters on one.
//
// Counted over the newest events that match the signal and not over all of them:
// a suggestion that took a table scan is one that arrives after it was typed.
func (s *Store) FieldValues(field, signal, match string, limit int) ([]model.FieldValue, error) {
	resolved, err := resolveField(field)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	b := &builder{}
	b.write("SELECT CAST(v AS TEXT) AS value, COUNT(*) AS n FROM (SELECT ").writeExpr(resolved).write(" AS v FROM events")
	if signal != "" {
		b.write(" WHERE signal = ?", signal)
	}
	b.write(" ORDER BY id DESC LIMIT 20000) WHERE v IS NOT NULL AND v <> ''")
	if match != "" {
		b.write(" AND LOWER(CAST(v AS TEXT)) LIKE ?", "%"+strings.ToLower(match)+"%")
	}
	b.write(" GROUP BY value ORDER BY n DESC, value LIMIT ?", limit)
	rows, err := s.rdb.Query(b.String(), b.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := []model.FieldValue{}
	for rows.Next() {
		var value sql.NullString
		var entry model.FieldValue
		if err := rows.Scan(&value, &entry.Count); err != nil {
			return nil, err
		}
		entry.Value = firstLine(value.String, 200)
		values = append(values, entry)
	}
	return values, rows.Err()
}
