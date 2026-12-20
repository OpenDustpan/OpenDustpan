---
version: 1
---

Issue: #3668.

## Why

**Persona: platform operator.** The operator runs the server for many teams and sizes its memory. A console user opens the resource list of a stack or a workspace with a large state, then closes the page. The masked reads and the state diffs have a work budget, but two steps of a read are outside it and do not look at the request:

- the JSON decode of a state;
- `ListStateResources` of the Pulumi CLI and of OpenTofu, which decodes the current and the previous version and walks each resource of both.

A canceled request does not stop this work. The operator also cannot find what one list costs at the size cap, so cannot size the server for it.

Evidence on main (3ce8086):

- `decodeDeployment` (`pkg/stack/state.go`) and `decodeState` (`pkg/workspace/tofu_state.go`) decode from `bytes.NewReader` with no context: `rg -n 'func decodeDeployment|func decodeState' pkg/stack pkg/workspace` shows both signatures without `context.Context`.
- `stack.ListStateResources` and `workspace.ListStateResources` take no context. `rg -n 'ListStateResources\(' internal/api` shows the callers `internal/api/pulumi/state.go` (two) and `pkg/workspace/service.go`, which hold the request context and do not pass it.
- `ListStateResources` uses the size cap of a version (32 MiB by default), not the 5 MB limit of a masked read: `pkg/workspace/service.go` reads the state with `io.LimitReader(r, s.maxState+1)`.

## What Changes

- A new package `internal/ctxread` gives a reader that checks a context before each read and passes on at most 64 KiB in one read. Both tools decode a state through it, so the decode checks the request once for each 64 KiB.
- `decodeDeployment`, `decodeState` and `decodeBoundedState` take a context. The bounded decode checks the context again after the decode and before the depth walk. Every caller passes its context: the masked reads, the diffs, the merge of a claim and the rollback change.
- `stack.ListStateResources` and `workspace.ListStateResources` take a context and a `StateListQuery` (cursor, page size, filter), so the function keeps at most five arguments. The list checks the context before each resource of the previous state and of the current state. A canceled decode of the previous state stops the list: it is not a previous state that does not decode.
- A decode that stops because the context ended keeps that cause. The masked read of each tool answers the deadline refusal, not "the state cannot be read". The rollback change does not call the state invalid, and the merge of a claim does not call the upload a bad state. `ctxread.Ended` tells the end of a context from a decode error.
- `docs/guides/state-versions.md` gives the measured cost of one resource list at the size cap, and says that the server stops the work when the client closes the request.

Fix boundary: the context checks and the documented cost. No memory bound is added for one request: the size cap of a version bounds the cost, and the guide gives the measured numbers. The answer to a canceled request does not change: the handler writes the error as it does for any other canceled read.

Upgrade path: none. No stored data changes. The SDK functions `stack.ListStateResources` and `workspace.ListStateResources` change their signature; no tag shipped them.

## ADR check

- ADR 41, decision 2: "A read masks secret values. A state read answers the structure and the values of a state. It replaces each secret value with a marker." The change keeps the masking and the answers; it adds checks of the request only. Decision 2 is not owner-tagged. "Changed by" in `docs/adr/INDEX.md`: ADR 60, 103, 146, 151, 238, 240 and 352 change or extend decisions 5, 9, 10, 12 and 13, not decision 2. Current rule: this ADR, with ADR 60, 103, 146, 151, 238, 240, 352.
- ADR 73, decisions 1 and 2: "Until 1.0, a change can break what is ours. These can change in a way that breaks a caller, with no deprecation period: [...] the Go SDK in `pkg/`" and "The tool-compatible APIs cannot break." The SDK signature of both `ListStateResources` changes; the answers of the Pulumi Cloud-compatible and TFE-compatible routes do not. Not owner-tagged in the text of the decisions. "Changed by": ADR 322 changes decision 6 and extends decision 4, not decisions 1 and 2. Current rule: this ADR, with ADR 322.
- ADR 364, decision 1 (owner, 2026-11-10): "Visibility first, then golangci-lint." The owner said: "It's called golangci-lint and private structs/fields". The reader of `internal/ctxread` has unexported fields and the constructor `NewReader`. `StateListQuery` is a plain value of three request inputs with no invariant of its own: `ListStateResources` checks the cursor, the page size and the filter as before. The change adds no custom check and no tool, so it does not conflict with this owner decision. "Changed by" in `docs/adr/INDEX.md`: none. Current rule: this ADR.

## Open questions

none

Questions considered:

- A memory bound for each request, or a documented cost? The issue allows either. The decode of a generic JSON document has no streaming bound without a rewrite of both readers, so the change documents the measured cost and stops the work on cancel.
- Does a check for each resource cost too much? `ctx.Err` is one call for each resource; the measured list near the cap made 580472 checks in about 3 seconds in total.
- Is the cancel test a wall-clock test? No. The tests count the calls of `Err` on a test context: each call is one chunk read or one resource walked.
