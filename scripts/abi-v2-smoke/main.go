//go:build !agy_v1_only && cgo && (linux || darwin)

// Command abi-v2-smoke tests the packaged native entry point in a fresh process.
// The v1 smoke test exercises the same library through the legacy entry point.
package main

/*
#cgo linux LDFLAGS: -ldl
#include <dlfcn.h>
#include <stdlib.h>

static void *entry(const char *path) {
    void *image = dlopen(path, RTLD_NOW | RTLD_LOCAL);
    return image ? dlsym(image, "cliproxy_plugin_init_v2") : NULL;
}
*/
import "C"

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	wire "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi/v2"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi/v2/native"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi/v2/pb"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}

type callback struct {
	StreamID string                       `json:"stream_id"`
	Payload  []byte                       `json:"payload"`
	Usage    []pluginapi.UsageMeasurement `json:"usage_measurements"`
	Error    string                       `json:"error"`
	method   string
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: abi-v2-smoke <plugin-library>")
		os.Exit(2)
	}
	root, err := os.MkdirTemp("", "agy-abi-v2-")
	must(err)
	defer os.RemoveAll(root)
	for _, k := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "APPDATA"} {
		must(os.Setenv(k, root))
	}
	mock := exec.Command("python3", "-B", "-c", "from abi_smoke import make_mock_agy, pathlib, sys; make_mock_agy(pathlib.Path(sys.argv[1]))", root)
	mock.Dir, mock.Stderr = "scripts", os.Stderr
	must(mock.Run())
	path, err := filepath.Abs(os.Args[1])
	must(err)
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	entry := C.entry(name)
	if entry == nil {
		panic("cannot load cliproxy_plugin_init_v2: " + C.GoString(C.dlerror()))
	}

	active := make(chan struct{})
	events := make(chan callback, 32)
	client, err := native.Open(entry, func(frame *wire.Frame) (*wire.Frame, error) {
		message, err := frame.Message()
		if err != nil {
			return nil, err
		}
		if message.GetWaitForActivation() && !frame.Synchronous {
			select {
			case <-active:
			case <-time.After(5 * time.Second):
				return nil, fmt.Errorf("activation timeout")
			}
		}
		select {
		case <-active:
		default:
			return nil, fmt.Errorf("stream callback before activation")
		}
		var event callback
		if err := wire.Decode(frame, &event); err != nil {
			return nil, err
		}
		event.method = frame.Key.Name()
		select {
		case events <- event:
			return nil, nil
		case <-time.After(5 * time.Second):
			return nil, fmt.Errorf("timed out delivering callback")
		}
	})
	must(err)
	defer client.Close()
	if _, err := native.Open(entry, nil); err == nil {
		panic("second initialization replaced a live instance")
	}
	call := func(method string, req, result any) {
		key, ok := wire.Lookup(wire.Plugin, method)
		if !ok || !key.Valid() {
			panic(method)
		}
		frame, err := wire.Encode(key, wire.Request, req)
		must(err)
		defer frame.Expire()
		must(client.Call(frame, func(reply *wire.Frame) error {
			if err := wire.Decode(reply, result); err != nil {
				return err
			}
			if method == pluginabi.MethodExecutorExecuteStream {
				msg, err := reply.Message()
				if err != nil {
					return err
				}
				if msg.GetStreamMode() != pb.StreamMode_ASYNC {
					return fmt.Errorf("expected an asynchronous reply")
				}
			}
			return nil
		}))
	}
	cfg := struct {
		Config []byte `json:"config_yaml"`
		Schema uint32 `json:"schema_version"`
	}{[]byte(fmt.Sprintf("binary_path: %q\ndata_dir: %q\n", filepath.Join(root, "agy"), filepath.Join(root, "runtime"))), pluginabi.SchemaVersion}
	var registration struct {
		Schema   uint32             `json:"schema_version"`
		Metadata pluginapi.Metadata `json:"metadata"`
	}
	call(pluginabi.MethodPluginRegister, cfg, &registration)
	if registration.Schema != 6 || registration.Metadata.Name != "AgyRelay" {
		panic("invalid registration")
	}
	body := []byte(`{"model":"agy-relay/mock-model","input":"hello"}`)
	req := pluginapi.ExecutorRequest{Model: "agy-relay/mock-model", Payload: body}
	var resp pluginapi.ExecutorResponse
	call(pluginabi.MethodExecutorExecute, req, &resp)
	var answer struct {
		ID string `json:"conversation_id"`
	}
	must(json.Unmarshal(resp.Payload, &answer))
	if answer.ID == "" || !bytes.Contains(resp.Payload, []byte("mock response")) || len(resp.UsageMeasurements) == 0 {
		panic("missing response, conversation ID or usage")
	}

	// A failed hot replacement makes CPA reconfigure the drained original.
	call(pluginabi.MethodPluginQuiesce, struct{}{}, &struct{}{})
	call(pluginabi.MethodPluginReconfigure, cfg, &registration)
	req.Payload = []byte(fmt.Sprintf(`{"model":"agy-relay/mock-model","input":"next turn","conversation_id":%q,"stream":true}`, answer.ID))
	req.Stream = true
	stream := struct {
		pluginapi.ExecutorRequest
		ID string `json:"stream_id"`
	}{req, "smoke"}
	var out struct {
		Headers map[string][]string             `json:"headers"`
		Chunks  []pluginapi.ExecutorStreamChunk `json:"chunks"`
	}
	call(pluginabi.MethodExecutorExecuteStream, stream, &out)
	clear(req.Payload) // An async consumer must hold its own copy.
	if len(out.Chunks) != 0 || len(out.Headers["Content-Type"]) == 0 {
		panic("invalid async stream response")
	}
	close(active)
	timeout := time.After(15 * time.Second)
	var delta, terminal bool
	for {
		select {
		case <-timeout:
			panic("stream did not close")
		case e := <-events:
			if e.StreamID != "smoke" || e.Error != "" {
				panic(fmt.Sprintf("invalid callback: %+v", e))
			}
			switch e.method {
			case pluginabi.MethodHostStreamClose:
				if !delta || !terminal || len(e.Usage) != 0 {
					panic("incomplete stream or duplicate usage")
				}
				fmt.Println("ABI v2 smoke test passed: registration, execution, recovery and signed SSE continuation")
				return
			case pluginabi.MethodHostStreamEmit:
				if terminal {
					panic("emission after terminal event")
				}
				delta = delta || bytes.Contains(e.Payload, []byte(`"delta":"mock response"`))
				terminal = bytes.Contains(e.Payload, []byte("event: response.completed"))
				if terminal != (len(e.Usage) > 0) {
					panic("usage missing or on non-terminal frame")
				}
			default:
				panic(e.method)
			}
		}
	}
}
