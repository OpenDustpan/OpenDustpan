## What changed and why

Issue: #728

Change: openspec/changes/app-level-second-factor-totp

This is slice D of the change. It is on top of slice C. On main, an add or a remove of a passkey keeps each session of the person, so a stolen session outlives the change that was to stop it.

- An add, a remove and a rotation of a passkey now add 1 to the session generation in the same transaction. Each other session of the person ends. The browser that sent the request gets a new session cookie with no fresh step.
- An add and a remove are a compare-and-swap on the generation of the session. A request whose sign-in ended in the meantime changes nothing and answers 403.
- Each change of a passkey or a TOTP factor ends the open enrollment code of the person. Without this, a code from before a removal was the proof for a new factor after it.

### Fixed after the security review

- The SQLite add and remove did not hold the lock of the restore swap, so a restore could lose the change. `TestPasskeyWritesHoldTheSwapLock` checks the three writes.
- The answer to an ended sign-in had no test.

### Known limit

The rotation of a break-glass passkey does not compare the generation. An administrator makes this change for the account, so the session of the request belongs to another person.

## Owner-approved text (optional)

None.

## Use of AI tools

- Tool: Claude Code
- Parts it wrote: all of the code, the tests and the text.

## Checklist

- [ ] I understand all of this change and can explain it without the help of a tool.
- [x] Each commit is signed off (`git commit -s`).
- [ ] `make check` passes with zero findings. The output is below.
- [ ] A change to an endpoint passes `make e2e`.
- [x] A change that a user can see has its page in the user documentation.

## Output of `make check`

Not `make check`. RESULTS

🤖 Generated with [Claude Code](https://claude.com/claude-code)
