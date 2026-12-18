SHELL := /bin/bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help
# Share one build across the gates and keep measurements serial even with -j.
.NOTPARALLEL:
export GOWORK := off
export REPORT_DIR ?= .maintenance/reports
export BASELINE ?= benchmarks/baseline.json
export SAMPLES ?= 5
override MODULES := $(value MODULES)
override NPM := $(value NPM)
export MODULES NPM
ifneq ($(filter $(CURDIR)/dist $(CURDIR)/dist/% $(CURDIR)/public $(CURDIR)/public/%,$(abspath $(REPORT_DIR))),)
$(error Keep REPORT_DIR outside dist/ and public/)
endif
export TAILSHARE_NETWORK := 0
unexport TAILSHARE_SERVICE_TEST TAILSHARE_BROWSER_TEST TAILSHARE_BROWSER_PERF TAILSHARE_WEB_URL
unexport TAILSHARE_BENCHMARK TAILSHARE_THROUGHPUT TAILSHARE_LARGE TAILSHARE_SINGLE_FAULT
unexport TAILSHARE_FAULT_PERCENT TAILSHARE_EARLY_RETRY TAILSHARE_MIN_PROGRESS_KIB
NODE_BIN := $(or $(NVM_DIR),$(HOME)/.nvm)/versions/node/v$(file <.node-version)/bin
ifneq ($(wildcard $(NODE_BIN)/node),)
export PATH := $(NODE_BIN):$(PATH)
endif
M := scripts/maintenance
.PHONY: help tools deps-check propose integrity web-deps web native build test test-race test-integration benchmark regression security sbom verify release

help:
	@printf '%s\n' \
	  'make deps-check       Report Go, Node, npm and scanner updates and warnings' \
	  'make propose          Test MODULES="module@vX.Y.Z" and/or NPM="name@X.Y.Z" in isolation' \
	  'make security         Scan source, npm, native binaries and shipping WASM' \
	  'make test             Run unit tests and maintenance self-tests' \
	  'make test-race        Run both Go suites with the race detector' \
	  'make test-integration Test the daemon, CLI and browser over private loopback' \
	  'make benchmark        Measure the sender and browser without changing the baseline' \
	  'make regression       Compare medians against BASELINE' \
	  'make sbom             Validate CycloneDX inventories for the CLI, WASM and JS' \
	  'make verify           Run all release checks' \
	  'make release          Verify and stage local archives, inventories and checksums'

tools:
	bash $(M)/tools.sh

deps-check:
	python3 -B $(M)/dependencies.py

propose:
	python3 -B $(M)/propose.py

integrity:
	cmp .node-version .nvmrc
	cd cli; root=$$(go env GOROOT); files=$$("$$root/bin/gofmt" -l cmd internal); \
	  if [[ -n "$$files" ]]; then echo "Run gofmt on $$files" >&2; exit 1; fi
	for mod in cli transport; do \
	  (cd "$$mod"; go mod tidy -diff; go mod verify; go vet -mod=readonly ./...); \
	done
	cd transport && GOOS=js GOARCH=wasm go vet -mod=readonly -tags="$$(cat build-tags.txt)" ./...

web-deps:
	npm ci --ignore-scripts --no-audit --no-fund

web: web-deps
	npm run build
	npm run check:dist

native:
	bash cli/package.sh

build: web native

test: web-deps
	npm test
	for mod in cli transport; do (cd "$$mod"; go test -mod=readonly -short -count=1 ./...); done
	python3 -B -m unittest discover -s $(M) -p 'test_*.py'

test-race:
	for mod in cli transport; do \
	  (cd "$$mod"; GORACE='halt_on_error=1' go test -mod=readonly -race -count=1 ./...); \
	done

test-integration: build
	python3 -B $(M)/processes.py
	cd cli && TAILSHARE_BROWSER_TEST=1 go test -mod=readonly -count=1 -timeout=150s -run '^TestBrowser$$' ./internal/share
	CI=true TAILSHARE_LARGE=receiver TAILSHARE_LARGE_BYTES=67108864 TAILSHARE_OUTAGE_SECONDS=5 \
	  npm run test:e2e -- tests/e2e/large-file.spec.ts --project=mobile-chrome
	CI=true npm run test:e2e

benchmark: web
	python3 -B $(M)/performance.py measure

regression: benchmark
	python3 -B $(M)/performance.py compare

security: tools build
	bash $(M)/security.sh

sbom: tools build
	python3 -B $(M)/artifacts.py sbom

verify: integrity test test-race test-integration deps-check regression sbom security

release: verify
	npm run check:dist
	python3 -B $(M)/artifacts.py release
