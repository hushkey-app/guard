package assistant

// The tools: one list, used by the dashboard's Ask and by /v1/mcp.
//
// Each takes what a model is likely to send rather than what the store wants. A
// number where a string belongs, "requests" for traces and "http.route" without
// its prefix all mean something, and refusing them costs a round trip and a cent
// to teach a lesson nobody keeps. What cannot be understood comes back as a
// sentence saying what would have been.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hushkey-app/guard/internal/changes"
	"github.com/hushkey-app/guard/internal/telemetry"
	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// resultLimit is the most one tool may answer, in bytes: about four thousand
// tokens, which is a page of logs and more than anybody reads.
const resultLimit = 16_000

// Session is one conversation's use of the tools, or one MCP call's.
type Session struct {
	store *telemetry.Store
	now   time.Time
	zone  *time.Location
	// draft, when set, is where a drafted panel or rule goes: the dashboard's
	// half. Without it the tools that save are offered instead, and only to a key
	// that may.
	draft    func(Draft)
	drafts   int
	canWrite bool
	// admin is whether the asker may read what only an admin may: the alert rules,
	// their destinations and the deploys. The tools answer to the same list the
	// pages do, or a question would be the way around it.
	admin bool

	attributes map[string]string
}

// NewSession is a set of tools that only read. zone is an IANA name; one that is
// not known is UTC.
func NewSession(store *telemetry.Store, zone string) *Session {
	location, err := time.LoadLocation(zone)
	if err != nil || zone == "" || zone == "Local" {
		location = time.UTC
	}
	return &Session{store: store, now: time.Now(), zone: location, admin: true}
}

// Result is a tool's answer. Failed says it is a sentence about what went wrong.
type Result struct {
	Text   string
	Failed bool
}

// Tool is one thing a model may do.
type Tool struct {
	Name, Title, Description string
	Schema                   map[string]any
	// Writes marks the ones that save something, and Admin the ones that read what
	// only an admin may.
	Writes, Admin bool

	run func(*Session, json.RawMessage) (answer any, say string, err error)
}

// Tools is what this session may use.
func (s *Session) Tools() []Tool {
	tools := readTools()
	switch {
	case s.draft != nil:
		tools = append(tools, draftTools()...)
	case s.canWrite:
		tools = append(tools, saveTools()...)
	}
	if !s.admin {
		tools = slices.DeleteFunc(tools, func(tool Tool) bool { return tool.Admin })
	}
	return tools
}

// Call runs one. say is what it did, in words for the person waiting.
//
// Every answer passes through scrub here and nowhere else.
func (s *Session) Call(name string, arguments []byte) (result Result, say string) {
	defer func() {
		// A tool reads whatever an exporter sent. One surprising record should cost
		// one tool call and not the conversation.
		if problem := recover(); problem != nil {
			slog.Error("an assistant tool panicked", slog.String("tool", name), slog.Any("panic", problem))
			result, say = Result{Text: "guard could not do that", Failed: true}, ""
		}
	}()
	for _, tool := range s.Tools() {
		if tool.Name != name {
			continue
		}
		if len(bytes.TrimSpace(arguments)) == 0 {
			arguments = []byte("{}")
		}
		answer, say, err := tool.run(s, arguments)
		if err != nil {
			text := err.Error()
			if errors.As(err, new(unknownArgument)) {
				text += " here. " + name + " takes " + tool.takes()
			}
			return Result{Text: scrub(text), Failed: true}, ""
		}
		var body bytes.Buffer
		encoder := json.NewEncoder(&body)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(answer); err != nil {
			return Result{Text: "guard could not write that down: " + err.Error(), Failed: true}, ""
		}
		text := scrub(strings.TrimSpace(body.String()))
		if len(text) > resultLimit {
			text = strings.ToValidUTF8(text[:resultLimit], "") + "\n…cut here. Narrow the time range, add a filter or lower the limit to see the rest."
		}
		return Result{Text: text}, say
	}
	return Result{Text: "there is no tool called " + name, Failed: true}, ""
}

func toolSpecs(tools []Tool) []toolSpec {
	specs := make([]toolSpec, 0, len(tools))
	for _, tool := range tools {
		specs = append(specs, toolSpec{Type: "function", Name: tool.Name, Description: tool.Description, Parameters: tool.Schema})
	}
	return specs
}

// ---------------------------------------------------------------------------
// What the tools take
// ---------------------------------------------------------------------------

func object(properties map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": properties, "required": required}
}

func text(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func oneOf(description string, values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values, "description": description}
}

func number(description string) map[string]any {
	return map[string]any{"type": "number", "description": description}
}

func whole(description string) map[string]any {
	return map[string]any{"type": "integer", "description": description}
}

func merge(sets ...map[string]any) map[string]any {
	merged := map[string]any{}
	for _, set := range sets {
		for name, schema := range set {
			merged[name] = schema
		}
	}
	return merged
}

var windowArgs = map[string]any{
	"range": text(`How far back from now: "15m", "1h", "6h", "24h", "7d" or "all". Default 1h.`),
	"from":  text("Start of an exact window instead of range, RFC 3339."),
	"to":    text("End of that window, RFC 3339. Default now."),
}

var narrowArgs = map[string]any{
	"signal": oneOf("requests counts what somebody asked of a service, one each. traces counts every step inside them as well: database calls, calls to other services. Default: everything.", "logs", "requests", "traces", "metrics"),
	"filters": map[string]any{
		"type": "array",
		"description": "All of them have to match. A field is a column (service, severity, name, message, kind, duration_ms, value, trace_id, instance) " +
			"or an attribute key (http.route, http.response.status_code). For failures use severity contains error.",
		"items": object(map[string]any{
			"field": text("Column or attribute key."),
			"op":    oneOf("How to compare.", "eq", "ne", "contains", "prefix", "gt", "gte", "lt", "lte", "exists", "missing"),
			"value": text("What to compare with. Leave out for exists and missing."),
		}, "field", "op"),
	},
}

var measureArgs = map[string]any{
	"metric":   text("Name of one metric. Sets signal, value and the filter on its name."),
	"agg":      oneOf("What to work out. count needs no value. Default count, or avg with a metric.", model.Aggregations...),
	"value":    text("The number to work it out of: duration_ms for requests (the default there), value for metrics, or an attribute key."),
	"group_by": text("Split by this column or attribute key: one line per value, or one bar. For log messages use message_shape: the numbers and ids are taken out, so the same error counts as one."),
	"bucket":   text(`Time between points: "1m", "5m", "1h" or "auto".`),
	"limit":    whole("How many bars, or dots."),
}

// loose is a string that may arrive as a number or a boolean.
type loose string

func (l *loose) UnmarshalJSON(raw []byte) error {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	switch value := value.(type) {
	case nil:
		*l = ""
	case string:
		*l = loose(value)
	case json.Number:
		*l = loose(value.String())
	case bool:
		*l = loose(strconv.FormatBool(value))
	default:
		return fmt.Errorf("expected text, got %s", raw)
	}
	return nil
}

func (l loose) number() (float64, bool) {
	value, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(string(l), "%")), 64)
	return value, err == nil && !math.IsNaN(value) && !math.IsInf(value, 0)
}

func (l loose) count() int {
	value, _ := l.number()
	return int(math.Max(0, math.Min(value, 1e6)))
}

type queryArgs struct {
	Signal  string `json:"signal"`
	Filters []struct {
		Field string `json:"field"`
		Op    string `json:"op"`
		Value loose  `json:"value"`
	} `json:"filters"`
	Range   loose  `json:"range"`
	From    string `json:"from"`
	To      string `json:"to"`
	Metric  string `json:"metric"`
	Agg     string `json:"agg"`
	Value   string `json:"value"`
	GroupBy string `json:"group_by"`
	X       string `json:"x"`
	Bucket  loose  `json:"bucket"`
	Buckets loose  `json:"buckets"`
	Limit   loose  `json:"limit"`
	Max     loose  `json:"max"`
	Warn    loose  `json:"warn"`
	Crit    loose  `json:"critical"`
	Order   string `json:"order"`
	TraceID string `json:"trace_id"`
}

// decode refuses an argument it does not know. Left out in silence, "measure": "p95"
// draws a panel called Slowest routes that ranks them by how often they are used.
func decode(raw json.RawMessage, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(into)
	if err == nil {
		return nil
	}
	if name, unknown := strings.CutPrefix(err.Error(), "json: unknown field "); unknown {
		return unknownArgument(name)
	}
	return fmt.Errorf("those arguments could not be read: %w", err)
}

type unknownArgument string

func (name unknownArgument) Error() string { return "there is no argument called " + string(name) }

// takes is every argument of a tool, and of what is inside them, for the answer to
// one that does not exist.
func (t Tool) takes() string {
	properties, _ := t.Schema["properties"].(map[string]any)
	names := []string{}
	for name, schema := range properties {
		schema, _ := schema.(map[string]any)
		inside, _ := schema["properties"].(map[string]any)
		if items, ok := schema["items"].(map[string]any); ok {
			inside, _ = items["properties"].(map[string]any)
		}
		if len(inside) > 0 {
			name += " (" + strings.Join(slices.Sorted(maps.Keys(inside)), ", ") + ")"
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func signalNamed(name string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "all", "any":
		return "", nil
	case "log", "logs":
		return "logs", nil
	case "trace", "traces", "span", "spans", "request", "requests":
		return "traces", nil
	case "metric", "metrics":
		return "metrics", nil
	}
	return "", fmt.Errorf("signal is logs, requests, traces or metrics, not %q", name)
}

// fieldNamed turns what a model calls a field into guard's name for it.
func (s *Session) fieldNamed(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || model.ValidField(name) {
		return name, nil
	}
	switch strings.ToLower(name) {
	case "time", "ts":
		return "timestamp", nil
	case "duration", "latency", "duration_millis":
		return "duration_ms", nil
	case "level", "status", "severity_text":
		return "severity", nil
	case "body", "msg", "text":
		return "message", nil
	case "service.name":
		return "service", nil
	case "route", "path":
		return "attr:http.route", nil
	case "status_code", "http_status":
		return "attr:http.response.status_code", nil
	}
	if strings.ContainsAny(name, ".") {
		return "attr:" + name, nil
	}
	if s.attributes == nil {
		s.attributes = map[string]string{}
		catalogue, err := s.store.FieldCatalog()
		if err != nil {
			return "", err
		}
		for _, attribute := range catalogue.Attributes {
			s.attributes[strings.ToLower(strings.TrimPrefix(attribute.Ref, "attr:"))] = attribute.Ref
		}
	}
	if ref, ok := s.attributes[strings.ToLower(name)]; ok {
		return ref, nil
	}
	return "", fmt.Errorf("there is no field called %q here — the fields tool lists them", name)
}

func (s *Session) instant(text string) (time.Time, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return time.Time{}, nil
	}
	if at, err := time.Parse(time.RFC3339, text); err == nil {
		return at.UTC(), nil
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if at, err := time.ParseInLocation(layout, text, s.zone); err == nil {
			return at.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("%q is not a time — write it like %s", text, s.now.In(s.zone).Format(time.RFC3339))
}

var fromAServer = model.Condition{Field: "kind", Op: "eq", Value: "SERVER"}

// onlyRequests keeps what a server answered, which is what "requests" means on the
// dashboard as well. Not where the kind is already chosen, and not where nothing
// that arrives says it is a server: there it would be a filter that hides it all.
func (s *Session) onlyRequests(signal string, q *model.ViewQuery) error {
	signal = strings.ToLower(strings.TrimSpace(signal))
	if signal != "request" && signal != "requests" {
		return nil
	}
	if slices.ContainsFunc(q.Filters, func(filter model.Condition) bool { return filter.Field == "kind" }) {
		return nil
	}
	servers, err := s.store.AnyServerSpan()
	if err == nil && servers {
		q.Filters = append([]model.Condition{fromAServer}, q.Filters...)
	}
	return err
}

// query is the arguments as guard's own question.
func (s *Session) query(args queryArgs, window string) (model.ViewQuery, error) {
	var q model.ViewQuery
	var err error
	if q.Signal, err = signalNamed(args.Signal); err != nil {
		return q, err
	}
	for _, filter := range args.Filters {
		condition := model.Condition{Op: strings.ToLower(strings.TrimSpace(filter.Op)), Value: string(filter.Value)}
		switch condition.Op {
		case "", "=", "==", "is", "equals":
			condition.Op = "eq"
		case "!=", "not":
			condition.Op = "ne"
		case ">":
			condition.Op = "gt"
		case ">=":
			condition.Op = "gte"
		case "<":
			condition.Op = "lt"
		case "<=":
			condition.Op = "lte"
		case "like":
			condition.Op = "contains"
		}
		if condition.Field, err = s.fieldNamed(filter.Field); err != nil {
			return q, err
		}
		if condition.Field == "" {
			return q, errors.New("a filter needs a field")
		}
		q.Filters = append(q.Filters, condition)
	}
	if err := s.onlyRequests(args.Signal, &q); err != nil {
		return q, err
	}
	if q.From, err = s.instant(args.From); err != nil {
		return q, err
	}
	if q.To, err = s.instant(args.To); err != nil {
		return q, err
	}
	if q.From.IsZero() && q.To.IsZero() {
		if q.Range = strings.ToLower(strings.TrimSpace(string(args.Range))); q.Range == "" {
			q.Range = window
		}
	} else if q.To.IsZero() {
		q.To = s.now.UTC()
	}
	q.Agg = strings.ToLower(strings.TrimSpace(args.Agg))
	for _, field := range []struct {
		from string
		to   *string
	}{{args.Value, &q.Value}, {args.GroupBy, &q.GroupBy}, {args.X, &q.X}} {
		if *field.to, err = s.fieldNamed(field.from); err != nil {
			return q, err
		}
	}
	if metric := strings.TrimSpace(args.Metric); metric != "" {
		q.Signal = "metrics"
		q.Filters = append(q.Filters, model.Condition{Field: "name", Op: "eq", Value: metric})
		if q.Value == "" {
			q.Value = "value"
		}
		if q.Agg == "" {
			q.Agg = "avg"
		}
	}
	if q.Value == "" && q.Agg != "" && q.Agg != "count" {
		switch q.Signal {
		case "traces":
			q.Value = "duration_ms"
		case "metrics":
			q.Value = "value"
		}
	}
	q.Bucket, q.Order, q.TraceID = strings.TrimSpace(string(args.Bucket)), args.Order, strings.TrimSpace(args.TraceID)
	q.Buckets, q.Limit = min(args.Buckets.count(), 200), min(args.Limit.count(), 2000)
	q.Max, _ = args.Max.number()
	q.Warn, _ = args.Warn.number()
	q.Critical, _ = args.Crit.number()
	return q, nil
}

// ---------------------------------------------------------------------------
// Reading
// ---------------------------------------------------------------------------

func readTools() []Tool {
	return []Tool{
		{
			Name: "overview", Title: "What stands out",
			Description: "What is worth looking at right now, worked out by comparing the window with the one before it: new errors, failing or slower requests, " +
				"services that went quiet, metrics that moved, machines and checks that are down. Also one line per service with its requests, failures, p95 and errors in both windows. Start here.",
			Schema: object(map[string]any{"range": oneOf("The window. Default 1h.", "15m", "1h", "6h", "24h")}),
			run:    runOverview,
		},
		{
			Name: "fields", Title: "What is in the telemetry",
			Description: "Without a field: every service, metric name with its unit, column and attribute key this Guard has seen. With a field: its commonest values and how often each came up. " +
				"Use it before filtering on something you have not seen yet.",
			Schema: object(map[string]any{
				"field":  text("Column or attribute key to list the values of."),
				"signal": narrowArgs["signal"],
				"search": text("Only names or values that contain this."),
			}),
			run: runFields,
		},
		{
			Name: "query", Title: "Measure something",
			Description: "Counts or measures telemetry. Panel timeseries for change over time, bar for a ranking, stat for one number compared with the window before, histogram for how values are spread. " +
				"Examples: failed requests per route = panel bar, signal requests, filters severity contains error, group_by http.route. Response time = agg p95, signal requests.",
			Schema: object(merge(map[string]any{
				"panel": oneOf("The layout of the answer. Default timeseries.", "timeseries", "bar", "stat", "histogram"),
			}, narrowArgs, measureArgs, windowArgs)),
			run: runQuery,
		},
		{
			Name: "search", Title: "Read the records",
			Description: "The logs, requests or metric points themselves, with their attributes, and how many matched in all. Use it to read what an error says, or to find a trace_id.",
			Schema: object(merge(map[string]any{
				"text":  text("Words to find in the message, name or attributes."),
				"order": oneOf("Default newest.", "newest", "oldest", "slowest"),
				"limit": whole("How many to read, up to 50. Default 15."),
			}, narrowArgs, windowArgs)),
			run: runSearch,
		},
		{
			Name: "trace", Title: "Open one request",
			Description: "One request from start to end: every step in order with its service, start and duration, and the log lines written during it. Shows where the time went and where it failed.",
			Schema:      object(map[string]any{"trace_id": text("From a record that search returned.")}, "trace_id"),
			run:         runTrace,
		},
		{
			Name: "list_panels", Title: "The saved panels",
			Description: "The panels on the Views page: what each one measures, and the alert it carries if it has one.",
			Schema:      object(map[string]any{}),
			run:         runListPanels,
		},
		{
			Name: "list_alerts", Title: "The alert rules", Admin: true,
			Description: "Every rule that is watching something and whether it is firing, the destinations an alert can be sent to, and what can be measured on a machine.",
			Schema:      object(map[string]any{}),
			run:         runListAlerts,
		},
		{
			Name: "list_machines", Title: "The machines and checks",
			Description: "The machines Guard watches: health, CPU, memory and disk, the containers on each and the services that report from it. Also the service checks and whether each passes.",
			Schema:      object(map[string]any{}),
			run:         runListMachines,
		},
		{
			Name: "recent_deploys", Title: "The last deploys", Admin: true,
			Description: "What was put on which machines and when, newest first, with the version before it and how it went. Compare the times with when a problem started.",
			Schema:      object(map[string]any{"limit": whole("Default 10.")}),
			run:         runDeploys,
		},
	}
}

func runOverview(s *Session, raw json.RawMessage) (any, string, error) {
	var args struct {
		Range string `json:"range"`
	}
	if err := decode(raw, &args); err != nil {
		return nil, "", err
	}
	if err := (model.FindingsQuery{Range: args.Range}).Validate(); err != nil {
		return nil, "", err
	}
	found, err := s.store.Findings(args.Range)
	if err != nil {
		return nil, "", err
	}
	items := []map[string]any{}
	for _, item := range found.Items {
		entry := map[string]any{"kind": item.Kind, "what": item.Title, "detail": item.Line, "page": item.Link}
		if item.Service != "" {
			entry["service"] = item.Service
		}
		items = append(items, entry)
	}
	services := []map[string]any{}
	for i, r := range found.Services {
		if i == 40 {
			break
		}
		services = append(services, map[string]any{"service": r.Service,
			"requests": pair(r.Requests, r.WasRequests), "failed": pair(r.Failed, r.WasFailed),
			"p95_ms": []float64{round(r.P95MS), round(r.WasP95MS)}, "log_lines": r.Logs, "error_lines": pair(r.ErrorLogs, r.WasErrorLogs)})
	}
	answer := map[string]any{"window": found.Range, "worth_a_look": items, "services": services,
		"note": "Pairs are [this window, the one before it]."}
	if len(items) == 0 {
		answer["note"] = "Nothing stands out against the window before it. Pairs are [this window, the one before it]."
	}
	if !found.Compared {
		answer["note"] = "There is no telemetry from before this window, so nothing could be compared. Pairs are [this window, the one before it]."
	}
	return answer, "Compared the last " + found.Range + " with the " + found.Range + " before", nil
}

func pair(now, was int) []int { return []int{now, was} }

// round keeps four figures: 1234.5678 milliseconds is 1235, and every digit past
// that is paid for by the token.
func round(value float64) float64 {
	if value == 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	scale := math.Pow(10, 3-math.Floor(math.Log10(math.Abs(value))))
	if scale < 1 {
		return math.Round(value)
	}
	return math.Round(value*scale) / scale
}

func runFields(s *Session, raw json.RawMessage) (any, string, error) {
	var args struct {
		Field  string `json:"field"`
		Signal string `json:"signal"`
		Search string `json:"search"`
	}
	if err := decode(raw, &args); err != nil {
		return nil, "", err
	}
	signal, err := signalNamed(args.Signal)
	if err != nil {
		return nil, "", err
	}
	if args.Field != "" {
		field, err := s.fieldNamed(args.Field)
		if err != nil {
			return nil, "", err
		}
		values, err := s.store.FieldValues(field, signal, args.Search, 60)
		if err != nil {
			return nil, "", err
		}
		return map[string]any{"field": strings.TrimPrefix(field, "attr:"), "values": values,
			"note": "Counted over the newest 20,000 records."}, "Looked up what " + strings.TrimPrefix(field, "attr:") + " can be", nil
	}
	catalogue, err := s.store.FieldCatalog()
	if err != nil {
		return nil, "", err
	}
	match := func(name string) bool { return strings.Contains(strings.ToLower(name), strings.ToLower(args.Search)) }
	columns, attributes := []string{}, []string{}
	for _, column := range catalogue.Columns {
		if match(column.Ref) {
			columns = append(columns, column.Ref)
		}
	}
	for _, attribute := range catalogue.Attributes {
		if key := strings.TrimPrefix(attribute.Ref, "attr:"); match(key) && len(attributes) < 150 {
			attributes = append(attributes, key)
		}
	}
	metrics, err := s.store.MetricList()
	if err != nil {
		return nil, "", err
	}
	kept := []map[string]string{}
	for _, metric := range metrics {
		if match(metric["name"]) {
			kept = append(kept, metric)
		}
	}
	services, err := s.store.FieldValues("service", signal, "", 100)
	if err != nil {
		return nil, "", err
	}
	return map[string]any{"services": services, "metrics": kept, "columns": columns, "attributes": attributes},
		"Looked up which services, metrics and fields there are", nil
}

func runQuery(s *Session, raw json.RawMessage) (any, string, error) {
	var args struct {
		queryArgs
		Panel string `json:"panel"`
	}
	if err := decode(raw, &args); err != nil {
		return nil, "", err
	}
	q, err := s.query(args.queryArgs, "1h")
	if err != nil {
		return nil, "", err
	}
	if args.Panel == "" {
		args.Panel = "timeseries"
	}
	if args.Panel == "histogram" && q.Value == "" {
		q.Value = "duration_ms"
	}
	frame, err := s.store.RunView(args.Panel, q)
	if err != nil {
		return nil, "", err
	}
	return s.summarise(frame, q.Normalize(args.Panel)), "Measured " + describe(q), nil
}

// describe is a query in a few words, for the line that says what was looked at.
func describe(q model.ViewQuery) string {
	what := map[string]string{"logs": "log lines", "traces": "steps of requests", "metrics": "metric points"}[q.Signal]
	if slices.Contains(q.Filters, fromAServer) {
		what = "requests"
	}
	if what == "" {
		what = "events"
	}
	if q.Agg != "" && q.Agg != "count" && q.Value != "" {
		value := map[string]string{"duration_ms": "response time", "value": "the metric"}[q.Value]
		if value == "" {
			value = strings.TrimPrefix(q.Value, "attr:")
		}
		for _, filter := range q.Filters {
			if q.Value == "value" && filter.Field == "name" && filter.Op == "eq" {
				value = filter.Value
			}
		}
		what = value
	}
	var service string
	for _, filter := range q.Filters {
		if filter.Field == "service" && filter.Op == "eq" {
			service = filter.Value
		}
		if filter.Field == "severity" && strings.Contains(strings.ToLower(filter.Value), "err") {
			what = map[string]string{"logs": "errors", "traces": "failed requests"}[q.Signal]
			if what == "" {
				what = "errors"
			}
		}
	}
	if q.GroupBy != "" {
		what += " by " + map[bool]string{true: "service", false: strings.TrimPrefix(q.GroupBy, "attr:")}[q.GroupBy == "service"]
	}
	if service != "" {
		what += " in " + service
	}
	if q.Range != "" && q.Range != "all" {
		what += ", last " + q.Range
	}
	return what
}

// summarise writes a frame down for a reader who pays by the word. Lines keep
// their points, because "when did it start" is most questions, and carry the
// figures a model would otherwise add up and get wrong.
func (s *Session) summarise(frame model.Frame, q model.ViewQuery) map[string]any {
	answer := map[string]any{"rows": len(frame.Rows)}
	if frame.Unit != "" {
		answer["unit"] = frame.Unit
	}
	if len(frame.Notes) > 0 {
		answer["notes"] = frame.Notes
	}
	if len(frame.Rows) == 0 {
		answer["empty"] = "Nothing matched. That is not a zero: there were no such records."
		return answer
	}
	switch frame.Shape {
	case model.ShapeTimeseries:
		type line struct {
			name   string
			points []string
			total  float64
			low    float64
			high   float64
			highAt string
			last   float64
			n      int
		}
		lines := map[string]*line{}
		var order []*line
		layout := "15:04"
		if from, to := q.Window(s.now); from.IsZero() || to.Sub(from) > 24*time.Hour {
			layout = "02 Jan 15:04"
		}
		if q.BucketSize(s.now) < time.Minute {
			layout = "15:04:05"
		}
		for _, row := range frame.Rows {
			if len(row) < 3 {
				continue
			}
			value, ok := asNumber(row[2])
			if !ok {
				continue
			}
			name := fmt.Sprint(row[1])
			l := lines[name]
			if l == nil {
				l = &line{name: name, low: value, high: math.Inf(-1)}
				lines[name] = l
				order = append(order, l)
			}
			at := s.clock(row[0], layout)
			if value > l.high {
				l.high, l.highAt = value, at
			}
			l.low, l.last, l.total, l.n = math.Min(l.low, value), value, l.total+value, l.n+1
			l.points = append(l.points, at+"="+strconv.FormatFloat(round(value), 'f', -1, 64))
		}
		sort.SliceStable(order, func(i, j int) bool { return order[i].total > order[j].total })
		// Six hundred points between them, the busiest lines first.
		series, budget := []map[string]any{}, 600
		for _, l := range order {
			entry := map[string]any{"lowest": round(l.low), "highest": round(l.high), "highest_at": l.highAt, "last": round(l.last)}
			if l.name != "" {
				entry["name"] = l.name
			}
			if q.Agg == "count" || q.Agg == "sum" {
				entry["total"] = round(l.total)
			} else {
				entry["average"] = round(l.total / float64(l.n))
			}
			if len(l.points) <= budget {
				entry["points"] = strings.Join(l.points, " ")
				budget -= len(l.points)
			}
			series = append(series, entry)
		}
		delete(answer, "rows")
		answer["bucket"], answer["series"] = q.BucketSize(s.now).String(), series
		answer["times"] = s.zone.String() + ". A time that is missing had no records. The last point is still filling up."
	case model.ShapeCategorical:
		bars := []map[string]any{}
		for _, row := range frame.Rows {
			if len(row) >= 2 {
				value, _ := asNumber(row[1])
				bars = append(bars, map[string]any{"name": cut(fmt.Sprint(row[0]), 160), "value": round(value)})
			}
		}
		delete(answer, "rows")
		answer["bars"] = bars
	case model.ShapeSingle:
		delete(answer, "rows")
		if value, ok := asNumber(frame.Rows[0][0]); ok {
			answer["value"] = round(value)
		}
		if len(frame.Rows[0]) > 1 {
			if value, ok := asNumber(frame.Rows[0][1]); ok {
				answer["window_before"] = round(value)
			}
		}
	case model.ShapeDistribution:
		spread := []string{}
		for _, row := range frame.Rows {
			if len(row) >= 3 {
				low, _ := asNumber(row[0])
				high, _ := asNumber(row[1])
				count, _ := asNumber(row[2])
				if count > 0 {
					spread = append(spread, fmt.Sprintf("%v–%v: %v", round(low), round(high), count))
				}
			}
		}
		delete(answer, "rows")
		answer["spread"] = spread
	}
	return answer
}

func asNumber(cell any) (float64, bool) {
	switch value := cell.(type) {
	case float64:
		return value, !math.IsNaN(value) && !math.IsInf(value, 0)
	case int64:
		return float64(value), true
	case int:
		return float64(value), true
	}
	return 0, false
}

// clock is a frame's time cell, on the asker's clock.
func (s *Session) clock(cell any, layout string) string {
	switch at := cell.(type) {
	case time.Time:
		return at.In(s.zone).Format(layout)
	case string:
		if parsed, err := time.Parse(time.RFC3339Nano, at); err == nil {
			return parsed.In(s.zone).Format(layout)
		}
		return at
	case int64:
		return time.UnixMilli(at).In(s.zone).Format(layout)
	case float64:
		return time.UnixMilli(int64(at)).In(s.zone).Format(layout)
	}
	return fmt.Sprint(cell)
}

func cut(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}

func runSearch(s *Session, raw json.RawMessage) (any, string, error) {
	var args struct {
		queryArgs
		Text string `json:"text"`
	}
	if err := decode(raw, &args); err != nil {
		return nil, "", err
	}
	q, err := s.query(args.queryArgs, "1h")
	if err != nil {
		return nil, "", err
	}
	limit := args.Limit.count()
	if limit == 0 {
		limit = 15
	}
	found, err := s.store.Search(q, args.Text, args.Order, min(limit, 50))
	if err != nil {
		return nil, "", err
	}
	records := []map[string]any{}
	for _, event := range found.Events {
		records = append(records, s.event(event, false))
	}
	answer := map[string]any{"matched": found.Total, "records": records}
	if found.Total == 0 {
		answer["note"] = "Nothing matched in this window."
	}
	q.Agg, q.GroupBy = "", ""
	say := fmt.Sprintf("Read %d %s", len(records), describe(q))
	if args.Text != "" {
		say += " with “" + cut(args.Text, 40) + "”"
	}
	return answer, say, nil
}

// dull is attributes that describe the exporter and not the event.
var dull = []string{"telemetry.sdk.", "process.", "os.", "host.arch", "thread.", "otel.", "network.protocol."}

// event is one record, short enough to read many of or whole when it is the only
// one.
func (s *Session) event(e model.Event, full bool) map[string]any {
	message, value, keys := 400, 160, 14
	if full {
		message, value, keys = 6000, 1500, 60
	}
	entry := map[string]any{"id": e.ID, "time": e.Timestamp.In(s.zone).Format("2006-01-02T15:04:05.000Z07:00"), "signal": e.Signal, "service": e.Service}
	for name, field := range map[string]string{"name": e.Name, "severity": e.Severity, "message": e.Message, "trace_id": e.TraceID, "kind": e.Kind, "unit": e.Unit, "instance": e.Instance} {
		if field != "" {
			entry[name] = cut(field, message)
		}
	}
	if e.DurationMS > 0 {
		entry["duration_ms"] = round(e.DurationMS)
	}
	if e.Value != nil {
		entry["value"] = round(*e.Value)
	}
	names := make([]string, 0, len(e.Attributes))
	for name := range e.Attributes {
		keep := true
		for _, prefix := range dull {
			keep = keep && (full || !strings.HasPrefix(name, prefix))
		}
		if keep {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	attributes := map[string]any{}
	for i, name := range names {
		if i == keys {
			entry["more_attributes"] = len(names) - keys
			break
		}
		switch field := e.Attributes[name].(type) {
		case string:
			attributes[name] = cut(field, value)
		case float64, bool, nil:
			attributes[name] = field
		default:
			body, _ := json.Marshal(field)
			attributes[name] = cut(string(body), value)
		}
	}
	if len(attributes) > 0 {
		entry["attributes"] = attributes
	}
	return entry
}

// traceSteps is how many steps of one request are written out.
const traceSteps = 70

func runTrace(s *Session, raw json.RawMessage) (any, string, error) {
	var args struct {
		TraceID string `json:"trace_id"`
	}
	if err := decode(raw, &args); err != nil {
		return nil, "", err
	}
	id := strings.TrimSpace(args.TraceID)
	trace, err := s.store.Trace(id)
	if err != nil {
		return nil, "", fmt.Errorf("there is no request with trace_id %q — it may have been older than what guard keeps", id)
	}
	// A request with thousands of steps is one whose slow and failed ones are the
	// answer. Those are kept, in order, with what they hang from.
	keep := make([]bool, len(trace.Spans))
	if len(trace.Spans) > traceSteps {
		ranked := make([]int, len(trace.Spans))
		for i := range ranked {
			ranked[i] = i
		}
		weight := func(span model.TraceSpan) float64 {
			value := span.DurationMS
			if strings.Contains(strings.ToUpper(span.Severity), "ERROR") {
				value += 1e9
			}
			if span.Depth == 0 {
				value += 1e12
			}
			return value
		}
		sort.SliceStable(ranked, func(i, j int) bool { return weight(trace.Spans[ranked[i]]) > weight(trace.Spans[ranked[j]]) })
		for _, i := range ranked[:traceSteps] {
			keep[i] = true
		}
	}
	steps := []string{}
	for i, span := range trace.Spans {
		if len(trace.Spans) > traceSteps && !keep[i] {
			continue
		}
		step := fmt.Sprintf("%s%s (%s) at +%vms took %vms", strings.Repeat("  ", min(span.Depth, 12)), cut(span.Name, 160), span.Service, round(span.OffsetMS), round(span.DurationMS))
		if strings.Contains(strings.ToUpper(span.Severity), "ERROR") {
			step += " FAILED"
		}
		steps = append(steps, step)
	}
	answer := map[string]any{"trace_id": trace.TraceID, "start": trace.Start.In(s.zone).Format(time.RFC3339), "duration_ms": round(trace.DurationMS),
		"services": trace.Services, "failed_steps": trace.Errors, "steps": steps}
	if left := len(trace.Spans) - len(steps); left > 0 {
		answer["left_out"] = fmt.Sprintf("%d quicker steps that did not fail", left)
	}
	logs, err := s.store.Search(model.ViewQuery{Signal: "logs", Range: "all", Filters: []model.Condition{{Field: "trace_id", Op: "eq", Value: id}}}, "", "oldest", 25)
	if err == nil && len(logs.Events) > 0 {
		lines := []map[string]any{}
		for _, event := range logs.Events {
			lines = append(lines, map[string]any{"time": event.Timestamp.In(s.zone).Format("15:04:05.000"), "service": event.Service, "severity": event.Severity, "message": cut(event.Message, 500)})
		}
		answer["logs"] = lines
	}
	name := "a request"
	if len(trace.Spans) > 0 {
		name = cut(trace.Spans[0].Name, 60)
	}
	return answer, "Opened " + name + " step by step", nil
}

func runListPanels(s *Session, _ json.RawMessage) (any, string, error) {
	views, err := s.store.Views()
	if err != nil {
		return nil, "", err
	}
	names, err := s.destinations()
	if err != nil {
		return nil, "", err
	}
	panels := []map[string]any{}
	for _, view := range views {
		entry := map[string]any{"id": view.ID, "name": view.Name, "panel": view.Panel, "query": view.Query}
		if view.Alert != nil && view.Alert.Enabled {
			entry["alert"] = alertLine(*view.Alert, names)
		}
		panels = append(panels, entry)
	}
	return map[string]any{"panels": panels}, "Looked at the saved panels", nil
}

func (s *Session) destinations() (map[int64]string, error) {
	hooks, err := s.store.Webhooks()
	names := map[int64]string{}
	for _, hook := range hooks {
		names[hook.ID] = hook.Name
	}
	return names, err
}

func alertLine(alert model.ViewAlert, names map[int64]string) map[string]any {
	line := map[string]any{"when": alert.Op, "threshold": alert.Threshold, "for_minutes": float64(alert.ForSeconds) / 60, "destination": names[alert.WebhookID], "firing": alert.Firing}
	if alert.Firing {
		line["value"] = round(alert.Value)
	}
	return line
}

func runListAlerts(s *Session, _ json.RawMessage) (any, string, error) {
	names, err := s.destinations()
	if err != nil {
		return nil, "", err
	}
	monitors, err := s.store.Monitors()
	if err != nil {
		return nil, "", err
	}
	views, err := s.store.Views()
	if err != nil {
		return nil, "", err
	}
	machines, panels := []map[string]any{}, []map[string]any{}
	for _, rule := range monitors {
		where := rule.NodeName
		if rule.NodeID == 0 {
			where = "every machine"
		}
		firing := []string{}
		for _, state := range rule.States {
			if state.Firing {
				firing = append(firing, state.NodeName)
			}
		}
		machines = append(machines, map[string]any{"id": rule.ID, "rule": rule.Describe(), "machine": where, "for_minutes": float64(rule.ForSeconds) / 60,
			"destination": names[rule.WebhookID], "enabled": rule.Enabled, "firing_on": firing})
	}
	for _, view := range views {
		if view.Alert != nil && view.Alert.Enabled {
			entry := alertLine(*view.Alert, names)
			entry["panel"] = view.Name
			panels = append(panels, entry)
		}
	}
	destinations := []string{}
	for _, name := range names {
		destinations = append(destinations, name)
	}
	sort.Strings(destinations)
	metrics := []string{}
	for _, metric := range model.MonitorMetrics {
		metrics = append(metrics, strings.TrimSpace(metric.Key+" — "+metric.Label+" "+metric.Unit))
	}
	answer := map[string]any{"machine_rules": machines, "panel_alerts": panels, "destinations": destinations, "machine_metrics": metrics}
	if len(destinations) == 0 {
		answer["note"] = "There is no destination yet, so no alert can be delivered. One is added under Settings → Alerts."
	}
	return answer, "Looked at the alert rules", nil
}

func runListMachines(s *Session, _ json.RawMessage) (any, string, error) {
	nodes, err := s.store.Nodes()
	if err != nil {
		return nil, "", err
	}
	topology, err := s.store.ClusterTopology()
	if err != nil {
		return nil, "", err
	}
	runs := map[int64][]string{}
	for _, group := range topology.Groups {
		if group.Node == nil {
			continue
		}
		seen := map[string]bool{}
		for _, instance := range group.Instances {
			if !seen[instance.Service] {
				seen[instance.Service] = true
				runs[group.Node.ID] = append(runs[group.Node.ID], instance.Service)
			}
		}
	}
	machines := []map[string]any{}
	for _, node := range nodes {
		// No address and no login: neither answers a question about telemetry.
		entry := map[string]any{"name": node.Name, "health": node.Status}
		if !node.Enabled {
			entry["health"] = "paused"
		}
		for _, metric := range model.MonitorMetrics {
			if value, ok := node.Measure(metric.Key); ok && !metric.State {
				entry[metric.Key] = round(value)
			}
		}
		if services := runs[node.ID]; len(services) > 0 {
			entry["services"] = services
		}
		if node.Stats != nil {
			containers := []string{}
			for _, container := range node.Stats.Containers {
				containers = append(containers, cut(container.Name+" ("+versioned(container.Image)+"): "+container.Status, 160))
			}
			if len(containers) > 0 {
				entry["containers"] = containers
			}
		}
		machines = append(machines, entry)
	}
	checks, err := s.store.HealthChecks()
	if err != nil {
		return nil, "", err
	}
	watched := []map[string]any{}
	for _, check := range checks {
		entry := map[string]any{"name": check.Name, "status": check.Status, "uptime_percent": round(check.Uptime), "latency_ms": round(check.LatencyMS)}
		if !check.Enabled {
			entry["status"] = "paused"
		}
		if check.Error != "" {
			entry["error"] = cut(check.Error, 200)
		}
		watched = append(watched, entry)
	}
	return map[string]any{"machines": machines, "checks": watched}, "Looked at the machines and checks", nil
}

// versioned writes an image so that scrub reads its tag as a version. "app:1.4.2.1"
// has the shape of a public address.
func versioned(image string) string {
	name, tag, found := cutLast(image, ":")
	if !found || strings.Contains(tag, "/") {
		return image
	}
	return name + " version " + tag
}

func cutLast(text, sep string) (string, string, bool) {
	if at := strings.LastIndex(text, sep); at >= 0 {
		return text[:at], text[at+len(sep):], true
	}
	return text, "", false
}

func runDeploys(s *Session, raw json.RawMessage) (any, string, error) {
	var args struct {
		Limit loose `json:"limit"`
	}
	if err := decode(raw, &args); err != nil {
		return nil, "", err
	}
	limit := args.Limit.count()
	if limit == 0 {
		limit = 10
	}
	runs, err := s.store.DeployRuns(min(limit, 30), 0)
	if err != nil {
		return nil, "", err
	}
	deploys := []map[string]any{}
	for _, run := range runs {
		machines := []map[string]any{}
		for _, instance := range run.Instances {
			machine := map[string]any{"name": instance.NodeName, "status": instance.Status}
			if instance.PreviousTag != "" {
				machine["previous_version"] = instance.PreviousTag
			}
			if instance.Error != "" {
				machine["error"] = cut(instance.Error, 200)
			}
			machines = append(machines, machine)
		}
		entry := map[string]any{"service": run.ServiceName, "group": run.GroupName, "version": run.Tag, "status": run.Status,
			"started": run.StartedAt.In(s.zone).Format(time.RFC3339), "machines": machines}
		if !run.FinishedAt.IsZero() {
			entry["finished"] = run.FinishedAt.In(s.zone).Format(time.RFC3339)
		}
		if run.Rollback {
			entry["went_back"] = true
		}
		deploys = append(deploys, entry)
	}
	return map[string]any{"deploys": deploys}, "Looked at the last deploys", nil
}

// ---------------------------------------------------------------------------
// Making panels and rules
// ---------------------------------------------------------------------------

func alertSchema() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": "Leave out for a plain panel. With it, Guard checks the panel's latest value every minute and sends an alert when it is over the line, and again when it recovers. Only for timeseries, bar, stat and gauge panels.",
		"properties": map[string]any{
			"when":        oneOf("Which side of the threshold is bad.", "above", "below"),
			"threshold":   number("In the panel's own unit: milliseconds for response time, a count for count."),
			"for_minutes": number("How long it has to stay there first. Default 5."),
			"destination": text("Name of a destination from list_alerts. Leave out if there is none or you are not sure."),
		},
		"required": []string{"when", "threshold"},
	}
}

func panelArgs(verb string) map[string]any {
	names := make([]string, 0, len(model.Panels))
	for _, panel := range model.Panels {
		names = append(names, panel.Panel)
	}
	return merge(map[string]any{
		"name": text("A short title somebody recognises: “Slowest routes”, “Errors in checkout”."),
		"panel": oneOf("How it is drawn. timeseries or bar_timeseries over time, bar for a ranking, stat for one number, gauge with max, histogram for a spread, "+
			"heatmap for a spread over time, scatter for one dot per request, waterfall for one request.", names...),
		"width":       whole("Columns out of 12: 4 for a number or a ranking, 6 or 8 for a chart, 12 for the full width."),
		"alert":       alertSchema(),
		"id":          whole("Only to change a panel that is already saved: its id from list_panels. Everything about it is replaced."),
		"x":           text("Only for scatter: the field along the bottom, usually timestamp."),
		"max":         number("Only for a gauge: the top of the scale."),
		"warn":        number("Only for a gauge: where it turns to a warning."),
		"critical":    number("Only for a gauge: where it turns red."),
		"allow_empty": map[string]any{"type": "boolean", "description": "True to " + verb + " a panel that draws nothing yet, such as errors when there have been none."},
	}, narrowArgs, measureArgs, windowArgs, map[string]any{
		"range": text(`The window it always shows: "1h", "24h", "7d". Default 24h, or 15m with an alert.`),
	})
}

func machineRuleArgs() map[string]any {
	names := make([]string, 0, len(model.MonitorMetrics))
	for _, metric := range model.MonitorMetrics {
		names = append(names, metric.Key)
	}
	return map[string]any{
		"metric":      oneOf("What to watch on the machine.", names...),
		"machine":     text("Its name from list_machines. Leave out for every machine, including ones added later."),
		"when":        oneOf("Which side of the threshold is bad. Not needed for down.", "above", "below"),
		"threshold":   number("Percent, milliseconds or hours, whichever the metric is in. Not needed for down."),
		"for_minutes": number("How long it has to last first. Default 5."),
		"destination": text("Name of a destination from list_alerts."),
	}
}

func draftTools() []Tool {
	return []Tool{
		{
			Name: "draft_view", Title: "Draft a panel",
			Description: "Makes a panel, with or without an alert, runs it on the real telemetry and shows it to the person with a button to save it. It saves nothing itself.",
			Schema:      object(panelArgs("show"), "name", "panel"),
			run: func(s *Session, raw json.RawMessage) (any, string, error) {
				return s.makeView(raw, false)
			},
		},
		{
			Name: "draft_machine_alert", Title: "Draft a machine alert", Admin: true,
			Description: "Makes an alert about a machine itself: down, CPU, memory, disk, response time of its health check. Shows it to the person with a button to save it. For an alert about logs, requests or metrics use draft_view with alert.",
			Schema:      object(machineRuleArgs(), "metric"),
			run: func(s *Session, raw json.RawMessage) (any, string, error) {
				return s.makeRule(raw, false)
			},
		},
	}
}

func saveTools() []Tool {
	return []Tool{
		{
			Name: "save_view", Title: "Save a panel", Writes: true,
			Description: "Adds a panel to the Views page, with or without an alert, after running it on the real telemetry. With id it replaces that panel instead.",
			Schema:      object(panelArgs("save"), "name", "panel"),
			run: func(s *Session, raw json.RawMessage) (any, string, error) {
				return s.makeView(raw, true)
			},
		},
		{
			Name: "save_machine_alert", Title: "Save a machine alert", Writes: true,
			Description: "Adds an alert about a machine itself: down, CPU, memory, disk, response time of its health check. For an alert about logs, requests or metrics use save_view with alert.",
			Schema:      object(machineRuleArgs(), "metric", "destination"),
			run: func(s *Session, raw json.RawMessage) (any, string, error) {
				return s.makeRule(raw, true)
			},
		},
	}
}

// destination finds one by name. Nothing given and only one to choose is that one.
func (s *Session) destination(name string) (model.Webhook, error) {
	hooks, err := s.store.Webhooks()
	if err != nil {
		return model.Webhook{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		if len(hooks) == 1 {
			return hooks[0], nil
		}
		return model.Webhook{}, nil
	}
	names := []string{}
	for _, hook := range hooks {
		if strings.EqualFold(hook.Name, name) {
			return hook, nil
		}
		names = append(names, hook.Name)
	}
	if len(names) == 0 {
		return model.Webhook{}, nil
	}
	return model.Webhook{}, fmt.Errorf("there is no destination called %q. There is: %s", name, strings.Join(names, ", "))
}

func holdSeconds(minutes loose) int {
	value, ok := minutes.number()
	if !ok {
		value = 5
	}
	return int(math.Round(math.Max(0, math.Min(value, 24*60)) * 60))
}

func (s *Session) makeView(raw json.RawMessage, save bool) (any, string, error) {
	var args struct {
		queryArgs
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		Panel      string `json:"panel"`
		Width      loose  `json:"width"`
		AllowEmpty bool   `json:"allow_empty"`
		Alert      *struct {
			When        string `json:"when"`
			Threshold   loose  `json:"threshold"`
			ForMinutes  loose  `json:"for_minutes"`
			Destination string `json:"destination"`
		} `json:"alert"`
	}
	if err := decode(raw, &args); err != nil {
		return nil, "", err
	}
	if s.drafts >= maxDrafts {
		return nil, "", fmt.Errorf("that is %d already, which is enough for one answer", maxDrafts)
	}
	window := "24h"
	if args.Alert != nil {
		// An alert reads the newest value over this window, and a day is a window
		// in which this morning's outage never ends.
		window = "15m"
	}
	q, err := s.query(args.queryArgs, window)
	if err != nil {
		return nil, "", err
	}
	if !q.From.IsZero() || !q.To.IsZero() {
		return nil, "", errors.New("a panel is drawn again every time it is opened, so it takes range and not from and to")
	}
	spec, ok := model.PanelByName(args.Panel)
	if !ok {
		return nil, "", fmt.Errorf("there is no panel called %q", args.Panel)
	}
	switch {
	case spec.Shape == model.ShapeScatter && q.X == "":
		q.X = "timestamp"
	case spec.Shape == model.ShapeSpanTree && q.Order != "slowest":
		q.Order = "latest"
	}
	if q.Value == "" {
		switch spec.Shape {
		case model.ShapeDistribution, model.ShapeHeatmap, model.ShapeOHLC, model.ShapeScatter:
			q.Value = map[bool]string{true: "value", false: "duration_ms"}[q.Signal == "metrics"]
		}
	}
	view := model.View{Name: cut(strings.TrimSpace(args.Name), 110), Panel: args.Panel, Query: q, Width: min(args.Width.count(), 12)}
	if view.Width > 0 && view.Width < 3 {
		view.Width = 3
	}
	if args.ID > 0 {
		saved, err := s.store.View(args.ID)
		if err != nil {
			return nil, "", fmt.Errorf("there is no panel with id %d — list_panels has them", args.ID)
		}
		view.ID, view.Position, view.Description, view.Alert = saved.ID, saved.Position, saved.Description, saved.Alert
		if view.Width == 0 {
			view.Width = saved.Width
		}
	}
	if view.Width == 0 {
		view.Width = map[string]int{model.ShapeSingle: 4, model.ShapeCategorical: 4, model.ShapeSpanTree: 12}[spec.Shape]
	}
	if view.Width == 0 {
		view.Width = 6
	}
	if err := view.Validate(); err != nil {
		return nil, "", err
	}
	view.Query = view.Query.Normalize(view.Panel)
	frame, err := s.store.RunView(view.Panel, view.Query)
	if err != nil {
		return nil, "", err
	}
	if len(frame.Rows) == 0 && !args.AllowEmpty {
		return nil, "", fmt.Errorf("that panel draws nothing: %s Fix the filter or widen range, or send allow_empty if it is meant to be empty for now",
			strings.Join(append(frame.Notes, "nothing matched."), " "))
	}
	answer := map[string]any{"draws": s.summarise(frame, view.Query)}
	draft := Draft{View: &view}
	if args.Alert != nil {
		if !model.Alertable(view.Panel) {
			return nil, "", fmt.Errorf("%s has no single number to watch — use timeseries, bar or stat for an alert", view.Panel)
		}
		threshold, ok := args.Alert.Threshold.number()
		if !ok {
			return nil, "", errors.New("an alert needs a threshold, as a number")
		}
		hook, err := s.destination(args.Alert.Destination)
		if err != nil {
			return nil, "", err
		}
		alert := model.ViewAlert{Enabled: true, Op: direction(args.Alert.When), Threshold: threshold,
			ForSeconds: holdSeconds(args.Alert.ForMinutes), WebhookID: hook.ID}
		if hook.ID > 0 {
			if err := alert.Validate(); err != nil {
				return nil, "", err
			}
		} else if save {
			return nil, "", s.pickDestination()
		} else {
			answer["destination"] = "None was chosen, so the person picks one before saving."
		}
		view.Alert, draft.Destination = &alert, hook.Name
		if value, series, ok := frame.Reading(alert.Op); ok {
			answer["now"] = map[string]any{"value": round(value), "of": series, "over_the_line": alert.Breached(value)}
		} else {
			answer["now"] = "There is no value to read right now. An empty window never fires."
		}
	}
	if !save {
		s.drafts++
		s.draft(draft)
		answer["shown"] = "The person now sees this panel with a button to save it. It is not saved."
		return answer, "Drafted “" + view.Name + "”", nil
	}
	saved, err := s.store.SaveView(view)
	if err != nil {
		return nil, "", err
	}
	changes.Touch("views")
	answer["saved"], answer["id"], answer["page"] = saved.Name, saved.ID, "/views"
	return answer, "Saved “" + view.Name + "”", nil
}

func direction(when string) string {
	switch strings.ToLower(strings.TrimSpace(when)) {
	case "below", "under", "lt", "<":
		return model.MonitorBelow
	}
	return model.MonitorAbove
}

// pickDestination is the refusal to save a rule that would tell nobody.
func (s *Session) pickDestination() error {
	names, err := s.destinations()
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return errors.New("there is no destination to send an alert to yet. Somebody adds one under Settings → Alerts first")
	}
	list := []string{}
	for _, name := range names {
		list = append(list, name)
	}
	sort.Strings(list)
	return fmt.Errorf("say which destination the alert goes to: %s", strings.Join(list, ", "))
}

func (s *Session) makeRule(raw json.RawMessage, save bool) (any, string, error) {
	var args struct {
		Metric      string `json:"metric"`
		Machine     string `json:"machine"`
		When        string `json:"when"`
		Threshold   loose  `json:"threshold"`
		ForMinutes  loose  `json:"for_minutes"`
		Destination string `json:"destination"`
	}
	if err := decode(raw, &args); err != nil {
		return nil, "", err
	}
	if s.drafts >= maxDrafts {
		return nil, "", fmt.Errorf("that is %d already, which is enough for one answer", maxDrafts)
	}
	metric, ok := model.Metric(args.Metric)
	if !ok {
		return nil, "", fmt.Errorf("%q is not something guard measures on a machine — list_alerts names what is", args.Metric)
	}
	rule := model.Monitor{Metric: metric.Key, Op: direction(args.When), ForSeconds: holdSeconds(args.ForMinutes), Enabled: true}
	if args.When == "" {
		rule.Op = metric.Op
	}
	if !metric.State {
		if rule.Threshold, ok = args.Threshold.number(); !ok {
			return nil, "", errors.New("the rule needs a threshold, as a number")
		}
	}
	nodes, err := s.store.Nodes()
	if err != nil {
		return nil, "", err
	}
	where, now := "every machine", map[string]any{}
	if name := strings.TrimSpace(args.Machine); name != "" && !strings.EqualFold(name, "all") && !strings.EqualFold(name, "every machine") {
		names := []string{}
		for _, node := range nodes {
			names = append(names, node.Name)
			if strings.EqualFold(node.Name, name) {
				rule.NodeID, rule.NodeName, where = node.ID, node.Name, node.Name
			}
		}
		if rule.NodeID == 0 {
			return nil, "", fmt.Errorf("there is no machine called %q. There is: %s", name, strings.Join(names, ", "))
		}
	}
	for _, node := range nodes {
		if value, ok := node.Measure(metric.Key); ok && (rule.NodeID == 0 || rule.NodeID == node.ID) {
			now[node.Name] = round(value)
		}
	}
	hook, err := s.destination(args.Destination)
	if err != nil {
		return nil, "", err
	}
	rule.WebhookID = hook.ID
	answer := map[string]any{"rule": rule.Describe() + " on " + where, "readings_now": now}
	if len(now) == 0 {
		answer["note"] = "Guard cannot read this on any of them right now, and a rule is silent where it cannot be read."
	}
	if save && hook.ID == 0 {
		return nil, "", s.pickDestination()
	}
	if hook.ID > 0 {
		if err := rule.Validate(); err != nil {
			return nil, "", err
		}
	}
	if !save {
		s.drafts++
		s.draft(Draft{Rule: &rule, Says: rule.Describe() + " on " + where, Destination: hook.Name})
		answer["shown"] = "The person now sees this rule with a button to save it. It is not saved."
		return answer, "Drafted an alert: " + rule.Describe(), nil
	}
	saved, err := s.store.SaveMonitor(rule)
	if err != nil {
		return nil, "", err
	}
	changes.Touch("cluster")
	answer["saved"], answer["id"], answer["page"] = true, saved.ID, "/settings/alerts"
	return answer, "Saved an alert: " + rule.Describe(), nil
}
