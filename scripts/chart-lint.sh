#!/bin/sh
# Lints the Helm chart in deploy/helm/opendustpan. It is not part of
# `make check`, so a contributor needs no Helm.
#
# - `helm lint --strict` with the default values must fail, because the
#   schema needs a database and a key-encryption key. The error must name
#   the setting.
# - `helm lint --strict` with each file in ci/ must pass.
# - `helm template` with each file in ci/refused/ must fail. Each file has a
#   line `# want: <text>`, and the output of helm must hold the text. It is
#   `helm template`, not `helm lint`, because lint reports a `fail` call of a
#   template as information and exits 0.
# - `helm template` with each file in ci/ goes through `kubeconform -strict`
#   for each Kubernetes version in KUBE_VERSIONS: the oldest and the newest
#   minor version that the Kubernetes project supports. The ServiceMonitor
#   kind is not in the core schemas, so kubeconform skips it and fetches no
#   schema for it.
# - The files share a cache, so a later file does not download a schema again.
#   A failed download is not a fault of the chart. The script tries again two
#   times in a run, and then stops with a message of its own. It never tries a
#   refused output again.
#
# `chart-lint.sh --selftest` tests the last step with stand-ins for helm and
# kubeconform. It needs no tool and no network.
set -eu

# only_download_errors reads the output of a failed kubeconform. It succeeds
# if each error is a failed download. Any other line is a refusal, also when a
# download failed too. The texts are those of kubeconform v0.7.0.
only_download_errors() {
  errors=$(printf '%s\n' "$1" | grep -v '^Summary: ' || true)
  [ -n "$errors" ] || return 1
  ! printf '%s\n' "$errors" | grep -qvE \
    ' failed validation: (failed downloading schema at|error while downloading schema at|failed parsing schema from) http'
}

# check_output renders the chart with the values file $1 for the Kubernetes
# version $2, and checks the result with kubeconform. It returns 1 for a
# refusal. It ends the script if a schema cannot be downloaded, because the
# next file needs the same host.
check_output() {
  if ! helm template release "$chart" -f "$1" --namespace dustpan --kube-version "$2" >"$work/rendered.yaml"; then
    echo "FAIL: helm template refused $1 on Kubernetes $2" >&2
    return 1
  fi
  while :; do
    if out=$(kubeconform -strict -summary -skip ServiceMonitor -kubernetes-version "$2" \
      -cache "$work/schemas" <"$work/rendered.yaml" 2>&1); then
      return 0
    fi
    printf '%s\n' "$out" >&2
    if ! only_download_errors "$out"; then
      echo "FAIL: kubeconform refused the output for $1 on Kubernetes $2" >&2
      return 1
    fi
    if [ "$retries" -eq 0 ]; then
      echo "FAIL: kubeconform could not download a schema for $1 on Kubernetes $2. The chart is not checked. Run 'make chart-lint' again." >&2
      exit 1
    fi
    retries=$((retries - 1))
    echo "A schema download failed. Trying again in $retry_wait seconds." >&2
    sleep "$retry_wait"
  done
}

# selftest runs check_output with a stand-in for helm and one for kubeconform.
# The stand-in of kubeconform prints the file `answer-<n>` for call n and fails,
# or succeeds if that file does not exist.
selftest() {
  retry_wait=0
  helm() { [ "$2" = release ] && [ ! -e "$work/helm-fails" ] && echo "kind: Service"; }
  kubeconform() {
    n=$(($(cat "$work/calls") + 1))
    echo "$n" >"$work/calls"
    case " $* " in *" -cache $work/schemas "*) ;; *) echo "no cache"; return 1 ;; esac
    [ -e "$work/answer-$n" ] || return 0
    cat "$work/answer-$n"
    return 1
  }
  down='stdin - Service a failed validation: failed downloading schema at https://host/v1.json: no route'
  status='stdin - Service a failed validation: error while downloading schema at https://host/v1.json - received HTTP status 403'
  cut='stdin - Service a failed validation: failed parsing schema from https://host/v1.json: unexpected EOF'
  bad='stdin - Service a is invalid: problem validating schema. Check JSON formatting: at /spec: got string, want object'
  unknown='stdin - Servise a failed validation: could not find schema for Servise'

  # expect <name> <exit code> <calls of kubeconform> <text> [<answer>...]
  expect() {
    name=$1 want_code=$2 want_calls=$3 want_text=$4
    shift 4
    rm -f "$work"/answer-*
    echo 0 >"$work/calls"
    i=0
    for answer in "$@"; do
      i=$((i + 1))
      printf '%s\nSummary: 1 resource found parsing stdin - Valid: 0, Invalid: 1, Errors: 1, Skipped: 0\n' "$answer" >"$work/answer-$i"
    done
    code=0
    got=$(retries=2; check_output values.yaml 1.37.0 2>&1) || code=$?
    calls=$(cat "$work/calls")
    if [ "$code" -ne "$want_code" ] || [ "$calls" -ne "$want_calls" ] || ! printf '%s\n' "$got" | grep -qF -- "$want_text"; then
      echo "selftest: $name: exit $code after $calls calls, want $want_code after $want_calls with '$want_text':" >&2
      printf '%s\n' "$got" >&2
      exit 1
    fi
  }
  expect "good output" 0 1 ""
  expect "refused output" 1 1 "$bad" "$bad"
  expect "refused output, the message" 1 1 "FAIL: kubeconform refused the output for values.yaml" "$bad"
  expect "unknown kind" 1 1 "FAIL: kubeconform refused" "$unknown"
  expect "no text" 1 1 "FAIL: kubeconform refused" ""
  expect "a refusal beside a failed download" 1 1 "FAIL: kubeconform refused" "$down
$bad"
  expect "one failed download" 0 2 "$down" "$down"
  expect "two failed downloads" 0 3 "Trying again" "$status" "$cut"
  expect "a refusal after a failed download" 1 2 "FAIL: kubeconform refused" "$down" "$bad"
  expect "no answer from the host" 1 3 "FAIL: kubeconform could not download a schema" "$down" "$down" "$down" "$down"

  # The count of the tries is for the run, and the last failure ends the run.
  rm -f "$work"/answer-*
  echo 0 >"$work/calls"
  for i in 1 3 5; do echo "$down" >"$work/answer-$i"; done
  got=$(retries=2; for f in a b c; do check_output "$f" 1.37.0 2>&1 || :; done; echo "went on") || :
  if [ "$(cat "$work/calls")" -ne 5 ] || printf '%s\n' "$got" | grep -qF "went on"; then
    echo "selftest: the tries are not counted for the run:" >&2
    printf '%s\n' "$got" >&2
    exit 1
  fi

  touch "$work/helm-fails"
  expect "helm fails" 1 0 "FAIL: helm template refused values.yaml"
  echo "chart-lint: selftest ok"
}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM
mkdir "$work/schemas"
retries=2
retry_wait=5

chart=deploy/helm/opendustpan
kube_versions=${KUBE_VERSIONS:-"1.35.0 1.37.0"}

if [ "${1:-}" = --selftest ]; then
  selftest
  exit 0
fi

missing=0
if ! command -v helm >/dev/null 2>&1; then
  echo "helm is not installed. Install it: https://helm.sh/docs/intro/install/" >&2
  missing=1
fi
if ! command -v kubeconform >/dev/null 2>&1; then
  echo "kubeconform is not installed. Install it: https://github.com/yannh/kubeconform#installation" >&2
  missing=1
fi
if [ "$missing" -ne 0 ]; then
  echo "Check the SHA-256 of each download against the checksum that the release publishes." >&2
  exit 1
fi

fail=0
# The oldest version in kube_versions satisfies the kubeVersion of Chart.yaml.
lint_version=${kube_versions%% *}

if out=$(helm lint --strict --kube-version "$lint_version" "$chart" 2>&1); then
  echo "FAIL: helm lint passed with the default values, but it must fail" >&2
  fail=1
elif ! printf '%s\n' "$out" | grep -qF -- "/database/existingSecret/name"; then
  echo "FAIL: helm lint with the default values did not name /database/existingSecret/name" >&2
  fail=1
fi

for f in "$chart"/ci/*.yaml; do
  if ! helm lint --strict --kube-version "$lint_version" "$chart" -f "$f" >/dev/null; then
    echo "FAIL: helm lint refused $f" >&2
    fail=1
  fi
done

for f in "$chart"/ci/refused/*.yaml; do
  want=$(sed -n 's/^# want: //p' "$f" | head -n 1)
  if [ -z "$want" ]; then
    echo "FAIL: $f has no '# want: <error text>' line" >&2
    fail=1
    continue
  fi
  if out=$(helm template release "$chart" --namespace dustpan --kube-version "$lint_version" -f "$f" 2>&1); then
    echo "FAIL: helm template passed $f, but it must fail" >&2
    fail=1
  elif ! printf '%s\n' "$out" | grep -qF -- "$want"; then
    echo "FAIL: helm template of $f did not print: $want" >&2
    fail=1
  fi
done

for v in $kube_versions; do
  for f in "$chart"/ci/*.yaml; do
    check_output "$f" "$v" || fail=1
  done
done

if [ "$fail" -ne 0 ]; then
  exit 1
fi
echo "chart-lint: ok"
