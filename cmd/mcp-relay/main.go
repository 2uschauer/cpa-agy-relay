// The embedded helper is invoked only by the private PreToolUse hook. It
// forwards no arguments, file paths, workspace data, or user messages.
package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/longafterx/cpa-agy-relay/internal/mcpgate"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "gate" {
		gate(os.Stdin, os.Stdout)
		return
	}
	decision(os.Stdout, false)
}

func decision(out io.Writer, allowed bool) {
	result := map[string]string{"decision": "deny", "reason": "Only registered client tools may run. Do not retry this action."}
	if allowed {
		result = map[string]string{"decision": "allow"}
	}
	_ = json.NewEncoder(out).Encode(result)
}

func gate(in io.Reader, out io.Writer) {
	const maxHookBytes = 16 << 20
	raw, err := io.ReadAll(io.LimitReader(in, maxHookBytes+1))
	var hook mcpgate.Hook
	allowed := err == nil && len(raw) <= maxHookBytes && json.Unmarshal(raw, &hook) == nil && hook.Valid() && authorize(hook)
	decision(out, allowed)
}

func authorize(hook mcpgate.Hook) bool {
	addr := os.Getenv("CPA_AGY_RELAY_MCP_ADDR")
	token := os.Getenv("CPA_AGY_RELAY_MCP_TOKEN")
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" || token == "" {
		return false
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return false
	}
	raw, err := json.Marshal(hook)
	if err != nil {
		return false
	}
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/gate", bytes.NewReader(raw))
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusNoContent
}
