package agy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/longafterx/cpa-agy-relay/internal/mcpgate"
	"github.com/longafterx/cpa-agy-relay/internal/toolcall"
)

var relayBinary []byte

const MCPCallPrefix = "call_agyrelay_"

func mcpSecret(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

type mcpInvocation struct {
	calls   []toolcall.Call
	wrapped bool
	answer  chan []map[string]any
	step    int
	written atomic.Pointer[time.Time]
}

// One logical turn, never pooled. Only the CLI, guard and HTTP listener outlive it.
type mcpBridge struct {
	ctx         context.Context
	abort       context.CancelFunc
	catalog     mcpCatalog
	client      *acpClient
	name, token string
	sid         string // published before active becomes true
	listed      chan struct{}
	listOnce    sync.Once
	active      atomic.Bool
	calls       chan *mcpInvocation
	mu          sync.Mutex
	pending     map[string]context.CancelFunc
	gate        mcpgate.Hook
	approved    mcpgate.Tool
	denied      atomic.Int64
	pages       mcpPages
}

func newMCPBridge(ctx context.Context, abort context.CancelFunc, client *acpClient, catalog mcpCatalog, pages *mcpPages) *mcpBridge {
	b := &mcpBridge{ctx: ctx, abort: abort, client: client, catalog: catalog, token: mcpSecret(32),
		listed: make(chan struct{}), calls: make(chan *mcpInvocation), pending: map[string]context.CancelFunc{}}
	if pages != nil {
		b.pages.entries, b.pages.bytes, b.pages.sources = pages.entries, pages.bytes, pages.sources
		pages.entries, pages.bytes, pages.sources = nil, 0, nil
	}
	client.hub.register(b)
	return b
}

// The guard and permission handler both require a live, registered session.
// During prefix seeding and ordinary prompts no tools are authorized.
func (c *acpClient) activateBridge(sid string, b *mcpBridge) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bridges[sid] != nil || !c.alive() {
		return NewError(CodeRequestScoped, "ACP session unavailable for tool delivery", 409)
	}
	b.sid = sid
	c.bridges[sid] = b
	b.active.Store(true)
	return nil
}

func (c *acpClient) deactivateBridge(b *mcpBridge) {
	b.active.Store(false)
	c.mu.Lock()
	if c.bridges[b.sid] == b {
		delete(c.bridges, b.sid)
	}
	c.mu.Unlock()
}

func (c *acpClient) startupLog() string { return filepath.Join(c.guardDir, ".agents", "acp.log") }

// A failed initial poll can leave a process with cached models but no tools.
// Inspect only this resident's private startup log and retire it on failure.
var failedModelPoll = regexp.MustCompile(`(?m)^(?:[EW][0-9]{4} [^\n]*\.go:[0-9]+\] )?Failed to poll FetchAvailableModels:`)

func (c *acpClient) modelPollFailed() bool {
	c.pollOnce.Do(func() { c.pollFailed = c.readStartupPoll() })
	return c.pollFailed
}

func (c *acpClient) readStartupPoll() bool {
	if failedModelPoll.MatchString(c.stderr.String()) {
		return true
	}
	f, err := os.Open(c.startupLog())
	if err != nil {
		return false
	}
	defer f.Close()
	data, _ := io.ReadAll(io.LimitReader(f, 1<<20))
	return failedModelPoll.Match(data)
}

func (b *mcpBridge) prefix() string { return "mcp_" + b.name + "_" }

func (b *mcpBridge) allows(name string) bool {
	return name != "" && (name == b.catalog.reader || b.catalog.exposed(name))
}

// The CLI may run the same hook twice. Account for a denial once and use a
// step number only when the ACP approval independently matches this tool.
func (b *mcpBridge) observeGate(g mcpgate.Hook) bool {
	if !b.active.Load() || b.ctx.Err() != nil || !g.Valid() || g.ConversationID != b.sid {
		return false
	}
	name, ok := strings.CutPrefix(g.ToolCall.Name, b.prefix())
	allowed := ok && b.allows(name)
	b.mu.Lock()
	defer b.mu.Unlock()
	if g != b.gate {
		b.gate = g
		if !allowed {
			b.denied.Add(1)
		}
	}
	return allowed
}

func (b *mcpBridge) approvedStep(name string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	g, approved := b.gate, b.approved
	b.gate = mcpgate.Hook{}
	b.approved = mcpgate.Tool{}
	if approved == g.ToolCall && g.ToolCall.Name == b.prefix()+name {
		return g.Step
	}
	return 0
}

// Match the whole qualified name. A title containing a tool name as incidental
// text must not authorize a local command or a different session's tool.
func (b *mcpBridge) approve(id, title string) bool {
	if !b.active.Load() || b.ctx.Err() != nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.approved = mcpgate.Tool{}
	title = strings.TrimSuffix(strings.TrimSpace(title), "?")
	name, ok := strings.CutPrefix(title, b.prefix())
	if !ok {
		if inner, found := strings.CutPrefix(title, "mcp("); found && strings.HasSuffix(inner, ")") {
			title = strings.TrimSuffix(inner, ")")
		} else {
			title = strings.TrimPrefix(title, "mcp ")
			if len(title) >= 2 && title[0] == '"' && title[len(title)-1] == '"' {
				title = title[1 : len(title)-1]
			}
		}
		name, ok = strings.CutPrefix(title, b.name+"/")
	}
	if ok && b.allows(name) {
		if id != "" && len(id) <= mcpgate.MaxIDBytes {
			b.approved = mcpgate.Tool{ID: id, Name: b.prefix() + name}
		}
		return true
	}
	return false
}
