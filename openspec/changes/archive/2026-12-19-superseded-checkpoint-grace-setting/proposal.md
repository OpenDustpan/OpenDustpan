---
version: 1
---

Issue: #2878 (part).

## Why

**Persona: site administrator who runs large Pulumi stacks.** A checkpoint save that replaces the stored checkpoint marks the old blob as superseded, and the sweep of superseded checkpoints deletes it later. The PM decision on the issue (comment of 2026-11-08) set the conditions of that path. Condition 1: "The sweep deletes a superseded blob only after a grace period that is longer than the longest checkpoint read (the lease time to live or the update timeout). So a concurrent reader never loses its blob. The grace period is a setting, and the API shows its effective value."

On main (`3ce8086`) the grace period is the constant `blob.UnnamedGracePeriod` (1 hour, `pkg/stack/superseded_sweep.go`: `olderThan := now.Add(-blob.UnnamedGracePeriod)`). No setting holds it, and the API does not show it. The status comment of 2026-11-19 lists this as open item 1.

User path:

1. **API.** The administrator reads `GET /api/dustpan/v1/settings` and sees `stack.supersededGraceMinutes` with the value `60` and the source `default`.
2. **API.** The administrator sets a longer period with a merge patch. A value outside 60 to 10080 answers 400 `settings.value-invalid`. A shorter period answers 403 `mfa.fresh-step-required` for an access token; a fresh console session sets it.
3. **Docs.** `docs/guides/superseded-checkpoint-grace.md` gives the commands and the errors. `docs/reference/settings-api.md` lists the key.
4. **CLI and console.** No CLI command reads this setting. A client, the console included, uses the settings API of step 1.

## What Changes

- `pkg/stack` gives the key `stack.supersededGraceMinutes`, its bounds (60, the floor `blob.UnnamedGracePeriod`, to 10080, 7 days), its parse and its reduces-security rule (a shorter period is weaker). `pkg/dustpan` declares the installation setting with them: default 60, database layer, applied live. The declaration stays out of `pkg/stack`, because the launcher links `pkg/stack` and must not link `pkg/setting` (`TestLinkedInternalPackages` of `pkg/launcher`).
- `stack.UpdatesConfig.SupersededGrace` reads the grace at each run of the sweep. `pkg/dustpan` reads it from the settings service; with no settings service the default applies, which is the value that the API shows.
- The sweep refuses a grace that it cannot read, and a grace outside the bounds, before it reads a mark: it deletes nothing and returns the error. The bounds check is a defense-in-depth layer next to the check of the setting write.
- The server declares the setting itself, next to `decisionRecords.retentionHours`.
- An e2e step reads, changes and refuses the setting on both stores. A guide page and a reference row describe it.

Out of scope (stays open in #2878): the update-cycle round-trip budget (68, the issue wants about 62), and the case-by-case check of conditions 2 and 4 (a live reader, an immediate redaction).

Upgrade path: none. No tag shipped the sweep or the setting (`git ls-remote --tags origin` lists no tag).

## ADR check

- ADR 394 (housekeeping grants, owner): "each sweep has its own action" (`server:sweep-checkpoints`). The change keeps the action and the authorization of the sweep; it only changes the period that the sweep reads. No conflict.
- "No magic" (`CLAUDE.md`): "Each default shows its effective value in the API." The setting makes the default visible, which is the point of the change.

## Open questions

none

Questions considered: minutes or hours (minutes: the floor is 60 minutes and the sweep runs every 15 minutes); a floor below 1 hour (refused: the PM condition needs a grace longer than the longest read, and `blob.UnnamedGracePeriod` is built from the attempt deadline, the skew and the lease); a static flag (refused: the PM asked for a setting that the API shows, and the settings resource already shows effective values with their source); show the grace in the record of each sweep run (left out: the settings API and the audit entries of each change already show it).
