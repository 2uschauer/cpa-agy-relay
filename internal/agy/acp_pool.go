package agy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"

	"github.com/longafterx/cpa-agy-relay/internal/process"
)

const (
	acpInitTimeout     = 30 * time.Second
	acpStderrTailBytes = 4096
)

var acpQuiesceState = struct {
	sync.Mutex
	draining bool
	inFlight int64
}{}

func beginACPWork() error {
	acpQuiesceState.Lock()
	defer acpQuiesceState.Unlock()
	if acpQuiesceState.draining {
		return newRetryableError("plugin_quiescing", "cpa-agy-relay plugin is shutting down", http.StatusServiceUnavailable)
	}
	acpQuiesceState.inFlight++
	return nil
}

func endACPWork() {
	acpQuiesceState.Lock()
	if acpQuiesceState.inFlight > 0 {
		acpQuiesceState.inFlight--
	}
	acpQuiesceState.Unlock()
}

func resetACPQuiesceForTest() {
	acpQuiesceState.Lock()
	acpQuiesceState.draining = false
	acpQuiesceState.inFlight = 0
	acpQuiesceState.Unlock()
	acpPool.Lock()
	acpPool.retired = false
	acpPool.Unlock()
}

func retireAllACP() {
	acpQuiesceState.Lock()
	acpQuiesceState.draining = true
	acpQuiesceState.Unlock()
	acpPool.Lock()
	acpPool.retired = true
	acpPool.Unlock()
	closeAllACP()
}

func startACP(parent context.Context, cfg Config, resident *acpResident) (*acpClient, error) {
	if err := parent.Err(); err != nil {
		return nil, classifyAgyError(err, "")
	}
	if err := ValidateBinaryPath(cfg.BinaryPath); err != nil {
		return nil, NewError("invalid_binary", err.Error(), http.StatusBadRequest)
	}
	binPath := ResolveBinaryPath(cfg.BinaryPath)
	cmd := exec.Command(binPath, append(acpArgs(cfg), "--include-default-customizations=false")...)
	native := cfg.ACPToolTransport == "mcp" && len(relayBinary) > 0
	guardDir, err := guardedWorkdir(native)
	if err != nil {
		return nil, fmt.Errorf("install ACP tool guard: %w", err)
	}
	c := &acpClient{
		guardDir: guardDir, key: resident.key, home: cfg.AccountHome, resident: resident, useCPAProxy: cfg.UseCPAProxy,
		cmd: cmd, writeCh: make(chan acpWriteReq, 16), pending: map[int64]chan acpReply{},
		sessions: map[string]*acpSink{}, seeding: map[string]bool{}, bridges: map[string]*mcpBridge{},
		dead: make(chan struct{}), exited: make(chan struct{}), stderr: &tailBuffer{max: acpStderrTailBytes},
	}
	defer func() {
		if cmd.Process == nil {
			if c.hub != nil {
				c.hub.detach(c)
			}
			_ = os.RemoveAll(guardDir)
		}
	}()
	cmd.Dir = guardDir
	if err := cfg.ApplyCommandEnv(cmd); err != nil {
		return nil, err
	}
	if native {
		if err := attachMCP(c); err != nil {
			return nil, err
		}
		cmd.Args = append(cmd.Args, "--log-file", c.startupLog())
		cmd.Env = append(cmd.Environ(), "CPA_AGY_RELAY_MCP_ADDR="+c.hub.addr, "CPA_AGY_RELAY_MCP_TOKEN="+c.gateToken)
	}
	if native || runtime.GOOS == "windows" {
		cmd.Env = append(cmd.Environ(), "PATH="+guardDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	process.ConfigureGroup(cmd)
	// The resident process outlives any request context; Cancel is only valid with CommandContext,
	// and shutdown kills the process group itself.
	cmd.Cancel = nil
	cmd.Stderr = c.stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, classifyAgyError(err, "")
	}
	c.in = in
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return nil, classifyAgyError(err, "")
	}
	if err := parent.Err(); err != nil {
		_ = in.Close()
		_ = out.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, classifyAgyError(err, c.stderr.String())
	}
	go c.writeLoop()
	go c.readLoop(out)

	ctx, cancel := context.WithTimeout(parent, acpInitTimeout)
	defer cancel()
	hello, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
		"clientInfo":         map[string]any{"name": PluginID, "version": Version},
	})
	if err != nil {
		return c, c.modelSetupError(err)
	}
	var handshake struct {
		AgentInfo    struct{ Version string } `json:"agentInfo"`
		Capabilities struct {
			Load bool `json:"loadSession"`
			MCP  struct {
				HTTP bool `json:"http"`
			} `json:"mcpCapabilities"`
			Prompt acpPromptCapabilities `json:"promptCapabilities"`
			Meta   struct {
				Antigravity struct {
					TurnUsage bool `json:"turnUsage"`
				} `json:"antigravity"`
			} `json:"_meta"`
			Sessions struct {
				Resume *struct{} `json:"resume"`
				Close  *struct{} `json:"close"`
			} `json:"sessionCapabilities"`
		} `json:"agentCapabilities"`
	}
	if json.Unmarshal(hello, &handshake) == nil {
		c.agentVersion = handshake.AgentInfo.Version
		c.httpMCP = handshake.Capabilities.MCP.HTTP && handshake.Capabilities.Sessions.Close != nil
		c.promptCaps = handshake.Capabilities.Prompt
		c.supportsTurnUsage = handshake.Capabilities.Meta.Antigravity.TurnUsage
		switch {
		case handshake.Capabilities.Sessions.Resume != nil:
			c.resumeMethod = "session/resume"
		case handshake.Capabilities.Load:
			c.resumeMethod = "session/load"
		}
	}
	return c, nil
}

func Drain(limit time.Duration) {
	acpQuiesceState.Lock()
	acpQuiesceState.draining = true
	acpQuiesceState.Unlock()

	safeGo("drainACP", func() {
		deadline := time.Now().Add(limit)
		for time.Now().Before(deadline) {
			acpQuiesceState.Lock()
			inFlight := acpQuiesceState.inFlight
			acpQuiesceState.Unlock()
			if inFlight <= 0 {
				break
			}
			time.Sleep(time.Second)
		}
		retireAllACP()
	})
}
