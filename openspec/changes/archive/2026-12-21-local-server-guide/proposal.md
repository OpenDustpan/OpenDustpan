Issue: #3833.

## Why

**Persona: an engineer who follows a guide and has no server yet.** Four of five agent walks of the guides (20 November 2026) could not start from the page. The guides use `$SERVER`, `$TOKEN` and a console session, and no page says how to start a server or where these come from. The first step of the GitHub guide gives no way past `mfa.fresh-step-required` for an access token.

The user path: the person opens any guide, follows the link at its top, runs the commands of "Start a local server for these guides", and has a running HTTPS server, `$SERVER`, `$TOKEN`, a session cookie in `session.txt` and `$CSRF`.

Evidence:

- No such page exists on main. Proof: `ls docs/guides | grep -i local-server` gives no line.
- `rg -n 'mfa.fresh-step-required' docs/guides/connect-github.md` names the error, and no guide says how to start the server.

## What Changes

- NEW page `docs/guides/local-server.md`: certificate, key file, `opendustpan serve` with HTTPS, a new SQLite directory and `--public-url`, `$SERVER` and `$TOKEN`, a local user, the first administrator, the password sign-in, `$CSRF`, and the stop command. It says that an access token never gives a fresh sign-in.
- A link to the page near the top of each guide that uses `$SERVER` or `$TOKEN`.
- NEW test `TestLocalServerGuideCommands` in `e2e/local_server_docs_test.go`. It runs every shell block of the page in one shell, in order, against a built binary.
- The page is in `docs/commands-pending-pages.txt`: the generic runner starts a new shell for each block, so it cannot keep the started server between blocks.

No new route, no new behavior, no API change.

## ADR check

No ADR changes. The page uses the routes and the rules of the first administrator and of the local users as they are. It follows ADR 214 (a feature ships with its page) and writes no internal reference in the page.

## Open questions

none

## Questions considered

The port: the page uses 8443 and says so. The key file next to the data: the page tells the reader to keep a copy elsewhere. A change to `opendustpan dev`: no, it is the trial server and has its own guide.
