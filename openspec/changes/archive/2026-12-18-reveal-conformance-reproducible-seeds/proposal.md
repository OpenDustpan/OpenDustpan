Issue: #3696.

## Why

**Persona: Embedder.** An embedder who changes the masked read or the reveal runs `pkg/workspace/reveal_conformance_test.go`. A seed of the random generators did not give the same state twice, because `collectRandomTokens` ranged over a Go map and the seeded generator then picked from that list. A failing seed could not run again. In the review of the issue, one seed failed in 4 of 5 runs.

## What Changes

- `collectRandomTokens` and `walkConformanceTree` visit the keys of a map in sorted order.
- `TestRevealConformanceTokenOrderIsFixed` walks one tree 50 times with both walkers and fails when the order changes.
- The text of `checkRefusedAgreement` and of its caller limits the claim to states with one instance, which is the only shape of the generators. A reveal decides each instance on its own, so the claim does not hold for a state with more than one instance. The issue offers this choice as the first of two.

No product code changes.

## Evidence

- Before the fix, a check of one seed (random generator, seed 1, 5 builds) failed: `run 2 gave another state or marks than run 0`. `TestRevealConformanceTokenOrderIsFixed` fails without the sort and passes with it.
- After the fix, `-count=20` passes.

## ADR check

No ADR or RFC speaks about this behavior. Conflict: none.

## Open questions

none

## Decision on the second item of the issue

The issue offers two options. The change takes the one that limits the text, because the behavior is not a leak and needs no new guide text.
