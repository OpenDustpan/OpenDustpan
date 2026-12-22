## What changed and why

Part of #728

No OpenSpec change: this is a bug fix. It is on top of slice A of `app-level-second-factor-totp`, because the next slices use it at each change of a factor.

**The failure.** After a password change, the server started a new session for the browser that sent the request:

- The session got a new start, so its maximum length began again. Each change moved the deadline.
- A session that was signed out while the request ran came back as a new live session.

**The fix.** `Store.RenewSession` gives the same session a new secret and the generation of the change, in one transaction with an audit entry (`session:renew`). The ID, the start, the sign-in time and the last use stay. The store refuses a session that ended, a disabled person, a session of another person, and a generation that is not the stored one. A refusal leaves the browser signed out.

**One consequence.** The ID no longer changes, so only the generation separates an old access cookie from the renewed session. A sign-in through SSO wrote the generation 0 in its cookie, and the check of the fresh step skipped the compare for 0. Now the start reads the stored generation back, and claims with no generation give no fresh step. Without this, an access cookie from before the change would keep its fresh step. The read is one more query for each SSO sign-in and dev sign-in.

**The check.** Four conformance cases run on SQLite and PostgreSQL: a renewal keeps each time, each refusal changes nothing, a sign-out that commits first wins, and a disabled person gets no session back. `TestLocalUserRoutes` checks the ID, the start and the sign-in time over HTTP.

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
