# Maintaining and releasing GoMonty

Use `regularkevvv/gomonty` as the base repository for every branch, workflow,
PR and release. The GitHub CLI may otherwise select the fork parent. Keep
`origin` pointed at this fork. Use `pydantic/monty` for interpreter updates.
Read the [migration report](docs/monty-upgrade.md) for the current snapshot.

## 1. Review and pin upstream

Development tools include Go 1.25+, Rust and Cargo from `rust-toolchain.toml`,
Python 3.11+ for the maintenance script, Bash, Git, Make, GitHub CLI, jq,
ShellCheck, actionlint, cargo-deny and cbindgen 0.29.4. Use the Go version in
`verify.yml` to reproduce dependency scans. Building native code needs a C/C++
compiler and SDK, and may require CMake and Perl. Regular users of published
assets only need the Go module and its matching preparation command.

```sh
git fetch origin main
git switch --no-track -c update-monty origin/main
make monty-status
```

Review the linked comparison. Pick an exact commit, including for a release
tag. Check the upstream Rust version, [Monty protocol](https://github.com/pydantic/monty/tree/main/crates/monty-proto),
worker allocator, pool events, graph nodes, OS calls, resource limits and
dump format. Compare behavior in the Python, Rust and Go tests. Never follow
a floating branch at build time.

```sh
make refresh-monty MONTY_REV=FULL_COMMIT_SHA
```

The command updates the six direct pins together, resolves Cargo metadata,
checks the transitive Monty sources and stages a build-only manifest. Review
the lockfile diff. A new upstream constraint may require a targeted
`cargo update -p NAME --precise VERSION`. Fix the constraint, then stage again.
Review compiler and image pins across `rust-toolchain.toml`, `Cargo.toml`,
`verify.yml`, `runtime-build.yml` and `release.yml` when those versions change.

The native worker asserts the protocol at compile time. Treat a changed
protocol as a prompt to review every request and response. Update the Rust
wire, matching Go types, header and round trips together. The Unix SIGCHLD
[compatibility patch](crates/monty-go-ffi/third_party/signal-hook-registry/PATCH.md)
has a direct signal-disposition test and a CI comparison to crates.io.

After the last edit to native code, the build scripts or the lockfile, refresh
the source digest. If the same Monty commit already shipped, choose the next
unused positive build number, for example `REVISION=2`.

```sh
cbindgen --config crates/monty-go-ffi/cbindgen.toml --crate monty-go-ffi \
  --output internal/ffi/include/monty_go_ffi.h crates/monty-go-ffi
make stage-runtime REVISION=1
make check
```

Use `make check-source` and `make check-native` to rerun the two parts.
After building the native pair, run `make check-monty` to execute every
`test_cases/*.py` file in Cargo's pinned Monty checkout through Go.
This also runs in `make check` and Linux amd64 CI. On every update, review
the fixture format, the host in `internal/montytest` and the explicit
[production runtime expectations](docs/monty-upgrade.md#interpreter-conformance)
in `scripts/monty-cases.py`. Keep the worker's finite resource limits in place.

The staged manifest has no artifact hashes and refuses downloads. Its
content digest covers both native crates, the signal patch, toolchain,
workspace manifest, lockfile and build scripts. An update to Go code alone
ordinarily needs no new runtime. Do not stage a new runtime for a Go-only fix.

## 2. Prove the feature branch and merge

Commit the reviewed source and push the branch. The following command starts
a verification run including release assembly and smoke tests. It never
publishes a release.

```sh
git push -u origin HEAD
make runtime-release-check
gh run watch --repo regularkevvv/gomonty RUN_ID --exit-status
gh pr create --repo regularkevvv/gomonty --base main --head "$(git branch --show-current)"
gh pr checks --repo regularkevvv/gomonty PR_NUMBER --watch
```

All seven required checks must pass before merge. `source-only` checks the
pins, module metadata, workflows, formatting, Go vet, race tests, Rust tests,
Clippy, RustSec and Go vulnerability reports. The other checks exercise
six native pairs. Branch protection is strict, including for administrators.
Merge the tested head through the PR. Confirm the subsequent `verify` push
run is green on `main`.

| Targets | Verification |
| --- | --- |
| Linux amd64 and arm64, GNU | Ubuntu 22.04, glibc 2.35. Release assembly inspects imported symbol versions in the library and worker. |
| Linux amd64 and arm64, musl | Pinned Rust and Go Alpine images. Check the library and worker on a 128 KiB host thread and repeat Go REPL recovery. The linker and `readelf` check exclude hidden shared libgcc dependencies. |
| Darwin arm64 | macOS 15, including repeated worker exit and replacement. |
| Windows amd64 | MSVC on Windows 2025. Download tests use a separate process for handles that remain open until exit. |

On GNU, Darwin and Windows the native suite runs with cgo disabled and again
with the race detector. The musl path builds Go inside Alpine. Native tests
also execute the example module. All runtime binaries stay out of Git and
the module ZIP.

## 3. Prepare and approve the exact archives

```sh
make runtime-release-prep
gh run watch --repo regularkevvv/gomonty RUN_ID --exit-status
git fetch origin main
git switch --no-track -c runtime-release-prep/RUN_ID origin/main
make import-runtime PREP_RUN_ID=RUN_ID
git diff -- internal/runtimebundle/manifests/current.json
```

Preparation builds all targets on protected `main`, generates the manifest,
verifies the exact archives and extracted bytes, tests the download path on
all platforms and attests the assets. Artifacts are retained for 90 days.
`make import-runtime` requires a clean checkout at the run's source commit,
compares the lockfile and generated header, verifies the artifact hashes and
GitHub attestations and copies only `current.json`. The maintainer opens the
PR so the repository can keep Actions PR creation disabled.

Review the runtime identity, full Monty SHA, source digest and all six
archive records. The `build_only` flag should disappear. Do not reuse
hashes from another run. Record the run URL and ID in the PR.

```sh
git add internal/runtimebundle/manifests/current.json
git commit -m "build: approve verified native runtime archives"
git push -u origin HEAD
gh pr create --repo regularkevvv/gomonty --base main --head "$(git branch --show-current)"
```

Wait for all required checks, merge the PR, then wait for the resulting
`main` push verification. If other source changed between preparation and
promotion, repeat preparation on the updated branch.

## 4. Promote and verify the runtime

```sh
make publish-runtime PREP_RUN_ID=RUN_ID
gh run watch --repo regularkevvv/gomonty PUBLISH_RUN_ID --exit-status
```

Only `release.yml` publishes native files, through the protected
`native-runtime-release` environment. It checks the repository, branch,
workflow path, event, source ancestry, successful `main` verification,
manifest equality, hashes and build provenance. It refuses existing tags
and any changes outside the manifest since preparation. It promotes the
retained bytes without rebuilding, checks the GitHub draft digests before
publication, then checks the tag's commit, immutability and clean public
downloads on all six targets.
Success requires the public checks too.

If a run fails, check whether a draft or immutable release already exists
before retrying. Never move a tag or replace a published asset. A failed
public check after publication can be rerun on the exact manifest with
`gh workflow run verify.yml --repo regularkevvv/gomonty --ref main -f public_release=true`.
An incorrect published binary needs a fresh runtime revision and build.

## 5. Publish the Go module

After all public checks pass, select the exact verified Go commit and an
unused semantic version. For a new runtime, use the commit tagged by that
runtime. Run the clean consumer against the commit before tagging and the
public version afterward. The check uses isolated caches, the Go module
proxy and checksum database. It checks the Git origin, rejects bundled
native binaries and recomputes the native source digest from the downloaded
module. It installs the matching CLI, runs all Go package tests from the
read-only module cache with the public runtime and verifies a complex-number
round trip in a separate worker process. Allow the proxy to observe the new tag.

```sh
make verify-module VERSION=FULL_COMMIT_SHA
gh workflow run module.yml --repo regularkevvv/gomonty --ref main -f version=FULL_COMMIT_SHA
gh run watch --repo regularkevvv/gomonty MODULE_RUN_ID --exit-status
gh release create vX.Y.Z --repo regularkevvv/gomonty --target FULL_COMMIT_SHA \
  --title vX.Y.Z --notes-file RELEASE_NOTES
make verify-module VERSION=vX.Y.Z
```

The `verify-go-module` workflow tests a clean Go consumer on the minimum
and current CI toolchains. On publication of a Go release it also checks
that the proxy's Git origin matches the exact release commit. Confirm both
jobs pass on the published tag.

Publishing is permanent. Record the commit, upstream version and SHA, runtime
tag, recovery or snapshot incompatibilities, verification runs and module
checksums. A Go-only release can use a newer green Go commit with an unchanged
previously published runtime manifest.
