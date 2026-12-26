---
name: stacked-prs
description: "Use to make, extend, inspect or merge a stack of dependent pull requests in a cloud session, or when a change depends on a pull request that is not merged yet. Use it instead of the gh-stack skill: the gh stack command needs GraphQL, and the cloud proxy refuses GraphQL. This skill uses the REST API only."
---

# Stacked pull requests with the REST API

A stack is a chain of pull requests (PRs). The base of each PR is the branch of
the PR below it. The base of the bottom PR is `main`. A reviewer sees only the
diff of one layer. CI runs on each layer.

Do not use `gh stack`, `gh pr` or `gh api graphql` in a cloud session. They need
GraphQL, and the proxy answers 403. Use `scripts/stack.sh` or the routes below.

## When to stack

Stack when a change needs code from a PR that is not merged yet. Do not wait for
that PR. If two changes do not depend on each other, open two PRs against `main`.

## Make a stack

1. Start each branch on the tip of the branch below it.
2. Push the branches: `git push -u origin <bottom> <next>`.
3. Write one PR body for each branch that has no PR. Name the file `<branch>.md`
   and change each `/` in the branch name to `-`.
4. Run `scripts/stack.sh create --bodies <dir> <bottom> <next>...`. The command
   opens a draft PR for each branch that has none. Then it links the PRs.

To put more PRs on top of a stack, run `scripts/stack.sh add <stack> <PR>...`.
The base of the first new PR must be the branch of the top PR.

`scripts/stack.sh status` lists the open stacks. `scripts/stack.sh status <PR>`
shows the stack of one PR.

## Change a lower layer

1. Commit on the branch of that layer and push it.
2. Merge that branch into the branch above it and push. Do this again for each
   layer above.

Do not rebase and do not force-push.

## Merge a stack

Only the session that is responsible for merges does this step. Other sessions
report the head SHA of each layer when its review passes and its CI is green.

Run `scripts/stack.sh land <PR>`. The command puts that PR **and each open PR
below it** into the merge queue. Give the top PR to merge the full stack. Give a
lower PR to merge only the lower part. Before it sends the request, the command
checks each of these PRs: it is not a draft, it has no conflict and its checks
passed. It cannot check the reviews. Make sure that each layer has its review.

GitHub changes the base of the next PR to `main` when the PR below it merges. If
the next PR then has a conflict, merge `main` into its branch, do the check below
and push. A PR with a conflict gets no CI run.

## Check the merge after the base landed as a squash

A PR lands on `main` as one squashed commit. The branch above it still has the
original commits. Git then does not know that `main` has the same change. A merge
of `main` can bring back code that your PR removes, also in a file with no
conflict. The result can compile and pass all tests.

So compare the change of your PR before and after each such merge, before you push:

```sh
old_head=<the head of your branch before the merge>
old_base=<the last commit of the lower branch that your branch contains>
git diff "$old_base" "$old_head" | git patch-id --stable
git diff origin/main HEAD | git patch-id --stable
```

If the two IDs are equal, the merge did not change your PR.

If they differ, find each file that differs:

```sh
diff <(git diff --numstat "$old_base" "$old_head") <(git diff --numstat origin/main HEAD)
```

This list can miss a file whose number of lines is the same. When it is empty,
compare the two full diffs.

For each file, run `git diff "$old_base" origin/main -- <file>`:

- The output is empty: `main` has only the change of the lower PR. Take your
  version: `git checkout "$old_head" -- <file>`. Then compare the IDs again.
- The output is not empty: `main` has another change of the file. Keep both
  changes. The IDs then differ by design. A reviewer must read the difference of
  the two diffs. Name the file in your report.

## Routes

The prefix is `repos/OpenDustpan/OpenDustpan`. Call each route with `gh api`.

| Route | Use |
| --- | --- |
| `GET stacks?pull_request=<PR>` | The stack that contains a PR. With no filter, all stacks, also the closed ones. |
| `GET stacks/<stack>` | One stack. |
| `POST stacks` with `{"pull_requests":[1,2]}` | Make a stack from 2 to 100 PRs, bottom to top. |
| `POST stacks/<stack>/add` with `{"pull_requests":[3]}` | Put PRs on top of a stack. |
| `POST stacks/<stack>/unstack` | Remove the PRs that are not merged from the stack. Each PR keeps its branch and its base. |
| `PUT pulls/<PR>/merge-async` with `merge_action=merge_queue` and `sha=<head>` | Put a PR and each open PR below it into the merge queue. |
| `GET pulls/<PR>/merge-async/<uuid>` | The result of that request: `pending`, `enqueued`, `merged` or `failed`. |

The number of a stack is not the number of a PR. GitHub documents the routes in
[stacks](https://docs.github.com/en/rest/pulls/stacks) and
[asynchronous merge](https://docs.github.com/en/rest/pulls/pulls#merge-a-pull-request-asynchronously).

## Errors

- `Auto-merge is not supported for stacked pull requests` (422): use
  `scripts/stack.sh land`, not the `ccr/auto_merge` route.
- `Merging a pull request with auto-merge enabled is not allowed` (422): someone
  enabled auto-merge on the PR, and a session may not be able to clear it. Push
  the same commit to a new branch, open a PR for it, and close the old PR.
- 422 from `POST stacks`: the base of a PR is not the branch of the PR below it.
  Set it with `gh api -X PATCH repos/OpenDustpan/OpenDustpan/pulls/<PR> -f base=<branch>`.
- 409: another request changes the stack, or a merge request is pending. Read
  the stack again before you send a new request.
