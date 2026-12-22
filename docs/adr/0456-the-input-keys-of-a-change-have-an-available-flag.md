# 456. The input keys of a change have an available flag

Status: proposed until the project owner confirms · 2026-12-22

Changes:

- Changes ADR 226 decision 2: the move of `change.paths` gives a new minor version, because no tag shipped the version 1.0.
- Changes ADR 226 decision 4: the group `change` has the flag `available`, and the changed paths are in the group `paths`.
- Changes ADR 226 decisions 13 and 14: the name `paths.changed` replaces `change.paths`.
- Extends ADR 226 decision 3: the flag rule holds for the input keys and for the changed paths.

## Context

ADR 226 decision 3 is an owner decision. A fact that a producer can fail to
give belongs to a group with an `available` flag, and the save refuses a
condition that reads such a fact and does not read the flag.

ADR 226 decision 4 put `inputKeys`, `secretKeys`, `truncatedKeys` and `paths`
in the group `change`, which has no flag. The two decisions do not agree,
because the server cannot always give these facts:

- The input keys are the key paths of the edits of a job start (ADR 213
  decision 4). A runner job that applies a commit has no edits, so the server
  does not know its input keys.
- The server does not know the changed paths of a change with no commit (ADR
  226 decision 13).

With no flag, the server had two choices, and both are wrong. An empty set says
that no input changes. The condition
`!context.change.inputKeys.contains("cidr")` is then true for a change that
edits `cidr`. A refusal of the evaluation stops each runner job, also when no
gate reads the keys.

## Decision

1. **The group `change` has the flag `available`.** The group holds
   `available`, `inputKeys`, `secretKeys` and `truncatedKeys`. When the server
   does not know the input keys, `change.available` is `false`, the three sets
   are empty, and the evaluation goes on. A runner job that applies a commit
   has `change.available == false`.
2. **The changed paths are in the group `paths`.** The new field
   `paths.changed` replaces `change.paths`. `paths.available` tells whether the
   server knows them, as for `paths.touches` and `paths.only`. One flag then
   answers one question. ADR 226 decision 13 is an owner decision and has the
   name `change.paths` in its text. Only the name changes. The match of the
   globs, `paths.touches` and `paths.only` stay as they are.
3. **The save refuses, it does not only warn.** A condition that reads a field
   names the flag of that field in the same clause. A condition cannot use
   `context` as a whole value, because the save then cannot see which facts it
   reads. The rule for `context` holds for each gate, at `state.write` too, and
   for each access limit. The save does not prove that the flag has an effect on
   the result.
4. **A built-in gate or a starter pack that reads the keys fails closed.** It
   treats `change.available == false` as a match of its deny or approval
   outcome, as ADR 226 decision 3 says.
5. **The schema version is 1.1.** The fact schemas of `change.propose`,
   `change.planned` and `change.apply` have the version 1.1. No tag shipped the
   version 1.0, so the server has no conversion. An evaluation at one of
   these points applies the rules of the save to each stored gate, and a gate
   that does not pass them counts as a gate in error.

## Consequences

- A runner job can pass `change.planned` when no gate stops it.
- A gate that reads the input keys says itself what happens when the server
  does not know them.
- Until a job has edits or blueprint inputs, a gate that reads the input keys
  always takes the path for unknown keys.
