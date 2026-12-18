---
version: 1
---

Issue: #4541, #4563.

## Problem

A namespace administrator expects each refusal of a provider publish to leave an audit entry, and expects the server to check the publish grant at every layer. Two gaps remain on main:

1. The registry service does not check the registry publish action for a provider publish. Only the HTTP adapter checks it.
2. The provider publish route answers 400 for a body that is not valid and writes no audit entry.

## Evidence

- `rg -n "authorizer.Authorize" internal/registry/service/publish.go` returns no line on main. The plugin publish has the check in `authorizePluginPublish` (`internal/registry/service/publish_plugin.go`).
- `internal/api/registry/handlers.go` (`publish`) returns after `readBody` fails and calls no refusal recorder. The plugin route records `malformedPublishReason` in the same place (`internal/api/registry/plugin.go`).

## Fix boundary

- The service authorizes the registry publish action on the namespace before it reads or removes a staged file. A denial or an authorizer failure writes one entry in the installation scope with a fixed reason and no request text.
- The provider publish route writes one denied entry with the fixed reason `provider publish with a body that is not valid` before it answers 400.

Out of scope: the plugin publish route (done on main), signing key storage (issue #5011).

## Check

Run `TestPublish_AuthorizesAtService`, `TestPublish_AuthorizerFailureRefuses`, `TestPublish_DeniedWritesAuditEntry` and `TestProviderPublish_MalformedBodyWritesEntry`. Each guard has a mutation check: with the guard removed, the test fails.

## ADR check

No ADR is touched. The change follows the defense-in-depth rule of `CLAUDE.md` (ADR 250): the service check stays although the route checks the same action.

## Open questions

none

The questions that were considered: which scope holds the denied entry (the installation scope, as for the plugin publish, so that a caller without the action writes nothing into the log of the namespace); whether the denial limiter applies (yes, a caller can repeat the refusal).
