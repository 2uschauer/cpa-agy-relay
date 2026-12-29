package plugin

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/longafterx/cpa-agy-relay/internal/agy"
	"github.com/longafterx/cpa-agy-relay/internal/cliinstall"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

func TestAccountsDirWarning(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	setupUsage(t)
	prevDir := agy.AuthDir()
	t.Cleanup(func() { agy.SetAuthDir(prevDir) })

	var logs bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logs)
	call := func(t *testing.T, method string, request any) {
		t.Helper()
		data, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := handleMethod(method, data, nil); err != nil {
			t.Fatalf("%s failed: %v", method, err)
		}
	}
	auth := filepath.Join(home, "auth")
	panelRoot := home
	if cliinstall.InContainer() {
		panelRoot = "/agy-relay"
	}
	for _, tt := range []struct {
		name     string
		accounts string
		hostDir  string
		warnings int
	}{
		{"same directory", auth, auth, 1},
		{"nested directory", "~/auth/.agy-relay-accounts", auth, 1},
		{"panel default", "", panelRoot, 1},
		{"host confirms default", "~/.cli-proxy-api/accounts", filepath.Join(home, ".cli-proxy-api"), 1},
		{"default siblings", "", filepath.Join(home, ".cli-proxy-api"), 0},
		{"shared prefix", auth + "-accounts", auth, 0},
		{"auth inside accounts", home, auth, 0},
		{"host overrides guess", "~/.cli-proxy-api/accounts", auth, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			agy.SetAuthDir("")
			logs.Reset()
			call(t, pluginabi.MethodPluginRegister, lifecycleRequest{ConfigYAML: []byte("accounts_dir: " + tt.accounts)})
			if strings.Contains(logs.String(), "accounts_dir") {
				t.Fatalf("warned before CPA reported auth-dir: %s", logs.String())
			}
			req := authParseRequest{Host: hostConfigSummary{AuthDir: tt.hostDir}}
			call(t, pluginabi.MethodAuthParse, req)
			call(t, pluginabi.MethodAuthParse, req)
			if got := strings.Count(logs.String(), "WARN"); got != tt.warnings {
				t.Fatalf("want %d directory warnings, got %q", tt.warnings, logs.String())
			}
		})
	}

	t.Run("reconfigure after host reports auth-dir", func(t *testing.T) {
		agy.SetAuthDir("")
		logs.Reset()
		call(t, pluginabi.MethodPluginRegister, lifecycleRequest{})
		call(t, pluginabi.MethodAuthParse, authParseRequest{Host: hostConfigSummary{AuthDir: auth}})
		cfg := lifecycleRequest{ConfigYAML: []byte("accounts_dir: ~/auth/accounts")}
		call(t, pluginabi.MethodPluginReconfigure, cfg)
		call(t, pluginabi.MethodPluginReconfigure, cfg)
		if got := logs.String(); strings.Count(got, "WARN") != 1 || !strings.Contains(got, "accounts_dir") || !strings.Contains(got, "auth-dir") {
			t.Fatalf("expected one warning naming both settings, got %q", got)
		}
	})

	t.Run("explicit config still imports signed-in accounts", func(t *testing.T) {
		agy.SetAuthDir("")
		logs.Reset()
		accountHome := filepath.Join(auth, "accounts", "work")
		signInAccount(t, accountHome, "work@example.com")
		cfg := lifecycleRequest{ConfigYAML: []byte("auth-dir: ~/auth\naccounts_dir: ~/auth/accounts")}
		call(t, pluginabi.MethodPluginRegister, cfg)
		if !strings.Contains(logs.String(), "WARN") {
			t.Fatalf("expected a warning on registration, got %q", logs.String())
		}
		if got := readAgyAuthFiles(t, auth)["agy-relay-work@example.com.json"]["home"]; got != accountHome {
			t.Fatalf("imported home = %v, want %q", got, accountHome)
		}
	})
}

func TestErrorEnvelopeCarriesRetryAfter(t *testing.T) {
	raw := mustErrorEnvelope(&agy.Error{Code: "agy_quota_exhausted", Message: "exhausted", HTTPStatus: http.StatusTooManyRequests, Retryable: true, RetryAfterSeconds: 90})
	var env struct {
		OK    bool `json:"ok"`
		Error struct {
			Code              string `json:"code"`
			HTTPStatus        int    `json:"http_status"`
			Retryable         bool   `json:"retryable"`
			RetryAfterSeconds int    `json:"retry_after_seconds"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	if env.OK || env.Error.Code != "agy_quota_exhausted" || env.Error.HTTPStatus != 429 || !env.Error.Retryable || env.Error.RetryAfterSeconds != 90 {
		t.Fatalf("unexpected envelope: %s", raw)
	}
}

func TestRegistrationOffersCPAProxySwitch(t *testing.T) {
	for _, field := range pluginRegistration().Metadata.ConfigFields {
		if field.Name == "use_cpa_proxy" && field.Type == "boolean" && field.Default == false {
			return
		}
	}
	t.Fatal("missing opt-in CPA proxy switch")
}

func TestCPAProxyStatusFollowsHost(t *testing.T) {
	setupUsage(t)
	t.Setenv("HOME", t.TempDir())
	send := func(method string, request any) {
		t.Helper()
		b, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		if reply, ok := Dispatch(&method, b, nil); !ok {
			t.Fatalf("%s: %s", method, reply)
		}
	}
	configuration := lifecycleRequest{ConfigYAML: []byte("use_cpa_proxy: true\n")}
	send("plugin.register", configuration)
	check := func(want string) {
		t.Helper()
		resp := handleManagement(managementRequest{Path: "/v0/management/agy-relay/proxy"})
		if resp.StatusCode != 200 || resp.Headers.Get("Cache-Control") != "no-store" || string(resp.Body) != want {
			t.Fatalf("runtime proxy status = %s, want %s", resp.Body, want)
		}
	}
	check(`{"enabled":true,"state":"pending"}`)
	host := func(endpoint string) map[string]any {
		return map[string]any{"Host": map[string]string{"ProxyURL": endpoint}}
	}
	send("model.static", host("socks5://username:secret@host.docker.internal:7890"))
	const configured = `{"enabled":true,"state":"configured","protocol":"socks5","address":"host.docker.internal:7890"}`
	check(configured)
	resp := handleManagement(managementRequest{Path: "/v0/management/agy-relay/accounts"})
	if !bytes.Contains(resp.Body, []byte(configured)) || bytes.Contains(resp.Body, []byte("secret")) {
		t.Fatalf("account report does not carry safe proxy status: %s", resp.Body)
	}
	if resp := handleManagement(managementRequest{Path: "/v0/resource/plugins/cpa-agy-relay/agy-relay/proxy"}); resp.StatusCode != 404 {
		t.Fatal("unauthenticated proxy status")
	}
	send("model.static", map[string]any{})
	check(configured)
	send("plugin.reconfigure", configuration)
	check(`{"enabled":true,"state":"pending"}`)
	send("model.static", host(""))
	check(`{"enabled":true,"state":"missing"}`)
	for _, raw := range []string{"direct", "none", "ftp://secret@bad", "http://:1", "https://a:0", "http://a:66000", "https://x/path?password=secret", "socks5://user:%zz@a"} {
		send("model.static", host(raw))
		check(`{"enabled":true,"state":"invalid"}`)
	}
	send("plugin.reconfigure", lifecycleRequest{})
	send("model.static", host("http://server:8090"))
	check(`{"enabled":false,"state":"disabled"}`)
}

func TestRegistrationUsesPerAuthModels(t *testing.T) {
	caps := pluginRegistration().Capabilities
	if caps.ExecutorModelScope != "oauth" {
		t.Fatalf("ExecutorModelScope = %q; the host only calls model.for_auth under oauth", caps.ExecutorModelScope)
	}
	if caps.ModelRouter {
		t.Fatal("the host rejects self routes under oauth, so no model router may be declared")
	}
}

func TestModelRouteAnswersNotHandled(t *testing.T) {
	raw, err := handleMethod(pluginabi.MethodModelRoute, []byte(`{"RequestedModel":"agy-relay/x"}`), nil)
	if err != nil || strings.Contains(string(raw), `"Handled":true`) {
		t.Fatalf("unexpected route answer %s, %v", raw, err)
	}
}

func TestStreamCloseUsageEnvelope(t *testing.T) {
	var calls int
	host := HostCall(func(method string, raw []byte) ([]byte, int, error) {
		calls++
		if method != "host.stream.close" {
			t.Fatalf("method %s", method)
		}
		var req struct {
			ID    string `json:"stream_id"`
			Usage []struct {
				Name  string
				Value *float64
				Unit  string
			} `json:"usage_measurements"`
		}
		if err := json.Unmarshal(raw, &req); err != nil || req.ID != "stream-test" {
			t.Fatalf("stream close %s", raw)
		}
		if calls == 1 {
			if len(req.Usage) != 1 || req.Usage[0].Name != "mcp.wait_ms" || req.Usage[0].Value == nil || *req.Usage[0].Value != 0 || req.Usage[0].Unit != "ms" {
				t.Fatalf("missing explicit zero: %s", raw)
			}
		} else if strings.Contains(string(raw), "usage_measurements") {
			t.Fatalf("unexpected measurements: %s", raw)
		}
		return []byte(`{"ok":true}`), 0, nil
	})
	host.closeWithUsage("stream-test", nil, []agy.UsageMeasurement{{Name: "mcp.wait_ms", Value: 0, Unit: "ms"}})
	host.closeStream("stream-test", nil)
	if calls != 2 {
		t.Fatal(calls)
	}
}
