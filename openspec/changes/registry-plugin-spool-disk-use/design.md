# State the disk use of the plugin spools

The setting text in `internal/cli/settings.go` gets two short sentences: the spools hold up to 4 GiB with the default, and the total is the number of slots times 512 MiB. `docs/reference/configuration.md` is generated from the setting, so `make generate` writes it.

## ADR check

No ADR is touched.
