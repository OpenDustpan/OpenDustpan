## 1. Page and test

- [x] 1.1 Write `docs/guides/local-server.md` and link it from each guide that uses `$SERVER` or `$TOKEN`. Check: `make docs-lint` passes.
- [x] 1.2 Write `TestLocalServerGuideCommands` in `e2e/local_server_docs_test.go` and list the page in `docs/commands-pending-pages.txt`. Check: the test runs each command of the page, and a wrong CSRF header in the page makes it fail.

## 2. Definition of done

- [x] 2.1 Usability check: an agent follows the page alone and reaches a session and `$CSRF`. Check: the pull request body holds the commands and their output.
- [ ] 2.2 Full check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
