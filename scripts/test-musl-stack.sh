#!/bin/sh
# Run in the native musl build container before publishing either artifact.
set -eu
pair="$(cd "$1" && pwd)"
cd "$(dirname "$0")/.."
probe="$(mktemp -d)"
trap 'rm -rf "$probe"' EXIT
cc -std=c11 -O2 -Wall -Wextra -Werror -pthread -Iinternal/ffi/include \
  scripts/test-musl-stack.c -L"$pair" -lmonty_go_ffi -o "$probe/test-stack"
LD_LIBRARY_PATH="$pair" "$probe/test-stack" "$pair/gomonty-worker"
