#!/usr/bin/env bash
# Run the soak run on PostgreSQL and write perf-out/soak/measurements.json.
# Needs DUSTPAN_TEST_POSTGRES_URL with an empty database. SOAK_DURATION,
# SOAK_PULUMI and SOAK_TOFU have the defaults of make soak.
set -euo pipefail
cd "$(dirname "$0")/.."
# shellcheck source=perf/lib.sh
. perf/lib.sh

dir="$(perf_dir soak)" || perf_fail "cannot prepare $PERF_OUT/soak"
perf_require DUSTPAN_TEST_POSTGRES_URL
rm -f "$dir"/reports/soak-postgres-*.csv "$dir"/reports/soak-postgres-*.md

# The log is a temporary file and not a part of the artifact.
log="$(mktemp)"
trap 'rm -f "$log"' EXIT
status=0
make soak SOAK_REPORT_DIR="$dir/reports" 2>&1 | tee "$log" || status=$?

csv="$(find "$dir/reports" -name 'soak-postgres-*.csv' 2>/dev/null | sort | tail -n 1 || true)"
[ -n "$csv" ] || perf_fail "the soak run wrote no CSV in $dir/reports"

# Only PASS or FAIL passes this filter.
verdict="$(sed -n -E 's/^Overall: (PASS|FAIL)$/\1/p' "${csv%.csv}.md" 2>/dev/null | head -n 1 || true)"
[ -n "$verdict" ] || perf_fail "the soak report has no verdict: ${csv%.csv}.md"

# A run that fails only its own rule is a measurement, and the budgets decide.
# Each other failure of make soak is not. The test looks for a goroutine leak only
# after a verdict of PASS, so the log can show only a data race or a panic here.
if [ "$status" -ne 0 ]; then
	[ "$verdict" = FAIL ] || perf_fail "make soak failed, and not because of its own rule"
	if grep -q -E 'WARNING: DATA RACE|race detected during execution|^panic: ' "$log"; then
		perf_fail "make soak found a data race or a panic"
	fi
	echo "perf: the soak run failed its own rule. The run counts as a measurement." >&2
fi

perf_extract soak "$csv" "$dir"
echo "Verdict of the soak run: $verdict. The budgets decide the nightly run." |
	tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
