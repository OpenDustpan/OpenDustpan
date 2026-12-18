---
version: 1
---

## Why

A namespace administrator lists the units of a namespace with a label filter. The page must show only the units of that namespace and only the labels that belong to them. The unit list reads the inventory with the REST API, the CLI and the console.

## Evidence

Issue #5217. On main, the SQLite query `ListInventoryLabelsOfUnits` matches a label row by unit ID only, and the second and later label filters match by unit ID only. A label row whose namespace differs from the namespace of its unit is returned or matched. PostgreSQL has the namespace condition (the one-statement read of the labels). No test removes the namespace condition of the first label filter on either store.

## What Changes

- SQLite: the label read of a page and each label filter after the first one have a namespace condition. The conditions use placeholders only.
- The unit query conformance suite writes a damaged label row through a hook, so that each store runs the same cases.

## Check

Run `TestUnitQueryConformance` on SQLite and PostgreSQL. Each new condition has a mutation: remove the condition, and the case "ignores a label row of another namespace" fails.

## ADR check

No ADR changes. The change applies the namespace isolation rule of `CLAUDE.md` (check authorization at the point of use, defense in depth) to a read.

## Open questions

none
