## 1. Scope the label reads by namespace

- [x] 1.1 Add the namespace condition to the SQLite label read and to each SQLite label filter. Check: `TestUnitQueryConformance` on SQLite passes, and fails when a condition is removed.
- [x] 1.2 Add the conformance case with a hook that writes a damaged label row, and run it on SQLite and PostgreSQL. Check: `TestUnitQueryConformance` on both stores, with a mutation of each condition.
