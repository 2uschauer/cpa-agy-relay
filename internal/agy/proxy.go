package agy

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Only the host supplies the endpoint. It may contain credentials and must
// never be copied into plugin metadata, account files or management replies.
type cpaProxy struct {
	endpoint *url.URL
	state    string
}

type ProxyStatus struct {
	Enabled  bool   `json:"enabled"`
	State    string `json:"state"`
	Protocol string `json:"protocol,omitempty"`
	Address  string `json:"address,omitempty"`
}

var proxyUserinfo = regexp.MustCompile(`(?i)\b((?:https?|socks5h?)://)[^/\s?#]+@`)

// RedactProxyCredentials removes URL userinfo from agy diagnostics before
// they reach an account card, a login status, or an API client.
func RedactProxyCredentials(message string) string {
	return proxyUserinfo.ReplaceAllString(message, "${1}")
}

// Only classify explicit proxy diagnostics. A generic timeout, EOF or
// authentication error could have come from the upstream account instead.
func proxyConnectionFailed(message string) bool {
	msg := strings.ToLower(message)
	return strings.Contains(msg, "proxyconnect tcp") || strings.Contains(msg, "socks connect tcp") ||
		strings.Contains(msg, "proxy authentication required") || strings.Contains(msg, "proxy unavailable") ||
		strings.Contains(msg, "proxy connection failed") || strings.Contains(msg, "failed to connect to proxy")
}

// RouteContext expires when a different outbound route takes effect. An
// OAuth code must never be submitted to a process left on the old route.
func (cfg Config) RouteContext() context.Context {
	if cfg.route != nil {
		return cfg.route
	}
	return context.Background()
}

// WithLoginProxy scopes the host's OAuth proxy override to one login.
func (cfg Config) WithLoginProxy(raw string) Config {
	if cfg.UseCPAProxy {
		cfg.proxy = parseCPAProxy(raw)
	}
	return cfg
}

func (cfg Config) ProxyStatus() ProxyStatus {
	if !cfg.UseCPAProxy {
		return ProxyStatus{State: "disabled"}
	}
	status := ProxyStatus{Enabled: true, State: cfg.proxy.state}
	switch status.State {
	case "":
		status.State = "pending"
	case "configured":
		status.Protocol = cfg.proxy.endpoint.Scheme
		status.Address = cfg.proxy.endpoint.Host
	}
	return status
}

// ValidateProxy fails before spawning a CLI or opening a connection. A
// configuration failure is shared by every account, so do not rotate them.
func (cfg Config) ValidateProxy() error {
	if cfg.RouteContext().Err() != nil {
		return NewError(CodeRequestScoped, "CPA proxy settings changed. Retry the request.", http.StatusServiceUnavailable)
	}
	if !cfg.UseCPAProxy || cfg.proxy.state == "configured" {
		return nil
	}
	msg := "Waiting for the CPA proxy configuration. Retry after CPA finishes reloading."
	switch cfg.proxy.state {
	case "missing":
		msg = "Set the CPA proxy URL in Network settings or turn off use_cpa_proxy."
	case "invalid":
		msg = "Invalid CPA proxy URL. Use an HTTP, HTTPS, SOCKS5 or SOCKS5H proxy."
	}
	return NewError(CodeRequestScoped, msg, http.StatusServiceUnavailable)
}

// Only loopback traffic (including the local MCP bridge) may bypass CPA.
// Remove inherited variants first so tools reading the first value also
// see the same configuration as agy.
func (p cpaProxy) environment(env []string) []string {
	out := env[:0]
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(key) {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
			continue
		}
		out = append(out, kv)
	}
	proxyURL := p.endpoint.String()
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"} {
		out = append(out, key+"="+proxyURL, strings.ToLower(key)+"="+proxyURL)
	}
	const local = "localhost,127.0.0.1,::1"
	return append(out, "NO_PROXY="+local, "no_proxy="+local)
}

func parseCPAProxy(raw string) cpaProxy {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return cpaProxy{state: "missing"}
	}
	invalid := cpaProxy{state: "invalid"}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return invalid
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return invalid
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return invalid
		}
	}
	u.Path = ""
	return cpaProxy{endpoint: u, state: "configured"}
}

func (p cpaProxy) sameEndpoint(other cpaProxy) bool {
	return p.endpoint == other.endpoint ||
		(p.endpoint != nil && other.endpoint != nil && p.endpoint.String() == other.endpoint.String())
}

// RememberCPAProxy applies a global host summary, including an explicit
// removal. Login summaries can contain a session override and never use this.
func RememberCPAProxy(raw string) {
	configState.Lock()
	cfg := configState.value
	if !cfg.UseCPAProxy {
		configState.Unlock()
		return
	}
	next := parseCPAProxy(raw)
	if cfg.proxy.state == next.state && cfg.proxy.sameEndpoint(next) {
		configState.Unlock()
		return
	}
	cfg.proxy = next
	installConfigLocked(cfg)
}
