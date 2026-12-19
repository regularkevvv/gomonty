#!/usr/bin/env bash
# Install the two standalone CI linters on the x86_64 Linux source job.
set -euo pipefail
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
test -x cargo-deny && test -x actionlint
echo "$tools" >> "$GITHUB_PATH"
