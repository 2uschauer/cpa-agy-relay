//go:build !agy_v1_only

package plugin

import (
	"github.com/longafterx/cpa-agy-relay/internal/agy"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	wire "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi/v2"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi/v2/pb"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// DispatchV2 owns decoded bytes before the native call returns. Only the
// instance-bound host client and the owned request can reach StartStream.
func DispatchV2(call *wire.Call) (*wire.Result, error) {
	method := call.Method()
	in := invocation{abi: 2, decode: call.Decode}
	if method == pluginabi.MethodExecutorExecuteStream {
		in.output = newV2Output(call.HostClient())
	}
	data, err := dispatch(method, in)
	if err != nil {
		return nil, errorDetail(agy.AsError(err))
	}
	switch r := data.(type) {
	case agy.Response:
		return &wire.Result{Data: pluginapi.ExecutorResponse{
			Payload: r.Payload, Headers: r.Headers, Metadata: r.Metadata,
			UsageMeasurements: v2Usage(r.UsageMeasurements),
		}}, nil
	case agy.StreamResponse:
		// CPA activates the stream only after it accepts this reply. No inline chunks.
		return &wire.Result{Data: agy.StreamResponse{Headers: r.Headers}, Mode: pb.StreamMode_ASYNC}, nil
	default:
		return &wire.Result{Data: data}, nil
	}
}

func v2Usage(values []agy.UsageMeasurement) []pluginapi.UsageMeasurement {
	if len(values) == 0 {
		return nil
	}
	out := make([]pluginapi.UsageMeasurement, len(values))
	for i, m := range values {
		// The wire format distinguishes integers from floats and absent values from zero.
		value := float64(m.Value)
		out[i] = pluginapi.UsageMeasurement{Name: m.Name, Unit: m.Unit, Value: &value}
	}
	return out
}
