#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
if git ls-files | grep -E '(^|/)(gomonty-worker(\.exe)?|[^/]+\.(so|dylib|dll|a|lib))$'; then
  echo "Distribute native code as verified release assets only." >&2
  exit 1
fi

git diff --check
actionlint
shellcheck scripts/{build-go-ffi,musl-linker,check-source,ci-tools,import-runtime,verify-module}.sh
python3 scripts/refresh-runtime.py --check

unformatted="$(git ls-files -z '*.go' | xargs -0 gofmt -l)"
if [[ -n "$unformatted" ]]; then
  printf 'Run gofmt on:\n%s\n' "$unformatted" >&2
  exit 1
fi
go mod tidy -diff
(cd examples && go mod tidy -diff && CGO_ENABLED=0 go vet ./...)
CGO_ENABLED=0 go test -run '^$' ./...
CGO_ENABLED=0 go vet ./...
go test -race -count=1 ./internal/... ./cmd/...

export CARGO_PROFILE_DEV_DEBUG=0 CARGO_INCREMENTAL=0
cargo fmt --all --check
cargo clippy --workspace --all-targets --locked -- -D warnings
cargo test --workspace --locked
cargo deny --locked check advisories
