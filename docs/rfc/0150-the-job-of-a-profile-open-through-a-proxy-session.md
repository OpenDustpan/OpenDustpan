---
rfc: 150
title: How the server knows the job when a proxy session opens a profile
status: accepted
adr: 484
created: 2026-12-22
---

# RFC 150. How the server knows the job when a proxy session opens a profile

Status: accepted. The owner selected option A with one state version per source and job attempt (ADR 484).

## Problem

A job can have two sessions with the server. The launcher has a **job session**. The job proxy, which runs
outside the sandbox, has a **proxy session** (ADR 330 decisions 1 and 2). ADR 330 decision 5 gives the job proxy its own
credentials: a profile has the export key `proxy`, and only the consumer `job-proxy` gets it. ADR 353 says
that the server derives this consumer from the proxy session.

A value of `exports.proxy` can name a provider block, and the block can be `outputs/opendustpan`, which reads
the outputs of another unit. The server decides that read for a job. ADR 451 says where the job comes from:
the live claim of a job session, or the job token. It accepts no other source, and it says that it does not
decide the source for a proxy session. So this open cannot read the block.

**Who it affects.** A team that wants a value of `exports.proxy` from an output of another unit. This provider
reads plain outputs only, so the likely case is a value that is not secret, for example the `ca` of an
internal host that another stack makes.

**What main has (read only, 2026-12-22).** No route opens a profile for a proxy session. The proxy session
itself exists: its handoff token has the kind `proxy`, the claim is that of the job, and
`internal/proxysessionsvc` checks the kind of the session and its live claim at each request.

**Not in question:** the sharing rule, the attachment authority and the audit entry of ADR 273 decision 5, the refusal of
a job of an unprotected ref, and the rule that the launcher never gets `exports.proxy`.

## Options

### Option A. The live claim of the proxy session

The rule of ADR 451 decisions 1 to 4 also applies to a proxy session. The route gives the `Checker` the claim
of the session, and the `Checker` reads the live claim and its job again.

- Gives: one rule for both sessions of a job, and a `Checker` that has the code for a claim already.
- Costs:
  - The audit log has two reads of one output when the launcher and the job proxy both need the block. The
    entry must name the consumer, so that a reader can tell them apart.
  - The two opens can see different values, when the source unit changes between them.
  - The proxy session gets a read that it does not have today. A job proxy that an attacker controls could then get
    the outputs that `exports.proxy` names. It gets the other values of `exports.proxy` in any case.

### Option B. Refuse the block for the consumer `job-proxy`

The save of a profile refuses a value of `exports.proxy` that names a block `outputs/opendustpan`, and the
open refuses it too.

- Gives: no new read, and an early error that names the export.
- Costs: the team copies the value into the profile by hand, and it gets old. A later change of the rule
  must allow what the save refused.

### Option C. Do nothing

ADR 451 stays as it is. The open refuses the block when a proxy session asks for it. The person sees the error at the start of the job proxy and
not at the save.

## Original proposal

Option A, when the first user needs it. Until then option C is enough, because no route opens a profile for a
proxy session. The change that adds this route decides between A and B first, so that option C does not become
the behavior of a release without a decision.

## Questions at review

1. Does the owner accept option A for a proxy session?
2. With option A, must both opens of one job give the same value? If yes, the first open has to fix the ID of
   the state that it read.

## Checklist

- [x] Tolerates asynchronous replication between installations: each option only reads, inside one namespace, on the installation that runs the job (ADR 248 decisions 3, 6 and 9).

## Outcome

On 31 December 2026 the owner accepted option A and answered yes to both questions.
[ADR 484](../adr/0484-the-job-of-a-profile-open-through-a-proxy-session.md)
requires each open to pass current checks and use the first state version for that source and attempt.
If the version is inaccessible, refuse and request a new attempt. The route stays disabled until a real
consumer and passing tests exist.
