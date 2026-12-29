// Go on Intel macOS stores g in a fixed TLS slot (cmd/link/internal/ld/sym.go).
// Entering the plugin on a Go host thread, or vice versa, corrupts the other
// runtime. Only enter one runtime per pthread. Keep calls synchronous so the
// caller owns its arguments until all work, including a v2 reply, is complete.
#include "_cgo_export.h"
#include <dispatch/dispatch.h>
#include <pthread.h>
#include <stdio.h>

#undef cliproxy_plugin_init

typedef int32_t (^task)(void);
typedef struct {
    pthread_t thread;
    dispatch_semaphore_t start, done;
    task work, reply;
    int32_t result;
} worker;

// Reuse threads for successive chunks. Idle threads are bounded per direction.
// Never queue a call behind a blocked stream or hold a lock across an ABI call.
enum { idle_limit = 8 };
typedef struct {
    worker *idle[idle_limit];
    int count;
} pool;
static pool to_host, to_plugin;
static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
static int stopped;
static _Thread_local worker *current;

static void *serve(void *arg) {
    worker *w = current = arg;
    for (;;) {
        dispatch_semaphore_wait(w->start, DISPATCH_TIME_FOREVER);
        if (!w->work) return NULL;
        w->result = w->work();
        dispatch_semaphore_signal(w->done);
    }
}

static worker *acquire(pool *p) {
    if (p) {
        pthread_mutex_lock(&lock);
        worker *w = p->count ? p->idle[--p->count] : NULL;
        pthread_mutex_unlock(&lock);
        if (w) return w;
    }
    worker *w = calloc(1, sizeof(*w));
    if (!w) return NULL;
    w->start = dispatch_semaphore_create(0);
    w->done = dispatch_semaphore_create(0);
    if (w->start && w->done && pthread_create(&w->thread, NULL, serve, w) == 0) return w;
    if (w->start) dispatch_release(w->start);
    if (w->done) dispatch_release(w->done);
    free(w);
    return NULL;
}

static void release_worker(pool *p, worker *w) {
    // Drop the caller's stack block before making this thread available again.
    w->work = NULL;
    if (p) {
        pthread_mutex_lock(&lock);
        int keep = !stopped && p->count < idle_limit;
        if (keep) p->idle[p->count++] = w;
        pthread_mutex_unlock(&lock);
        if (keep) return;
    }
    dispatch_semaphore_signal(w->start);
    pthread_join(w->thread, NULL);
    dispatch_release(w->start);
    dispatch_release(w->done);
    free(w);
}

static void stop_workers(void) {
    pthread_mutex_lock(&lock);
    stopped = 1;
    while (to_host.count || to_plugin.count) {
        pool *p = to_host.count ? &to_host : &to_plugin;
        worker *w = p->idle[--p->count];
        pthread_mutex_unlock(&lock);
        release_worker(NULL, w);
        pthread_mutex_lock(&lock);
    }
    pthread_mutex_unlock(&lock);
}

static int32_t isolated(pool *p, task work) {
    worker *w = acquire(p);
    if (!w) {
        fputs("cpa-agy-relay: unable to start native ABI worker\n", stderr);
        return 1;
    }
    w->work = work;
    dispatch_semaphore_signal(w->start);
    dispatch_semaphore_wait(w->done, DISPATCH_TIME_FOREVER);
    if (w->reply) {
        w->result = w->reply();
        w->reply = NULL;
        dispatch_semaphore_signal(w->start);
        dispatch_semaphore_wait(w->done, DISPATCH_TIME_FOREVER);
    }
    int32_t rc = w->result;
    release_worker(p, w);
    return rc;
}

static const cliproxy_host_api *v1_host;

static int call_v1_host(void *ctx, const char *method, const uint8_t *input, size_t n, cliproxy_buffer *out) {
    return isolated(&to_host, ^{ return v1_host->call(v1_host->host_ctx, method, input, n, out); });
}

static void free_v1_host(void *ptr, size_t len) {
    isolated(&to_host, ^{ v1_host->free_buffer(ptr, len); return 0; });
}

static int call_v1_plugin(char *method, uint8_t *input, size_t n, cliproxy_buffer *out) {
    return isolated(&to_plugin, ^{ return cliproxyPluginCall(method, input, n, out); });
}

static void free_v1_plugin(void *ptr, size_t len) { free(ptr); }
static void stop_v1_plugin(void) {
    isolated(&to_plugin, ^{ cliproxyPluginShutdown(); return 0; });
    stop_workers();
}

int cliproxy_plugin_init(cliproxy_host_api *host, cliproxy_plugin_api *out) {
    if (!host || !host->call || !host->free_buffer || host->abi_version != 1 || !out) return 1;
    static cliproxy_host_api proxy = {1, NULL, call_v1_host, free_v1_host};
    int rc = isolated(NULL, ^{ return agy_init_v1(&proxy, out); });
    if (rc == 0) {
        v1_host = host;
        out->call = call_v1_plugin;
        out->free_buffer = free_v1_plugin;
        out->shutdown = stop_v1_plugin;
    }
    return rc;
}

#ifdef cliproxy_plugin_init_v2
#undef cliproxy_plugin_init_v2

// Mirror the SDK's function table only (sdk/pluginabi/v2/cliproxy_v2.h).
// The SDK still validates the table and owns all frame and endpoint handling.
typedef int32_t (*reply_fn)(uint64_t, const void *);
typedef int32_t (*call_fn)(uint64_t, uint32_t, const void *, reply_fn, uint64_t);
typedef void (*stop_fn)(uint64_t);
typedef struct { uint32_t version, size; uint64_t features, id; call_fn call; } host_v2;
typedef struct { host_v2 base; stop_fn shutdown; } plugin_v2;

static call_fn v2_host, v2_plugin;
static stop_fn v2_shutdown;
static _Thread_local reply_fn pending;

// The SDK verifies the ticket on the original thread. Park this worker
// until that thread has consumed the reply, while the frame is still pinned.
static int32_t deliver(uint64_t ticket, const void *frame) {
    worker *w = current;
    reply_fn reply = pending;
    if (!w || !reply || !frame) return 1;
    pending = NULL;
    w->reply = ^{ return reply(ticket, frame); };
    dispatch_semaphore_signal(w->done);
    dispatch_semaphore_wait(w->start, DISPATCH_TIME_FOREVER);
    return w->result;
}

static int32_t invoke(pool *p, call_fn fn, uint64_t id, uint32_t method, const void *input, reply_fn reply, uint64_t ticket) {
    if (!reply) return 1;
    return isolated(p, ^{
        pending = reply;
        int32_t rc = fn(id, method, input, deliver, ticket);
        pending = NULL;
        return rc;
    });
}

static int32_t call_v2_host(uint64_t id, uint32_t method, const void *input, reply_fn reply, uint64_t ticket) {
    return invoke(&to_host, v2_host, id, method, input, reply, ticket);
}
static int32_t call_v2_plugin(uint64_t id, uint32_t method, const void *input, reply_fn reply, uint64_t ticket) {
    return invoke(&to_plugin, v2_plugin, id, method, input, reply, ticket);
}
static void stop_v2_plugin(uint64_t id) {
    isolated(&to_plugin, ^{ v2_shutdown(id); return 0; });
    stop_workers();
}

int32_t cliproxy_plugin_init_v2(host_v2 *host, plugin_v2 *out) {
    if (!host || host->size < sizeof(host_v2) || !host->call || !out) return 1;
    host_v2 proxy = *host;
    proxy.call = call_v2_host;
    int32_t rc = isolated(NULL, ^{ return agy_init_v2((void *)&proxy, out); });
    if (rc == 0) {
        v2_host = host->call;
        v2_plugin = out->base.call;
        v2_shutdown = out->shutdown;
        out->base.call = call_v2_plugin;
        out->shutdown = stop_v2_plugin;
    }
    return rc;
}
#endif
