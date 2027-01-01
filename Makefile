# Local gates. CI runs the same checks (.github/workflows/ci.yml).
# Tool versions are pinned here and in CI; install the matching binaries:
#   golangci-lint v2.15.0  https://golangci-lint.run/welcome/install/
#   sqlc          v1.31.1  https://docs.sqlc.dev/en/latest/overview/install.html
#   semgrep       1.178.0  https://semgrep.dev/docs/getting-started/quickstart
#   trivy         v0.75.0  https://trivy.dev/latest/getting-started/installation/
#   trufflehog    v3.99.2  https://github.com/trufflesecurity/trufflehog#floppy_disk-installation
#   python3       any 3.x, standard library only (for docs-lint)
#   node 22 and tsc 6.0.2 (typescript on npm), only for clients-ts-test and clients-conformance
#   node 20.19 or later with npx, for openspec-validate (the CLI comes from npm at a pinned version)
# nilaway and govulncheck need no install: the targets build the pinned versions below
# (govulncheck with go run, nilaway with go install into NILAWAY_BIN_DIR).

.PHONY: lint-raw-sql-fixture cover regenerate-baseline release-record-check release-build release-verify ai-pr-spec-check pin-frozen files-check ignored-check check fmt lint sdk-surface subtestcheck nolint-check nilaway vuln semgrep trivy trivy-canary trufflehog licenses docs-lint openspec-validate adr-index adr-decisions chart-lint test test-changed test-nocache test-notify test-postgres test-s3 bench bench-s3 bench-s3-protocol load e2e e2e-report-checks docs-commands-check e2e-ha e2e-step-user e2e-clis journal-corpus upgrade-test mixed-version-test crash-test soak faults generate build build-launcher image-smoke compose-smoke launcher-pid1-smoke demo checks-agent clients-conformance clients-generate clients-check clients-ts-test pr-body-check change-archived-check test-docs

check: lint sdk-surface subtestcheck nilaway vuln semgrep trivy trufflehog licenses docs-lint openspec-validate release-record-check pin-frozen files-check ignored-check test bench ## Everything CI checks.

fmt: ## Format Go code (gofumpt, gci, golines).
	golangci-lint fmt ./...

lint: ## Strict lint, tidy and generated-code checks for Go.
	go mod tidy -diff
	sqlc diff
	$(MAKE) --no-print-directory clients-check
	go test ./internal/pulumijournal/internal/gen/ -run TestGenerateMatchesCommittedFile -count=1
	python3 -I scripts/runner-deps-guard.py --selftest
	python3 -I scripts/runner-deps-guard.py
	python3 -I scripts/module-age-gate.py --selftest
	python3 -I scripts/module-age-gate.py
	go test -count=1 ./internal/adrnumbers
	python3 -I scripts/cover-summary.py --selftest
	python3 -I scripts/code-tools-hook.py --selftest
	golangci-lint run ./...
	$(MAKE) lint-raw-sql-fixture

# The fixture in testdata/lint-raw-sql runs raw SQL in each way that the rule of
# .golangci.yml refuses: on a handle, through an interface and through an
# embedded handle. The linter must report each line that the fixture marks
# "// finding", and no other line, or the rule does not work. golangci-lint run
# ./... skips the fixture, because Go tools skip a testdata directory.
RAW_SQL_FIXTURE := testdata/lint-raw-sql

lint-raw-sql-fixture: ## The lint rule for raw SQL must flag each marked line of testdata/lint-raw-sql, and no other, or the rule is not trusted.
	@want=$$(grep -n '// finding' $(RAW_SQL_FIXTURE)/raw.go | cut -d: -f1 | sort -n | tr '\n' ' '); \
	got=$$(golangci-lint run ./$(RAW_SQL_FIXTURE)/ 2>&1 | grep 'forbidigo' | sed -n 's|^$(RAW_SQL_FIXTURE)/raw.go:\([0-9]*\):.*|\1|p' | sort -un | tr '\n' ' '); \
	if [ "$$want" != "$$got" ]; then \
		echo "lint-raw-sql-fixture: the linter flagged the lines [$$got], the fixture marks [$$want]"; exit 1; \
	fi; \
	echo "lint-raw-sql-fixture: the linter flagged each of the lines [$$got]"

# After merging SDK changes, run go run ./cmd/sdksurface -write on the
# merged tree. Review api.txt, delete obsolete lines from baseline.txt,
# fix new findings and run make sdk-surface again.
sdk-surface: ## Check the SDK snapshot and the baseline of known findings.
	go run ./cmd/sdksurface

subtestcheck: ## Report a t.Error or t.Fatal that follows a parallel t.Run and reads a variable that the subtest writes.
	go run ./cmd/subtestcheck .

# The ref that nolint-check compares the branch with.
BASE ?= origin/main

nolint-check: ## Fail when the lines added since BASE (default origin/main) carry a suppression marker. Not part of check: CI skips it for the label nolint-approved.
	./scripts/check-nolint.sh '$(BASE)'

# The same build tags as .golangci.yml, so the e2e and upgrade packages are checked too.
# soak and launcherpid1 check the soak run and the launcher PID 1 steps; make check runs neither.
ANALYSIS_TAGS := e2e,upgrade,soak,launcherpid1
# A version before 2026-12-02 can drop an internal crash of nilaway without a
# report, and the run then passes. Do not go back to one.
NILAWAY_MOD   := go.uber.org/nilaway/cmd/nilaway@v0.0.0-20261213012403-661e0dd3a60c
GOVULNCHECK   := go run golang.org/x/vuln/cmd/govulncheck@v1.8.0

# nilaway holds the whole program in memory. With the default GOGC it grew to
# 13.9 GB and the kernel killed it in a 15 GB container. A lower GOGC and a
# soft memory limit keep it inside such a container, at some extra CPU time.
# Set NILAWAY_GOGC or NILAWAY_GOMEMLIMIT to change them. The limit is soft:
# the heap grows past it when the analysis needs more.
NILAWAY_GOGC      ?= 25
NILAWAY_GOMEMLIMIT ?= 12GiB
# The seconds between two lines of memory use in the log of the analysis.
NILAWAY_MEM_INTERVAL ?= 30

# The packages that nilaway reports on; test-changed sets only the changed ones.
NILAWAY_PKGS ?= ./...
# With the default ./..., the target runs nilaway in NILAWAY_SHARDS groups, one
# after the other, so that one run holds fewer packages in memory. The memory
# follows the test variants: for the external tests of a package, the go command
# builds each package between the test and the package one more time. The weight
# of a package is thus the number of the Go files of the package and of all its
# test variants, and scripts/go-test-shard.py gives each group about the same
# weight. A split by the dependency order put almost all of the variants into
# the first group, and this group used all the memory of the CI runner.
# The target prints each group before it runs it. The split should lose no
# finding: nilaway passes its inference to the next package as an analysis
# fact, so a run analyzes each dependency of its group from source too and
# reports only on the group. Set NILAWAY_SHARDS=1 for one run over all
# packages.
NILAWAY_SHARDS ?= 3

# A stall must fail the step with a log before the CI job timeout cancels the
# job, because a canceled job loses its log. The target builds nilaway first
# and runs the build and the binary each under timeout. The limits together
# stay below the job timeout. A line with the time comes before each phase,
# so that the log shows which phase stopped. On SIGQUIT the Go runtime prints the
# stacks of all goroutines and exits with an error. Where timeout is not
# installed (some macOS machines), nilaway runs without a time limit.
NILAWAY_BIN_DIR ?= /var/tmp/opendustpan-tools
# NILAWAY_TIMEOUT is the limit of one group. The install limit and the limits
# of the groups, each with its minute to kill, stay below the 30-minute job
# timeout of CI.
NILAWAY_TIMEOUT ?= 6m
NILAWAY_INSTALL_TIMEOUT ?= 5m

nilaway: ## Nil-panic analysis of our packages; dependencies are read but not reported.
	@echo "nilaway: install start $$(date -u +%H:%M:%SZ)"
	limit=; if command -v timeout >/dev/null 2>&1; then limit="timeout --signal=QUIT --kill-after=1m $(NILAWAY_INSTALL_TIMEOUT)"; fi; \
	GOBIN=$(NILAWAY_BIN_DIR) $$limit go install $(NILAWAY_MOD)
	@echo "nilaway: analysis start $$(date -u +%H:%M:%SZ)"
	limit=; if command -v timeout >/dev/null 2>&1; then limit="timeout --signal=QUIT --kill-after=1m $(NILAWAY_TIMEOUT)"; fi; \
	if command -v free >/dev/null 2>&1; then \
		while sleep $(NILAWAY_MEM_INTERVAL); do free -m | awk -v t="$$(date -u +%H:%M:%SZ)" '/^Mem:/ {print "nilaway: memory " t " used " $$3 " MiB, available " $$7 " MiB"}'; done & \
		watcher=$$!; trap 'pkill -P $$watcher 2>/dev/null; kill $$watcher 2>/dev/null' EXIT; \
	fi; \
	shards=$(NILAWAY_SHARDS); pkgs="$(NILAWAY_PKGS)"; \
	if [ "$(NILAWAY_PKGS)" = "./..." ] && [ "$$shards" -gt 1 ]; then \
		pkgs=$$(go list -tags $(ANALYSIS_TAGS) ./...) || exit 1; \
		files=$$(go list -tags $(ANALYSIS_TAGS) -test -deps -f '{{with .Module}}{{if .Main}}{{or $$.ForTest $$.ImportPath}} {{len $$.GoFiles}}{{end}}{{end}}' ./...) || exit 1; \
		weights="$(NILAWAY_BIN_DIR)/nilaway-weights.txt"; \
		printf '%s\n' "$$files" | awk 'NF == 2 {w[$$1] += $$2} END {for (p in w) print p, w[p]}' > "$$weights" || exit 1; \
	else \
		shards=1; \
	fi; \
	for i in $$(seq 1 $$shards); do \
		group="$$pkgs"; \
		if [ "$$shards" -gt 1 ]; then \
			group=$$(printf '%s\n' $$pkgs | python3 -I scripts/go-test-shard.py --times "$$weights" "$$i/$$shards") || exit 1; \
		fi; \
		echo "nilaway: group $$i of $$shards start $$(date -u +%H:%M:%SZ), $$(printf '%s\n' $$group | wc -l) entries:"; \
		printf '  %s\n' $$group; \
		GOGC=$(NILAWAY_GOGC) GOMEMLIMIT=$(NILAWAY_GOMEMLIMIT) GOFLAGS=-tags=$(ANALYSIS_TAGS) $$limit $(NILAWAY_BIN_DIR)/nilaway -include-pkgs=opendustpan.org/opendustpan $$group || exit 1; \
	done; \
	echo "nilaway: $$shards of $$shards groups passed $$(date -u +%H:%M:%SZ)"

vuln: ## Known vulnerabilities in the code paths we call (reads the database at vuln.go.dev).
	$(GOVULNCHECK) -tags $(ANALYSIS_TAGS) ./...

# The rule packs come from the Semgrep registry on each run. No metrics are sent.
# use-of-md5 is excluded: gosec reports the same lines, and each one has a
# nolint with its reason.
#
# The second scan runs the local rules in .semgrep. It ignores .semgrepignore
# files and the Semgrep default ignores, which skip test files, because the
# rules in .semgrep are about test files.
#
# The third and the fourth command run the test cases of the rules
# tests-no-wall-clock-assertion and store-no-raw-sql-call: each ruleid line
# must match and each ok line must not.
semgrep: ## Semgrep registry rules for Go, the Dockerfile, the workflows and secrets.
	semgrep scan --error --metrics=off --disable-version-check --quiet \
		--config p/golang --config p/dockerfile --config p/github-actions --config p/secrets \
		--exclude-rule go.lang.security.audit.crypto.use_of_weak_crypto.use-of-md5 .
	semgrep scan --error --metrics=off --disable-version-check --quiet \
		--x-ignore-semgrepignore-files --config .semgrep .
	semgrep --test --metrics=off --disable-version-check \
		--config .semgrep/tests-no-wall-clock-assertion.yml .semgrep/tests-no-wall-clock-assertion.go
	semgrep --test --metrics=off --disable-version-check \
		--config .semgrep/store-no-raw-sql-call.yml .semgrep/store-no-raw-sql-call.go

# The vulnerability database and the misconfiguration checks come from
# mirror.gcr.io on each run. No telemetry is sent. Each accepted finding is an
# entry in .trivyignore.yaml, scoped by path, with its reason in statement.
#
# The license scan writes a JSON report, and scripts/trivy-license-gate.py checks
# it. The gate fails on an unknown, restricted (HIGH, for example GPL) or
# forbidden (CRITICAL, for example AGPL) license. It passes a notice license
# (LOW: MIT, BSD, Apache-2.0) and a reciprocal license (MEDIUM: MPL-2.0), which
# docs/research/licenses.md accepts. The scan does not filter by --severity: that
# filter also drops the LOW results, so the scan found nothing and still passed.
# Trivy reads the license of a Go module from the module cache, so go mod download
# runs first. The gate also fails when a go.mod requirement has no license result,
# so an empty cache cannot pass. The canary fixture under testdata/trivy-canary
# requires a GPL module. The gate must flag it, or the scan is not trusted. The
# real scan skips that fixture, so it does not fail on the fixture.
TRIVY_CANARY_MODULE := github.com/xen0n/gosmopolitan@v1.3.0
TRIVY_LICENSE_FLAGS := --scanners license --disable-telemetry --skip-version-check --no-progress

trivy: ## Trivy: known vulnerabilities in dependencies, misconfigurations (Dockerfile, Helm chart output), secrets in the tree, and dependency licenses.
	trivy fs --scanners vuln,misconfig,secret --exit-code 1 --ignorefile .trivyignore.yaml \
		--disable-telemetry --skip-version-check --no-progress .
	go mod download
	go mod download $(TRIVY_CANARY_MODULE)
	mkdir -p bin
	trivy fs $(TRIVY_LICENSE_FLAGS) --skip-dirs testdata/trivy-canary \
		--format json --output bin/trivy-license.json .
	python3 -I scripts/trivy-license-gate.py gate bin/trivy-license.json go.mod
	$(MAKE) trivy-canary

trivy-canary: ## Trivy license canary: the gate must flag the GPL fixture in testdata/trivy-canary, or the scan is not trusted.
	go mod download $(TRIVY_CANARY_MODULE)
	mkdir -p bin
	trivy fs $(TRIVY_LICENSE_FLAGS) --format json --output bin/trivy-canary.json testdata/trivy-canary
	python3 -I scripts/trivy-license-gate.py canary bin/trivy-canary.json

# Scans the commits that HEAD reaches, not the uncommitted files. Each
# candidate is sent to its provider for verification. "unknown" is a candidate
# that could not be verified (for example, the provider did not answer).
# Exit code 1 means a verified secret, or an unknown result after three runs.
# .trufflehog-exclude-paths.txt lists files that are known false positives,
# one regular expression per line. Each entry needs the owner's approval.
# Each entry stays only because an old commit holds a fake credential in that
# path. A test builds a fake credential with internal/fakecred, and a raw one
# carries a trufflehog:ignore tag with a reason. Do not add a path.
# Scan only the commits after TRUFFLEHOG_BASE, the commit where HEAD left the
# base branch. Without --since-commit, TruffleHog reads the commits of every
# ref in its clone, also with --branch, so a commit on another branch could
# fail the scan. TRUFFLEHOG_BASE defaults to the merge base of HEAD and
# origin/main. CI sets it from the event: the base branch of a pull request,
# the base of a merge group, or the commit before a push.
# An unknown result gets up to two more runs, and a verified result fails at once.
export TRUFFLEHOG_BASE
trufflehog: ## TruffleHog: verified secrets in the commits after the base branch.
	python3 -I scripts/trufflehog-gate.py --selftest
	base="$${TRUFFLEHOG_BASE:-$$(git merge-base HEAD origin/main)}" && \
	python3 -I scripts/trufflehog-gate.py scan "--base=$$base" -- trufflehog git file://. --branch=HEAD --results=verified,unknown --no-update --exclude-paths=.trufflehog-exclude-paths.txt

# The same platform pairs as the release tool (cmd/release). The release archives
# and the container image ship these files (third_party_licenses/).
RELEASE_PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64

licenses: ## Each module linked into the binary has a license file to ship, on each release platform.
	./scripts/third-party-licenses.sh --selftest
	./scripts/third-party-licenses.sh --check $(RELEASE_PLATFORMS)

# Prose that ADR 14 holds to ASD-STE100. Accepted ADRs before ADR 14 are exempt:
# ADR 1 forbids editing them.
STE_LINT  := python3 -I .agents/skills/asd-ste100/scripts/ste-lint.py
DOCS      := $(wildcard README.md CLAUDE.md .agents/skills/adr/SKILL.md internal/store/AGENTS.md internal/api/AGENTS.md GLOSSARY.md CONTRIBUTING.md SECURITY.md SUPPORT.md docs/guides/*.md docs/reference/*.md docs/explanation/*.md docs/release-notes/README.md docs/release-notes/unreleased/*.md)
DOCS_ADRS := $(shell ls docs/adr/*.md | awk -F/ 'substr($$3, 1, 4) + 0 >= 14')

# Words that claim quality instead of showing it, and emoji. The list and its
# self-test are in the script.
BANNED    := python3 -I scripts/docs-banned-words.py
ADR_DECISIONS := python3 -I scripts/adr-decisions.py

# The change links between ADRs and the generated docs/adr/INDEX.md. ADR 296
# is the first ADR with a "Changes:" list. The older ADRs have only the
# "Changed by:" items of their links.
ADR_INDEX := python3 -I scripts/adr-index.py --changes-from 296

# The release notes: one page, and one file for each later entry.
RELEASE_NOTES := python3 -I scripts/release-notes.py

docs-lint: ## ASD-STE100 structural rules, banned words and the Repowise decisions file of the ADRs, for README, CLAUDE.md, GLOSSARY.md, the community files, the guides, the reference, the explanations, the release note entries and ADRs from 14 on.
	$(STE_LINT) $(DOCS) $(DOCS_ADRS)
	$(BANNED) --selftest
	$(BANNED) $(DOCS) $(DOCS_ADRS)
	$(ADR_DECISIONS) --selftest
	$(ADR_DECISIONS) --check
	python3 -I scripts/adr-index.py --selftest
	$(ADR_INDEX) --check
	$(RELEASE_NOTES) --selftest
	$(RELEASE_NOTES) --check
	@if grep -rn '^TBD' openspec/specs; then echo 'openspec/specs: a Purpose is a placeholder. Write a real Purpose.'; exit 1; fi

.PHONY: release-notes
release-notes: ## Print the release notes since the last build: docs/release-notes/unreleased.md, then each entry of docs/release-notes/unreleased/.
	@$(RELEASE_NOTES)

adr-decisions: ## Write .repowise/decisions.yaml, the accepted decisions for Repowise, from docs/adr. docs-lint fails when the file is not current.
	$(ADR_DECISIONS)

# The OpenSpec CLI at the version that openspec/project.md names. Without these
# variables it sends usage data to its own server and asks npm for a newer
# version. With them, the only network use is the download of the pinned
# package.
OPENSPEC := OPENSPEC_TELEMETRY=0 DO_NOT_TRACK=1 OPENSPEC_NO_UPDATE_CHECK=1 npx --yes @fission-ai/openspec@1.15.0

openspec-validate: ## Validate every OpenSpec change and spec (openspec validate --all). Needs node 20.19 or later.
	$(OPENSPEC) validate --all --no-interactive

# With no VERSION there is no tag to check, so the target runs the cases that
# exist without one: the script against an empty record, a record of another
# version, a record with a CR or a NUL byte, and a missing record. With
# VERSION=vX.Y.Z on the command line it checks the record for that tag, as a
# release does. A VERSION in the environment does not change the mode.
ifeq ($(origin VERSION),command line)
release-record-check: export RELEASE_VERSION := $(VERSION)
endif
release-record-check: ## Check the release record: the cases that need no tag, or VERSION=vX.Y.Z for a tag.
ifeq ($(origin VERSION),command line)
	./scripts/check-release-record.sh "$$RELEASE_VERSION"
else
	go test ./internal/releaserecord -run 'TestCheckReleaseRecordRefuses|TestReleaseRecordTargetMode' -count=1
	go test ./internal/release -run 'TestBuildChecksTheRecordFirst' -count=1
endif

# The release archives of one version: make release-build VERSION=v0.1.0. The
# archives and SHA256SUMS go to RELEASE_DIR. The release tool (cmd/release)
# refuses a version that the release record does not list. The version goes to
# the tool through the environment, so that a shell never reads it as code.
RELEASE_DIR ?= /var/tmp/opendustpan-release/$(VERSION)

release-build: export RELEASE_VERSION := $(VERSION)
release-build: export RELEASE_OUT := $(RELEASE_DIR)
release-build: ## Build the four release archives and SHA256SUMS: VERSION=vX.Y.Z, in RELEASE_DIR.
	go run ./cmd/release build "$$RELEASE_VERSION" "$$RELEASE_OUT"

release-verify: export RELEASE_VERSION := $(VERSION)
release-verify: export RELEASE_OUT := $(RELEASE_DIR)
release-verify: ## Check the archives and SHA256SUMS of one version: VERSION=vX.Y.Z, in RELEASE_DIR.
	go run ./cmd/release verify "$$RELEASE_VERSION" "$$RELEASE_OUT"

# The pull request body and the author email of each commit of the pull
# request, one per line. They have no defaults: CI passes both files, and a
# local run passes its own files. Not part of check: the check needs a pull
# request, and a local run has none.
# The recipe reads both paths from the environment, never from the command
# text. make exports a variable that came from the environment or from the
# command line, so a path that holds a quote, a space or a shell word stays one
# word and cannot escape into the command. The empty check and the two reads
# use "$$VAR", which the shell expands; no value is pasted into the command.
export PR_BODY_FILE PR_COMMITS_FILE
ai-pr-spec-check: ## Check the OpenSpec link or maintenance evidence of an AI-authored pull request (needs PR_BODY_FILE and PR_COMMITS_FILE).
	@if [ -z "$$PR_BODY_FILE" ] || [ -z "$$PR_COMMITS_FILE" ]; then echo "usage: make ai-pr-spec-check PR_BODY_FILE=<body-file> PR_COMMITS_FILE=<commits-file>" >&2; exit 1; fi
	bash scripts/check-ai-pr-spec.sh "$$PR_BODY_FILE" "$$PR_COMMITS_FILE"

# The PR body check reads the body from a file, so CI writes the body to a file
# first. PR_BODY_FILE has no default: the target refuses to run without it.
pr-body-check: ## Check that the PR body in PR_BODY_FILE names an issue or says No issue.
ifeq ($(strip $(PR_BODY_FILE)),)
	@echo "usage: make pr-body-check PR_BODY_FILE=<file with the PR body>" >&2
	@exit 1
else
	./scripts/check-pr-body.sh '$(PR_BODY_FILE)'
endif

# The base ref has no default: the target refuses to run without it.
change-archived-check: ## Fail when this branch completes an OpenSpec change and does not archive it (BASE_REF=origin/main).
ifeq ($(strip $(BASE_REF)),)
	@echo "usage: make change-archived-check BASE_REF=<base ref, for example origin/main>" >&2
	@exit 1
else
	./scripts/check-change-archived.sh '$(BASE_REF)'
endif

adr-index: ## Write docs/adr/INDEX.md from the change links of the ADRs.
	$(ADR_INDEX)

chart-lint: ## Lint and render the Helm chart (helm lint, helm template, kubeconform). Needs helm and kubeconform; not part of check.
	./scripts/chart-lint.sh --selftest
	./scripts/chart-lint.sh

# GO_TEST_TIMEOUT is the limit for each package in test-ci-other, cover and
# test-changed. pkg/dustpan takes 6 to 17 minutes under -race on a CI runner with
# 4 cores, by the speed of the runner, and a slow runner needed more than 20
# minutes. The limit gives time and does not fix the cause. It stays below the
# 60 minutes of the go-shard job of CI, so that a stalled test still fails with
# its stacks.
GO_TEST_TIMEOUT := 35m

# TEST_TIMEOUT is the limit for each package in test, test-nocache,
# test-postgres, bench and test-s3: each target that runs whole
# packages. A target that runs one named test keeps the go test default. The
# first three targets run the store packages together with all other
# packages. In a session container with 4 CPUs and 15 GB, pkg/dustpan took
# 1371 s, internal/store/sqlite 1721 s and internal/store/postgres 1405 s, each one
# alone, so a limit of 20m failed every run. The CI targets keep GO_TEST_TIMEOUT and
# STORE_TEST_TIMEOUT. Set TEST_TIMEOUT to change the limit.
TEST_TIMEOUT ?= 45m

# The tests run with the race detector on for all code. The checkptr checks
# that -race adds stay on too: the SQLite driver passes them.
RACE_TEST_FLAGS := -race

test: ## Go tests; the PostgreSQL suite is skipped unless DUSTPAN_TEST_POSTGRES_URL is set. A package whose code, files and environment did not change gives its cached result.
	go test $(RACE_TEST_FLAGS) -timeout $(TEST_TIMEOUT) ./...

test-changed: ## Quick local check, not complete; CI runs all checks. go build ./..., the fast repository checks, golangci-lint and nilaway on the packages changed since the merge base with BASE (default origin/main), exhaustruct on the packages that import a package with a changed exported struct, go vet of the packages with a build tag (such as e2e) that import a changed package, the tests that read the Go files of other packages, the rules in .semgrep on the changed files, and go test without -race on them and on the packages whose tests import them. The store suites run only when pkg/store/ or internal/store/ changes.
	python3 -I scripts/test-changed.py --base '$(BASE)' --timeout $(GO_TEST_TIMEOUT)

test-nocache: ## Go tests as in test, but every package runs again. CI does the same on main every 2 hours, with test-ci-other and test-ci-store, to find flaky tests.
	go test $(RACE_TEST_FLAGS) -count=1 -timeout $(TEST_TIMEOUT) ./...

# CI runs the two store packages in jobs of their own, one for each package, so
# that they do not share the 4 cores of a runner with each other or with the
# other packages. GO_TEST_COUNT=-count=1 runs every package again, as the
# schedule of CI does.
STORE_TEST_PKGS := opendustpan.org/opendustpan/internal/store/sqlite opendustpan.org/opendustpan/internal/store/postgres
GO_TEST_COUNT ?=

# STORE_TEST_TIMEOUT is the limit of test-ci-store only, sized for one store
# package on a CI runner: internal/store/postgres alone took more than 20 minutes
# there. It is not a fix of that time, and GO_TEST_TIMEOUT stays the limit of
# test-ci-other.
STORE_TEST_TIMEOUT := 30m

# STORE_TEST_PARALLEL is the -parallel of test-ci-store. Many cases of the store
# suites wait, for example 20 s for the lease of a restore to run out, and hold
# one of the GOMAXPROCS slots of the default while they wait. 16 lets the other
# cases run in that time: internal/store/sqlite under -race on 4 cores took 447 s at
# 16 and 552 s at 4. The PostgreSQL job raises max_connections for it.
STORE_TEST_PARALLEL := 16

# GO_TEST_SHARD selects one shard of the packages of test-ci-other, for
# example GO_TEST_SHARD=2/4. Each shard of the go job of CI sets it.
# scripts/go-test-shard.py gives each shard about the same test time. Empty
# means all packages.
GO_TEST_SHARD ?=

test-ci-other: ## Go tests as in test, without the two store packages; the shards of the go job of CI run it with GO_TEST_SHARD.
	go list ./... >/dev/null
	python3 -I scripts/go-test-shard.py --selftest
	pkgs=$$(go list ./... | grep -v -x -F $(addprefix -e ,$(STORE_TEST_PKGS)) | python3 -I scripts/go-test-shard.py $(GO_TEST_SHARD)) || exit 1; \
	test -n "$$pkgs" || { echo "test-ci-other: no package to test"; exit 1; }; \
	go test $(RACE_TEST_FLAGS) $(GO_TEST_COUNT) -timeout $(GO_TEST_TIMEOUT) $$pkgs

# COVER_FLAGS: a fast coverage pass has no -race and no -count. Set mode
# counts a block once, and that is enough for a percentage. Atomic mode is
# needed only with -race.
COVER_FLAGS ?= -covermode=set

cover: ## Fast coverage pass for the packages of test-ci-other, without -race: writes coverage.out and prints a table, also when a test fails. The exit status is the one of go test. In CI, GITHUB_STEP_SUMMARY gets the same table.
	go list ./... >/dev/null
	python3 -I scripts/cover-summary.py --selftest
	status=0; \
	go test $(COVER_FLAGS) -coverprofile=coverage.out -timeout $(GO_TEST_TIMEOUT) $$(go list ./... | grep -v -x -F $(addprefix -e ,$(STORE_TEST_PKGS))) || status=$$?; \
	python3 -I scripts/cover-summary.py coverage.out || test $$status -ne 0 || status=1; \
	exit $$status

# The Go tests that compare code with a file under docs/. The lint job of CI
# runs them on each event, so a docs-only change needs no go job. A package
# with a Go file that names a path under docs/ must be in DOCS_TEST_PKGS, and
# each name in DOCS_TEST_RUN must be a test of one of these packages
# (TestDocsReadersRunInTestDocs in cmd/opendustpan checks both).
DOCS_TEST_PKGS := ./cmd/opendustpan/ ./deploy/helm/charttest/ ./internal/adrnumbers/ ./internal/agent/ ./internal/api/runnerapi/ ./internal/api/tfe/ ./internal/cli/ ./internal/coderules/ ./internal/releaserecord/ ./pkg/access/ ./pkg/accesstoken/ ./pkg/backup/ ./pkg/gate/ ./pkg/dustpan/ ./pkg/profile/profiletest/ ./pkg/profile/
DOCS_TEST_RUN := ^(TestJobTokenGuideListsTheRoutes|TestDocsRoutesAreServed|TestValuesReference|TestCheckRealTree|TestRunnerAPIDocStatesTheCancelBound|TestEndpointListMatchesRoutes|TestConfigurationReference|TestCatalogMatchesCode|TestInstallGuideArchiveSectionPromisesNoDownload|TestInstallGuideReleaseSection|TestEveryReasonHasATextInTheGuide|TestModelFormatsGuide_ExamplesParse|TestGuideListsEachSensitiveAction|TestGuideHasTheRepairStatements|TestGuideNamesEachFailureCause|TestPathSetGlobSamples|TestOpenAcceptsEachDocument|TestRefusalReasonsAreInTheGuide)$$

test-docs: ## The Go tests that compare code with the docs; the lint job of CI runs it on each event.
	go test -run '$(DOCS_TEST_RUN)' $(DOCS_TEST_PKGS)

# STORE_TEST_SHARD selects one shard of the top-level tests of the store
# package, for example STORE_TEST_SHARD=2/3. Each shard of a store job of CI
# sets it. scripts/go-test-shard.py gives each shard about the same test time
# from the time file STORE_TEST_TIMES. Each shard is a process of its own: the
# SQLite driver takes one lock of the process for each memory allocation, so
# more processes run more cases at a time. Empty means the whole package.
STORE_TEST_SHARD ?=

# STORE_TEST_TIMES names the time file of the store shards. The test-times job
# of CI gets it from the newest run on main (.github/actions/test-times-save).
# Empty means no time file: each test goes to a shard by the hash of its name.
STORE_TEST_TIMES ?=

# STORE_TEST_JSON names a file for the go test -json output of a shard. The
# terminal still shows the text of a run without -v
# (scripts/go-test-json-text.py), and the job summary lists the slowest tests.
# The store jobs of CI set it and keep the file as an artifact, so the time
# files come from CI runs (go-test-shard.py --times-from-json). Empty means no
# file.
STORE_TEST_JSON ?=

test-ci-store: ## Go tests of one store package, STORE=sqlite or STORE=postgres, all or one shard (STORE_TEST_SHARD=1/3); the store jobs of CI run it.
	@case "$(STORE)" in sqlite|postgres) ;; *) echo "set STORE=sqlite or STORE=postgres"; exit 1 ;; esac
ifeq ($(strip $(STORE_TEST_SHARD)),)
	go test $(RACE_TEST_FLAGS) $(GO_TEST_COUNT) -parallel $(STORE_TEST_PARALLEL) -timeout $(STORE_TEST_TIMEOUT) ./internal/store/$(STORE)/
else
	python3 -I scripts/go-test-shard.py --selftest
	tests=$$(go test $(RACE_TEST_FLAGS) -list '.*' ./internal/store/$(STORE)/ | grep '^Test' | python3 -I scripts/go-test-shard.py --times $(if $(strip $(STORE_TEST_TIMES)),"$(STORE_TEST_TIMES)",/dev/null) $(STORE_TEST_SHARD)) || exit 1; \
	test -n "$$tests" || { echo "test-ci-store: no test in shard $(STORE_TEST_SHARD)"; exit 1; }; \
	run="^($$(echo $$tests | tr ' ' '|'))$$"; \
	if [ -z "$(STORE_TEST_JSON)" ]; then \
		exec go test $(RACE_TEST_FLAGS) $(GO_TEST_COUNT) -parallel $(STORE_TEST_PARALLEL) -timeout $(STORE_TEST_TIMEOUT) -run "$$run" ./internal/store/$(STORE)/; \
	fi; \
	python3 -I scripts/go-test-json-text.py --selftest || exit 1; \
	exec python3 -I scripts/go-test-json-text.py --run "$(STORE_TEST_JSON)" -- \
		go test -json $(RACE_TEST_FLAGS) $(GO_TEST_COUNT) -parallel $(STORE_TEST_PARALLEL) -timeout $(STORE_TEST_TIMEOUT) -run "$$run" ./internal/store/$(STORE)/
endif

test-postgres: ## Go tests including PostgreSQL (needs DUSTPAN_TEST_POSTGRES_URL).
	@test -n "$$DUSTPAN_TEST_POSTGRES_URL" || (echo "set DUSTPAN_TEST_POSTGRES_URL" && exit 1)
	go test $(RACE_TEST_FLAGS) -count=1 -timeout $(TEST_TIMEOUT) ./internal/store/postgres/...

test-notify: ## Go tests of the notification scope change; the store suites need a long timeout.
	go test -timeout 60m ./pkg/notify/... ./internal/subscriptionsvc/... ./internal/api/notifications/... ./internal/store/sqlite/ ./internal/store/postgres/

bench: ## Fast benchmarks (delta apply, gzip, checkpoint store) with one iteration each; proves they compile and run.
	go test -run '^$$' -bench . -benchtime 1x -timeout $(TEST_TIMEOUT) ./pkg/stack/ ./internal/store/sqlite/

load: ## Run the load harness against a self-started server and write load-report.json (SQLite default; set DUSTPAN_TEST_POSTGRES_URL for PostgreSQL). Not part of check.
	go run ./load -out load-report.json

bench-s3: ## S3 latency benchmark: MinIO, Garage, PostgreSQL 18 and Toxiproxy in containers pinned by digest (needs Docker; BENCH_S3_ARGS, BENCH_S3_OUT; see docs/reference/s3-latency-benchmark.md). Not part of check.
	scripts/bench-s3.sh

bench-s3-protocol: ## Protocol run of the blob families: old and new path, 10,000 operations and 5 alternating runs each (needs Docker; see docs/reference/blob-write-benchmark-record.md). Not part of check.
	BENCH_S3_MODE=protocol scripts/bench-s3.sh

test-s3: ## Go tests in pkg/blob/s3 against a live S3-compatible server (needs DUSTPAN_TEST_S3_*).
	@test -n "$$DUSTPAN_TEST_S3_ENDPOINT" && test -n "$$DUSTPAN_TEST_S3_BUCKET" && test -n "$$DUSTPAN_TEST_S3_ACCESS_KEY" && test -n "$$DUSTPAN_TEST_S3_SECRET_KEY" || (echo "set DUSTPAN_TEST_S3_ENDPOINT, DUSTPAN_TEST_S3_BUCKET, DUSTPAN_TEST_S3_ACCESS_KEY and DUSTPAN_TEST_S3_SECRET_KEY" && exit 1)
	go test $(RACE_TEST_FLAGS) -count=1 -timeout $(TEST_TIMEOUT) ./pkg/blob/s3/...

# E2E_TEST_JSON names a file for the go test -json output of make e2e, as
# STORE_TEST_JSON does for the store shards. The e2e job of CI sets it and
# keeps the file as an artifact, for the times of the CLI chains and steps.
# Empty means no file.
E2E_TEST_JSON ?=

# E2E_SHARD selects one shard of the top-level e2e tests, for example
# E2E_SHARD=2/3. Each shard of the e2e job of CI sets it, on a runner of its
# own: the suite is bound by the CPU of one runner. scripts/go-test-shard.py
# gives each shard about the same test time from the time file E2E_TEST_TIMES.
# A shard runs no report check (E2E_REPORT_CHECKS=later): the e2e job runs
# make e2e-report-checks on the reports of all shards. Empty means the whole
# suite, with the report checks at the end of TestCLIs.
E2E_SHARD ?=

# E2E_TEST_TIMES names the time file of the e2e shards, as STORE_TEST_TIMES
# does for the store shards. Empty means no time file.
E2E_TEST_TIMES ?=

# E2E_FOCUS runs one scenario of the suite: make e2e E2E_FOCUS=job-proxy-sandbox-route
# passes -run with the value as the pattern of the suite. Empty runs all.
E2E_FOCUS ?=

E2E_GO_TEST = go test $(if $(strip $(E2E_TEST_JSON)),-json) -tags e2e $(RACE_TEST_FLAGS) -count=1 -parallel 16 -timeout 60m
# Several tests build the server binary, without -race. Two go commands that run at
# the same time compile the same packages two times, so one compile runs before the
# tests and the builds in the tests only link. A run of one scenario does not need it.
E2E_COMPILE = go build -o /dev/null ./cmd/opendustpan
E2E_TEXT = $(if $(strip $(E2E_TEST_JSON)),python3 -I scripts/go-test-json-text.py --slowest 25 --run "$(E2E_TEST_JSON)" --)

e2e: ## Drive real Pulumi CLI and OpenTofu versions against the server (downloads CLIs; see e2e/doc.go), all or one shard (E2E_SHARD=1/3), or one scenario (E2E_FOCUS=<pattern>). Not part of check; CI runs it as its own job.
ifneq ($(strip $(E2E_TEST_JSON)),)
	python3 -I scripts/go-test-json-text.py --selftest
endif
ifeq ($(strip $(E2E_FOCUS)),)
	$(E2E_COMPILE)
endif
ifeq ($(strip $(E2E_SHARD)),)
	$(E2E_TEXT) $(E2E_GO_TEST) $(if $(strip $(E2E_FOCUS)),-run '^($(E2E_FOCUS))$$') ./e2e/...
else
	@tests=$$(go test -tags e2e $(RACE_TEST_FLAGS) -list '.*' ./e2e/... | grep '^Test' | grep -vx 'TestReportChecks' | sort -u | python3 -I scripts/go-test-shard.py --times $(if $(strip $(E2E_TEST_TIMES)),"$(E2E_TEST_TIMES)",/dev/null) $(E2E_SHARD)) || exit 1; \
	test -n "$$tests" || { echo "e2e: no test in shard $(E2E_SHARD)"; exit 1; }; \
	E2E_REPORT_CHECKS=later exec $(E2E_TEXT) $(E2E_GO_TEST) -run "^($$(echo $$tests | tr ' ' '|'))$$" ./e2e/...
endif

e2e-step-user: ## Run the e2e tests that need a launcher with user 0, and fail when one of them skips (needs sudo when you are not user 0). Not part of check.
	./scripts/e2e-step-user.sh $(RACE_TEST_FLAGS)

e2e-report-checks: ## Write the e2e summary and check the route coverage and the CLI contracts on the reports in e2e/report (E2E_REPORT_DIR); the e2e job of CI runs it on the reports of all shards.
	E2E_REPORT_CHECKS=only go test -tags e2e $(RACE_TEST_FLAGS) -count=1 -timeout 10m -run '^TestReportChecks$$' ./e2e/

docs-commands-check: ## Run each shell block of README, docs/guides and docs/reference as written; a failure prints page, block index, command and output. Not part of check.
	E2E_DOCS_COMMANDS=1 go test -tags e2e -count=1 -timeout 60m -run 'TestDocsCommands|TestDocsCommandRunsAsWritten' ./e2e/

e2e-ha: ## Drive three server binaries of one installation behind a round-robin proxy on PostgreSQL (needs DUSTPAN_TEST_POSTGRES_URL; E2E_HA_BACKUP_MB sets the backup size; see e2e/doc.go). TestHAPostgresPair needs DUSTPAN_TEST_PG_BIN set to the absolute path of the PostgreSQL bin directory. The takeover during a paused S3 upload also needs E2E_BLOBS=s3 and an S3 endpoint, and skips without them. Not part of check; the e2e-ha-nightly workflow (.github/workflows/e2e-ha-nightly.yml) runs it.
	E2E_INSTANCES=3 go test -tags e2e $(RACE_TEST_FLAGS) -count=1 -parallel 16 -timeout 60m -run '^(TestHighAvailability|TestHAPostgresPair|TestHASilentDatabase|TestHaKillBackupTakeover|TestRestartAfterRestoreInMaintenance|TestSignInAcrossInstances)$$' ./e2e/

CLIENTGEN := go run ./cmd/clientgen -target typescript -description internal/api/apidesc/openapi.json -out clients/typescript

clients-generate: ## Generate the TypeScript client package in clients/typescript from the API description. The generated files stay out of Git until the first tag.
	$(CLIENTGEN)

clients-check: ## Fail when the generator fails on the API description: it writes a package to a temporary directory and checks that run. Needs Go only.
	go test -count=1 -run 'TestGeneratedPackageIsWhatARunGives' ./internal/clientgen/cli/

clients-ts-test: clients-generate ## Compile the TypeScript client strictly and run its tests (needs tsc and Node 22). Not part of check.
	cd clients/typescript && tsc -p tsconfig.json && node --test "test/*.test.mjs"

clients-conformance: clients-generate clients-ts-test ## Build the server, generate the Go and TypeScript clients from the description that the server serves, and run the client conformance suite on them. Not part of check.
	DUSTPAN_TEST_CLIENTGEN_CONFORMANCE=1 go test $(RACE_TEST_FLAGS) -count=1 -timeout 25m -run 'TestGoClientConformance|TestTypeScriptClientConformance' ./internal/clientgen/conformance/

checks-agent: ## Sync the branch with main, then run generate, check, e2e and a TruffleHog scan of the branch commits with cleanup (SYNC=merge|rebase|none, SKIP="steps", CLEAN_CACHE=1 also deletes the e2e CLI cache).
	./scripts/checks-agent.sh

# With TOXIPROXY_URL set, the target uses that Toxiproxy server (CI runs it
# as a service container) and downloads no binary.
faults: ## Run Toxiproxy network fault tests against a self-started server (downloads toxiproxy-server unless TOXIPROXY_URL is set; test-only, never ships). Not part of check.
	if [ -z "$$TOXIPROXY_URL" ]; then TOXIPROXY_BIN="$$(./scripts/toxiproxy.sh)" && export TOXIPROXY_BIN; fi && \
	go test -tags faults $(RACE_TEST_FLAGS) -count=1 -timeout 20m ./e2e/faults/...

e2e-clis: ## Download each pinned CLI, provider and plugin archive of the e2e suite into its cache (E2E_CACHE_DIR). Not part of check.
	E2E_FETCH_PINNED=1 go test -tags e2e -count=1 -timeout 30m -run '^TestFetchPinnedCLIs$$' ./e2e/

e2e-journal: ## Drive each verified Pulumi CLI through the journal route, with journaling on and off. Not part of check.
	E2E_PULUMI_VERSIONS=journal go test -tags e2e $(RACE_TEST_FLAGS) -count=1 -run 'TestPulumiJournalingBothModes|TestPulumiJournalingOn|TestPulumiJournalRefusalCancel|TestPulumiJournalStateMigration' -timeout 60m ./e2e/...

# Name the releases, separated by commas:
#   make journal-corpus VERSIONS=3.250.0,3.268.0
journal-corpus: ## Record the journal corpus in internal/pulumijournal/testdata/corpus with the real Pulumi CLIs in VERSIONS (needs Python 3 with venv, downloads the CLIs and their Python SDK). Not part of check.
	@test -n "$(VERSIONS)" || { echo "journal-corpus: name the Pulumi CLI releases in VERSIONS, for example VERSIONS=3.268.0"; exit 2; }
	E2E_JOURNAL_CORPUS_UPDATE=1 E2E_PULUMI_VERSIONS="$(VERSIONS)" go test -tags e2e -count=1 -run '^TestRecordJournalCorpus$$' -timeout 60m ./e2e/
	go test -count=1 -run 'TestCorpus|TestReplayerConformance' ./internal/pulumijournal/

upgrade-test: ## Restart the current binary on the same database and check data, secrets and the held lock survive (downloads CLIs; empty-database case without a v* tag, previous-tag case with one). Not part of check.
	E2E_SERVER=binary go test -tags "e2e upgrade" $(RACE_TEST_FLAGS) -count=1 -v -timeout 20m ./e2e/ -run TestUpgrade

mixed-version-test: ## Serve the current binary and the binary of each of the last 2 v* tags on one database and drive the real Pulumi CLI and OpenTofu through both (downloads CLIs; SQLite serves one binary at a time; a second current process without a v* tag; set DUSTPAN_TEST_POSTGRES_URL for the PostgreSQL matrix). Not part of check.
	E2E_SERVER=binary go test -tags "e2e upgrade" $(RACE_TEST_FLAGS) -count=1 -v -timeout 45m ./e2e/ -run 'TestMixedVersion'

crash-test: ## Stop the server binary with SIGKILL during a Pulumi checkpoint save, an OpenTofu upload and a lock, then check recovery on the same database and blobs (downloads CLIs; PostgreSQL with DUSTPAN_TEST_POSTGRES_URL). Not part of check.
	E2E_SERVER=binary go test -tags e2e $(RACE_TEST_FLAGS) -count=1 -v -timeout 20m ./e2e/ -run TestBinaryCrash

SOAK_DURATION ?= 30m
SOAK_PULUMI ?= 4
SOAK_TOFU ?= 4
SOAK_REPORT_DIR ?= soak-reports

CONSOLE_REPO ?= https://github.com/OpenDustpan/console
CONSOLE_REF ?= b56450ef862edfbe90af91e62117e22bea3ff0c5
DEMO_PORT ?= 8080

soak: ## Run concurrent real Pulumi CLI and OpenTofu processes against one server binary for SOAK_DURATION (default 30m; SOAK_DURATION=60s for a smoke check), with SOAK_PULUMI and SOAK_TOFU workers each (default 4) writing CSV and Markdown reports to SOAK_REPORT_DIR (SQLite default; PostgreSQL with DUSTPAN_TEST_POSTGRES_URL). Not part of check; see docs/guides/soak.md.
	SOAK_DURATION=$(SOAK_DURATION) SOAK_PULUMI=$(SOAK_PULUMI) SOAK_TOFU=$(SOAK_TOFU) SOAK_REPORT_DIR="$(SOAK_REPORT_DIR)" E2E_SERVER=binary go test -tags "e2e soak" $(RACE_TEST_FLAGS) -count=1 -v -timeout 60m ./e2e/ -run TestSoak

BASELINE_REF ?= origin/main

pin-frozen: ## Fail when DocumentVersion, info.version or the version line of openapi.pin changes before the first tag.
	go test ./internal/api/apidesc -run TestPinFrozen -count=1

FILES_BASE ?= origin/main

files-check: ## Refuse a branch that adds a file over 1 MiB or a binary file outside testdata/ without an allowlist line (base FILES_BASE, default origin/main).
	./scripts/check-files.sh --selftest
	./scripts/check-files.sh $(FILES_BASE)

ignored-check: ## Fail when a tracked file matches a rule of a .gitignore file.
	./scripts/check-ignored-files.sh

regenerate-baseline: ## Write the baseline migration of each dialect from the migrations of BASELINE_REF (default origin/main); needs DUSTPAN_TEST_POSTGRES_URL and pg_dump. Not part of check.
	./scripts/regenerate-baseline.sh $(BASELINE_REF)

zones-generate: ## Regenerate pkg/preferences/zones_gen.go, the list of zone names, from the time zone archive of the Go toolchain. Run it after a Go upgrade.
	go run ./cmd/zonegen -out pkg/preferences/zones_gen.go

generate: zones-generate ## Regenerate sqlc query code after editing queries.sql or migrations, the zone list after a Go upgrade, and the settings reference after editing the CLI declarations.
	sqlc generate
	$(CLIENTGEN)
	go test ./internal/cli/ -run TestConfigurationReference -update -count=1
	go test ./internal/pulumijournal/internal/gen/ -run TestGenerateMatchesCommittedFile -update -count=1

build: ## Build the server binary.
	go build -ldflags "-X main.version=$$(git describe --tags --always --dirty)" -o bin/opendustpan ./cmd/opendustpan

build-launcher: ## Build the launcher binary, static with no cgo.
	CGO_ENABLED=0 go build -ldflags "-X main.version=$$(git describe --tags --always --dirty)" -o bin/dustpan-launcher ./cmd/dustpan-launcher

demo: build ## Run the server with the web console and demo data on 127.0.0.1:8080 (needs Go, Node and npm; not part of check).
	CONSOLE_REPO="$(CONSOLE_REPO)" CONSOLE_REF="$(CONSOLE_REF)" DEMO_PORT="$(DEMO_PORT)" ./scripts/demo.sh

# The image version is VERSION=vX.Y.Z on the command line, as for
# release-record-check. The value goes to the script through the environment,
# so that a shell never reads it as code.
image-smoke: export IMAGE_VERSION_ARG := $(VERSION)
image-smoke: ## Build the container image and run the local smoke test: optional VERSION=vX.Y.Z (needs docker; not part of check).
ifeq ($(origin VERSION),command line)
	IMAGE_VERSION="$$IMAGE_VERSION_ARG" ./scripts/smoke-image.sh
else
	./scripts/smoke-image.sh
endif

compose-smoke: ## Start the stack of deploy/compose and drive the real Pulumi CLI and OpenTofu against it (needs docker with compose and openssl; not part of check).
	E2E_COMPOSE=1 go test -tags e2e $(RACE_TEST_FLAGS) -count=1 -timeout 30m -run '^TestComposeQuickstart$$' ./e2e/...

launcher-pid1-smoke: ## Run the launcher as PID 1 of a container and check the sweep of its namespace (needs docker; not part of check).
	E2E_SERVER=binary go test -tags "e2e launcherpid1" $(RACE_TEST_FLAGS) -count=1 -v -timeout 20m ./e2e/ -run '^TestLauncherPID1'
