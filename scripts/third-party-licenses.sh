#!/usr/bin/env bash
# Collect the license files of the code that is linked into the server binary.
# Usage: scripts/third-party-licenses.sh <goos> <goarch> <outdir>
#        scripts/third-party-licenses.sh --check <goos>/<goarch>...
#        scripts/third-party-licenses.sh --selftest
#
# The script asks the Go tool which packages the binary links for one
# platform. For each package outside this module it copies the license files
# from the package directory and from each parent directory up to the module
# root, into <outdir>/<module path>/. A module can hold more than one license
# file (for example LICENSE-3RD-PARTY.md), so every file with a license name
# is copied, not only LICENSE. The license of the Go distribution goes to
# <outdir>/go/, because the Go runtime is in every binary.
#
# A package of this module can hold a copy of a file of another project, in
# the directory third_party/<project path>/ of the package, with the license
# of that project next to it. The script copies those license files into
# <outdir>/<project path>/, and fails if such a directory has no license file.
#
# The script fails if a module has no license file at its root. The --check
# mode collects into a temporary directory for each platform and keeps
# nothing: `make licenses` uses it as a gate.
set -euo pipefail

usage() {
  echo "usage: third-party-licenses.sh <goos> <goarch> <outdir>" >&2
  echo "       third-party-licenses.sh --check <goos>/<goarch>..." >&2
  echo "       third-party-licenses.sh --selftest" >&2
  exit 1
}

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

# The functions below match file names without regard to case. They use
# nocasematch and no child process: a process for each file made the check
# take minutes, because the linked packages hold thousands of files.

# copy_license_files <source dir> <destination dir>: copy each file with a
# license name. The module cache is read-only, so the copies get mode 0644.
copy_license_files() {
  local src="$1" dst="$2" file
  shopt -s nocasematch
  for file in "$src"/*; do
    [[ -f "$file" ]] || continue
    case "${file##*/}" in
      # Source code with a license name, for example notice_response.go.
      *.GO) ;;
      LICENSE* | LICENCE* | COPYING* | NOTICE* | PATENTS* | AUTHORS* | CONTRIBUTORS*)
        mkdir -p "$dst"
        install -m 0644 "$file" "$dst/"
        ;;
    esac
  done
  shopt -u nocasematch
}

# has_license <dir>: true if the directory holds a LICENSE, LICENCE or
# COPYING file.
has_license() {
  local file found=1
  shopt -s nocasematch
  for file in "$1"/*; do
    [[ -f "$file" ]] || continue
    case "${file##*/}" in
      LICENSE* | LICENCE* | COPYING*)
        found=0
        break
        ;;
    esac
  done
  shopt -u nocasematch

  return "$found"
}

collect() {
  local goos="$1" goarch="$2" out="$3"
  local module module_dir package_dir dir rel goroot go_license
  # The directories that are done, one on each line. Many packages share
  # their parent directories, so each directory is copied only one time.
  local seen=$'\n'

  rm -rf "$out"
  mkdir -p "$out"

  # One line for each linked package outside the standard library and outside
  # this module: module path, module directory, package directory. The list
  # goes to a variable first, so that a failed go command stops the script. A
  # process substitution would hide the failure and pass the check.
  local packages
  packages="$(
    cd "$root" && CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go list -deps \
      -f '{{if not .Standard}}{{with .Module}}{{if not .Main}}{{.Path}}{{"\t"}}{{.Dir}}{{"\t"}}{{$.Dir}}{{end}}{{end}}{{end}}' \
      ./cmd/opendustpan
  )"
  if [[ -z "$packages" ]]; then
    echo "third-party-licenses: go list gave no linked module for $goos/$goarch" >&2
    exit 1
  fi
  while IFS=$'\t' read -r module module_dir package_dir; do
    dir="$package_dir"
    while :; do
      if [[ "$seen" != *$'\n'"$dir"$'\n'* ]]; then
        rel="${dir#"$module_dir"}"
        copy_license_files "$dir" "$out/$module$rel"
        seen+="$dir"$'\n'
      fi
      [[ "$dir" == "$module_dir" ]] && break
      dir="$(dirname "$dir")"
    done
    if ! has_license "$out/$module"; then
      echo "third-party-licenses: module $module has no license file in $module_dir" >&2
      exit 1
    fi
  done <<< "$packages"

  # The copies of files of other projects in linked packages of this module.
  local project projects
  packages="$(
    cd "$root" && CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go list -deps \
      -f '{{if not .Standard}}{{with .Module}}{{if .Main}}{{$.Dir}}{{end}}{{end}}{{end}}' \
      ./cmd/opendustpan
  )"
  while IFS= read -r package_dir; do
    [[ -d "$package_dir/third_party" ]] || continue
    projects="$(find "$package_dir/third_party" -type f ! -iname 'LICENSE*' ! -iname 'README*' -exec dirname {} \; | sort -u)"
    [[ -n "$projects" ]] || continue
    while IFS= read -r project; do
      rel="${project#"$package_dir/third_party/"}"
      copy_license_files "$project" "$out/$rel"
      if ! has_license "$out/$rel"; then
        echo "third-party-licenses: $project holds a third-party file and no license file" >&2
        exit 1
      fi
    done <<< "$projects"
  done <<< "$packages"

  # The Go distribution. Homebrew keeps LICENSE one level above GOROOT.
  goroot="$(go env GOROOT)"
  go_license=""
  for dir in "$goroot" "$goroot/.."; do
    if [[ -f "$dir/LICENSE" ]]; then
      go_license="$dir/LICENSE"
      break
    fi
  done
  if [[ -z "$go_license" ]]; then
    echo "third-party-licenses: the Go distribution in $goroot has no LICENSE file" >&2
    exit 1
  fi
  mkdir -p "$out/go"
  install -m 0644 "$go_license" "$out/go/LICENSE"
  if [[ -f "$goroot/PATENTS" ]]; then
    install -m 0644 "$goroot/PATENTS" "$out/go/PATENTS"
  fi
}

# selftest runs this script with a go command whose list command fails, and
# fails unless the script fails too. The two list calls are tested apart.
selftest() {
  local fake real broken
  real="$(command -v go)"
  fake="$(mktemp -d)"
  # The path is expanded now, because the variable is local.
  # shellcheck disable=SC2064
  trap "rm -rf '$fake'" EXIT
  cat > "$fake/go" <<'FAKE'
#!/usr/bin/env bash
# A list call whose template has the text of SELFTEST_BROKEN fails.
if [[ "$1" == list && "$*" == *"$SELFTEST_BROKEN"* ]]; then
  touch "$SELFTEST_MARK"
  exit 1
fi
exec "$SELFTEST_GO" "$@"
FAKE
  chmod +x "$fake/go"

  for broken in '{{if not .Main}}' '{{if .Main}}'; do
    rm -f "$fake/mark"
    if SELFTEST_MARK="$fake/mark" SELFTEST_BROKEN="$broken" SELFTEST_GO="$real" PATH="$fake:$PATH" \
      "$root/scripts/third-party-licenses.sh" --check linux/amd64 > /dev/null 2>&1; then
      echo "third-party-licenses selftest: a failed go list ($broken) must fail the check" >&2
      exit 1
    fi
    # The script can also fail before this call, and that proves nothing.
    if [[ ! -e "$fake/mark" ]]; then
      echo "third-party-licenses selftest: the script failed before the broken go list ($broken); run it with --check to see the error" >&2
      exit 1
    fi
  done

  echo "third-party-licenses selftest: ok"
}

if [[ "${1:-}" == "--selftest" ]]; then
  selftest
  exit 0
fi

if [[ "${1:-}" == "--check" ]]; then
  shift
  [[ $# -ge 1 ]] || usage
  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' EXIT
  for platform in "$@"; do
    goos="${platform%/*}"
    goarch="${platform#*/}"
    collect "$goos" "$goarch" "$tmp/$goos-$goarch"
    count="$(find "$tmp/$goos-$goarch" -type f | wc -l | tr -d ' ')"
    echo "third-party-licenses: $platform: $count license files"
  done
  exit 0
fi

[[ $# -eq 3 && -n "$1" && -n "$2" && -n "$3" ]] || usage
collect "$1" "$2" "$3"
