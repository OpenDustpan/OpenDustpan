#!/usr/bin/env bash
# Check the files that a branch adds or changes against the merge base with main.
# Usage: scripts/check-files.sh [base-ref]   (default origin/main)
#        scripts/check-files.sh --selftest
#
# The script fails on:
#   - a file over 1 MiB (1048576 bytes) that .large-files-allowlist does not list;
#   - a binary file (a NUL byte in its first 8000 bytes) outside a testdata/
#     directory that the allowlist does not list.
#
# .large-files-allowlist has one line for each allowed path: the path, then a
# reason. Blank lines and lines that start with "#" are comments. A line with a
# path and no reason, or a path that starts with "/" or "-", has a ".." part or
# a glob character, fails the check.
#
# Sizes come from the commit at HEAD, not from the work tree.
set -euo pipefail

if [[ $# -gt 1 ]]; then
  echo "usage: check-files.sh [base-ref] | --selftest" >&2
  exit 2
fi

# selftest runs this script in a temporary repository, on a branch where a
# symbolic link becomes a binary file, and fails unless the script refuses it.
selftest() {
  local self repo
  # Git sets GIT_DIR and more for a hook. With them, the commands below would
  # write to the repository of the caller and not to the temporary one.
  # shellcheck disable=SC2046
  unset $(git rev-parse --local-env-vars)
  self="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check-files.sh"
  repo="$(mktemp -d)"
  # The path is expanded now, because the variable is local.
  # shellcheck disable=SC2064
  trap "rm -rf '$repo'" EXIT

  test_git() {
    git -C "$repo" -c user.name=selftest -c user.email=selftest@example.com \
      -c commit.gpgsign=false -c core.hooksPath=/dev/null "$@"
  }

  git init --quiet --initial-branch=main "$repo"
  ln -s target "$repo/tool"
  printf 'text\n' > "$repo/text"
  test_git add tool text
  test_git commit --quiet -m base
  test_git switch --quiet -c change
  printf 'more text\n' > "$repo/text"
  test_git add text
  test_git commit --quiet -m text

  if ! (cd "$repo" && "$self" main) > /dev/null; then
    echo "check-files selftest: a change of a text file must pass" >&2
    exit 1
  fi

  rm "$repo/tool"
  printf 'a\0b' > "$repo/tool"
  test_git add tool
  test_git commit --quiet -m binary

  if (cd "$repo" && "$self" main) > /dev/null 2>&1; then
    echo "check-files selftest: a link that becomes a binary file must fail" >&2
    exit 1
  fi

  echo "check-files selftest: ok"
}

if [[ "${1:-}" == "--selftest" ]]; then
  selftest
  exit 0
fi

base="${1:-origin/main}"

# A ref that starts with "-" would read as a Git option. Refuse it.
case "$base" in
  -*) echo "check-files: base ref $base starts with -" >&2; exit 2 ;;
esac

limit=1048576
root="$(git rev-parse --show-toplevel)"
allow="$root/.large-files-allowlist"

cd "$root"

if [[ -f "$allow" ]]; then
  # The allowlist is branch content, so the messages show each control
  # character as "?", as printable_path does for a file name.
  if LC_ALL=C awk '
    function printable(s) { gsub(/[[:cntrl:]]/, "?", s); return s }
    !/^#/ && NF {
      if (NF == 1) {
        bad = 1
        print "check-files: .large-files-allowlist:" FNR " lists " printable($1) " with no reason" > "/dev/stderr"
      }
      if ($1 ~ /^[\/-]/ || $1 ~ /(^|\/)\.\.(\/|$)/ || $1 ~ /[*?\[\]]/) {
        bad = 1
        print "check-files: .large-files-allowlist:" FNR " lists invalid path " printable($1) > "/dev/stderr"
      }
    }
    END { exit bad }
  ' "$allow"; then
    :
  else
    exit 1
  fi
fi

# allowed reports whether the allowlist lists a path.
allowed() {
  [[ -f "$allow" ]] || return 1
  # Defense in depth: matches still exclude comments and require a reason after validation.
  # The environment preserves backslashes. The prefix prevents numeric comparison.
  FILES_CHECK_PATH="$1" awk '!/^#/ && NF >= 2 && ("x" $1) == ("x" ENVIRON["FILES_CHECK_PATH"]) { found = 1 } END { exit !found }' "$allow"
}

# Defense in depth: log output does not rely on Git path parsing or allowlist validation.
# The allowlist and file checks use the raw path, not this display value.
printable_path() {
  printf '%s' "$1" | LC_ALL=C tr '[:cntrl:]' '?'
}

# has_nul reports whether the first 8000 bytes of the file at HEAD hold a NUL
# byte. It reads the blob itself, so a .gitattributes line (diff, text) that
# changes how git diffs the file cannot hide a binary file. A failed read
# stops the script; only SIGPIPE (exit 141) from the early close of head is
# not an error. The caller runs this in an if condition, where set -e does not
# apply, so the failure exits here explicitly.
has_nul() {
  local nuls
  if ! nuls="$( { git cat-file blob "HEAD:$1" || [[ $? -eq 141 ]]; } | head -c 8000 | LC_ALL=C tr -dc '\000' | wc -c)"; then
    echo "check-files: cannot read $(printable_path "$1") at HEAD" >&2
    exit 1
  fi
  (( nuls > 0 ))
}

problems=0

# The list goes to a file first, so that a failed git command stops the script.
# A pipe into the loop would hide the failure and pass the check.
changes="$(mktemp)"
trap 'rm -f "$changes"' EXIT

# --name-only -z prints each path with a NUL after it. The filter keeps added,
# copied, modified and renamed files, and files whose type changes (for
# example from a symbolic link to a file), and --no-renames reports each one with
# its new path.
git diff --name-only -z --no-renames --diff-filter=ACMRT "$base...HEAD" > "$changes"

while IFS= read -r -d '' path; do
  if allowed "$path"; then
    continue
  fi

  display_path="$(printable_path "$path")"
  size="$(git cat-file -s "HEAD:$path")"
  if (( size > limit )); then
    echo "check-files: $display_path is $size bytes, over $limit; list it in .large-files-allowlist with a reason, or do not commit it" >&2
    problems=$((problems + 1))
  fi

  if has_nul "$path"; then
    case "$path" in
      testdata/*|*/testdata/*) ;;
      *)
        echo "check-files: $display_path is a binary file outside testdata/; do not commit build output, or list it in .large-files-allowlist with a reason" >&2
        problems=$((problems + 1))
        ;;
    esac
  fi
done < "$changes"

if (( problems > 0 )); then
  echo "check-files: $problems problem(s) against $base" >&2
  exit 1
fi

echo "check-files: no file over $limit bytes and no binary file outside testdata/ against $base"
