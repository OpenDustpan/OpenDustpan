# Run Terragrunt natively

Related to #4100 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

## Why

Ana runs Terragrunt in her team. She wants the same command locally, in CI
and on a runner, with the audit history of each workspace.

1. **API.** A runner operation of a Terragrunt unit reaches only the
   workspace of its unit. A request for another workspace fails with 403 and
   the error names the workspace, for example "The job of unit network
   cannot write workspace prod-db. Run GET
   /api/dustpan/v1/namespaces/acme/jobs/{job_id} to see the unit of the job."
2. **CLI.** She checks the pools with
   `opendustpan runner pools list --namespace acme`.
3. **Docs page.** `docs/guides/terragrunt.md` gets a section "Terragrunt on
   a runner" that says that a run over many workspaces on a runner is not
   available, with each refusal and the command that helps.
4. **Console.** The job page and the history of the workspace show the
   operation and the principal of each write.

## What changes

Pass one argument list to Terragrunt. Keep ordering and partial failure handling in the tool. Limit each backend request of a runner operation to the workspace of its unit. Keep the operation reference on writes and add no namespace-wide token. A multi-workspace Terragrunt operation on a runner stays disabled.

## Impact

Verify the change with real Terragrunt, OpenTofu and PostgreSQL over TLS.
Keep the discovery-specific drafts out of the schedule. Show the outcome and
reason in the API and console. Link the decision record for a refusal. Keep
secret values out of the result.

## ADR check

- ADR 416 decision 4 (owner): "Pass the invocation to Terragrunt." and "Never combine grants." Decision 5 (owner, 15 December 2026): "ADR 401 decisions 3 and 6 stay in force, and so do ADR 100 decisions 2 and 20" and "A multi-workspace Terragrunt operation stays disabled." Changed by: ADR 427 extends decision 3, ADR 429 extends decision 4, ADR 439 changes decision 3. Current rule: this ADR, with ADR 427, 429, 439.
- ADR 401 decision 3 (owner, 2026-12-05): "A unit job token has the same shape with a limit to the unit of the job. A call outside the limit fails closed, and the server writes the denial to the audit log." Decision 6 (owner, 2026-12-05): "The shim refuses a run with more than 100 units before the attach." Decision 7 (owner, 2026-12-05): "The operation `changeorder.apply` starts the apply of a unit only after the apply of each unit that it depends on succeeded." Changed by: ADR 416 supersedes decisions 1, 2, 4, 5 and 8, ADR 428 changes decision 3. Current rule: this ADR, with ADR 416, 428.
- ADR 100 decisions 2 and 20: one job, one unit, and a job token limited to the unit of the job. Changed by: ADR 304 changes decisions 2 and 20 for a discovery job; ADR 416 changes ADR 304 decision 6 so that no discovery job starts; ADR 428 changes decision 20: the token may also make the two start-up reads of its own organization. Current rule: this ADR, with ADR 110, 125, 128, 130, 135, 139, 144, 145, 148, 190, 213, 258, 263, 286, 299, 304, 314, 353, 386, 428.
- ADR 304 decision 3 (owner): the goal of milestone 9 stays. ADR 429 replaces the exit test. Changed by: ADR 310, ADR 401, ADR 416, ADR 429. Current rule: this ADR, with ADR 310, 401, 416, 429.
- ADR 310: state operations stay as ADR 310 decides. Changed by: none. Current rule: this ADR.

## Open questions

none

| Question | Answer |
| --- | --- |
| 1. The goal and the exit test of milestone 9 | ADR 429 (owner). |
| 2. The workspace set and the token of a multi-workspace operation | This change does not need the answer. A multi-workspace operation stays disabled (ADR 416 decision 5). RFC 145 keeps the question. |
| 3. The approval and the apply of a multi-workspace invocation | This change does not need the answer, for the same reason. |
