## ADDED Requirements

### Requirement: The launcher prints its usage text

The launcher SHALL print each mode and each flag with its default on standard output, and stop with exit code 0, when its command line is `--help`, `-h`, `run --help`, `run -h`, `copy --help` or `copy -h`. It SHALL NOT print the usage text when it starts under the name of a helper.

#### Scenario: An operator asks for help
- **WHEN** Operator runs `dustpan-launcher --help` with no server and no handoff.
- **THEN** The launcher prints the flags `--work-dir` and `--secrets-dir` with their defaults and stops with exit code 0.

#### Scenario: A helper gets the flag
- **WHEN** A tool starts the launcher under the name `git-credential-dustpan` with the argument `--help`.
- **THEN** The launcher runs as the helper and prints no usage text.
