# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Toluwalase Akinyemi

GO ?= go

# Tool versions are pinned so every machine and CI run the same checks.
GOLANGCI_LINT_VERSION ?= v2.15.0
STATICCHECK_VERSION ?= v0.8.2
GOVULNCHECK_VERSION ?= v1.10.0
GOSEC_VERSION ?= v2.30.0
GO_LICENSES_VERSION ?= v2.0.1
BENCHSTAT_VERSION ?= v0.0.0-20261117185222-4febdb082b2c
# Also pinned in .github/workflows/release.yml.
GORELEASER_VERSION ?= v2.20.6

# Dependency licences compatible with Apache 2.0 (PRD 10.4).
ALLOWED_LICENSES ?= Apache-2.0,MIT,BSD-2-Clause,BSD-3-Clause,ISC,MPL-2.0

# Dependencies reviewed and allowed by name although their licence is not
# in ALLOWED_LICENSES. Each needs the maintainer's approval:
#   github.com/zeebo/blake3  CC0-1.0 (public-domain dedication, no patent
#                            grant); named by PRD 8.2 as the BLAKE3 library.
#   github.com/kardianos/service  Zlib (permissive, compatible with Apache
#                            2.0); named by PRD 7.14 for the service install.
LICENSE_EXCEPTIONS ?= github.com/zeebo/blake3 github.com/kardianos/service

# Build tags that every static check covers, so integration-only code is
# checked too.
TAGS ?= integration

# How long `make fuzz` runs each fuzz target.
FUZZTIME ?= 10s

# Extra flags for `make bench-micro`, such as -count=6 -benchtime=200ms.
BENCHFLAGS ?=

# The macro benchmarks: their scale (full or small), the data disk, where
# results go, and extra harness flags such as --metrics 1,2.
SCALE ?= full
BENCH_DATA ?= /mnt/nvme
BENCH_OUT ?= bench/results/$(shell date -u +%Y-%m-%d)-$(SCALE)
BENCHARGS ?=

# Commit range checked by `make commits`.
RANGE ?= origin/main..HEAD

# Base revision the message registry is compared with by `make messages`.
BASE ?= origin/main

# The race detector needs cgo and a C compiler. Where cgo is unavailable
# (for example Windows without gcc) tests run without it; CI and WSL run
# with it.
RACE ?= $(if $(filter 1,$(shell $(GO) env CGO_ENABLED)),-race,)

.PHONY: test test-integration fuzz bench bench-micro bench-setup bench-build bench-report benchstat lint brand leaktest commits messages licenses vulncheck gosec release-check

## test: unit tests (no Docker needed)
test:
	$(GO) test $(RACE) ./...

## test-integration: unit and database integration tests (needs Docker;
## on Windows, run inside WSL). Select versions with PENTYM_TEST_POSTGRES
## and PENTYM_TEST_MONGODB.
test-integration:
	$(GO) test $(RACE) -tags integration -timeout 30m ./...

## fuzz: run every fuzz target for FUZZTIME each
fuzz:
	$(GO) run ./internal/devtools/fuzzall -time $(FUZZTIME)

## bench-micro: microbenchmarks (chunker, chunk IDs, compression,
## encryption, packs), compared in CI with benchstat
bench-micro:
	$(GO) test -run '^$$' -bench . -benchmem $(BENCHFLAGS) ./...

## bench: the macro benchmarks (PRD 10.3), as root on the machine
## bench/bootstrap.sh prepared, with the bucket in bench/bench.env. Hours
## at SCALE=full; SCALE=small checks every scenario in minutes. Results go
## to BENCH_OUT; then run make bench-report. See bench/README.md.
bench: bench-build
	set -a && . ./bench/bench.env && set +a && $(BENCH_DATA)/bench/harness run --scale $(SCALE) --out $(BENCH_OUT) $(BENCHARGS)

## bench-setup: create the databases' roles and users for the benchmarks
## (once, after bench/bootstrap.sh)
bench-setup: bench-build
	set -a && . ./bench/bench.env && set +a && $(BENCH_DATA)/bench/harness setup

bench-build:
	$(GO) build -o $(BENCH_DATA)/bench/pentym ./cmd/pentym
	$(GO) build -o $(BENCH_DATA)/bench/harness ./bench/harness
	chmod 0755 $(BENCH_DATA)/bench/pentym $(BENCH_DATA)/bench/harness

## bench-report: write each result's summary.md and README's "By the
## numbers" from bench/results
bench-report:
	$(GO) run ./bench/harness report

## benchstat: compare benchmark results OLD and NEW; time regressions over
## 10% are flagged as warnings
benchstat:
	$(GO) run golang.org/x/perf/cmd/benchstat@$(BENCHSTAT_VERSION) $(OLD) $(NEW)
	$(GO) run golang.org/x/perf/cmd/benchstat@$(BENCHSTAT_VERSION) -format csv $(OLD) $(NEW) 2>/dev/null | $(GO) run ./internal/devtools/benchcheck

## lint: go vet, golangci-lint, staticcheck, the licence-header check, the
## documentation check (links, anchors, glossary) and the brand exports
lint:
	$(GO) vet -tags $(TAGS) ./...
	$(GO) run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run ./...
	$(GO) run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) -tags $(TAGS) ./...
	$(GO) run ./internal/devtools/headercheck
	$(GO) run ./internal/devtools/docscheck
	$(GO) run ./internal/devtools/brandexport -check

## brand: make the brand kit's PNG and ICO exports from its SVG masters
## (docs/brand/README.md says how the masters are made)
brand:
	$(GO) run ./internal/devtools/brandexport

## leaktest: secret-leak tests: run pentym with known fake secrets and scan
## every output for them (tests named TestSecretLeak...)
leaktest:
	$(GO) test $(RACE) -count=1 -run 'SecretLeak' ./...

## commits: commit-message and DCO check over RANGE
commits:
	$(GO) run ./internal/devtools/commitcheck $(RANGE)

## messages: message registry check: docs entry for every ID, and no ID
## removed, renamed or reused since BASE
messages:
	$(GO) run ./internal/devtools/msgcheck $(BASE)

## licenses: dependency licence check
licenses:
	GOFLAGS=-tags=$(TAGS) $(GO) run github.com/google/go-licenses/v2@$(GO_LICENSES_VERSION) check ./... --allowed_licenses=$(ALLOWED_LICENSES) $(addprefix --ignore=,$(LICENSE_EXCEPTIONS))

## vulncheck: known vulnerabilities in dependencies and the standard library
vulncheck:
	$(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) -tags $(TAGS) ./...

## gosec: security static analysis
gosec:
	$(GO) run github.com/securego/gosec/v2/cmd/gosec@$(GOSEC_VERSION) -quiet -tags $(TAGS) ./...

## release-check: check the GoReleaser config and build every release
## archive into dist/ as a snapshot, unsigned and published nowhere
release-check:
	$(GO) run github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION) check
	TAP_GITHUB_TOKEN=unused $(GO) run github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION) release --snapshot --clean --skip=sign
