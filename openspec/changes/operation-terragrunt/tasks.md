## 0. Review

- [ ] 0.1 Get the answers to the open questions of the proposal and pin the contract in `design.md`. Check: the section "Open questions" of `proposal.md` reads "none" with its evidence, and `make openspec-validate` passes.

## 1. Failing tests and implementation

- [ ] 1.1 SECURITY. One invocation maps to `TestNativeTree`. Show failure on main. When the team runs Terragrunt on a runner for one unit with one authorized context, implement and verify that the system will run Terragrunt once and record the history of the workspace without a discovery job or automatic change order. Remove each enforcing guard and show the test fails. Check the audit record of "Multi-workspace operation refused" in `TestNativeTreeDeniedAudit`.
- [ ] 1.2 SECURITY. Multi-workspace operation refused maps to `TestNativeSingleWorkspace`. Show failure on main. Send a start with two workspaces straight to the jobs API. Remove the check and show the test fails. Check the audit record in `TestNativeSingleWorkspaceDeniedAudit`.
- [ ] 1.3 SECURITY. Limited workspace scope maps to `TestNativeAccess`. Show failure on main. When a request targets a workspace outside the allowed set, implement and verify that the system will refuse that request without extending the grant. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestNativeAccessDeniedAudit`.
- [ ] 1.4 SECURITY. Branch retargets a unit maps to `TestNativeRetarget`. Show failure on main. Change the `cloud` block to a workspace that the starter can write and send its requests straight to the backend with the job token. Remove the token limit and show the test fails. Check the audit record in `TestNativeRetargetDeniedAudit`.
- [ ] 1.5 SECURITY. Gates did not pass maps to `TestNativeGates`. Show failure on main. Send a state write and a lock for a workspace with an open approval, a freeze and a two-person approval default straight to the backend. Remove the backend check and show the test fails. Check the audit record in `TestNativeGatesDeniedAudit`.
- [ ] 1.6 SECURITY. Partial failure maps to `TestNativePartial`. Show failure on main. When a unit fails after another commits state, implement and verify that the system will report the tool failure, retain committed state and prevent automatic replay. Remove each enforcing guard and show the test fails. Check the audit record of the refused replay in `TestNativePartialDeniedAudit`.
- [ ] 1.7 "Unit that depends on the failed unit" and "Unit without that dependency" map to `TestNativePartialDependents`. The test can pass on main, because it pins the behavior of the tool. Let one unit fail. Check that a direct and an indirect dependent do not apply and that an independent unit applies. The report can name the failed unit for each unit that did not apply. Run it with the real Terragrunt outside a runner, because a runner refuses an operation on more than one workspace.

## 2. Integration

- [ ] 2.1 Verify the change with real Terragrunt, OpenTofu and PostgreSQL over TLS. Check: the e2e step `TestE2ETerragruntRunner` in `e2e/` passes against the real binary.
- [ ] 2.2 Add the section "Terragrunt on a runner" to `docs/guides/terragrunt.md` with each refusal and the one command that helps. Have an operator follow it and record the feedback in the pull request. Check: `make docs-lint` and `make docs-commands-check` pass.
- [ ] 2.3 Check: `make check` passes with zero findings.
