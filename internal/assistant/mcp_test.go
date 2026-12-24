package assistant

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hushkey-app/guard/internal/telemetry/model"
)

func post(t *testing.T, server *httptest.Server, token, body string) (int, map[string]any) {
	t.Helper()
	request, _ := http.NewRequest(http.MethodPost, server.URL, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	var answer map[string]any
	_ = json.Unmarshal(raw, &answer)
	return response.StatusCode, answer
}

func toolNames(answer map[string]any) string {
	var names []string
	for _, tool := range answer["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	return strings.Join(names, " ")
}

func TestMCP(t *testing.T) {
	store := workload(t)
	server := httptest.NewServer(NewMCP(store))
	defer server.Close()
	reader, err := store.CreateAgentKey(model.AgentKey{Name: "reader"})
	if err != nil {
		t.Fatal(err)
	}
	writer, err := store.CreateAgentKey(model.AgentKey{Name: "writer", CanWrite: true})
	if err != nil {
		t.Fatal(err)
	}

	for _, token := range []string{"", "gak_nope", "GUARD_TOKEN"} {
		if status, _ := post(t, server, token, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); status != http.StatusUnauthorized {
			t.Errorf("%q answered %d", token, status)
		}
	}
	_, hello := post(t, server, reader.Token, `{"jsonrpc":"2.0","id":"a","method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`)
	if result := hello["result"].(map[string]any); hello["id"] != "a" || result["protocolVersion"] != "2025-06-18" || result["instructions"] == "" {
		t.Fatalf("%v", hello)
	}
	if status, _ := post(t, server, reader.Token, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); status != http.StatusAccepted {
		t.Errorf("a notification answered %d", status)
	}

	_, list := post(t, server, reader.Token, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if names := toolNames(list); strings.Contains(names, "save_") || strings.Contains(names, "draft_") || !strings.Contains(names, "overview") {
		t.Fatalf("a key that reads was offered %s", names)
	}
	_, list = post(t, server, writer.Token, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if names := toolNames(list); !strings.Contains(names, "save_view") || strings.Contains(names, "draft_") {
		t.Fatalf("a key that saves was offered %s", names)
	}

	save := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"save_view","arguments":{"name":"Slow","panel":"bar","signal":"traces","agg":"p95","group_by":"http.route"}}}`
	_, refused := post(t, server, reader.Token, save)
	if refused["result"].(map[string]any)["isError"] != true {
		t.Fatalf("not offered is not allowed: %v", refused)
	}
	if views, _ := store.Views(); len(views) != 0 {
		t.Fatal("a key that reads saved a panel")
	}
	_, saved := post(t, server, writer.Token, save)
	if saved["result"].(map[string]any)["isError"] != false {
		t.Fatalf("%v", saved)
	}
	if views, _ := store.Views(); len(views) != 1 || views[0].Name != "Slow" {
		t.Fatalf("%+v", views)
	}
	// An alert that would tell nobody is not one.
	_, nowhere := post(t, server, writer.Token, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"save_machine_alert","arguments":{"metric":"down"}}}`)
	if text := toolText(nowhere); !strings.Contains(text, "no destination") {
		t.Fatalf("%s", text)
	}
	if _, err := store.SaveWebhook(model.Webhook{Name: "ops", URL: "https://example.test/hook"}); err != nil {
		t.Fatal(err)
	}
	_, there := post(t, server, writer.Token, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"save_machine_alert","arguments":{"metric":"down","destination":"OPS"}}}`)
	if rules, _ := store.Monitors(); len(rules) != 1 || !rules[0].Enabled {
		t.Fatalf("%v %+v", there, rules)
	}

	if err := store.RevokeAgentKey(writer.ID); err != nil {
		t.Fatal(err)
	}
	if status, _ := post(t, server, writer.Token, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); status != http.StatusUnauthorized {
		t.Errorf("a revoked key answered %d", status)
	}
	if listed, _ := store.AgentKeys(); listed[0].LastUsedAt.IsZero() {
		t.Error("when it was used is not recorded")
	}
}

func toolText(answer map[string]any) string {
	return answer["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
}

func TestMCPRefusesWhatItIsNot(t *testing.T) {
	store := workload(t)
	server := httptest.NewServer(NewMCP(store))
	defer server.Close()
	key, _ := store.CreateAgentKey(model.AgentKey{Name: "reader"})
	for name, change := range map[string]func(*http.Request){
		"405": func(r *http.Request) { r.Method = http.MethodGet },
		"403": func(r *http.Request) { r.Header.Set("Origin", "https://elsewhere.test") },
	} {
		request, _ := http.NewRequest(http.MethodPost, server.URL, strings.NewReader(`{"id":1,"method":"ping"}`))
		request.Header.Set("Authorization", "Bearer "+key.Token)
		change(request)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if !strings.HasPrefix(response.Status, name) {
			t.Errorf("wanted %s, got %s", name, response.Status)
		}
	}
	if status, _ := post(t, server, key.Token, `[]`); status != http.StatusBadRequest {
		t.Errorf("a batch answered %d", status)
	}
	if _, answer := post(t, server, key.Token, `{"id":1,"method":"resources/list"}`); answer["error"] == nil {
		t.Errorf("%v", answer)
	}
}

// No tool may take what would point it somewhere else: a machine to run on, a
// secret to read, an address to send to.
func TestNoToolReachesPastTelemetry(t *testing.T) {
	session := NewSession(workload(t), "")
	session.canWrite = true
	writer := session.Tools()
	session.draft = func(Draft) {}
	for _, tool := range append(writer, session.Tools()...) {
		for name := range tool.Schema["properties"].(map[string]any) {
			for _, never := range []string{"command", "url", "node_id", "webhook", "token", "secret", "workspace", "password", "delete"} {
				if strings.Contains(name, never) {
					t.Errorf("%s takes %s", tool.Name, name)
				}
			}
		}
		if tool.Writes != strings.HasPrefix(tool.Name, "save_") {
			t.Errorf("%s does not say whether it writes", tool.Name)
		}
	}
}
