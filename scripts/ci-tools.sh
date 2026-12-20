#!/usr/bin/env bash
# Install the two standalone CI linters on the x86_64 Linux source job.
set -euo pipefail
root="$PWD"
tools="${RUNNER_TEMP:?}/gomonty-tools"
mkdir -p "$tools"
cd "$tools"
fetch() {
  local url="$1" sha="$2" archive="${1##*/}"
  curl --retry 4 --fail --silent --show-error --location --output "$archive" "$url"
  printf '%s  %s\n' "$sha" "$archive" | sha256sum -c -
}

fetch https://github.com/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_linux_amd64.tar.gz \
  8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8
tar xzf actionlint_1.7.12_linux_amd64.tar.gz actionlint
fetch https://github.com/EmbarkStudios/cargo-deny/releases/download/0.22.3/cargo-deny-0.22.3-x86_64-unknown-linux-musl.tar.gz \
  f035cdae94653ba549241b4ef9e442b35649e9f7f5c1ee462381571763a9ff8c
tar xzf cargo-deny-0.22.3-x86_64-unknown-linux-musl.tar.gz --strip-components=1 \
  cargo-deny-0.22.3-x86_64-unknown-linux-musl/cargo-deny
test -x cargo-deny
test -x actionlint

# Compare our Unix signal compatibility patch to the exact crates.io source.
fetch https://static.crates.io/crates/signal-hook-registry/signal-hook-registry-1.4.9.crate \
  e8688983a5d291cd2220e0f2823aa7b29a2c221ae7066b5815408ea3a3808a34
tar xzf signal-hook-registry-1.4.9.crate --exclude='*/.cargo_vcs_info.json' \
  --exclude='*/Cargo.lock' --exclude='*/Cargo.toml.orig'
sed 's/new.sa_flags = flags as _;/new.sa_flags = (flags | libc::SA_ONSTACK) as _;/' \
  signal-hook-registry-1.4.9/src/lib.rs > patched.rs
mv patched.rs signal-hook-registry-1.4.9/src/lib.rs
diff -ru -x PATCH.md signal-hook-registry-1.4.9 "$root/crates/monty-go-ffi/third_party/signal-hook-registry"
echo "$tools" >> "$GITHUB_PATH"
