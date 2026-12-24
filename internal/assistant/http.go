package assistant

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"
)

// Handler is POST /api/assistant/ask: a question in, a line of JSON for each step
// out.
//
// A raw handler and not an endpoint because the typed layer answers with a value,
// and this takes half a minute: somebody watching "Read 15 errors in checkout" is
// waiting for an answer, and somebody watching nothing is wondering whether it is
// broken. Lines of JSON rather than server-sent events because EventSource cannot
// send a body, and the conversation is one.
//
// authorize is asked with no role. Asking reads what the person can already open;
// admin says whether they may read the rest.
func (s *Service) Handler(authorize func(*http.Request) error, admin func(*http.Request) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := authorize(r); err != nil {
			refuse(w, http.StatusUnauthorized, err)
			return
		}
		var question Question
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&question); err != nil {
			refuse(w, http.StatusBadRequest, errors.New("that question could not be read"))
			return
		}
		if err := question.Validate(); err != nil {
			refuse(w, http.StatusBadRequest, err)
			return
		}
		question.Admin = admin(r)

		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Cache-Control", "no-store")
		// nginx holds a response back until it has a buffer of it.
		w.Header().Set("X-Accel-Buffering", "no")
		flusher := http.NewResponseController(w)
		encoder := json.NewEncoder(w)
		write := func(note Note) {
			// A closed tab is noticed by the context, which stops the question.
			_ = encoder.Encode(note)
			_ = flusher.Flush()
		}

		notes, done := make(chan Note, 16), make(chan error, 1)
		go func() {
			defer func() {
				if problem := recover(); problem != nil {
					slog.Error("a question panicked", slog.Any("panic", problem))
					done <- errors.New("guard could not answer that")
				}
			}()
			done <- s.Ask(r.Context(), question, func(note Note) {
				select {
				case notes <- note:
				case <-r.Context().Done():
				}
			})
		}()
		// The model can think for a minute without a word, and a proxy somewhere
		// closes a connection that has been quiet for less.
		beat := time.NewTicker(10 * time.Second)
		defer beat.Stop()
		write(Note{Type: "started"})
		for {
			select {
			case note := <-notes:
				write(note)
			case <-beat.C:
				write(Note{Type: "wait"})
			case err := <-done:
				for len(notes) > 0 {
					write(<-notes)
				}
				if err != nil && r.Context().Err() == nil {
					write(Note{Type: "error", Text: err.Error()})
				}
				return
			}
		}
	}
}

func refuse(w http.ResponseWriter, status int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}
