# Record the December decisions on operation termination

Part of #4843

## Problem

After node loss, an operator needs to know what the server can prove.
A missing pod alone cannot tell the operator whether an apply succeeded.

## Evidence

- [December 18](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7856801950).
  The Kubernetes API must confirm termination of every container or
  absence of the pod with the recorded UID. A workload report alone fails.
- [December 19](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871684478).
  Cancel sends a stop signal, waits for pool grace and calls for deletion
  by pod UID. The API shows the effective grace (5 minutes by default,
  30 seconds to 30 minutes). On node loss a plan fails and can run again.
  For apply or destroy the wait for UID absence is up to 15 minutes.
  An unconfirmed end keeps the lock, bars replay and shows the available
  and missing evidence.
- [December 19 alert](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871766294).
  A separate high-severity event uses the existing webhook, chat and email
  sinks. Both banners stay until a person checks the infrastructure and
  performs an audited force-unlock.

## Fix boundary

Record these decisions and the [independent review of the draft at ac6774da2](https://github.com/OpenDustpan/OpenDustpan/pull/5485#issuecomment-7900997862)
in the [lifecycle proposal](../../operation-lifecycle/proposal.md#independent-review),
design and review checklist. Findings 1–6 and 8–10 remain questions for
the owner. Finding 7 uses the automatic action rule in `AGENTS.md`.
Finding 11 restores numbering. The review found five blockers. It does
not approve the contract.

## Check

Compare the bounds, evidence and recovery text with the three comments.
Trace all 11 findings to the proposal. Verify that task 0.1 stays open.
Run `make openspec-validate` and `make docs-lint`.

## ADR check

- ADR 416 decision 3 (owner): "The server requires the recorded result, closed logs and consistent termination evidence. A helper exit of zero alone cannot prove success." and "Never replay a changing command after a recorded start." Changed by: ADR 427 extends decision 3, ADR 429 extends decision 4. Current rule: this ADR, with ADR 427, 429.
- ADR 427 decisions 1 and 2 (owner): "The handoff is a Unix socket" and "The server counts a workload as ended only when the API server reports that each container of the pod terminated, or that the pod with the recorded UID does not exist." Changed by: ADR 434 changes decision 4. Current rule: this ADR, with ADR 434.
- ADR 434 decision 3 (untagged): "A container that the cluster adds counts for the evidence of termination (ADR 427 decision 2)." Changed by: none. Current rule: this ADR.
- ADR 136 decision 1 (owner): "One Job for each claim",
  "`activeDeadlineSeconds` and `terminationGracePeriodSeconds` from the
  limits of the launcher". Decisions 2, 4 and 6 (untagged): "The coordinator
  fills a pod template of the team", "delete on Jobs, get on pods", "It needs no
  other permission." and "When the heartbeat answer lists a claim as lost, the
  coordinator deletes its Job in the foreground." Changed by: ADR 139, ADR 305, ADR 416 changes decisions 2 and 5. Current rule: this ADR, with ADR 139, 305, 416.
- ADR 239 decision 1 (untagged): "A force-unlock needs `unit:write-forced` on the workspace unit, on the TFE-compatible API and on the http backend." Changed by: none. Current rule: this ADR.
- ADR 100 decision 9 (untagged): "A takeover never repeats a change". Changed by: no item of the list names decision 9 (`awk '/^Changed by:/,/^## /' docs/adr/0100-*.md | grep "decision 9"` gives no output); ADR 125, 130, 145, 286 and 314 change ADR 100 with no decision number, and none of them is about a takeover. Current rule: this ADR, with ADR 110, 125, 128, 130, 135, 139, 144, 145, 148, 190, 213, 258, 263, 286, 299, 304, 314, 353, 386. It stays in force under ADR 416.

## Open questions

none

Which decisions can this record document? The three comments above give
the accepted text. Does UID absence select an outcome? The owner says
"Then" without distinguishing the two cases. The lifecycle proposal keeps
both readings open. Does the request grant pod deletion authority? ADR 136
lists get on pods. The conflict stays with the owner. This record changes
only documentation and leaves the capability gate open.
