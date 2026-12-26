#!/usr/bin/env bash
# Run the load harness on PostgreSQL and write perf-out/load/measurements.json.
# Needs DUSTPAN_TEST_POSTGRES_URL with an empty database.
# PERF_LOAD_UNITS sets the number of units. Empty means the default of the
# harness, which the nightly run uses. Set a small number only for a check.
set -euo pipefail
cd "$(dirname "$0")/.."
# shellcheck source=perf/lib.sh
. perf/lib.sh

dir="$(perf_dir load)" || perf_fail "cannot prepare $PERF_OUT/load"
perf_require DUSTPAN_TEST_POSTGRES_URL
units=()
if [ -n "${PERF_LOAD_UNITS:-}" ]; then
	[[ "$PERF_LOAD_UNITS" =~ ^[1-9][0-9]{0,6}$ ]] || perf_fail "PERF_LOAD_UNITS must be a number from 1 to 9999999"
	units=(-units "$PERF_LOAD_UNITS")
fi

rm -f "$dir/load-report.json"
# The expansion with + also works for an empty array in the bash of macOS.
go run ./load ${units[@]+"${units[@]}"} -out "$dir/load-report.json" || perf_fail "the load harness failed"
perf_extract load "$dir/load-report.json" "$dir"
