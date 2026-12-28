//go:build !windows

package cliinstall

import (
	"archive/tar"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stageFixture(t *testing.T, root, version string) Build {
	t.Helper()
	src, release := fixture(t, version, tarball(t, "antigravity", []byte("#!/bin/sh\necho "+version+"\n"), tar.TypeReg))
	b, err := src.Stage(context.Background(), root, release, func(Progress) {})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestActivationAndOfflineRollback(t *testing.T) {
	root := t.TempDir()
	v1 := stageFixture(t, root, "1.5.31")
	v2 := stageFixture(t, root, "1.6.4")
	initial, err := Inspect(root)
	if err != nil || initial.Current.Version != "" {
		t.Fatalf("%+v %v", initial, err)
	}
	if err := initial.Activate(root, v1); err != nil {
		t.Fatal(err)
	}
	if err := initial.Activate(root, v2); err != ErrConflict {
		t.Fatal("stale activation succeeded", err)
	}
	s, err := Inspect(root)
	if err != nil || s.Current != v1 || s.Previous.Version != "" {
		t.Fatalf("%+v %v", s, err)
	}
	if err := s.Activate(root, v2); err != nil {
		t.Fatal(err)
	}
	read, err := Inspect(root)
	if err != nil || read.Current != v2 || read.Previous != v1 {
		t.Fatalf("%+v %v", read, err)
	}
	// A reinstall of the current version must not lose the rollback target.
	repaired := stageFixture(t, root, "1.6.4")
	if err := read.Activate(root, repaired); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(v2.path(root)); !os.IsNotExist(err) {
		t.Fatal("obsolete version retained")
	}
	read, err = Inspect(root)
	if err != nil || read.Previous != v1 {
		t.Fatal("lost previous build", err)
	}
	ctx := context.Background()
	if err := (Source{}).Verify(ctx, root, read.Previous); err != nil {
		t.Fatal(err)
	}
	if err := read.Activate(root, read.Previous); err != nil {
		t.Fatal(err)
	}
	if got := Probe(ctx, LocalBinary(root), nil); got != v1.Version {
		t.Fatal(got)
	}
	if err := os.WriteFile(repaired.path(root), []byte("#!/bin/sh\necho 1.6.4"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := (Source{}).Verify(ctx, root, repaired); err != ErrChecksum {
		t.Fatal("trusted modified rollback file", err)
	}
	if got := Probe(ctx, LocalBinary(root), nil); got != v1.Version {
		t.Fatal(got)
	}
}

func TestProtectManualBinaryAndMetadata(t *testing.T) {
	root := t.TempDir()
	bin, err := EnsureDir(root, "bin")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(bin, "agy")
	b := stageFixture(t, root, "1.6.4")
	if err := os.WriteFile(path, []byte("manual"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := (Installation{}).Activate(root, b); err != ErrConflict {
		t.Fatal("overwrote manual CLI", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "manual" {
		t.Fatal("modified manual CLI")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(outside, []byte("outside"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	if _, err := Inspect(root); err != ErrConflict || LocalBinary(root) != "" {
		t.Fatal("followed symlink", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "runtime.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := Inspect(root); err != ErrConflict {
		t.Fatal("followed metadata link", err)
	}
	b.Directory = "../outside"
	b.SHA512 = strings.Repeat("0", 128)
	if err := (Source{}).Verify(context.Background(), root, b); err != ErrRollback {
		t.Fatal("allowed path traversal", err)
	}
}

func TestIncompletePublicationUsesRealEntry(t *testing.T) {
	root := t.TempDir()
	first := stageFixture(t, root, "1.5.30")
	second := stageFixture(t, root, "1.5.31")
	if err := (Installation{}).Activate(root, first); err != nil {
		t.Fatal(err)
	}
	s, err := Inspect(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeRecord(root, record{Installation: s, Pending: &second}); err != nil {
		t.Fatal(err)
	}
	if actual, err := Inspect(root); err != nil || actual != s {
		t.Fatalf("premature activation: %+v %v", actual, err)
	}
	path := filepath.Join(root, "bin", "agy")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(second.path(root), path); err != nil {
		t.Fatal(err)
	}
	if actual, err := Inspect(root); err != nil || actual.Current != second || actual.Previous != first {
		t.Fatalf("lost activation: %+v %v", actual, err)
	}
}
