package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// This child multiplexes ACP prompts and permission replies on stdin while
// individual HTTP MCP invocations wait for their own client results.
type fakeMCPServer struct {
	Name, Type, URL string
	Headers         []struct{ Name, Value string }
}

type fakeMCPSession struct {
	id       string
	server   fakeMCPServer
	ctx      context.Context
	cancel   context.CancelFunc
	approval chan acpMessage
	send     func(any) error
}

func (s *fakeMCPSession) rpc(id int, method string, params any) (acpMessage, error) {
	var reply acpMessage
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return reply, err
	}
	req, err := http.NewRequestWithContext(s.ctx, http.MethodPost, s.server.URL, bytes.NewReader(raw))
	if err != nil {
		return reply, err
	}
	req.Header.Set("Content-Type", "application/json")
	for _, h := range s.server.Headers {
		req.Header.Set(h.Name, h.Value)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return reply, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return reply, fmt.Errorf("HTTP %d during %s", res.StatusCode, method)
	}
	if err := json.NewDecoder(res.Body).Decode(&reply); err != nil {
		return reply, err
	}
	if reply.Error != nil {
		return reply, reply.Error
	}
	return reply, nil
}

func fakeMCPTrace(path string, what ...any) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintln(f, what...)
	return err
}

const fakeMCPPollError = "E1217 17:12:56.123472  25 errorreport.go:287] Failed to poll FetchAvailableModels: Post private-endpoint: EOF\n"

func fakeMCPLog(line string) error {
	if i := slices.Index(os.Args, "--log-file"); i >= 0 && i+1 < len(os.Args) {
		return os.WriteFile(os.Args[i+1], []byte(line), 0600)
	}
	_, err := fmt.Fprint(os.Stderr, line)
	return err
}

func fakeMCPAgent() error {
	if path := os.Getenv("ACP_PID_LOG"); path != "" {
		if err := fakeMCPTrace(path, os.Getpid()); err != nil {
			return err
		}
	}
	turnUsage := os.Getenv("CPA_TEST_MCP_TURN_USAGE") == "true"
	discovery := os.Getenv("CPA_TEST_MCP_DISCOVERY")
	decoder := json.NewDecoder(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	var mu sync.Mutex
	send := func(v any) error { mu.Lock(); defer mu.Unlock(); return encoder.Encode(v) }
	sessions := map[string]*fakeMCPSession{}
	n := 0
	for {
		var req acpMessage
		if err := decoder.Decode(&req); err != nil {
			return err
		}
		if req.Method == "" {
			var id string
			if json.Unmarshal(req.ID, &id) == nil && sessions[id] != nil {
				sessions[id].approval <- req
			}
			continue
		}
		var p struct {
			SessionID  string
			MCPServers []fakeMCPServer
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return err
		}
		sid := p.SessionID
		if req.Method == "session/new" {
			n++
			sid = fmt.Sprintf("fake-native-%d-%d", os.Getpid(), n)
		}
		failSetup := false
		if trace := os.Getenv("CPA_TEST_MCP_DISCOVERY_TRACE"); trace != "" {
			_, err := os.Stat(trace)
			failSetup = os.IsNotExist(err) || os.Getenv("CPA_TEST_MCP_ALWAYS_FAIL") == "1"
			switch req.Method {
			case "session/new", "session/resume", "session/prompt", "session/set_model":
				if err := fakeMCPTrace(trace, req.Method, sid); err != nil {
					return err
				}
			}
		}
		var result any = struct{}{}
		reject := func(msg string) error {
			return send(acpMessage{ID: req.ID, Error: &acpRPCError{Code: -32602, Message: msg}})
		}
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": 1, "agentInfo": map[string]string{"version": "1.5.31"},
				"agentCapabilities": map[string]any{
					"promptCapabilities":  map[string]bool{"audio": true, "embeddedContext": true},
					"mcpCapabilities":     map[string]bool{"http": true},
					"sessionCapabilities": map[string]any{"resume": struct{}{}, "close": struct{}{}},
					"_meta":               map[string]any{"antigravity": map[string]bool{"turnUsage": turnUsage}},
				}}
		case "session/new", "session/resume":
			if req.Method == "session/resume" && os.Getenv("CPA_TEST_MCP_GONE") == "1" {
				if err := reject("session not found"); err != nil {
					return err
				}
				continue
			}
			if sessions[sid] != nil {
				return fmt.Errorf("duplicate live ACP session")
			}
			ctx, cancel := context.WithCancel(context.Background())
			s := &fakeMCPSession{id: sid, ctx: ctx, cancel: cancel, send: send, approval: make(chan acpMessage, 1)}
			sessions[sid] = s
			if len(p.MCPServers) > 0 {
				s.server = p.MCPServers[0]
				if len(p.MCPServers) != 1 || s.server.Type != "http" || !strings.HasPrefix(s.server.URL, "http://127.0.0.1:") {
					return fmt.Errorf("invalid session MCP configuration")
				}
				if _, err := s.rpc(1, "initialize", map[string]string{"protocolVersion": "2025-11-25"}); err != nil {
					return err
				}
				list, err := s.rpc(2, "tools/list", struct{}{})
				if err != nil || !strings.Contains(string(list.Result), "private_schema_marker") {
					return fmt.Errorf("MCP catalog %s: %v", list.Result, err)
				}
			}
			session := map[string]any{"sessionId": sid}
			if !failSetup || discovery != "" {
				session["models"] = json.RawMessage(`{"availableModels":[{"modelId":"test"}]}`)
			}
			if failSetup && (discovery == "poll" || discovery == "reject") {
				if err := fakeMCPLog(fakeMCPPollError + strings.Repeat("other startup messages\n", 256)); err != nil {
					return err
				}
			}
			if discovery == "noise" {
				if err := fakeMCPLog(strings.Replace(fakeMCPPollError, "FetchAvailableModels", "ListExperiments", 1)); err != nil {
					return err
				}
			}
			result = session
		case "session/set_model":
			if discovery == "reject" {
				if err := reject("Unknown model ID: absent"); err != nil {
					return err
				}
				continue
			}
		case "session/prompt":
			s := sessions[sid]
			if s == nil {
				return fmt.Errorf("prompt for unknown session")
			}
			go func() {
				r, err := s.prompt(req.Params, turnUsage, discovery)
				if s.ctx.Err() != nil {
					r = map[string]any{"stopReason": "cancelled"}
				} else if err != nil {
					_ = reject(err.Error())
					return
				}
				_ = send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": r})
			}()
			continue
		case "session/cancel", "session/close":
			if req.Method == "session/close" && os.Getenv("CPA_TEST_MCP_CLOSE_ERROR") == "1" {
				if err := reject("session close failed"); err != nil {
					return err
				}
				continue
			}
			if s := sessions[sid]; s != nil {
				s.cancel()
			}
			if req.Method == "session/close" {
				delete(sessions, sid)
			}
		}
		if len(req.ID) > 0 {
			if err := send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}); err != nil {
				return err
			}
		}
	}
}

func (s *fakeMCPSession) update(update any) error {
	return s.send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": s.id, "update": update}})
}

func (s *fakeMCPSession) text(text string) error {
	return s.update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "text", "text": text}})
}

func (s *fakeMCPSession) prompt(params json.RawMessage, turnUsage bool, discovery string) (any, error) {
	history := os.Getenv("CPA_TEST_MCP_HISTORY")
	if replay := os.Getenv("CPA_TEST_MCP_REPLAY_HISTORY"); replay != "" && strings.Contains(string(params), "command_sessions") {
		history = replay
	}
	if history != "" || s.server.Name == "" {
		if history != "" {
			if err := fakeMCPTrace(history, string(params)); err != nil {
				return nil, err
			}
		}
		return map[string]any{"stopReason": "end_turn", "usage": map[string]int{"inputTokens": 10, "outputTokens": 2}}, s.text("fixture reply")
	}
	if discovery == "late" {
		if err := fakeMCPLog(fakeMCPPollError); err != nil {
			return nil, err
		}
	}
	if strings.Contains(string(params), "private_schema_marker") || strings.Contains(string(params), "CLIENT-SIDE TOOL CALLING") {
		return nil, fmt.Errorf("schema leaked into session/prompt")
	}
	name := "mcp_" + s.server.Name + "_lookup"
	if turnUsage {
		if os.Getenv("CPA_TEST_DROP_USAGE") != "1" {
			// A context gauge alone must not replace cumulative model totals.
			for _, update := range []string{
				`{"sessionUpdate":"usage_update","used":19,"size":1048576,"_meta":{"antigravity":{"turnUsage":{"inputTokens":10,"outputTokens":4,"cachedReadTokens":5,"cachedWriteTokens":0,"thoughtTokens":3,"totalTokens":19}}}}`,
				`{"sessionUpdate":"usage_update","used":19,"size":1048576}`,
			} {
				if err := s.update(json.RawMessage(update)); err != nil {
					return nil, err
				}
			}
		}
	} else {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		dir := filepath.Join(StateDir(home), "brain", s.id, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
		rows := fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","status":"DONE"}
{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","input_tokens":10,"cache_read_tokens":5,"output_tokens":4,"tool_calls":[{"name":%q},{"name":%q}]}
`, name, name)
		if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(rows), 0600); err != nil {
			return nil, err
		}
	}
	for i := range 2 {
		if turnUsage {
			if err := s.approve(name, i); err != nil {
				return nil, err
			}
		}
		reply, err := s.rpc(i+3, "tools/call", map[string]any{"name": "lookup", "arguments": map[string]int{"step": i}, "_meta": map[string]string{
			"antigravity.google/conversation_id": s.id, "antigravity.google/root_conversation_id": s.id}})
		if err != nil {
			return nil, err
		}
		if i == 1 {
			var data struct{ Content []struct{ Text string } }
			if json.Unmarshal(reply.Result, &data) != nil || len(data.Content) != 1 {
				return nil, fmt.Errorf("invalid MCP result")
			}
			if err := s.text(data.Content[0].Text); err != nil {
				return nil, err
			}
		}
	}
	return map[string]any{"stopReason": "end_turn", "usage": map[string]int{"inputTokens": 12, "cachedReadTokens": 15, "outputTokens": 7, "thoughtTokens": 5}}, nil
}

// The CLI invokes the same hook before and after the permission round trip.
func (s *fakeMCPSession) approve(name string, i int) error {
	hook := fmt.Sprintf(`{"conversationId":%q,"stepIdx":%d,"toolCall":{"name":%q,"id":"tool-%d"}}`, s.id, 10+i, name, i)
	run := func() error {
		cmd := exec.CommandContext(s.ctx, "agy-relay-guard", "gate")
		cmd.Stdin = strings.NewReader(hook)
		if out, err := cmd.Output(); err != nil || !strings.Contains(string(out), `"decision":"allow"`) {
			return fmt.Errorf("gate approval: %s, %v", out, err)
		}
		return nil
	}
	if err := run(); err != nil {
		return err
	}
	permission := fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"method":"session/request_permission","params":{"sessionId":%q,"toolCall":{"toolCallId":"tool-%d","name":%q},"options":[{"optionId":"once","kind":"allow_once"}]}}`, s.id, s.id, i, name)
	if err := s.send(json.RawMessage(permission)); err != nil {
		return err
	}
	select {
	case <-s.ctx.Done():
		return s.ctx.Err()
	case approval := <-s.approval:
		if !strings.Contains(string(approval.Result), `"optionId":"once"`) {
			return fmt.Errorf("native call was not approved: %s", approval.Result)
		}
	}
	return run()
}
