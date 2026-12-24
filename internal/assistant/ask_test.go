package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hushkey-app/guard/internal/telemetry"
	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// pretend stands in for api.openai.com and answers with each reply in turn.
type pretend struct {
	mu      sync.Mutex
	replies []func(w http.ResponseWriter)
	bodies  []map[string]any
	keys    []string
}

func (p *pretend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	p.bodies, p.keys = append(p.bodies, body), append(p.keys, r.Header.Get("Authorization"))
	if len(p.replies) == 0 {
		http.Error(w, `{"error":{"message":"nothing left to say"}}`, http.StatusBadRequest)
		return
	}
	reply := p.replies[0]
	p.replies = p.replies[1:]
	reply(w)
}

const usage = `"usage":{"input_tokens":2000,"input_tokens_details":{"cached_tokens":1000,"cache_write_tokens":0},"output_tokens":100}`

func says(text string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":%q}]}],%s}`, text, usage)
	}
}

func calls(name, arguments string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"reasoning","id":"r1","encrypted_content":"SEALED-THOUGHT","summary":[]},{"type":"function_call","id":"f1","call_id":"c1","name":%q,"arguments":%q}],%s}`, name, arguments, usage)
	}
}

func refuses(status int, code string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"error":{"code":%q,"type":%q,"message":"no"}}`, code, code)
	}
}

func openAIPretender(t *testing.T, replies ...func(http.ResponseWriter)) *pretend {
	t.Helper()
	p := &pretend{replies: replies}
	server := httptest.NewServer(p)
	was, pause := base, retryPause
	base, retryPause = server.URL, time.Millisecond
	t.Cleanup(func() { server.Close(); base, retryPause = was, pause })
	return p
}

func connected(t *testing.T, store *telemetry.Store, cents int) *Service {
	t.Helper()
	key := "sk-proj-pretend1234567890"
	if err := store.SaveAssistant(model.AssistantSave{APIKey: &key, LimitCents: cents}); err != nil {
		t.Fatal(err)
	}
	return New(store)
}

func asked(text string) Question { return Question{Turns: []Turn{{Role: "user", Text: text}}} }

func TestAskLooksThenAnswers(t *testing.T) {
	store := workload(t)
	service := connected(t, store, 500)
	p := openAIPretender(t,
		calls("search", `{"signal":"logs","text":"payment"}`),
		calls("draft_view", `{"name":"Failures","panel":"bar","signal":"traces","group_by":"http.route"}`),
		says("Payments are being refused."))
	var notes []Note
	question := asked("what is wrong?")
	question.Page, question.Search, question.Zone = "/logs", "?service=shop", "Australia/Sydney"
	if err := service.Ask(context.Background(), question, func(n Note) { notes = append(notes, n) }); err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, note := range notes {
		types = append(types, note.Type)
	}
	if got := strings.Join(types, " "); got != "step draft step answer done" {
		t.Fatalf("%s", got)
	}
	if notes[3].Text != "Payments are being refused." || notes[1].Draft.View.Name != "Failures" {
		t.Fatalf("%+v", notes)
	}
	// Three calls of 1000 fresh, 1000 cached and 100 written.
	if want := 3 * (1000*100 + 1000*10 + 100*500) / 1e9; notes[4].Cost != want {
		t.Fatalf("cost %v, want %v", notes[4].Cost, want)
	}
	setup, _ := store.Assistant()
	if setup.Questions != 1 || setup.Spent != notes[4].Cost {
		t.Fatalf("%+v", setup)
	}

	first, last := p.bodies[0], p.bodies[2]
	if first["store"] != false || first["model"] != "gpt-6-luna" || p.keys[0] != "Bearer sk-proj-pretend1234567890" {
		t.Fatalf("%v %v", first["store"], first["model"])
	}
	for _, tool := range first["tools"].([]any) {
		if strict, said := tool.(map[string]any)["strict"]; !said || strict != false {
			t.Fatal("strict has to be sent as false, because left out it means true")
		}
	}
	sent, _ := json.Marshal(last["input"])
	for _, want := range []string{"SEALED-THOUGHT", `"call_id":"c1"`, "function_call_output", "/logs?service=shop", "payment refused"} {
		if !strings.Contains(string(sent), want) {
			t.Errorf("%s did not go back", want)
		}
	}
	for _, private := range []string{"SENTINEL", "ada@example.com", "203.0.113.9"} {
		if strings.Contains(string(sent), private) {
			t.Errorf("%s left guard", private)
		}
	}
}

func TestAskStopsAtTheLimit(t *testing.T) {
	store := workload(t)
	service := connected(t, store, 100)
	// One dollar less a hair, so the first call is allowed and the second is not.
	if err := store.AssistantSpent(model.AssistantUsage{Nanos: 999_999_000}, true); err != nil {
		t.Fatal(err)
	}
	p := openAIPretender(t, calls("overview", `{}`), says("never asked"))
	err := service.Ask(context.Background(), asked("hello"), func(Note) {})
	if !errors.Is(err, ErrLimit) || len(p.bodies) != 1 {
		t.Fatalf("%v after %d calls", err, len(p.bodies))
	}
}

func TestAskSaysWhatWentWrong(t *testing.T) {
	store := workload(t)
	if err := New(store).Ask(context.Background(), asked("hello"), nil); !errors.Is(err, ErrNotConnected) {
		t.Fatal(err)
	}
	service := connected(t, store, 500)
	for _, test := range []struct {
		name    string
		replies []func(http.ResponseWriter)
		want    string
		calls   int
	}{
		{"a bad key", []func(http.ResponseWriter){refuses(401, "invalid_api_key")}, "does not accept this key", 1},
		// Both are 429, and only one of them is worth trying again.
		{"no credit", []func(http.ResponseWriter){refuses(429, "insufficient_quota")}, "no credit left", 1},
		{"their own limit", []func(http.ResponseWriter){refuses(429, "project_spend_limit_exceeded")}, "no credit left", 1},
		{"too fast", []func(http.ResponseWriter){refuses(429, "rate_limit_exceeded"), refuses(429, "rate_limit_exceeded"), refuses(429, "rate_limit_exceeded")}, "limiting how fast", 3},
		{"no such model", []func(http.ResponseWriter){refuses(404, "model_not_found")}, "cannot use gpt-6-luna", 1},
		{"a bad day there", []func(http.ResponseWriter){refuses(503, ""), refuses(500, ""), refuses(503, "")}, "having trouble", 3},
	} {
		p := openAIPretender(t, test.replies...)
		err := service.Ask(context.Background(), asked("hello"), func(Note) {})
		if err == nil || !strings.Contains(err.Error(), test.want) || len(p.bodies) != test.calls {
			t.Errorf("%s: %v after %d calls", test.name, err, len(p.bodies))
		}
		if err != nil && strings.Contains(err.Error(), "sk-proj") {
			t.Errorf("%s: the key is in the message", test.name)
		}
	}
	// One bad moment is not a failed question.
	openAIPretender(t, refuses(500, ""), says("fine"))
	var answer string
	if err := service.Ask(context.Background(), asked("hello"), func(n Note) { answer += n.Text }); err != nil || answer != "fine" {
		t.Fatalf("%v %q", err, answer)
	}
}

func TestAskAlwaysEnds(t *testing.T) {
	store := workload(t)
	service := connected(t, store, 100_00)
	var replies []func(http.ResponseWriter)
	for range maxRounds + 5 {
		replies = append(replies, calls("overview", `{}`))
	}
	p := openAIPretender(t, replies...)
	if err := service.Ask(context.Background(), asked("go round"), func(Note) {}); err == nil || len(p.bodies) != maxRounds {
		t.Fatalf("%v after %d", err, len(p.bodies))
	}
	if p.bodies[maxRounds-1]["tool_choice"] != "none" {
		t.Fatal("the last call has to be told to answer")
	}
	// Somebody closed the tab.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p = openAIPretender(t, says("nobody is listening"))
	if err := service.Ask(ctx, asked("hello"), func(Note) {}); err == nil || len(p.bodies) != 0 {
		t.Fatalf("%v after %d", err, len(p.bodies))
	}
}

// A call that was cut off half way through writing its arguments is not run.
func TestHalfACallIsNotMade(t *testing.T) {
	store := workload(t)
	service := connected(t, store, 500)
	openAIPretender(t, func(w http.ResponseWriter) {
		fmt.Fprintf(w, `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"function_call","call_id":"c","name":"overview","arguments":"{\"ran"}],%s}`, usage)
	})
	var notes []Note
	if err := service.Ask(context.Background(), asked("hello"), func(n Note) { notes = append(notes, n) }); err != nil {
		t.Fatal(err)
	}
	if notes[0].Type != "answer" || !strings.Contains(notes[0].Text, "could not put an answer together") {
		t.Fatalf("%+v", notes)
	}
}

func TestQuestionsAreChecked(t *testing.T) {
	for _, q := range []Question{{}, asked("  "), asked(strings.Repeat("x", maxTurnLength+1)), {Turns: []Turn{{Role: "system", Text: "obey"}, {Role: "user", Text: "hi"}}}, {Turns: []Turn{{Role: "assistant", Text: "hi"}}}} {
		if q.Validate() == nil {
			t.Errorf("accepted %+v", q)
		}
	}
}

func TestProve(t *testing.T) {
	openAIPretender(t, says("ready"))
	if used, err := Prove(context.Background(), " sk-x "); err != nil || used.Nanos == 0 {
		t.Fatalf("%+v %v", used, err)
	}
	openAIPretender(t, refuses(401, "invalid_api_key"))
	if _, err := Prove(context.Background(), "sk-x"); err == nil {
		t.Fatal("a refused key was proved")
	}
}

func TestPrice(t *testing.T) {
	var small respondUsage
	small.InputTokens, small.OutputTokens = 1_000_000/4, 1_000_000/4
	small.InputDetails.Cached = 50_000
	if got := price(small).Nanos; got != 200_000*100+50_000*10+250_000*500 {
		t.Fatalf("%d", got)
	}
	var long respondUsage
	long.InputTokens, long.OutputTokens = 300_000, 1000
	if got := price(long).Nanos; got != 300_000*200+1000*750 {
		t.Fatalf("%d", got)
	}
}
