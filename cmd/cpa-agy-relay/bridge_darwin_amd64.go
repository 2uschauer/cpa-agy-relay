package main

/*
// Give the generated cgo wrappers private names. The public entry points in
// bridge_darwin_amd64.c switch threads before entering either Go runtime.
#cgo CFLAGS: -Dcliproxy_plugin_init=agy_init_v1
#cgo !agy_v1_only CFLAGS: -Dcliproxy_plugin_init_v2=agy_init_v2
*/
import "C"
