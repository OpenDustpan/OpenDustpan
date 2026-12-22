# 411. Gate and approval rules live in a profile or in the repository

Status: accepted · 2026-12-05. Records a decision of the project owner of 5 December 2026, from RFC 143

Changed by:

- ADR 417 extends decision 4: select the source of execution settings independently of the rules.
- ADR 418 extends decision 2: only execution settings can come from the proposed revision.
- ADR 438 changes decision 2: a preview can read the execution settings, and never a rule, from the branch under review.

Changes:

- Changes ADR 230 decision 1: a gate or an approval rule can also live in a profile. It can also live in a repository file on the protected branch.
- Changes ADR 222 decision 6: a repository file on the protected branch can hold a gate or an approval rule.

## Context

ADR 230 decision 1 (owner) says:

```text
No repository file holds them, and the server
   reads none.
```

ADR 222 decision 6 (owner) says the same: "No repository file holds them (ADR 230)."

RFC 143 asks where the rules of previews of protected units live. Its owner direction 3 says that they live in a profile, or in the repository. That conflicts with the two decisions above.

On 5 December 2026 the owner decided that approval and gate rules live in both places, "just like Pulumi". The two places are a profile and the repository on the protected branch.

## Decision

1. **Two places for the rules (owner, 2026-12-05).** A gate or an approval rule can live in a profile. It can also live in a file in the repository of the unit.
2. **Only the protected branch (owner, 2026-12-05).** The server reads a rule file only from the protected branch, through the forge connection. It never reads a rule file from the branch under review. It never reads one from a commit that a request names.
3. **The API stays.** This ADR removes no route of ADR 230 decision 3. The objects of ADR 230 decision 1 stay configurable through the API.
4. **One source for each unit (owner, 2026-12-05).** The config of the unit names one source of its rules: a profile or the repository. The server never reads both for one unit, never merges them, and never chooses between them. The API shows the effective source of each unit.

## Not decided here

- The path and the format of the rule file.
- Whether access limits, approval defaults, ownership rules and path sets can also live in the repository.

## Consequences

- ADR 224 decision 5 already lets a profile hold gates. The design gives the form of an approval rule in a profile.
- Each decision record names the source of each rule that it used: the profile revision, or the file path and the commit SHA.
- RFC 143 cites this ADR in place of its old ADR check on direction 3.
