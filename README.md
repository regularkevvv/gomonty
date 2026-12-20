# gomonty

[![verify](https://github.com/regularkevvv/gomonty/actions/workflows/verify.yml/badge.svg?branch=main)](https://github.com/regularkevvv/gomonty/actions/workflows/verify.yml)
[![Go reference](https://pkg.go.dev/badge/github.com/regularkevvv/gomonty.svg)](https://pkg.go.dev/github.com/regularkevvv/gomonty)

Run Python snippets from Go with [Monty](https://github.com/pydantic/monty).
This independently maintained fork of [ewhauser/gomonty](https://github.com/ewhauser/gomonty)
keeps the package name `monty`. It uses a shared library and a version-matched
worker process through `purego`, including when `CGO_ENABLED=0`.

**v0.1.1 uses unreleased Monty main changes.** The pinned revision is
[`a47011c1987a`](https://github.com/pydantic/monty/commit/a47011c1987a52f023ee0e4d2abbc982fde29fbc),
31 commits after v1.8.0-beta.2. The runtime and saved state format are
unchanged from v0.1.0. Saved runners, REPL sessions and snapshots from
v0.0.15 require recreation. Review the [upgrade and rollback guide](docs/monty-upgrade.md)
before switching an application.

## Distribution

- Go 1.25 or later, module `github.com/regularkevvv/gomonty`
- Linux amd64 and arm64 with glibc 2.35+ or musl, macOS arm64 and Windows amd64
- [Runtime manifest](internal/runtimebundle/manifests/current.json) with the exact
  source digest, platform assets, file sizes and SHA-256 hashes
- [Maintainer guide](RELEASING.md) for updating the pin and publishing verified releases

Installing the Go module does not execute or fetch native code. Before first
use, the application owner explicitly chooses either a verified GitHub release
download or a local build from the reviewed, digest-pinned Rust source. Normal
calls such as `monty.New` never build or access the network.

The library parses source and can type-check programs in the host process.
Monty executes Python in a child process managed by its worker pool. This
provides crash isolation, process replacement, parent-side timeout enforcement,
and serializable session recovery. It is not an OS security sandbox: filesystem,
network, and other confinement still require a separate policy and sandboxing
layer.

## Repository Layout

- `*.go`, `vfs/`, `internal/ffi/`: Go bindings and virtual filesystem
- [`go/README.md`](./go/README.md): Go API notes and examples
- `examples/`: standalone example module for local consumption examples
- `crates/monty-go-ffi/`: Rust C ABI adapter over `monty-pool`
- `crates/gomonty-worker/`: small version-matched Monty protocol child
- `cmd/gomonty/`: explicit `prepare download` and `prepare build` command
- `internal/runtimebundle/`: manifest, verification, cache, and release tooling
- `scripts/build-go-ffi.sh <target-triple>`: builds one target's shared library
  and worker for repository development and release automation

## Prepare the Native Runtime

Install the source-only module and preparation command at the same version:

```bash
go get github.com/regularkevvv/gomonty@v0.1.1
go install github.com/regularkevvv/gomonty/cmd/gomonty@v0.1.1
```

Then choose one explicit preparation mode:

```bash
# Download the exact target asset from the versioned GitHub release.
gomonty prepare download

# Or compile the digest-pinned Rust source with your local toolchain.
gomonty prepare build
```

The same operation is available from Go:

```go
prepared, err := monty.Prepare(ctx, monty.PrepareOptions{
	Mode: monty.PrepareDownload, // or monty.PrepareBuild
})
```

`prepare download` requires HTTPS and verifies the archive SHA-256 before
extracting it. It then verifies the size and SHA-256 of both the library and
worker. `prepare build` verifies the complete native source digest before
running the build script, enforces the manifest-pinned Rust and Cargo versions
and target standard library, then records the locally built files' hashes. This
mode deliberately trusts the caller's local compiler, linker and SDK; local
builds are not required to reproduce CI output byte-for-byte.

Published GNU/Linux downloads require glibc 2.35 or newer. They are built and
executed on both amd64 and arm64 Ubuntu 22.04 runners, and release assembly
rejects either native file when its imported GLIBC symbol version exceeds that
declared floor. Musl downloads do not use glibc. Users on an older GNU system
can choose `prepare build` to compile against their host instead.

Both modes use a cross-process lock and atomic staging. Before every `Dlopen` or
worker initialization, the loader rechecks the receipt and hashes of both files.
Missing, changed, extra, symlinked, or mismatched files fail closed with
`ErrRuntimeNotPrepared` or `ErrRuntimeIntegrity`. The `GOMONTY_CACHE_DIR`
environment variable selects an alternate cache root without disabling checks.

The verification boundary protects against accidental corruption, wrong release
assets, and unreviewed binary substitution in distribution. It is not code
signing and does not defend against a privileged local attacker able to modify
the application process or cache during use. Monty's subprocess boundary is
also not an OS sandbox.

Build preparation additionally requires Rust and Cargo 1.98.0, the target Rust
standard library, Bash, a native compiler and the platform SDK. Install CMake
and Perl for native dependencies as needed. On a musl-native host, set
`MONTY_GO_FFI_MUSL_NATIVE=1` and install binutils. The runtime does not
require Python. `PrepareBuild` overrides a
caller-supplied `RUSTUP_TOOLCHAIN`, verifies the actual compiler versions, and
fails with the exact `rustup target add` command when the target standard
library is absent. Linux chooses GNU/glibc or musl by inspecting the running
system's ELF interpreter; users do not need a special Go build tag. The
standard `CARGO_TARGET_DIR` environment variable is respected when callers want
to reuse or isolate Cargo's compilation cache:

```bash
gomonty prepare build
go test ./...
```

## Consumer Example

After explicit preparation, import and use the library normally:

```go
package main

import (
	"context"
	"fmt"
	"log"

	monty "github.com/regularkevvv/gomonty"
)

func main() {
	runner, err := monty.New("40 + 2", monty.CompileOptions{
		ScriptName: "example.py",
	})
	if err != nil {
		log.Fatal(err)
	}

	defer runner.Close()
	value, err := runner.Run(context.Background(), monty.RunOptions{})
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println(value.Raw())
}
```

The same example lives in [`examples/cmd/example`](./examples/cmd/example). To
run it from this repository checkout:

```bash
go run ./cmd/gomonty prepare build --source .
cd examples
CGO_ENABLED=0 go run ./cmd/example
```

## Benchmarks

The Go suite includes parsing, repeated runs, host calls and snapshot operations. The
kitchen-sink workload is copied into [`testdata/bench_kitchen_sink.py`](./testdata/bench_kitchen_sink.py).

With a native runtime prepared, run the local Go-only benchmarks with:

```bash
CGO_ENABLED=0 go test -run '^$' -bench BenchmarkMonty -benchmem
```

The main suite reuses a Go runner. Each run sends the program to a worker
for execution. `BenchmarkMontyEndToEnd` also calls `New` in the timed loop,
including the host-side compile check.

There are also Go-specific benchmark suites for wrapper overhead:

```bash
CGO_ENABLED=0 go test -run '^$' -bench BenchmarkMontyCallbacks -benchmem
CGO_ENABLED=0 go test -run '^$' -bench BenchmarkMontyDecompose -benchmem
```

These add:

- callback-heavy runs with repeated external function and OS handler calls
- low-level decomposition benchmarks for compile-only, dump/load, start-to-first-progress, name lookup, call resume, and pending resume paths

To capture CPU and allocation profiles for the representative hot paths, run:

```bash
scripts/profile-benchmarks.sh
```

By default the script writes profiles and `pprof -top` summaries to `/tmp/gomonty-bench-profiles` for:

- `BenchmarkMontyEndToEnd`
- `BenchmarkMonty/list_append_int`
- `BenchmarkMontyCallbacks/external_loop`

Run `python3 scripts/compare-benchmarks.py --upstream ../monty` against a
checkout of the pinned revision to exercise the ten shared benchmark cases.
Upstream's optional `monty-bench` package needs a Python development install
with `venv` support. The script creates a temporary environment for the
benchmark harness without installing any Python packages. Go includes
process communication and the upstream Criterion harness runs Monty in
process. Treat these comparisons as directional.

## Fuzzing

The repo also includes Go fuzz targets for:

- `FuzzValueJSON`: pure-Go value wire-format decoding and normalization
- `FuzzCompileAndRun`: arbitrary source strings compiled and executed with tight resource limits
- `FuzzLoadRunner`: arbitrary bytes fed through `LoadRunner`, including valid dumped-runner seeds

Run a short fuzzing pass with:

```bash
CGO_ENABLED=0 go test -run '^$' -fuzz FuzzValueJSON -fuzztime=10s .
CGO_ENABLED=0 go test -run '^$' -fuzz FuzzCompileAndRun -fuzztime=10s .
CGO_ENABLED=0 go test -run '^$' -fuzz FuzzLoadRunner -fuzztime=10s .
```

The native runner fuzzers require a prepared native runtime and run with
`CGO_ENABLED=0`. `FuzzValueJSON` remains pure Go.

## Maintenance

Run `make check` to exercise the source checks and a locally built runtime.
It includes `make check-monty`, which runs the pinned interpreter's
[899 programs](docs/monty-upgrade.md#interpreter-conformance) through Go.
For a native source change, stage a distinct build number before checking.
Use `make monty-status` to compare the pin with upstream main without changing
dependencies. The [maintainer guide](RELEASING.md) covers the complete
refresh, release rehearsal and protected promotion process.
