# shellcheck shell=bash
# Shared by run-load.sh, run-soak.sh and run-toxiproxy.sh. Source it, do not run it.
# PERF_OUT is the output directory (default perf-out). Each wrapper writes
# $PERF_OUT/<scope>/measurements.json, the file that perfcompare check reads.

PERF_OUT="${PERF_OUT:-perf-out}"

# Print a message with the name of the failed step, then stop.
perf_fail() {
	echo "perf: $1" >&2
	exit 1
}

perf_require() {
	local name
	for name in "$@"; do
		[ -n "${!name:-}" ] || perf_fail "set $name"
	done
}

# Make the output directory of a scope and print its absolute path. The files of
# an earlier run go away, so that a failed run cannot pass with old figures. Call
# it before each other check. The commands use &&, because set -e is off in $(...).
perf_dir() {
	mkdir -p "$PERF_OUT/$1" &&
		rm -f "$PERF_OUT/$1/measurements.json" &&
		(cd "$PERF_OUT/$1" && pwd)
}

# Turn a report into measurements.json: perf_extract <scope> <report> <directory>.
# The file appears only when the adapter accepts the report.
perf_extract() {
	[ -s "$2" ] || perf_fail "the $1 suite wrote no report: $2"
	go run ./cmd/perfcompare "extract-$1" <"$2" >"$3/measurements.json.tmp" ||
		perf_fail "the adapter cannot read the $1 report: $2"
	mv "$3/measurements.json.tmp" "$3/measurements.json"
	echo "perf: wrote $3/measurements.json" >&2
}
