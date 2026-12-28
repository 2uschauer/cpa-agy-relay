package cliinstall

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/longafterx/cpa-agy-relay/internal/process"
)

type versionOutput struct{ buf bytes.Buffer }

func (out *versionOutput) Write(p []byte) (int, error) {
	if out.buf.Len()+len(p) > 128 {
		return 0, io.ErrShortBuffer
	}
	return out.buf.Write(p)
}

// Probe runs only --version with an empty HOME and no inherited credentials.
// A CLI's diagnostic output must never become a management response.
func Probe(parent context.Context, path string, env []string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	home, err := os.MkdirTemp("", "agy-probe-")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(home)
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	process.ConfigureGroup(cmd)
	cmd.Dir = home
	cmd.Env = append([]string{"HOME=" + home, "USERPROFILE=" + home, "PATH=" + os.Getenv("PATH"),
		"DBUS_SESSION_BUS_ADDRESS=/dev/null", "AGY_CLI_DISABLE_AUTO_UPDATE=true"}, env...)
	var stdout versionOutput
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return ""
	}
	version := strings.TrimPrefix(strings.TrimSpace(stdout.buf.String()), "v")
	if !validVersion(version) {
		return ""
	}
	return version
}
