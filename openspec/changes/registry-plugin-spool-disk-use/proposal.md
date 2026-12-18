---
version: 1
---

Issue: #4576.

## Problem

An operator who sets `--max-plugin-spools` cannot read the largest disk use of the spools from the reference. Each slot holds a temporary file of up to 512 MiB, so the total is the number of slots times 512 MiB.

## Evidence

`docs/reference/configuration.md` row `--max-plugin-spools` names the 512 MiB file and the 503 answer, and gives no total. `rg -n "4 GiB" docs/reference/configuration.md` returns no line on main.

## Fix boundary

Add the total to the text of the setting in `internal/cli/settings.go` and regenerate the reference with `make generate`. The change also limits the slots for each principal (item 1 of the issue). One principal can hold at most `--max-plugin-spools-per-principal` slots (default 2); the setting shows its effective value in the settings API. A provider download with a signed URL has no principal, so it counts against `--max-plugin-spools` only. A refusal for a principal over its share writes its own audit reason, `plugin download limit of the principal is in use (max-plugin-spools-per-principal)`, and answers like the other refusal: 503 `registry.spools-busy`.

## Check

`go test ./internal/cli/` (the reference test) and `make docs-lint`.

## ADR check

No ADR is touched.

## Open questions

none

The question that was considered: whether the total belongs in a new setting. No: it is a product of two existing values, so the reference states the formula and the value for the default.
