// The C ABI layout follows the MIT-licensed CLIProxyAPI native plugin examples.
package main

/*
#include <stdint.h>
#include <stdlib.h>
typedef struct { void* ptr; size_t len; } cliproxy_buffer;
typedef int (*host_call_fn)(void*,const char*,const uint8_t*,size_t,cliproxy_buffer*);
typedef void (*host_free_fn)(void*,size_t);
typedef struct { uint32_t abi_version; void* host_ctx; host_call_fn call; host_free_fn free_buffer; } cliproxy_host_api;
typedef int (*plugin_call_fn)(char*,uint8_t*,size_t,cliproxy_buffer*);
typedef void (*plugin_free_fn)(void*,size_t);
typedef void (*plugin_shutdown_fn)(void);
typedef struct { uint32_t abi_version; plugin_call_fn call; plugin_free_fn free_buffer; plugin_shutdown_fn shutdown; } cliproxy_plugin_api;
extern int cpsCall(char*,uint8_t*,size_t,cliproxy_buffer*);
extern void cpsFree(void*,size_t);
extern void cpsShutdown(void);
static cliproxy_host_api saved_host;
static void save_host(cliproxy_host_api* host) { if(host) saved_host=*host; }
static int call_host(const char* m,const uint8_t* r,size_t n,cliproxy_buffer* out) { if(!saved_host.call) return 1; return saved_host.call(saved_host.host_ctx,m,r,n,out); }
static void free_host(void* p,size_t n) { if(saved_host.free_buffer && p) saved_host.free_buffer(p,n); }
*/
import "C"

import (
	"encoding/json"
	"errors"
	"unsafe"

	"github.com/ZijiYu/CPS/internal/plugin"
)

var runtime = plugin.New(hostCall)

type envelope struct {
	OK     bool `json:"ok"`
	Result any  `json:"result,omitempty"`
	Error  any  `json:"error,omitempty"`
}

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, out *C.cliproxy_plugin_api) C.int {
	if host == nil || out == nil || host.abi_version != 1 {
		return 1
	}
	C.save_host(host)
	out.abi_version = 1
	out.call = C.plugin_call_fn(C.cpsCall)
	out.free_buffer = C.plugin_free_fn(C.cpsFree)
	out.shutdown = C.plugin_shutdown_fn(C.cpsShutdown)
	return 0
}

//export cpsCall
func cpsCall(method *C.char, request *C.uint8_t, n C.size_t, out *C.cliproxy_buffer) (code C.int) {
	if out == nil {
		return 1
	}
	out.ptr = nil
	out.len = 0
	name := ""
	if method != nil {
		name = C.GoString(method)
	}
	defer func() {
		if recover() != nil {
			if name == "scheduler.pick" || name == "request.intercept_after" || name == "request.intercept_before" {
				write(out, envelope{OK: true, Result: failClosed(name)})
				code = 0
				return
			}
			write(out, envelope{OK: false, Error: map[string]string{"code": "plugin_error", "message": "internal plugin failure"}})
			code = 1
		}
	}()
	if method == nil {
		return 1
	}
	if n > 32<<20 {
		write(out, envelope{OK: true, Result: failClosed(name)})
		return 0
	}
	var raw []byte
	if n > 0 && request != nil {
		raw = C.GoBytes(unsafe.Pointer(request), C.int(n))
	}
	result, e := runtime.Handle(name, raw)
	if e != nil {
		if name == "scheduler.pick" || name == "request.intercept_after" {
			write(out, envelope{OK: true, Result: failClosed(name)})
			return 0
		}
		write(out, envelope{OK: false, Error: map[string]string{"code": "plugin_error", "message": e.Error()}})
		return 1
	}
	write(out, envelope{OK: true, Result: result})
	return 0
}

func failClosed(method string) any {
	if method == "scheduler.pick" {
		return map[string]any{"Handled": true, "Reject": true, "RejectCode": "local_budget_guard_failure", "RejectReason": "Local budget guard could not verify this request."}
	}
	return map[string]any{"Terminate": true, "StatusCode": 503, "ResponseHeaders": map[string][]string{"Content-Type": {"application/json"}}, "ResponseBody": []byte(`{"error":{"type":"local_budget_guard_failure","message":"Local budget guard could not verify this request."}}`)}
}
func write(out *C.cliproxy_buffer, v any) {
	raw, e := json.Marshal(v)
	if e != nil {
		return
	}
	out.ptr = C.CBytes(raw)
	out.len = C.size_t(len(raw))
}

//export cpsFree
func cpsFree(ptr unsafe.Pointer, n C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
}

//export cpsShutdown
func cpsShutdown() { runtime.Close() }

func hostCall(method string, value any) (json.RawMessage, error) {
	raw, e := json.Marshal(value)
	if e != nil {
		return nil, e
	}
	m := C.CString(method)
	defer C.free(unsafe.Pointer(m))
	data := C.CBytes(raw)
	defer C.free(data)
	var out C.cliproxy_buffer
	code := C.call_host(m, (*C.uint8_t)(data), C.size_t(len(raw)), &out)
	if out.ptr == nil {
		return nil, errors.New("host_callback_unavailable")
	}
	defer C.free_host(out.ptr, out.len)
	if out.len > 32<<20 {
		return nil, errors.New("host_response_too_large")
	}
	var answer struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(C.GoBytes(out.ptr, C.int(out.len)), &answer) != nil || !answer.OK || code != 0 {
		return nil, errors.New("host_callback_failed")
	}
	return answer.Result, nil
}
