package plugin

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/longafterx/cpa-agy-relay/internal/agy"
)

func TestCommandSessionRouting(t *testing.T) {
	type obj = map[string]any
	id := agy.MCPCallPrefix + strings.Repeat("1", 32)
	other := agy.MCPCallPrefix + strings.Repeat("2", 32)
	output := obj{"type": "function_call_output", "call_id": id, "output": "ok"}
	second := obj{"type": "function_call_output", "call_id": other, "output": "ok"}
	status := "<command_sessions>none</command_sessions>"
	msg := obj{"type": "message", "role": "developer", "content": []obj{{"type": "input_text", "text": status}}}
	for _, tc := range []struct {
		name  string
		input []obj
		want  string
	}{
		{"baseline", []obj{output}, id},
		{"status", []obj{output, msg}, id},
		{"batch", []obj{output, second, msg, msg}, other + "," + id},
		{"user", []obj{output, {"type": "message", "role": "user", "content": status}}, ""},
		{"unrelated", []obj{output, {"type": "message", "role": "developer", "content": "different request"}}, ""},
		{"incomplete", []obj{output, {"type": "message", "role": "developer", "content": "<command_sessions>none"}}, ""},
		{"extra-text", []obj{output, {"type": "message", "role": "developer", "content": status + " also do another thing"}}, ""},
		{"extra-item", []obj{output, {"type": "message", "role": "developer", "content": []obj{{"type": "input_text", "text": status}, {"type": "input_text", "text": "extra"}}}}, ""},
		{"historical", []obj{output, msg, {"type": "message", "role": "user", "content": "new task"}}, ""},
	} {
		b, err := json.Marshal(obj{"input": tc.input})
		if err != nil {
			t.Fatal(err)
		}
		if got := nativeResultID(b); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
