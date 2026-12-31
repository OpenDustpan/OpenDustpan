# 484. A proxy session takes the job from its live claim and shares the output version with the launcher

Status: accepted · 2026-12-31. The project owner accepted option A of [RFC 150](../rfc/0150-the-job-of-a-profile-open-through-a-proxy-session.md) with one state version per source and attempt.

Changes:

- Changes ADR 203 decision 4: a profile open through a proxy session is a job open.
- Changes ADR 273 decision 5: a proxy session can identify the job for an output read inside one namespace.
- Changes ADR 451 decision 1: the live claim of a proxy session is also a source of the job.
- Extends ADR 451 decisions 2, 3 and 4: the same job and claim checks apply to a proxy session.

## Context

The launcher and the job proxy can need different fields from one source
through `outputs/opendustpan`. The source can change between opens.
The two sessions need the same state version, but each must prove its own
right to read.

## Decision

1. **Identity (owner).** The route verifies the session kind and proof of
   its key. It derives the consumer `job-proxy` from the proxy session
   (ADR 353). It passes only the claim as evidence of the job. The
   `Checker` reads the live claim and its job again to derive the job,
   attempt and namespace. A caller cannot select any of them.
2. **Each open (owner).** Apply the job rules to each open, including
   renewals. Check the live claim, job and operation before the read and
   again before release. Refuse an unprotected ref. Check the current
   sharing rule, attachment reference and grants of the attachment
   authority on each read, including through imports. Never reuse an
   earlier authorization. Resolve only the exports for this consumer.
   Only the job proxy gets the referenced fields of `exports.proxy`
   (ADR 330 decision 5). It gets no launcher exports.
3. **One version (owner).** For each job attempt and stable output source
   ID, the first authorized read fixes the state version ID. Record it
   atomically before release. Both consumers use that record across
   sessions and server instances. Concurrent first reads must use the same version
   or refuse the open. The record grants no
   access to history (ADR 273 decisions 1 and 7). If the server cannot
   read that exact version under current rules, refuse the open and
   request a new attempt. Never substitute another version.
4. **Audit (owner).** Keep the audit rules of ADR 273. Record each read
   separately with its consumer and source version ID, even when both
   use the same version. Record denials without output values.

## Consequences

The rules for job tokens, direct opens and reads across namespaces stay
in force. This decision adds no route. Keep the proxy profile route
disabled until a real consumer exists and tests prove these rules,
including concurrent opens, lost access and claim expiry during an open.
