## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main lacks" and run its proof command. Check: the pull request body lists the differences between this text and the code.

## 1. Implementation

- [ ] 1.1 Update docs/guides/ip-allowlists.md: the setting alone turns the lists on and the option is a lock, the namespace view and its actions, and the limit of 4096 bytes. The page also says: the lists apply to every credential (sessions, access, exchanged, SCIM, job and runner tokens, and the bootstrap admin token), so the administrator adds the networks of runners, SCIM clients and workloads first; a request must pass each list that is on, and any deny wins; the installation list applies to break-glass accounts, and the way out is host recovery; the guard of two break-glass paths does not count network reach. Check: each command on the page runs as written. `make docs-lint` passes.
- [ ] 1.2 Extend the e2e step with the real Pulumi CLI and OpenTofu (`e2e/ipallow_test.go`), which calls `GET /api/dustpan/v1/namespaces/{namespace}/units` with an access token credential: a namespace list set through the view, from an allowed and a denied address, with the setting alone turning the lists on. Check: `TestIPAllowlists` passes with the new cases. Confirmed by: CI.
- [ ] 1.3 Do the usability check from the docs page `docs/guides/ip-allowlists.md` alone. Check: the site administrator completes the path of the proposal, from the settings call to the denied sign-in.
- [ ] 1.4 Run the full check on the files of this change, for example `e2e/ipallow_test.go`. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only). The last pull request of the split archives the parent change `ip-allowlists` and each part with `npx @fission-ai/openspec@1.15.0 archive <change> --yes`.
