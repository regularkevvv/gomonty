#!/usr/bin/env bash
# Exercise exactly what an outside Go consumer downloads, without a replace.
set -euo pipefail
version="${1:?provide the Go module tag or a full release commit}"
[[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ || "$version" =~ ^[a-f0-9]{40}$ ]]
module=github.com/regularkevvv/gomonty
work="$(mktemp -d)"
trap 'chmod -R u+w "$work" && rm -rf "$work"' EXIT
cd "$work"
export GOWORK=off CGO_ENABLED=0 GOFLAGS=
export GOMODCACHE="$work/modules" GOBIN="$work/bin" GOMONTY_CACHE_DIR="$work/runtime"
export GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org GONOSUMDB=none GONOPROXY=none
go mod init example.org/gomonty-consumer
# A new release can take a short time to reach the public module proxy.
for attempt in 1 2 3 4 5 6; do
  if go get "$module@$version"; then
    break
  fi
  if [[ "$attempt" == 6 ]]; then exit 1; fi
  sleep "$((attempt * 5))"
done
resolved="$(go list -m -f '{{.Version}}' "$module")"
go mod download -json "$module@$resolved" > module.json
go mod verify
test "$(jq -er .Origin.URL module.json)" = "https://$module"
if [[ -n "${GOMONTY_EXPECTED_COMMIT:-}" ]]; then
  test "$(jq -er .Origin.Hash module.json)" = "$GOMONTY_EXPECTED_COMMIT"
fi
if [[ "$version" == v* ]]; then
  test "$resolved" = "$version"
  test "$(jq -er .Origin.Ref module.json)" = "refs/tags/$version"
else
  test "$(jq -er .Origin.Hash module.json)" = "$version"
fi
archive="$(jq -er .Zip module.json)"
unzip -Z1 "$archive" > entries
if grep -E '(^|/)(gomonty-worker(\.exe)?|[^/]+\.(so|dylib|dll|a|lib))$' entries; then
  echo "Unexpected native code in Go module ZIP" >&2
  exit 1
fi
source_dir="$(jq -er .Dir module.json)"
digest="$(cd "$source_dir" && go run -mod=readonly ./internal/cmd/runtime-release source-digest)"
test "$digest" = "$(jq -er .native_source_sha256 "$source_dir/internal/runtimebundle/manifests/current.json")"
printf 'Verified native source digest %s\n' "$digest"
go install "$module/cmd/gomonty@$resolved"
"$GOBIN/gomonty" prepare download --json
# The proxy ZIP has different file permissions from a Git checkout. Exercise
# every package from the module cache with the verified public runtime.
go test -mod=readonly -count=1 "$module/..."
go mod verify
cat >main.go <<'GO'
package main

import (
    "context"
    "fmt"
    "log"
    "os"

    "github.com/regularkevvv/gomonty"
)

func main() {
    r, err := monty.NewRepl(monty.ReplOptions{})
    if err != nil { log.Fatal(err) }
    defer r.Close()
    pid, ok := r.WorkerPID()
    if !ok || pid <= 0 || pid == os.Getpid() { log.Fatal("missing worker process") }
    v, err := r.FeedRun(context.Background(), "z + 2", monty.FeedOptions{
        Inputs: map[string]monty.Value{"z": monty.Complex(40+1i)},
    })
    if err != nil { log.Fatal(err) }
    if n, ok := v.Complex(); !ok || n != 42+1i { log.Fatal("incorrect complex result") }
    fmt.Printf("Go host %d, Monty worker %d, result %v\n", os.Getpid(), pid, v.Raw())
}
GO
go run -mod=readonly .
jq '{Path,Version,Sum,GoModSum,Origin}' module.json
