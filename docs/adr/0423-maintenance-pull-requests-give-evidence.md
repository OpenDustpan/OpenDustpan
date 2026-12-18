# 423. Maintenance pull requests give evidence

Status: accepted · 2026-12-18. Decided by the project owner on 18 December 2026.

Changes:

- Changes ADR 375 decision 1: an AI-authored maintenance pull request may give evidence instead of a change link.

## Context

The PostgreSQL service could not start when the registry refused the pull.
Switching registries kept the image digest. The project rules exempt this
CI fix from a new OpenSpec change, but the check required a link.

## Decision

1. **Keep the link for a new or changed capability (owner, 2026-12-18).**
   A pull request that includes feature work still needs a ready change.
   A supplied link still goes through the check.
2. **Accept evidence for maintenance (owner, 2026-12-18).** A bug fix, a
   flaky test, a test fake or fixture, tooling, CI, lint or a refactor that
   preserves behavior can use one explicit category and give the failure,
   fix and check with evidence. The body format is in CONTRIBUTING.md.

## Consequences

CI checks the category and the presence of the evidence. Reviewers check
that the category fits the whole diff and that the output supports the fix.
The author signals of ADR 421 and the issue check stay the same.
