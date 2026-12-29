package plugin

import (
	"encoding/json"

	"github.com/longafterx/cpa-agy-relay/internal/agy"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// Dispatch preserves the ABI distinction between a null method and an unknown method.
func Dispatch(method *string, request []byte, host HostCall) ([]byte, bool) {
	if method == nil {
		return mustErrorEnvelope(&agy.Error{Code: "invalid_method", Message: "method is required", HTTPStatus: 400}), false
	}
	raw, err := handleMethod(*method, request, host)
	if err != nil {
		return mustErrorEnvelope(agy.AsError(err)), false
	}
	return raw, true
}

func handleMethod(method string, request []byte, host HostCall) ([]byte, error) {
	// v2 reserves this method ID. Its native shutdown callback owns final cleanup.
	if method == pluginabi.MethodPluginShutdown {
		agy.Retire()
		return okEnvelope(struct{}{})
	}
	call := invocation{
		abi:    pluginabi.ABIVersion,
		empty:  len(request) == 0,
		decode: func(dst any) error { return json.Unmarshal(request, dst) },
	}
	if method == pluginabi.MethodExecutorExecuteStream {
		call.output = agy.StreamOutput{
			Emit: host.emitChunk, EmitWithUsage: host.emitWithUsage,
			Close: host.closeStream, CloseWithUsage: host.closeWithUsage,
		}
	}
	result, err := dispatch(method, call)
	if err != nil {
		return nil, err
	}
	return okEnvelope(result)
}

func okEnvelope(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(pluginabi.Envelope{OK: true, Result: raw})
}

func mustErrorEnvelope(pe *agy.Error) []byte {
	raw, _ := json.Marshal(pluginabi.Envelope{OK: false, Error: errorDetail(pe)})
	return raw
}
