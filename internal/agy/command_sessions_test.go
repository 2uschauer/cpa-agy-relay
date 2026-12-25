package agy

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// Exercise the real stream interpreter and MCP bridge with one available slot.
// The same resident must receive the replay in a fresh session.
func TestCommandStatusReplacesOnlyMatchingPendingTurn(t *testing.T) {
	cfg, _ := setupMCPAndPromptAgents(t)
	cfg.AccountHome = t.TempDir()
	cfg.MCPBatch = true
	cfg.MCPMaxConcurrent = 1
	cfg.MCPMaxConcurrentPerAccount = 1
	cfg.RequestTimeout = "30s"
	cfg.ACPRecycleAfterSessions = 1 // A replay must be able to drain a full resident.
	SetConfig(cfg)
	t.Setenv("CPA_TEST_MCP_TURN_USAGE", "true")
	path := cfg.Workdir + "/replay.jsonl"
	t.Setenv("CPA_TEST_MCP_REPLAY_HISTORY", path)
	defer dropAllConvs()
	defer func() {
		mcpTurns.cancelExcept(nil)
		until := time.Now().Add(3 * time.Second)
		for time.Now().Before(until) {
			mcpTurns.mu.Lock()
			n := len(mcpTurns.live) + len(mcpTurns.waiting)
			mcpTurns.mu.Unlock()
			if n == 0 {
				return
			}
			time.Sleep(time.Millisecond * 10)
		}
		t.Error("pending turns survived cleanup")
	}()
	tools := []json.RawMessage{fallbackTool("lookup", "private_schema_marker")}
	req := Request{AuthID: "fixture", Model: "agy-relay/default", Format: "codex", SourceFormat: "codex", StreamID: "status"}
	opts := agyOptions{HasTools: true}
	var output []responseObject
	run := func(items []responseObject) error {
		output = nil
		var err error
		req.Payload, err = json.Marshal(responseObject{"input": items, "tools": tools, "stream": true, "parallel_tool_calls": true})
		if err != nil {
			t.Fatal(err)
		}
		closed := false
		req.output = StreamOutput{
			Emit: func(_ string, frame []byte) error {
				_, data, ok := strings.Cut(string(frame), "data: ")
				if !ok {
					return nil
				}
				var evt struct {
					Type     string
					Response struct{ Output []responseObject }
				}
				if e := json.Unmarshal([]byte(data), &evt); e != nil {
					return e
				}
				if evt.Type == "response.completed" {
					output = evt.Response.Output
				}
				return nil
			},
			Close:          func(_ string, e error) { closed, err = true, e },
			CloseWithUsage: func(_ string, e error, _ []UsageMeasurement) { closed, err = true, e },
		}
		executeStreamACP(req, cfg, opts)
		if !closed {
			t.Fatal("stream was not closed")
		}
		return err
	}
	items := []responseObject{{"type": "message", "role": "user", "content": "ask the fixture"}}
	if err := run(items); err != nil || len(output) != 1 || output[0]["type"] != "function_call" {
		t.Fatalf("first call: %v, output=%v", err, output)
	}
	call := output[0]
	id := call["call_id"].(string)
	status := "<command_sessions>running 12345</command_sessions>"
	items = append(items, responseObject{"type": "function_call", "name": call["name"], "arguments": call["arguments"], "call_id": id},
		responseObject{"type": "function_call_output", "call_id": id, "output": "fixture_result_456"},
		responseObject{"type": "message", "role": "developer", "content": []responseObject{{"type": "input_text", "text": status}}})
	promptCfg := cfg
	promptCfg.ACPToolTransport = "prompt"
	legacy := req
	legacy.Payload, _ = json.Marshal(responseObject{"input": items, "tools": tools})
	if p, err := planACP(legacy, opts, promptCfg); mcpErrorStatus(err) != 409 {
		if p != nil {
			p.release()
		}
		t.Fatalf("prompt mode accepted native status replay: %v", err)
	}
	req.AuthID = "other"
	if err := run(items); mcpErrorStatus(err) != 409 {
		t.Fatalf("wrong owner should be rejected before replay: %v", err)
	}
	req.AuthID = "fixture"
	invalid := append([]responseObject(nil), items...)
	invalid[0] = responseObject{"type": "message", "role": "user", "content": "edited history"}
	if err := run(invalid); mcpErrorStatus(err) != 409 {
		t.Fatalf("edited history: %v", err)
	}
	if err := run(items[2:]); mcpErrorStatus(err) != 409 {
		t.Fatalf("missing history: %v", err)
	}
	savedTools := tools
	tools = nil
	if err := run(items); mcpErrorStatus(err) != 409 {
		t.Fatalf("missing tool definitions: %v", err)
	}
	tools = savedTools
	if owner, ok := MCPCallOwner(id); !ok || owner != "fixture" {
		t.Fatal("bad replay consumed the real waiter")
	}
	resident := livePooledACP(cfg)
	if err := run(items); err != nil || len(output) != 1 || output[0]["type"] != "message" {
		t.Fatalf("status replay failed: %v, output=%v", err, output)
	}
	if resident == nil {
		t.Fatal("missing resident")
	}
	awaitACPExit(t, resident)
	rawPIDs, _ := os.ReadFile(cfg.Workdir + "/pids.log")
	if len(strings.Fields(string(rawPIDs))) != 1 {
		t.Fatalf("unexpected replay processes %q", rawPIDs)
	}
	if _, ok := MCPCallOwner(id); ok {
		t.Fatal("stale tool call retained")
	}
	if err := run(items); mcpErrorStatus(err) != 409 {
		t.Fatalf("duplicate accepted: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v struct{ Prompt []struct{ Text string } }
	if err = json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	var text string
	for _, part := range v.Prompt {
		text += part.Text
	}
	if strings.Count(text, status) != 1 || strings.Count(text, "fixture_result_456") != 1 || strings.Index(text, status) < strings.Index(text, "fixture_result_456") {
		t.Fatalf("missing, reordered or duplicated context in replay: %q", text)
	}
	t.Log("single slot released, original result and developer status retained, wrong owner / changed history / duplicate rejected")
}
