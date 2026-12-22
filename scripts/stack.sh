#!/usr/bin/env bash
# Stacked pull requests in a cloud session. REST only: no GraphQL.
# See .agents/skills/stacked-prs/SKILL.md.
#
#   stack.sh create --bodies DIR <bottom> <next>...
#   stack.sh add <stack> <PR>...
#   stack.sh status [<PR>]
#   stack.sh land <PR>
#   stack.sh unstack <stack>
set -euo pipefail

REPO="${STACK_REPO:-OpenDustpan/OpenDustpan}"
TRUNK="${STACK_TRUNK:-main}"
REMOTE="${STACK_REMOTE:-origin}"

die() {
  echo "stack.sh: $*" >&2
  exit 1
}

usage() {
  cat >&2 <<'EOF'
Usage:
  stack.sh create --bodies DIR <bottom> <next>...
  stack.sh add <stack> <PR>...
  stack.sh status [<PR>]
  stack.sh land <PR>
  stack.sh unstack <stack>
EOF
  exit 2
}

need() {
  command -v "$1" >/dev/null 2>&1 || die "$1 is not installed."
}

# Reject a branch name that is not on the allowlist.
check_branch_name() {
  [[ "$1" =~ ^[A-Za-z0-9][A-Za-z0-9._/-]*$ ]] || die "Branch name not allowed: $1"
  [[ "$1" != *..* ]] || die "Branch name not allowed: $1"
}

# Print the number of the open PR with head $1, or nothing.
open_pr_for() {
  gh api -X GET "repos/$REPO/pulls" -f state=open -f head="${REPO%%/*}:$1" --jq '.[0].number // empty'
}

cmd_create() {
  local bodies=""
  if [[ "${1:-}" == "--bodies" ]]; then
    bodies="${2:-}"
    shift 2 || usage
  fi
  [[ -n "$bodies" && -d "$bodies" ]] || die "Give --bodies DIR. DIR holds one file per branch, named <branch with / as ->.md."
  [[ $# -ge 2 ]] || die "A stack needs at least two branches: create --bodies DIR <bottom> <next>..."

  local branch local_sha remote_sha
  for branch in "$@"; do
    check_branch_name "$branch"
    local_sha="$(git rev-parse --verify -q "refs/heads/$branch")" || die "Branch $branch does not exist locally."
    remote_sha="$(git ls-remote "$REMOTE" "refs/heads/$branch" | cut -f1)"
    [[ -n "$remote_sha" ]] || die "Branch $branch is not pushed. Run: git push -u $REMOTE $branch"
    [[ "$local_sha" == "$remote_sha" ]] || die "Branch $branch differs from $REMOTE/$branch. Run: git push $REMOTE $branch"
    [[ -f "$bodies/${branch//\//-}.md" ]] || die "Body file missing: $bodies/${branch//\//-}.md"
  done

  local base="$TRUNK" number title existing_base
  local -a numbers=()
  for branch in "$@"; do
    number="$(open_pr_for "$branch")"
    if [[ -n "$number" ]]; then
      existing_base="$(gh api "repos/$REPO/pulls/$number" --jq '.base.ref')"
      [[ "$existing_base" == "$base" ]] || die "PR $number has base $existing_base. It must be $base. Run: gh api -X PATCH repos/$REPO/pulls/$number -f base=$base"
    else
      title="$(git log -1 --format=%s "refs/heads/$branch")"
      number="$(gh api -X POST "repos/$REPO/pulls" \
        -f title="$title" -f head="$branch" -f base="$base" \
        -F body=@"$bodies/${branch//\//-}.md" -F draft=true --jq '.number')"
      echo "Opened draft PR $number: $branch -> $base"
    fi
    numbers+=("$number")
    base="$branch"
  done

  link_stack "${numbers[@]}"
}

# Link the PR numbers (bottom to top) as one stack. Print the stack URL.
link_stack() {
  local json
  json="$(printf '%s\n' "$@" | jq -s '{pull_requests: .}')"
  echo "$json" | gh api -X POST "repos/$REPO/stacks" --input - --jq '"Stack " + (.number|tostring) + ": https://github.com/'"$REPO"'/pull/" + (.pull_requests[0].number|tostring)'
}

check_number() {
  [[ "$1" =~ ^[0-9]+$ ]] || die "Not a number: $1"
}

# Put the PRs $2... on top of stack $1, bottom to top.
cmd_add() {
  [[ $# -ge 2 ]] || usage
  local arg
  for arg in "$@"; do check_number "$arg"; done
  local n="$1"
  shift
  printf '%s\n' "$@" | jq -s '{pull_requests: .}' |
    gh api -X POST "repos/$REPO/stacks/$n/add" --input - \
      --jq '"Stack \(.number): " + ([.pull_requests[].number | tostring] | join(" <- "))'
}

# List the open stacks, or the stack of PR $1.
cmd_status() {
  local query="per_page=100" filter='.[] | select(.open)'
  if [[ $# -gt 0 ]]; then
    check_number "$1"
    query="pull_request=$1"
    filter='.[]'
  fi
  local out
  out="$(gh api "repos/$REPO/stacks?$query" --jq "$filter"' |
    "Stack \(.number) (base \(.base.ref), \(if .open then "open" else "closed" end))",
    (.pull_requests[] | "  \(.number) \(.head.ref) \(.head.sha[0:8]): \(if .merged_at then "merged" elif .state == "closed" then "closed" elif .draft then "draft" else "ready" end)")')"
  echo "${out:-No open stacks.}"
}

# Stop if PR $1 is a draft, has a conflict, or has a check that did not pass.
check_layer() {
  local n="$1" draft state sha checks
  read -r draft state sha < <(gh api "repos/$REPO/pulls/$n" --jq '"\(.draft) \(.mergeable_state) \(.head.sha)"')
  [[ -n "${sha:-}" ]] || die "PR $n: the state is not readable."
  [[ "$draft" == "false" ]] || die "PR $n is a draft. Run: gh api -X POST repos/$REPO/pulls/$n/ccr/ready_for_review"
  [[ "$state" != "dirty" ]] || die "PR $n has a conflict. Merge its base branch into it and push."
  # The newest run of each check counts: a run that a newer one replaced can be canceled.
  checks="$(gh api --paginate "repos/$REPO/commits/$sha/check-runs?per_page=100" --jq '.check_runs[]' | jq -rs '
    if length == 0 then "no check ran"
    else [group_by(.name)[] | max_by(.id)
      | select(.conclusion | IN("success", "skipped", "neutral") | not)
      | "\(.name) \(.conclusion // .status)"] | join(", ") end')" || die "PR $n: the checks are not readable."
  [[ -z "$checks" ]] || die "PR $n is not ready to merge: $checks"
}

# Put PR $1 and each open PR below it into the merge queue.
cmd_land() {
  [[ $# -eq 1 ]] || usage
  check_number "$1"
  local top="$1" stack layers n sha answer uuid
  stack="$(gh api "repos/$REPO/stacks?pull_request=$top" --jq '.[0] // empty')"
  [[ -n "$stack" ]] || die "PR $top is in no stack. Run: stack.sh status"
  layers="$(jq -r --argjson top "$top" '
    .pull_requests | .[0:(map(.number) | index($top)) + 1][] | select(.state == "open") | .number' <<<"$stack")"
  [[ -n "$layers" ]] || die "PR $top is not open."
  for n in $layers; do check_layer "$n"; done

  # The SHA from the checks, so that a later push cancels the merge.
  sha="$(jq -r --argjson top "$top" '.pull_requests[] | select(.number == $top) | .head.sha' <<<"$stack")"
  answer="$(gh api -X PUT "repos/$REPO/pulls/$top/merge-async" -f merge_action=merge_queue -f sha="$sha")" ||
    die "GitHub refused the merge of PR $top: $answer"
  uuid="$(jq -r '.details.uuid // empty' <<<"$answer")"
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    [[ -n "$uuid" && "$(jq -r '.status // empty' <<<"$answer")" == "pending" ]] || break
    sleep 3
    answer="$(gh api "repos/$REPO/pulls/$top/merge-async/$uuid")"
  done
  echo "PRs $(echo "$layers" | paste -sd' '): $(jq -r '[.status, .details.message] | map(select(. != null)) | join(": ")' <<<"$answer")"
  [[ "$(jq -r '.status // empty' <<<"$answer")" != "failed" ]]
}

# Remove the stack link of stack $1. It changes no PR, base or branch.
cmd_unstack() {
  local n="${1:-}"
  [[ "$n" =~ ^[0-9]+$ ]] || usage
  gh api -X POST "repos/$REPO/stacks/$n/unstack" >/dev/null || die "Unstack of stack $n failed. Run: stack.sh status"
  echo "Stack $n is unstacked. The PRs keep their bases and branches."
}

need gh
need jq
need git

[[ $# -ge 1 ]] || usage
sub="$1"
shift
case "$sub" in
  create) cmd_create "$@" ;;
  add) cmd_add "$@" ;;
  status) cmd_status "$@" ;;
  land) cmd_land "$@" ;;
  unstack) cmd_unstack "$@" ;;
  *) usage ;;
esac
