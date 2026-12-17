## Context

`serve --help` shows no secret variable, and `dev --help` shows variable names that dev ignores.

## Decisions

1. **Match the code.** The text follows the behavior of main. The change does not change the behavior.

## Structure

No new type.

## Risks

- None: the change touches text, or a test, and no runtime path.
