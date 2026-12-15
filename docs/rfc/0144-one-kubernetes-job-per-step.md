---
rfc: 144
title: One Kubernetes Job per runner step
status: discussing
created: 2026-12-15
---

# RFC 144. One Kubernetes Job per runner step

Status: discussing. Related issues are #4843 and #4867. This proposal needs
an owner decision before implementation. It leaves the accepted rules in force.

The next experiment follows [RFC 145](0145-one-environment-per-operation.md).
This alternative and its four OpenSpec drafts remain on hold.

## Problem

A runner operator wants the processes of a step to end before the next step
gets credentials. The cluster enforces the Restricted Pod Security Standard.
ADR 136 gives one Kubernetes Job to a phase claim. The launcher and the tool
share a container. A separate step user in that container needs SETUID and
SETGID. Restricted permits only NET_BIND_SERVICE after the container drops
all capabilities.

A new pod per step can separate successive steps. It cannot, on its own,
separate a tool from a launcher that runs as the same user inside that pod.
Do not count this proposal as proof of that stronger property in #4843.

## Options

1. **Keep one Job per claim.** Keep the checkout on an emptyDir and pay for
   one pod start. The launcher must still manage processes between steps.
2. **Use two containers in that Job.** Kubernetes can assign distinct users.
   With two ordinary containers, each peer survived the other's exit for at
   least five seconds in our test. With the executor as a native sidecar,
   it ended two seconds after the launcher in one trial. With the launcher
   as a native sidecar, its failure could disappear from the Job result.
3. **Use one Job per step.** Pay for scheduling and volume attachment at each
   step. Keep the claim outside the pods. Give a pod authority for one step
   and wait for its termination before the next grant.

### Evidence from kind

On kind v0.33.0 and Kubernetes v1.37.0, PID 1 as 2000:2000 had
`NoNewPrivs: 1` and `CapEff: 0000000000000000` after a request to drop all
capabilities and add SETUID and SETGID. That experiment ran outside the
Restricted namespace. It describes one runtime.

In a separate Restricted namespace, BusyBox 1.37 ran two one-second commands.
The first wrote an owner-only file and the second read it as UID 3000.
Both designs dropped all capabilities. The sidecar ran as UID 2000.

| Observation | Two sequential Jobs | One Job with launcher sidecar |
| --- | --- | --- |
| Storage | One 64 MiB ReadWriteOnce claim | One emptyDir |
| First creation to final Complete, trial 1 | 36 s | 16 s |
| Trial 2, volume already provisioned | 32 s | 23 s |
| Foreground deletion of a running Job | 4.1 s | 5.7 s |
| Executor exit 43 | Failed | Failed |

The two designs ran concurrently on one node. Each elapsed time includes
controller delays. These samples give no production latency bound. In a
separate test, the launcher exited 42. The executor continued, observed one
launcher restart and exited zero. Kubernetes marked the Job Complete despite
`backoffLimit: 0` and pod `restartPolicy: Never`. The native sidecar had
its own restart policy. The tests used shell processes and synthetic data.
They did not run either tool CLI or the OpenDustpan protocol.

See the Kubernetes documentation for [Jobs](https://kubernetes.io/docs/concepts/workloads/controllers/job/),
[sidecars](https://kubernetes.io/docs/concepts/workloads/pods/sidecar-containers/)
and [Restricted](https://kubernetes.io/docs/concepts/security/pod-security-standards/#restricted).

## Proposal

Evaluate option 3 for runner phases on Kubernetes. Keep one OpenDustpan job,
one operation per phase and one active claim. Leave sweeps, the job proxy,
write-back, process, gVisor and Firecracker paths unchanged. Do not select
this mode implicitly when a capability check fails.

### Who can start a step

1. The server owns the ordered step records under the namespace fence. The
   coordinator reconciles the current claim. It holds no tool credential.
   A claim needs renewal across gaps between pods. That requires an explicit
   change to the session lifetime in ADR 133.
2. Store the intent before creating the Job. Derive a stable name from the
   operation, claim generation and step index. Use an opaque digest. Keep
   credentials out of object names, labels and events. After a lost create
   response, read the object and verify its recorded identity and template.
   A name match alone cannot authorize adoption.
3. Set completions and parallelism to one, backoff limit to zero and restart
   policy to Never. Retain the pod restrictions and service account allowlist
   of ADR 136. Check the actual pod after admission, including its Job owner
   UID, image, mounts, service account and security context.
4. Bind the first verified pod UID and launcher key to the step in a single
   fenced write. Require the projected token audience and TokenReview. Issue
   a single-use handoff for that binding. Refuse a second pod, a stale claim
   or another key. Kubernetes can start a program twice even for one Job.
   Record the start before permission to run a changing command. If the
   response is lost, never authorize a second execution.
5. The static launcher runs as PID 1 and starts one command. Restrict its
   session to that step's log, credentials and result. Exclude claim renewal,
   phase completion and other steps. Mint tool credentials only at the
   launcher request. Keep them on a private memory volume. A hook gets
   none. Treat the entire pod as controlled by the step until a stronger
   boundary is proved. A same-user launcher cannot attest to tool behavior
   independently. If the owner requires that guarantee, block rollout.
6. Accept a result only for the bound step and claim. Require the closed
   masked log, the recorded result, matching exit status and confirmed pod
   termination. A Job condition alone cannot finish a step. Fail closed on
   disagreement or missing evidence. Revoke the grant before advancing.
   The server records finish once after the last step. Reconcile a lost
   finish response from durable state.

### Storage, cancellation and recovery

Allocate a size-limited PVC for the claim. Use a fresh checkout on takeover.
Mount only the checkout across steps. Give each pod a fresh home, temporary
directory and memory volume. Use a fixed non-root UID across the claim.
Treat the checkout as untrusted across steps, including links, executable
files and tool-generated state. File permissions cannot stop a tool from
copying data it already holds. Never reuse this volume across trust levels.
Transfer approved artifacts between phases through the existing artifact
path. Do not carry a plan volume through approval into apply.

ReadWriteOnce allows multiple pods on one node. Prefer ReadWriteOncePod
where supported. Neither access mode replaces the start fence. Limit storage
classes to those with verified deletion and access controls. Record the PVC
UID. Remove the claim after the last consumer exits, including on failure.
Retry cleanup by UID after coordinator restart. Report a retained volume to
the operator. Job TTL alone cannot remove a shared claim safely.

On cancel, timeout or lost claim, stop grants, revoke access and record the
reason. Preserve the launcher interrupt and grace period. Bound the Job
deadline separately. Delete by UID with foreground propagation and verify
termination. A force deletion or a node partition can leave execution
uncertain. Block progression and report that uncertainty. Never infer that
provider writes stopped from an absent API object. Apply ADR 100 decision 9
on takeover. Any prior start of a changing step fails the phase, even if it
reported success. Otherwise start again at the first step after cleanup.

Show the effective mode, step index, Job and pod UIDs, queue time, exit
reason and cleanup state through the job API. Audit grants, denials, cancel,
takeover and cleanup. Exclude tokens and log content. Before enabling a
pool, verify namespace permissions, quota, storage and image availability.
Refuse an unsupported configuration with a reason visible to the operator.

## Open questions

- Will the owner change ADR 136 decision 1 and the launcher and session
  contracts in ADRs 133, 134 and 414? Is isolation between steps sufficient?
- How can a coordinator renew a claim between pods without gaining access to
  the tool session? Which side can vouch for a result if the pod is untrusted?
- Which storage classes, cleanup bounds and node-loss evidence are acceptable?
  What startup cost is acceptable for short phases?

## OpenSpec sequence

Keep all four drafts blocked until the owner decides and the contracts pass
review. The first change defines the shared identity. Its rollout depends
on the other three. This ordering avoids a circular implementation gate.

1. [Step Jobs](../../openspec/changes/kubernetes-step-jobs/proposal.md)
   defines the intent, pod binding and scheduling order. Keep dispatch off.
2. [Workspace](../../openspec/changes/kubernetes-step-workspace/proposal.md)
   and [session](../../openspec/changes/kubernetes-step-session/proposal.md)
   can proceed independently once the identity contract lands.
3. [Recovery](../../openspec/changes/kubernetes-step-recovery/proposal.md)
   joins both paths. Validate the server and the separate dustpan-runner
   adapter together with real Pulumi and OpenTofu commands. Exercise
   duplicate pods, failover and cancellation before enabling dispatch.

## Checklist

- [x] Each namespace writes under its own fence. Reconciliation reads local
  durable state. An installation never waits for a replicated write from a
  peer (ADR 248 decisions 3, 6 and 9).

## Outcome
