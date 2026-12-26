---
version: 3
---

Issue: #6273. It depends on the change `give-runner-jobs-their-code` (#5569).

## Why

**Persona: the person who approves a plan.** A commit can have a submodule or a Git LFS file. When the source filter of the namespace leaves its content out, the plan runs with an empty directory or with a pointer file. OpenTofu can then propose to delete the resources that the missing code describes. The person sees the deletes, but not their cause.

The job log names the missing content (part 1 of #6273, in #5906). A person who approves reads the plan, and possibly not the log.

The user path that this change must make work:

1. **API.** The person reads the job. The plan phase says how many submodules and Git LFS files had no content.
2. **Plan.** The person reads the summary of the plan. It gives the same counts and the paths, in the same answer as the deletes and the plan binding.
3. **CLI.** `opendustpan job plan` prints the counts and the paths before the changes.
4. **Docs page.** The jobs API reference and the guide for jobs say what the notice means, and that such a plan can be wrong.

| What the person can meet | What the answer says | What helps |
| --- | --- | --- |
| Content is missing. | The counts, and in the plan summary the paths. | `opendustpan job plan`, then a rejection of the plan |
| The phase did not report. | `"missingCode": null`. The docs say that null is "not reported", and not "complete". | Read the log of the plan phase |
| A launcher ends a plan phase with success and with no report. | 400 `invalid`: "the launcher did not report the missing code of this job. Update the launcher." The job fails. | Update the launcher of the pool |

Evidence on main:

- No field of the job answer or of the plan summary tells it: `rg -n -i 'missingCode|submodule' internal/api/jobs internal/plansummary` has no hit.
- The end of a phase has two fields, `succeeded` and `message` (`pkg/runner/protocol/protocol.go`, `type Finish struct`).

## What changes

- `protocol.Finish` gets the field `missingCode`: `{"submodules": n, "largeFiles": n, "paths": [{"kind": "submodule", "path": "..."}]}`, with at most 50 paths. A complete checkout sends zero counts and no path.
- `job.Outcome` and `job.Phase` get the same record. The store writes it in the transaction that ends the phase. A later report does not change it.
- The server refuses the success of a plan phase whose job has a commit when the field is absent. So a report cannot be lost with no word.
- The job answer gives the two counts for each phase. The plan summary gives the counts and the paths, because a reader of it holds the right to read the plan.
- `opendustpan job plan` prints them before the changes.

Out of scope:

- The content of submodules and Git LFS files, and a `failOnDenied` that looks at the commit (#1994). Until then `failOnDenied` fails each job that gets code, so the notice, the job log and the guides do not name it as a way out. The reference of the source filter keeps the fact. The owner has the question of a check in the launcher (ADR 135 decision 6), together with the default.
- A change of the default. ADR 135 decision 6 is an owner decision.
- A refusal of the approval, or an extra confirmation. The person decides.
- The console, which reads the two answers (repository `OpenDustpan/console`).

## ADR check

- **ADR 135, The source pipeline.** Decision 6 is owner-tagged. Changed by ADR 213 (extends decision 6), ADR 222 and ADR 226 (the name "source filter"). Quote: "Without it, the checkout holds the empty directory of the gitlink or the pointer file as it is." The change keeps this and shows it. Decision 2 is owner-tagged. Quote: "reads the submodules and the Git LFS pointers of the commit from the pack, gets the allowed ones (decision 6)". That is the work of the fetch, and #1994 keeps it open. No decision says who tells the person about content that is not there. Conflict: none.
- **ADR 102, Job plans and logs.** Decision 2 defines the two parts of a plan. The change adds no part and does not change the hash of the plan. Conflict: none.
- **ADR 256, 101 and 134** define the claim and the end of a phase. The field travels with the end, under the same claim. Conflict: none.

## Open questions

none

Questions considered:

- **Does the launcher or the server find the missing content?** The launcher. It writes the files, so it knows what it did not write. The server streams the pack to the blob store and keeps no copy that it can read at any offset, so a scan there needs new disk space for each fetch: up to 2 GiB for the pack, and more for the results of its deltas. The lead decided this on 2026-12-26. A runner that lies about the field can also lie about the plan, so the report gives it no new power. When the fetch gets submodules later, the launcher still reports what is not on the disk.
- **Do the paths go into the job answer?** No. More people can read a job than its plan. The job answer has the counts only.
- **Does an old launcher keep working?** Not for a plan phase of a job with a commit. No tag shipped a launcher that gets code (ADR 73).
