// Package changes is how a page finds out that what it is showing has moved.
//
// Most of the dashboard is things that change when somebody changes them: a
// member, a destination, a deploy group. Reading them every few seconds to
// notice the one time a week they did would be a lot of reading, so the pages
// read them on arrival and then not again — which meant a machine added in one
// tab was missing from the other until somebody pressed reload.
//
// So there is one number per area, counted up whenever something in it is
// written, and every open page reads all of them in one small request. A number
// that moved is a reason to read that area again; a number that did not is a
// request nobody had to make.
//
// In memory, and that is enough: a page that sees a different Boot reads
// everything again, which is what it should do after a restart anyway.
package changes

import (
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// All is the area that means every area: a restored backup replaces the lot.
const All = "all"

// WritesHeader carries, on a read, how many writes had finished when it
// arrived. Set here and never by the caller; the middleware that shares one
// answer between identical requests is told to tell them apart by it.
const WritesHeader = "X-Guard-Writes"

var (
	mu     sync.Mutex
	counts = map[string]int64{}
	writes int64
	boot   = time.Now().UnixNano()
)

// Snapshot is every area's number, and which run of the server counted them.
type Snapshot struct {
	Boot  int64            `json:"boot"`
	Areas map[string]int64 `json:"areas"`
}

// Touch says something in these areas was written.
func Touch(areas ...string) {
	mu.Lock()
	defer mu.Unlock()
	writes++
	for _, area := range areas {
		if area != "" {
			counts[area]++
		}
	}
}

// Now is every number as it stands.
func Now() Snapshot {
	mu.Lock()
	defer mu.Unlock()
	return Snapshot{Boot: boot, Areas: maps.Clone(counts)}
}

// Watch counts every write that goes through the API: whatever is not a read
// and did not fail, under the area its path names.
//
// Here rather than in each handler, because the one that forgot would be the
// page that is out of date, and nothing would say so.
//
// It also marks every read with the writes before it. Identical reads at the
// same moment share one answer, and without the mark a page that saves and then
// reads can be handed the answer to a read that began before the save — the row
// it just changed, as it was.
func Watch(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		area := AreaOf(r.Method, r.URL.Path)
		if area == "" {
			mu.Lock()
			r.Header.Set(WritesHeader, strconv.FormatInt(writes, 10))
			mu.Unlock()
			next.ServeHTTP(w, r)
			return
		}
		recorder := &recorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(recorder, r)
		if recorder.status < http.StatusBadRequest {
			Touch(area)
		}
	})
}

// Questions are the requests that are a POST because what they ask does not fit
// in an address, or should not be written down in one, and that write nothing.
// The panel builder sends one with every keystroke.
//
// Forgetting one here costs a few reads that find nothing new, which is the
// right way round for a list somebody has to remember to add to.
var Questions = map[string]bool{
	"/api/analytics/preview":            true,
	"/api/backup":                       true,
	"/api/cloud/storage/keys":           true,
	"/api/cloud/storage/link":           true,
	"/api/registries/retention/preview": true,
	"/api/views/drill":                  true,
	"/api/views/preview":                true,
}

// AreaOf is which area a request writes to, or nothing when it writes to none.
func AreaOf(method, path string) string {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return ""
	}
	rest, ok := strings.CutPrefix(path, "/api/")
	if !ok {
		return ""
	}
	if Questions[path] {
		return ""
	}
	area, _, _ := strings.Cut(rest, "/")
	switch area {
	case "backup":
		return All
	case "events", "logs", "traces", "metrics":
		// Telemetry arrives all day and has its own tick.
		return ""
	}
	return area
}

// recorder remembers the status. It unwraps, so a handler that streams or takes
// the connection over still can.
type recorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *recorder) WriteHeader(status int) {
	if !r.wrote {
		r.status, r.wrote = status, true
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(body []byte) (int, error) {
	r.wrote = true
	return r.ResponseWriter.Write(body)
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
