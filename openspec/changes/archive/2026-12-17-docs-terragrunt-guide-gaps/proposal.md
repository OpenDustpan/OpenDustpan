## Why

**Persona: platform engineer.** A platform engineer who already runs Terragrunt reads the Terragrunt guide to point three units at OpenDustpan.

The user path:

1. **Docs page.** The engineer follows `docs/guides/terragrunt.md` from the start.
2. **CLI.** The engineer starts the server, makes the namespace, writes the unit files and runs `terragrunt run --all`.

A walk of the page found four gaps: no link to the quickstart, no start-server step, no tool versions, and no unit directory layout.

## What Changes

- The guide links the quickstart section that starts the server and makes the namespace and placement rules.
- The guide names the OpenTofu and Terragrunt versions that the e2e suite runs.
- The guide shows the `live/` layout, `root.hcl` and a `terragrunt.hcl` for each unit.

No code changes. Out of scope: a separate start-server guide page.

## Usability

The guide is the only surface. Each step names the file to write and the value to use. An error of a missing placement rule names `placement.no-match` and the quickstart section that fixes it.

## What main already does

- `e2e/tool.go`, `OpenTofu()` and `Terragrunt()`: the pinned versions that the page names.
- `e2e/terragrunt_local_test.go`, `tgLocalUnitHCL`: the unit file that the page shows.
- `e2e/testdata/terragrunt-local/terragrunt.hcl`: the root file rules that the page states.

## ADR check

No ADR is touched. The change edits one user guide page and keeps it free of internal references.

## Open questions

none

The questions considered: which versions to name (the e2e matrix decides), and whether to wait for a start-server page. The guide links the quickstart, which already holds the steps, so no question stays open.
