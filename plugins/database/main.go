//go:build cgo && nativeext_plugin

package main

/*
#include "nsgo_nativeext.h"
#include <stdlib.h>
#include <string.h>

static nsgo_nativeext_status_t call_invoke_host(
	const nsgo_nativeext_host_v1 *h,
	nsgo_nativeext_invoke_v1 *req
) {
	return h->invoke_host(h->host_handle, req);
}

#ifdef _WIN32
#define DATABASE_GO_EXPORT __declspec(dllexport)
#else
#define DATABASE_GO_EXPORT
#endif

extern DATABASE_GO_EXPORT nsgo_nativeext_status_t go_init(
	nsgo_nativeext_host_v1 *host,
	nsgo_nativeext_bytes_v1 *config,
	nsgo_nativeext_handle_t *out_instance
);
extern DATABASE_GO_EXPORT nsgo_nativeext_status_t go_activate(nsgo_nativeext_handle_t instance);
extern DATABASE_GO_EXPORT nsgo_nativeext_status_t go_deactivate(nsgo_nativeext_handle_t instance);
extern DATABASE_GO_EXPORT nsgo_nativeext_status_t go_destroy(nsgo_nativeext_handle_t instance);
extern DATABASE_GO_EXPORT nsgo_nativeext_status_t go_handler(
	nsgo_nativeext_handle_t instance,
	nsgo_nativeext_handle_t handle,
	nsgo_nativeext_bytes_v1 *input,
	nsgo_nativeext_buffer_v1 *output,
	uintptr_t user_data
);

static nsgo_nativeext_status_t wrap_init(
	const nsgo_nativeext_host_v1 *host,
	const nsgo_nativeext_bytes_v1 *config,
	nsgo_nativeext_handle_t *out_instance
) {
	return go_init((nsgo_nativeext_host_v1 *)host, (nsgo_nativeext_bytes_v1 *)config, out_instance);
}

static nsgo_nativeext_status_t wrap_handler(
	nsgo_nativeext_handle_t instance,
	nsgo_nativeext_handle_t handle,
	const nsgo_nativeext_bytes_v1 *input,
	nsgo_nativeext_buffer_v1 *output,
	uintptr_t user_data
) {
	return go_handler(instance, handle, (nsgo_nativeext_bytes_v1 *)input, output, user_data);
}

static nsgo_nativeext_handler_fn get_handler_fn(void) {
	return wrap_handler;
}

static void fill_descriptor(
	nsgo_nativeext_descriptor_v1 *out,
	const char *id,
	const char *name,
	const char *version
) {
	out->struct_size = (uint32_t)sizeof(*out);
	out->abi_major = NSGO_NATIVEEXT_ABI_MAJOR;
	out->abi_minor = NSGO_NATIVEEXT_ABI_MINOR;
	out->flags = NSGO_NATIVEEXT_FLAG_NONE; // Go c-shared embeds runtime -> resident
	out->required_capabilities = NSGO_NATIVEEXT_CAP_HOST_SERVICE;
	out->optional_capabilities = NSGO_NATIVEEXT_CAP_LOG;
	out->id.ptr = (const uint8_t *)id;
	out->id.len = (uint64_t)strlen(id);
	out->name.ptr = (const uint8_t *)name;
	out->name.len = (uint64_t)strlen(name);
	out->version.ptr = (const uint8_t *)version;
	out->version.len = (uint64_t)strlen(version);
	out->initialize = wrap_init;
	out->activate = go_activate;
	out->deactivate = go_deactivate;
	out->destroy = go_destroy;
	out->invoke = NULL;
}
*/
import "C"

import (
	"encoding/json"
	"fmt"
	"sync"
	"unsafe"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
)

const (
	initialInvokeBufCap = 16384
	maxInvokeBufCap     = 32 << 20 // 32 MiB safety cap
)

type callbackEntry struct {
	handler         pluginapi.CallbackHandler
	oneShot         bool
	isModal         bool
	modalID         string
	keepOpenButtons map[string]bool
}

var (
	pluginMu     sync.Mutex
	hostTable    C.nsgo_nativeext_host_v1
	hostReady    bool
	ctrl         *databaseController
	callbacks            = map[uintptr]callbackEntry{}
	modalCBByID          = map[string]uintptr{}
	nextCallback uintptr = 1

	cPluginID      = C.CString(databasePluginID)
	cPluginName    = C.CString(databasePluginName)
	cPluginVersion = C.CString(databasePluginVersion)
)

type cHostCaller struct{}

func buildCallbackEntry(service, method string, payload []byte, cb pluginapi.CallbackHandler) callbackEntry {
	entry := callbackEntry{handler: cb}
	if service == pluginapi.ServiceUI {
		switch method {
		case pluginapi.MethodUIPickFiles, pluginapi.MethodUIChooseSaveDestination:
			entry.oneShot = true
		case pluginapi.MethodUIShowModalDialog:
			entry.isModal = true
			var req pluginapi.ShowModalDialogRequest
			if err := json.Unmarshal(payload, &req); err == nil {
				entry.modalID = req.ID
				if len(req.Buttons) > 0 {
					entry.keepOpenButtons = make(map[string]bool, len(req.Buttons))
					for _, b := range req.Buttons {
						if b.KeepOpen {
							entry.keepOpenButtons[b.ID] = true
						}
					}
				}
			}
		}
	}
	return entry
}

func (cHostCaller) InvokeHost(service, method string, payload []byte, cb pluginapi.CallbackHandler) (pluginapi.Handle, []byte, error) {
	pluginMu.Lock()
	ht := hostTable
	ready := hostReady
	pluginMu.Unlock()
	if !ready {
		return 0, nil, fmt.Errorf("invoke_host %s.%s failed: host not initialized", service, method)
	}

	cSvc := C.CBytes([]byte(service))
	defer C.free(cSvc)
	cMeth := C.CBytes([]byte(method))
	defer C.free(cMeth)
	var cPay unsafe.Pointer
	if len(payload) > 0 {
		cPay = C.CBytes(payload)
		defer C.free(cPay)
	}

	// Evict any stored modal callback when programmatically closing a modal dialog.
	if service == pluginapi.ServiceUI && method == pluginapi.MethodUICloseModalDialog && len(payload) > 0 {
		var closeReq pluginapi.CloseModalDialogRequest
		if err := json.Unmarshal(payload, &closeReq); err == nil && closeReq.ID != "" {
			pluginMu.Lock()
			if oldID, ok := modalCBByID[closeReq.ID]; ok {
				delete(callbacks, oldID)
				delete(modalCBByID, closeReq.ID)
			}
			pluginMu.Unlock()
		}
	}

	var cbID uintptr
	var entry callbackEntry
	if cb != nil {
		entry = buildCallbackEntry(service, method, payload, cb)
		pluginMu.Lock()
		cbID = nextCallback
		nextCallback++
		callbacks[cbID] = entry
		if entry.isModal && entry.modalID != "" {
			if prevID, exists := modalCBByID[entry.modalID]; exists {
				delete(callbacks, prevID)
			}
			modalCBByID[entry.modalID] = cbID
		}
		pluginMu.Unlock()
	}
	cleanupCallback := func() {
		if cb != nil {
			pluginMu.Lock()
			delete(callbacks, cbID)
			if entry.isModal && entry.modalID != "" && modalCBByID[entry.modalID] == cbID {
				delete(modalCBByID, entry.modalID)
			}
			pluginMu.Unlock()
		}
	}

	bufCap := uint64(initialInvokeBufCap)
	for attempt := 0; attempt < 2; attempt++ {
		cOutBuf := C.malloc(C.size_t(bufCap))
		cOut := (*C.nsgo_nativeext_buffer_v1)(C.calloc(1, C.size_t(unsafe.Sizeof(C.nsgo_nativeext_buffer_v1{}))))
		cOut.ptr = (*C.uint8_t)(cOutBuf)
		cOut.cap = C.uint64_t(bufCap)

		var req C.nsgo_nativeext_invoke_v1
		req.struct_size = C.uint32_t(unsafe.Sizeof(req))
		req.service = C.nsgo_nativeext_bytes_v1{ptr: (*C.uint8_t)(cSvc), len: C.uint64_t(len(service))}
		req.method = C.nsgo_nativeext_bytes_v1{ptr: (*C.uint8_t)(cMeth), len: C.uint64_t(len(method))}
		if cPay != nil {
			req.payload = C.nsgo_nativeext_bytes_v1{ptr: (*C.uint8_t)(cPay), len: C.uint64_t(len(payload))}
		}
		req.output = cOut
		if cb != nil {
			req.callback = C.get_handler_fn()
			req.user_data = C.uintptr_t(cbID)
		}

		st := C.call_invoke_host(&ht, &req)
		needed := uint64(cOut.len)
		if st == C.NSGO_NATIVEEXT_OK {
			var outCopy []byte
			if needed > 0 {
				outCopy = C.GoBytes(cOutBuf, C.int(needed))
			}
			C.free(unsafe.Pointer(cOut))
			C.free(cOutBuf)
			return pluginapi.Handle(req.out_handle), outCopy, nil
		}
		C.free(unsafe.Pointer(cOut))
		C.free(cOutBuf)

		if st == C.NSGO_NATIVEEXT_ERR_BUFFER_TOO_SMALL && needed > bufCap && needed <= maxInvokeBufCap {
			bufCap = needed
			continue
		}
		cleanupCallback()
		return 0, nil, fmt.Errorf("invoke_host %s.%s failed: status %d", service, method, int(st))
	}
	cleanupCallback()
	return 0, nil, fmt.Errorf("invoke_host %s.%s exceeded buffer retry", service, method)
}

func clearCallbacksLocked() {
	clear(callbacks)
	clear(modalCBByID)
}

//export go_init
func go_init(host *C.nsgo_nativeext_host_v1, config *C.nsgo_nativeext_bytes_v1, outInstance *C.nsgo_nativeext_handle_t) C.nsgo_nativeext_status_t {
	if host == nil || outInstance == nil {
		return C.NSGO_NATIVEEXT_ERR_INVALID_ARG
	}

	var initCfg pluginapi.InitConfig
	if config != nil && config.ptr != nil && config.len > 0 {
		raw := C.GoBytes(unsafe.Pointer(config.ptr), C.int(config.len))
		_ = json.Unmarshal(raw, &initCfg)
	}

	newCtrl := newDatabaseController(pluginapi.NewClient(cHostCaller{}), initCfg)
	pluginMu.Lock()
	hostTable = *host
	hostReady = true
	ctrl = newCtrl
	clearCallbacksLocked()
	pluginMu.Unlock()

	*outInstance = 1
	return C.NSGO_NATIVEEXT_OK
}

//export go_activate
func go_activate(instance C.nsgo_nativeext_handle_t) C.nsgo_nativeext_status_t {
	_ = instance
	pluginMu.Lock()
	c := ctrl
	pluginMu.Unlock()
	if c == nil {
		return C.NSGO_NATIVEEXT_ERR_INVALID_STATE
	}
	if err := c.activate(); err != nil {
		return C.NSGO_NATIVEEXT_ERR_EXTENSION
	}
	return C.NSGO_NATIVEEXT_OK
}

//export go_deactivate
func go_deactivate(instance C.nsgo_nativeext_handle_t) C.nsgo_nativeext_status_t {
	_ = instance
	pluginMu.Lock()
	c := ctrl
	pluginMu.Unlock()
	if c != nil {
		c.deactivate()
	}
	pluginMu.Lock()
	clearCallbacksLocked()
	pluginMu.Unlock()
	return C.NSGO_NATIVEEXT_OK
}

//export go_destroy
func go_destroy(instance C.nsgo_nativeext_handle_t) C.nsgo_nativeext_status_t {
	_ = instance
	pluginMu.Lock()
	c := ctrl
	ctrl = nil
	hostReady = false
	clearCallbacksLocked()
	pluginMu.Unlock()
	if c != nil {
		c.deactivate()
	}
	return C.NSGO_NATIVEEXT_OK
}

//export go_handler
func go_handler(instance C.nsgo_nativeext_handle_t, resHandle C.nsgo_nativeext_handle_t, input *C.nsgo_nativeext_bytes_v1, output *C.nsgo_nativeext_buffer_v1, userData C.uintptr_t) C.nsgo_nativeext_status_t {
	_, _ = instance, resHandle
	cbID := uintptr(userData)

	var inBytes []byte
	if input != nil && input.ptr != nil && input.len > 0 {
		inBytes = C.GoBytes(unsafe.Pointer(input.ptr), C.int(input.len))
	}

	pluginMu.Lock()
	entry, ok := callbacks[cbID]
	if ok {
		evict := entry.oneShot
		if entry.isModal {
			var mres pluginapi.ModalDialogResult
			if err := json.Unmarshal(inBytes, &mres); err == nil {
				if mres.Cancelled || !entry.keepOpenButtons[mres.ButtonID] {
					evict = true
				}
			}
		}
		if evict {
			delete(callbacks, cbID)
			if entry.isModal && entry.modalID != "" && modalCBByID[entry.modalID] == cbID {
				delete(modalCBByID, entry.modalID)
			}
		}
	}
	pluginMu.Unlock()

	if !ok || entry.handler == nil {
		return C.NSGO_NATIVEEXT_ERR_NOT_FOUND
	}

	res, err := entry.handler(inBytes)
	if err != nil {
		return C.NSGO_NATIVEEXT_ERR_EXTENSION
	}
	if output != nil && len(res) > 0 {
		if uint64(len(res)) > uint64(output.cap) {
			output.len = C.uint64_t(len(res))
			return C.NSGO_NATIVEEXT_ERR_BUFFER_TOO_SMALL
		}
		C.memcpy(unsafe.Pointer(output.ptr), unsafe.Pointer(&res[0]), C.size_t(len(res)))
		output.len = C.uint64_t(len(res))
	}
	return C.NSGO_NATIVEEXT_OK
}

//export nsgo_nativeext_entry_v1
func nsgo_nativeext_entry_v1(handshake *C.nsgo_nativeext_handshake_v1, out *C.nsgo_nativeext_descriptor_v1) C.nsgo_nativeext_status_t {
	if handshake == nil || out == nil {
		return C.NSGO_NATIVEEXT_ERR_ABI_MISMATCH
	}
	C.fill_descriptor(out, cPluginID, cPluginName, cPluginVersion)
	return C.NSGO_NATIVEEXT_OK
}

func main() {}
