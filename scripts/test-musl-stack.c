// Exercise recovery on an explicitly small musl pthread, independently of
// whether Go happens to use its process main thread or a new native thread.
#include "monty_go_ffi.h"
#ifdef NDEBUG
#error This test requires assertions
#endif
#include <assert.h>
#include <pthread.h>
#include <stdio.h>
#include <string.h>

static const uint8_t options[] = {0x80}; // Empty MessagePack map, all defaults.

static struct MontyGoRepl *feed(struct MontyGoRepl *repl, const char *code, bool expect_error) {
    MontyGoOpResult result = {0};
    monty_go_repl_feed_start(repl, (const uint8_t *)code, strlen(code), options, sizeof options, &result);
    monty_go_repl_free(repl);
    monty_go_bytes_free(result.progress_payload.ptr, result.progress_payload.len);
    monty_go_bytes_free(result.prints.ptr, result.prints.len);
    if (expect_error) {
        assert(result.error && result.repl && !result.progress);
        monty_go_error_free(result.error);
        return result.repl;
    }
    assert(result.progress && !result.error && !result.repl);
    MontyGoReplResult next = {0};
    monty_go_progress_take_repl(result.progress, &next);
    monty_go_progress_free(result.progress);
    assert(next.repl && !next.error);
    return next.repl;
}

static void *exercise(void *path) {
    assert(!monty_go_runtime_init(path, strlen(path)));
    MontyGoReplResult start = {0};
    monty_go_repl_new(options, sizeof options, &start);
    assert(start.repl && !start.error);
    struct MontyGoRepl *repl = feed(start.repl, "items = []", false);
    repl = feed(repl, "items.append(1)\n1 / 0", true);
    repl = feed(repl, "assert items == [1]", false);
    monty_go_repl_free(repl);
    return NULL;
}

int main(int argc, char **argv) {
    assert(argc == 2);
    pthread_attr_t attr;
    pthread_t thread;
    assert(pthread_attr_init(&attr) == 0);
    assert(pthread_attr_setstacksize(&attr, 128 * 1024) == 0);
    assert(pthread_create(&thread, &attr, exercise, argv[1]) == 0);
    assert(pthread_attr_destroy(&attr) == 0);
    assert(pthread_join(thread, NULL) == 0);
    puts("REPL recovery passed on a 128 KiB pthread");
    return 0;
}
