package cliinstall

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type Build struct {
	Directory string `json:"directory"`
	Version   string `json:"version"`
	SHA512    string `json:"binary_sha512"`
}

type Installation struct {
	Current  Build `json:"current"`
	Previous Build `json:"previous"`
}

// Write the pending record before linking the new executable. If the process
// stops between the two renames, the inode of bin/agy identifies which
// operation actually committed, including a reinstall of the same version.
type record struct {
	Installation
	Pending *Build `json:"pending,omitempty"`
}

var buildSuffix = regexp.MustCompile(`^-[0-9]{1,20}$`)

func (b Build) valid() bool {
	suffix, ok := strings.CutPrefix(b.Directory, b.Version)
	return ok && validVersion(b.Version) && buildSuffix.MatchString(suffix) && validDigest(b.SHA512)
}

func (b Build) path(root string) string {
	return filepath.Join(root, "versions", b.Directory, "agy")
}

func (b Build) info(root string) os.FileInfo {
	if !b.valid() || !realDir(root) || !realDir(filepath.Join(root, "versions")) || !realDir(filepath.Dir(b.path(root))) {
		return nil
	}
	fi, err := os.Lstat(b.path(root))
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	return fi
}

// Discard only removes a managed executable and its now-empty directory.
// In particular, never recursively delete a path from a persisted record.
func (b Build) Discard(root string) {
	if b.info(root) != nil {
		_ = os.Remove(b.path(root))
		_ = os.Remove(filepath.Dir(b.path(root)))
	}
}

func (s Source) Verify(ctx context.Context, root string, b Build) error {
	fi := b.info(root)
	if fi == nil || fi.Size() > maxBinary || fi.Mode()&0111 == 0 {
		return ErrRollback
	}
	f, err := os.Open(b.path(root))
	if err != nil {
		return ErrRollback
	}
	defer f.Close()
	hash := sha512.New()
	if _, err := io.Copy(hash, io.LimitReader(cancellableReader{ctx, f}, maxBinary+1)); err != nil {
		return ErrRollback
	}
	if hex.EncodeToString(hash.Sum(nil)) != b.SHA512 {
		return ErrChecksum
	}
	if Probe(ctx, b.path(root), s.ProbeEnv) != b.Version {
		return ErrProbe
	}
	return nil
}

func (s Installation) switched(next Build) Installation {
	prev := s.Current
	if prev.Version == next.Version || prev.Version == "" {
		prev = s.Previous
	}
	if prev == next {
		prev = Build{}
	}
	return Installation{Current: next, Previous: prev}
}

func Inspect(root string) (Installation, error) {
	var empty Installation
	for _, dir := range []string{root, filepath.Join(root, "bin"), filepath.Join(root, "versions")} {
		if fi, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) && (err != nil || !fi.IsDir()) {
			return empty, ErrConflict
		}
	}
	var r record
	path := filepath.Join(root, "runtime.json")
	if fi, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > 16<<10 {
			return empty, ErrConflict
		}
		raw, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(raw, &r) != nil || (r.Current == (Build{}) && r.Pending == nil) ||
			(r.Current != (Build{}) && !r.Current.valid()) || (r.Previous != (Build{}) && !r.Previous.valid()) ||
			(r.Pending != nil && !r.Pending.valid()) {
			return empty, ErrConflict
		}
	}
	entry, err := os.Lstat(filepath.Join(root, "bin", "agy"))
	if errors.Is(err, os.ErrNotExist) {
		// An interrupted first installation or a removed entry can be installed again.
		return Installation{Previous: r.Previous}, nil
	}
	if err != nil || !entry.Mode().IsRegular() {
		return empty, ErrConflict
	}
	if r.Pending != nil && os.SameFile(entry, r.Pending.info(root)) {
		return r.switched(*r.Pending), nil
	}
	if !os.SameFile(entry, r.Current.info(root)) {
		return empty, ErrConflict
	}
	return r.Installation, nil
}

func writeRecord(root string, r record) error {
	f, err := os.CreateTemp(root, ".runtime-*")
	if err != nil {
		return ErrStorage
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(r)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return ErrStorage
	}
	if err := os.Rename(f.Name(), filepath.Join(root, "runtime.json")); err != nil {
		return ErrStorage
	}
	return nil
}

// Activate is the only publication step. Callers serialize it with config
// changes. First installs use Link's no-replace semantics for a manual CLI.
func (s Installation) Activate(root string, next Build) error {
	got, err := Inspect(root)
	if err != nil || got != s || next.info(root) == nil {
		return ErrConflict
	}
	bin, err := EnsureDir(root, "bin")
	if err != nil {
		return ErrStorage
	}
	dir, err := os.MkdirTemp(bin, ".switch-")
	if err != nil {
		return ErrStorage
	}
	defer os.RemoveAll(dir)
	link := filepath.Join(dir, "agy")
	if err := os.Link(next.path(root), link); err != nil {
		return ErrStorage
	}
	if err := writeRecord(root, record{Installation: s, Pending: &next}); err != nil {
		return err
	}
	path := filepath.Join(bin, "agy")
	if s.Current == (Build{}) {
		err = os.Link(link, path)
	} else {
		entry, statErr := os.Lstat(path)
		if statErr != nil || !os.SameFile(entry, s.Current.info(root)) {
			return ErrConflict
		}
		err = os.Rename(link, path)
	}
	if err != nil {
		return ErrStorage
	}
	installed := s.switched(next)
	// The pending record is sufficient for recovery if the final write fails.
	_ = writeRecord(root, record{Installation: installed})
	for _, old := range []Build{s.Current, s.Previous} {
		if old != installed.Current && old != installed.Previous {
			old.Discard(root)
		}
	}
	return nil
}
