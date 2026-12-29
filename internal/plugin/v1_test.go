package plugin

import (
	"encoding/json"
	"testing"

	"github.com/longafterx/cpa-agy-relay/internal/agy"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

func dispatchV1(t *testing.T, method *string, input []byte) pluginabi.Envelope {
	t.Helper()
	raw, ok := Dispatch(method, input, nil)
	var env pluginabi.Envelope
	if err := json.Unmarshal(raw, &env); err != nil || env.OK != ok || ok != (env.Error == nil) {
		t.Fatalf("invalid v1 envelope %q (ok=%v, err=%v)", raw, ok, err)
	}
	return env
}

func TestV1MissingInput(t *testing.T) {
	empty := ""
	if got := dispatchV1(t, nil, nil); got.OK || got.Error.Code != "invalid_method" {
		t.Fatalf("null method: %+v", got)
	}
	if got := dispatchV1(t, &empty, nil); got.OK || got.Error.Code != "unknown_method" {
		t.Fatalf("unknown method: %+v", got)
	}
	method := pluginabi.MethodModelStatic
	if got := dispatchV1(t, &method, nil); !got.OK {
		t.Fatal(got.Error)
	}
	method = pluginabi.MethodExecutorExecute
	if got := dispatchV1(t, &method, nil); got.OK || got.Error.Code != "invalid_request" {
		t.Fatalf("missing request: %+v", got)
	}
}

func TestV1SchemaAndFailedReconfigure(t *testing.T) {
	setupUsage(t)
	method := pluginabi.MethodPluginRegister
	for _, in := range []string{"", `{}`, `{"schema_version":0}`, `{"schema_version":6}`, `{"schema_version":16}`} {
		env := dispatchV1(t, &method, []byte(in))
		var r registration
		if !env.OK || json.Unmarshal(env.Result, &r) != nil || r.SchemaVersion != 6 {
			t.Fatalf("registration %q: schema=%d, err=%v", in, r.SchemaVersion, env.Error)
		}
	}
	method = pluginabi.MethodPluginReconfigure
	lowSchema, err := json.Marshal(lifecycleRequest{SchemaVersion: 5, ConfigYAML: []byte("sandbox: true")})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ input, code string }{
		{string(lowSchema), "unsupported_schema"},
		{`{"schema_version":-1}`, "invalid_config"},
		{`{"config_yaml":false}`, "invalid_config"},
	} {
		before := agy.CurrentConfig()
		got := dispatchV1(t, &method, []byte(tc.input))
		if got.OK || got.Error.Code != tc.code || got.Error.HTTPStatus != 400 || agy.CurrentConfig().Sandbox != before.Sandbox {
			t.Fatalf("invalid reconfigure %s: %+v", tc.input, got)
		}
	}
}
