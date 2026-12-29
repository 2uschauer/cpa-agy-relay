//go:build !agy_v1_only

package plugin

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/longafterx/cpa-agy-relay/internal/agy"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	wire "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi/v2"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Use the SDK's real client after the originating call and its buffers expire.
func outputV2(t testing.TB, invoke wire.InvokeFunc) agy.StreamOutput {
	t.Helper()
	f := requestV2(t, "executor.execute_stream", struct{}{})
	var output agy.StreamOutput
	_, err := wire.Handle(f, invoke, func(call *wire.Call) (*wire.Result, error) {
		output = newV2Output(call.HostClient())
		return nil, nil
	})
	f.Expire()
	if err != nil {
		t.Fatal(err)
	}
	return output
}

type recordedCallback struct {
	method string
	wait   bool
	streamEvent[pluginapi.UsageMeasurement]
}

func recordV2(events *[]recordedCallback, failure error) wire.InvokeFunc {
	return func(f *wire.Frame, consume func(*wire.Frame) error) error {
		msg, err := f.Message()
		if err != nil {
			return err
		}
		e := recordedCallback{method: f.Key.Name(), wait: msg.GetWaitForActivation()}
		if err := wire.Decode(f, &e.streamEvent); err != nil {
			return err
		}
		*events = append(*events, e)
		if failure == nil || e.method == pluginabi.MethodHostStreamClose {
			return nil
		}
		if errors.Is(failure, wire.ErrExpired) {
			return failure
		}
		reply, err := wire.Encode(f.Key, wire.Failure, failure)
		if err != nil {
			return err
		}
		return consume(reply)
	}
}

func TestV2StreamIsolationAndUsage(t *testing.T) {
	var wg sync.WaitGroup
	for i := range 8 {
		var got []recordedCallback
		out := outputV2(t, recordV2(&got, nil))
		id := fmt.Sprintf("stream-%d", i)
		wg.Go(func() {
			usage := []agy.UsageMeasurement{{Name: "first", Value: 0, Unit: "ms"}, {Name: "second", Value: 17, Unit: "calls"}}
			sizes := []int{17, 512, 8, 64 << 10, 3}
			for n, size := range sizes {
				payload := bytes.Repeat([]byte{byte(i)}, size)
				if err := out.Emit(id, payload); err != nil {
					t.Errorf("%s emit: %v", id, err)
					return
				}
				if len(got) != n+1 || got[n].method != "host.stream.emit" ||
					got[n].StreamID != id || got[n].wait != (n == 0) ||
					!bytes.Equal(got[n].Payload, payload) || len(got[n].UsageMeasurements) > 0 {
					t.Errorf("wrong stream, payload or activation for %s frame %d", id, n)
					return
				}
				clear(payload)
			}
			if err := out.EmitWithUsage(id, []byte("done"), usage); err != nil {
				t.Error(err)
				return
			}
			out.CloseWithUsage(id, nil, usage)
			out.Close(id, nil)
			if err := out.Emit(id, []byte("late")); !errors.Is(err, wire.ErrExpired) || len(got) != len(sizes)+2 {
				t.Errorf("callback after close: %d events, err=%v", len(got), err)
				return
			}
			last, closeEvent := got[len(got)-2], got[len(got)-1]
			m := last.UsageMeasurements
			if last.wait || last.method != "host.stream.emit" || len(m) != 2 ||
				m[0].Value == nil || *m[0].Value != 0 || m[1].Value == nil || *m[1].Value != 17 || m[1].Name != "second" || m[0].Unit != "ms" {
				t.Errorf("bad measurements: %+v", m)
			}
			if closeEvent.method != "host.stream.close" || closeEvent.wait || closeEvent.StreamID != id || len(closeEvent.UsageMeasurements) > 0 {
				t.Errorf("bad final close: %+v", closeEvent)
			}
		})
	}
	wg.Wait()
}

func TestV2CloseBeforeFirstChunk(t *testing.T) {
	for _, failure := range []*agy.Error{
		{Code: "agy_quota_exhausted", Message: "exhausted", HTTPStatus: 429, Retryable: true, RetryAfterSeconds: 17},
		{Code: agy.CodeRequestScoped, Message: "busy", HTTPStatus: 503},
		{Code: "model_not_found", Message: "model unavailable", HTTPStatus: 404},
	} {
		var events []recordedCallback
		output := outputV2(t, recordV2(&events, nil))
		output.CloseWithUsage("empty", failure, []agy.UsageMeasurement{{Name: "attempts", Value: 1}})
		output.Close("empty", failure)
		if len(events) != 1 || !events[0].wait || events[0].method != "host.stream.close" || len(events[0].UsageMeasurements) != 1 {
			t.Fatalf("missing close or usage: %+v", events)
		}
		e := events[0].ErrorDetail
		if e == nil || e.Code != failure.Code || e.CredentialScoped || e.HTTPStatus != failure.HTTPStatus ||
			e.RetryAfterSeconds != failure.RetryAfterSeconds || e.Retryable != failure.Retryable || events[0].Error != failure.Message {
			t.Fatalf("wrong error detail: %+v", e)
		}
	}
}

func TestV2ClosedDuringChunk(t *testing.T) {
	var events []recordedCallback
	out := outputV2(t, func(f *wire.Frame, consume func(*wire.Frame) error) error {
		var failure error
		if len(events) == 2 {
			failure = pluginabi.NewError("stream_closed", "disconnected")
		}
		return recordV2(&events, failure)(f, consume)
	})
	for _, part := range []string{"first", "next"} {
		if err := out.Emit("stream", []byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if err := out.Emit("stream", []byte("rejected")); err == nil {
		t.Fatal("lost host rejection")
	}
	out.Close("stream", nil)
	if len(events) != 3 || events[2].wait || events[2].method != "host.stream.emit" {
		t.Fatal("host called after disconnect")
	}
}

func TestV2RejectedCallback(t *testing.T) {
	for _, failure := range []error{wire.ErrExpired, pluginabi.NewError("stream_closed", "closed"), pluginabi.NewError("host_call_failed", "lost acknowledgement")} {
		t.Run(failure.Error(), func(t *testing.T) {
			var events []recordedCallback
			output := outputV2(t, recordV2(&events, failure))
			usage := []agy.UsageMeasurement{{Name: "credits", Value: 1}}
			err := output.EmitWithUsage("test", []byte("done"), usage)
			if err == nil {
				t.Fatal("callback failure lost")
			}
			output.CloseWithUsage("test", err, usage)
			output.Close("test", err)
			if d, ok := failure.(*pluginabi.Error); ok && d.Code == "host_call_failed" {
				if len(events) != 2 || len(events[1].UsageMeasurements) > 0 || events[1].wait {
					t.Fatalf("ambiguous usage resubmitted: %+v", events)
				}
			} else if len(events) != 1 {
				t.Fatalf("expired host called again: %+v", events)
			}
		})
	}
}

func TestV2ExecutorOwnsRequestBytes(t *testing.T) {
	input := struct {
		pluginapi.ExecutorRequest
		ID       string `json:"stream_id"`
		Callback string `json:"host_callback_id"`
	}{
		pluginapi.ExecutorRequest{
			AuthID: "account", AuthProvider: agy.ProviderID, AuthMetadata: map[string]any{"label": "demo"},
			Model: "agy-relay/model", Format: "responses", SourceFormat: "codex", Alt: "alt", Stream: true,
			Headers: http.Header{"X-Test": {"one", "two"}}, Payload: bytes.Repeat([]byte("p"), 256<<10), OriginalRequest: []byte("original"),
			Metadata: map[string]any{"binary": []byte("data"), "integer": int64(7), "number": float64(2.5)},
		}, "stream", "callback",
	}
	req := requestV2(t, "executor.execute_stream", input)
	var owned agy.Request
	_, err := wire.Handle(req, nil, func(c *wire.Call) (*wire.Result, error) { return nil, c.Decode(&owned) })
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range req.Segments {
		clear(b)
	}
	req.Expire()
	binary, _ := owned.Metadata["binary"].([]byte)
	if !bytes.Equal(owned.Payload, bytes.Repeat([]byte("p"), 256<<10)) || string(owned.OriginalRequest) != "original" || string(binary) != "data" {
		t.Fatal("executor retained borrowed segments")
	}
	if owned.AuthID != "account" || owned.AuthProvider != agy.ProviderID || owned.AuthMetadata["label"] != "demo" ||
		owned.Model != input.Model || owned.Format != "responses" || owned.SourceFormat != "codex" || owned.Alt != "alt" || !owned.Stream ||
		len(owned.Headers.Values("X-Test")) != 2 || owned.StreamID != "stream" || owned.HostCallbackID != "callback" ||
		owned.Metadata["integer"] != int64(7) || owned.Metadata["number"] != 2.5 {
		t.Fatal("executor lost routing metadata")
	}
}

func BenchmarkStreamEmitV2(b *testing.B) {
	out := outputV2(b, func(*wire.Frame, func(*wire.Frame) error) error { return nil })
	payload := make([]byte, 200)
	b.ReportAllocs()
	for b.Loop() {
		if err := out.Emit("stream-12", payload); err != nil {
			b.Fatal(err)
		}
	}
}
