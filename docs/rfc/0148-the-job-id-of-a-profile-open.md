---
rfc: 148
title: How the server knows the job when a job session opens a profile
status: accepted
created: 2026-12-22
adr: 451
---

# RFC 148. How the server knows the job when a job session opens a profile

Status: accepted. The owner accepted option A on 2026-12-22. ADR 451 records the decision. Issue #4123.

## Problem

The launcher of a job gets the credentials of each tool step from the server. It sends one request,
`POST /runner/v1/session/credentials`, with a proof of the key of its **job session** (ADR 133
decisions 11 and 12). The answer has the **job token** of the step. Main opens no profile here yet. ADR 203
decision 6 puts the open in this request, and the design of `open-profiles-in-runner-jobs` (not merged)
puts it before the issue of the job token, so that a refused open gives the launcher no token.

A profile can have a block `outputs/opendustpan`, which reads the outputs of another unit. ADR 273
decision 5 says how the server decides that read. The `Checker` reads the attachment "for the job of
the job-ID claim of the job token". For this open, no such token exists.

ADR 203 decision 4 has the same gap: "A job open is each open with a job token, whatever the consumer. A
direct open is each open with any other credential". Read literally, an open through a job session is a
direct open, and it needs `profile:open` of a caller that does not exist.

The question is only how the server knows the job. The sharing rule, the attachment authority and the
rest of ADR 273 decision 5 stay in each option.

**What it blocks.** The change `add-outputs-opendustpan-provider`, which builds this block. The change
`open-profiles-in-runner-jobs` refuses each provider block, so it does not wait. Step 13 of the exit test
of milestone 5 needs an output of each tool in a job of the other tool. A job
can already read these outputs through the REST API with its job token. The guide tells users not to copy
that token into a script, so a tool has no ready way to use the route. OpenTofu has no built-in way to
read a Pulumi stack, and ADR 207 decision 7 makes this block the bridge. The roadmap text of step 13
describes the read with a job token, where the grants of the starter decide. For this block, the
attachment authority decides.

**Out of the question:**

- An open with a job token keeps its rule. The Pulumi CLI and the OpenTofu provider open a profile in this
  way (ADR 209 decisions 4 and 5).
- A read from another namespace. ADR 393 (owner) gives it to a unit identity token.

## Options

### Option A. The claim of the job session

The route gives the `Checker` the **claim** of the session: the operation, the owner and the claim token.
The `Checker` reads the live claim and its job from the store. It gets no job ID from a caller.

| Rule | Main today | Test |
| --- | --- | --- |
| The server checks the proof of the session key at each request. | Exists | A request with the key of another session gets no value. |
| The session is refused when its lease expired, a takeover replaced its claim, or its runner is retired. | Exists, on both stores | One row for each case. |
| The `Checker` reads the claim again. It denies when the claim is not live, the job is not live, or the job runs another operation. | New for a session. For a job token, the token service and the `Checker` have these checks. | Each case, sent directly to the `Checker`. |
| The job never comes from the body, the profile or a caller. | Exists: the body has only the name of the step, and an unknown field is refused | A body with a job ID is refused. |
| The `Checker` reads the attachment itself, and denies when the spec of the job does not hold it. | New: only the conformance suite has the port `Attachments` | An unknown job, and an attachment of another job, are denied. |
| The unit and the namespace of the job match the attachment and the source unit. | The comparison exists (`Attachment.Covers`), with no caller | A unit outside the attachment, and another namespace, are denied. |
| No value leaves the server when the claim ends during the open. | Exists in part: the issue of the job token checks the claim, the job and the starter after the open | The job ends during the open, and the answer holds no value. |
| A renewal of the credentials (ADR 203 decision 7) follows the same rules. It issues no job token, so it checks the claim again before it answers. | New: no route serves it | A takeover during the renewal, and the answer holds no value. |

- Gives: a refused open leaves no token record. The `Checker` sees a takeover alone, and no caller
  names a job. The claim token is a counter and not a secret, so the claim does not authenticate a caller.
  The proof of the session key at the route does that.
- Costs:
  - A second kind of input for the `Checker`, and a small port that reads a claim. The store has such a
    read (`LookupClaim`).
  - When the claim ends after the open and before the issue of the token, the audit log has an allowed read
    whose values nobody got.
  - Changes of ADR 273 decision 5 and ADR 203 decision 4, and of the contract texts in `pkg/outputshare`.

A simpler form passes only the job ID. It is weaker: the `Checker` alone could not see a takeover, and a
caller with a mistake could name another live job.

### Option B. The job token first

The server makes the job token, and opens the profiles with it. The text of both ADRs stays true.

- Gives: no new input of the `Checker` and no change of an ADR. The change of the order is cheap in code.
- Costs: a refused open leaves a token record, and an audit entry that says "issued", for a token that nobody
  got. The record is harmless: the store keeps only a digest. But the audit log misleads its reader. The token
  store has no revoke, so a cleanup needs a new port method and both SQL adapters. A renewal issues no token,
  so option B gives it no answer.
- A variant splits the issue into a step that checks and a step that writes, with the open between them. It
  leaves no record, and it adds a second path to the most sensitive call of the token service.

### Option C. Do nothing

A job cannot read an output of another unit through a profile. The reads with the job
token stay.

## Proposal

Option A, with the claim and not a bare job ID. The ADR would say:

> For a read of outputs inside one namespace by an open of a profile:
>
> - When the request authenticates with a job session, the server takes the job from the live claim of that
>   session.
> - When the request authenticates with a job token, the server takes the job from the job-ID claim of the
>   token, as before.
> - The server accepts no other source for the job. A direct open has no job, and keeps its rule.
>
> An open through a job session is a job open, as an open with a job token is.

It would change ADR 273 decision 5 and ADR 203 decision 4.

## Open questions

None. The owner accepted option A on 2026-12-22.
