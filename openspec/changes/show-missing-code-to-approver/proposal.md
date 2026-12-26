---
version: 5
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
| The job has no code from Git. | `"status": "no-commit"`. The command prints "The job had no code from Git." | Read the location of the job |
| No report: the phase did not end, it failed before its checkout, or it is from before this change. | `"status": "not-reported"`. The command prints "The launcher did not report if the code was complete." | Read the log of the plan phase |
| A launcher ends a plan phase with success and with no report. | The job fails with the reason "the launcher did not report the missing code of this job: update the launcher of the pool". | Update the launcher |

Evidence on main:

- No field of the job answer or of the plan summary tells it: `rg -n -i 'missingCode|submodule' internal/api/jobs internal/plansummary` has no hit.
- The end of a phase has two fields, `succeeded` and `message` (`pkg/runner/protocol/protocol.go`, `type Finish struct`).

## What changes

- `protocol.Finish` gets the field `missingCode`, with two counts and at most 50 paths. A complete checkout sends two zero counts and no path.
- `job.Outcome` and `job.Phase` get the same record. The store writes it in the transaction that ends the phase. A second finish under an ended claim changes nothing. A new plan of the job clears the record of the old one.
- Only a plan phase that succeeded keeps the paths. Each other end keeps the counts only, because no answer shows its paths.
- When a plan phase of a job with a commit reports success with no report, the server ends the phase as failed. So a report cannot be lost with no word, and an old launcher cannot repeat the phase.
- The job answer gives the status and the two counts for each phase. The plan summary and the reveal of a plan give the status, the counts and the paths.
- `opendustpan job plan` prints one line for each status, and the paths, before the changes.

Out of scope:

- The content of submodules and Git LFS files, and a `failOnDenied` that looks at the commit (#1994). Until then `failOnDenied` fails each job that gets code, so the notice, the job log and the guides do not name it as a way out. The reference of the source filter keeps the fact. The owner has the question of a check in the launcher (ADR 135 decision 6), together with the default.
- A change of the default. ADR 135 decision 6 is an owner decision.
- A refusal of the approval, or an extra confirmation. The person decides.
- The console, which reads the two answers (repository `OpenDustpan/console`).

## ADR check

- **ADR 135, The source pipeline.** Decisions 2 and 6 are owner-tagged. Changed by ADR 199 (extends decision 1), ADR 213 (extends decision 6), ADR 220 (decision 9), ADR 222 and ADR 226 (decision 6: the name "source filter") and ADR 441 (decision 2: the start key). Quote, decision 6: "Without it, the checkout holds the empty directory of the gitlink or the pointer file as it is." The change keeps this and shows it. Quote, decision 2: "reads the submodules and the Git LFS pointers of the commit from the pack, gets the allowed ones (decision 6)". That is the work of the fetch, and #1994 keeps it open. No decision says who tells the person about content that is not there. Conflict: none.
- **ADR 131, The runner protocol.** The owner decided the quoted text on 17 October 2026. Changed by ADR 139 (extends decision 6) and ADR 439 (decision 9). Quote: "two releases of skew between the server and a runner". A new required report would break a launcher of an earlier release. No release exists yet, and ADR 73 lets the protocol change until 1.0, so no launcher in this window lacks the report. Conflict: none.
- **ADR 102, Job plans and logs.** Changed by ADR 190, 194, 210, 220, 299, 307, 353, 378 and 452. None of them changes decision 11. The change adds no part to a plan and does not change its hash. Quote, decision 11: "One fenced transaction marks the item redacted, shreds its item key, appends the record to the `history.RedactionLog` and writes the audit entry." The path of a submodule is not content of the plan. It comes from the commit, as the directory in the location of the job does. This is a reading of the decision, and the lead tells the owner about it. Conflict: none.
- **ADR 151, Redaction.** Changed by ADR 154, 210, 217, 220, 384 and 420. Quote, decision 11: "A redaction destroys the content of one old". The record is not in the content of a history item, so the rule for backups does not cover it. So the job row and the backups keep the paths, also after a redaction of the plan or of the job log. The docs say it. Conflict: none.

## Open questions

none

Questions considered:

- **Does the launcher or the server find the missing content?** The launcher. It writes the files, so it knows what it did not write. The server streams the pack to the blob store and keeps no copy that it can read at any offset, so a scan there needs new disk space for each fetch: up to 2 GiB for the pack, and more for the results of its deltas. The lead decided this on 2026-12-26. A runner that lies about the field can also lie about the plan, so the report gives it no new power. When the fetch gets submodules later, the launcher still reports what is not on the disk.
- **Do the paths go into the job answer?** No. More people can read a job than its plan. The job answer has the counts only.
- **Does an old launcher keep working?** Not for a plan phase of a job with a commit. No tag shipped a launcher that gets code (ADR 73).
- **Does the redaction of a plan remove the paths?** No, and no answer shows them after it. See ADR 102 above.
- **Why a status and not `null`?** `null` has three causes, and one of them, a job with no code, is the case with the most missing code.
