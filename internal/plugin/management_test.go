package plugin

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/longafterx/cpa-agy-relay/internal/agy"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

func TestHandleManagementLimits(t *testing.T) {
	for _, tt := range []struct {
		name, legacy   string
		managementOnly bool
	}{
		{name: "standalone", legacy: "0"},
		{name: "slash command", legacy: "1"},
		{name: "management only", legacy: "0", managementOnly: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CPA_TEST_LEGACY_USAGE", tt.legacy)
			setupUsage(t)
			if tt.managementOnly {
				cfg := agy.CurrentConfig()
				cfg.LimitsManagementOnly = true
				agy.SetConfig(cfg)
			}
			resp := handleManagement(managementRequest{Method: "GET", Path: "/v0/management/agy-relay/limits"})
			if resp.StatusCode != http.StatusOK || resp.Headers.Get("Cache-Control") != "no-store" {
				t.Fatalf("status = %d body=%s", resp.StatusCode, resp.Body)
			}
			var report limitsReport
			if err := json.Unmarshal(resp.Body, &report); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if report.Provider != "agy-relay" || len(report.Groups) != 2 || report.FetchedAt == "" {
				t.Fatalf("unexpected report: %#v", report)
			}
		})
	}

	if resp := handleManagement(managementRequest{Method: "GET", Path: "/v0/management/agy-relay/other"}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown route status = %d", resp.StatusCode)
	}
}

func TestHandleManagementLimitsFetchError(t *testing.T) {
	setupUsage(t)
	t.Setenv("CPA_TEST_USAGE_ERROR", "agy not logged in")
	resp := handleManagement(managementRequest{Method: "GET", Path: "/agy-relay/limits"})
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(resp.Body), "agy not logged in") {
		t.Fatalf("status = %d body=%s", resp.StatusCode, resp.Body)
	}
}

func TestQuotaRequiresCPAProxyAndRefreshesChildEnvironment(t *testing.T) {
	setupUsage(t)
	cfg := agy.DefaultConfig()
	cfg.UseCPAProxy = true
	agy.SetConfig(cfg)
	t.Setenv("HTTPS_PROXY", "http://ambient:3128")
	t.Setenv("http_proxy", "http://ambient:3128")
	t.Setenv("NO_PROXY", "*")
	t.Setenv("no_proxy", ".googleapis.com")
	fetch := func(request string, wantSuccess bool) {
		t.Helper()
		method := "quota.fetch"
		raw, ok := Dispatch(&method, []byte(request), nil)
		if ok != wantSuccess || (!ok && !strings.Contains(string(raw), "CPA proxy")) {
			t.Fatalf("expected quota success %t, got %s", wantSuccess, raw)
		}
	}
	fetch(`{}`, false)
	fetch(`{"host":{"ProxyURL":""}}`, false)
	fetch(`{"host":{"ProxyURL":"direct"}}`, false)
	t.Setenv("CPA_TEST_PROXY", "socks5://host.docker.internal:7890")
	fetch(`{"host":{"ProxyURL":"socks5://host.docker.internal:7890"}}`, true)
	fetch(`{}`, true)
	t.Setenv("CPA_TEST_PROXY", "https://proxy.example:4443")
	fetch(`{"host":{"ProxyURL":"https://proxy.example:4443"}}`, true)
	if os.Getenv("HTTPS_PROXY") != "http://ambient:3128" || os.Getenv("NO_PROXY") != "*" {
		t.Fatal("child environment leaked into the CPA process")
	}
	fetch(`{"host":{"ProxyURL":""}}`, false)
}

func TestQuotaFetchFromLimits(t *testing.T) {
	limits := fixtureLimits(t)
	out := quotaFetchFromLimits(&limits)
	if out == nil || len(out.Groups) != 2 || out.Groups[1].DisplayName != "Claude and GPT models" {
		t.Fatalf("unexpected groups: %#v", out)
	}
	if b := out.Groups[1].Buckets[0]; b.Window != "weekly" || b.RemainingFraction != 0 {
		t.Fatalf("unexpected weekly bucket: %#v", b)
	}
	if b := out.Groups[1].Buckets[1]; b.RemainingFraction != 1 {
		t.Fatalf("disabled bucket should report full remaining: %#v", b)
	}
	limits.Groups[0].Buckets[1].RemainingFraction = nil
	if quota := quotaFetchFromLimits(&limits); quota != nil {
		t.Fatalf("unknown balance became a successful quota: %#v", quota)
	}
}

func fixtureLimits(t *testing.T) agy.Limits {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/usage.json")
	if err != nil {
		t.Fatal(err)
	}
	var sample struct{ Command struct{ Data agy.Limits } }
	if err := json.Unmarshal(raw, &sample); err != nil {
		t.Fatal(err)
	}
	return sample.Command.Data
}

func TestQuotaFetchDoesNotReportCachedSuccessOnFailure(t *testing.T) {
	setupUsage(t)
	method := pluginabi.MethodQuotaFetch
	req := []byte(`{"provider":"agy-relay"}`)
	if _, ok := Dispatch(&method, req, nil); !ok {
		t.Fatal("initial quota fetch failed")
	}
	t.Setenv("CPA_TEST_USAGE_ERROR", "Eligibility check failed: loadCodeAssist EOF")
	raw, ok := Dispatch(&method, req, nil)
	var response pluginabi.Envelope
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	if ok || response.OK || response.Error == nil || len(response.Result) != 0 {
		t.Fatalf("stale quota returned as success: %s", raw)
	}
	report := handleManagement(managementRequest{Path: limitsManagementPath})
	var history limitsReport
	if err := json.Unmarshal(report.Body, &history); err != nil || history.FetchedAt == "" || history.Error == "" || len(history.Groups) != 2 {
		t.Fatalf("account history missing: %s", report.Body)
	}
	t.Setenv("CPA_TEST_USAGE_ERROR", "")
	if raw, ok = Dispatch(&method, req, nil); !ok || !strings.Contains(string(raw), "Gemini Models") {
		t.Fatalf("manual retry did not bypass the failure cache: %s", raw)
	}
}

func TestRuntimeManagementRoutes(t *testing.T) {
	setupUsage(t)
	cfg := agy.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.UseCPAProxy = true
	agy.SetConfig(cfg)
	method := "management.register"
	b, ok := Dispatch(&method, nil, nil)
	for _, verb := range []string{"GET", "POST"} {
		if !ok || !strings.Contains(string(b), `"Method":"`+verb+`","Path":"/agy-relay/runtime"`) {
			t.Fatalf("missing route for %s", verb)
		}
	}
	request := func(method, path, body string) managementResponse {
		return handleManagement(managementRequest{Method: method, Path: path, Body: []byte(body)})
	}
	const path = "/v0/management/agy-relay/runtime"
	resp := request("GET", path, "")
	var st agy.RuntimeStatus
	if resp.StatusCode != 200 || resp.Headers.Get("Cache-Control") != "no-store" || json.Unmarshal(resp.Body, &st) != nil || st.DataDir != cfg.DataDir || !st.Installed || st.Source != "system" || st.Version != "1.5.23" || st.Running {
		t.Fatalf("%+v: %s", st, resp.Body)
	}
	for _, body := range []string{"", `{}`, `null`, `{"action":"delete"}`, `{"action":"install","url":"http://example.invalid"}`, `{"action":"install","action":"update"}`, `{"action":"check"}{}`, `{"action":5}`, strings.Repeat(" ", 1024) + `{"action":"install"}`} {
		if got := request("POST", path, body); got.StatusCode != http.StatusBadRequest {
			t.Errorf("%s returned %d", body, got.StatusCode)
		}
	}
	if got := request("POST", path, `{"action":"check"}`); got.StatusCode != http.StatusConflict || !strings.Contains(string(got.Body), `"proxy"`) {
		t.Fatalf("missing proxy handled as %d %s", got.StatusCode, got.Body)
	}
	if got := request("POST", path, `{"action":"install"}`); got.StatusCode != http.StatusConflict {
		t.Fatalf("manual override %d", got.StatusCode)
	}
	if got := request("DELETE", path, ""); got.StatusCode != http.StatusMethodNotAllowed {
		t.Fatal(got.StatusCode)
	}
	if got := request("POST", "/v0/resource/plugins/cpa-agy-relay/agy-relay/runtime", `{"action":"check"}`); got.StatusCode != http.StatusNotFound {
		t.Fatal(got.StatusCode)
	}
}
