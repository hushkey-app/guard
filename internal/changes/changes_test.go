package changes

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAWriteThatWorkedIsCounted(t *testing.T) {
	status := http.StatusOK
	handler := Watch(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if status != http.StatusOK {
			w.WriteHeader(status)
		}
		w.Write([]byte("{}"))
	}))
	for _, test := range []struct {
		method, path string
		status       int
		area         string
		counted      bool
	}{
		{"PUT", "/api/cluster/4", 200, "cluster", true},
		{"POST", "/api/deploy/groups", 200, "deploy", true},
		{"DELETE", "/api/members/2", 204, "members", true},
		{"POST", "/api/backup/restore", 200, All, true},
		// A POST only because the question is too long for an address.
		{"POST", "/api/views/preview", 200, "views", false},
		{"POST", "/api/backup", 200, All, false},
		// It failed, so there is nothing new to read.
		{"PUT", "/api/cluster/4", 400, "cluster", false},
		{"GET", "/api/cluster", 200, "cluster", false},
		// Ingest is not somebody changing something.
		{"POST", "/v1/traces", 200, "traces", false},
		{"POST", "/api/events", 200, "events", false},
		{"POST", "/login/google", 303, "login", false},
	} {
		status = test.status
		before := Now().Areas[test.area]
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(test.method, test.path, nil))
		if counted := Now().Areas[test.area] != before; counted != test.counted {
			t.Errorf("%s %s answering %d: counted %v", test.method, test.path, test.status, counted)
		}
	}
	if Now().Boot == 0 {
		t.Fatal("a restart could not be told from a quiet minute")
	}
}

// A page streams over some of these.
func TestTheWriterUnderneathIsStillReachable(t *testing.T) {
	handler := Watch(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/cluster/run", nil))
}
