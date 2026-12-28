//go:build !windows

package agy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/longafterx/cpa-agy-relay/internal/cliinstall"
)

type releaseTransport func(*http.Request) (*http.Response, error)

func (f releaseTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func releaseServer(t *testing.T, version string, badHash bool) cliinstall.Source {
	t.Helper()
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	a := tar.NewWriter(z)
	script := []byte("#!/bin/sh\necho " + version + "\n")
	if err := a.WriteHeader(&tar.Header{Name: "antigravity", Mode: 0755, Size: int64(len(script))}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Write(script); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	hash := fmt.Sprintf("%x", sha512.Sum512(buf.Bytes()))
	if badHash {
		hash = strings.Repeat("2", 128)
	}
	r := cliinstall.Release{Version: version, URL: "https://storage.googleapis.com/antigravity-public/antigravity-cli/" + version + "-123/linux-arm/cli_linux_arm64.tar.gz", SHA512: hash}
	return cliinstall.Source{Transport: releaseTransport(func(req *http.Request) (*http.Response, error) {
		var payload []byte
		switch {
		case strings.HasSuffix(req.URL.Path, ".json"):
			payload, _ = json.Marshal(r)
		case req.URL.String() == r.URL:
			payload = buf.Bytes()
		default:
			return nil, fmt.Errorf("unexpected request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(payload)), ContentLength: int64(len(payload))}, nil
	})}
}

func setupRuntime(t *testing.T) Config {
	t.Helper()
	if !cliinstall.Supported() {
		t.Skip("managed installation is unavailable")
	}
	prev := CurrentConfig()
	t.Cleanup(func() { SetConfig(prev) })
	cfg := DefaultConfig()
	cfg.DataDir = t.TempDir()
	SetConfig(cfg)
	return CurrentConfig()
}

func awaitRuntime(t *testing.T, m *runtimeManager) RuntimeStatus {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		if s := m.status(); !s.Running {
			return s
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("runtime task did not finish")
	return RuntimeStatus{}
}

func TestRuntimeActions(t *testing.T) {
	cfg := setupRuntime(t)
	m := new(runtimeManager)
	execute := func(action, version string, bad bool) RuntimeStatus {
		t.Helper()
		source := releaseServer(t, version, bad)
		if action == "rollback" {
			source = cliinstall.Source{}
		}
		if err := m.start(action, source); err != nil {
			t.Fatal(err)
		}
		return awaitRuntime(t, m)
	}
	if s := m.status(); s.Source != "missing" || s.Installed {
		t.Fatalf("%+v", s)
	}
	if s := execute("check", "1.5.31", false); s.Latest != "1.5.31" || s.Installed {
		t.Fatalf("%+v", s)
	}
	if s := execute("install", "1.5.31", false); s.Source != "managed" || s.Version != "1.5.31" || s.Error != "" {
		t.Fatalf("%+v", s)
	}
	if !isExecutableFile(cfg.CLIPath()) {
		t.Fatal("new CLI isn't visible to existing configuration")
	}
	t.Setenv("AGY_CLI_DISABLE_AUTO_UPDATE", "false")
	for _, path := range []string{cfg.CLIPath(), filepath.Join(t.TempDir(), "agy")} {
		cmd := exec.Command(path)
		if err := CurrentConfig().ApplyCommandEnv(cmd); err != nil {
			t.Fatal(err)
		}
		managed := path == cfg.CLIPath()
		if disabled := strings.Contains(strings.Join(cmd.Environ(), "\n"), "AGY_CLI_DISABLE_AUTO_UPDATE=true"); disabled != managed {
			t.Fatalf("managed=%t, disabled=%t", managed, disabled)
		}
	}
	if s := execute("check", "1.6.4", false); !s.UpdateAvailable {
		t.Fatalf("%+v", s)
	}
	offline := cliinstall.Source{Transport: releaseTransport(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("offline")
	})}
	if err := m.start("check", offline); err != nil {
		t.Fatal(err)
	}
	if s := awaitRuntime(t, m); s.Error != "network" || s.Latest != "" || s.UpdateAvailable {
		t.Fatalf("failed refresh retained a stale release: %+v", s)
	}
	// Some containers also add the mounted bin directory to PATH.
	t.Setenv("PATH", filepath.Join(cfg.DataDir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	if s := execute("update", "1.6.4", true); s.Version != "1.5.31" || s.Error != "checksum" {
		t.Fatalf("%+v", s)
	}
	if s := execute("update", "1.6.4", false); s.Version != "1.6.4" || s.Previous != "1.5.31" {
		t.Fatalf("%+v", s)
	}
	if s := execute("reinstall", "1.6.4", false); s.Version != "1.6.4" || s.Previous != "1.5.31" {
		t.Fatalf("%+v", s)
	}
	if s := execute("rollback", "", false); s.Version != "1.5.31" || s.Previous != "1.6.4" || s.Error != "" {
		t.Fatalf("%+v", s)
	}
	if s := new(runtimeManager).status(); s.Version != "1.5.31" || s.Latest != "" || s.Source != "managed" {
		t.Fatalf("%+v", s)
	}
	cfg.BinaryPath = filepath.Join(t.TempDir(), "agy")
	SetConfig(cfg)
	if s := m.status(); s.Action != "" || s.Source != "configured" || s.Installed {
		t.Fatalf("displayed stale operation for an external CLI: %+v", s)
	}
	if err := m.start("install", cliinstall.Source{}); err == nil {
		t.Fatal("ignored explicit path")
	}
}

func TestRuntimeNeverProbesUnresolvedCommandInWorkingDirectory(t *testing.T) {
	cfg := setupRuntime(t)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
	if err := os.WriteFile("agy", []byte("#!/bin/sh\necho 1.0.0"), 0700); err != nil {
		t.Fatal(err)
	}
	if status, _ := localRuntime(cfg); status.Installed || status.Source != "missing" {
		t.Fatalf("unexpected working-directory executable: %+v", status)
	}
}

func TestRuntimeCancellationAndSerialization(t *testing.T) {
	for _, reason := range []string{"proxy", "location", "shutdown"} {
		t.Run(reason, func(t *testing.T) {
			cfg := setupRuntime(t)
			m := new(runtimeManager)
			started := make(chan struct{})
			src := cliinstall.Source{Transport: releaseTransport(func(req *http.Request) (*http.Response, error) {
				close(started)
				<-req.Context().Done()
				return nil, req.Context().Err()
			})}
			if err := m.start("install", src); err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("job didn't start")
			}
			if err := m.start("check", src); err == nil {
				t.Fatal("accepted concurrent action")
			}
			switch reason {
			case "proxy":
				cfg.UseCPAProxy = true
				SetConfig(cfg)
			case "location":
				cfg.DataDir = t.TempDir()
				SetConfig(cfg)
			case "shutdown":
				m.stop()
			}
			if s := awaitRuntime(t, m); s.Installed || s.Running {
				t.Fatalf("%+v", s)
			}
		})
	}
}

func TestRuntimeProxyNoFallback(t *testing.T) {
	cfg := setupRuntime(t)
	cfg.UseCPAProxy = true
	SetConfig(cfg)
	if err := StartRuntime("check"); err == nil {
		t.Fatal("accepted missing CPA proxy")
	}
	t.Setenv("NO_PROXY", "*")
	seen := make(chan string, 2)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Method + " " + r.Host
		http.Error(w, "sensitive body", http.StatusProxyAuthRequired)
	}))
	defer proxy.Close()
	RememberCPAProxy(strings.Replace(proxy.URL, "http://", "http://test:secret@", 1))
	if err := StartRuntime("check"); err != nil {
		t.Fatal(err)
	}
	s := awaitRuntime(t, &runtimeOps)
	if s.Error != "network" {
		t.Fatalf("%+v", s)
	}
	if data, _ := json.Marshal(s); strings.Contains(string(data), "secret") || strings.Contains(string(data), "sensitive") {
		t.Fatal("leaked proxy details")
	}
	select {
	case host := <-seen:
		if !strings.HasPrefix(host, "CONNECT antigravity-cli-auto-updater-") {
			t.Fatal(host)
		}
	default:
		t.Fatal("manifest bypassed CPA proxy")
	}
	src := runtimeSource(CurrentConfig())
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	release := cliinstall.Release{Version: "1.6.4", URL: "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.6.4-123/linux-arm/cli_linux_arm64.tar.gz", SHA512: strings.Repeat("0", 128)}
	if _, err := src.Stage(ctx, cfg.DataDir, release, func(cliinstall.Progress) {}); err != cliinstall.ErrNetwork {
		t.Fatal(err)
	}
	select {
	case host := <-seen:
		if host != "CONNECT storage.googleapis.com:443" {
			t.Fatal(host)
		}
	default:
		t.Fatal("download bypassed CPA proxy")
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "bin", "agy")); !os.IsNotExist(err) {
		t.Fatal("failed download was published")
	}
}
