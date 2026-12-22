## What changed and why

Issue: #728

Change: openspec/changes/app-level-second-factor-totp

This is slice A of the change. It is on top of part 3 of `mfa`. A person with no second factor has no fresh step to give, so an administrator needs a way to let this person add the first factor.

- `POST /principals/{principal}/enrollment-codes` issues a code. It needs a fresh sign-in and a reason. The answer shows the code one time.
- `GET` shows the open code without its text, and `DELETE` revokes it.
- The store keeps the SHA-256 digest of the code and at most one open code for each person. Each issue, use, revoke and expiry commits with its audit entry.
- A code works one time and for a limited time (`mfa.enrollmentCodeLife`). A wrong code counts in the lock of the factors.
- The server issues no code for a break-glass account, a disabled person or a service principal.
- A backup leaves the codes out, and a restore empties them.

No route takes a code yet. That comes with slices B and E.

### Differences between the change and main (task 0.1)

- The change named actions that main does not have. The spec now names `caller:read` and `caller:manage-sign-in`.
- The change named a 429 answer for a lock. A lock answers like a wrong code (403 `mfa.second-factor-failed`), and the spec now says so.
- A new cookie after a factor change holds no fresh step.

### Known limits

- The replacement of an expired code writes the entry `revoked`, not `expired`.
- The entry `enrollment-code.used` does not name the ID of the code.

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
