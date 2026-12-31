---
rfc: 155
title: Which serial to store under a whole-workspace claim
status: accepted
created: 2026-12-30
adr: 478
---

# RFC 155. Which serial to store under a whole-workspace claim

Status: accepted in [ADR 478](../adr/0478-the-serial-under-a-whole-workspace-claim.md).

## Problem

ADR 368 assigns the next server serial to a merged document. A job that
holds the whole workspace can send serial 43 after 40. An encrypted state
cannot be rewritten safely. Recording 41 and returning 43 gives the client
and the server different answers.

## Options

1. Require exactly 41. This refuses a valid later snapshot after the job
   has changed resources. It needs a way to refuse such jobs before dispatch.
2. Keep the client's bytes and serial under an exclusive claim. The writer
   has authority over the entire document. The server can check the visible
   lineage and serial, but cannot inspect encrypted changes.

## Outcome

The owner selected option 2. A claim that can share the workspace with
another writer still needs a merge and a server serial.
