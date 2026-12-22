## What changed and why

Issue: #728

Change: openspec/changes/app-level-second-factor-totp

This is slice E of the change. It is on top of slice D. A person with no second factor can now add a passkey as the first one, with an enrollment code in place of the fresh step.

- The begin of the register ceremony passes for a person with no factor. The finish needs the code.
- The server takes the code after each check of the response, so a ceremony that fails costs no code.
- A person who has a factor always needs the fresh step. A code is then no proof, also when the factor came between the begin and the finish.
- An error of the factors or of the person refuses.

### Fixed after the security review

- A finish with no code counted as a wrong code. It now asks for the fresh step and counts nothing.
- The service refuses a break-glass account by itself. Before, only the store and the passkey of the account stopped it.
- The adapter has a test for each guard of the first proof.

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
