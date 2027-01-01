---
rfc: 119
title: Gates that read a fact which an operation does not fill
status: discussing
created: 2026-11-03
---

# RFC 119. Gates that read a fact which an operation does not fill

Status: discussing. The runtime behavior of gates that read unavailable
facts remains open. ADR 342 covers three more writes. ADR 456 decision 3
requires the flag check at save time described in option C.

## Problem

Issue #2260 found that the state facts of `state.write` were never filled. A
gate such as `context.state.removed.contains("aws_s3_bucket.data")` never
matched, and nothing showed that.

The first change filled `state.resources` and `state.removed` only for the
restore of a state version (operation kind `rollback` on the TFE-compatible
API). At that time, the OpenTofu HTTP backend did not read the body of an
unlocked write before the gate, and Pulumi stack imports and restores had
no `state.write` gate. ADR 342 covers these three writes.

### How this change reads ADR 224 decision 16

ADR 224 decision 16 says that the `state` group has facts "only for a
tool-neutral operation, where the server holds both the current and the new
state", and that for a CLI write `state.available` is `false`. The product
manager reads "tool-neutral operation" as an operation that the server
performs while it holds both states, in contrast to a write that a tool CLI
sends. The restore of a state version is such an operation: the server reads
the current state and the old state, and no OpenTofu CLI write is involved.
The restore of a deleted unit has no current state, so it has nothing to
remove. This is a reading of the ADR and not a change of it. The owner
confirms this reading or corrects it. If the owner means another path, the
fill moves there.

When an operation has no new state, `state.available` is `false`,
`state.resources` is `0` and `state.removed` is the empty list. A lock, a
force-unlock or a delete has no new state.

Before the check in ADR 456, a gate could read
`context.state.removed.contains("x")` without testing availability. Today
the save requires `context.state.available` on the branch that evaluates
the read, for example
`context.state.available && context.state.removed.contains("x")`.

## What `main` does now

- The server fills the state facts for a TFE-compatible state version restore,
  an unlocked write on the OpenTofu HTTP backend, a Pulumi stack import and
  a Pulumi checkpoint restore. It records the facts in the decision record.
- The server gives `state.available` `false` for each other operation,
  including an unlocked write through the TFE-compatible API.
- If the client encrypted either OpenTofu state, the restore or the unlocked
  HTTP write goes on with `state.available` set to `false`. The decision
  record warns with the reason "state is client-encrypted". The server does not
  add the reason to the fact document, because a new fact field is a new
  schema version (ADR 226). The server reads a state as encrypted only when it
  is exactly the OpenTofu envelope; any other document with the member
  `encrypted_data` is refused as not valid.
- For OpenTofu, `state.resources` counts resource instances and `state.removed`
  lists their removed addresses, for example `web[1]`. For Pulumi, the count
  is the number of resources and the list holds the removed URNs.
- The guide `docs/guides/state-write-gates.md` lists, for each operation, which
  facts the server fills.
- A gate evaluates a fact that is not available as the zero value, as ADR 226
  says. This RFC does not change that.

## Options

### A. Do nothing more

The guide shows the matrix. A gate author reads it.

- Cost: none.
- Gives: no change to the evaluation. The silent fallback stays for a person
  who does not read the guide.

### B. Runtime: a gate that reads an unavailable fact is a gate in error

At evaluation, the server finds the groups that the condition reads (the gate
already stores these in `Reads`). If a group has the flag `available` and the
flag is `false` for the unit, the gate is in error for that unit. The gate
then follows its `onError` setting: `fail` refuses the write with
`gate.rule-failed`, and `skip` skips the gate. The decision record names the
group.

- Cost: a change of the meaning of ADR 224 and ADR 226. A gate that reads a
  group with the flag, and that today evaluates as the zero value, would fail
  after the change. This includes the groups `plan`, `cost`, `budget`, `drift`,
  `resourcePolicy`, `quota`, `dependents` and `paths`, not only `state`.
- Gives: no gate passes by accident on a fact that the server did not read.
  The decision answers "why did this fail" with the group and the reason.
- Risk: a gate that checks the flag first (`available && removed > 0`) must
  not fail. The server must tell a read of the flag from a read of another
  field, so the `Reads` data needs a per-field form.

### C. Config time: the save of a gate refuses an unfilled fact

At the save of a gate at `state.write`, the server refuses a condition that
reads `state.resources` or `state.removed` with `gate.invalid`, and names the
fact, unless the condition also reads `state.available`.

- Cost: the check is partial. A gate is saved for a scope, and the point
  `state.write` covers several operations. The save cannot know the operation
  of a later write, so the check can only require the flag read. It cannot
  refuse a gate for a lock.
- Gives: a gate author sees at once that the fact is not always filled. No
  change at evaluation time.

### D. B and C together

C teaches the author at the save. B protects the gate that was saved before,
and the gate that reads the flag wrongly.

## Proposal

Option D, in two steps. First C, because it changes no evaluation and no
stored gate. Then B, as a new ADR that changes ADR 226 decision 4, after the
owner accepts the change of meaning for the other groups with the flag.

## Open questions

1. Is a gate in error (B) the right result for a fact that is not available,
   or must the gate evaluate as `false`?
2. Does B hold for every group with the flag, or for `state` only?
3. Do existing gates change at upgrade? If B refuses a stored gate that
   passed before, the project needs an upgrade check (ADR 38).
4. Must the matrix of operations and facts be data that the API shows
   (a capabilities document), so that the console shows it when the author
   writes a gate?

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). The change adds no write path and no cross-namespace read.

## Outcome

Empty until the RFC is accepted (link the ADR) or dropped (say why).
