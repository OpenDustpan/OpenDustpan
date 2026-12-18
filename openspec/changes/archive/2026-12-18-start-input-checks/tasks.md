## 1. Bool variables

- [x] 1.1 Refuse a bool variable that ParseBool does not accept in `Resolve`, with a hostile table.
- [x] 1.2 Document the accepted values in `docs/reference/configuration.md`.

## 2. SQLite file check

- [x] 2.1 Refuse a file with more than one hard link in `inspectFiles`, with and without the wide-mode opt-out.
- [x] 2.2 Quote the database path in the start errors, with a hostile path test for each error.
