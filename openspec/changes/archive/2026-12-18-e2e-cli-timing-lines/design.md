## Context

The comparison runs on the text that the CLI prints. A line that depends on elapsed time makes two equal answers look different.

## Decisions

- One function, `scopeDropTimingLines`, runs inside `scopeNormalize`, so each use of the helper gets it.
- The pattern lists the lines by their exact text. A new CLI line that depends on time needs a new entry and a test.
