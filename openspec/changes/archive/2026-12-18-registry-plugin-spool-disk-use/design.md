# State the disk use of the plugin spools

The setting text in `internal/cli/settings.go` gets two short sentences: the spools hold up to 4 GiB with the default, and the total is the number of slots times 512 MiB. `docs/reference/configuration.md` is generated from the setting, so `make generate` writes it.

## ADR check

No ADR is touched.

The spool gate counts the open slots for each subject of the caller. The share is checked after the server-wide bound and before the blob store is called. The default of 2 leaves free slots for other principals with the default of 8 slots; a value above `--max-plugin-spools` has no effect beyond that bound.
