#!/usr/bin/env bash
# Create one draft release that holds the four release archives and SHA256SUMS.
# Usage: scripts/release-upload.sh <version> <dir>   (for example v0.1.0)
# Environment: GH_REPO, owner/name. GH_TOKEN is read by gh only; this script
# never reads, prints or passes it.
#
# The script refuses, and makes no release, when:
#   - the version is not vMAJOR.MINOR.PATCH (bad version);
#   - GH_REPO is not owner/name;
#   - the set fails the verify step of the release tool (cmd/release), or the
#     shape and the checksums of the set fail the checks in this script;
#   - a release of the repository, draft or published, has the tag, or the
#     list of releases cannot be read.
# It creates a draft and never publishes it. It never overwrites, edits or
# deletes a release. A person reads the draft and publishes it with
# gh release edit <version> --draft=false.
set -euo pipefail

# CDPATH makes cd search other directories. This script never wants that: the
# directory that it checks must be the directory that it uploads.
# Defense in depth: the "./" prefix and the cd -P resolution below stop a
# CDPATH attack too; this unset stays so that a new cd in this script never
# searches CDPATH. It does not rely on that resolution.
unset CDPATH

if [[ $# -ne 2 ]]; then
  echo "usage: release-upload.sh <version> <dir>" >&2
  exit 1
fi

version="$1"
dir="$2"

# refuse prints one line and stops. It never prints a value that the caller
# gave before its allowlist has passed, so a hostile value cannot reach a log.
refuse() {
  echo "release-upload: $1" >&2
  exit 1
}

# Allowlist of the version. Defense in depth: the build and the verify steps of
# the release tool check the version too; this check stays so that the script
# never uses a value that it did not check, for example in a file name or in a
# gh argument. It relies on no other layer.
if [[ ! "$version" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  refuse "bad version; use v followed by three dot separated numbers, for example v0.1.0: run make release-verify VERSION=v0.1.0"
fi
[[ ${#version} -le 64 ]] || refuse "bad version; use v followed by three dot separated numbers, for example v0.1.0: run make release-verify VERSION=v0.1.0"

# Allowlist of the repository. Defense in depth: gh checks the value too; this
# check stays so that the repository name in a message or in an API path never
# holds an unchecked value. It relies on no other layer.
repo="${GH_REPO:-}"
if [[ ! "$repo" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$ ]]; then
  refuse "GH_REPO is not owner/name; set GH_REPO to owner/name"
fi

# The path of this script, made unambiguous and resolved once: a leading "./"
# keeps cd from reading a name such as "-" as OLDPWD.
# Defense in depth: unset CDPATH above stops a CDPATH attack too; the prefix
# and cd -P stay so that a name such as "-" or a symbolic link cannot change
# the directory when CDPATH is set again. They do not rely on the unset.
# The value is the path of this script, not a caller value, so its refusal
# text is fixed and no test removes the 2>/dev/null here.
here="${BASH_SOURCE[0]%/*}"
[[ "${BASH_SOURCE[0]}" == */* ]] || here="."
[[ "$here" == /* ]] || here="./$here"
here="$(cd -P -- "$here" 2>/dev/null && pwd -P)" || refuse "missing file: the directory of this script cannot be read"
help="rebuild the set, then run make release-verify VERSION=$version"

# The set directory is resolved once, to an absolute path, before any check.
# Every check, the cd of the checksum step and the gh call use this one value,
# so the checked directory and the uploaded directory cannot differ. The
# message names no caller value: the value is not checked yet.
[[ -n "$dir" ]] || refuse "missing file: the set directory is not a directory; $help"
# Defense in depth: unset CDPATH above stops a CDPATH attack too; the "./"
# prefix and cd -P stay so that a name such as "-" is never read as OLDPWD.
# They do not rely on the unset.
[[ "$dir" == /* ]] || dir="./$dir"
[[ -d "$dir" ]] || refuse "missing file: the set directory is not a directory; $help"
dir="$(cd -P -- "$dir" 2>/dev/null && pwd -P)" || refuse "missing file: the set directory is not a directory; $help"
# Defense in depth: cd -P succeeded, and this second test stays so that a
# directory that vanished or became a file after the cd is refused here. It
# does not rely on the first -d test or on cd.
[[ -d "$dir" ]] || refuse "missing file: the set directory is not a directory; $help"

# The first check: the verify step of the release tool of this work tree.
# Defense in depth: the verify job runs it too, and the checks below do not
# rely on it; this call stays so that this script never uploads a set that the
# verify step refuses.
# The tool is built to a temporary directory and run from there, with no
# shell. Neither the build nor the tool gets GH_TOKEN: they do not need it.
tool_dir="$(mktemp -d)" || refuse "could not make a temporary directory; check TMPDIR, then re-run the failed job"
trap 'rm -rf -- "$tool_dir"' EXIT
if ! (cd -P -- "$here/.." && env -u GH_TOKEN go build -o "$tool_dir/release" ./cmd/release) >/dev/null 2>&1; then
  refuse "the release tool did not build; run go build ./cmd/release"
fi
# The message of the verify step is printed with its control characters
# removed, so that a file name in the set cannot add a line to a log.
# Defense in depth: the tool removes them too; this filter stays so that it
# does not rely on the tool.
if ! verify_message="$(env -u GH_TOKEN "$tool_dir/release" verify "$version" "$dir" 2>&1 >/dev/null)"; then
  refuse "$(printf '%s' "${verify_message#release-verify: }" | LC_ALL=C tr -d '[:cntrl:]')"
fi

# The second check, made with other tools than the verify script: the shape
# of the set, then sha256sum. Defense in depth: it relies on neither the
# release tool nor the verify job. A caller that replaces the release tool by
# one that passes still meets this check.
archives=()
for platform in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64; do
  archives+=("opendustpan_${version}_${platform}.tar.gz")
done
files=(SHA256SUMS "${archives[@]}")

for name in "${files[@]}"; do
  [[ -f "$dir/$name" && ! -L "$dir/$name" ]] || refuse "SHA256SUMS does not match the files: $name is missing or is a link; $help"
done

for path in "$dir"/* "$dir"/.[!.]* "$dir"/..?*; do
  [[ -e "$path" || -L "$path" ]] || continue
  known=0
  for name in "${files[@]}"; do
    [[ "${path##*/}" == "$name" ]] && known=1
  done
  ((known)) || refuse "SHA256SUMS does not match the files: the directory holds a file that is not in the set; $help"
done

# The lines of SHA256SUMS are an allowlist: exactly one line for each archive,
# in the form <64 lowercase hex>, two spaces, the archive name, and no other
# line. sha256sum --check --strict checks only the listed files, so a line for
# a path outside the set would pass it. A refused line is never repaired.
# read drops a NUL byte and keeps a carriage return. The cmp check covers a
# NUL byte and a missing final newline; the line allowlist below covers a
# carriage return. The loop works in bash 3.2, which has no mapfile.
sum_lines=()
while IFS= read -r line || [[ -n "$line" ]]; do
  sum_lines+=("$line")
done <"$dir/SHA256SUMS"
[[ ${#sum_lines[@]} -eq ${#archives[@]} ]] || refuse "SHA256SUMS does not match the files: it must hold exactly one line for each of the four archives; $help"
if ! printf '%s\n' "${sum_lines[@]}" | cmp -s -- - "$dir/SHA256SUMS"; then
  refuse "SHA256SUMS does not match the files: the file holds a byte outside its lines; $help"
fi
for line in "${sum_lines[@]}"; do
  ok=0
  for name in "${archives[@]}"; do
    [[ "$line" =~ ^[0-9a-f]{64}\ \ ${name//./\.}$ ]] && ok=1
  done
  ((ok)) || refuse "SHA256SUMS does not match the files: a line is not <64 lowercase hex>, two spaces and an archive name; $help"
done
for name in "${archives[@]}"; do
  count=0
  for line in "${sum_lines[@]}"; do
    [[ "${line:66}" == "$name" ]] && count=$((count + 1))
  done
  [[ "$count" -eq 1 ]] || refuse "SHA256SUMS does not match the files: $name has no line or more than one; $help"
done

if ! (cd -- "$dir" && sha256sum --check --strict --quiet SHA256SUMS >/dev/null 2>&1); then
  refuse "SHA256SUMS does not match the files; $help"
fi

# No overwrite. The list holds drafts too. A failed call is a refusal and
# never an empty list. Defense in depth: gh release create refuses a tag that
# has a published release; this check stays so that a draft with the tag is
# found too, and it relies on no other layer.
if ! tags="$(gh api "repos/$repo/releases" --paginate --jq '.[].tag_name')"; then
  refuse "could not list the releases of $repo; check the token, then run: gh release list --repo $repo"
fi
# grep reads a here-string and not a pipe: grep -q stops at the match, so the
# writer of a pipe can get SIGPIPE, and pipefail then hides the match.
if grep -Fxq -- "$version" <<<"$tags"; then
  refuse "a release for $version exists; list releases with: gh release list --repo $repo"
fi

notes="Archives for $version: ${archives[*]}.
SHA256SUMS is not a signature.
Check one archive: grep ' <archive>\$' SHA256SUMS | sha256sum -c -"

# The five names are written out, with no glob. A draft only: there is no
# publish flag and no --clobber.
cd -- "$dir"
if ! gh release create "$version" --draft --verify-tag --title "$version" --notes "$notes" -- "${files[@]}" >/dev/null; then
  refuse "the draft may exist with some files; delete it with: gh release delete $version --repo $repo, then re-run the failed job"
fi

echo "release-upload: $version: draft release created with four archives and SHA256SUMS; review it, then publish it with: gh release edit $version --draft=false"
