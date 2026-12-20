# Unix signal stacks in a Go process

Source is [signal-hook-registry 1.4.9](https://crates.io/crates/signal-hook-registry/1.4.9),
from the published crate with SHA-256
`e8688983a5d291cd2220e0f2823aa7b29a2c221ae7066b5815408ea3a3808a34`.
The package uses its published manifest, sources, tests, README and both
license files. Cargo.lock, Cargo.toml.orig and .cargo_vcs_info.json are omitted.

The single source change adds `libc::SA_ONSTACK` when registering a Unix
signal handler in `Slot::new`. Tokio installs a process-wide SIGCHLD handler
for child reaping and chains to the previous Go handler. [Go requires
SA_ONSTACK](https://pkg.go.dev/os/signal#hdr-Go_programs_that_use_cgo_or_SWIG).
Installing the flag at registration avoids a window where another child can
exit before the flag is set. The change preserves the existing handler chain,
signal mask, restart behavior and Windows implementation.

The workspace patch applies only to this runtime build. The native source
digest includes these files. When updating Tokio or signal-hook-registry,
test the unmodified upstream version first. Remove the patch when
`tokio_child_exit_handler_uses_the_go_signal_stack` and the repeated worker
lifecycle tests pass without it.
