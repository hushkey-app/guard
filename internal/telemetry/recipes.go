package telemetry

// The panels guard can offer before anybody has described one.
//
// Built from what has arrived, not from a fixed list: a guard with no metrics
// offers no metric, and one with four names each of them. A question nobody's
// telemetry can answer is a panel that opens empty, and that is the first thing a
// new person would see.

import (
	"strings"

	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// recipeMetrics is how many of the metrics get a row of their own. The rest are
// one search away in the builder.
const recipeMetrics = 12

// Recipes is what "New panel" opens with.
func (s *Store) Recipes() ([]model.Recipe, error) {
	has := map[string]bool{}
	const newest = `(SELECT * FROM events ORDER BY id DESC LIMIT 20000)`
	rows, err := s.rdb.Query(`SELECT signal,
MAX(COALESCE(attr_http_route,'') <> ''), MAX(COALESCE(attr_http_status,'') <> ''), MAX(COALESCE(attr_client_address,'') <> ''),
MAX(COALESCE(attr_db_system,'') <> ''), MAX(severity <> '') FROM ` + newest + ` GROUP BY signal`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var signal string
		var route, status, client, database, severity bool
		if err := rows.Scan(&signal, &route, &status, &client, &database, &severity); err != nil {
			rows.Close()
			return nil, err
		}
		has[signal] = true
		if signal == "traces" {
			has["route"], has["status"], has["client"], has["database"] = route, status, client, database
		}
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// What a request is called: its route, or the span's name where the exporter
	// sends no route.
	by, called := "name", "operation"
	if has["route"] {
		by, called = "attr:http.route", "route"
	}
	// Only the spans that are requests. A page that ran forty queries is one of
	// them, not forty-one.
	servers, err := s.AnyServerSpan()
	if err != nil {
		return nil, err
	}
	requests := func(q model.ViewQuery) model.ViewQuery {
		q.Signal, q.Range = "traces", "24h"
		if servers {
			q.Filters = append([]model.Condition{{Field: "kind", Op: "eq", Value: "SERVER"}}, q.Filters...)
		}
		return q
	}
	logs := func(q model.ViewQuery) model.ViewQuery { q.Signal, q.Range = "logs", "24h"; return q }
	broken := model.Condition{Field: "severity", Op: "contains", Value: "error"}

	recipes := []model.Recipe{}
	add := func(group, icon, line string, starter bool, view model.View) {
		view.Description = ""
		recipes = append(recipes, model.Recipe{Group: group, Icon: icon, Line: line, Starter: starter, View: view})
	}
	if has["traces"] {
		add("Requests", "traces", "How busy each service is, over time.", true,
			model.View{Name: "Requests by service", Panel: "timeseries", Width: 6, Query: requests(model.ViewQuery{Agg: "count", GroupBy: "service"})})
		add("Requests", "traces", "How long the slowest 5% take, over time.", true,
			model.View{Name: "Response time (p95)", Panel: "timeseries", Width: 6, Query: requests(model.ViewQuery{Agg: "p95", Value: "duration_ms", GroupBy: "service"})})
		add("Requests", "traces", "The "+called+"s that keep people waiting longest.", true,
			model.View{Name: "Slowest " + called + "s", Panel: "bar", Width: 4, Query: requests(model.ViewQuery{Agg: "p95", Value: "duration_ms", GroupBy: by, Limit: 10})})
		add("Requests", "traces", "Failed requests over time, by service.", true,
			model.View{Name: "Failed requests", Panel: "bar_timeseries", Width: 8, Query: requests(model.ViewQuery{Agg: "count", GroupBy: "service", Filters: []model.Condition{broken}})})
		add("Requests", "traces", "Which "+called+"s fail most.", false,
			model.View{Name: "Failures by " + called, Panel: "bar", Width: 4, Query: requests(model.ViewQuery{Agg: "count", GroupBy: by, Limit: 10, Filters: []model.Condition{broken}})})
		add("Requests", "traces", "The "+called+"s with the most traffic.", false,
			model.View{Name: "Busiest " + called + "s", Panel: "bar", Width: 4, Query: requests(model.ViewQuery{Agg: "count", GroupBy: by, Limit: 10})})
		if has["status"] {
			add("Requests", "traces", "200s, 404s and 500s, side by side.", false,
				model.View{Name: "Responses by status", Panel: "bar_timeseries", Width: 6, Query: requests(model.ViewQuery{Agg: "count", GroupBy: "attr:http.response.status_code"})})
		}
		add("Requests", "traces", "Where response times fall. Two humps mean two kinds of request.", false,
			model.View{Name: "Spread of response times", Panel: "histogram", Width: 6, Query: requests(model.ViewQuery{Value: "duration_ms", Buckets: 24})})
		add("Requests", "traces", "Every request as a dot. Press one to open it.", false,
			model.View{Name: "Every request", Panel: "scatter", Width: 6, Query: requests(model.ViewQuery{X: "timestamp", Value: "duration_ms", GroupBy: "service", Limit: 1500})})
		if has["client"] {
			add("Requests", "traces", "The addresses that send the most.", false,
				model.View{Name: "Busiest clients", Panel: "bar", Width: 4, Query: requests(model.ViewQuery{Agg: "count", GroupBy: "attr:client.address", Limit: 10})})
		}
		if has["database"] {
			add("Requests", "traces", "How long the database takes to answer.", false,
				model.View{Name: "Database time (p95)", Panel: "timeseries", Width: 6, Query: model.ViewQuery{Signal: "traces", Range: "24h", Agg: "p95", Value: "duration_ms", GroupBy: "name",
					Filters: []model.Condition{{Field: "attr:db.system.name", Op: "exists"}}}})
		}
		add("Requests", "traces", "The slowest recent request, step by step.", false,
			model.View{Name: "Slowest request", Panel: "waterfall", Width: 12, Query: model.ViewQuery{Signal: "traces", Range: "24h", Order: "slowest"}})
	}
	if has["logs"] {
		add("Logs", "logs", "Error lines over time, by service.", true,
			model.View{Name: "Errors logged", Panel: "bar_timeseries", Width: 8, Query: logs(model.ViewQuery{Agg: "count", GroupBy: "service", Filters: []model.Condition{broken}})})
		add("Logs", "logs", "The error lines that come back most.", true,
			model.View{Name: "Commonest errors", Panel: "bar", Width: 4, Query: logs(model.ViewQuery{Agg: "count", GroupBy: "message_shape", Limit: 10, Filters: []model.Condition{broken}})})
		add("Logs", "logs", "How much each service writes.", false,
			model.View{Name: "Log lines by service", Panel: "timeseries", Width: 6, Query: logs(model.ViewQuery{Agg: "count", GroupBy: "service"})})
		add("Logs", "logs", "Info, warnings and errors, side by side.", false,
			model.View{Name: "Log lines by level", Panel: "bar_timeseries", Width: 6, Query: logs(model.ViewQuery{Agg: "count", GroupBy: "severity"})})
		add("Logs", "logs", "One number: errors in the last day.", false,
			model.View{Name: "Errors today", Panel: "stat", Width: 4, Query: logs(model.ViewQuery{Agg: "count", Filters: []model.Condition{broken}})})
	}
	metrics, err := s.metricNames(recipeMetrics)
	if err != nil {
		return nil, err
	}
	for i, metric := range metrics {
		line := "The average, by service."
		if unit := strings.Trim(metric.unit, "{}"); unit != "" && unit != "1" {
			line = "The average, in " + unit + ", by service."
		}
		add("Metrics", "metrics", line, i < 2, model.View{Name: metric.name, Panel: "timeseries", Width: 6,
			Query: model.ViewQuery{Signal: "metrics", Range: "24h", Agg: "avg", Value: "value", GroupBy: "service",
				Filters: []model.Condition{{Field: "name", Op: "eq", Value: metric.name}}}})
	}
	return recipes, nil
}

// AnyServerSpan is whether what arrives says which spans are a request being
// answered. Where nothing does, a filter on it hides everything.
func (s *Store) AnyServerSpan() (bool, error) {
	var found bool
	err := s.rdb.QueryRow(`SELECT EXISTS(SELECT 1 FROM (SELECT kind, signal FROM events ORDER BY id DESC LIMIT 20000)
WHERE signal = 'traces' AND kind = 'SERVER')`).Scan(&found)
	return found, err
}

type metricName struct{ name, unit, kind string }

// metricNames is the metrics that report most, with the unit each came with.
func (s *Store) metricNames(limit int) ([]metricName, error) {
	rows, err := s.rdb.Query(`SELECT name, MAX(unit), MAX(metric_type) FROM
(SELECT name, unit, metric_type FROM events WHERE signal = 'metrics' ORDER BY timestamp_ns DESC LIMIT 20000)
GROUP BY name ORDER BY COUNT(*) DESC, name LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []metricName
	for rows.Next() {
		var metric metricName
		if err := rows.Scan(&metric.name, &metric.unit, &metric.kind); err != nil {
			return nil, err
		}
		names = append(names, metric)
	}
	return names, rows.Err()
}

// MetricList is every metric seen lately, for an agent that has to name one.
func (s *Store) MetricList() ([]map[string]string, error) {
	metrics, err := s.metricNames(200)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]string, 0, len(metrics))
	for _, metric := range metrics {
		out = append(out, map[string]string{"name": metric.name, "unit": metric.unit, "type": metric.kind})
	}
	return out, nil
}
