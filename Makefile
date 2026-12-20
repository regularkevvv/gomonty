REPO := regularkevvv/gomonty
REVISION ?= 1
export CARGO_TARGET_DIR ?= $(CURDIR)/target

.PHONY: check check-source check-native check-monty refresh-monty stage-runtime runtime-release-check runtime-release-prep import-runtime publish-runtime

check: check-source check-native

check-source:
	bash scripts/check-source.sh

check-native:
	go run ./cmd/gomonty prepare build --source . --json
	CGO_ENABLED=0 go test -count=1 ./...
	go test -race -count=1 ./...
	cd examples && CGO_ENABLED=0 go run ./cmd/example
	$(MAKE) check-monty

check-monty:
	@set -eu; \
	host="$$(rustc -vV | awk '/^host:/ {print $$2}')"; \
	manifest="$$(cargo metadata --locked --format-version=1 --filter-platform "$$host" | jq -er '.packages[] | select(.name == "monty") | .manifest_path')"; \
	cases="$$(dirname "$$manifest")/test_cases"; \
	tmp="$$(mktemp -d)"; trap 'rm -f "$$tmp/traces" "$$tmp/fixtures"; rmdir "$$tmp"' EXIT; \
	CARGO_PROFILE_DEV_DEBUG=0 CARGO_INCREMENTAL=0 cargo run --locked --quiet \
		-p monty-go-ffi --example monty_tracebacks -- "$$cases" > "$$tmp/traces"; \
	python3 scripts/monty-cases.py "$$cases" "$$tmp/traces" > "$$tmp/fixtures"; \
	GOMONTY_TEST_MONTY_TRACES="$$tmp/traces" GOMONTY_TEST_FIXTURES="$$tmp/fixtures" \
		CGO_ENABLED=0 go test -count=1 -run '^TestMonty(Tracebacks|Fixtures)$$' . ./internal/montytest

refresh-monty:
	@test -n "$(MONTY_REV)" || { echo "Pass MONTY_REV=<reviewed 40-character SHA>"; exit 1; }
	python3 scripts/refresh-runtime.py --rev "$(MONTY_REV)" --revision "$(REVISION)"

stage-runtime:
	python3 scripts/refresh-runtime.py --revision "$(REVISION)"

runtime-release-check:
	gh workflow run verify.yml --repo $(REPO) --ref "$$(git branch --show-current)"

runtime-release-prep:
	gh workflow run release-prep.yml --repo $(REPO) --ref main

import-runtime:
	bash scripts/import-runtime.sh "$(PREP_RUN_ID)"

publish-runtime:
	@test -n "$(PREP_RUN_ID)" || { echo "PREP_RUN_ID is required"; exit 1; }
	gh workflow run release.yml --repo $(REPO) --ref main -f prep_run_id="$(PREP_RUN_ID)"

.PHONY: monty-status verify-module
monty-status:
	@set -e; \
	pin="$$(jq -er .monty_commit internal/runtimebundle/manifests/current.json)"; \
	head="$$(gh api repos/pydantic/monty/commits/main --jq .sha)"; \
	printf 'Pinned %s\nMain   %s\n' "$$pin" "$$head"; \
	gh api "repos/pydantic/monty/compare/$$pin...$$head" --jq '{status, ahead_by, behind_by, html_url}'

verify-module:
	bash scripts/verify-module.sh "$(VERSION)"
