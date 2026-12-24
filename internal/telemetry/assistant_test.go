package telemetry

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// request is one server span.
func aRequest(service, route string, at time.Time, ms float64, failed bool) Event {
	severity := "OK"
	if failed {
		severity = "ERROR"
	}
	return Event{Signal: "traces", Service: service, Name: "GET " + route, Kind: "SERVER", Severity: severity, Timestamp: at, DurationMS: ms,
		TraceID: fmt.Sprintf("%s-%d", service, at.UnixNano()), SpanID: "a", Attributes: map[string]any{"http.route": route}}
}

func aLog(service, severity, message string, at time.Time) Event {
	return Event{Signal: "logs", Service: service, Severity: severity, Message: message, Timestamp: at}
}

func aMetric(service, name string, value float64, at time.Time) Event {
	return Event{Signal: "metrics", Service: service, Name: name, MetricType: "gauge", Unit: "{item}", Value: &value, Timestamp: at}
}

func fill(t *testing.T, store *Store, events ...Event) {
	t.Helper()
	if err := store.Add(events...); err != nil {
		t.Fatal(err)
	}
}

func kinds(found model.Findings) string {
	var names []string
	for _, item := range found.Items {
		names = append(names, item.Kind+":"+item.Service)
	}
	return strings.Join(names, " ")
}

func TestFindingsSayNothingAboutAnOrdinaryHour(t *testing.T) {
	store := NewStore(100_000)
	defer store.Close()
	now := time.Now().UTC()
	var events []Event
	for minute := 1; minute < 175; minute++ {
		at := now.Add(-time.Duration(minute) * time.Minute)
		// A handful of failures all day long, a slowish route, a steady metric and
		// one error line that has always been there.
		events = append(events, aRequest("api", "/a", at, 40+float64(minute%7), minute%60 == 0), aRequest("api", "/b", at.Add(time.Second), 300, false),
			aMetric("api", "queue.depth", 10+float64(minute%3), at), aLog("api", "INFO", "ok", at))
		if minute%10 == 0 {
			events = append(events, aLog("api", "ERROR", fmt.Sprintf("user %d not found", minute), at))
		}
	}
	fill(t, store, events...)
	found, err := store.Findings("1h")
	if err != nil {
		t.Fatal(err)
	}
	if !found.Compared || len(found.Items) != 0 {
		t.Fatalf("an ordinary hour should name nothing, got compared=%v %+v", found.Compared, found.Items)
	}
	if len(found.Services) != 1 || found.Services[0].Requests == 0 || found.Services[0].WasRequests == 0 || found.Services[0].P95MS < 299 {
		t.Fatalf("services: %+v", found.Services)
	}
}

func TestFindingsNameWhatChanged(t *testing.T) {
	store := NewStore(100_000)
	defer store.Close()
	now := time.Now().UTC()
	var events []Event
	for minute := 1; minute < 175; minute++ {
		at := now.Add(-time.Duration(minute) * time.Minute)
		recent := minute < 60
		speed, depth := 100.0, 10+float64(minute%3)
		if recent {
			speed, depth = 900, 80
		}
		events = append(events, aRequest("api", "/checkout", at, speed, recent && minute%4 == 0), aRequest("api", "/fast", at.Add(time.Second), 10, false),
			aMetric("api", "queue.depth", depth, at))
		if !recent {
			// The worker stops an hour ago.
			events = append(events, aLog("worker", "INFO", "working", at))
		}
		if recent && minute%10 == 0 {
			events = append(events, aLog("billing", "ERROR", fmt.Sprintf("card %d refused by bank", minute), at))
		}
	}
	fill(t, store, events...)
	found, err := store.Findings("1h")
	if err != nil {
		t.Fatal(err)
	}
	got := kinds(found)
	for _, want := range []string{"errors:api", "quiet:worker", "new:billing", "slow:api", "metric:api"} {
		if !strings.Contains(got, want) {
			t.Errorf("%s is missing from %s", want, got)
		}
	}
	// Five separate card numbers are one problem, and it is said once.
	if strings.Count(got, "new:billing") != 1 {
		t.Errorf("one message with different numbers should be one finding: %s", got)
	}
	for _, item := range found.Items {
		if item.Kind == "slow" && !strings.Contains(item.Title, "/checkout") {
			t.Errorf("the route that did not change was named: %+v", item)
		}
		if item.Title == "" || item.Line == "" || item.Ask == "" || !strings.HasPrefix(item.Link, "/") {
			t.Errorf("incomplete: %+v", item)
		}
	}
	if found.Items[0].Kind != "errors" {
		t.Errorf("failing requests come first, got %s", got)
	}
}

// Everything looks new to a guard that started this morning.
func TestFindingsDoNotCallAFreshGuardUnusual(t *testing.T) {
	store := NewStore(100_000)
	defer store.Close()
	now := time.Now().UTC()
	for minute := 1; minute < 40; minute++ {
		at := now.Add(-time.Duration(minute) * time.Minute)
		fill(t, store, aRequest("api", "/a", at, 40, false), aLog("api", "ERROR", "connection reset", at.Add(-time.Duration(minute%5)*time.Second)))
		if minute == 3 {
			break
		}
	}
	found, err := store.Findings("1h")
	if err != nil {
		t.Fatal(err)
	}
	if found.Compared || len(found.Items) != 0 {
		t.Fatalf("got compared=%v %+v", found.Compared, found.Items)
	}
}

func TestFindingsOnAnEmptyStore(t *testing.T) {
	store := NewStore(1000)
	defer store.Close()
	for _, window := range []string{"", "15m", "1h", "6h", "24h"} {
		found, err := store.Findings(window)
		if err != nil || len(found.Items) != 0 {
			t.Fatalf("%q: %v %+v", window, err, found.Items)
		}
		if body, _ := json.Marshal(found); !strings.Contains(string(body), `"items":[]`) || !strings.Contains(string(body), `"services":[]`) {
			t.Fatalf("a page cannot walk null: %s", body)
		}
	}
}

// Every panel offered has to be one that saves and draws, or the first thing a
// new person presses opens empty.
// "Commonest errors" is only useful when one error with a different order number in
// it each time is one bar, and pressing the bar lists all of them.
func TestMessagesGroupByTheirShape(t *testing.T) {
	store := NewStore(1000)
	defer store.Close()
	now := time.Now().UTC()
	for i := range 5 {
		fill(t, store, aLog("api", "ERROR", fmt.Sprintf("Payment timed out for order %d\nat pay.go:%d", 1000+i, i), now.Add(-time.Duration(i)*time.Minute)))
	}
	fill(t, store, aLog("api", "ERROR", "disk full", now), Event{Signal: "logs", Service: "api", Severity: "ERROR", Name: "no message", Timestamp: now})
	query := ViewQuery{Signal: "logs", Range: "1h", Agg: "count", GroupBy: "message_shape", Limit: 10}
	frame, err := store.RunView("bar", query)
	if err != nil || len(frame.Rows) != 3 {
		t.Fatalf("%v, %v", frame.Rows, err)
	}
	const shape = "Payment timed out for order #"
	if frame.Rows[0][0] != shape || fmt.Sprint(frame.Rows[0][1]) != "5" {
		t.Fatalf("%v", frame.Rows[0])
	}
	drill, err := store.DrillView("bar", query, model.Selection{Series: shape, HasSeries: true})
	if err != nil || len(drill.Events) != 5 {
		t.Fatalf("%d behind it, %v", len(drill.Events), err)
	}
}

func TestEveryRecipeSavesAndDraws(t *testing.T) {
	store := NewStore(10_000)
	defer store.Close()
	if recipes, err := store.Recipes(); err != nil || len(recipes) != 0 {
		t.Fatalf("an empty guard offers nothing, got %d, %v", len(recipes), err)
	}
	now := time.Now().UTC()
	for minute := range 30 {
		at := now.Add(-time.Duration(minute) * time.Minute)
		request := aRequest("api", "/a", at, 40, minute%5 == 0)
		request.Attributes["http.response.status_code"] = "200"
		request.Attributes["client.address"] = "203.0.113.9"
		query := Event{Signal: "traces", Service: "api", Name: "SELECT users", Kind: "CLIENT", Severity: "OK", Timestamp: at, DurationMS: 4,
			TraceID: request.TraceID, SpanID: "b", ParentSpanID: "a", Attributes: map[string]any{"db.system.name": "postgresql"}}
		fill(t, store, request, query, aLog("api", "ERROR", "boom", at), aMetric("api", "queue.depth", 3, at))
	}
	recipes, err := store.Recipes()
	if err != nil {
		t.Fatal(err)
	}
	names, starters := map[string]bool{}, 0
	for _, recipe := range recipes {
		if names[recipe.View.Name] {
			t.Errorf("%q is offered twice", recipe.View.Name)
		}
		names[recipe.View.Name] = true
		if recipe.Starter {
			starters++
		}
		saved, err := store.SaveView(recipe.View)
		if err != nil {
			t.Errorf("%s does not save: %v", recipe.View.Name, err)
			continue
		}
		frame, err := store.RunView(saved.Panel, saved.Query)
		if err != nil || len(frame.Rows) == 0 {
			t.Errorf("%s draws %d rows, %v", recipe.View.Name, len(frame.Rows), err)
		}
	}
	for _, want := range []string{"Requests by service", "Slowest routes", "Responses by status", "Busiest clients", "Database time (p95)", "Commonest errors", "queue.depth"} {
		if !names[want] {
			t.Errorf("%q is not offered", want)
		}
	}
	if starters < 5 || starters > 9 {
		t.Errorf("a first dashboard is %d panels", starters)
	}
	// The queries inside a request are not requests.
	frame, _ := store.RunView("stat", ViewQuery{Signal: "traces", Range: "24h", Agg: "count", Filters: recipes[0].View.Query.Filters})
	if frame.Rows[0][0] != float64(30) && frame.Rows[0][0] != int64(30) {
		t.Errorf("30 requests were counted as %v", frame.Rows[0][0])
	}
}

func TestFieldValuesAndSearch(t *testing.T) {
	store := NewStore(10_000)
	defer store.Close()
	now := time.Now().UTC()
	fill(t, store, aRequest("api", "/checkout", now.Add(-time.Minute), 900, true), aRequest("api", "/checkout", now.Add(-2*time.Minute), 100, false),
		aRequest("api", "/search", now.Add(-3*time.Minute), 10, false), aLog("web", "ERROR", "Payment refused", now.Add(-4*time.Minute)))
	values, err := store.FieldValues("attr:http.route", "traces", "", 10)
	if err != nil || len(values) != 2 || values[0].Value != "/checkout" || values[0].Count != 2 {
		t.Fatalf("%+v %v", values, err)
	}
	if values, _ = store.FieldValues("service", "", "WE", 10); len(values) != 1 || values[0].Value != "web" {
		t.Fatalf("matching ignores case: %+v", values)
	}
	if _, err := store.FieldValues("password'; DROP TABLE events; --", "", "", 10); err == nil {
		t.Fatal("a field that is not one was accepted")
	}
	found, err := store.Search(ViewQuery{Range: "1h", Signal: "traces", Filters: []model.Condition{{Field: "attr:http.route", Op: "eq", Value: "/checkout"}}}, "", "slowest", 1)
	if err != nil || found.Total != 2 || len(found.Events) != 1 || found.Events[0].DurationMS != 900 {
		t.Fatalf("%+v %v", found, err)
	}
	if found, err = store.Search(ViewQuery{Range: "1h"}, "payment", "", 0); err != nil || found.Total != 1 || found.Events[0].Service != "web" {
		t.Fatalf("%+v %v", found, err)
	}
	if _, err = store.Search(ViewQuery{Range: "1h"}, "", "id; DROP TABLE events", 0); err == nil {
		t.Fatal("an order that is not one was accepted")
	}
}

func TestAssistantKeyIsSealedAndSpendingAddsUp(t *testing.T) {
	store := NewStore(1000)
	defer store.Close()
	if setup, err := store.Assistant(); err != nil || setup.Connected || setup.LimitCents != model.DefaultAssistantLimitCents {
		t.Fatalf("%+v %v", setup, err)
	}
	key := "  sk-proj-abcdefgh12345678  "
	if err := store.SaveAssistant(model.AssistantSave{APIKey: &key, LimitCents: 1000}); err != nil {
		t.Fatal(err)
	}
	var sealed []byte
	if err := store.db.QueryRow(`SELECT api_key FROM assistant`).Scan(&sealed); err != nil || strings.Contains(string(sealed), "abcdefgh") {
		t.Fatalf("the key is stored as it was typed: %q %v", sealed, err)
	}
	if opened, err := store.AssistantKey(); err != nil || opened != strings.TrimSpace(key) {
		t.Fatalf("%q %v", opened, err)
	}
	// Changing the limit leaves the key where it was.
	if err := store.SaveAssistant(model.AssistantSave{LimitCents: 200}); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if err := store.AssistantSpent(model.AssistantUsage{InputTokens: 10, Nanos: 500_000_000}, i == 0); err != nil {
			t.Fatal(err)
		}
	}
	setup, err := store.Assistant()
	if err != nil || !setup.Connected || setup.LimitCents != 200 || setup.Questions != 1 || setup.Spent != 1.5 {
		t.Fatalf("%+v %v", setup, err)
	}
	if body, _ := json.Marshal(setup); strings.Contains(string(body), "sk-") {
		t.Fatalf("the key came back: %s", body)
	}
	if err := store.ForgetAssistantKey(); err != nil {
		t.Fatal(err)
	}
	if setup, _ = store.Assistant(); setup.Connected || setup.Spent != 1.5 || setup.LimitCents != 200 {
		t.Fatalf("forgetting the key takes the key only: %+v", setup)
	}
}

func TestAgentKeysAreShownOnceAndStopAtOnce(t *testing.T) {
	store := NewStore(1000)
	defer store.Close()
	made, err := store.CreateAgentKey(model.AgentKey{Name: "Leo's laptop", CanWrite: true})
	if err != nil || !strings.HasPrefix(made.Token, "gak_") || !strings.HasPrefix(made.Token, made.Prefix) {
		t.Fatalf("%+v %v", made, err)
	}
	listed, err := store.AgentKeys()
	if err != nil || len(listed) != 1 || listed[0].Token != "" || !listed[0].CanWrite {
		t.Fatalf("%+v %v", listed, err)
	}
	found, err := store.AgentKeyFor(made.Token)
	if err != nil || found.ID != made.ID || !found.CanWrite {
		t.Fatalf("%+v %v", found, err)
	}
	if err := store.AgentKeyUsed(found); err != nil {
		t.Fatal(err)
	}
	if listed, _ = store.AgentKeys(); listed[0].LastUsedAt.IsZero() {
		t.Fatal("when it was used is not recorded")
	}
	if _, err := store.AgentKeyFor(made.Token + "x"); err == nil {
		t.Fatal("a token that is not one was accepted")
	}
	if err := store.RevokeAgentKey(made.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AgentKeyFor(made.Token); err == nil {
		t.Fatal("a revoked key still opens")
	}
	if err := store.RevokeAgentKey(made.ID); err == nil {
		t.Fatal("revoking twice should say it was already gone")
	}
}

func TestBackupCarriesTheAssistant(t *testing.T) {
	from, to := NewStore(1000), NewStore(1000)
	defer from.Close()
	defer to.Close()
	key := "sk-proj-abcdefgh12345678"
	if err := from.SaveAssistant(model.AssistantSave{APIKey: &key, LimitCents: 900}); err != nil {
		t.Fatal(err)
	}
	made, err := from.CreateAgentKey(model.AgentKey{Name: "ci"})
	if err != nil {
		t.Fatal(err)
	}
	if err := from.AssistantSpent(model.AssistantUsage{Nanos: 1}, true); err != nil {
		t.Fatal(err)
	}
	doc, err := from.ExportBackup("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := to.RestoreBackup(transfer(t, doc), ""); err != nil {
		t.Fatal(err)
	}
	if opened, err := to.AssistantKey(); err != nil || opened != key {
		t.Fatalf("%q %v", opened, err)
	}
	if _, err := to.AgentKeyFor(made.Token); err != nil {
		t.Fatalf("a key that worked before the restore does not after it: %v", err)
	}
	if setup, _ := to.Assistant(); setup.Questions != 0 || setup.LimitCents != 900 {
		t.Fatalf("%+v", setup)
	}
}
