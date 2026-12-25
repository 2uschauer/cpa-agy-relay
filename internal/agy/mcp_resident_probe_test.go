//go:build mcp_embed && mcp_probe && !windows

package agy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The wrapper strips real credentials and uses a mock model in a private HOME.
func setupMCPProbe(t *testing.T) Config {
	t.Helper()
	bin := os.Getenv("AGY_MCP_PROBE_BIN")
	if !filepath.IsAbs(bin) || !isExecutableFile(bin) {
		t.Fatal("set AGY_MCP_PROBE_BIN to the absolute path of a local agy executable")
	}
	cfg := DefaultConfig()
	cfg.AccountHome = t.TempDir()
	cfg.BinaryPath = filepath.Join(cfg.AccountHome, "agy")
	cfg.RequestTimeout = "40s"
	wrapper, err := os.ReadFile("testdata/mcp_probe.py")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.BinaryPath, wrapper, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeAllACP)
	return cfg
}

func residentProbeRequest(tag string) Request {
	input := responseObject{"input": "RESIDENT_" + tag}
	if tag != "P" {
		input["tools"] = []responseObject{{"type": "function", "name": tag + "_lookup", "parameters": responseObject{"type": "object", "properties": responseObject{}}}}
	}
	body, _ := json.Marshal(input)
	return Request{Model: "agy-relay/default", AuthID: "probe", Payload: body, received: time.Now()}
}

// Hold three native prompts at their tool boundaries. Verify that one can
// cancel while the other two progress, ordinary text sees no client tools,
// and another question does not need a new CLI process.
func TestMCPResidentDelivery(t *testing.T) {
	cfg := setupMCPProbe(t)
	opts := agyOptions{HasTools: true}
	type attempt struct {
		tag    string
		result agyResult
		err    error
	}
	send := func(tag string) attempt {
		r, err := executeNonStreamACP(residentProbeRequest(tag), cfg, opts)
		return attempt{tag, r, err}
	}
	ch := make(chan attempt, 3)
	for _, tag := range []string{"A", "B", "C"} {
		go func() { ch <- send(tag) }()
	}
	pending := map[string]agyResult{}
	ids := map[string]bool{}
	check := func(a attempt) {
		t.Helper()
		r := a.result
		if a.err != nil || len(r.toolCalls) != 1 || r.toolCalls[0].Function.Name != a.tag+"_lookup" || r.ConversationID == "" || ids[r.ConversationID] {
			t.Fatalf("%s: unexpected tool, session or reply %q, %v", a.tag, r.Response, a.err)
		}
		ids[r.ConversationID] = true
		pending[a.tag] = r
	}
	for range 3 {
		check(<-ch)
	}
	c := livePooledACP(cfg)
	if c == nil {
		t.Fatal("missing resident")
	}
	if _, _, err := discoverModelsACP(cfg, waitForACPSlot); err != nil {
		t.Fatal(err)
	}
	plain, err := executeNonStreamACP(residentProbeRequest("P"), cfg, agyOptions{})
	if err != nil || plain.Response != "plain answer" || ids[plain.ConversationID] {
		t.Fatalf("plain prompt: %q, %v", plain.Response, err)
	}
	w, err := mcpTurns.claim(pending["A"].toolCalls[0].ID, mcpScope(residentProbeRequest("A"), cfg, opts))
	if err != nil {
		t.Fatal(err)
	}
	w.turn.cancel()
	select {
	case <-w.turn.done:
	case <-time.After(10 * time.Second):
		t.Fatal("session cancellation stalled")
	}
	finish := func(tag string) {
		t.Helper()
		r := pending[tag]
		req := residentProbeRequest(tag)
		req.Payload = []byte(fmt.Sprintf(`{"input":[{"type":"function_call_output","call_id":%q,"output":%q}]}`, r.toolCalls[0].ID, "RESULT_"+tag))
		last, err := executeNonStreamACP(req, cfg, opts)
		if err != nil || last.Response != "answer "+tag || last.ConversationID != r.ConversationID || len(last.toolCalls) != 0 {
			t.Fatalf("%s: wrong completion %q, %v", tag, last.Response, err)
		}
	}
	finish("C")
	finish("B")
	for range 8 {
		check(send("D"))
		finish("D")
	}
	pids, err := os.ReadFile(filepath.Join(cfg.AccountHome, "pids"))
	if err != nil || len(strings.Fields(string(pids))) != 1 || livePooledACP(cfg) != c {
		t.Fatalf("expected one real agy PID: %q, %v", pids, err)
	}
	localMCP.Lock()
	routes := len(c.hub.routes)
	localMCP.Unlock()
	if routes != 0 {
		t.Fatalf("%d MCP routes still registered", routes)
	}
	t.Logf("one real agy PID %s, three parked prompts, isolated text and discovery, cancelled A, completed C/B and eight more questions, zero active MCP routes", strings.TrimSpace(string(pids)))
}

// Keep the wrapper path identical so only HOME can distinguish the accounts.
// The two mock logins never touch a real credential or provider endpoint.
func TestMCPAccountDelivery(t *testing.T) {
	a := setupMCPProbe(t)
	a.ACPIdleTimeout = "120ms"
	a.ACPProcessWaitTimeout = "250ms"
	prev := CurrentConfig()
	SetConfig(a)
	t.Cleanup(func() { SetConfig(prev) })
	b := a
	b.AccountHome = t.TempDir()
	if err := os.Link(a.BinaryPath, filepath.Join(b.AccountHome, "agy")); err != nil {
		t.Fatal(err)
	}
	rA, rB := residentProbeRequest("A"), residentProbeRequest("B")
	rA.AuthID, rB.AuthID = "a", "b"
	opts := agyOptions{HasTools: true}
	first, err := executeNonStreamACP(rA, a, opts)
	if err != nil || len(first.toolCalls) != 1 {
		t.Fatalf("A did not park: %v", err)
	}
	original := livePooledACP(a)
	if original == nil {
		t.Fatal("A has no resident")
	}
	_, err = executeNonStreamACP(rB, b, opts)
	expectACPBusy(t, err)
	if _, err := os.Stat(filepath.Join(b.AccountHome, "pids")); !os.IsNotExist(err) || livePooledACP(a) != original {
		t.Fatal("B started or evicted A during a pending client call")
	}
	finish := func(req Request, cfg Config, r agyResult, tag string) {
		t.Helper()
		req.Payload = []byte(fmt.Sprintf(`{"input":[{"type":"function_call_output","call_id":%q,"output":%q}]}`, r.toolCalls[0].ID, "RESULT_"+tag))
		last, err := executeNonStreamACP(req, cfg, opts)
		if err != nil || last.ConversationID != r.ConversationID || last.Response != "answer "+tag {
			t.Fatalf("wrong %s result %q: %v", tag, last.Response, err)
		}
	}
	finish(rA, a, first, "A")
	b.ACPProcessWaitTimeout = "4s"
	next, err := executeNonStreamACP(rB, b, opts)
	if err != nil || len(next.toolCalls) != 1 {
		t.Fatalf("B did not start after A finished: %v", err)
	}
	current := livePooledACP(b)
	if current == nil || current == original || original.alive() {
		t.Fatal("unexpected account switch")
	}
	awaitACPExit(t, original)
	finish(rB, b, next, "B")
	awaitACPExit(t, current)
	pid := func(cfg Config) string {
		raw, err := os.ReadFile(filepath.Join(cfg.AccountHome, "pids"))
		if err != nil || len(strings.Fields(string(raw))) != 1 {
			t.Fatalf("expected one launch: %q %v", raw, err)
		}
		return strings.TrimSpace(string(raw))
	}
	one, two := pid(a), pid(b)
	if one == two {
		t.Fatal("account identity crossed process boundary")
	}
	t.Logf("A PID %s held across the idle interval, B busy with no launch, A reaped, B PID %s served and retired on idle", one, two)
}
