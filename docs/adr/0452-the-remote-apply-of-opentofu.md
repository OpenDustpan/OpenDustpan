# 452. The remote apply of OpenTofu runs as one job and waits at the terminal

Status: accepted · 2026-12-22. Accepted by the project owner on 22 December 2026. Closes RFC 30

Changes:

- Changes ADR 254 decisions 1, 7, 9 and 10: the server serves the apply, the saved cloud plan and the `remote` backend.
- Extends ADR 300 decision 6: the form of the signed log URL and the end of its validity.
- Changes ADR 102 decision 7: a stale plan ends the run of a CLI and does not plan again.
- Extends ADR 100 decision 4: a refresh that a CLI starts has the phases plan and apply.

## Context

ADR 254 serves speculative plans on runners and refuses each apply. Its
decision 10 lists the points that an apply needs. The section "Proposal for
Milestone 5: the remote apply" of
[RFC 30](../rfc/0030-opentofu-remote-execution.md) answers these points. It
gives the options, the facts of the OpenTofu source, the end-to-end steps and
the security tests.

The project owner accepted the proposal on 22 December 2026. The question was
"Run `tofu apply` on a runner, with your terminal waiting for approvals". The
owner answered it, with nine other questions, with "Yes to all ten".

A newer decision of the owner replaces one value of the proposal: the grace
period of a cancel. Decision 9 has the newer value. An older decision of the
owner stays in place of another point: the proposal made `agent-pool-id`
read-only, but the owner made it writable on 18 October 2026. Decision 7 has
the decision of the owner.

## Decision

1. **One job with a plan and an apply (owner, 2026-12-22).** `tofu apply`
   starts one job with the phases `plan` and `apply` and the source kind
   `cli`. The principal of the token of the CLI starts it. After a plan with
   changes and no `deny`, the run is `planned` and `is-confirmable` is true.
2. **The terminal waits for approvals (owner, 2026-12-22).** `actions/apply`
   is a request to apply. It is not an approval. It needs `unit:run-apply`, or
   `unit:run-destroy` for a destroy. A principal other than the starter can
   send it, and its audit entry names that principal. The job then meets the
   gates of `change.apply`. While other people approve, the run is
   `confirmed`, so the CLI waits. A rejection, or an approval that nobody
   gives in time, ends the run as `discarded`.
3. **The apply uses the stored plan (owner, 2026-12-22).** The apply phase
   applies the `plan-apply` part of the plan phase of the same job. When the
   plan is stale, the run ends as `errored` with the message "The state
   changed after the plan. Run tofu apply again." The job does not plan again,
   because the CLI cannot show a second plan for one run.
4. **`-auto-approve` never skips an approval rule (owner, 2026-12-22).**
   `auto-apply` is the request to apply, made at the start. The job applies
   with no second call only when the decision record of `change.planned` has
   `autoApply: true` and no approval requirement waits. Otherwise the run
   waits as `confirmed`. The workspace setting `auto-apply` has the same
   meaning for the `remote` backend.
5. **The saved cloud plan (owner, 2026-12-22).** `tofu plan -out FILE` starts
   a job whose apply phase waits for a request. The run is
   `planned_and_saved` with `is-confirmable` true. `tofu apply FILE` sends the
   request of decision 2. A run whose plan is older than the maximum plan age
   answers `is-confirmable` false. The run ID is `run-` and the ID of the job
   without the prefix of the job ID.
6. **The `remote` backend (owner, 2026-12-22).** The server serves the
   `remote` backend too, with its own end-to-end step. The workspace answers
   as `terraform-version` the version that the pool of the unit reports for
   its runners. The user documentation says that the workstation must run the
   same version.
7. **The pool of a workspace is writable (owner, 2026-10-18, confirmed
   2026-12-22).** A write of `agent-pool-id` on the TFE-compatible workspace
   sets the runner pool in the unit settings, and `execution-mode` is writable
   too. Each write needs the authorization of the tool-neutral settings route.
   At the point of use, the server refuses a write without it. A read answers
   the ID of the pool. The server does not serve the TFE agent pool API (lead, 2026-12-22).
   Labels stay text for people (lead, 2026-12-22).
8. **The log URL is signed (owner, 2026-12-22).** The MAC covers the job, the
   phase, the principal and the expiry, under a key of the installation. The
   path is `/api/v2/logs/<job ID>/<phase>/<token>` (lead, 2026-12-22). The
   token holds the stable ID of the principal, the expiry and the MAC, because
   the CLI sends no other credential and the server must know whose permission
   to check. The token is never in a log of the server or in an audit entry
   (lead, 2026-12-22). The URL is valid while its phase is not at its end, plus
   15 minutes, and never longer than the timeout of the job. The expiry in the
   token is that limit. The server gives the URL only to a caller with
   `job:read-logs`. At each read it checks the MAC, the limit, the state of the
   phase, and that the principal still holds `job:read-logs`.
9. **Cancel and discard (owner, 2026-12-22).** `actions/cancel` cancels the
   job. The launcher sends `SIGINT` to the step, and `SIGKILL` after the grace
   period. The runner pool sets the grace period: 5 minutes by default, and
   from 30 seconds to 30 minutes (owner, 2026-12-19). This value replaces the
   10 minutes of the proposal. `actions/discard` rejects a job that waits,
   with a reason that names the principal. The server does not serve
   `force-cancel`, because OpenTofu does not send it.
10. **The arguments of a run (owner, 2026-12-22).** `is-destroy` is the
    operation `destroy`. `refresh-only` is the operation `refresh`, with the
    phases `plan` and `apply`, because the person must see the plan before the
    confirmation. `target-addrs` and `replace-addrs` become `-target` and
    `-replace` arguments. Each address passes a parser of resource addresses,
    which is an allowlist of the grammar. The launcher gets each address as
    one argument and never as text for a shell.

Benchmark: a CI job that waits for the reviewer of a deployment environment
stays open and continues after the approval. HCP Terraform keeps the terminal
open while a run waits for its confirmation.

## Consequences

- ADR 254 stays the rule for speculative plans. Until the apply lands, the
  server refuses each route of an apply, as ADR 254 decision 7 says.
- A person at the terminal can wait for hours. The CLI can stop before the
  approval. The job stays, and the console and the API show it.
- A stale plan costs the person one more command. A job that no CLI started
  still plans again, as ADR 102 decision 7 says.
- An unknown job state maps to the run status `errored`, never to `applied`.
- Each route lands with its end-to-end step with the real OpenTofu CLI first.
