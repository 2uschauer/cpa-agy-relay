package agy

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestDataDirectoryLayout(t *testing.T) {
	setTestConversationConfig(t)
	old := CurrentConfig()
	t.Cleanup(func() { SetConfig(old) })
	SetConfig(DefaultConfig())
	key, err := conversationKey()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfg, err := ParseConfig([]byte("data-dir: " + dir))
	if err != nil || cfg.DataDir != dir {
		t.Fatalf("%q: %v", cfg.DataDir, err)
	}
	SetConfig(cfg)
	next, err := conversationKey()
	if err != nil || !bytes.Equal(next, key) {
		t.Fatal("failed to preserve existing key", err)
	}
	base, _ := os.UserConfigDir()
	for _, p := range []string{filepath.Join(base, PluginID), filepath.Join(dir, "config")} {
		path := filepath.Join(p, "conversation.key")
		if saved, err := os.ReadFile(path); err != nil || !bytes.Equal(saved, key) {
			t.Fatalf("%s: %v", path, err)
		}
	}
	if err := os.WriteFile(filepath.Join(base, PluginID, "conversation.key"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := conversationKey(); err != nil || !bytes.Equal(got, key) {
		t.Fatal("overwrote persisted key", err)
	}
	if path, ok := modelCatalogCachePathFor(cfg); !ok || path != filepath.Join(dir, "cache", "models.json") {
		t.Fatalf("cache path %q", path)
	}
	cfg.AccountHome = t.TempDir()
	writeModelCatalogCache(cfg, []Model{{ID: "fixture"}}, nil)
	if models, _ := readModelCatalogCache(cfg); len(models) != 1 {
		t.Fatal("missing account cache")
	}
	if path, _ := modelCatalogCachePathFor(cfg); filepath.Dir(path) != filepath.Join(dir, "cache", "accounts") {
		t.Fatal(path)
	}
	if _, err := ParseConfig([]byte("data_dir: relative/path")); err == nil {
		t.Fatal("accepted relative path")
	}
}

func TestCLIPathPreservesManualInstall(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DataDir = t.TempDir()
	bin := filepath.Join(cfg.DataDir, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(bin, "agy")
	if err := os.WriteFile(target, []byte("local"), 0700); err != nil {
		t.Fatal(err)
	}
	if path := cfg.CLIPath(); path != target {
		t.Fatal(path)
	}
	manual := filepath.Join(t.TempDir(), "agy")
	cfg.BinaryPath = manual
	if path := cfg.CLIPath(); path != manual {
		t.Fatal("missing explicit binary was silently replaced", path)
	}
	if err := os.WriteFile(manual, []byte("manual"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg.BinaryPath = "agy"
	t.Setenv("PATH", filepath.Dir(manual))
	if path := cfg.CLIPath(); path != manual {
		t.Fatal("overrode PATH binary", path)
	}
}
