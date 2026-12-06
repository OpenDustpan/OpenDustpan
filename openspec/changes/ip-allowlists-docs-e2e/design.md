## Context

This part adds no production code. It makes the docs page true and drives the real CLIs through the final path.

## Decisions

1. **Every docs command runs in a test** (the docs test of `e2e/ip_allowlists_docs_test.go`).
2. **The e2e step uses the view** and the setting alone as the switch.

## Contract

| Item | Value |
| --- | --- |
| Page | docs/guides/ip-allowlists.md. |
| E2E | `TestIPAllowlists` in `e2e/ipallow_test.go`, new cases. |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| e2e | A denied address gets 403 with the real CLIs. | `TestIPAllowlists` denied cases. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| docs test | A command on the page fails. | Fix the page. | The test fails until fixed. |
