---
version: 1
---

Issue: #4576.

## Problem

An operator who sets `--max-plugin-spools` cannot read the largest disk use of the spools from the reference. Each slot holds a temporary file of up to 512 MiB, so the total is the number of slots times 512 MiB.

## Evidence

`docs/reference/configuration.md` row `--max-plugin-spools` names the 512 MiB file and the 503 answer, and gives no total. `rg -n "4 GiB" docs/reference/configuration.md` returns no line on main.

## Fix boundary

Add the total to the text of the setting in `internal/cli/settings.go` and regenerate the reference with `make generate`. The limit of slots for each principal (item 1 of the issue) is not part of this change: it needs edits to files that an open pull request changes, and a decision for provider downloads, which have no caller today. The issue stays open for it.

## Check

`go test ./internal/cli/` (the reference test) and `make docs-lint`.

## ADR check

No ADR is touched.

## Open questions

none

The question that was considered: whether the total belongs in a new setting. No: it is a product of two existing values, so the reference states the formula and the value for the default.
