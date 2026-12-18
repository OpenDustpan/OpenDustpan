---
version: 1
---

Issue: #4779.

## Why

**Persona: agent.** An agent calls `GET /api/audit/entries` with no `organization` value. The 400 answer said `missing organization query parameter` and named no valid value.

## What Changes

- The audit list and the inventory list name the parameter and the valid values in the 400 text: a namespace name, or `@server` for the audit list.

## ADR check

No ADR sets this text. The voice rule of `CLAUDE.md` asks for the fix in the error. Conflict: none.

## Open questions

none
