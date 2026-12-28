#!/usr/bin/env bash
# Run the fault tests through a Toxiproxy server and write
# perf-out/faults/measurements.json. Needs TOXIPROXY_URL and
# DUSTPAN_TEST_POSTGRES_URL.
set -euo pipefail
cd "$(dirname "$0")/.."
# shellcheck source=perf/lib.sh
. perf/lib.sh

dir="$(perf_dir faults)" || perf_fail "cannot prepare $PERF_OUT/faults"
perf_require TOXIPROXY_URL DUSTPAN_TEST_POSTGRES_URL
curl -fsS --max-time 10 --retry 5 --retry-connrefused --retry-delay 2 -o /dev/null -- "$TOXIPROXY_URL/version" ||
	perf_fail "the Toxiproxy server does not answer"

events="$dir/faults.jsonl"

# The flags of make faults, with the events that the adapter reads. A failed test
# is a measurement, and the budgets decide. The adapter refuses a build failure,
# a time limit and a failure outside a test.
go test -json -tags faults -race -count=1 -timeout 20m ./e2e/faults/... >"$events" ||
	echo "perf: go test failed. A failed test counts as a measurement." >&2
perf_crash faults "$events"
perf_extract faults "$events" "$dir"
