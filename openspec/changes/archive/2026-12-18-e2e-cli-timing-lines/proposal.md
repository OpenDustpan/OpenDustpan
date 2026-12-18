## Why

**Persona: contributor.** A contributor runs the e2e suite and needs a red result to mean a real difference in the answers of the server.

Issue: #5298.

The test `TestCollectionGrantScope` compares the output of `tofu init` for a workspace of another collection with the output for a missing workspace. The OpenTofu CLI prints "Acquiring state lock. This may take a few moments..." only when the lock call takes longer than 400 ms. One run printed it and the other did not, so the test failed with the same server answer.

## What Changes

- The e2e comparison helper `scopeNormalize` drops each whole line that the OpenTofu CLI prints by elapsed time. The lines are the lock and unlock notices and the "Still ... [elapsed]" timer lines of OpenTofu 1.12.12.
- A unit test shows that a timing line is ignored and that any other difference still fails.

Out of scope: any change to the server, the API or the OpenTofu CLI.

## ADR check

No ADR is touched. The change edits an e2e helper only.

## Open questions

Open questions: none

Questions considered and answered:

- Does dropping the lines hide a server difference? No. The CLI prints them from its own timer, and the pattern matches only the whole line.
