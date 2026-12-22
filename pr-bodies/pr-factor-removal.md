## What changed and why

Issue: #728

Change: openspec/changes/app-level-second-factor-totp

This is slice C of the change. It is on top of slice B.

- `GET /me/factors` lists the passkeys and the active TOTP factor of the caller. It holds no secret and no key.
- `DELETE /me/factors/totp/{id}` removes the TOTP factor. It always needs a fresh step, also when `freshAuthEnabled` is off. An enrollment code is not enough.
- The remove adds 1 to the session generation in the same transaction. It ends each other session and a pending factor of the person.
- A factor of another person answers like a factor that does not exist.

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
