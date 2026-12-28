package cliinstall

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	manifestBase   = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/"
	downloadPrefix = "https://storage.googleapis.com/antigravity-public/antigravity-cli/"
	maxManifest    = 64 << 10
	maxPackage     = 512 << 20
	maxBinary      = 768 << 20
)

// The management API exposes only these stable codes, never upstream response
// bodies, command output, signed URLs or the proxy transport's error strings.
var (
	ErrNetwork  = errors.New("network")
	ErrManifest = errors.New("manifest")
	ErrChecksum = errors.New("checksum")
	ErrArchive  = errors.New("archive")
	ErrProbe    = errors.New("probe")
	ErrStorage  = errors.New("storage")
	ErrConflict = errors.New("conflict")
	ErrRollback = errors.New("rollback")
)

type Release struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA512  string `json:"sha512"`
}

type Progress struct {
	Phase   string `json:"phase"`
	Percent int    `json:"percent,omitempty"`
}

type Source struct {
	Transport http.RoundTripper
	ProbeEnv  []string
}

func Official(proxy *url.URL, probeEnv []string) Source {
	route := http.ProxyFromEnvironment
	if proxy != nil {
		route = http.ProxyURL(proxy)
	}
	return Source{ProbeEnv: probeEnv, Transport: &http.Transport{
		Proxy: route, DisableCompression: true, DisableKeepAlives: true,
		DialContext:         (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
		TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 30 * time.Second,
	}}
}

func Supported() bool {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		return false
	}
	if runtime.GOOS == "linux" {
		for _, file := range []string{"/lib/libc.musl-x86_64.so.1", "/lib/libc.musl-aarch64.so.1"} {
			if _, err := os.Stat(file); err == nil {
				return false
			}
		}
		return true
	}
	return runtime.GOOS == "darwin"
}

var packageName = regexp.MustCompile(`^-[0-9]+/(linux|darwin)-(x64|arm)/cli_(linux|mac)_(amd64|arm64|x64)(\.tar\.gz)?$`)
var versionPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

func validVersion(v string) bool { return versionPattern.MatchString(v) }

func Newer(latest, current string) bool {
	if !validVersion(latest) || !validVersion(current) {
		return false
	}
	parts := func(v string) []int {
		var numbers []int
		for _, p := range strings.Split(v, ".") {
			n, _ := strconv.Atoi(p)
			numbers = append(numbers, n)
		}
		return numbers
	}
	return slices.Compare(parts(latest), parts(current)) > 0
}

func validDigest(raw string) bool {
	if len(raw) != sha512.Size*2 {
		return false
	}
	_, err := hex.DecodeString(raw)
	return err == nil
}

func (r Release) valid() bool {
	suffix, ok := strings.CutPrefix(r.URL, downloadPrefix+r.Version)
	return ok && validVersion(r.Version) && packageName.MatchString(suffix) && validDigest(r.SHA512)
}

func (s Source) get(ctx context.Context, target string, limit int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil || s.Transport == nil {
		return nil, ErrManifest
	}
	// A single round trip cannot follow redirects to an untrusted host.
	resp, err := s.Transport.RoundTrip(req)
	if err != nil {
		return nil, ErrNetwork
	}
	if resp.StatusCode != http.StatusOK || resp.ContentLength > limit {
		resp.Body.Close()
		return nil, ErrNetwork
	}
	return resp, nil
}

func (s Source) Latest(ctx context.Context) (Release, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	resp, err := s.get(ctx, manifestBase+runtime.GOOS+"_"+runtime.GOARCH+".json", maxManifest)
	if err != nil {
		return Release{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxManifest+1))
	if err != nil {
		return Release{}, ErrNetwork
	}
	var r Release
	if len(data) > maxManifest || json.Unmarshal(data, &r) != nil || !r.valid() {
		return Release{}, ErrManifest
	}
	return r, nil
}

func (s Source) Stage(ctx context.Context, root string, r Release, report func(Progress)) (Build, error) {
	if !r.valid() {
		return Build{}, ErrManifest
	}
	versions, err := EnsureDir(root, "versions")
	if err != nil {
		return Build{}, ErrStorage
	}
	dir, err := os.MkdirTemp(versions, r.Version+"-")
	if err != nil {
		return Build{}, ErrStorage
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(dir)
		}
	}()
	archive, err := os.CreateTemp(dir, ".package-")
	if err != nil {
		return Build{}, ErrStorage
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	report(Progress{Phase: "downloading"})
	if err := s.download(ctx, r, archive, report); err != nil {
		return Build{}, err
	}
	report(Progress{Phase: "verifying"})
	build := Build{Directory: filepath.Base(dir), Version: r.Version}
	if _, err = archive.Seek(0, io.SeekStart); err != nil {
		return Build{}, ErrStorage
	}
	build.SHA512, err = extract(ctx, archive, build.path(root), strings.HasSuffix(r.URL, ".tar.gz"))
	if err != nil {
		return Build{}, err
	}
	report(Progress{Phase: "probing"})
	if Probe(ctx, build.path(root), s.ProbeEnv) != r.Version {
		return Build{}, ErrProbe
	}
	keep = true
	return build, nil
}

func (s Source) download(ctx context.Context, r Release, out *os.File, report func(Progress)) error {
	resp, err := s.get(ctx, r.URL, maxPackage)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	hash := sha512.New()
	dst := io.MultiWriter(out, hash)
	var total int64
	var percent int
	buf := make([]byte, 128<<10)
	for {
		n, readErr := resp.Body.Read(buf)
		total += int64(n)
		if total > maxPackage || ctx.Err() != nil {
			return ErrNetwork
		}
		if n > 0 {
			if _, err := dst.Write(buf[:n]); err != nil {
				return ErrStorage
			}
			if resp.ContentLength > 0 {
				if p := int(total * 100 / resp.ContentLength); p > percent {
					percent = min(p, 100)
					report(Progress{Phase: "downloading", Percent: percent})
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return ErrNetwork
		}
	}
	if !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), r.SHA512) {
		return ErrChecksum
	}
	return nil
}

type cancellableReader struct {
	ctx context.Context
	r   io.Reader
}

func (r cancellableReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// The official package contains a single regular file. Never materialize a
// path, link, ownership or mode from an archive header.
func extract(ctx context.Context, source io.Reader, path string, compressed bool) (string, error) {
	var tr *tar.Reader
	var gz *gzip.Reader
	if compressed {
		var err error
		gz, err = gzip.NewReader(source)
		if err != nil {
			return "", ErrArchive
		}
		defer gz.Close()
		tr = tar.NewReader(io.LimitReader(gz, maxBinary+(1<<20)))
		h, err := tr.Next()
		if err != nil || h.Typeflag != tar.TypeReg || h.Name != "antigravity" || h.Size <= 0 || h.Size > maxBinary {
			return "", ErrArchive
		}
		source = tr
	}
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	if err != nil {
		return "", ErrStorage
	}
	hash := sha512.New()
	n, copyErr := io.Copy(io.MultiWriter(out, hash), io.LimitReader(cancellableReader{ctx, source}, maxBinary+1))
	if copyErr == nil {
		copyErr = out.Sync()
	}
	var fileErr *os.PathError
	if closeErr := out.Close(); closeErr != nil || errors.As(copyErr, &fileErr) {
		return "", ErrStorage
	}
	if copyErr != nil || n <= 0 || n > maxBinary {
		return "", ErrArchive
	}
	if tr != nil {
		if _, err := tr.Next(); err != io.EOF {
			return "", ErrArchive
		}
		// Also validate the gzip footer and bound any padding after the tar.
		if n, err := io.Copy(io.Discard, io.LimitReader(gz, 1<<20)); err != nil || n >= 1<<20 {
			return "", ErrArchive
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
