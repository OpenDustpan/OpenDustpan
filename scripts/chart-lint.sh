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
# - The schemas are files in deploy/helm/schemas, so the lint needs no network
#   and no answer of a host can stop it. A kind with no file there fails, with
#   the command that adds the file. schemas.py checks the SHA-256 of each file.
#
# `chart-lint.sh --selftest` tests the last step with stand-ins for helm and
# kubeconform, and runs the selftest of schemas.py. It needs no other tool and
# no network.
set -eu

# missing_schemas prints the command that adds a schema, for each kind that the
# output $1 of kubeconform reports without one. $2 is the Kubernetes version.
# kubeconform names only the kind, so the apiVersion comes from the rendered
# chart, where helm writes it before the kind. The text is that of kubeconform
# v0.7.0.
missing_schemas() {
  printf '%s\n' "$1" | sed -n 's/.*: could not find schema for \([A-Za-z0-9]*\)$/\1/p' | sort -u |
    while read -r kind; do
      api=$(awk -v kind="$kind" '$1 == "apiVersion:" && /^a/ { api = $2 } /^kind:/ && $2 == kind { print api; exit }' \
        "$work/rendered.yaml")
      echo "No schema of $kind for Kubernetes $2 in $schemas. If the kind is right, add it: python3 -I $schemas/schemas.py add $2 ${api:-<apiVersion>}/$kind"
    done
}

# check_output renders the chart with the values file $1 for the Kubernetes
# version $2, and checks the result with kubeconform. It returns 1 for a
# refusal.
check_output() {
  if ! helm template release "$chart" -f "$1" --namespace dustpan --kube-version "$2" >"$work/rendered.yaml"; then
    echo "FAIL: helm template refused $1 on Kubernetes $2" >&2
    return 1
  fi
  if out=$(kubeconform -strict -summary -skip ServiceMonitor -kubernetes-version "$2" \
    -schema-location "$schema_location" <"$work/rendered.yaml" 2>&1); then
    return 0
  fi
  printf '%s\n' "$out" >&2
  missing_schemas "$out" "$2" >&2
  echo "FAIL: kubeconform refused the output for $1 on Kubernetes $2" >&2
  return 1
}

# selftest runs check_output with a stand-in for helm and one for kubeconform.
# The stand-in of kubeconform prints the file `answer` and fails, or succeeds
# if that file does not exist.
selftest() {
  helm() {
    [ "$2" = release ] && [ ! -e "$work/helm-fails" ] &&
      printf 'apiVersion: v1\nkind: Service\n---\napiVersion: batch/v1\nkind: Job\nspec:\n  apiVersion: no/v1\n'
  }
  kubeconform() {
    case " $* " in *" -schema-location $schema_location "*) ;; *) echo "no local schemas"; return 1 ;; esac
    case "$*" in *http*) echo "a schema location on the network"; return 1 ;; esac
    [ -e "$work/answer" ] || return 0
    cat "$work/answer"
    return 1
  }
  bad='stdin - Service a is invalid: problem validating schema. Check JSON formatting: at /spec: got string, want object'
  no_job='stdin - Job a failed validation: could not find schema for Job'

  # expect <name> <exit code> <text> [<answer>]
  expect() {
    rm -f "$work/answer"
    [ $# -lt 4 ] || printf '%s\nSummary: 1 resource found parsing stdin - Valid: 0, Invalid: 1, Errors: 1, Skipped: 0\n' "$4" >"$work/answer"
    code=0
    got=$(check_output values.yaml 1.37.0 2>&1) || code=$?
    if [ "$code" -ne "$2" ] || ! printf '%s\n' "$got" | grep -qF -- "$3"; then
      echo "selftest: $1: exit $code, want $2 with '$3':" >&2
      printf '%s\n' "$got" >&2
      exit 1
    fi
  }
  expect "good output" 0 ""
  expect "refused output" 1 "$bad" "$bad"
  expect "refused output, the message" 1 "FAIL: kubeconform refused the output for values.yaml" "$bad"
  expect "no text" 1 "FAIL: kubeconform refused" ""
  expect "no schema" 1 "schemas.py add 1.37.0 batch/v1/Job" "$no_job"
  expect "no schema, the message" 1 "FAIL: kubeconform refused" "$no_job"
  expect "no schema beside a refusal" 1 "schemas.py add 1.37.0 batch/v1/Job" "$bad
$no_job"

  touch "$work/helm-fails"
  expect "helm fails" 1 "FAIL: helm template refused values.yaml"
  python3 -I "$schemas/schemas.py" --selftest
  echo "chart-lint: selftest ok"
}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM

chart=deploy/helm/opendustpan
schemas=deploy/helm/schemas
# kubeconform fills in the version and the kind.
schema_location="$schemas/{{.NormalizedKubernetesVersion}}-standalone{{.StrictSuffix}}/{{.ResourceKind}}{{.KindSuffix}}.json"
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
python3 -I "$schemas/schemas.py" check || fail=1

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
