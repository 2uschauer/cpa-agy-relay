package agy

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/longafterx/cpa-agy-relay/internal/mcpgate"
)

// A single loopback listener serves the plugin. Each resident has a credential
// for hook decisions only. Each native turn gets a separate MCP endpoint and
// token, supplied exclusively to session/new, session/load or session/resume.
type mcpHub struct {
	addr   string
	server *http.Server
	guards map[string]*acpClient
	routes map[string]*mcpBridge
}

var localMCP struct {
	sync.Mutex
	hub *mcpHub
}

func attachMCP(c *acpClient) error {
	localMCP.Lock()
	defer localMCP.Unlock()
	h := localMCP.hub
	if h == nil {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return err
		}
		h = &mcpHub{addr: l.Addr().String(), guards: map[string]*acpClient{}, routes: map[string]*mcpBridge{}}
		h.server = &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
		localMCP.hub = h
		go func() { _ = h.server.Serve(l) }()
	}
	c.hub = h
	c.gateToken = mcpSecret(32)
	h.guards[c.gateToken] = c
	return nil
}

func (h *mcpHub) detach(c *acpClient) {
	localMCP.Lock()
	if h.guards[c.gateToken] == c {
		delete(h.guards, c.gateToken)
	}
	for name, b := range h.routes {
		if b.client == c {
			delete(h.routes, name)
		}
	}
	last := len(h.guards) == 0 && localMCP.hub == h
	if last {
		localMCP.hub = nil
	}
	localMCP.Unlock()
	if last {
		_ = h.server.Close()
	}
}

// AGY disambiguates duplicate server names with suffixes. Use a unique short
// name up front so the permission hook can compare exact qualified names.
func (h *mcpHub) register(b *mcpBridge) {
	localMCP.Lock()
	defer localMCP.Unlock()
	for {
		name := "r" + mcpSecret(5)
		if h.routes[name] == nil {
			b.name = name
			h.routes[name] = b
			return
		}
	}
}

func (h *mcpHub) unregister(b *mcpBridge) {
	localMCP.Lock()
	if h.routes[b.name] == b {
		delete(h.routes, b.name)
	}
	localMCP.Unlock()
}

func (b *mcpBridge) serverConfig() map[string]any {
	return map[string]any{
		"name": b.name, "type": "http", "url": "http://" + b.client.hub.addr + "/mcp/" + b.name,
		"headers": []map[string]string{{"name": "Authorization", "value": "Bearer " + b.token}},
	}
}

func (h *mcpHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host != h.addr || len(r.Header.Values("Origin")) != 0 || r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(r.Header.Values("Authorization")) != 1 {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.URL.Path == "/gate" {
		localMCP.Lock()
		c := h.guards[token]
		localMCP.Unlock()
		if c == nil || !c.alive() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var g mcpgate.Hook
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		if err != nil || json.Unmarshal(raw, &g) != nil || !g.Valid() {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		c.mu.Lock()
		b := c.bridges[g.ConversationID]
		c.mu.Unlock()
		if b == nil || !b.observeGate(g) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	name, ok := strings.CutPrefix(r.URL.Path, "/mcp/")
	localMCP.Lock()
	b := h.routes[name]
	localMCP.Unlock()
	if !ok || b == nil || !b.client.alive() || b.ctx.Err() != nil || subtle.ConstantTimeCompare([]byte(token), []byte(b.token)) != 1 {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	b.serveMCP(w, r)
}

func replyMCP(w http.ResponseWriter, id json.RawMessage, result any, code int, description string) bool {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Second))
	w.Header().Set("Content-Type", "application/json")
	msg := map[string]any{"jsonrpc": "2.0", "id": id}
	if code != 0 {
		msg["error"] = map[string]any{"code": code, "message": description}
	} else {
		msg["result"] = result
	}
	if json.NewEncoder(w).Encode(msg) != nil {
		return false
	}
	err := http.NewResponseController(w).Flush()
	return err == nil || errors.Is(err, http.ErrNotSupported)
}

// Streamable HTTP, one JSON-RPC request per POST. A blocked client invocation
// owns only its handler. Notifications, cancellations and other sessions remain
// independent. Do not start a write timeout while a tool result is pending.
func (b *mcpBridge) serveMCP(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<20))
	if err != nil {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	var msg acpMessage
	if json.Unmarshal(raw, &msg) != nil {
		replyMCP(w, nil, nil, -32700, "invalid JSON")
		return
	}
	if len(msg.ID) == 0 {
		if msg.Method == "notifications/cancelled" {
			var p struct{ RequestID json.RawMessage }
			if json.Unmarshal(msg.Params, &p) == nil {
				b.mu.Lock()
				cancel := b.pending[string(p.RequestID)]
				b.mu.Unlock()
				if cancel != nil {
					cancel()
				}
			}
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch msg.Method {
	case "initialize":
		var p struct{ ProtocolVersion string }
		_ = json.Unmarshal(msg.Params, &p)
		replyMCP(w, msg.ID, map[string]any{
			"protocolVersion": nonEmpty(p.ProtocolVersion, "2025-11-25"),
			"serverInfo":      map[string]string{"name": PluginID, "version": Version},
			"capabilities":    map[string]any{"tools": struct{}{}},
		}, 0, "")
	case "ping":
		replyMCP(w, msg.ID, struct{}{}, 0, "")
	case "tools/list":
		if replyMCP(w, msg.ID, map[string]any{"tools": b.catalog.listedTools()}, 0, "") {
			b.listOnce.Do(func() { close(b.listed) })
		}
	case "tools/call":
		b.serveCall(w, r.Context(), msg)
	default:
		replyMCP(w, msg.ID, nil, -32601, "method not supported")
	}
}

func (b *mcpBridge) serveCall(w http.ResponseWriter, ctx context.Context, msg acpMessage) {
	var p struct {
		Name      string
		Arguments json.RawMessage
		Meta      struct {
			Conversation string `json:"antigravity.google/conversation_id"`
			Root         string `json:"antigravity.google/root_conversation_id"`
		} `json:"_meta"`
	}
	if json.Unmarshal(msg.Params, &p) != nil || !b.active.Load() || b.ctx.Err() != nil ||
		p.Meta.Conversation == "" || p.Meta.Conversation != b.sid || (p.Meta.Root != "" && p.Meta.Root != b.sid) {
		replyMCP(w, msg.ID, nil, -32602, "tool unavailable for this session")
		return
	}
	if p.Name != "" && p.Name == b.catalog.reader {
		b.approvedStep(p.Name)
		text, err := b.pages.read(p.Arguments)
		if err != nil {
			text = err.Error()
		}
		replyMCP(w, msg.ID, map[string]any{"isError": err != nil, "content": []map[string]string{{"type": "text", "text": text}}}, 0, "")
		return
	}
	calls, err := b.catalog.expand(p.Name, p.Arguments)
	if err != nil {
		replyMCP(w, msg.ID, nil, -32602, err.Error())
		return
	}
	id := string(msg.ID)
	b.mu.Lock()
	if b.pending[id] != nil || len(b.pending) >= 16 {
		b.mu.Unlock()
		replyMCP(w, msg.ID, nil, -32600, "duplicate or excessive pending calls")
		return
	}
	callCtx, cancel := context.WithCancel(ctx)
	b.pending[id] = cancel
	b.mu.Unlock()
	defer func() { cancel(); b.mu.Lock(); delete(b.pending, id); b.mu.Unlock() }()
	call := &mcpInvocation{calls: calls, wrapped: p.Name == b.catalog.wrapper, answer: make(chan []map[string]any, 1), step: b.approvedStep(p.Name)}
	select {
	case b.calls <- call:
	case <-b.ctx.Done():
		return
	case <-callCtx.Done():
		b.abort()
		return
	}
	select {
	case result := <-call.answer:
		if replyMCP(w, msg.ID, map[string]any{"content": result}, 0, "") {
			at := time.Now()
			call.written.Store(&at)
		} else {
			b.abort()
		}
	case <-b.ctx.Done():
		return
	case <-callCtx.Done():
		b.abort()
		replyMCP(w, msg.ID, nil, -32800, "tool call cancelled")
	}
}
