//go:build !agy_v1_only

package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/longafterx/cpa-agy-relay/internal/agy"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	wire "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi/v2"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func requestV2(t testing.TB, method string, input any) *wire.Frame {
	t.Helper()
	key, ok := wire.Lookup(wire.Plugin, method)
	if !ok || !key.Valid() {
		t.Fatalf("invalid v2 method %q", method)
	}
	frame, err := wire.Encode(key, wire.Request, input)
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

func dispatchV2(t *testing.T, method string, input, output any) *pluginabi.Error {
	t.Helper()
	f := requestV2(t, method, input)
	reply, err := wire.Handle(f, nil, DispatchV2)
	f.Expire()
	if err != nil {
		t.Fatal(err)
	}
	defer reply.Expire()
	err = wire.Decode(reply, output)
	var detail *pluginabi.Error
	if err != nil && !errors.As(err, &detail) {
		t.Fatalf("could not decode %s reply: %v", method, err)
	}
	return detail
}

// The host sees different encodings and the same public results. Compare the
// host's typed projections so mismatched field names or numeric types fail here.
func TestSharedMethods(t *testing.T) {
	absent := map[string]any{"home": filepath.Join(t.TempDir(), "missing")}
	auth := []byte(`{"type":"agy-relay","email":"fixture@example.com"}`)
	config := lifecycleRequest{SchemaVersion: pluginabi.SchemaVersion, ConfigYAML: []byte("request_timeout: 4m\n")}
	stream := struct {
		pluginapi.ExecutorRequest
		ID string `json:"stream_id"`
	}{pluginapi.ExecutorRequest{AuthMetadata: absent, Stream: true}, "test"}
	for _, tc := range []struct {
		method  string
		in, out any
		code    string
	}{
		{"plugin.register", config, registration{}, ""},
		{"plugin.reconfigure", config, registration{}, ""},
		{"plugin.quiesce", struct{}{}, struct{}{}, ""},
		{"model.register", pluginapi.ModelRegistrationRequest{}, pluginapi.ModelRegistrationResponse{}, ""},
		{"model.static", pluginapi.StaticModelRequest{}, pluginapi.ModelResponse{}, ""},
		{"model.for_auth", pluginapi.AuthModelRequest{Metadata: absent}, pluginapi.ModelResponse{}, "agy_account_home_missing"},
		{"model.route", pluginapi.ModelRouteRequest{}, pluginapi.ModelRouteResponse{}, ""},
		{"scheduler.pick", pluginapi.SchedulerPickRequest{Provider: agy.ProviderID}, pluginapi.SchedulerPickResponse{}, ""},
		{"request.intercept_before", pluginapi.RequestInterceptRequest{Headers: http.Header{mcpNewHeader: {"1"}}, Body: []byte(`{"input":"hello"}`)}, pluginapi.RequestInterceptResponse{}, ""},
		{"request.intercept_after", pluginapi.RequestInterceptRequest{}, pluginapi.RequestInterceptResponse{}, ""},
		{"executor.identifier", struct{}{}, identifierResponse{}, ""},
		{"executor.execute", pluginapi.ExecutorRequest{AuthMetadata: absent}, pluginapi.ExecutorResponse{}, "agy_account_home_missing"},
		{"executor.execute_stream", stream, agy.StreamResponse{}, "agy_account_home_missing"},
		{"executor.count_tokens", pluginapi.ExecutorRequest{Payload: []byte(`{"input":"count this"}`)}, pluginapi.ExecutorResponse{}, ""},
		{"executor.http_request", pluginapi.ExecutorHTTPRequest{}, pluginapi.ExecutorHTTPResponse{}, ""},
		{"management.register", pluginapi.ManagementRegistrationRequest{}, managementRegistrationResponse{}, ""},
		{"management.handle", pluginapi.ManagementRequest{Method: http.MethodPost, Path: runtimeManagementPath, Body: []byte(`{"action":"unknown"}`)}, pluginapi.ManagementResponse{}, ""},
		{"quota.identifier", struct{}{}, identifierResponse{}, ""},
		{"quota.describe", pluginapi.QuotaDescribeRequest{}, pluginapi.QuotaDescribeResponse{}, ""},
		{"quota.fetch", pluginapi.QuotaFetchRequest{Provider: agy.ProviderID}, pluginapi.QuotaFetchResponse{}, ""},
		{"quota.reset", pluginapi.QuotaResetRequest{}, pluginapi.QuotaResetResponse{}, ""},
		{"auth.identifier", struct{}{}, identifierResponse{}, ""},
		{"auth.parse", pluginapi.AuthParseRequest{RawJSON: auth, FileName: "test.json"}, pluginapi.AuthParseResponse{}, ""},
		{"auth.login.start", pluginapi.AuthLoginStartRequest{}, pluginapi.AuthLoginStartResponse{}, agy.CodeRequestScoped},
		{"auth.login.poll", pluginapi.AuthLoginPollRequest{State: "unknown"}, pluginapi.AuthLoginPollResponse{}, ""},
		{"auth.refresh", pluginapi.AuthRefreshRequest{StorageJSON: auth}, pluginapi.AuthRefreshResponse{}, ""},
	} {
		t.Run(tc.method, func(t *testing.T) {
			setupUsage(t)
			if tc.method == pluginabi.MethodAuthLoginStart {
				cfg := agy.DefaultConfig()
				cfg.UseCPAProxy = true // fail locally before starting any login
				agy.SetConfig(cfg)
			}
			if tc.method == pluginabi.MethodPluginQuiesce {
				t.Cleanup(func() {
					if err := agy.ConfigurePlugin(agy.DefaultConfig(), nil, ""); err != nil {
						t.Fatal(err)
					}
				})
			}
			body, err := json.Marshal(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			env := dispatchV1(t, &tc.method, body)
			v1 := reflect.New(reflect.TypeOf(tc.out)).Interface()
			v2 := reflect.New(reflect.TypeOf(tc.out)).Interface()
			detail := dispatchV2(t, tc.method, tc.in, v2)
			if tc.code != "" {
				if env.OK || env.Error.Code != tc.code || detail == nil || *env.Error != *detail {
					t.Fatalf("expected %s, v1=%+v v2=%+v", tc.code, env.Error, detail)
				}
				return
			}
			if !env.OK || detail != nil {
				t.Fatalf("v1=%+v v2=%+v", env.Error, detail)
			}
			if err := json.Unmarshal(env.Result, v1); err != nil {
				t.Fatal(err)
			}
			left, right := comparableReply(t, v1), comparableReply(t, v2)
			if !bytes.Equal(left, right) {
				t.Fatalf("v1=%s\nv2=%s", left, right)
			}
		})
	}
	if key, _ := wire.Lookup(wire.Plugin, pluginabi.MethodPluginShutdown); key.Valid() {
		t.Fatal("legacy shutdown must not be an ABI v2 RPC")
	}
}

func comparableReply(t *testing.T, v any) []byte {
	t.Helper()
	switch r := v.(type) {
	case *registration:
		if r.SchemaVersion != 6 || !r.Capabilities.Executor || !r.Capabilities.SchedulerAcrossPriorities {
			t.Fatalf("unexpected registration %+v", r.Capabilities)
		}
	case *pluginapi.AuthParseResponse:
		if !r.Handled || r.Auth.NextRefreshAfter.IsZero() {
			t.Fatalf("auth file was not recognized")
		}
		r.Auth.NextRefreshAfter = time.Time{}
	case *pluginapi.AuthRefreshResponse:
		if r.NextRefreshAfter.IsZero() || !r.NextRefreshAfter.Equal(r.Auth.NextRefreshAfter) {
			t.Fatal("missing refresh deadline")
		}
		r.NextRefreshAfter, r.Auth.NextRefreshAfter = time.Time{}, time.Time{}
	case *pluginapi.ManagementResponse:
		if r.StatusCode != http.StatusBadRequest || r.Headers.Get("Cache-Control") != "no-store" {
			t.Fatalf("management error escaped the HTTP response: %+v", r)
		}
	case *pluginapi.ExecutorHTTPResponse:
		if r.StatusCode != http.StatusNotImplemented {
			t.Fatalf("raw executor HTTP status %d", r.StatusCode)
		}
	}
	result, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestV2ConfigurationAndRuntime(t *testing.T) {
	setupUsage(t)
	var reg registration
	req := lifecycleRequest{ConfigYAML: []byte("use_cpa_proxy: true\n")}
	if e := dispatchV2(t, "plugin.register", req, &reg); e != nil || reg.SchemaVersion != 6 {
		t.Fatalf("missing schema: %v, version %d", e, reg.SchemaVersion)
	}
	for _, tc := range []struct {
		req  lifecycleRequest
		code string
	}{
		{lifecycleRequest{SchemaVersion: 5}, "unsupported_schema"},
		{lifecycleRequest{ConfigYAML: []byte("request_timeout: never\n")}, "invalid_config"},
	} {
		e := dispatchV2(t, "plugin.reconfigure", tc.req, &reg)
		if e == nil || e.Code != tc.code || !agy.CurrentConfig().UseCPAProxy {
			t.Fatalf("failed reconfigure changed configuration or gave wrong error: %+v", e)
		}
	}
	for _, tc := range []struct {
		input any
		state string
	}{
		{struct{}{}, "pending"},
		{pluginapi.StaticModelRequest{Host: pluginapi.HostConfigSummary{ProxyURL: "http://localhost:3128"}}, "configured"},
		{struct{}{}, "configured"},
		{pluginapi.StaticModelRequest{}, "missing"},
	} {
		if e := dispatchV2(t, "model.static", tc.input, &pluginapi.ModelResponse{}); e != nil {
			t.Fatal(e)
		}
		if got := agy.CurrentConfig().ProxyStatus().State; got != tc.state {
			t.Fatalf("proxy state %q, want %q", got, tc.state)
		}
	}
	var resp pluginapi.ManagementResponse
	if e := dispatchV2(t, "management.handle", map[string]any{"Path": runtimeManagementPath, "abi": 1}, &resp); e != nil {
		t.Fatal(e)
	}
	var status struct {
		ABI    int `json:"plugin_abi"`
		Schema int `json:"plugin_schema"`
	}
	if json.Unmarshal(resp.Body, &status) != nil || status.ABI != 2 || status.Schema != 6 {
		t.Fatalf("runtime diagnostics: %s", resp.Body)
	}
}
