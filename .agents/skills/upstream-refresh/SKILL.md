---
name: upstream-refresh
description: Update the regularkevvv/gomonty bindings, CI or release metadata for a new pydantic/monty commit. Use when reviewing a Monty bump, adapting the worker or value protocol, or preparing a verified runtime.
---

# Refresh GoMonty

Read [RELEASING.md](../../../RELEASING.md) and the [migration notes](../../../docs/monty-upgrade.md).
They describe this fork's source-only release process.

## Establish the baseline

- Check the worktree and the remote tracking branches. This repository is
  `regularkevvv/gomonty`. Use its `origin/main` for new work and explicitly pass
  `--repo regularkevvv/gomonty` to GitHub CLI commands. A local `main` may still
  track the parent project.
- Compare `make monty-status`, `Cargo.toml`, `Cargo.lock` and
  `internal/runtimebundle/manifests/current.json`. Distinguish a published tag
  from a main-branch snapshot. Report the full selected SHA and any unreleased
  changes.
- Use `make refresh-monty MONTY_REV=FULL_COMMIT_SHA` with a reviewed SHA. The
  six dependencies must resolve together. Review the lockfile, compiler
  minimum, Rust toolchain and CI image digests.

## Check the interfaces

1. Compare Monty's protocol, worker, allocator and pool. Review Rust
   `TurnEvent` variants, resource budgets, cancellation, crash recovery and
   checkpoint compatibility before changing the protocol assertion.
2. Trace every changed `MontyNode` and host call through
   `crates/monty-go-ffi/src/wire.rs`, `lib.rs`, `graph.go`, `wire.go`,
   `types.go`, `objects.go`, `runner.go`, `dispatch.go` and `vfs/`. Preserve
   graph sharing, UUIDs, source ranges and host-only callback ownership.
   Update the wire and saved-state versions for incompatible changes.
3. Update Rust round trips, Go integration tests, error paths and API
   documentation. Check the SIGCHLD stack regression when Tokio or its signal
   registry changes. Regenerate the header with the pinned cbindgen.
4. Run `make stage-runtime REVISION=N` after editing native sources. Use a new
   revision for previously published commits. The build-only state deliberately
   rejects downloads. Never copy old hashes forward. Run `make check` and the
   relevant benchmark, fuzz and worker lifecycle checks.

## Review and ship

Use the fork's six-target release rehearsal and check the complete CI result.
Respect the user's requested rollout scope. When authorized to publish, follow
the protected main preparation, authenticated manifest import, PR review,
exact-byte promotion, six public download checks and clean module verification
in the release guide. Keep all native executables out of Git, never bypass
required checks and never reuse an immutable tag. Record run IDs, tag targets,
consumer checks and remaining limitations.
