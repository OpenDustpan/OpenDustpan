## What changed and why

Issue: #728

Change: openspec/changes/app-level-second-factor-totp

This is slice B of the change. It is on top of the fix of the session renewal. A person adds an authenticator app to the own account.

- `POST /me/factors/totp/enroll` returns the secret of a pending factor. It needs a fresh step, or an enrollment code for a person with no factor.
- `POST /me/factors/totp/{id}/confirm` checks a code of the app and makes the factor active. The step of this code does not work again at a sign-in.
- The confirm adds 1 to the session generation in the same transaction, so each other session of the person ends. The browser that sent the request gets a new session cookie with no fresh step.
- The confirm ends an open enrollment code. A new session generation ends a pending factor.
- The routes refuse while `mfa.enabled` is off, and refuse a break-glass account.

A password alone is a fresh step only for a person with no factor on a server with no identity provider, as ADR 285 decision 21 says. So such a person enrolls the first factor with no code.

### Known limit

An enroll with a fresh step has no limit of its own for the number of begins. Each begin replaces the pending factor of the person, so the store does not grow.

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
