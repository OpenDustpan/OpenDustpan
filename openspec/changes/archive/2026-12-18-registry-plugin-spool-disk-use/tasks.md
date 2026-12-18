## 1. Document

- [x] 1.1 Add the largest total disk use of the spools to the text of `--max-plugin-spools` and regenerate the reference. Test: `go test ./internal/cli/`.

## 2. Limit the slots for each principal

- [x] 2.1 Add the setting `--max-plugin-spools-per-principal` (default 2) to the CLI declarations, the dev command, the SDK option and the registry service config. A negative value stops the start. Test: `go test ./internal/cli/ ./cmd/opendustpan/ ./pkg/dustpan/`.
- [x] 2.2 Make the spool gate count the slots of each principal and refuse a download over the share with 503 `registry.spools-busy` and its own audit reason. A download with no principal (signed URL) counts against the server bound only. Test: `go test ./internal/registry/service/ -run SpoolBound`.
- [x] 2.3 Add the setting to the reference, the registry guide and the plugin page.
