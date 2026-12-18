## Context

A test that finds the repository root with `runtime.Caller` fails with `-trimpath`, and many checkouts then fill the build cache.

## Decisions

1. **Match the code.** The text follows the behavior of main. The change does not change the behavior.

## Structure

No new type.

## Risks

- None: the change touches text, or a test, and no runtime path.
