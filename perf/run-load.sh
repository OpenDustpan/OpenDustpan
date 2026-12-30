#!/usr/bin/env bash
# Run the load harness on PostgreSQL and write perf-out/load/measurements.json.
# Needs DUSTPAN_TEST_POSTGRES_URL with an empty database.
# --s3 runs the same load on the S3 store of the nightly job.
# PERF_LOAD_UNITS sets the number of units. Empty means the default of the
# harness, which the nightly run uses. Set a small number only for a check.
set -euo pipefail
cd "$(dirname "$0")/.."
# shellcheck source=perf/lib.sh
. perf/lib.sh

dir="$(perf_dir load)" || perf_fail "cannot prepare $PERF_OUT/load"
perf_require DUSTPAN_TEST_POSTGRES_URL
args=()
if [ "$#" -ne 0 ]; then
	if [ "$#" -ne 1 ] || [ "$1" != --s3 ]; then
		perf_fail "usage: perf/run-load.sh [--s3]"
	fi
	perf_require DUSTPAN_TEST_S3_ENDPOINT DUSTPAN_TEST_S3_BUCKET DUSTPAN_TEST_S3_ACCESS_KEY DUSTPAN_TEST_S3_SECRET_KEY
	args=(-blobs s3)
fi
if [ -n "${PERF_LOAD_UNITS:-}" ]; then
	[[ "$PERF_LOAD_UNITS" =~ ^[1-9][0-9]{0,6}$ ]] || perf_fail "PERF_LOAD_UNITS must be a number from 1 to 9999999"
	args+=(-units "$PERF_LOAD_UNITS")
fi

rm -f "$dir/load-report.json"
# The expansion with + also works for an empty array in the bash of macOS.
go run ./load ${args[@]+"${args[@]}"} -out "$dir/load-report.json" || perf_fail "the load harness failed"
perf_extract load "$dir/load-report.json" "$dir"
