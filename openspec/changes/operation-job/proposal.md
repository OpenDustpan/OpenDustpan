# Run the operation in a disposable Job

Related to #4843 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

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

Construct the pod from a private validated template. Keep the session in the helper. Give the workload a PID 1 supervisor, its own temporary home and a shared emptyDir checkout. Keep the memory-backed secrets volume of ADR 136 decision 2, separate from the checkout. Pin images and verify the admitted identity, mounts and security settings before handoff. Reuse runner.ServiceAccountFor. No user command runs in the helper.

## Impact

Use operation-settings and the separate dustpan-runner adapter. Keep dispatch
off until operation-preview and operation-lifecycle pass. Show the outcome and
reason in the API and console. Link the decision record for a refusal. Keep
secret values out of the result.

## ADR check

- ADR 416 (owner), the current rule is "this ADR". Decision 1: "Keep the durable operation and one Job per claim of ADRs 100 and 136." Decision 2: "Keep privileged checks outside user code." Decision 3: "A coordinator starts a short-lived Job with a helper and a workload in separate containers." and "Delivered credentials live only on an `emptyDir` with `medium: Memory` and a size limit." Changed by: none.
- ADR 136 decision 1 (owner): "One Job for each claim". Decision 2: "an `emptyDir` with `medium: Memory` and a size limit for the secrets directory". Changed by: ADR 139, ADR 305, ADR 416 changes decisions 2 and 5. Current rule: this ADR, with ADR 139, 305, 416.
- ADR 134 decision 7 (owner): "Credentials go to the tool step only". Decision 10: exit code 67, "the secrets directory is not in memory". Changed by: ADR 199, 330, 414, ADR 416 changes decision 11. Current rule: this ADR, with ADR 199, 330, 414, 416. ADR 416 does not change decisions 7 and 10.
- ADR 414 decision 2: the launcher is process 1 of its PID namespace. Changed by: ADR 416 changes decision 2. Current rule: this ADR, with ADR 416.
- ADR 418 decision 7 (owner, 15 December 2026): "The default service account of the pool is never a fallback for such a preview." Changed by: none.

## Open questions

1. The private signaling and handoff protocol between the helper and the
   workload, and how credential delivery of ADR 134 decision 7 crosses the
   container boundary. Decides: the owner, after the lead proposes it.
2. The independent evidence of termination. Decides: the owner, after the
   lead proposes it.
3. The size limit of a file that the helper reads from the shared volume.
   Decides: the owner, after the lead proposes a value.
4. The adversarial second pass by a model of another provider
   (`openspec/project.md`, proposal rule 6) has not run. Decides: the lead
   runs it and records each answer here.
