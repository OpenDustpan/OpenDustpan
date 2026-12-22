#!/usr/bin/env bash
# Run the soak run on PostgreSQL and write perf-out/soak/measurements.json.
# Needs DUSTPAN_TEST_POSTGRES_URL with an empty database. SOAK_DURATION,
# SOAK_PULUMI and SOAK_TOFU have the defaults of make soak.
set -euo pipefail
cd "$(dirname "$0")/.."
# shellcheck source=perf/lib.sh
. perf/lib.sh

perf_require DUSTPAN_TEST_POSTGRES_URL
dir="$(perf_dir soak)"
rm -f "$dir"/reports/soak-postgres-*.csv "$dir"/reports/soak-postgres-*.md

# The growth rule of the soak run can fail make soak. When the CSV exists, the
# run is a measurement, and the budgets decide.
make soak SOAK_REPORT_DIR="$dir/reports" ||
	echo "perf: make soak failed. The run counts as a measurement if it wrote its CSV." >&2

csv="$(find "$dir/reports" -name 'soak-postgres-*.csv' 2>/dev/null | sort | tail -n 1)"
[ -n "$csv" ] || perf_fail "the soak run wrote no CSV in $dir/reports"
perf_extract soak "$csv" "$dir"

# The verdict of the growth rule is for information. Only PASS or FAIL passes
# this filter.
verdict="$(sed -n -E 's/^Overall: (PASS|FAIL)$/\1/p' "${csv%.csv}.md" | head -n 1)"
echo "Growth rule of the soak run: ${verdict:-no verdict}. The budgets decide the nightly run." |
	tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
