package assistant

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hushkey-app/guard/internal/telemetry"
	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// workload is an hour of a small shop: checkout is slow and fails one time in
// five, and one log line has somebody's password in it.
func workload(t *testing.T) *telemetry.Store {
	t.Helper()
	store := telemetry.NewStore(100_000)
	t.Cleanup(func() { store.Close() })
	now := time.Now().UTC()
	var events []telemetry.Event
	depth := 7.0
	for minute := 1; minute < 55; minute++ {
		at := now.Add(-time.Duration(minute) * time.Minute)
		severity, trace := "OK", fmt.Sprintf("trace-%d", minute)
		if minute%5 == 0 {
			severity = "ERROR"
			events = append(events, telemetry.Event{Signal: "logs", Service: "shop", Severity: "ERROR", Timestamp: at.Add(time.Millisecond), TraceID: trace,
				Message: "payment refused for ada@example.com password=SENTINEL"})
		}
		events = append(events,
			telemetry.Event{Signal: "traces", Service: "shop", Name: "POST /checkout", Kind: "SERVER", Severity: severity, Timestamp: at, DurationMS: 800, TraceID: trace, SpanID: "a",
				Attributes: map[string]any{"http.route": "/checkout", "client.address": "203.0.113.9", "http.response.status_code": 500}},
			telemetry.Event{Signal: "traces", Service: "bank", Name: "charge", Kind: "CLIENT", Severity: severity, Timestamp: at.Add(20 * time.Millisecond), DurationMS: 700, TraceID: trace, SpanID: "b", ParentSpanID: "a"},
			telemetry.Event{Signal: "traces", Service: "shop", Name: "GET /search", Kind: "SERVER", Severity: "OK", Timestamp: at, DurationMS: 12, TraceID: "s" + trace, SpanID: "a",
				Attributes: map[string]any{"http.route": "/search"}},
			telemetry.Event{Signal: "metrics", Service: "shop", Name: "queue.depth", MetricType: "gauge", Unit: "{job}", Timestamp: at, Value: &depth})
	}
	if err := store.Add(events...); err != nil {
		t.Fatal(err)
	}
	return store
}

func call(t *testing.T, s *Session, name, arguments string) map[string]any {
	t.Helper()
	result, _ := s.Call(name, []byte(arguments))
	if result.Failed {
		t.Fatalf("%s %s: %s", name, arguments, result.Text)
	}
	if strings.Contains(result.Text, "SENTINEL") || strings.Contains(result.Text, "ada@") || strings.Contains(result.Text, "203.0.113.9") {
		t.Fatalf("%s let something out: %s", name, result.Text)
	}
	var answer map[string]any
	if err := json.Unmarshal([]byte(result.Text), &answer); err != nil {
		t.Fatalf("%s: %v in %s", name, err, result.Text)
	}
	return answer
}

func TestToolsReadWhatIsThere(t *testing.T) {
	s := NewSession(workload(t), "Australia/Sydney")
	if services := call(t, s, "overview", `{"range":"1h"}`)["services"].([]any); len(services) != 2 {
		t.Fatalf("%v", services)
	}
	fields := call(t, s, "fields", `{}`)
	if body, _ := json.Marshal(fields); !strings.Contains(string(body), "queue.depth") || !strings.Contains(string(body), "http.route") {
		t.Fatalf("%s", body)
	}
	if values := call(t, s, "fields", `{"field":"http.route"}`)["values"].([]any); len(values) != 2 {
		t.Fatalf("%v", values)
	}
	bars := call(t, s, "query", `{"panel":"bar","signal":"requests","agg":"p95","group_by":"http.route","filters":[{"field":"kind","op":"=","value":"SERVER"}]}`)["bars"].([]any)
	if top := bars[0].(map[string]any); top["name"] != "/checkout" || top["value"] != 800.0 {
		t.Fatalf("%v", bars)
	}
	line := call(t, s, "query", `{"metric":"queue.depth","range":"1h"}`)["series"].([]any)[0].(map[string]any)
	if line["average"] != 7.0 || line["points"] == nil {
		t.Fatalf("%v", line)
	}
	found := call(t, s, "search", `{"signal":"logs","text":"payment","limit":3,"filters":[{"field":"level","op":"contains","value":"error"}]}`)
	if found["matched"] != 10.0 || len(found["records"].([]any)) != 3 {
		t.Fatalf("%v", found)
	}
	trace := call(t, s, "trace", `{"trace_id":"trace-5"}`)
	if body, _ := json.Marshal(trace); !strings.Contains(string(body), "  charge (bank) at +20ms took 700ms FAILED") || trace["logs"] == nil {
		t.Fatalf("%s", body)
	}
	for _, name := range []string{"list_panels", "list_alerts", "list_machines", "recent_deploys"} {
		call(t, s, name, ``)
	}
}

// A number where a string belongs, a value filter on a status that is a number,
// and an attribute without its prefix are all things a model sends.
func TestToolsTakeWhatAModelSends(t *testing.T) {
	s := NewSession(workload(t), "")
	for _, arguments := range []string{
		`{"filters":[{"field":"status_code","op":"gte","value":500}],"signal":"traces","limit":"5"}`,
		`{"filters":[{"field":"attr:http.response.status_code","op":"eq","value":500}],"signal":"spans"}`,
		`{"filters":[{"field":"route","op":"is","value":"/checkout"}],"range":"3h"}`,
		`{"filters":[{"field":"latency","op":">","value":"500"}],"from":"` + time.Now().Add(-time.Hour).UTC().Format("2006-01-02 15:04") + `"}`,
	} {
		if found := call(t, s, "search", arguments); found["matched"].(float64) == 0 {
			t.Errorf("%s matched nothing", arguments)
		}
	}
	for arguments, want := range map[string]string{
		`{"filters":[{"field":"colour","op":"eq","value":"x"}]}`: "no field called",
		`{"signal":"spam"}`:          "logs, requests, traces or metrics",
		`{"from":"yesterday"}`:       "is not a time",
		`{"range":"a while"}`:        "invalid duration",
		`{"filters":"service=shop"}`: "could not be read",
		`{"where":[]}`:               `no argument called "where" here. search takes filters (field, op, value), from, limit`,
		`{"filters":[{"field":"service","operator":"eq","value":"shop"}]}`: `no argument called "operator"`,
	} {
		if result, _ := s.Call("search", []byte(arguments)); !result.Failed || !strings.Contains(result.Text, want) {
			t.Errorf("%s: %+v", arguments, result)
		}
	}
	if result, _ := s.Call("run_command", []byte(`{}`)); !result.Failed {
		t.Error("a tool that does not exist answered")
	}
}

// A request is one thing to the person asking, however many steps it took. The
// kind that means it is added for the model, unless it chose one, and unless
// nothing that arrives carries one.
func TestRequestsAreCountedOnce(t *testing.T) {
	s := NewSession(workload(t), "")
	count := func(s *Session, signal, filters string) float64 {
		return call(t, s, "search", `{"signal":"`+signal+`","range":"24h","filters":[`+filters+`]}`)["matched"].(float64)
	}
	requests, steps := count(s, "requests", ""), count(s, "traces", "")
	if requests == 0 || requests >= steps {
		t.Fatalf("%v requests among %v steps", requests, steps)
	}
	if calls := count(s, "requests", `{"field":"kind","op":"eq","value":"CLIENT"}`); calls != steps-requests {
		t.Fatalf("%v", calls)
	}
	store := telemetry.NewStore(100)
	defer store.Close()
	if err := store.Add(telemetry.Event{Signal: "traces", Service: "a", Name: "job", Timestamp: time.Now(), DurationMS: 1}); err != nil {
		t.Fatal(err)
	}
	if found := count(NewSession(store, ""), "requests", ""); found != 1 {
		t.Fatalf("%v", found)
	}
}

func TestLongAnswersAreCutAndSaySo(t *testing.T) {
	store := telemetry.NewStore(10_000)
	defer store.Close()
	for i := range 60 {
		if err := store.Add(telemetry.Event{Signal: "logs", Service: "a", Message: strings.Repeat("é", 390), Name: strings.Repeat("n", 390), Timestamp: time.Now().Add(-time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	result, _ := NewSession(store, "").Call("search", []byte(`{"limit":50}`))
	if len(result.Text) > resultLimit+200 || !strings.Contains(result.Text, "cut here") {
		t.Fatalf("%d bytes, ending %q", len(result.Text), result.Text[len(result.Text)-80:])
	}
}

func TestDraftsAreShownAndNotSaved(t *testing.T) {
	store := workload(t)
	s := NewSession(store, "")
	var drafts []Draft
	s.draft = func(draft Draft) { drafts = append(drafts, draft) }

	answer := call(t, s, "draft_view", `{"name":"Failures by route","panel":"bar","signal":"traces","group_by":"http.route","filters":[{"field":"severity","op":"contains","value":"error"}]}`)
	if len(drafts) != 1 || drafts[0].View.Query.GroupBy != "attr:http.route" || drafts[0].View.Width != 4 || drafts[0].View.Query.Range != "24h" || answer["shown"] == nil {
		t.Fatalf("%+v %v", drafts, answer)
	}
	// An alert with nowhere to go is still worth seeing, and says so.
	answer = call(t, s, "draft_view", `{"name":"Slow checkout","panel":"timeseries","signal":"traces","agg":"p95","range":"1h","alert":{"when":"above","threshold":"500","for_minutes":2}}`)
	alert := drafts[1].View.Alert
	if alert == nil || alert.Threshold != 500 || alert.ForSeconds != 120 || alert.WebhookID != 0 || answer["destination"] == nil {
		t.Fatalf("%+v %v", alert, answer)
	}
	if now := answer["now"].(map[string]any); now["over_the_line"] != true {
		t.Fatalf("%v", now)
	}
	call(t, s, "draft_machine_alert", `{"metric":"disk_percent","threshold":85}`)
	if rule := drafts[2].Rule; rule.Op != "above" || rule.NodeID != 0 || drafts[2].Says != "Disk / above 85% on every machine" {
		t.Fatalf("%+v", drafts[2])
	}
	if views, _ := store.Views(); len(views) != 0 {
		t.Fatalf("a draft was saved: %+v", views)
	}
	if rules, _ := store.Monitors(); len(rules) != 0 {
		t.Fatalf("a drafted rule was saved: %+v", rules)
	}

	for arguments, want := range map[string]string{
		`{"name":"x","panel":"bar","signal":"traces"}`:                                                               "group by",
		`{"name":"x","panel":"timeseries","signal":"logs","filters":[{"field":"service","op":"eq","value":"nope"}]}`: "draws nothing",
		`{"name":"x","panel":"histogram","signal":"traces","alert":{"when":"above","threshold":1}}`:                  "no single number",
		`{"name":"x","panel":"timeseries","from":"2026-01-01"}`:                                                      "takes range",
		`{"name":"x","panel":"timeseries","id":99}`:                                                                  "no panel with id",
		`{"name":"x","panel":"chart"}`:                                                                               "no panel called",
	} {
		if result, _ := s.Call("draft_view", []byte(arguments)); !result.Failed || !strings.Contains(result.Text, want) {
			t.Errorf("%s: %+v", arguments, result)
		}
	}
	if len(drafts) != 3 {
		t.Fatalf("a panel that was refused was shown")
	}
	// Meant to be empty is allowed, when it is said.
	call(t, s, "draft_view", `{"name":"x","panel":"timeseries","signal":"logs","allow_empty":true,"filters":[{"field":"service","op":"eq","value":"nope"}]}`)
	for range maxDrafts {
		s.Call("draft_view", []byte(`{"name":"x","panel":"timeseries","signal":"traces"}`))
	}
	if len(drafts) != maxDrafts {
		t.Fatalf("%d drafts in one answer", len(drafts))
	}
}

func TestDraftKeepsWhatItDoesNotChange(t *testing.T) {
	store := workload(t)
	hook, err := store.SaveWebhook(model.Webhook{Name: "ops", URL: "https://example.test/hook"})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := store.SaveView(model.View{Name: "Requests", Panel: "timeseries", Width: 9, Query: model.ViewQuery{Signal: "traces", Range: "1h"},
		Alert: &model.ViewAlert{Enabled: true, Op: "above", Threshold: 9, WebhookID: hook.ID}})
	if err != nil {
		t.Fatal(err)
	}
	s := NewSession(store, "")
	var draft Draft
	s.draft = func(d Draft) { draft = d }
	call(t, s, "draft_view", fmt.Sprintf(`{"id":%d,"name":"Requests","panel":"timeseries","signal":"traces","range":"7d"}`, saved.ID))
	if draft.View.ID != saved.ID || draft.View.Width != 9 || draft.View.Alert == nil || draft.View.Alert.Threshold != 9 || draft.View.Query.Range != "7d" {
		t.Fatalf("%+v", draft.View)
	}
}
