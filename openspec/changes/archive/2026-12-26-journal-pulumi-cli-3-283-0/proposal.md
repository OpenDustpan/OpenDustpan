# Journal the updates of Pulumi CLI 3.283.0

Issue: #6220.

## Why

**Persona: developer.** A developer uses a current Pulumi CLI. The gate of the server ends at v3.268.0, so an update with v3.269.0 to v3.283.0 saves checkpoints. It works, but it saves the full state again and again.

1. **CLI.** The developer runs `pulumi up` with v3.283.0. The start answers a non-zero `journalVersion`, and the CLI sends journal entries. `pulumi stack export` gives the same normalized state as with journaling off.
2. **CLI, newer than v3.283.0.** The start answers `journalVersion` 0, and the CLI saves checkpoints as before.
3. **Docs page.** `docs/reference/journaling.md` names the range.
4. **Errors.** The change adds none. For a refused journal batch, the docs page keeps its steps: set `DUSTPAN_DISABLE_PULUMI_JOURNALING=true` and restart the server.

## What changes

- The newest verified release in `internal/api/pulumi/journal.go` is v3.283.0.
- The journal corpus holds the recorded cases of v3.283.0, and they replay to the recorded state.
- The journal list of `e2e/tool.go` holds 3.283.0 with its published checksums, so `make e2e-journal` runs it.
- `e2e/contract/pulumi-3.283.0.json` holds the routes, statuses and fields that the release uses.
- The generator pin and the headers of the ported files in `internal/pulumijournal` name the commit of v3.283.0.

## What changed in the CLI from v3.268.0 to v3.283.0

A `diff` of the source at the two tags, for each file that `internal/pulumijournal` ports:

| File | Difference that a replay sees |
| --- | --- |
| `sdk/go/common/apitype/journal.go` | none, the file is equal |
| `pkg/backend/journal.go` | the replayer clears `manual_edit` and `integrity_error` in the metadata |
| `pkg/backend/journal_state_migration.go`, `pkg/resource/stack/snapshot/integrity.go`, `pkg/resource/deploy/manifest.go` | none, the files are equal |
| `sdk/go/common/providers/reference.go`, `sdk/go/common/resource/urn/urn.go`, `sdk/go/common/tokens/tokens.go` | none, the files are equal |
| `pkg/resource/stack/deployment.go` | none in `ApplyFeatures` |
| `sdk/go/common/apitype/core.go` | new members of a stack frame and of the metadata; a replay copies a resource as raw JSON |

The replay already clears both members of the metadata.

From v3.281.0 the CLI refuses two providers with one reference when it loads a state (`pkg/resource/deploy/snapshot.go`). The check that the CLI runs when it saves a state is `pkg/resource/stack/snapshot/integrity.go`, with journaling and with checkpoints. It has no such rule in v3.283.0, so the replay gets none.

## Out of scope

- A release newer than v3.283.0.
- The default pins of the e2e suite.

## ADR check

- **ADR 43 decision 5.2.** Not owner-tagged. "The binary holds the newest verified CLI version as a constant." The change moves the constant.
- **ADR 43 decision 8.5.** Not owner-tagged. "One pull request moves the pin", with the corpus and the e2e run of that CLI, and "Only then, the same pull request moves the newest verified CLI version". The change does these steps.
- **ADR 43 decision 11.3.** Not owner-tagged. "For each verified CLI release, the e2e recorder keeps the base deployment that the server served, each journal batch body, and the `stack export` of the same program with journaling off." The corpus holds them for v3.283.0.

No conflict.

## Open questions

Open questions: none
