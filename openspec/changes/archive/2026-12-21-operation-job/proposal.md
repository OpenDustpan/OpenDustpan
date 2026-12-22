# Run the operation in a disposable Job

Related to #4843 and [RFC 145](../../../../docs/rfc/0145-one-environment-per-operation.md).

## Why

Lena is a platform operator. She wants to serve existing projects on a
cluster with Restricted admission and no persistent storage, and to know
that user code cannot reach the session or the coordinator.

1. **API.** A job that did not start shows the reason in
   `GET /api/dustpan/v1/namespaces/acme/jobs/{job_id}`, for example "The pod
   template of pool build sets shareProcessNamespace. Run opendustpan runner
   pools list --namespace acme to see the pools."
2. **CLI.** She checks the pools and their state with
   `opendustpan runner pools list --namespace acme`.
3. **Docs page.** `docs/guides/runners.md` gets a section "The pod of an
   operation" with the helper, the workload, the volumes, each refusal and
   the command that helps.
4. **Console.** The job page shows the same refusal and reason as the API.

## What changes

Construct the pod from a private validated template. Keep the session in the helper. Give the workload a PID 1 supervisor, its own temporary home and a shared emptyDir checkout. Keep the memory-backed secrets volume of ADR 136 decision 2, separate from the checkout. Pin images and verify the admitted identity, mounts and security settings before handoff. Reuse runner.ServiceAccountFor. No user command runs in the helper. Check only the designed parts of the admitted pod by default, and each part of it when the runner pool sets `podCheck` to `strict`.

## Impact

Use operation-settings and the separate dustpan-runner adapter. Keep dispatch
off until operation-preview and operation-lifecycle pass. Show the outcome and
reason in the API and console. Link the decision record for a refusal. Keep
secret values out of the result. The runner pool gets the setting
`podCheck` in the API, the store and the claim of a coordinator.

## ADR check

- ADR 416 (owner), the current rule is "this ADR". Decision 1: "Keep the durable operation and one Job per claim of ADRs 100 and 136." Decision 2: "Keep privileged checks outside user code." Decision 3: "A coordinator starts a short-lived Job with a helper and a workload in separate containers." and "Delivered credentials live only on an `emptyDir` with `medium: Memory` and a size limit." Changed by: none.
- ADR 136 decision 1 (owner): "One Job for each claim". Decision 2: "an `emptyDir` with `medium: Memory` and a size limit for the secrets directory". Changed by: ADR 139, ADR 305, ADR 416 changes decisions 2 and 5. Current rule: this ADR, with ADR 139, 305, 416.
- ADR 134 decision 7 (owner): "Credentials go to the tool step only". Decision 10: exit code 67, "the secrets directory is not in memory". Changed by: ADR 199, 330, 414, ADR 416 changes decision 11. Current rule: this ADR, with ADR 199, 330, 414, 416. ADR 416 does not change decisions 7 and 10.
- ADR 414 decision 2: the launcher is process 1 of its PID namespace. Changed by: ADR 416 changes decision 2. Current rule: this ADR, with ADR 416.
- ADR 427 (owner, 18 and 19 December 2026). Decision 4: "The check of the admitted pod ignores parts that the cluster adds, by default." Changed by: none.
- ADR 418 decision 7 (owner, 15 December 2026): "The default service account of the pool is never a fallback for such a preview." Changed by: none.

## Open questions

Open questions: none. The questions that were considered:

1. The private signaling and handoff protocol between the helper and the
   workload, and how credential delivery of ADR 134 decision 7 crosses the
   container boundary. Answered: ADR 427 decision 1 (owner, 18 December
   2026, issue #4843). A Unix socket on a memory-backed `emptyDir` that only
   the helper can write, a peer check with `SO_PEERCRED` and a key for each
   claim. Credentials reach the workload only through this socket. No
   loopback mTLS, no file handoff.
2. The independent evidence of termination. Answered: ADR 427 decision 2
   (owner, 18 December 2026). The Kubernetes API: every container of the
   pod terminated, or no pod with the recorded UID exists. A report of the
   workload is never evidence alone.
3. The size limit of a file that the helper reads from the shared volume.
   Answered: ADR 427 decision 3 (owner, 18 December 2026). 16 MiB. The
   helper refuses a larger file.
4. Containers and volumes that a mutating admission of the cluster adds (a
   service mesh sidecar, the token volume of a cloud workload identity).
   Answered: ADR 427 decision 4 (owner, 19 December 2026, issue #5441). By
   default the check of the admitted pod verifies only the designed parts
   and ignores the parts that the cluster added. It still refuses a
   designed part that is missing or changed, an added part with the name of
   a designed part, and an added container that mounts a designed volume.
   The pool setting `podCheck` is `designed` by default. The value `strict`
   refuses each part that the design does not name, with an audit entry
   with the outcome denied. The API shows the effective value.
5. The adversarial second pass by a model of another provider
   (`openspec/project.md`, proposal rule 6). A model of another provider is
   not available in the session that built this change. A second pass by a
   separate agent of the same tool, with no access to the author's
   conclusions, ran instead on 19 December 2026. Its findings are fixed in
   `design.md` or listed under "Risks". The cross-provider pass stays a
   follow-up for the lead.

## Risks

The findings of the second pass that this change does not fix are listed
here. Each one names the change or the follow-up that owns it.

Fixed in `design.md` from the second pass: the helper cannot check a volume
that it does not mount (rule 2), the exit code of the workload is never a
disposition (rule 5), the handoff volume is read-only in the workload and
the key is a file of the helper, not a Secret (the handoff socket), the full
list of volumes and mounts (rule 1), a read-only launcher volume and a
helper that runs its own binary (rule 1), the definition of a read of the
pod (the evidence of termination), fields outside the model, ephemeral
containers, groups, `fsGroup` and `supplementalGroups` (rule 1), a check of
the admitted pod again before each delivery (rule 7), a FIFO that blocks the
open and a link inside the root (rule 3), a helper that runs no tool on the
checkout and listens on no TCP port (rule 6), and new scenarios and tasks
for the socket, the evidence of termination and the image digest.

Not fixed by this change:

1. **The key and the peer user do not separate the supervisor from user
   code.** User code runs as the workload user and can read `claim.key`.
   The helper answers only during a step of the role `tool` that it started,
   and the supervisor ends the processes of a step before the next step. A
   process that a `tool` step starts can still ask during that step. This is
   the remaining risk that the launcher already names for a pod with all
   capabilities dropped. Owner: the lead, with ADR 134 decision 7.
2. **A pod that is deleted with no grace counts as ended.** ADR 427
   decision 2 accepts "no pod with that UID" as evidence. On a partitioned
   node, the containers can still run. The fence of the claim stops writes
   of the old claim after a takeover. Owner: operation-lifecycle.
3. **Where the coordinator records the UID of the pod**, and how a Job of
   the claim name that another principal created first is checked
   (`parallelism`, `completions`, `backoffLimit`). Owner:
   operation-lifecycle.
4. **A sidecar that the cluster adds and that does not stop** keeps the
   operation from ending: ADR 427 decision 2 counts each container of the
   pod. The pod check ignores such a container (ADR 427 decision 4), but
   the evidence of termination does not. Owner: operation-lifecycle.
5. **A credential that a `tool` step copies** to the checkout or the home
   volume stays after the step. Deletion at the end of the step cannot stop
   a copy. Owner: the lead, with an expiry of the step credential.
6. **The ambient cloud identity** of the service account reaches every
   step, also a `hook` step. Owner: operation-settings.
7. **Limits of the helper:** a count limit and a total limit of reads, a
   rate limit of refused connections and their audit entries, and a size
   limit of the checkout volume. Owner: operation-lifecycle.
8. **The flag "allowed for untrusted previews"** comes from the list
   `ServiceAccounts.Previews` of the coordinator. A claim from a server that
   does not send `UntrustedPreview` takes the path of a trusted claim. The
   server sets the field in operation-preview. Owner: operation-preview.
9. **A refusal before the job session opens, or after it ends**, has no
   session to carry its audit entry. The release of the claim with its
   reason writes the entry instead, when the coordinator is alive. Owner:
   operation-lifecycle.
