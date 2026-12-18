## Why

**Persona: operator.** A new operator runs `dustpan-launcher --help` and `dustpan-launcher -h` to find `--work-dir` and its default. The launcher printed no usage text and no list of flags, only "unknown mode". The operator had to read the guide or the source.

## What Changes

- `dustpan-launcher --help`, `-h`, `run --help` and `copy --help` print each mode and each flag with its default on standard output, and stop with exit code 0.
- The request for help needs no server, no handoff and no environment. A program that starts under the name of a helper (the credentials helpers and the step child) never prints the usage text: the tool that starts it owns its arguments.
- No other command line changes. A wrong command line still stops with exit code 64.

## Usability

The operator finds each flag, its default and the handoff values from the program alone.

## ADR check

No ADR or RFC speaks about the usage text of the launcher. Conflict: none.

## Open questions

none
