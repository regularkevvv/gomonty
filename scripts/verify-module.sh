#!/usr/bin/env bash
# Exercise exactly what an outside Go consumer downloads, without a replace.
set -euo pipefail
version="${1:?provide the Go module tag or a full release commit}"
[[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ || "$version" =~ ^[a-f0-9]{40}$ ]]
module=github.com/regularkevvv/gomonty
work="$(mktemp -d)"
trap 'chmod -R u+w "$work" && rm -rf "$work"' EXIT
cd "$work"
export GOWORK=off CGO_ENABLED=0 GOFLAGS=
export GOMODCACHE="$work/modules" GOBIN="$work/bin" GOMONTY_CACHE_DIR="$work/runtime"
export GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org GONOSUMDB=none GONOPROXY=none
go mod init example.org/gomonty-consumer
go get "$module@$version"
resolved="$(go list -m -f '{{.Version}}' "$module")"
if [[ "$version" == v* ]]; then
  test "$resolved" = "$version"
else
  [[ "$resolved" == *"-${version:0:12}" ]]
fi
go mod download -json "$module@$resolved" > module.json
go mod verify
archive="$(jq -er .Zip module.json)"
unzip -Z1 "$archive" > entries
if grep -E '(^|/)(gomonty-worker(\.exe)?|[^/]+\.(so|dylib|dll|a|lib))$' entries; then
  echo "Unexpected native code in Go module ZIP" >&2
  exit 1
fi
go install "$module/cmd/gomonty@$resolved"
"$GOBIN/gomonty" prepare download --json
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
jq '{Path,Version,Sum,GoModSum}' module.json
