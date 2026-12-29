package plugin

import (
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"github.com/longafterx/cpa-agy-relay/internal/agy"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

func errorDetail(e *agy.Error) *pluginabi.Error {
	return &pluginabi.Error{
		Code:              e.Code,
		Message:           e.Message,
		Retryable:         e.Retryable,
		HTTPStatus:        e.HTTPStatus,
		RetryAfterSeconds: e.RetryAfterSeconds,
	}
}

// The two ABIs carry the same stream fields with different numeric encodings.
type streamEvent[M any] struct {
	StreamID          string           `json:"stream_id"`
	Payload           []byte           `json:"payload,omitempty"`
	Error             string           `json:"error,omitempty"`
	ErrorDetail       *pluginabi.Error `json:"error_detail,omitempty"`
	UsageMeasurements []M              `json:"usage_measurements,omitempty"`
}

// HostCall exchanges an encoded request and response with the CPA host.
type HostCall func(method string, request []byte) (response []byte, status int, err error)

func (host HostCall) send(method string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal host callback %s: %w", method, err)
	}
	if host == nil {
		return fmt.Errorf("host callback %s is unavailable", method)
	}
	rawResponse, callCode, err := host(method, raw)
	if err != nil {
		return err
	}
	if len(rawResponse) == 0 {
		return fmt.Errorf("host callback %s returned no response, code=%d", method, callCode)
	}

	var env pluginabi.Envelope
	if err := json.Unmarshal(rawResponse, &env); err != nil {
		return fmt.Errorf("decode host callback %s: %w", method, err)
	}
	if !env.OK {
		if env.Error != nil {
			return fmt.Errorf("%s: %s", env.Error.Code, env.Error.Message)
		}
		return fmt.Errorf("host callback %s failed", method)
	}
	if callCode != 0 {
		return fmt.Errorf("host callback %s returned code=%d", method, callCode)
	}
	return nil
}

func (host HostCall) emitChunk(streamID string, payload []byte) error {
	return host.emitWithUsage(streamID, payload, nil)
}

func (host HostCall) emitWithUsage(streamID string, payload []byte, usage []agy.UsageMeasurement) error {
	if strings.TrimSpace(streamID) == "" {
		return fmt.Errorf("plugin stream id is required")
	}
	return host.send(pluginabi.MethodHostStreamEmit, streamEvent[agy.UsageMeasurement]{StreamID: streamID, Payload: payload, UsageMeasurements: usage})
}

// closeStream ends a plugin stream; a non-nil err is reported with its status, code and retry-after.
func (host HostCall) closeStream(streamID string, err error) {
	host.closeWithUsage(streamID, err, nil)
}

func (host HostCall) closeWithUsage(streamID string, err error, usage []agy.UsageMeasurement) {
	if strings.TrimSpace(streamID) == "" {
		return
	}
	req := streamEvent[agy.UsageMeasurement]{StreamID: streamID, UsageMeasurements: usage}
	if err != nil {
		pe := agy.AsError(err)
		req.Error = strings.TrimSpace(pe.Message)
		req.ErrorDetail = errorDetail(pe)
	}
	if sendErr := host.send(pluginabi.MethodHostStreamClose, req); sendErr != nil && len(usage) > 0 {
		log.Printf("%s: stream close failed with %d pending usage measurements", agy.PluginID, len(usage))
	}
}
