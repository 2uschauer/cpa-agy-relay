package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/longafterx/cpa-agy-relay/internal/mcpgate"
)

const hookInput = `{"conversationId":"sid","stepIdx":23,"cwd":"secret","toolCall":{"id":"a","name":"mcp_test_lookup","args":{"name":"secret"}}}`

func checkDecision(t *testing.T, input, want string) {
	t.Helper()
	var out bytes.Buffer
	gate(strings.NewReader(input), &out)
	var result struct{ Decision, Reason string }
	if json.Unmarshal(out.Bytes(), &result) != nil || result.Decision != want || (want == "deny" && result.Reason == "") {
		t.Fatalf("want %s, got %s", want, out.String())
	}
}

func TestGateForwardsOnlySessionStepAndToolIdentity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.RequestURI() != "/gate" || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("unexpected guard request")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		data, err := io.ReadAll(r.Body)
		var hook mcpgate.Hook
		if err != nil || json.Unmarshal(data, &hook) != nil || hook.ConversationID != "sid" || hook.Step != 23 || hook.ToolCall.ID != "a" || hook.ToolCall.Name != "mcp_test_lookup" || bytes.Contains(data, []byte("secret")) {
			t.Errorf("unexpected guard data: %s", data)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	t.Setenv("CPA_AGY_RELAY_MCP_ADDR", server.Listener.Addr().String())
	t.Setenv("CPA_AGY_RELAY_MCP_TOKEN", "test-token")
	checkDecision(t, hookInput, "allow")
	for _, input := range []string{"{", hookInput + "{}", hookInput + "!", hookInput + strings.Repeat(" ", 16<<20), strings.Replace(hookInput, "sid", "", 1), strings.Replace(hookInput, "23", "0", 1), strings.Replace(hookInput, "sid", strings.Repeat("a", 129), 1)} {
		checkDecision(t, input, "deny")
	}
}

func TestGateFailsClosed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer server.Close()
	addr := server.Listener.Addr().String()
	for _, cfg := range [][2]string{{"", "key"}, {addr, ""}, {addr, "key"}, {"127.0.0.1:99999", "key"}, {"localhost:80", "key"}, {"127.0.0.1:0", "key"}} {
		t.Setenv("CPA_AGY_RELAY_MCP_ADDR", cfg[0])
		t.Setenv("CPA_AGY_RELAY_MCP_TOKEN", cfg[1])
		checkDecision(t, hookInput, "deny")
	}
}
