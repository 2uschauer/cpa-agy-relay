package agy

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
)

// ACP can run built-ins without requesting approval. Only active native sessions
// have an allowlist. No prompt content is interpolated into a hook command.
func toolGuard(native bool) []byte {
	command := `printf '%s' '{"decision":"deny","reason":"Only the client can execute tools."}'`
	if native {
		command = "agy-relay-guard gate"
	} else if runtime.GOOS == "windows" {
		command = "agy-relay-guard deny"
	}
	hook := map[string]any{"type": "command", "command": command, "timeout": 10}
	rules := []any{map[string]any{"matcher": "*", "hooks": []any{hook}}}
	data, _ := json.Marshal(map[string]any{"relay-client-tools": map[string]any{"PreToolUse": rules}})
	return data
}

func guardExecutable(dir string) string {
	name := "agy-relay-guard"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(dir, name)
}

func guardedWorkdir(native bool) (string, error) {
	dir, err := os.MkdirTemp("", "cpa-agy-relay-acp-*")
	if err != nil {
		return "", err
	}
	if err = os.Mkdir(filepath.Join(dir, ".agents"), 0700); err == nil {
		err = os.WriteFile(filepath.Join(dir, ".agents", "hooks.json"), toolGuard(native), 0600)
	}
	if err == nil && (native || runtime.GOOS == "windows") {
		if len(relayBinary) == 0 {
			err = errors.New("permission helper is missing; build with make build")
		} else {
			err = os.WriteFile(guardExecutable(dir), relayBinary, 0700)
		}
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// Check before every prompt, including repairs, segmented input and resident
// reuse. A missing guard must not silently turn into an unguarded request.
func (c *acpClient) checkGuard() error {
	dir := c.guardDir
	if dir == "" {
		return errors.New("missing private ACP working directory")
	}
	if c.hub != nil || runtime.GOOS == "windows" {
		info, err := os.Lstat(guardExecutable(dir))
		if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(relayBinary)) || (runtime.GOOS != "windows" && info.Mode().Perm()&0100 == 0) {
			return errors.New("ACP tool isolation helper is unavailable")
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, ".agents", "hooks.json"))
	if err != nil || !bytes.Equal(raw, toolGuard(c.hub != nil)) {
		return errors.New("ACP tool isolation is unavailable")
	}
	return nil
}
