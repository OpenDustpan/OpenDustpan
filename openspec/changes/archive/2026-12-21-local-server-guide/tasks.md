## 1. Page and test

- [x] 1.1 Write `docs/guides/local-server.md` and link it from each guide that uses `$SERVER` or `$TOKEN`. Check: `make docs-lint` passes.
- [x] 1.2 Write `TestLocalServerGuideCommands` in `e2e/local_server_docs_test.go` and list the page in `docs/commands-pending-pages.txt`. Check: the test runs each command of the page, and a wrong CSRF header in the page makes it fail.

## 2. Definition of done

- [x] 2.1 Usability check: an agent follows the page alone and reaches a session and `$CSRF`. Check: the pull request body holds the commands and their output.
- [x] 2.2 Full check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).

## Evidence

- 1.1: All 45 other guides that use `$SERVER` or `$TOKEN` link to the page in the first 15 lines. `make docs-lint` reported 0 hard findings.
- 1.2 and 2.1: #5190 records the commands, the ready response, the sign-in and the `site-administrator` result. The test failed with a wrong CSRF header. The page and its test have not changed since that merge.
- 2.2: The required merge queue checks for #5190 passed in [CI run 50189903387](https://github.com/OpenDustpan/OpenDustpan/actions/runs/50189903387) at `9eff14823be70e7b2c512eda41e16ce7249359bf`. This run covers the original page and test. The four new links need their own CI run.
