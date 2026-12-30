/*
 * NSGo In-Process Native Extension ABI (Version 1.0)
 *
 * This header defines the stable, versioned C ABI for loading compiled native
 * extensions into a desktop NSGo host application process (macOS, Windows,
 * and Linux) without cgo on the host side, WebAssembly, or a child process.
 *
 * Ownership and threading contract:
 *  - No Go pointers, interfaces, core.Scope values, or runtime-owned Go types
 *    ever cross this boundary. All cross-boundary identities are opaque uint64_t
 *    handles managed by host handle tables.
 *  - All nsgo_nativeext_bytes_v1 slices are borrowed for the duration of the
 *    call that receives them. Either side must copy bytes it retains past return.
 *  - Output buffers (nsgo_nativeext_buffer_v1) are caller-owned. If the output
 *    exceeds cap, the callee sets len to the required byte count and returns
 *    NSGO_NATIVEEXT_ERR_BUFFER_TOO_SMALL.
 *  - The nsgo_nativeext_host_v1 table passed to initialize remains pinned in
 *    memory for the lifetime of the loaded module; extensions may also copy it
 *    by value. All host function pointers take host_handle as their first
 *    argument and remain safe even after close (returning ERR_INVALID_HANDLE).
 *  - Lifecycle callbacks (initialize, activate, deactivate, destroy), posted
 *    engine tasks (nsgo_nativeext_task_fn), and extension handlers
 *    (nsgo_nativeext_handler_fn) run on the NSGo engine goroutine.
 *  - host->log, host->post_engine, host->cancel_task, and host->invoke_host
 *    are thread-safe and may be called from background OS threads. Engine-bound
 *    host services invoked from background threads are marshaled onto the
 *    engine goroutine; do not block the engine thread waiting on a background
 *    thread that performs a synchronous engine-bound invoke_host call.
 *  - Native extensions execute with the host process's OS privileges. Capability
 *    flags govern access to NSGo host APIs only and do not sandbox OS calls.
 */

#ifndef NSGO_NATIVEEXT_H
#define NSGO_NATIVEEXT_H

#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

#if defined(_WIN32) || defined(__CYGWIN__)
#  define NSGO_NATIVEEXT_EXPORT __declspec(dllexport)
#elif defined(__GNUC__) || defined(__clang__)
#  define NSGO_NATIVEEXT_EXPORT __attribute__((visibility("default")))
#else
#  define NSGO_NATIVEEXT_EXPORT
#endif

#define NSGO_NATIVEEXT_ABI_MAJOR 1u
#define NSGO_NATIVEEXT_ABI_MINOR 0u
#define NSGO_NATIVEEXT_DEFAULT_ENTRY "nsgo_nativeext_entry_v1"

/* Status codes returned across the ABI boundary. */
typedef int32_t nsgo_nativeext_status_t;

enum {
    NSGO_NATIVEEXT_OK                   = 0,
    NSGO_NATIVEEXT_ERR_INVALID_ARG      = 1,
    NSGO_NATIVEEXT_ERR_ABI_MISMATCH     = 2,
    NSGO_NATIVEEXT_ERR_NOT_FOUND        = 3,
    NSGO_NATIVEEXT_ERR_CAPABILITY       = 4,
    NSGO_NATIVEEXT_ERR_INVALID_HANDLE   = 5,
    NSGO_NATIVEEXT_ERR_INVALID_STATE    = 6,
    NSGO_NATIVEEXT_ERR_CANCELLED        = 7,
    NSGO_NATIVEEXT_ERR_DISPOSED         = 8,
    NSGO_NATIVEEXT_ERR_BUFFER_TOO_SMALL = 9,
    NSGO_NATIVEEXT_ERR_BUSY             = 10,
    NSGO_NATIVEEXT_ERR_UNSUPPORTED      = 11,
    NSGO_NATIVEEXT_ERR_INTERNAL         = 12,
    NSGO_NATIVEEXT_ERR_EXTENSION        = 13
};

/* Opaque handle allocated by either the host handle table or the extension. */
typedef uint64_t nsgo_nativeext_handle_t;
#define NSGO_NATIVEEXT_INVALID_HANDLE ((nsgo_nativeext_handle_t)0)

/* Extension descriptor flags. */
enum {
    NSGO_NATIVEEXT_FLAG_NONE = 0u,
    /* Set only if the extension guarantees no lingering background threads,
       global hooks, runtime-registered classes, or dangling callbacks remain
       after destroy(), making dlclose/FreeLibrary safe when the host also
       permits unloading. */
    NSGO_NATIVEEXT_FLAG_SAFE_UNLOAD = 1u << 0
};

/* NSGo host API capability bitmask (governs host callbacks only). */
enum {
    NSGO_NATIVEEXT_CAP_NONE         = 0ull,
    NSGO_NATIVEEXT_CAP_LOG          = 1ull << 0,
    NSGO_NATIVEEXT_CAP_ENGINE_POST  = 1ull << 1,
    NSGO_NATIVEEXT_CAP_HOST_SERVICE = 1ull << 2,
    NSGO_NATIVEEXT_CAP_RESOURCES    = 1ull << 3
};

/* Log levels accepted by host->log. */
enum {
    NSGO_NATIVEEXT_LOG_DEBUG = 0u,
    NSGO_NATIVEEXT_LOG_INFO  = 1u,
    NSGO_NATIVEEXT_LOG_WARN  = 2u,
    NSGO_NATIVEEXT_LOG_ERROR = 3u
};

/* Flags for nsgo_nativeext_invoke_v1.flags. */
enum {
    NSGO_NATIVEEXT_INVOKE_DEFAULT = 0u
};

/* Non-owning view over UTF-8 or binary bytes. Size: 16 bytes. */
typedef struct nsgo_nativeext_bytes_v1 {
    const uint8_t *ptr;
    uint64_t len;
} nsgo_nativeext_bytes_v1;

/* Caller-owned mutable output buffer. Size: 24 bytes. */
typedef struct nsgo_nativeext_buffer_v1 {
    uint8_t *ptr;
    uint64_t cap;
    uint64_t len;
} nsgo_nativeext_buffer_v1;

/*
 * Callback invoked for work scheduled via host->post_engine.
 *  - status == NSGO_NATIVEEXT_OK: running on the NSGo engine goroutine.
 *  - status == NSGO_NATIVEEXT_ERR_CANCELLED or NSGO_NATIVEEXT_ERR_DISPOSED:
 *    the extension was deactivated or its host scope was disposed before the
 *    task ran; free any resources associated with user_data and do not call
 *    engine-bound host APIs.
 */
typedef void (*nsgo_nativeext_task_fn)(
    nsgo_nativeext_handle_t ext_instance,
    uint64_t task_id,
    nsgo_nativeext_status_t status,
    uintptr_t user_data
);

/*
 * Extension callback registered with a host extension point (for example a
 * command or declarative UI action). Invoked on the NSGo engine goroutine.
 */
typedef nsgo_nativeext_status_t (*nsgo_nativeext_handler_fn)(
    nsgo_nativeext_handle_t ext_instance,
    nsgo_nativeext_handle_t resource_handle,
    const nsgo_nativeext_bytes_v1 *input,
    nsgo_nativeext_buffer_v1 *output,
    uintptr_t user_data
);

/*
 * Optional cleanup callback invoked by the host when an opaque resource handle
 * is released explicitly via host->release_handle or automatically during
 * deactivation/close.
 */
typedef void (*nsgo_nativeext_release_fn)(
    nsgo_nativeext_handle_t ext_instance,
    nsgo_nativeext_handle_t resource_handle,
    uintptr_t user_data
);

/* Request payload for host->invoke_host. Size: 96 bytes. */
typedef struct nsgo_nativeext_invoke_v1 {
    uint32_t struct_size;
    uint32_t flags;
    nsgo_nativeext_bytes_v1 service;
    nsgo_nativeext_bytes_v1 method;
    nsgo_nativeext_bytes_v1 payload;
    nsgo_nativeext_handler_fn callback;
    nsgo_nativeext_release_fn release;
    uintptr_t user_data;
    nsgo_nativeext_handle_t out_handle;
    nsgo_nativeext_buffer_v1 *output;
} nsgo_nativeext_invoke_v1;

/* Handshake metadata passed to nsgo_nativeext_entry_v1. Size: 24 bytes. */
typedef struct nsgo_nativeext_handshake_v1 {
    uint32_t struct_size;
    uint32_t host_abi_major;
    uint32_t host_abi_minor;
    uint32_t reserved;
    uint64_t host_capabilities;
} nsgo_nativeext_handshake_v1;

/* Host API callback table passed to descriptor.initialize. Size: 80 bytes. */
typedef struct nsgo_nativeext_host_v1 {
    uint32_t struct_size;
    uint32_t abi_major;
    uint32_t abi_minor;
    uint32_t reserved;
    uint64_t granted_capabilities;
    nsgo_nativeext_handle_t host_handle;

    nsgo_nativeext_status_t (*log)(
        nsgo_nativeext_handle_t host_handle,
        uint32_t level,
        const uint8_t *msg_ptr,
        uint64_t msg_len
    );
    nsgo_nativeext_status_t (*post_engine)(
        nsgo_nativeext_handle_t host_handle,
        nsgo_nativeext_task_fn task_fn,
        uintptr_t user_data,
        uint64_t *out_task_id
    );
    nsgo_nativeext_status_t (*cancel_task)(
        nsgo_nativeext_handle_t host_handle,
        uint64_t task_id
    );
    nsgo_nativeext_status_t (*invoke_host)(
        nsgo_nativeext_handle_t host_handle,
        nsgo_nativeext_invoke_v1 *request
    );
    nsgo_nativeext_status_t (*create_resource)(
        nsgo_nativeext_handle_t host_handle,
        uint32_t kind,
        nsgo_nativeext_release_fn release,
        uintptr_t user_data,
        nsgo_nativeext_handle_t *out_handle
    );
    nsgo_nativeext_status_t (*release_handle)(
        nsgo_nativeext_handle_t host_handle,
        nsgo_nativeext_handle_t resource_handle
    );
} nsgo_nativeext_host_v1;

/* Extension lifecycle and dispatch entry points. */
typedef nsgo_nativeext_status_t (*nsgo_nativeext_init_fn)(
    const nsgo_nativeext_host_v1 *host,
    const nsgo_nativeext_bytes_v1 *config,
    nsgo_nativeext_handle_t *out_instance
);

typedef nsgo_nativeext_status_t (*nsgo_nativeext_lifecycle_fn)(
    nsgo_nativeext_handle_t instance
);

typedef nsgo_nativeext_status_t (*nsgo_nativeext_invoke_ext_fn)(
    nsgo_nativeext_handle_t instance,
    const nsgo_nativeext_bytes_v1 *method,
    const nsgo_nativeext_bytes_v1 *input,
    nsgo_nativeext_buffer_v1 *output
);

/* Extension descriptor written by nsgo_nativeext_entry_v1. Size: 120 bytes. */
typedef struct nsgo_nativeext_descriptor_v1 {
    uint32_t struct_size;
    uint32_t abi_major;
    uint32_t abi_minor;
    uint32_t flags;
    uint64_t required_capabilities;
    uint64_t optional_capabilities;
    nsgo_nativeext_bytes_v1 id;
    nsgo_nativeext_bytes_v1 name;
    nsgo_nativeext_bytes_v1 version;
    nsgo_nativeext_init_fn initialize;
    nsgo_nativeext_lifecycle_fn activate;
    nsgo_nativeext_lifecycle_fn deactivate;
    nsgo_nativeext_lifecycle_fn destroy;
    nsgo_nativeext_invoke_ext_fn invoke;
} nsgo_nativeext_descriptor_v1;

/*
 * Versioned symbol exported by every native extension module.
 * The host populates handshake and zeros out_descriptor (setting struct_size
 * to sizeof(nsgo_nativeext_descriptor_v1)) before calling this function.
 */
typedef nsgo_nativeext_status_t (*nsgo_nativeext_entry_v1_fn)(
    const nsgo_nativeext_handshake_v1 *handshake,
    nsgo_nativeext_descriptor_v1 *out_descriptor
);

#ifdef __cplusplus
}
#endif

#endif /* NSGO_NATIVEEXT_H */
