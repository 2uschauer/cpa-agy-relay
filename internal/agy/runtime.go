package agy

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/longafterx/cpa-agy-relay/internal/cliinstall"
)

// RuntimeStatus is local-only. Opening the accounts page never checks for a
// release or transmits information about the installation to Google.
type RuntimeStatus struct {
	OS              string `json:"os"`
	Arch            string `json:"arch"`
	Supported       bool   `json:"supported"`
	DataDir         string `json:"data_dir"`
	Mount           string `json:"mount"`
	Source          string `json:"source"`
	Path            string `json:"path"`
	Installed       bool   `json:"installed"`
	Version         string `json:"version,omitempty"`
	Previous        string `json:"previous,omitempty"`
	Latest          string `json:"latest,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	Action          string `json:"action,omitempty"`
	Running         bool   `json:"running"`
	Error           string `json:"error,omitempty"`
	cliinstall.Progress
}

type runtimeManager struct {
	sync.Mutex
	root     string
	path     string
	action   string
	latest   string
	failure  string
	progress cliinstall.Progress
	cancel   context.CancelFunc
	done     chan struct{}

	probe struct {
		sync.Mutex
		info          os.FileInfo
		path, version string
	}
}

var runtimeOps runtimeManager

func runtimeSource(cfg Config) cliinstall.Source {
	if cfg.UseCPAProxy && cfg.proxy.endpoint != nil {
		return cliinstall.Official(cfg.proxy.endpoint, cfg.proxy.environment(nil))
	}
	return cliinstall.Official(nil, nil)
}

func localRuntime(cfg Config) (RuntimeStatus, cliinstall.Installation) {
	root := cfg.RuntimeDir()
	st := RuntimeStatus{OS: runtime.GOOS, Arch: runtime.GOARCH, Supported: cliinstall.Supported(), DataDir: root, Mount: cliinstall.MountStatus(root)}
	st.Path = cfg.CLIPath()
	// ResolveBinaryPath returns the bare command if discovery failed. Probing
	// its absolute form would accidentally run a file in CPA's working directory.
	st.Installed = filepath.Base(st.Path) != st.Path && isExecutableFile(st.Path)
	local := filepath.Join(root, "bin", "agy")
	var state cliinstall.Installation
	switch {
	case cfg.BinaryPath != "" && cfg.BinaryPath != "agy":
		st.Source = "configured"
	case st.Installed && st.Path != local:
		st.Source = "system"
	case root == "":
		st.Source = "unavailable"
	default:
		var err error
		state, err = cliinstall.Inspect(root)
		st.Path = local
		switch {
		case err != nil && st.Installed:
			st.Source = "system"
		case err != nil:
			st.Source = "unavailable"
		case state.Current.Version != "":
			st.Source = "managed"
			st.Previous = state.Previous.Version
		default:
			st.Source = "missing"
		}
	}
	return st, state
}

func (m *runtimeManager) version(cfg Config, path string) string {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	m.probe.Lock()
	defer m.probe.Unlock()
	last := m.probe.info
	if last != nil && m.probe.path == path && os.SameFile(last, info) && last.Size() == info.Size() && last.ModTime() == info.ModTime() && m.probe.version != "" {
		return m.probe.version
	}
	full, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	src := runtimeSource(cfg)
	m.probe.version = cliinstall.Probe(cfg.RouteContext(), full, src.ProbeEnv)
	m.probe.path, m.probe.info = path, info
	return m.probe.version
}

func Runtime() RuntimeStatus { return runtimeOps.status() }

func (m *runtimeManager) status() RuntimeStatus {
	cfg := CurrentConfig()
	m.Lock()
	root, path, latest, action, failure, progress, running := m.root, m.path, m.latest, m.action, m.failure, m.progress, m.done != nil
	m.Unlock()
	st, _ := localRuntime(cfg)
	if st.Installed {
		st.Version = m.version(cfg, st.Path)
	}
	if root == st.DataDir && path == st.Path {
		st.Latest, st.Action, st.Error, st.Progress = latest, action, failure, progress
		st.UpdateAvailable = cliinstall.Newer(latest, st.Version)
	}
	st.Running = running
	return st
}

func StartRuntime(action string) error { return runtimeOps.start(action, cliinstall.Source{}) }

func (m *runtimeManager) start(action string, src cliinstall.Source) error {
	switch action {
	case "check", "install", "update", "reinstall", "rollback":
	default:
		return NewError("invalid_action", "Unknown CLI operation.", http.StatusBadRequest)
	}
	cfg := CurrentConfig()
	st, state := localRuntime(cfg)
	conflict := func(code string) error { return NewError(code, "CLI operation is unavailable.", http.StatusConflict) }
	if !st.Supported {
		return conflict("unsupported")
	}
	if action != "check" {
		if st.Mount == "readonly" || st.Mount == "noexec" {
			return conflict(st.Mount)
		}
		if (action == "install" && st.Source != "missing") || (action != "install" && st.Source != "managed") {
			return conflict("conflict")
		}
		if action == "rollback" && st.Previous == "" {
			return conflict("rollback")
		}
	}
	if action != "rollback" && cfg.ValidateProxy() != nil {
		return conflict("proxy")
	}
	if src.Transport == nil {
		src = runtimeSource(cfg)
	}

	m.Lock()
	defer m.Unlock()
	if m.done != nil {
		return conflict("busy")
	}
	acpQuiesceState.Lock()
	draining := acpQuiesceState.draining
	acpQuiesceState.Unlock()
	if draining || cfg.RouteContext().Err() != nil {
		return conflict("cancelled")
	}
	// A failed refresh must not advertise the result of a previous check.
	if action != "rollback" || st.DataDir != m.root || st.Path != m.path {
		m.latest = ""
	}
	m.root, m.path, m.action, m.failure = st.DataDir, st.Path, action, ""
	m.progress = cliinstall.Progress{Phase: "checking"}
	ctx, cancel := context.WithTimeout(cfg.RouteContext(), 10*time.Minute)
	m.cancel, m.done = cancel, make(chan struct{})
	safeGo("cliInstall", func() {
		failure := "internal"
		defer func() {
			cancel()
			m.Lock()
			m.failure = failure
			m.progress = cliinstall.Progress{}
			close(m.done)
			m.done, m.cancel = nil, nil
			m.Unlock()
		}()
		err := m.run(ctx, cfg, st, state, action, src)
		switch {
		case err == nil:
			failure = ""
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			failure = "timeout"
		case ctx.Err() != nil:
			failure = "cancelled"
		default:
			failure = err.Error() // run returns only fixed public error codes.
		}
	})
	return nil
}

func (m *runtimeManager) cancelPending() <-chan struct{} {
	m.Lock()
	defer m.Unlock()
	if m.done != nil {
		m.cancel()
	}
	return m.done
}

func (m *runtimeManager) stop() {
	if done := m.cancelPending(); done != nil {
		<-done
	}
}

func (m *runtimeManager) report(p cliinstall.Progress) {
	m.Lock()
	m.progress = p
	m.Unlock()
}

func (m *runtimeManager) run(ctx context.Context, cfg Config, st RuntimeStatus, state cliinstall.Installation, action string, src cliinstall.Source) error {
	var next cliinstall.Build
	if action == "rollback" {
		m.report(cliinstall.Progress{Phase: "verifying"})
		next = state.Previous
		if err := src.Verify(ctx, st.DataDir, next); err != nil {
			return err
		}
	} else {
		release, err := src.Latest(ctx)
		if err != nil {
			return err
		}
		m.Lock()
		m.latest = release.Version
		m.Unlock()
		if action == "check" {
			return nil
		}
		if st.Installed {
			version := m.version(cfg, st.Path)
			if cliinstall.Newer(version, release.Version) {
				return errors.New("downgrade")
			}
			if action == "update" && version == release.Version {
				return nil
			}
		}
		next, err = src.Stage(ctx, st.DataDir, release, m.report)
		if err != nil {
			return err
		}
	}
	m.report(cliinstall.Progress{Phase: "switching"})
	err := activateRuntime(ctx, cfg, st, state, next, action == "rollback")
	if err != nil && action != "rollback" {
		next.Discard(st.DataDir)
	}
	return err
}

// Serialize the final entry switch with plugin reloads. Long network, hash
// and probe operations are complete before acquiring the configuration lock.
func activateRuntime(ctx context.Context, cfg Config, st RuntimeStatus, state cliinstall.Installation, next cliinstall.Build, offline bool) error {
	configState.Lock()
	current := configState.value
	discovered := ResolveBinaryPath("agy")
	if ctx.Err() != nil || current.RouteContext() != cfg.RouteContext() || current.RuntimeDir() != st.DataDir ||
		current.BinaryPath != cfg.BinaryPath || (!offline && current.ValidateProxy() != nil) ||
		(discovered != "agy" && discovered != st.Path) {
		configState.Unlock()
		return cliinstall.ErrConflict
	}
	if err := state.Activate(st.DataDir, next); err != nil {
		configState.Unlock()
		return err
	}
	if configState.cancelRoute != nil {
		configState.cancelRoute()
	}
	current.route, configState.cancelRoute = context.WithCancel(context.Background())
	configState.value = current
	detached := detachACPGeneration()
	invalidateModels()
	invalidateLimits()
	configState.Unlock()
	closeDetachedACP(detached)
	return nil
}
