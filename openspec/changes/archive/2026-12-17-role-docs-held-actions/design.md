## Context

The docs say that admin holds every action and that site-administrator holds every action but its own access, and neither is true.

## Decisions

1. **Match the code.** The text follows the behavior of main. The change does not change the behavior.

## Structure

No new type.

## Risks

- None: the change touches text, or a test, and no runtime path.
