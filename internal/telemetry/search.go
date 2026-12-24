package telemetry

import (
	"errors"
	"strings"
	"time"

	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// Search is the records themselves: the same conditions a panel takes, and a
// piece of text looked for wherever a person would look for it.
//
// Beside Query rather than on it, because Query answers the filter bar, which has
// five boxes, and an agent narrowing by http.route needs the conditions. Beside
// DrillView because that one starts from a mark on a panel.
func (s *Store) Search(q ViewQuery, text, order string, limit int) (model.Drill, error) {
	drill := model.Drill{Events: []Event{}}
	// Checked as a list of records, which is what this is: no panel, no measure.
	if err := (ViewQuery{Signal: q.Signal, Filters: q.Filters, Range: q.Range, From: q.From, To: q.To}).ValidateFor("timeseries"); err != nil {
		return drill, err
	}
	where, args, err := whereClause(q, time.Now().UTC())
	if err != nil {
		return drill, err
	}
	if text = strings.ToLower(strings.TrimSpace(text)); text != "" {
		clause := `(LOWER(message) LIKE ? OR LOWER(name) LIKE ? OR LOWER(trace_id) LIKE ? OR LOWER(attributes_json) LIKE ?)`
		if where == "" {
			where = " WHERE " + clause
		} else {
			where += " AND " + clause
		}
		for range 4 {
			args = append(args, "%"+text+"%")
		}
	}
	by := ""
	switch order {
	case "", "newest":
		by = "timestamp_ns DESC, id DESC"
	case "oldest":
		by = "timestamp_ns ASC, id ASC"
	case "slowest":
		by = "duration_ms DESC, timestamp_ns DESC"
	default:
		return drill, errors.New("order is newest, oldest or slowest")
	}
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	if err := s.rdb.QueryRow(`SELECT COUNT(*) FROM events`+where, args...).Scan(&drill.Total); err != nil {
		return drill, err
	}
	rows, err := s.rdb.Query(`SELECT id,signal,timestamp_ns,received_at_ns,service,instance,scope,name,severity,message,trace_id,span_id,parent_span_id,kind,duration_ms,metric_value,unit,metric_type,attributes_json
FROM events`+where+` ORDER BY `+by+` LIMIT ?`, append(args, limit)...)
	if err != nil {
		return drill, err
	}
	defer rows.Close()
	drill.Events, err = scanEvents(rows)
	return drill, err
}
