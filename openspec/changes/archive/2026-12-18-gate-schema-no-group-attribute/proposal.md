Issue: #2995.

## Why

**Persona: maintainer.** A maintainer adds a field to a gate schema or to the access schema. The group check of a gate condition and of an access limit finds a group only as a group literal in the policy text. Cedar cannot build an entity from a string. So today a policy cannot hide a group reference. If a schema gets an attribute of type `Group`, `Set<Group>` or of an entity type with a `Group` parent, a policy can reach a group through it, and the group check does not see it. Nothing fails when that happens.

## What Changes

- A NEW internal test in `pkg/gate/cedargo` builds the Cedar schema of each decision point and the access schema, with path sets, and resolves it with the schema package of Cedar.
- The test fails when an attribute or a tag of an entity type has the type `Group`, a set of `Group`, or an entity type with `Group` among its ancestors, in any nested record or set. It fails also when a context field has any entity type.
- The failure names the schema, the place of the attribute and the rule that depends on it.
- A second test gives the walk hostile schemas, one for each shape, so that a walk that finds nothing cannot pass.

No product code changes.

## Evidence

- On main, each schema passes the test: no attribute reaches a group.
- Mutation: a field `"owner": Group` in the context of the access schema fails `TestNoSchemaReachesAGroupThroughAnAttribute/access/1.1`. A field `removed: Set<Principal>` in the group `state` fails `.../state.write/1.0`.

## ADR check

No ADR speaks about the attribute types of the gate schemas. The test keeps the rule of the root `CLAUDE.md` that each security guard has a test that fails when the guard is removed. Conflict: none.

## Open questions

none

Questions that were considered:

- Is a context field of an entity type with no group a finding? Yes. The issue states that no context field is an entity. A later entity type can get a group parent, so the test refuses every entity type in the context.
