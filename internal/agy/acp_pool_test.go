package agy

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMCPResidentAcrossSessions(t *testing.T) {
	cfg, _ := setupMCPAndPromptAgents(t)
	cfg.AccountHome = t.TempDir()
	t.Setenv("CPA_TEST_MCP_TURN_USAGE", "true")
	opts := agyOptions{HasTools: true}
	req := fallbackRequest(t, []json.RawMessage{fallbackTool("lookup", "private_schema_marker")}, "auto")
	type attempt struct {
		result agyResult
		err    error
	}
	ready := make(chan attempt, 3)
	for range 3 {
		go func() {
			r, err := executeNonStreamACP(req, cfg, opts)
			ready <- attempt{r, err}
		}()
	}
	var pending []agyResult
	ids := map[string]bool{}
	for range 3 {
		a := <-ready
		if a.err != nil || len(a.result.toolCalls) != 1 {
			t.Errorf("opening session: %v", a.err)
			continue
		}
		if ids[a.result.ConversationID] {
			t.Error("duplicate session ID")
		}
		ids[a.result.ConversationID] = true
		pending = append(pending, a.result)
	}
	c := livePooledACP(cfg)
	if c == nil {
		t.Fatal("native turns did not share the account resident")
	}
	if slices.Contains(c.cmd.Args, "--ide-mcp-port") {
		t.Fatal("process-scoped IDE tools")
	}
	if t.Failed() {
		return
	}
	// Finish two sessions out of order while the first is parked.
	for _, i := range []int{2, 1, 0} {
		r := pending[i]
		for j := range 2 {
			if len(r.toolCalls) != 1 {
				t.Fatalf("step %d has %d tools", j, len(r.toolCalls))
			}
			input := req
			input.Payload = []byte(fmt.Sprintf(`{"input":[{"type":"function_call_output","call_id":%q,"output":"session-%d"}]}`, r.toolCalls[0].ID, i))
			var err error
			r, err = executeNonStreamACP(input, cfg, opts)
			if err != nil || r.ConversationID != pending[i].ConversationID {
				t.Fatalf("session %d: %q %v", i, r.ConversationID, err)
			}
		}
		if r.Response != fmt.Sprintf("session-%d", i) || c != livePooledACP(cfg) {
			t.Fatalf("wrong result or PID %q", r.Response)
		}
	}
	again, err := executeNonStreamACP(req, cfg, opts)
	if err != nil || livePooledACP(cfg) != c || len(again.toolCalls) != 1 {
		t.Fatalf("next turn: %v", err)
	}
	w, err := mcpTurns.claim(again.toolCalls[0].ID, mcpScope(req, cfg, opts))
	if err != nil {
		t.Fatal(err)
	}
	w.turn.cancel()
	select {
	case <-w.turn.done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation stalled")
	}
	if livePooledACP(cfg) != c {
		t.Fatal("cancellation killed shared resident")
	}
}

func mustAcquireACP(t *testing.T, cfg Config) *acpClient {
	t.Helper()
	c, err := acquireACP(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func awaitACPExit(t *testing.T, c *acpClient) {
	t.Helper()
	select {
	case <-c.exited:
	case <-time.After(4 * time.Second):
		t.Fatal("resident did not exit")
	}
	if _, err := os.Stat(c.guardDir); !os.IsNotExist(err) {
		t.Fatalf("private directory was not removed: %v", err)
	}
}

func expectACPBusy(t *testing.T, err error) {
	t.Helper()
	e := AsError(err)
	if e.Code != CodeRequestScoped || e.HTTPStatus != 503 || e.Retryable || !strings.Contains(e.Message, "acp_busy") {
		t.Fatalf("unexpected admission error: %+v", e)
	}
}

func TestACPProcessSettings(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.ACPMaxProcesses != 1 || cfg.ACPRecycleAfterSessions != 64 || cfg.ACPIdleTimeout != "5m" || cfg.ACPProcessWaitTimeout != "5s" {
		t.Fatal("unsafe process defaults")
	}
	cfg, err := ParseConfig([]byte("acp_max_processes: 2\nacp_recycle_after_sessions: 20\nacp-idle-timeout: 75s\nacp_process_wait_timeout: 750ms"))
	if err != nil || cfg.ACPMaxProcesses != 2 || cfg.ACPRecycleAfterSessions != 20 || cfg.ACPIdleTimeout != "75s" || cfg.ACPProcessWaitTimeout != "750ms" {
		t.Fatalf("process settings: %+v, %v", cfg, err)
	}
	for _, bad := range []string{"acp_recycle_after_sessions: -1", "acp_recycle_after_sessions: 1.2", "acp_max_processes: 0", "acp_max_processes: -1", "acp_max_processes: 0.5", "acp_idle_timeout: 0s", "acp_idle_timeout: nonsense", "acp_process_wait_timeout: -1s", "acp_process_wait_timeout: 1"} {
		if _, err := ParseConfig([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestProxySwitchReplacesResidentOnlyWhenRouteChanges(t *testing.T) {
	cfg, pids, _, _ := setupFakeACP(t)
	cfg.LimitsTracking = false
	cfg.ACPToolTransport = "prompt"
	t.Setenv("HTTPS_PROXY", "http://ambient:8888")
	script := strings.Replace(fakeACPAgy, `echo "$$"`, `echo "$HTTPS_PROXY"`, 1)
	if err := os.WriteFile(cfg.BinaryPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	req := Request{Model: ProviderID + "/default", Payload: []byte(`{"input":"hello"}`)}
	execute := func(wantBlocked bool) {
		t.Helper()
		_, err := Execute(req)
		if wantBlocked {
			if err == nil || AsError(err).Code != CodeRequestScoped || AsError(err).HTTPStatus != 503 {
				t.Fatalf("expected a request-scoped proxy error, got %v", err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
	}
	SetConfig(cfg)
	execute(false)
	stale := CurrentConfig()
	cfg.UseCPAProxy = true
	SetConfig(cfg)
	execute(true)
	RememberCPAProxy("socks5://a.example:7890")
	execute(false)
	if c, err := acquireACP(context.Background(), stale); err == nil {
		releaseACP(c)
		t.Fatal("request prepared before switching reused a different route")
	}
	SetConfig(cfg)
	RememberCPAProxy("socks5://a.example:7890")
	execute(false)
	RememberCPAProxy("http://b.example:3128")
	execute(false)
	RememberCPAProxy("")
	execute(true)
	cfg.UseCPAProxy = false
	SetConfig(cfg)
	execute(false)
	log, err := os.ReadFile(pids)
	if err != nil || string(log) != "http://ambient:8888\nsocks5://a.example:7890\nhttp://b.example:3128\nhttp://ambient:8888\n" {
		t.Fatalf("unexpected agy starts: %q, %v", log, err)
	}
}

func TestACPAccountSwitchAndIdleExpiry(t *testing.T) {
	a, pids, _, _ := setupFakeACP(t)
	a.AccountHome = t.TempDir()
	a.ACPIdleTimeout = "90ms"
	a.ACPProcessWaitTimeout = "45ms"
	SetConfig(a)
	b := a
	b.AccountHome = t.TempDir()
	c := mustAcquireACP(t, a)
	alias := a
	alias.AccountHome = filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(a.AccountHome, alias.AccountHome); err != nil {
		t.Fatal(err)
	}
	other := mustAcquireACP(t, alias)
	if other != c {
		t.Fatal("HOME aliases started two residents")
	}
	releaseACP(other)
	_, release, err := claimConv("", a.AccountHome, "one")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, done, err := claimConv("", alias.AccountHome, "one"); mcpErrorStatus(err) != 409 {
		if done != nil {
			done()
		}
		t.Error("account alias could claim a busy session")
	}
	waited := time.Now()
	_, err = acquireACP(context.Background(), b)
	expectACPBusy(t, err)
	if time.Since(waited) < 40*time.Millisecond {
		t.Fatal("capacity wait skipped")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := acquireACP(ctx, b); err == nil {
		t.Fatal("cancelled waiter admitted")
	}
	// A busy resident must outlast its idle deadline.
	time.Sleep(100 * time.Millisecond)
	if !c.alive() {
		t.Fatal("idle expiry interrupted work")
	}
	b.ACPProcessWaitTimeout = "3s"
	ready := make(chan *acpClient, 1)
	go func() {
		fresh, err := acquireACP(context.Background(), b)
		if err != nil {
			t.Errorf("waiter failed: %v", err)
		}
		ready <- fresh
	}()
	releaseACP(c)
	next := <-ready
	if next == nil || next == c || c.alive() || next.home != b.AccountHome {
		t.Fatal("invalid account switch")
	}
	select {
	case <-c.exited:
	default:
		t.Fatal("new resident started before the old one was reaped")
	}
	releaseACP(next)
	awaitACPExit(t, next)
	raw, err := os.ReadFile(pids)
	if err != nil || len(strings.Fields(string(raw))) != 2 {
		t.Fatalf("unexpected launches %q, %v", raw, err)
	}
}

func TestACPResizeDrainsExcessAndUpdatesIdleTimer(t *testing.T) {
	cfg, _, _, _ := setupFakeACP(t)
	cfg.ACPMaxProcesses = 2
	cfg.ACPProcessWaitTimeout = "60ms"
	SetConfig(cfg)
	a, b, third := cfg, cfg, cfg
	a.AccountHome, b.AccountHome, third.AccountHome = t.TempDir(), t.TempDir(), t.TempDir()
	first, second := mustAcquireACP(t, a), mustAcquireACP(t, b)
	cfg.ACPMaxProcesses = 1
	SetConfig(cfg)
	if !first.alive() || !second.alive() {
		t.Fatal("resize interrupted active sessions")
	}
	// Repeated traffic must not keep both busy homes above the reduced
	// limit forever. Existing chains can still transfer their leases.
	for _, home := range []Config{a, b} {
		if fresh, err := acquireACP(context.Background(), home); fresh != nil {
			releaseACP(fresh)
			t.Fatal("shrink admitted another session before the excess drained")
		} else {
			expectACPBusy(t, err)
		}
	}
	if !borrowACP(second) {
		t.Fatal("resize blocked an existing chain")
	}
	releaseACP(second)
	releaseACP(first)
	awaitACPExit(t, first)
	// A request holding a pre-reload config must still honor the new cap.
	stale, err := acquireACP(context.Background(), third)
	if stale != nil {
		releaseACP(stale)
	}
	expectACPBusy(t, err)
	if livePooledACP(b) != second {
		t.Fatal("wrong resident evicted")
	}
	releaseACP(second)
	cfg.ACPIdleTimeout = "10ms"
	SetConfig(cfg)
	awaitACPExit(t, second)
}

func TestACPColdStartCancellationIsLocal(t *testing.T) {
	cfg, pids, _, _ := setupFakeACP(t)
	signal := filepath.Join(cfg.Workdir, "start")
	t.Setenv("TEST_ACP_START", signal)
	script := strings.Replace(fakeACPAgy, "    initialize)", "    initialize)\n      while [ ! -f \"$TEST_ACP_START\" ]; do sleep 0.01; done", 1)
	if err := os.WriteFile(cfg.BinaryPath, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errs := make(chan error, 2)
	run := func(ctx context.Context) {
		c, err := acquireACP(ctx, cfg)
		if c != nil {
			releaseACP(c)
		}
		errs <- err
	}
	go run(ctx)
	limit := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(pids); err == nil {
			break
		}
		if time.Now().After(limit) {
			t.Fatal("no child started")
		}
		time.Sleep(time.Millisecond)
	}
	go run(context.Background())
	key := acpPoolKey(cfg, SessionHome(cfg.AccountHome))
	for time.Now().Before(limit) {
		acpPool.Lock()
		e := acpPool.entries[key]
		joined := e != nil && e.uses == 2
		acpPool.Unlock()
		if joined {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-errs; err == nil {
		t.Fatal("first caller did not cancel")
	}
	if err := os.WriteFile(signal, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := <-errs; err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(pids)
	if len(strings.Fields(string(raw))) != 1 {
		t.Fatalf("startup was duplicated %q", raw)
	}
}

func TestMCPResidentDeathReleasesAllTurns(t *testing.T) {
	cfg, _ := setupMCPAndPromptAgents(t)
	cfg.AccountHome = t.TempDir()
	req := fallbackRequest(t, []json.RawMessage{fallbackTool("lookup", "private_schema_marker")}, "auto")
	opts := agyOptions{HasTools: true}
	var waiting []*mcpWaiter
	for range 3 {
		r, err := executeNonStreamACP(req, cfg, opts)
		if err != nil || len(r.toolCalls) != 1 {
			t.Fatalf("opening session: %v", err)
		}
		w, err := mcpTurns.peek(r.toolCalls[0].ID, mcpScope(req, cfg, opts))
		if err != nil {
			t.Fatal(err)
		}
		waiting = append(waiting, w)
	}
	c := livePooledACP(cfg)
	if c == nil {
		t.Fatal("missing resident")
	}
	if err := c.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	awaitACPExit(t, c)
	for _, w := range waiting {
		select {
		case <-w.turn.done:
		case <-time.After(3 * time.Second):
			t.Fatal("parked session survived dead resident")
		}
		if _, ok := MCPCallOwner(w.call.calls[0].ID); ok {
			t.Fatal("stale call still owned")
		}
	}
	if len(MCPBusyHomes(1)) != 0 {
		t.Fatal("leaked MCP capacity")
	}
	localMCP.Lock()
	count := len(c.hub.routes) + len(c.hub.guards)
	localMCP.Unlock()
	if count != 0 {
		t.Fatalf("%d leaked HTTP registrations", count)
	}
	fresh := mustAcquireACP(t, cfg)
	defer releaseACP(fresh)
	if fresh == c {
		t.Fatal("dead resident was reused")
	}
}

func TestACPBusyDoesNotLaunchModelsFallback(t *testing.T) {
	cfg, _, _, _ := setupFakeACP(t)
	cfg.ACPProcessWaitTimeout = "20ms"
	c := mustAcquireACP(t, cfg)
	defer releaseACP(c)
	cfg.AccountHome = t.TempDir()
	useTempModelCache(t)
	if _, _, err := discoverCatalog(cfg, waitForACPSlot); err != errACPBusy {
		t.Fatal("busy discovery started another agy models process")
	}
}

func TestMCPUnsupportedAgentFailsBeforePrompt(t *testing.T) {
	cfg, pids, _, prompts := setupFakeACP(t)
	r := fallbackRequest(t, []json.RawMessage{fallbackTool("lookup", "private_schema_marker")}, "auto")
	_, err := executeNonStreamACP(r, cfg, agyOptions{HasTools: true})
	e := AsError(err)
	if e.HTTPStatus != 503 || e.Code != CodeRequestScoped || e.Retryable || !strings.Contains(e.Message, "HTTP MCP") {
		t.Fatalf("unsupported CLI: %+v", e)
	}
	if _, err := os.Stat(prompts); !os.IsNotExist(err) {
		t.Fatal("unsupported agent received a prompt")
	}
	raw, _ := os.ReadFile(pids)
	if len(strings.Fields(string(raw))) != 1 {
		t.Fatal("unexpected process retry")
	}
}

func TestMCPBusyResidentPreservesHistory(t *testing.T) {
	cfg, _ := setupMCPAndPromptAgents(t)
	cfg.AccountHome = t.TempDir()
	cfg.ACPProcessWaitTimeout = "25ms"
	req := fallbackRequest(t, []json.RawMessage{fallbackTool("lookup", "private_schema_marker")}, "auto")
	opts := agyOptions{HasTools: true}
	plan, err := planACP(req, opts, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer plan.release()
	cp := reserveMCPCheckpoint(cfg.AccountHome, "saved", &mcpPages{})
	plan.retainNative(req, agyResult{Response: "done", checkpoint: cp})
	plan.chatReq.Messages = append(plan.chatReq.Messages, chatMessage{Role: "assistant", Content: mustRawText(t, "done")}, chatMessage{Role: "user", Content: mustRawText(t, "next")})
	other := cfg
	other.AccountHome = t.TempDir()
	busy := mustAcquireACP(t, other)
	defer releaseACP(busy)
	_, err = plan.executeNativeMCP(context.Background(), req, nil, func() { t.Error("stream committed before process admission") })
	expectACPBusy(t, err)
	if got, release := plan.takeNative(req); got == nil {
		t.Fatal("process admission consumed history")
	} else {
		release()
	}
}

func TestMCPCloseFailureDrainsResidentAfterSibling(t *testing.T) {
	cfg, _ := setupMCPAndPromptAgents(t)
	t.Setenv("CPA_TEST_MCP_CLOSE_ERROR", "1")
	req := fallbackRequest(t, []json.RawMessage{fallbackTool("lookup", "private_schema_marker")}, "auto")
	opts := agyOptions{HasTools: true}
	first, err := executeNonStreamACP(req, cfg, opts)
	if err != nil {
		t.Fatal(err)
	}
	second, err := executeNonStreamACP(req, cfg, opts)
	if err != nil {
		t.Fatal(err)
	}
	c := livePooledACP(cfg)
	w, err := mcpTurns.claim(first.toolCalls[0].ID, mcpScope(req, cfg, opts))
	if err != nil {
		t.Fatal(err)
	}
	w.turn.cancel()
	select {
	case <-w.turn.done:
	case <-time.After(3 * time.Second):
		t.Fatal("cancel stalled")
	}
	if !c.alive() {
		t.Fatal("a sibling was killed")
	}
	if livePooledACP(cfg) != nil {
		t.Error("failed session/close left the resident reusable")
	}
	for range 2 {
		req.Payload = []byte(fmt.Sprintf(`{"input":[{"type":"function_call_output","call_id":%q,"output":"alive"}]}`, second.toolCalls[0].ID))
		second, err = executeNonStreamACP(req, cfg, opts)
		if err != nil {
			t.Fatal(err)
		}
	}
	if second.Response != "alive" {
		t.Fatal("lost sibling result")
	}
	awaitACPExit(t, c)
}

func TestMCPModelPollIsStartupOnly(t *testing.T) {
	cfg, _ := setupMCPAndPromptAgents(t)
	cfg.AccountHome = t.TempDir()
	t.Setenv("CPA_TEST_MCP_DISCOVERY", "late")
	req := fallbackRequest(t, []json.RawMessage{fallbackTool("lookup", "private_schema_marker")}, "auto")
	opts := agyOptions{HasTools: true}
	first, err := executeNonStreamACP(req, cfg, opts)
	if err != nil || len(first.toolCalls) != 1 {
		t.Fatalf("first: %v", err)
	}
	c := livePooledACP(cfg)
	cfg.ACPProcessWaitTimeout = "50ms"
	second, err := executeNonStreamACP(req, cfg, opts)
	if err != nil || len(second.toolCalls) != 1 || livePooledACP(cfg) != c {
		t.Fatalf("late poll failure poisoned another session: %v", err)
	}
}

// Real AGY 1.5.31 can retain directory watchers past session/close. A
// process at its recycling threshold must drain without stranding a tool.
func TestACPRecycleDrainsPendingCalls(t *testing.T) {
	cfg, _ := setupMCPAndPromptAgents(t)
	cfg.AccountHome = t.TempDir()
	cfg.ACPProcessWaitTimeout = "45ms"
	cfg.ACPRecycleAfterSessions = 2
	SetConfig(cfg)
	req := fallbackRequest(t, []json.RawMessage{fallbackTool("lookup", "private_schema_marker")}, "auto")
	opts := agyOptions{HasTools: true}
	var results []agyResult
	for range 2 {
		result, err := executeNonStreamACP(req, cfg, opts)
		if err != nil || len(result.toolCalls) != 1 {
			t.Fatalf("opening session: %v", err)
		}
		results = append(results, result)
	}
	c := livePooledACP(cfg)
	if c == nil {
		t.Fatal("threshold evicted active sessions")
	}
	if fresh, err := acquireACP(context.Background(), cfg); fresh != nil {
		releaseACP(fresh)
		t.Fatal("admitted more sessions on a draining resident")
	} else {
		expectACPBusy(t, err)
	}
	for i, result := range results {
		for range 2 {
			next := req
			next.Payload = []byte(fmt.Sprintf(`{"input":[{"type":"function_call_output","call_id":%q,"output":"done"}]}`, result.toolCalls[0].ID))
			var err error
			result, err = executeNonStreamACP(next, cfg, opts)
			if err != nil {
				t.Fatal(err)
			}
		}
		if result.Response != "done" || i == 0 && !c.alive() {
			t.Fatal("active session interrupted by recycling")
		}
	}
	awaitACPExit(t, c)
	fresh := mustAcquireACP(t, cfg)
	defer releaseACP(fresh)
	if fresh == c {
		t.Fatal("recycled resident reused")
	}
}

func TestACPRecycleHotChange(t *testing.T) {
	cfg, _, _, _ := setupFakeACP(t)
	cfg.ACPRecycleAfterSessions = 0
	SetConfig(cfg)
	c := mustAcquireACP(t, cfg)
	for range 3 {
		info, err := c.newSession(context.Background(), cfg.Workdir)
		if err != nil {
			t.Fatal(err)
		}
		c.closeSession(info.SessionID)
	}
	releaseACP(c)
	if livePooledACP(cfg) != c {
		t.Fatal("disabled threshold recycled resident")
	}
	cfg.ACPRecycleAfterSessions = 2
	SetConfig(cfg)
	awaitACPExit(t, c)
}

// The library's final callback must also cover a child blocked in initialize,
// even though it has not published its acpClient to waiting callers yet.
func TestACPShutdownReapsColdStart(t *testing.T) {
	cfg, pids, _, _ := setupFakeACP(t)
	script := strings.Replace(fakeACPAgy, "    initialize)", "    initialize)\n      exec sleep 30", 1)
	if err := os.WriteFile(cfg.BinaryPath, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	for range 2 {
		go func() {
			c, err := acquireACP(context.Background(), cfg)
			if c != nil {
				releaseACP(c)
			}
			done <- err
		}()
	}
	key := acpPoolKey(cfg, SessionHome(cfg.AccountHome))
	deadline := time.Now().Add(3 * time.Second)
	for {
		acpPool.Lock()
		e := acpPool.entries[key]
		joined := e != nil && e.uses == 2
		acpPool.Unlock()
		if data, err := os.ReadFile(pids); joined && err == nil && len(data) != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("waiting for both callers to join one cold start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	Retire()
	acpPool.Lock()
	outstanding := len(acpPool.entries)
	acpPool.Unlock()
	if outstanding != 0 {
		t.Fatal("shutdown returned before the starting process was reaped")
	}
	for range 2 {
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("retired startup succeeded")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("shutdown left a startup waiter behind")
		}
	}
	localMCP.Lock()
	attached := localMCP.hub != nil
	localMCP.Unlock()
	if attached {
		t.Fatal("shutdown left its loopback server registered")
	}
}

// CPA can register fresh accounts concurrently. A cold model.for_auth
// must queue behind discovery on another HOME, even at the default cap.
func TestACPColdAccountCatalogWaitsForSlot(t *testing.T) {
	cfg, pids, _, _ := setupFakeACP(t)
	useTempModelCache(t)
	previousDir := AuthDir()
	SetAuthDir("")
	t.Cleanup(func() { SetAuthDir(previousDir) })
	held := mustAcquireACP(t, cfg)
	other := t.TempDir()
	done := make(chan error, 1)
	go func() {
		models, err := ModelsForAccount(map[string]any{"home": other})
		if err == nil && !slices.Contains(modelIDs(models), "agy-relay/gemini-4-hydrogen") {
			err = fmt.Errorf("missing ACP catalog on second HOME: %v", modelIDs(models))
		}
		done <- err
	}()
	select {
	case err := <-done:
		releaseACP(held)
		t.Fatalf("cold registration returned while the slot was held: %v", err)
	case <-time.After(60 * time.Millisecond):
	}
	releaseACP(held)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("second HOME did not register after release")
	}
	awaitACPExit(t, held)
	raw, err := os.ReadFile(pids)
	if err != nil || len(strings.Fields(string(raw))) != 2 {
		t.Fatalf("expected a single sequential switch: %q, %v", raw, err)
	}
}

func TestACPBusyLookupDoesNotPoisonRegistration(t *testing.T) {
	cfg, _, _, _ := setupFakeACP(t)
	useTempModelCache(t)
	previousDir := AuthDir()
	SetAuthDir("")
	t.Cleanup(func() { SetAuthDir(previousDir) })
	cfg.ACPProcessWaitTimeout = "1s"
	SetConfig(cfg)
	held := mustAcquireACP(t, cfg)
	cfg.AccountHome = t.TempDir()
	// A request will wait at execution. Its advisory model lookup should
	// neither spend a second wait budget nor start the upstream backoff.
	start := time.Now()
	got := resolveNativeModel("agy-relay/gemini-4-hydrogen", cfg)
	elapsed := time.Since(start)
	releaseACP(held)
	if got != "gemini-4-hydrogen" || elapsed > 500*time.Millisecond {
		t.Fatalf("busy lookup = %q in %s", got, elapsed)
	}
	models, err := ModelsForAccount(map[string]any{"home": cfg.AccountHome})
	if err != nil || !slices.Contains(modelIDs(models), "agy-relay/gemini-4-hydrogen") {
		t.Fatalf("capacity miss blocked next registration: %v, %v", modelIDs(models), err)
	}
}

func TestACPCatalogBusyWaitAndDiskCache(t *testing.T) {
	cfg, pids, _, _ := setupFakeACP(t)
	useTempModelCache(t)
	held := mustAcquireACP(t, cfg)
	defer releaseACP(held)
	cfg.AccountHome = t.TempDir()
	cfg.ACPProcessWaitTimeout = "3s"

	short, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if c, err := acquireResident(short, cfg, waitForACPSlot); c != nil || err != errACPBusy {
		t.Fatalf("shorter caller deadline should report a busy slot: %v", err)
	}

	writeModelCatalogCache(cfg, []Model{{ID: "agy-relay/cached"}}, map[string]string{"cached": "alias"})
	start := time.Now()
	models, names, err := loadCatalog(cfg, waitForACPSlot)
	if err != nil || !slices.Contains(modelIDs(models), "agy-relay/cached") || names["cached"] != "alias" {
		t.Fatalf("unexpected fallback: %v %v %v", modelIDs(models), names, err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("cached account waited for the busy slot")
	}
	raw, err := os.ReadFile(pids)
	if err != nil || len(strings.Fields(string(raw))) != 1 {
		t.Fatalf("unexpected launch: %q, %v", raw, err)
	}
}
