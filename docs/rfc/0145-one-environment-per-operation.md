---
rfc: 145
title: One disposable environment per operation
status: accepted
adr: 416
created: 2026-12-15
---

# RFC 145. One disposable environment per operation

Status: accepted on 2026-12-15. ADRs 416 to 418 record the decisions.
[RFC 144](0144-one-kubernetes-job-per-step.md) records the alternative.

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

The server evaluates trusted policy before user code or credential delivery.
Keep the fork rules, the default of no profile access on unprotected refs
(ADR 409), and the credential flags of ADR 413. RFC 143 describes an optional
sensitive-path gate. Treat execution files, validators and hooks as sensitive
when that gate applies. Validate even permitted inputs. Check the actual merge
result. A branch cannot change its own rules, selectors or mode.

A team can choose how to preview a proposed change to execution settings.

| Mode | A branch proposes a different image |
| --- | --- |
| Trusted (default) | Show the difference and use the protected image. |
| Approval | Show both choices. Run the proposed image only with explicit approval for that choice and context. |
| Automatic | Use the proposed image without a prompt for that choice. |

For a sole operator with no other approval requirement, automatic mode runs
straight away. A team can instead exempt a trusted actor from its own extra
prompt. A wider policy still holds. An approval to use the protected image
never counts for the proposed image. A change to a profile on a branch
cannot replace the selected profile. Test proposed profile revisions only
through an authorised profile workflow.

Keep separate the questions “may this code preview?” and “which settings
may that preview use?”. A sensitive change may still need a reviewer in
any mode. Show both reasons together. An approval never authorises apply.
Recheck at dispatch under ADR 418. A new commit or a new identity voids a
previous approval. A description edit alone does not.

## Evidence and limits

A local kind 0.33 cluster with Restricted admission ran one Job per invocation.
Two ordinary containers ran as 2000 and 3000 with all capabilities dropped,
privilege escalation off, RuntimeDefault and no service account token.
The helper had a private mount. Both mounted a disposable checkout. A test
supervisor exchanged start, result and acknowledgement over loopback. This
modelled lifecycle only. It did not authenticate the result. A local script
created Jobs in place of the production coordinator.

| Trial | Observed |
| --- | --- |
| OpenTofu 1.13.11 | Local init, saved plan, apply and output read succeeded. |
| Pulumi 3.279.0 YAML | Numeric UID and HOME alone failed user lookup. Setting USER as well allowed local stack init, up and output read. |
| Terragrunt 1.2.4 | One native run --all applied two independent units. Both outputs read ready. A check at the unit root failed because state was in each .terragrunt-cache. |
| Workload error | Helper exited 0 after receiving status 43. Workload exited 43 and Job failed. |
| Helper lost | Helper exited 42. Supervisor detected EOF, stopped the sleeping command and exited 47. Job failed. |
| Cancellation | Foreground deletion of a running sleep returned in 1 s with no Pod left in the API. No node partition or provider write was involved. |

Fixtures used local state, no cloud credentials or remote infrastructure.
The helper was a peer, not a native sidecar. Production needs workload PID 1
cleanup, bounded peer loss handling, and independent result evidence.
JobEnded only exposes ended and failedEarly. A helper exit of zero alone
cannot establish operation success.

### Preview decision

A temporary Go model used profile.ParseDocument and Entries for a literal,
unitsettings.Resolve for defaults and runner.ServiceAccountFor for limits.
The proposed settings, protected source, eligibility and approval records
were fixtures. The model keyed approval on the source, trusted rule, mode,
settings, profile revision, pool, identity, image and directory.

All 17 rows matched expectations. Three created real OpenTofu plans with a
marker input. Permitted inputs and approved protected mode yielded standard.
Explicit candidate approval yielded proposed. Four waited (unflagged,
changed rule, no approval, author). Five went stale (mode change, source
change, profile revision, image, identity). Five refused (opt-out, candidate
rule, missing source, coordinator account, disallowed pool). A mode change
also changed the settings marker. This did not exercise a forge, the profile
store, credential delivery, a real image change or an atomic dispatch check.

Existing job, runner and client checks and SQLite takeover/cancellation
conformance passed. The two launcher process tests failed on macOS because
peer credentials were unavailable. Both passed in Linux ARM64 Docker.

The spike preceded the automatic mode decision. It did not test that mode,
trusted-user exceptions or emergency access. The temporary code is gone.

## Implementation order

Start with [settings](../../openspec/changes/operation-settings/proposal.md)
and [preview decisions](../../openspec/changes/operation-preview/proposal.md).
Develop the [Job](../../openspec/changes/operation-job/proposal.md) and
[lifecycle](../../openspec/changes/operation-lifecycle/proposal.md) together
before enabling dispatch. Verify [native Terragrunt](../../openspec/changes/operation-terragrunt/proposal.md)
against the real backend. Keep [sandbox previews](../../openspec/changes/operation-sandbox/proposal.md)
as a separate extension. ADR 413 decision 7 needs a new decision before a
review unit can use sandbox reads without automatic apply.

## Checklist

- [x] Each namespace records decisions and starts under its own fence.
  No write waits for a peer installation (ADR 248 decisions 3, 6 and 9).

## Outcome

The owner selected one environment per invocation, separate settings and
rule sources, and three preview modes. See [ADR 416](../adr/0416-one-environment-per-operation.md),
[ADR 417](../adr/0417-sources-of-execution-settings.md) and
[ADR 418](../adr/0418-preview-execution-settings.md). These decisions do
not accept the rest of RFC 143 or introduce a general emergency bypass.
