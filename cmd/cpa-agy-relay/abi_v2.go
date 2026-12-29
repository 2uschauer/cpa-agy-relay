//go:build !agy_v1_only

package main

/*
#include <stdint.h>
*/
import "C"

import (
	"unsafe"

	"github.com/longafterx/cpa-agy-relay/internal/plugin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi/v2/native"
)

//export cliproxy_plugin_init_v2
func cliproxy_plugin_init_v2(host, out unsafe.Pointer) C.int32_t {
	if !initialized.CompareAndSwap(false, true) {
		return 1
	}
	rc := native.Init(host, out, plugin.DispatchV2, plugin.Shutdown)
	if rc != 0 {
		initialized.Store(false)
	}
	return C.int32_t(rc)
}
