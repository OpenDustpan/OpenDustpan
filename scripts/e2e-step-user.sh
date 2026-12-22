#!/usr/bin/env bash
# Runs the e2e tests that need a launcher with user 0, setpriv and /dev/shm on
# tmpfs. In a run of the full suite by another user, these tests skip. Here a
# skip is a failure, because a skipped test proves nothing.
#
# The script builds the test binary as the user that calls it and starts only
# this binary as user 0, with sudo when the caller is not user 0. The arguments
# go to "go test -c".
#
#   make e2e-step-user
set -euo pipefail

tests=(TestLauncherStepUser TestHelperPathStepUserOnly TestCoordinatorStepUser)

cd "$(dirname "$0")/.."

cache=$(go env GOCACHE)

as_root=()
if [ "$(id -u)" -ne 0 ]; then
  if ! sudo -n true; then
    echo "e2e-step-user: the tests need user 0: run \"sudo -v\" first, or run this script as user 0" >&2
    exit 1
  fi
  # sudo replaces PATH, and the tests build the launcher with the go tool.
  as_root=(sudo -n "--preserve-env=DUSTPAN_TEST_POSTGRES_URL,E2E_DATABASES,E2E_REPORT_DIR,E2E_SERVER,GOCACHE,GOMODCACHE,GOFLAGS"
    env "PATH=$PATH")
fi
dir=$(mktemp -d)

# The go tool that user 0 starts writes files to the build cache of the caller.
# The caller gets them back, so that later builds can change them.
finish() {
  if [ "${#as_root[@]}" -gt 0 ] && ! sudo -n chown -R "$(id -u):$(id -g)" "$cache" "$dir"; then
    echo "e2e-step-user: files of user 0 can remain: run \"sudo chown -R $(id -u):$(id -g) $cache $dir\"" >&2
  fi
  rm -rf "$dir" || true
}
trap finish EXIT

go test -tags e2e "$@" -c -o "$dir/e2e.test" ./e2e

# User 0 does not own the checkout, so git refuses to give the go tool the
# revision for the binary.
GOCACHE=$cache
GOMODCACHE=$(go env GOMODCACHE)
GOFLAGS="$(go env GOFLAGS) -buildvcs=false"
E2E_REPORT_DIR=$dir/report
# A test here stops the server, which needs the server binary.
E2E_SERVER=binary
export GOCACHE GOMODCACHE GOFLAGS E2E_REPORT_DIR E2E_SERVER
mkdir -p "$E2E_REPORT_DIR"

if [ -z "${DUSTPAN_TEST_POSTGRES_URL:-}" ]; then
  if [ -n "${CI:-}" ]; then
    echo "e2e-step-user: DUSTPAN_TEST_POSTGRES_URL is empty: CI runs these tests on both databases" >&2
    exit 1
  fi
  echo "e2e-step-user: DUSTPAN_TEST_POSTGRES_URL is empty: the tests run on SQLite only"
fi

pattern="^($(IFS='|'; echo "${tests[*]}"))\$"
log=$dir/log
(cd e2e && "${as_root[@]}" "$dir/e2e.test" -test.run "$pattern" -test.count=1 -test.timeout 20m -test.v) 2>&1 | tee "$log"

failed=0
for name in "${tests[@]}"; do
  if ! grep -q "^--- PASS: $name " "$log"; then
    echo "e2e-step-user: $name did not pass" >&2
    failed=1
  fi
done
if grep -E '^ *--- SKIP: ' "$log" >&2; then
  echo "e2e-step-user: the tests above skipped: they need user 0, setpriv and /dev/shm on tmpfs" >&2
  failed=1
fi
exit "$failed"
