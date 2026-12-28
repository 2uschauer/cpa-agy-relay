// Package cliinstall manages a local installation of the official Antigravity CLI.
package cliinstall

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const ContainerDir = "/agy-relay"

func InContainer() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	for _, name := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(name); err == nil {
			return true
		}
	}
	cgroup, _ := os.ReadFile("/proc/1/cgroup")
	return strings.Contains(string(cgroup), "docker") || strings.Contains(string(cgroup), "kubepods") ||
		strings.Contains(string(cgroup), "libpod") || os.Getenv("container") != "" || os.Getenv("KUBERNETES_SERVICE_HOST") != ""
}

// MountStatus reports the mount visible inside the container. It cannot tell
// whether the operator will reuse this volume on the next deployment.
func MountStatus(root string) string {
	if !InContainer() {
		return "native"
	}
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return "unknown"
	}
	defer f.Close()
	return mountStatus(root, f)
}

func mountStatus(root string, r io.Reader) string {
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	best, status := "", "unknown"
	s := bufio.NewScanner(r)
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		before, after, ok := strings.Cut(s.Text(), " - ")
		fields, fs := strings.Fields(before), strings.Fields(after)
		if !ok || len(fields) < 6 || len(fs) < 3 {
			continue
		}
		point := unescape.Replace(fields[4])
		rel, err := filepath.Rel(point, root)
		if err != nil || !filepath.IsLocal(rel) || len(point) < len(best) {
			continue
		}
		best = point
		opts := strings.Split(fields[5]+","+fs[2], ",")
		switch {
		case slices.Contains(opts, "ro"):
			status = "readonly"
		case slices.Contains(opts, "noexec"):
			status = "noexec"
		case fs[0] == "tmpfs" || fs[0] == "ramfs":
			status = "temporary"
		case point == "/":
			status = "unmounted"
		default:
			status = "mounted"
		}
	}
	if s.Err() != nil {
		return "unknown"
	}
	return status
}

// EnsureDir only creates private, direct children of the configured data root.
// A bind mount may already exist with permissions chosen by the operator.
func EnsureDir(root, name string) (string, error) {
	if !filepath.IsAbs(root) || !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." {
		return "", os.ErrInvalid
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	if !realDir(root) {
		return "", os.ErrInvalid
	}
	path := filepath.Join(root, name)
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if !realDir(path) {
		return "", os.ErrInvalid
	}
	return path, nil
}

func realDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

// LocalBinary accepts an executable placed in bin by the operator as well as
// the hard link published by the installer. Never follow a link out of the volume.
func LocalBinary(root string) string {
	if root == "" || !realDir(root) || !realDir(filepath.Join(root, "bin")) {
		return ""
	}
	path := filepath.Join(root, "bin", "agy")
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Mode()&0111 != 0 {
		return path
	}
	return ""
}
