package agy

import (
	"bytes"
	"context"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAttachmentRequiresCPAProxyBeforeFetching(t *testing.T) {
	prev, override := CurrentConfig(), remoteFetchClientOverride
	t.Cleanup(func() { SetConfig(prev); remoteFetchClientOverride = override })
	cfg := DefaultConfig()
	cfg.UseCPAProxy = true
	SetConfig(cfg)
	remoteFetchClientOverride = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("attachment download attempted without the required proxy")
		return nil, nil
	})}
	if _, err := acpImageBlock("https://cdn.example.org/photo.png"); err == nil || !strings.Contains(err.Error(), "CPA proxy") {
		t.Fatalf("missing proxy returned %v", err)
	}
}

func TestAttachmentProxyPinsAddressAndPreservesTLSHost(t *testing.T) {
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			var connects atomic.Int32
			origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.TLS.ServerName != "example.com" || r.Host != "example.com" || r.Header.Get("Proxy-Authorization") != "" {
					t.Error("wrong TLS name, Host, or leaked proxy credentials")
				}
				if r.URL.Path == "/redirect" {
					http.Redirect(w, r, "https://internal.example.org/unsafe", http.StatusFound)
					return
				}
				w.Header().Set("Content-Type", "image/png")
				_, _ = io.WriteString(w, "proxy fixture")
			}))
			defer origin.Close()
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				connects.Add(1)
				if r.Method != http.MethodConnect || r.Host != "8.8.8.8:443" || r.Header.Get("Proxy-Authorization") != "Basic dTpw" {
					t.Errorf("unexpected proxy request %s %s", r.Method, r.Host)
					w.WriteHeader(403)
					return
				}
				upstream, err := net.Dial("tcp", origin.Listener.Addr().String())
				if err != nil {
					t.Error(err)
					return
				}
				defer upstream.Close()
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
				go io.Copy(upstream, conn)
				_, _ = io.Copy(conn, upstream)
			})
			start := httptest.NewServer
			if scheme == "https" {
				start = httptest.NewTLSServer
			}
			proxy := start(h)
			defer proxy.Close()
			cfg := DefaultConfig()
			cfg.UseCPAProxy = true
			cfg.proxy = parseCPAProxy(scheme + "://u:p@" + proxy.Listener.Addr().String())
			client := newSSRFSafeHTTPClient(cfg)
			transport := client.Transport.(*attachmentTransport)
			roots := x509.NewCertPool()
			roots.AddCert(origin.Certificate())
			if scheme == "https" {
				roots.AddCert(proxy.Certificate())
			}
			transport.roots = roots
			transport.lookup = func(_ context.Context, host string) ([]net.IPAddr, error) {
				ips := []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}
				if host != "example.com" {
					ips = append(ips, net.IPAddr{IP: net.ParseIP("192.168.1.1")})
				}
				return ips, nil
			}
			res, err := client.Get("https://example.com/asset")
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || string(body) != "proxy fixture" {
				t.Fatalf("unexpected attachment %s: %v", body, err)
			}
			if _, err := client.Get("https://example.com/redirect"); err == nil || !strings.Contains(err.Error(), "non-public IP") {
				t.Fatalf("redirect to mixed private DNS answers returned %v", err)
			}
			if connects.Load() != 2 {
				t.Fatalf("unexpected CONNECT count %d", connects.Load())
			}
		})
	}
}

// A rejecting local proxy lets us inspect the actual wire destination and
// verify that a refusal is returned to the caller without a direct retry.
func TestAttachmentSOCKSProxyPinsAddressAndFailsClosed(t *testing.T) {
	for _, scheme := range []string{"socks5", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			proxy, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer proxy.Close()
			request := make(chan []byte, 1)
			go func() {
				defer close(request)
				conn, err := proxy.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
				var greeting [2]byte
				if _, err := io.ReadFull(conn, greeting[:]); err != nil || greeting[0] != 5 {
					return
				}
				if _, err := io.CopyN(io.Discard, conn, int64(greeting[1])); err != nil {
					return
				}
				_, _ = conn.Write([]byte{5, 0})
				target := make([]byte, 10)
				if _, err := io.ReadFull(conn, target); err != nil {
					return
				}
				request <- target
				_, _ = conn.Write([]byte{5, 2, 0, 1, 0, 0, 0, 0, 0, 0})
			}()
			cfg := DefaultConfig()
			cfg.UseCPAProxy = true
			cfg.proxy = parseCPAProxy(scheme + "://" + proxy.Addr().String())
			client := newSSRFSafeHTTPClient(cfg)
			client.Timeout = 3 * time.Second
			client.Transport.(*attachmentTransport).lookup = func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP("8.8.4.4")}}, nil
			}
			_, err = client.Get("https://example.com/asset")
			if err == nil || !strings.Contains(err.Error(), "connection not allowed") {
				t.Fatalf("expected a SOCKS denial, got %v", err)
			}
			// SOCKS5 CONNECT to the already checked IPv4 address, port 443.
			if got := <-request; !bytes.Equal(got, []byte{5, 1, 0, 1, 8, 8, 4, 4, 1, 187}) {
				t.Fatalf("unexpected SOCKS request %x", got)
			}
		})
	}
}
