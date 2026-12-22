---
rfc: 148
title: The source of the job ID when a job opens a profile
status: discussing
created: 2026-12-22
---

# RFC 148. The source of the job ID when a job opens a profile

Status: discussing.

## Problem

A job can open a profile with a block `outputs/opendustpan`, which reads the outputs of another
unit. ADR 273 decision 5 says how the server decides this read. The profile service passes a
reference to the attachment, and the `Checker` reads that attachment "for the job of the job-ID
claim of the job token".

That job token does not exist at the open:

- The launcher sends one request for each tool step, `POST /runner/v1/session/credentials`, with a
  proof of the key of its job session (ADR 133 decisions 11 and 12).
- The design of profiles for runner jobs (the OpenSpec change `open-profiles-in-runner-jobs`, not
  merged) opens the profiles in this request, before it issues the job token. A refused open then
  answers no token. The git credential of the same request follows this order on main.

So the server needs another source for the job ID, or another order. Only the source of the ID is in
question. Each other check of ADR 273 decision 5 stays in both options.

## Options

### Option A. The claim of the job session

The credentials route takes the job ID from the live claim of the job session. It gives this ID and
the reference to the `Checker`. Each point has a test:

| Point | State on main | Test |
| --- | --- | --- |
| The server checks the proof of the session key at each request. | Exists | A request with the key of another session gets no value. |
| A session whose lease expired, whose claim a takeover replaced, whose runner is retired, or whose job ended is refused before the open. | Exists for the claim and the runner: the session store reads both at each request. New: the `Checker` refuses a job that is not live. | One row for each case. The audit log has no allowed read. |
| The job ID never comes from the request body, the profile or the launcher. | The body has only the name of the step | A body with a job ID is refused by the strict decode. |
| The `Checker` reads the attachment itself, and denies on an unknown job. | New: no code serves the port `Attachments` yet | A job ID with no job, sent directly to the `Checker`, is denied. |
| The job, its unit and its namespace match the session and the attachment. | New | The ID of another live job, a unit outside the object of the attachment, and an attachment of another namespace are denied, one row for each. |

- Gives: a refused open leaves no job token. The proof covers this one request, and the token would
  prove nothing more: the server would make it from the same claim.
- Costs: one input of the `Checker` for the job ID, next to the reference. Only the credentials route
  fills it. A change of the text of ADR 273 decision 5.

### Option B. The job token first

The credentials route issues the job token, and then opens the profiles with it. The text of ADR 273
stays true.

- Gives: no new input of the `Checker` and no change of an ADR.
- Costs:
  - The change of the order is cheap in code.
  - **A refused open leaves a live token record.** The issue writes the record and its audit entry in
    one transaction, before the open. The launcher never gets the token, so nobody can use it. But the
    audit log says that the server issued it. The token store has no revoke today: it has `Issue` and
    `GetByDigest`. The record authenticates until the claim or the step deadline ends.
  - A clean fix is a new revoke in the port, its conformance cases, and both SQL adapters. If the revoke
    fails, the record stays.
  - The server would authenticate a token that it made some lines before. This proves no new fact about
    the launcher.

### Option C. Do nothing

A job cannot open a profile that has a block `outputs/opendustpan`. The milestone 5 exit test needs
this read in both directions.

## Proposal

Option A. It keeps each check of ADR 273 decision 5, and a refused open leaves nothing behind.

The ADR would say: "For an open of a profile block by a job, the job ID comes from the claim of the job
session that the credentials route checked at this request. For each other read by a job, it comes from
the job-ID claim of the job token, as before." It would change ADR 273 decision 5. It would also make
ADR 203 decision 4 clear, which says that a job open is "each open with a job token".

## Open questions

1. Does the owner accept option A?
