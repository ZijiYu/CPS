// This library exists only for the optional real-host test. It maps synthetic
// fixture files to loopback Claude-compatible endpoints, without provider OAuth.
package main

/*
#include <stdint.h>
#include <stdlib.h>
typedef struct {void* ptr; size_t len;} buffer;
typedef int (*call_fn)(char*,uint8_t*,size_t,buffer*);
typedef void (*free_fn)(void*,size_t);
typedef void (*shutdown_fn)(void);
typedef struct {uint32_t abi_version; call_fn call; free_fn free_buffer; shutdown_fn shutdown;} plugin_api;
extern int fixtureCall(char*,uint8_t*,size_t,buffer*);
extern void fixtureFree(void*,size_t);
extern void fixtureShutdown(void);
*/
import "C"

import (
	"encoding/json"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(_ unsafe.Pointer, out *C.plugin_api) C.int {
	out.abi_version = 1
	out.call = C.call_fn(C.fixtureCall)
	out.free_buffer = C.free_fn(C.fixtureFree)
	out.shutdown = C.shutdown_fn(C.fixtureShutdown)
	return 0
}

//export fixtureCall
func fixtureCall(method *C.char, request *C.uint8_t, n C.size_t, out *C.buffer) C.int {
	var result any = map[string]any{}
	switch C.GoString(method) {
	case "plugin.register", "plugin.reconfigure":
		result = map[string]any{"schema_version": 6, "metadata": pluginapi.Metadata{Name: "cps-test-auth", Version: "0.0.0", Author: "ZijiYu", GitHubRepository: "https://github.com/ZijiYu/CPS"}, "capabilities": map[string]bool{"auth_provider": true}}
	case "auth.identifier":
		result = map[string]string{"identifier": "cps-local-fixture"}
	case "auth.parse":
		var req pluginapi.AuthParseRequest
		_ = json.Unmarshal(C.GoBytes(unsafe.Pointer(request), C.int(n)), &req)
		var metadata map[string]any
		_ = json.Unmarshal(req.RawJSON, &metadata)
		base, _ := metadata["base_url"].(string)
		apiKey, _ := metadata["fixture_api_key"].(string)
		if apiKey == "" {
			apiKey = "local-fixture-key"
		}
		result = pluginapi.AuthParseResponse{Handled: true, Auth: pluginapi.AuthData{ID: req.FileName, FileName: req.FileName, Provider: "claude", StorageJSON: req.RawJSON, Metadata: metadata, Attributes: map[string]string{"api_key": apiKey, "base_url": base}}}
	}
	raw, _ := json.Marshal(map[string]any{"ok": true, "result": result})
	out.ptr = C.CBytes(raw)
	out.len = C.size_t(len(raw))
	return 0
}

//export fixtureFree
func fixtureFree(ptr unsafe.Pointer, _ C.size_t) { C.free(ptr) }

//export fixtureShutdown
func fixtureShutdown() {}
