# Moving GoMonty to the December 2026 Monty snapshot

This fork can take Monty updates directly from [pydantic/monty](https://github.com/pydantic/monty).
Its source of truth is the exact Git revision in `Cargo.toml`, checked against
`Cargo.lock` and the runtime manifest. Development, CI, tags, attestations and
release assets belong to [regularkevvv/gomonty](https://github.com/regularkevvv/gomonty).
No release step depends on a merge or artifact from the original Go project.

## What changed upstream

The comparison below uses the commits observed on December 19, 2026. The
[previous Go release](https://github.com/regularkevvv/gomonty/releases/tag/v0.0.15)
already used subprocesses and a verified source-only module. Starting from the
parent's v0.0.14 checkout would discard those changes.

| Monty reference | Exact commit | Commits past the old pin |
| --- | --- | ---: |
| v0.0.19, previous runtime | [e3477399](https://github.com/pydantic/monty/commit/e347739909877f4fb03877e23dd092286fc7e659) | 0 |
| v1.7.0, stable at review | [46a2daa8](https://github.com/pydantic/monty/commit/46a2daa8a6273216bd3969d23576bfcfa998b460) | 479 |
| main, selected for v0.1.0 | [a47011c1](https://github.com/pydantic/monty/commit/a47011c1987a52f023ee0e4d2abbc982fde29fbc) | 643 |

The selected revision includes [164 commits after v1.7.0](https://github.com/pydantic/monty/compare/v1.7.0...a47011c1987a52f023ee0e4d2abbc982fde29fbc).
The crates still report `1.8.0-beta.2`, although `git describe` places this
commit 31 commits past that tag. The runtime tag includes the SHA prefix and
a build number so two snapshots reporting the same version cannot collide.
Reproduce the [full comparison](https://github.com/pydantic/monty/compare/e347739909877f4fb03877e23dd092286fc7e659...a47011c1987a52f023ee0e4d2abbc982fde29fbc)
in a full Monty clone with tags.

```sh
old=e347739909877f4fb03877e23dd092286fc7e659
pin=a47011c1987a52f023ee0e4d2abbc982fde29fbc
git rev-list --left-right --count "$old...$pin"
git rev-list --count "v1.7.0..$pin"
git describe --tags "$pin"
git diff --shortstat "$old" "$pin" -- crates
```

## Why the bridge changed

The upstream diff touches 1,724 files under `crates/`, including tests and
vendored type stubs. These are the interfaces that affect Go callers.

| Boundary | Change and how to verify it |
| --- | --- |
| [Protocol](https://github.com/pydantic/monty/blob/a47011c1987a52f023ee0e4d2abbc982fde29fbc/crates/monty-proto/src/lib.rs) | Protocol 9 uses `ClientRequest`, `WorkerEvent` and `Worker`. The native worker checks the protocol at compile time. The worker and library ship in one archive and the Go tests inspect the worker PID, kill a worker and restore a checkpoint. |
| [Pool](https://github.com/pydantic/monty/blob/a47011c1987a52f023ee0e4d2abbc982fde29fbc/crates/monty-pool/src/checkout.rs) | A process-wide Tokio runtime drives the async pool behind the synchronous C ABI. Calls carry object UUIDs and source byte ranges. Go owns handler functions, waits for each future once and answers unhandled OS calls explicitly. |
| [Values](https://github.com/pydantic/monty/blob/a47011c1987a52f023ee0e4d2abbc982fde29fbc/crates/monty-types/src/graph.rs) | MessagePack wire v2 stores nodes once and uses child indices. A 50-level doubling graph uses 52 nodes. Positional and keyword arguments share an arena. The bridge checks references in both directions and preserves signed zero, binary bytes, decimal scale, class identities and time fields. |
| [Resource controls](https://github.com/pydantic/monty/blob/a47011c1987a52f023ee0e4d2abbc982fde29fbc/crates/monty-pool/README.md) | Go exposes per-feed and per-turn time, memory, suspension and cumulative sleep limits. The worker uses Monty's allocation ceiling. An ordinary exception preserves completed mutations. After a memory or time failure the bridge discards that heap and restores the last idle checkpoint if possible. |
| [Type checking](https://github.com/pydantic/monty/blob/a47011c1987a52f023ee0e4d2abbc982fde29fbc/crates/monty-types/src/type_checking.rs) | Choose the diagnostic format before checking. The worker returns rendered text. Runner and REPL tests exercise JSON diagnostics. |
| [OS callbacks](https://github.com/pydantic/monty/blob/a47011c1987a52f023ee0e4d2abbc982fde29fbc/crates/monty-types/src/os.rs) | The Go VFS serves scans, positional writes, exclusive creation and clock reads. OS handlers can return a host module or decline a request. System sleep uses the delay validated by the pool. |

## Interpreter conformance

GoMonty runs a one-shot program as the first feed of a fresh worker session.
The upstream [traceback fixtures](https://github.com/pydantic/monty/tree/a47011c1987a52f023ee0e4d2abbc982fde29fbc/crates/monty/test_cases)
caught two differences. The worker's synthetic feed name appeared in
tracebacks and unknown functions produced a Go-generated `LookupError`.
The bridge now restores `ScriptName` in one-shot frames and tells Monty when
a function is missing so it raises `NameError` at the original call site.
Real REPL feeds and nested `eval` or `exec` frames retain their own names.

`make check-monty` runs all 899 Python programs at the pin through the Go
API. It compares 194 full Go tracebacks to the pinned Rust
`MontyRun::start` and `resume` APIs. On six missing functions, Monty's
[non-interactive run](https://github.com/pydantic/monty/blob/a47011c1987a52f023ee0e4d2abbc982fde29fbc/crates/monty/src/run.rs#L750-L771)
rewinds the instruction pointer to underline only the name. Its
[callback path](https://github.com/pydantic/monty/blob/a47011c1987a52f023ee0e4d2abbc982fde29fbc/crates/monty/src/run_progress.rs#L999-L1001)
underlines the whole call. The comparison uses the callback path for both
implementations, with no changes to the rendered text.

The [Go test host](../internal/montytest) runs the other 705 programs.
These include ten more traceback checks, 127 expected exceptions, 12
return-value checks, 451 programs that must finish without an error and
92 programs that also specify internal reference counts. The Go API can
check execution and Python assertions in that last group. Only upstream's
instrumented builds can observe the heap counts.

The remaining 13 programs check specific production behavior. Five request
the test-only `gc` module, four require `sys.setrecursionlimit`, one calls
`list._sync` and three exceed the suite's 256 MiB worker budget. The
[fixture reader](../scripts/monty-cases.py) identifies these by filename.
The test fails if a file disappears, runs successfully or fails with a
different exception. These checks stop at the expected exception. The
worker cannot exercise the rest of those programs.

The upstream [host object fixture](https://github.com/pydantic/monty/blob/a47011c1987a52f023ee0e4d2abbc982fde29fbc/crates/monty/test_cases/dataclass__basic.py)
exposes a third lookup outcome. A property can raise an exception. Reporting
that property as missing would let `getattr` silently return a default.
Go's [lookup handlers](../go/README.md#resolving-names-and-properties) and
`NameLookupSnapshot.ResumeException` preserve the exception at the read site.

## Child exit signals

On macOS a longer worker replacement benchmark exposed a fatal Go runtime
error during `SIGCHLD` delivery. Tokio 1.54.2 registers a handler through
`signal-hook-registry` 1.4.9 that forwards to Go without setting
[the alternate signal stack flag required by Go](https://pkg.go.dev/os/signal#hdr-Go_programs_that_use_cgo_or_SWIG).
The [local patch](../crates/monty-go-ffi/third_party/signal-hook-registry/PATCH.md)
adds the flag when the handler is first registered. The Rust test checks the
actual Unix signal disposition. Native CI repeatedly discards workers under
a running Go host. Review this patch whenever the reaper or registry changes.

## REPL recovery on Alpine

Both Linux musl jobs crashed in the Go host during REPL recovery. The same
ARM64 library and worker passed a controlled C test with a 192 KiB thread
stack and crashed at [musl's default 128 KiB](https://wiki.musl-libc.org/functional-differences-from-glibc.html#Thread_stack_size).
The failing address matched the stack pointer. A larger stack in the worker
cannot help the host while it polls the pool's recovery futures.

The bridge checks the caller's remaining stack before entering those Rust
operations. Below 256 KiB, [stacker](https://docs.rs/stacker/0.1.25/stacker/fn.maybe_grow.html)
provides 8 MiB on the same thread. This keeps Go buffers borrowed only for
the duration of the original synchronous call. Both musl builds run the
[128 KiB test](../scripts/test-musl-stack.c) against their own library and
worker, and Go CI repeats exception and timeout recovery on both architectures.
Every archive smoke test also checks that the REPL preserves mutations made
before an ordinary exception.

## Upgrading from v0.1.0

v0.1.1 uses the same [verified native runtime](https://github.com/regularkevvv/gomonty/releases/tag/runtime-monty-v1.8.0-beta.2-a47011c1987a-2)
and saved state format as v0.1.0. Keep your prepared runtime and sessions.
The patch fixes two internal linker tests that tried to execute a read-only
script when run from the Go module cache. Release verification now runs
every Go package test from the downloaded module.

## Migration from v0.0.15

1. Complete or abandon outstanding suspensions under the old runtime. Save the
   source and application inputs needed to reconstruct sessions. **Runner, REPL
   and in-flight dumps from the old version are incompatible**. Keep dumps
   private and only restore trusted data from the same release.
2. Update both the Go dependency and the preparation CLI to v0.1.1. Run
   `gomonty prepare download` in the target execution environment, or build
   the exact source with Rust 1.98.0. Restart the Go process so the loader and
   pool use the new pair. Versioned caches allow older applications to coexist.
3. Handle user-defined types through `Value.Class()` and `Value.Instance()`.
   A host method receives `self` as its first high-level argument. Low-level
   snapshots expose the receiver separately in `ObjectID`. Go method closures
   stay with the run or live REPL. Reattach application behavior after restoring
   state. A cycle placeholder carries display text. Its old numeric ID has no
   stable meaning under protocol 9. Legacy dataclass inputs return as instances.
   Go still owns their field declarations, frozen flag and methods. Monty
   compares host objects by identity.
4. Set `TypeCheckFormat` and `TypeCheckColor` before running the checker.
   `TypingError.Display` keeps its old signature but now returns the
   diagnostics already rendered by Monty. Set a separate `MaxTotalSleep`
   budget if programs can sleep. Host suspension time is excluded from
   `MaxDuration`. Use `MaxMemory` in bytes. The old `MaxAllocations` field
   remains for source compatibility and has no effect.
5. Review custom filesystem write counts and replacement behavior. Return
   bytes written from the backend. The Go handler converts successful text
   writes to character counts for Python. `MemoryFS.Rename` can now replace
   a file or an empty directory of the same kind. Use a virtual
   `WorkingDirectory` and serve only approved module sources. The [Go
   guide](../go/README.md#virtual-imports) covers type stubs, host lookups
   and the optional worker clock.
6. For a rollback, install the previous Go module and matching CLI, prepare
   that version and recreate sessions from matching state or source. A downgrade
   cannot convert new dumps.

## Scope and trust

```text
Go program -> verified shared library -> protocol 9 -> worker process
     ^                  |                                  |
     +--- Go callbacks -+         Python execution ---------+
```

The shared library parses programs and can run static type checking in the Go
process. Only the worker executes Python. A subprocess isolates a worker crash.
The host still owns OS confinement, input limits, cache permissions and every
capability it makes available through callbacks. Use finite resource limits.
A context is observed between synchronous native calls, by the built-in sleep
handler and by cooperating Go callbacks. Set VM limits to stop a CPU-bound feed.
Limits cannot undo external side effects already performed by a Go handler.

The Go module implements local subprocess execution. Remote pools, a Python
installation's module search path and automatic access to host files are outside
this interface. A custom OS callback can serve host modules. Monty remains a
subset of Python. This revision includes unreleased upstream changes and the
bridge uses upstream's unstable graph conversion API. Review those interfaces on
every bump. The [release procedure](../RELEASING.md) separates changes to source,
approval of exact hashes and immutable publication.
