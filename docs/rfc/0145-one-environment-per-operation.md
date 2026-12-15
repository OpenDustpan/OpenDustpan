---
rfc: 145
title: One disposable environment per operation
status: discussing
created: 2026-12-15
---

# RFC 145. One disposable environment per operation

Status: discussing. This is the preferred direction for the next experiment.
[RFC 144](0144-one-kubernetes-job-per-step.md) records the alternative and
the Kubernetes trials. No accepted decision changes here.

## Problem

An engineer wants to run an existing project in the team's network. A
platform engineer wants to offer compute, network access and identities
through a runner pool under the cluster's existing restrictions. Neither
should have to describe a Kubernetes workload for each project.

The user chooses an operation and its context. The context includes the
source revision, directory, target, toolchain, inputs, pool and requested
identity and permissions. The server checks that request against the rights
of the caller and the limits of the unit and pool. The tool determines how
much work one invocation does.

| User request | Scope of one environment |
| --- | --- |
| Import one resource | One address in one workspace with one identity |
| Run Pulumi up | The stack update, including the tool's own preview if requested |
| Run Terragrunt across a directory tree | Terragrunt discovers and orders the work within the invocation |

These examples describe the desired experience. They add no tool support.
If units require different identities or approvals, the user can request
separate operations. Refuse an invocation that exceeds the authorised scope.
Never combine grants to make a multi-unit invocation succeed.

## Options

1. Schedule each step separately (RFC 144). This can end processes between
   commands. It adds storage and scheduling work and still shares files.
2. Keep preparation, the command and completion in one environment. The
   tool can use the installed dependencies and generated files. All code
   that can change that workspace can influence the operation.

## Proposal

Use option 2. A team selects the source, target, supported tool and pool.
Supply standard tool images and dependency preparation without a repository
file. Allow an approved custom image and hooks when the defaults do not fit.
Show the effective settings and their source before execution.

A pool of long-lived coordinators pulls work. For each authorised invocation,
a coordinator creates one short-lived Kubernetes Job. Try a helper container
for checkout, signalling, logs and results, and a workload container for all
user code. Share only the disposable checkout through an emptyDir. Keep the
helper's credentials and control files private. Give the workload no rights
to manage the pool. Require Restricted admission and no extra capabilities.
Release the workspace after termination. Only approved outputs leave it.

Keep step logs, timeouts and cleanup. Treat the whole writable workspace as
user controlled. A hook can influence a later command through a file even
after all its processes end. Assess the authority available over the entire
invocation, including network access and workload identity. A change of
authority requires a new authorisation and a fresh environment. Never carry
a live checkout through an approval that grants more access.

### Where settings come from

[ADR 411](../adr/0411-gate-and-approval-rules-live-in-a-profile-or-in-the-repository.md)
decides where gate and approval rules live. We propose the same choice for
execution settings, independently of the choice for rules. A unit can use
defaults or name one source of overrides, a versioned profile or a file on
the protected branch. Keep the selector under unit administration. Never
merge competing sources or fall back on a missing configured source.
Credentials stay in the profile or identity provider. Reading settings for
a decision must not open secrets or run a login.

### Before a preview

Use the server decision point of ADR 353 and the proposed preview approval
of [RFC 143](0143-previews-of-protected-units-from-untrusted-branches.md).
Keep ADR 409's default of no profile access on unprotected refs. Keep the
separate fork restrictions. This example assumes the team opts into gating.

1. Resolve rules and settings from trusted revisions. Compare the proposed
   changes with the protected source before starting user code or granting
   workload access. Include changes to hooks, image references, directories,
   rules, validators and workflows in the review. Exclude these files from
   automatic input paths even if a broad glob matches.
2. For a change only to permitted inputs, require the configured validation
   and credential checks. For other changes show the paths, reason, source
   head and effective context to an eligible reviewer. The author cannot
   approve. A new push invalidates the approval. Verify the actual merge
   result as RFC 143 requires.
3. An approval permits a preview of that revision under the trusted settings.
   A proposed change of pool, image or policy has no effect on its own
   preview. A changed script invoked by a trusted hook is still branch code.
   Show which settings will take effect only after merge.
4. Apply ADR 413 separately. Only flagged read entries qualify for automatic
   untrusted previews. Unflagged entries require approval. Never supply a
   write-only entry to a plan. Preview approval grants no apply permission.
5. Record the rule and settings revisions, resolved image digest, pool,
   identity reference, source and reason without secret values. Recheck
   before dispatch. If effective settings or authority change, stop and
   reassess. We propose fresh approval for a material change to an approved
   context even when the source head is unchanged.

For example, changing a validated replica count can preview automatically.
Changing that count and the preparation script waits for review. Changing
the approval rule in the same commit cannot exempt either file.

## ADR check and open questions

- ADRs 100, 130, 133 and 136 use a phase claim. Can one invocation map to
  one claim while retaining durable starts, cancellation and takeover rules?
  A lost response must never authorise a second changing command.
- ADRs 134 and 414 require tool-only credential delivery, launcher control
  and process cleanup. Prove these with separate containers or return for a
  decision. A Job can report success after a helper failure (RFC 144).
- ADRs 304 and 401 require fan-out for Terragrunt run-all. Native execution
  would change them. Should managed fan-out remain an explicit option?
- Should settings and rules share a selector? How can a team test proposed
  settings before merge in a separately authorised sandbox? Which profile
  edits require independent review outside the forge?

## Next experiment

Run real Pulumi, OpenTofu and Terragrunt projects with the server and runner.
Measure time to first log and completion. Verify dependency continuity,
helper failure, cancellation, duplicate pods, node loss and cleanup. Check
that a changed hook waits, a changed rule cannot authorise itself and a
profile edit while queued cannot silently expand access. Keep the four
step-based OpenSpec drafts on hold. Draft replacement contracts after review.

## Checklist

- [x] Each namespace records decisions and starts under its own fence.
  No write waits for a peer installation (ADR 248 decisions 3, 6 and 9).

## Outcome

Pending discussion.
