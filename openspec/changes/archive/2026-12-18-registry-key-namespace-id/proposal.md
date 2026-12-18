---
version: 2
---

Issue: #5011.

## Why

**Persona: namespace administrator.** A namespace administrator renames a namespace, or removes it and makes it again under the same name. The trusted signing keys of the registry must follow the namespace, not its name. A key list that follows the name would detach after a rename, or would show the keys of the old namespace to the new one.

## What main already does

- A signing key holds the stable namespace ID. The table `registry_keys` has `namespace_id` with a foreign key to `namespaces` and the primary key (`namespace_id`, `fingerprint`), in both dialects. (`internal/store/sqlite/migrations/0168_baseline.sql`, `internal/store/postgres/migrations/0168_baseline.sql`)
- The queries resolve the namespace name to the ID in the statement. The key registration API keeps taking the name. (`internal/store/sqlite/queries.sql`, `InsertRegistryKey`, `GetRegistryKey`, `ListRegistryKeys`)
- The publish key check reads the key by the ID of the namespace that the release names. (`internal/store/sqlite/registry.go`, `publishRegistryRelease`)

## What Changes

- Add two conformance cases to the key store suite: a rename keeps the keys, and a namespace removed and made again under the same name does not see the old keys.
- Add the harness functions `Rename` and `Purge` to `registrytest.KeyHarness`. A store without them skips the two cases.
- No change of behavior. No data conversion.

Out of scope: the registry slug and the key namespace field of a release (change `registry-namespace-slug`).

## ADR check

The rule "use the stable ID for each stored reference to an entity that a user can rename" is in `CLAUDE.md`. No ADR is contradicted.

## Open questions

none
