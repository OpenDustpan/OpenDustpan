## Why

**Persona: maintainer.** A maintainer reads an RFC to learn which questions are still open and what the owner decided.

The project owner answered open questions of three RFCs on 19 December 2026. The RFC files did not record the answers, so they showed questions as open that the owner had closed.

## What Changes

- RFC 53 (the Terraform CLI): status dropped. The project does not support or name Terraform. The `terraform { ... }` configuration block that OpenTofu requires stays verbatim in examples and tests.
- RFC 142 (the hours approval): the owner accepted the three recommendations: an approval object of its own, a deny with `approval-unavailable` on an unknown state, and a separate use entry. A security review runs before the ADR.
- RFC 145 (one environment per operation): question 1 answered (ADR 429). Questions 2 and 3 stay open, and research runs on them.
- `docs/rfc/README.md` shows the new statuses.
- No code and no behavior change.

## ADR check

- No ADR changes in this change. The decision of question 1 of RFC 145 is ADR 429, in its own pull request.

## Open questions

Open questions: none. Questions 2 and 3 of RFC 145 stay open in the RFC itself. This change only records answers that the owner gave, and it does not decide them.
