package cliinstall

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMountStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Linux mount table")
	}
	const mounts = `1 0 0:44 / / rw,relatime - overlay overlay rw
2 1 0:55 / /dev rw - tmpfs tmpfs rw
3 1 8:1 /host/data /data rw - ext4 /dev/sda rw
4 3 8:1 /host/locked /data/locked ro - ext4 /dev/sda rw
5 1 8:5 / /agy-relay-old rw - virtiofs share rw
6 1 8:1 / /dir\040space rw,noexec,nosuid shared:2 - ext4 /dev/sda rw
7 3 8:1 / /data/tmp rw - tmpfs tmpfs rw
8 1 8:1 / /data/blocked rw - ext4 /dev/sda ro
`
	for path, want := range map[string]string{
		"/agy-relay": "unmounted", "/data": "mounted", "/data/nested": "mounted",
		"/data/locked/sub": "readonly", "/data/blocked": "readonly", "/dir space": "noexec",
		"/dev/shm": "temporary", "/data/tmp": "temporary", "/agy-relay-old": "mounted",
	} {
		if got := mountStatus(path, strings.NewReader(mounts)); got != want {
			t.Errorf("mountStatus(%q) = %q, want %q", path, got, want)
		}
	}
	if got := mountStatus("/agy-relay", strings.NewReader("truncated\n")); got != "unknown" {
		t.Fatal(got)
	}
}

func TestDataSubdirRejectsSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires symlinks")
	}
	root, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "versions")); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureDir(root, "versions"); err == nil {
		t.Fatal("followed directory symlink")
	}
	if _, err := EnsureDir(root, "../elsewhere"); err == nil {
		t.Fatal("traversed outside root")
	}
	if dir, err := EnsureDir(root, "accounts"); err != nil || dir != filepath.Join(root, "accounts") {
		t.Fatalf("%q: %v", dir, err)
	}
}
