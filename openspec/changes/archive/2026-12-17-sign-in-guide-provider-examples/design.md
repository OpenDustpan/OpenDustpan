## Context

The provider examples of the sign-in guide send a bearer token, and the server answers 403 for it.

## Decisions

1. **Match the code.** The text follows the behavior of main. The change does not change the behavior.

## Structure

No new type.

## Risks

- None: the change touches text, or a test, and no runtime path.
