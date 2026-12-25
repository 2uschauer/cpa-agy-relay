package agy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testMCPBridge(t *testing.T, c *acpClient, sid, tool string) *mcpBridge {
	t.Helper()
	catalog, err := makeMCPCatalog([]json.RawMessage{fallbackTool(tool, "private_schema_marker")})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	b := newMCPBridge(ctx, cancel, c, catalog, nil)
	t.Cleanup(func() {
		c.deactivateBridge(b)
		cancel()
		c.hub.unregister(b)
		b.pages.close()
	})
	if err := c.activateBridge(sid, b); err != nil {
		t.Fatal(err)
	}
	return b
}

func postLocalMCP(h *mcpHub, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://"+h.addr+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func mcpTestCall(id int, sid, root, tool string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":{},"_meta":{"antigravity.google/conversation_id":%q,"antigravity.google/root_conversation_id":%q}}}`, id, tool, sid, root)
}

func TestMCPHTTPScopedIdentity(t *testing.T) {
	cfg, _ := setupMCPAndPromptAgents(t)
	cfg.ACPMaxProcesses = 2
	SetConfig(cfg)
	c := mustAcquireACP(t, cfg)
	t.Cleanup(func() { releaseACP(c) })
	cfg.AccountHome = t.TempDir()
	other := mustAcquireACP(t, cfg)
	t.Cleanup(func() { releaseACP(other) })
	a, b := testMCPBridge(t, c, "first", "lookup"), testMCPBridge(t, c, "second", "find")
	sibling := testMCPBridge(t, other, "first", "other")
	if c == other || c.hub != other.hub || c.gateToken == other.gateToken || a.name == b.name || a.name == sibling.name {
		t.Fatal("resident/hub identity mismatch")
	}
	h := c.hub
	path := "/mcp/" + a.name
	const list = `{"jsonrpc":"2.0","method":"tools/list","id":1}`
	w := postLocalMCP(h, path, a.token, list)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"name":"lookup"`) || strings.Contains(w.Body.String(), `"name":"find"`) {
		t.Fatalf("wrong catalog %s", w.Body.String())
	}
	for _, token := range []string{"", b.token, sibling.token, c.gateToken, other.gateToken} {
		if got := postLocalMCP(h, path, token, list); got.Code != 403 || got.Body.Len() != 0 {
			t.Fatal("foreign bearer could retrieve tools")
		}
	}
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Host = "example.test" },
		func(r *http.Request) { r.Header.Set("Origin", "https://example.test") },
		func(r *http.Request) { r.Header.Add("Authorization", "Bearer "+b.token) },
		func(r *http.Request) { r.URL.RawQuery = "token=x" },
	} {
		req := httptest.NewRequest(http.MethodPost, "http://"+h.addr+path, strings.NewReader(list))
		req.Header.Set("Authorization", "Bearer "+a.token)
		mutate(req)
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		if out.Code != 403 {
			t.Errorf("unexpected HTTP status %d", out.Code)
		}
	}
	for _, test := range []struct{ sid, root, name string }{
		{"", "", "lookup"}, {b.sid, b.sid, "lookup"}, {a.sid, b.sid, "lookup"}, {a.sid, a.sid, "find"}, {a.sid, a.sid, "run_command"},
	} {
		res := postLocalMCP(h, path, a.token, mcpTestCall(2, test.sid, test.root, test.name))
		var msg acpMessage
		if json.Unmarshal(res.Body.Bytes(), &msg) != nil || msg.Error == nil || msg.Error.Code != -32602 {
			t.Fatalf("accepted invalid MCP identity %+v", test)
		}
	}
	guard := func(sid, tool string) string {
		return fmt.Sprintf(`{"conversationId":%q,"stepIdx":7,"toolCall":{"id":"t","name":%q}}`, sid, tool)
	}
	name := a.prefix() + "lookup"
	for _, test := range []struct {
		token, sid, name string
		status           int
	}{
		{c.gateToken, a.sid, name, 204}, {c.gateToken, b.sid, name, 403}, {other.gateToken, a.sid, name, 403},
		{a.token, a.sid, name, 403}, {c.gateToken, a.sid, "read_file", 403}, {c.gateToken, a.sid, b.prefix() + "find", 403},
		{other.gateToken, sibling.sid, sibling.prefix() + "other", 204},
	} {
		if got := postLocalMCP(h, "/gate", test.token, guard(test.sid, test.name)); got.Code != test.status {
			t.Errorf("gate status %d, want %d", got.Code, test.status)
		}
	}
	for _, test := range []struct {
		sid, name, title string
		allowed          bool
	}{
		{a.sid, name, "Run " + name, true}, {b.sid, name, name, false}, {"", name, name, false}, {a.sid, "read_file", name, false}, {a.sid, b.prefix() + "find", name, false},
	} {
		raw, _ := json.Marshal(responseObject{"sessionId": test.sid, "toolCall": responseObject{"toolCallId": "t", "name": test.name, "title": test.title},
			"options": []responseObject{{"kind": "allow_once", "optionId": "allow"}}})
		if (c.allowOption(raw) == "allow") != test.allowed {
			t.Errorf("wrong permission for %v", test)
		}
	}
	c.deactivateBridge(a)
	if got := postLocalMCP(h, "/gate", c.gateToken, guard(a.sid, name)); got.Code != 403 {
		t.Fatal("late authorization")
	}
	h.unregister(a)
	if got := postLocalMCP(h, path, a.token, list); got.Code != 403 {
		t.Fatal("expired MCP token remained usable")
	}
	if got := postLocalMCP(h, "/mcp/"+b.name, b.token, list); got.Code != 200 {
		t.Fatal("removing one session broke another")
	}
}

func TestMCPHTTPCancellationIsScopedToInvocationOwner(t *testing.T) {
	cfg, _ := setupMCPAndPromptAgents(t)
	c := mustAcquireACP(t, cfg)
	t.Cleanup(func() { releaseACP(c) })
	a, b := testMCPBridge(t, c, "A", "lookup"), testMCPBridge(t, c, "B", "lookup")
	// Independent MCP clients can reuse the same JSON-RPC request ID.
	call := func(bridge *mcpBridge) *httptest.ResponseRecorder {
		return postLocalMCP(c.hub, "/mcp/"+bridge.name, bridge.token, mcpTestCall(7, bridge.sid, bridge.sid, "lookup"))
	}
	launch := func(bridge *mcpBridge) (*mcpInvocation, <-chan *httptest.ResponseRecorder) {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- call(bridge) }()
		select {
		case req := <-bridge.calls:
			return req, done
		case <-time.After(2 * time.Second):
			t.Fatal("no invocation")
			return nil, nil
		}
	}
	_, one := launch(a)
	req, two := launch(b)
	if duplicate := call(a); !strings.Contains(duplicate.Body.String(), `"code":-32600`) {
		t.Fatal("duplicate JSON-RPC ID accepted")
	}
	notification := `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`
	if got := postLocalMCP(c.hub, "/mcp/"+a.name, a.token, notification); got.Code != 202 {
		t.Fatal("cancellation rejected")
	}
	select {
	case <-one:
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled HTTP request remained blocked")
	}
	if a.ctx.Err() == nil || b.ctx.Err() != nil {
		t.Fatal("cancellation reached wrong turn")
	}
	req.answer <- []map[string]any{{"type": "text", "text": "sibling"}}
	select {
	case result := <-two:
		if !strings.Contains(result.Body.String(), "sibling") {
			t.Fatal("lost sibling result")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sibling invocation remained blocked")
	}
	for _, bridge := range []*mcpBridge{a, b} {
		bridge.mu.Lock()
		n := len(bridge.pending)
		bridge.mu.Unlock()
		if n != 0 {
			t.Fatalf("leaked %d pending requests", n)
		}
	}
}
