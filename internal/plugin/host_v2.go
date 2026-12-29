//go:build !agy_v1_only

package plugin

import (
	"errors"
	"log"

	"github.com/longafterx/cpa-agy-relay/internal/agy"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	wire "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi/v2"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi/v2/pb"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"google.golang.org/protobuf/proto"
)

// One output per stream. agy serializes callbacks, including keepalives, on
// the producer side. Only that producer may wait for the host to activate it.
type v2Output struct {
	chunk     *pb.Message
	length    uint64
	client    wire.HostClient
	started   bool
	closed    bool
	usageSent bool
}

func newV2Output(client wire.HostClient) agy.StreamOutput {
	s := &v2Output{client: client}
	return agy.StreamOutput{
		Emit:           func(id string, payload []byte) error { return s.emit(id, payload, nil) },
		EmitWithUsage:  s.emit,
		Close:          func(id string, err error) { s.close(id, err, nil) },
		CloseWithUsage: s.close,
	}
}

func (s *v2Output) emit(id string, payload []byte, usage []agy.UsageMeasurement) error {
	if s.closed || s.usageSent {
		return wire.ErrExpired
	}
	var err error
	if s.started && len(usage) == 0 && len(payload) > 0 {
		err = s.emitChunk(id, payload)
	} else {
		event := streamEvent[pluginapi.UsageMeasurement]{
			StreamID: id, Payload: payload, UsageMeasurements: v2Usage(usage),
		}
		// An ambiguous terminal acknowledgement must not lead to resubmission at close.
		if len(usage) > 0 {
			s.usageSent = true
		}
		err = s.client.Do(pluginabi.MethodHostStreamEmit, event, nil, !s.started)
	}
	s.started = true
	if err == nil {
		return nil
	}
	var detail *pluginabi.Error
	if errors.Is(err, wire.ErrExpired) || (errors.As(err, &detail) && detail.Code == "stream_closed") {
		s.closed = true
	}
	return err
}

func (s *v2Output) close(id string, err error, usage []agy.UsageMeasurement) {
	if s.closed {
		return
	}
	s.closed = true
	event := streamEvent[pluginapi.UsageMeasurement]{StreamID: id}
	if !s.usageSent {
		event.UsageMeasurements = v2Usage(usage)
	}
	if err != nil {
		event.ErrorDetail = errorDetail(agy.AsError(err))
		event.Error = event.ErrorDetail.Message
	}
	if sendErr := s.client.Do(pluginabi.MethodHostStreamClose, event, nil, !s.started); sendErr != nil {
		log.Printf("%s: ABI v2 stream close failed with %d pending usage measurements", agy.PluginID, len(event.UsageMeasurements))
	}
}

// After activation, ordinary SSE chunks differ only in the payload length.
// Keep a per-stream metadata record without holding any payload bytes.
func (s *v2Output) emitChunk(id string, payload []byte) error {
	if s.chunk == nil {
		ref := &pb.SegmentRef{Index: proto.Uint32(0), Offset: proto.Uint64(0), Length: &s.length}
		s.chunk = &pb.Message{Fields: &pb.Record{Fields: []*pb.Field{
			{Name: proto.String("stream_id"), Value: &pb.Value{Kind: &pb.Value_Text{Text: id}}},
			{Name: proto.String("payload"), Value: &pb.Value{Kind: &pb.Value_Segment{Segment: ref}}},
		}}}
	}
	s.length = uint64(len(payload))
	key, _ := wire.Lookup(wire.Host, pluginabi.MethodHostStreamEmit)
	_, err := s.client.Invoke(key, &wire.Message{Meta: s.chunk, Segments: [][]byte{payload}})
	return err
}
