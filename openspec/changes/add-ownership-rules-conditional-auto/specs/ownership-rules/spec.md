## ADDED Requirements

### Requirement: Path match adds owner requirement

When a plan touches a path set of an ownership rule in enforce mode and the rule gives `never`, the server SHALL add one approval requirement for the owners of that rule.

#### Scenario: Two rules match
- **WHEN** a plan touches path sets of two enforce rules that both give `never`
- **THEN** the record holds two requirements

### Requirement: Evaluate mode records only

When a plan touches a path set of an ownership rule in evaluate mode, the server SHALL record the match and its result with no requirement.

#### Scenario: Evaluate rule
- **WHEN** a plan touches an evaluate rule
- **THEN** the record names the match and the result and holds no new requirement

### Requirement: Ordered entries, first match wins

The server SHALL evaluate the entries of `when` in their stored order, and the first entry whose `if` is true SHALL give the result of the rule.

#### Scenario: Never before auto
- **WHEN** a scheduled plan replaces a resource, entry 0 is `if` `context.plan.replace > 0` with `never`, and entry 1 is `if` `context.source.kind == "schedule"` with `auto`
- **THEN** the rule gives `never`, and the record names entry 0

#### Scenario: Scheduled plan matches auto
- **WHEN** a scheduled plan with no replacement matches entry 1 with `auto`
- **THEN** the rule adds no requirement, the record names entry 1, and autoApply is true if nothing else holds the change

### Requirement: No match gives never

When no entry of `when` matches, or `when` is empty, the server SHALL give the result `never` (ADR 410 decision 1).

#### Scenario: No entry matches
- **WHEN** no `if` of the rule is true
- **THEN** the rule gives `never`, and the record says "no match"

### Requirement: Evaluation error stops at the entry

If the server cannot evaluate the `if` of an entry, then the server SHALL stop at that entry with the result `never`, SHALL record the entry index and the cause, and SHALL NOT evaluate a later entry.

#### Scenario: Error before an auto entry
- **WHEN** entry 0 times out and entry 1 is `auto` and true
- **THEN** the rule gives `never`, and the record names `when[0]` and the timeout

#### Scenario: Unknown fact
- **WHEN** an `if` reads an unknown fact
- **THEN** the rule gives `never`, and the record names the entry and the cause

### Requirement: Stored rule checked before evaluation

If a stored rule does not decode, has an entry with no `result`, or has a `result` that is not `auto` or `never`, then the server SHALL give `never` with no evaluation and SHALL record the cause. If a stored rule has more than 20 entries, then the server SHALL also give `never` with no evaluation and SHALL record the cause (ADR 410 decision 2).

#### Scenario: Stored entry with no result
- **WHEN** a stored entry has no `result`
- **THEN** the rule gives `never`, and the record names the rule and the cause

#### Scenario: Stored rule above the entry limit
- **WHEN** a stored rule has 21 entries
- **THEN** the rule gives `never`, and the record names the rule and the entry limit

#### Scenario: Stored string form
- **WHEN** a stored `when` is a string
- **THEN** the rule gives `never`, and the record names the cause

### Requirement: Source kind fails closed

If the source kind is empty or unknown, or a fact group that the source needs is unread, then each rule SHALL give `never`. The server SHALL set `source.kind` from the stored job source kind through a fixed table, with the values api, agent, self-service, forge, schedule and trigger. A request SHALL NOT set `source.kind` (ADR 410 decision 3).

#### Scenario: Unknown source kind
- **WHEN** the stored source kind is empty or `pipeline`
- **THEN** each rule gives `never`, and the record names the unknown kind

#### Scenario: Forge source with no stored event
- **WHEN** the source kind is `forge` and the stored forge event is missing
- **THEN** each rule gives `never`, and the record names the unread forge facts

#### Scenario: Trigger source
- **WHEN** a trigger starts the plan and the run trigger is stored
- **THEN** `source.kind` is `trigger` and `source.upstreamUnit` names the upstream unit

### Requirement: Warn stops automatic apply

When a plan that matches an `auto` entry holds a warn of a gate in enforce mode, the server SHALL mark autoApply false.

#### Scenario: Warn present
- **WHEN** the plan holds a warn
- **THEN** autoApply is false and the apply waits for approval

### Requirement: Excuse scope

When an ownership rule gives `auto`, the server SHALL excuse only the requirement of that rule.

#### Scenario: Gate still waits
- **WHEN** a gate requirement or another rule that gives `never` also applies
- **THEN** the change waits for that requirement

### Requirement: Apply recheck only adds

When the server evaluates change.apply after change.planned, the server SHALL add each newly matched ownership requirement and remove none.

#### Scenario: Rule saved after plan
- **WHEN** a matching rule that gives `never` is saved after the plan
- **THEN** the apply waits for the owner approval

### Requirement: Record shows rule and entry

When the server evaluates an ownership rule at change.planned, the server SHALL write the rule ID, the matched path set, the index of the matched entry or the failed entry and its cause, the result and autoApply in the decision record.

#### Scenario: Read record
- **WHEN** a rule was evaluated
- **THEN** the record names the rule, the path set, the entry index, the result and autoApply
