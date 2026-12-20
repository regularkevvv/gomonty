#!/usr/bin/env bash
# Copy only authenticated metadata from a successful protected-main build.
set -euo pipefail
cd "$(dirname "$0")/.."
repo=regularkevvv/gomonty
run_id="${1:?provide the release-prep run ID}"
[[ "$run_id" =~ ^[0-9]+$ ]]
run="$(gh api "repos/$repo/actions/runs/$run_id")"
jq -e --arg repo "$repo" '
  .head_repository.full_name == $repo and .head_branch == "main" and
  .event == "workflow_dispatch" and .path == ".github/workflows/release-prep.yml" and
  .conclusion == "success"
' <<<"$run" >/dev/null
sha="$(jq -er .head_sha <<<"$run")"
if [[ "$(git rev-parse HEAD)" != "$sha" || -n "$(git status --porcelain)" ]]; then
  echo "Use a clean branch at the preparation commit $sha." >&2
  exit 1
fi
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
gh run download "$run_id" --repo "$repo" --name runtime-release-package --dir "$work/package"
gh run download "$run_id" --repo "$repo" --name native-source-metadata --dir "$work/source"
test "$(cat "$work/package/prep-run-id.txt")" = "$run_id"
test "$(cat "$work/package/source-sha.txt")" = "$sha"
cmp "$work/source/Cargo.lock" Cargo.lock
cmp "$work/source/internal/ffi/include/monty_go_ffi.h" internal/ffi/include/monty_go_ffi.h
go run ./internal/cmd/runtime-release verify --assets "$work/package/assets" --manifest "$work/package/current.json"
for file in "$work/package/current.json" "$work"/package/assets/*.zip; do
  gh attestation verify "$file" --repo "$repo" --signer-workflow "$repo/.github/workflows/runtime-build.yml" \
    --source-ref refs/heads/main --source-digest "$sha" --deny-self-hosted-runners
done
cp "$work/package/current.json" internal/runtimebundle/manifests/current.json
python3 scripts/refresh-runtime.py --check
go test -count=1 ./internal/runtimebundle
echo "Verified release-prep $run_id for $sha. Review the manifest diff and submit it through a pull request."
