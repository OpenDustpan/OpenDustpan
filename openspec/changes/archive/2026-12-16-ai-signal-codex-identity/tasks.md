## 1. Failing tests

- [x] 1.1 Add cases to the table of TestCheckAIPRSpec in `scripts/checkaiprspec/checkaiprspec_test.go`: a commit by `codex@openai.com` alone makes the pull request AI-authored (fails with no link, passes with a spec-ready link); a line `xcodex@openai.com` does not count. Check: the first case fails on main

## 2. Build

- [x] 2.1 Replace the single email in the commit check of `scripts/check-ai-pr-spec.sh` with the array `agent_emails` (`noreply@anthropic.com`, `codex@openai.com`), and update the header comment. Check: `go test ./scripts/checkaiprspec/ -count=1` passes

## 3. Definition of done

- [x] 3.1 Run the fast checks. Check: `make test-changed` passes. Confirmed by: CI (the agent runs the fast checks only).
