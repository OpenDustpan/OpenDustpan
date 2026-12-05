# 410. Ownership rules: no match, entry limit, source kind and enforce-mode authentication

Status: accepted · 2026-12-05. Records the owner answers of 5 December 2026 on the open questions of the ownership rule changes

Changes:

- Extends ADR 409 decision 6: it decides three items of its "Not decided here". They are the no-match result, the limit of 20 entries and the source kind table.
- Extends ADR 230 decision 2: a rule is in `enforce` mode for the fresh authentication when its stored mode or its new mode is `enforce`. A create in `enforce` mode needs no fresh authentication.

## Context

ADR 409 decision 6 (owner) makes `when` of an ownership rule an ordered list of entries. Each entry has an `if` and a `result`. ADR 409 "Not decided here" says:

```text
The items of the RFC 141 proposal that the owner did not answer. Examples are the limit of 20 entries, the no-match result and the source kind table.
```

The OpenSpec change `add-ownership-rules-conditional-auto` lists these three items as its open questions 1, 2 and 3.

ADR 230 decision 2 says:

```text
A change or a delete of a gate in
   `enforce` mode, of an ownership rule in `enforce` mode, of an access
   limit, of an approval rule, of a path set or of an approval default
   needs a fresh authentication (ADR 227).
```

The OpenSpec change `rest-routes-ownership-rules-create` asks two questions about this text:

- Can an access token create an ownership rule in `enforce` mode?
- Does a change from `evaluate` to `enforce` need a fresh authentication?

The lead relayed the owner answers at about 21:05 UTC. Each answer is the recommendation of the PM.

No tag shipped these features, so the project needs no migration and no compatibility path (ADR 72).

## Decision

1. **No match gives `never` (owner, 2026-12-05).** When no entry of `when` matches, the result of the rule is `never`. An empty `when` also gives `never`. The requirement of the rule stays.
2. **At most 20 entries (owner, 2026-12-05).** The `when` of one ownership rule holds at most 20 entries.
   - The save refuses a rule with more than 20 entries.
   - A stored rule with more than 20 entries gives `never` at evaluation.
3. **The source kind comes from a fixed table (owner, 2026-12-05).** The server sets `source.kind` from the stored job source through a fixed table in code.
   - The values are `api`, `agent`, `self-service`, `forge`, `schedule` and the new value `trigger`.
   - An empty or unknown source kind gives `never`.
   - A request never sets `source.kind`.
4. **The stored mode or the new mode decides (owner, 2026-12-05).** This confirms a reading of ADR 230 decision 2.
   - A change of an ownership rule needs a fresh authentication when its stored mode or its new mode is `enforce`.
   - A change from `evaluate` to `enforce` with an access token gets 403 `mfa.fresh-step-required`.
5. **A create in `enforce` mode is allowed with an access token (owner, 2026-12-05).** This confirms ADR 230 decision 2 as it is written.
   - A create is not a change of a stored rule. An access token can create an ownership rule in `enforce` mode.
   - Such a rule can block each merge of the units that it covers. The user documentation page of ownership rules states this effect.

## Benchmarks

Designed against these, as a comparison only, never a compliance claim:

- GitLab CI `rules:` does not add the job when no rule matches (decision 1).
- AWS IAM and GitLab CI bound the size of a policy or of a rule list. ADR 230 decision 1 bounds each list of a scope (decision 2).
- GitLab CI sets `CI_PIPELINE_SOURCE` in the server from a fixed list. A request cannot set it (decision 3).
- GitHub asks for a new authentication (sudo mode) before a change of a security setting (decision 4).

## Consequences

- `add-ownership-rules-conditional-auto` has no open questions. Its tasks of the no-match row, the 21-entry row, the trigger row, the source kind table and the benchmark are not blocked.
- `rest-routes-ownership-rules-create` has no open questions. Its docs page states the effect of decision 5.
- RFC 141 stays open for the items of its proposal that ADR 409 and this ADR do not record.
