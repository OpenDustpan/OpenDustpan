## 0. Review

- [ ] 0.1 Get the answers to the open questions of the proposal and pin the contract in `design.md`. Check: the section "Open questions" of `proposal.md` reads "none" with its evidence, and `make openspec-validate` passes.

## 1. Failing tests and implementation

- [ ] 1.1 SECURITY. Sandbox only maps to `TestSandboxRead`. Show failure on main. When a proposed image runs in sandbox mode, implement and verify that the system will use only flagged sandbox read entries and never start an apply. Remove each enforcing guard and show the test fails. Check the audit record of "Apply from a sandbox preview" in `TestSandboxReadDeniedAudit`.
- [ ] 1.2 SECURITY. No fallback maps to `TestSandboxMissing`. Show failure on main. When the sandbox profile disappears, implement and verify that the system will refuse the preview without opening the source profile. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestSandboxMissingDeniedAudit`.
- [ ] 1.3 SECURITY. Flag removed before dispatch maps to `TestSandboxFlagRecheck`. Show failure on main. Remove the flag between the decision and the dispatch. Remove the dispatch check and show that the credential delivery refuses alone, then remove the delivery check and show that the dispatch refuses alone. Check the audit record in `TestSandboxFlagRecheckDeniedAudit`.
- [ ] 1.4 SECURITY. Close review maps to `TestSandboxClose`. Show failure on main. When the review closes during execution, implement and verify that the system will cancel active work and reconcile cleanup through the existing review-unit lifecycle. Remove each enforcing guard and show the test fails. Check the audit record of "Preview after close" in `TestSandboxCloseDeniedAudit`.

## 2. Integration

- [ ] 2.1 Follow-up only. Check ephemeral-units and review-units-for-review-requests including their gates. Do not block ordinary previews. Check: the e2e step `TestE2ESandboxPreview` in `e2e/` passes against the real binary over TLS.
- [ ] 2.2 Add the section "Sandbox previews" to `docs/guides/runners.md` with each refusal and the one command that helps. Have an operator follow it and record the feedback in the pull request. Check: `make docs-lint` and `make docs-commands-check` pass.
- [ ] 2.3 Check: `make check` passes with zero findings.
