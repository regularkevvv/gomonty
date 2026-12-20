# Monty Go Bindings

`github.com/regularkevvv/gomonty` exposes Monty as a Go package with:

- runner and REPL APIs
- high-level host callback dispatch for external functions
- low-level pause/resume snapshots
- a typed OS/filesystem callback surface in `github.com/regularkevvv/gomonty/vfs`

## Status

GoMonty v0.1.1 pins the [December 19 Monty main snapshot](https://github.com/pydantic/monty/commit/a47011c1987a52f023ee0e4d2abbc982fde29fbc).
It includes unreleased changes. See the [migration guide](../docs/monty-upgrade.md)
before opening previously saved state.

It uses `purego` to load an explicitly prepared native shared library and starts
the verified, version-matched Monty protocol worker. Python runs in worker
subprocesses. The pool discards a crashed worker and can restore a saved
checkpoint in a replacement process. The host remains responsible for OS
confinement and the capabilities exposed through callbacks.

The code is wired for these targets:

- `darwin/arm64`
- `linux/amd64` with GNU/glibc or musl shared libraries selected from the
  running system's ELF interpreter
- `linux/arm64` with GNU/glibc or musl shared libraries selected from the
  running system's ELF interpreter
- `windows/amd64`

Native executables are not stored in Git or the Go module. Before using runner
or REPL APIs, explicitly run `gomonty prepare download`, `gomonty prepare build`,
or call `monty.Prepare`. Missing or changed files fail closed before loading or
spawning.

## Requirements

- Go 1.25+
- an explicitly prepared native runtime for your target

Linux libc selection is automatic and fails closed when the host is ambiguous.
No musl-specific Go build tag is required.

Consumers using a prebuilt runtime can build with either value of `CGO_ENABLED`.
[Building the runtime locally](../README.md#prepare-the-native-runtime) requires
the pinned Rust toolchain and native build tools.

## Install

```bash
go get github.com/regularkevvv/gomonty@v0.1.1
go install github.com/regularkevvv/gomonty/cmd/gomonty@v0.1.1
gomonty prepare download
```

Or in `go.mod`:

```go
require github.com/regularkevvv/gomonty v0.1.1
```

## Quick Start

This example shows:

- compiling Monty code with `monty.New`
- handling an external function in Go
- providing a Go-owned filesystem and environment
- capturing `print()` output

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	monty "github.com/regularkevvv/gomonty"
	"github.com/regularkevvv/gomonty/vfs"
)

func main() {
	fs := vfs.NewMemoryFS()
	fs.AddText("/data/input.txt", "hello from go")

	runner, err := monty.New(`
from pathlib import Path

def run():
    text = Path('/data/input.txt').read_text()
    total = host_add(20, 22)
    print(text)
    return f'{text}:{total}'

run()
`, monty.CompileOptions{
		ScriptName: "example.py",
	})
	if err != nil {
		log.Fatal(err)
	}

	defer runner.Close()

	value, err := runner.Run(context.Background(), monty.RunOptions{
		Functions: map[string]monty.ExternalFunction{
			"host_add": func(ctx context.Context, call monty.Call) (monty.Result, error) {
				lhs := call.Args[0].Raw().(int64)
				rhs := call.Args[1].Raw().(int64)
				return monty.Return(monty.Int(lhs + rhs)), nil
			},
		},
		OS: vfs.Handler(fs, vfs.MapEnvironment{
			"HOME": "/sandbox",
		}),
		Print: monty.WriterPrintCallback(os.Stdout),
	})
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println(value.Raw().(string))
}
```

## Custom Filesystem From Go

If you want Monty code to use a Go-defined filesystem, implement `vfs.FileSystem` and pass it through `vfs.Handler(...)`.

```go
type MyFS struct{}

func (fs *MyFS) Exists(path string) (bool, error)                  { ... }
func (fs *MyFS) IsFile(path string) (bool, error)                  { ... }
func (fs *MyFS) IsDir(path string) (bool, error)                   { ... }
func (fs *MyFS) IsSymlink(path string) (bool, error)               { ... }
func (fs *MyFS) ReadText(path string) (string, error)              { ... }
func (fs *MyFS) ReadBytes(path string) ([]byte, error)             { ... }
func (fs *MyFS) WriteText(path string, data string) (int, error)   { ... }
func (fs *MyFS) WriteBytes(path string, data []byte) (int, error)  { ... }
func (fs *MyFS) Mkdir(path string, parents bool, existOK bool) error { ... }
func (fs *MyFS) Unlink(path string) error                          { ... }
func (fs *MyFS) Rmdir(path string) error                           { ... }
func (fs *MyFS) Iterdir(path string) ([]string, error)             { ... }
func (fs *MyFS) Stat(path string) (monty.StatResult, error)        { ... }
func (fs *MyFS) Rename(oldPath string, newPath string) error       { ... }
func (fs *MyFS) Resolve(path string) (string, error)               { ... }
func (fs *MyFS) Absolute(path string) (string, error)              { ... }
```

Then:

```go
handler := vfs.Handler(&MyFS{}, vfs.MapEnvironment{
	"HOME": "/sandbox",
})

value, err := runner.Run(ctx, monty.RunOptions{
	OS: handler,
})
```

`vfs.Handler` maps common Go filesystem errors into Python exceptions such as
`FileNotFoundError`. It accepts virtual POSIX paths up to 4096 bytes with
components up to 255 bytes. Filesystem backends return the number of bytes
written. The handler reports characters for text writes and bytes for binary
writes. `MemoryFS.Rename` replaces an existing file with a file or an empty
directory with a directory. Backends can implement `vfs.PositionalFileSystem`
and `vfs.ExclusiveFileSystem` to support those operations.

## Values and Results

Public APIs use `monty.Value` as a tagged union.

Common constructors:

- `monty.None()`
- `monty.Bool(...)`
- `monty.Int(...)`
- `monty.Float(...)`
- `monty.String(...)`
- `monty.Bytes(...)`
- `monty.List(...)`
- `monty.TupleValue(...)`
- `monty.DictValue(...)`
- `monty.PathValue(...)`
- `monty.Complex(...)`, `monty.DecimalValue(...)` and `monty.TimeValue(...)`
- `monty.NotImplemented()` for the Python singleton
- `monty.ClassValue(...)`, `monty.InstanceValue(...)` and `monty.ModuleValue(...)`
- `monty.DataclassValue(...)` for legacy host inputs
- `monty.TypeValue(...)`
- `monty.BuiltinFunctionValue(...)`
- `monty.FileHandleValue(...)`

You can also convert ordinary Go values with `monty.ValueOf(...)` or `monty.MustValueOf(...)`.

Host callbacks return `monty.Result`:

- `monty.Return(value)` for success
- `monty.Raise(monty.Exception{...})` to raise a Python exception
- `monty.Pending(waiter)` for async work
- `monty.NotHandled()` to decline an OS call or report an undefined name
- `monty.ReturnModuleFile(file)` for a virtual import with a search path

A class or instance without an ID receives a fresh UUID. Reuse one `Class`
for all instances of a type. The `Methods` map stays in Go. A method handler
receives the original Go receiver in `call.Args[0]` and its UUID in `call.ObjectID`.
The host registry retains handlers for the run or the live REPL. It is released
on close and excluded from serialized state. Inline Python classes now return
structured class values. Use `Value.Instance()` to read their instances.

Legacy `DataclassValue` inputs cross the boundary as host instances. Their
numeric `TypeID` maps to a class UUID. `FieldNames` and `Frozen` remain available
to Go method handlers. Monty uses UUID identity for these host objects.
Read a returned object with `Instance()` and inspect `Class.IsDataclass`.

```go
point, _ := monty.ClassValue(monty.Class{Name: "Point"}).Class()
p := monty.InstanceValue(monty.Instance{
    Class: point,
    Methods: map[string]monty.MethodHandler{
        "sum": func(ctx context.Context, call monty.Call) (monty.Result, error) {
            return monty.Return(monty.Int(42)), nil
        },
    },
})
// Pass p in RunOptions.Inputs or FeedOptions.Inputs and evaluate p.sum().
```

## Resolving names and properties

Set `RunOptions.Lookup` or `FeedOptions.Lookup` to provide globals and lazy
attributes. For a global, `ObjectID` is empty and registered functions take
priority. For a property it identifies the host object. Check both fields
before returning a value. Monty can cache global names and asks the host
again each time it reads a lazy attribute.

```go
lookup := func(ctx context.Context, q monty.NameLookup) (monty.Result, error) {
    if q.ObjectID == "" && q.VariableName == "answer" {
        return monty.Return(monty.Int(42)), nil
    }
    return monty.NotHandled(), nil
}
// Pass lookup in RunOptions.Lookup or FeedOptions.Lookup.
```

Use `Return(None())` for a defined Python `None`. Use `NotHandled()` for an
absent name or property. Use `Raise` when resolving it failed. For example, a
property that raises `KeyError` still raises through `hasattr` or `getattr`
with a default. A lookup cannot return a pending future.

## Virtual imports

Set `WorkingDirectory` to an absolute virtual directory on a run, start or
feed. A fresh session starts at `/`. A REPL keeps its directory until you
change it. No host directory is mounted automatically.

For `OSImport`, an OS handler can return a `ModuleValue` or supply source.
Match the requested name and search path against files you allow. For a
request for `answer` in `/app`, the handler can return the following result.

```go
return monty.ReturnModuleFile(monty.ModuleFile{
    Path: "/app/answer.py", Source: "count = 40",
}), nil
```

When stepping manually, use `Snapshot.ResumeModuleFile`. A type-checked REPL
can first ask for `OSImportStubs` with a single list of module names. Answer
with a dictionary mapping names to stub text, such as `"answer"` to
`"count: int"`. A module file requires a separate name and search path.
See the [typed import test](../import_test.go) for both handlers and recovery
from a type error. The built-in VFS declines unknown requests.

## Local time

`CompileOptions.TimeZone` and `ReplOptions.TimeZone` accept IANA names such as
`"America/New_York"`. The default is UTC. Monty uses the session zone for
local conversions, including daylight saving transitions. Dumps retain the
zone name. By default, host clock callbacks supply `date.today()`, `datetime.now()`
and `time.time()`. When using `vfs.HandlerWithClock`, have the clock return
time in the session's location for consistent local calendar values.
Set `UseSystemClock: true` to read the worker clock directly. Choose this for
named zones when code depends on `time.timezone`, `altzone`, `tzname` or
`daylight`. Monty initializes those values at import and cannot pause then
to ask a host clock for the current time.

## Async External Functions

High-level `Run` and `FeedRun` support pending external calls. Return `monty.Pending(...)` from your callback and implement:

```go
type waiter struct{}

func (w waiter) Wait(ctx context.Context) monty.Result {
	return monty.Return(monty.String("done"))
}
```

Then:

```go
"fetch": func(ctx context.Context, call monty.Call) (monty.Result, error) {
	return monty.Pending(waiter{}), nil
},
```

The helper loop will wait for the result and resume Monty automatically.

## Low-Level Pause/Resume API

Use `Start` or `FeedStart` for manual dispatch. A method snapshot contains
only explicit arguments. Its `ObjectID` identifies the receiver. A name lookup
with an object ID requests a lazy attribute. `Position` uses half-open UTF-8
byte offsets in `Position.Filename`. For a one-shot runner, callbacks and
tracebacks use `ScriptName`. REPL feeds keep their individual names.
Answer a `NameLookupSnapshot` with `ResumeValue`, `ResumeUndefined` or
`ResumeException` according to the outcome of the lookup.
Use `ResumeNotFound` for an unknown function and `ResumeNotHandled` for an
unserved OS request. For `SystemSleep`, wait the capped duration, then return
`None` or resolve an asynchronous sleep as a future.

This example answers a single host call by hand.

```go
package main

import (
	"context"
	"fmt"
	"log"

	monty "github.com/regularkevvv/gomonty"
)

func main() {
	ctx := context.Background()
	runner, err := monty.New("answer() + 2", monty.CompileOptions{})
	if err != nil {
		log.Fatal(err)
	}
	defer runner.Close()

	progress, err := runner.Start(ctx, monty.StartOptions{})
	if err != nil {
		log.Fatal(err)
	}
	call, ok := progress.(*monty.Snapshot)
	if !ok || call.IsOSFunction || call.FunctionName != "answer" {
		log.Fatalf("unexpected suspension %T", progress)
	}
	defer call.Close()

	progress, err = call.ResumeReturn(ctx, monty.Int(40))
	if err != nil {
		log.Fatal(err)
	}
	done, ok := progress.(*monty.Complete)
	if !ok {
		log.Fatalf("unexpected suspension %T", progress)
	}
	fmt.Println(done.Output.Raw()) // 42
}
```

For async work, call `ResumePending` on the call snapshot. When a
`FutureSnapshot` arrives, use `PendingCallIDs()` and pass at least one
completed result keyed by its ID to `ResumeResults`. Subsequent snapshots
can request the outstanding IDs.

Snapshots and runners are serializable with:

- `Runner.Dump()` / `LoadRunner(...)`
- `Snapshot.Dump()` / `LoadSnapshot(...)`
- `LoadReplSnapshot(...)`
- `Repl.Dump()` / `LoadRepl(...)`

Call `Close()` on an unfinished snapshot to release its worker and roll
the owning REPL back to its pre-feed checkpoint. A successful resume consumes
the old snapshot. `Runner.Close()` and `Repl.Close()` release their native handles.

Closing an idle REPL returns its worker to the internal pool. `WorkerPID()` on a
REPL or suspended snapshot is a diagnostic aid for crash-isolation testing, not
a stable session identifier.

## Latest Monty Options

`CompileOptions` and `ReplOptions` expose type-check stubs and assert-message
configuration. Choose `TypeCheckFormat` and `TypeCheckColor` before checking.
For example, `TypeCheckFormat: "json"` produces JSON in `TypingError.Error()`.
Diagnostics are rendered where the checker runs. `TypingError.Display` returns
that same text for compatibility. `FeedOptions.SkipTypeCheck` and
`FeedStartOptions.SkipTypeCheck` bypass per-session type checking for one feed.

`AssertMessageAnnotations` is optional: nil keeps Monty's 120-byte default, a
pointer to zero disables enhanced messages, and a positive value sets the
per-operand UTF-8 truncation cap.

`ResourceLimits.MaxDuration` limits total VM execution in one feed across
resumptions. The clock pauses while waiting on the host. `MaxTurnDuration`
limits execution between callbacks. `MaxTotalSleep` limits cumulative
system sleeps and `MaxSuspensions` bounds host round trips. Use `MaxMemory`
to set a memory budget in bytes. `MaxAllocations` is deprecated and ignored.

Execution time, memory and cumulative sleep have no configured limit by
default. Use finite limits for untrusted programs and a context deadline
for host waits. A Go context alone cannot interrupt a synchronous VM call.

A memory or timeout failure restores the preceding idle REPL state
when possible. An ordinary exception retains mutations made before it.

## Errors

Monty errors are returned as typed Go errors:

- `*monty.SyntaxError`
- `*monty.RuntimeError`
- `*monty.TypingError`

Host callback errors returned as ordinary Go `error` values are converted to runtime exceptions unless you return an explicit `monty.Raise(...)`.
