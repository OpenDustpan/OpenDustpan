---
version: 2
---

Issue: #6273, and the fetch part of #1994. It depends on the change `give-runner-jobs-their-code` (#5569).

## Why

**Persona: the person who approves a plan.** A commit can have a submodule or a Git LFS file. When the source filter of the namespace leaves its content out, the plan runs with an empty directory or with a pointer file. OpenTofu can then propose to delete the resources that the missing code describes. The person sees the deletes, but not their cause.

**Persona: the platform engineer who sets the source filter.** They set `failOnDenied` so that such a job fails. With `give-runner-jobs-their-code` alone, the fetch does not look into the commit. So with `failOnDenied` each job of the namespace that gets code fails, also when its commit has no such content. The setting stops all work, and nobody can use it.

The user path that this change must make work:

1. **Fetch.** The server gets the pack of the commit and looks for submodules and Git LFS files.
2. **Filter.** With `failOnDenied`, only a commit that has such content fails its job. The reason names the counts and the first paths.
3. **API.** Without `failOnDenied`, the job runs. The job answer has the counts.
4. **Plan.** The summary of the plan gives the counts and the paths, in the same answer as the deletes and the plan binding.
5. **CLI.** `opendustpan job plan` prints the counts and the paths before the changes.
6. **Docs page.** The jobs API reference, the guide for jobs and the reference of the source filter say what the notice means and what `failOnDenied` does.

| What the person can meet | What the answer says | What helps |
| --- | --- | --- |
| Content is missing, and `failOnDenied` is `false`. | The counts, and in the plan summary the paths. | A rejection of the plan, or `failOnDenied` |
| Content is missing, and `failOnDenied` is `true`. | The job fails: "the commit has 1 submodule(s) and 0 Git LFS file(s) that the source filter does not allow: \"modules/net\"". | Remove the content from the commit, or change the filter with `PUT .../source-filter` |
| The filter allows such content, and the commit has it. | The job fails: "this server release cannot get submodules or Git LFS files", with the paths. | Remove the patterns from the filter |
| The snapshot is older than this change. | `"missingCode": null`. The docs say that null is "not recorded", and not "complete". | Start a new job for another commit, or wait for the retention |

Evidence:

- On main, no field of the job answer or of the plan summary tells it: `rg -n -i 'missingCode|submodule' internal/api/jobs internal/plansummary` has no hit.
- In `give-runner-jobs-their-code`, the fetch fails when the filter has a pattern or `failOnDenied`, before it reads the commit (scope text of its proposal: "A commit of a namespace whose filter allows submodules or large files, or has `failOnDenied`, fails its fetch").

## What changes

- The fetch reads the trees of the commit from the pack, and the start of each blob of at most 1,024 bytes. It makes a record of the submodules and the Git LFS pointer files: two counts and at most 50 paths.
- With `failOnDenied`, the fetch fails only for a commit with a count above zero. With a pattern in `submodules` or `largeFiles`, it fails only for a commit that has content of that kind.
- The snapshot holds the record. The store writes it in the transaction that makes the snapshot ready.
- The server copies the record to the phase in the transaction that ends the phase, because a snapshot can end before the plan.
- The job answer gives the two counts for each phase. The plan summary gives the counts and the paths, because a reader of it holds the right to read the plan.
- `opendustpan job plan` prints them before the changes.
- The reader of git packs moves to a package that the server and the launcher can import. Its code and its tests stay the same.

Out of scope:

- The content of submodules and Git LFS files.
- A change of the default. ADR 135 decision 6 is an owner decision.
- A refusal of the approval, or an extra confirmation. The person decides.
- A field in the runner protocol. The launcher still names the missing content in the job log, from its own view of the files that it wrote.
- The console, which reads the two answers (repository `OpenDustpan/console`).

## ADR check

- **ADR 135, The source pipeline.** Decisions 2 and 6 are owner-tagged. Changed by ADR 441 (decision 2: the start key), and by ADR 213, 222 and 226 (decision 6: `protectedBranches` and the name "source filter").
  - Quote, decision 2: "reads the submodules and the Git LFS pointers of the commit from the pack, gets the allowed ones (decision 6), and records the snapshot ready". The change does the first and the last part. The second part stays open, and the fetch says so when it matters.
  - Quote, decision 2: "never writes a work tree", and "No git library with a work tree runs in the server." The scan writes no file of the commit. It uses the reader of the launcher, with the standard library only.
  - Quote, decision 2: "The server needs the pack format only to read `.gitmodules`, the gitlinks and the pointer files of the commit." The scan reads the last two.
  - Quote, decision 6: "`failOnDenied` fails the `source.fetch` operation when the commit has a submodule or a pointer that the policy does not allow. Without it, the checkout holds the empty directory of the gitlink or the pointer file as it is." The change makes the first sentence true and keeps the second.
  - Conflict: none.
- **ADR 272, The public SDK surface.** Decision 4 has no owner tag (the status line tags decisions 1 to 3). Changed by ADR 364 and ADR 430. Quote: "a wire contract between two modules must be public", with `pkg/runner/protocol` as the first case: "the server module, the runner module and the launcher share it". The pack is what the server sends to the launcher, and both read it. So its reader goes beside the protocol, as `pkg/runner/gitpack`. Conflict: none.
- **ADR 102, Job plans and logs.** Decision 2 defines the two parts of a plan. The change adds no part and does not change the hash of the plan. Conflict: none.

## Open questions

none

Questions considered:

- **Does the launcher or the server find the missing content?** The server, for the filter and for the notice (lead, 2026-12-26). One scan gives both, a runner cannot change the notice, and the runner protocol stays as it is.
- **Do the paths go into the job answer?** No. More people can read a job than its plan. The job answer has the counts only.
- **Does a pattern need `.gitmodules`?** Not in this change. No fetch can get the content yet, so a filter with a pattern and a commit with content of that kind fail in any case, whatever the URL is.
