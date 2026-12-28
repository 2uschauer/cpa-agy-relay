package cliinstall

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
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func tarball(t *testing.T, name string, body []byte, kind byte) []byte {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	a := tar.NewWriter(z)
	header := &tar.Header{Name: name, Mode: 0755, Size: int64(len(body)), Typeflag: kind}
	if kind == tar.TypeSymlink {
		header.Linkname = "elsewhere"
	}
	if err := a.WriteHeader(header); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func fixture(t *testing.T, version string, payload []byte) (Source, Release) {
	t.Helper()
	release := Release{Version: version, URL: downloadPrefix + version + "-4620199824064512/linux-arm/cli_linux_arm64.tar.gz", SHA512: fmt.Sprintf("%x", sha512.Sum512(payload))}
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body []byte
		switch r.URL.String() {
		case manifestBase + runtime.GOOS + "_" + runtime.GOARCH + ".json":
			body, _ = json.Marshal(release)
		case release.URL:
			body = payload
		default:
			t.Fatalf("untrusted request %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body))}, nil
	})
	return Source{Transport: transport}, release
}

func TestRestrictedManifest(t *testing.T) {
	src, release := fixture(t, "1.6.4", nil)
	got, err := src.Latest(context.Background())
	if err != nil || got != release {
		t.Fatalf("%+v %v", got, err)
	}
	for _, bad := range []string{"http://storage.googleapis.com/antigravity-public/antigravity-cli/1.6.4-1/linux-arm/cli.tar.gz", downloadPrefix + "../../other", downloadPrefix + "1.6.4-1/../../other", downloadPrefix + "1.6.4-1/linux-arm/%2e%2e", release.URL + "?x=1", release.URL + "#fragment", "https://evil.invalid/" + release.URL, "https://u@storage.googleapis.com/antigravity-public/antigravity-cli/1.6.4-1/linux-arm/cli.tar.gz", strings.Replace(release.URL, "-public", "-private", 1)} {
		r := release
		r.URL = bad
		if r.valid() {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, bad := range []string{"", "1.2", "1.6.4-evil", "../1.6.4", "1.6.4\n", "01.6.4", "9999999999999999.2.3"} {
		if validVersion(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
	if !Newer("1.10.0", "1.9.11") || Newer("1.6.4", "1.6.4") || Newer("1.5.31", "1.6.4") {
		t.Fatal("incorrect release order")
	}
	release.SHA512 = "abc"
	if release.valid() {
		t.Fatal("invalid digest accepted")
	}
}

func TestRedirectAndSizeLimits(t *testing.T) {
	for _, status := range []int{200, 302, 500} {
		calls := 0
		src := Source{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://outside.invalid/"}}, Body: io.NopCloser(strings.NewReader(strings.Repeat(" ", 1<<17)))}, nil
		})}
		if _, err := src.Latest(context.Background()); err == nil || calls != 1 {
			t.Fatalf("status %d, calls %d: %v", status, calls, err)
		}
	}
}

func TestStagedVerificationAndCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix executable fixture")
	}
	for _, tc := range []struct {
		name    string
		archive []byte
		want    error
	}{
		{"valid", tarball(t, "antigravity", []byte("#!/bin/sh\n[ \"$1\" = --version ] && [ \"$HOME\" -ef . ] && echo 1.6.4\n"), tar.TypeReg), nil},
		{"checksum", []byte("changed"), ErrChecksum},
		{"not-gzip", []byte("bad payload"), ErrArchive},
		{"traversal", tarball(t, "../antigravity", nil, tar.TypeReg), ErrArchive},
		{"symlink", tarball(t, "antigravity", nil, tar.TypeSymlink), ErrArchive},
		{"wrong-version", tarball(t, "antigravity", []byte("#!/bin/sh\necho 1.5.0"), tar.TypeReg), ErrProbe},
		{"unexpected-output", tarball(t, "antigravity", []byte("#!/bin/sh\necho 'secret diagnostic'"), tar.TypeReg), ErrProbe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			src, release := fixture(t, "1.6.4", tc.archive)
			if tc.want == ErrChecksum {
				release.SHA512 = strings.Repeat("1", 128)
			}
			build, err := src.Stage(context.Background(), root, release, func(Progress) {})
			if err != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if err == nil {
				info, err := os.Stat(build.path(root))
				if err != nil || info.Mode().Perm() != 0700 {
					t.Fatalf("invalid mode: %v %v", info, err)
				}
				build.Discard(root)
			}
			entries, _ := os.ReadDir(filepath.Join(root, "versions"))
			if len(entries) != 0 || LocalBinary(root) != "" {
				t.Fatal("unexpected activation or staging leak", entries)
			}
		})
	}
}
